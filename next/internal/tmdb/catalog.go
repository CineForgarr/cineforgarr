package tmdb

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/movies"
	"github.com/cineforgarr/cineforgarr/next/internal/television"
)

// Catalog adapts the client to the catalog search and details interfaces
// used for manual adds, with a small bounded cache so repeated typing and
// re-opening a title do not spend TMDB requests. Only successful answers and
// "not found" are cached; rate limits, outages and credential errors never
// are, so they surface again on the next try.
type Catalog struct {
	Client *Client
	// SearchTTL and DetailsTTL bound how stale cached answers may be.
	SearchTTL, DetailsTTL time.Duration
	// MaxEntries bounds memory; the oldest entry is evicted first.
	MaxEntries int
	Now        func() time.Time

	mu      sync.Mutex
	cache   map[string]cached
	pending map[string]*lookupCall
}

type cached struct {
	at    time.Time
	ttl   time.Duration
	value any
	err   error
}

type lookupCall struct {
	done     chan struct{}
	answer   cached
	canceled bool
}

func NewCatalog(c *Client) *Catalog {
	return &Catalog{Client: c, SearchTTL: 10 * time.Minute, DetailsTTL: 6 * time.Hour, MaxEntries: 512}
}

func (c *Catalog) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// store is called with mu held.
func (c *Catalog) store(key string, e cached) {
	if e.err != nil && !errors.Is(e.err, ErrMissing) {
		return
	}
	if errors.Is(e.err, ErrMissing) {
		e.ttl = min(e.ttl, 10*time.Minute)
	}
	if c.cache == nil {
		c.cache = map[string]cached{}
	}
	delete(c.cache, key)
	if max := max(c.MaxEntries, 1); len(c.cache) >= max {
		oldest := ""
		for k, e := range c.cache {
			if oldest == "" || e.at.Before(c.cache[oldest].at) || (e.at.Equal(c.cache[oldest].at) && k < oldest) {
				oldest = k
			}
		}
		delete(c.cache, oldest)
	}
	c.cache[key] = e
}

// get coalesces requests for the same key. A canceled leader does not make
// a healthy waiter fail or poison the cache.
func get[T any](ctx context.Context, c *Catalog, key string, ttl time.Duration, fetch func() (T, error)) (T, error) {
	for {
		if err := ctx.Err(); err != nil {
			var zero T
			return zero, err
		}
		c.mu.Lock()
		if e, ok := c.cache[key]; ok && c.now().Sub(e.at) < e.ttl {
			c.mu.Unlock()
			return e.value.(T), e.err
		}
		if call := c.pending[key]; call != nil {
			c.mu.Unlock()
			select {
			case <-ctx.Done():
				var zero T
				return zero, ctx.Err()
			case <-call.done:
				if call.canceled {
					continue
				}
				return call.answer.value.(T), call.answer.err
			}
		}
		if c.pending == nil {
			c.pending = map[string]*lookupCall{}
		}
		call := &lookupCall{done: make(chan struct{})}
		c.pending[key] = call
		c.mu.Unlock()
		v, err := fetch()
		c.mu.Lock()
		call.answer = cached{at: c.now(), ttl: ttl, value: v, err: err}
		call.canceled = err != nil && ctx.Err() != nil
		if !call.canceled {
			c.store(key, call.answer)
		}
		delete(c.pending, key)
		close(call.done)
		c.mu.Unlock()
		if call.canceled {
			return v, ctx.Err()
		}
		return v, err
	}
}

// queryID reads a bare TMDB ID such as "603" or "tmdb:603", so people can
// identify a title exactly when names are ambiguous.
func queryID(q string) (int64, bool) {
	q = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(q)), "tmdb:")
	id, err := strconv.ParseInt(q, 10, 64)
	return id, err == nil && validID(id)
}

func normalize(q string) string { return strings.Join(strings.Fields(strings.ToLower(q)), " ") }

// Preview looks up display metadata without loading every season or
// adding a title to a local library.
func (c *Catalog) Preview(ctx context.Context, kind, query string) ([]Match, error) {
	if kind != "movie" && kind != "tv" {
		return nil, ErrContract
	}
	if id, ok := queryID(query); ok {
		title, err := get(ctx, c, "preview:"+kind+":"+strconv.FormatInt(id, 10), c.DetailsTTL,
			func() (Match, error) { return c.Client.previewTitle(ctx, kind, id) })
		if errors.Is(err, ErrMissing) {
			return []Match{}, nil
		}
		if err != nil {
			return nil, err
		}
		return []Match{title}, nil
	}
	matches, err := get(ctx, c, "search:"+kind+":"+normalize(query), c.SearchTTL,
		func() ([]Match, error) { return c.Client.Search(ctx, kind, query, 0) })
	return slices.Clone(matches), err
}

func (c *Catalog) MovieDetails(ctx context.Context, id int64) (movies.Metadata, error) {
	m, err := get(ctx, c, "movie:"+strconv.FormatInt(id, 10), c.DetailsTTL, func() (movies.Metadata, error) { return c.Client.MovieDetails(ctx, id) })
	m.Aliases = slices.Clone(m.Aliases)
	return m, err
}

func (c *Catalog) SeriesDetails(ctx context.Context, id int64) (television.Series, error) {
	s, err := get(ctx, c, "tv:"+strconv.FormatInt(id, 10), c.DetailsTTL, func() (television.Series, error) { return c.Client.SeriesDetails(ctx, id) })
	s.Seasons, s.Episodes = slices.Clone(s.Seasons), slices.Clone(s.Episodes)
	for i := range s.Episodes {
		s.Episodes[i].Alternates = slices.Clone(s.Episodes[i].Alternates)
	}
	return s, err
}

func (c *Catalog) SearchMovies(ctx context.Context, query string, limit int) ([]movies.Metadata, error) {
	if id, ok := queryID(query); ok {
		m, err := c.MovieDetails(ctx, id)
		if errors.Is(err, ErrMissing) {
			return []movies.Metadata{}, nil
		}
		if err != nil {
			return nil, err
		}
		return []movies.Metadata{m}, nil
	}
	found, err := get(ctx, c, "search:movie:"+normalize(query), c.SearchTTL, func() ([]Match, error) { return c.Client.Search(ctx, "movie", query, 0) })
	if err != nil {
		return nil, err
	}
	out := []movies.Metadata{}
	for _, m := range found {
		if len(out) >= limit {
			break
		}
		if strings.TrimSpace(m.Title) != "" {
			out = append(out, movies.Metadata{TMDBID: m.TMDBID, Title: m.Title, ReleaseDate: m.Date, Poster: m.Poster})
		}
	}
	return out, nil
}

func (c *Catalog) SearchSeries(ctx context.Context, query string, limit int) ([]television.Series, error) {
	if id, ok := queryID(query); ok {
		s, err := c.SeriesDetails(ctx, id)
		if errors.Is(err, ErrMissing) {
			return []television.Series{}, nil
		}
		if err != nil {
			return nil, err
		}
		s.Episodes = nil
		return []television.Series{s}, nil
	}
	found, err := get(ctx, c, "search:tv:"+normalize(query), c.SearchTTL, func() ([]Match, error) { return c.Client.Search(ctx, "tv", query, 0) })
	if err != nil {
		return nil, err
	}
	out := []television.Series{}
	for _, m := range found {
		if len(out) >= limit {
			break
		}
		if strings.TrimSpace(m.Title) != "" {
			out = append(out, television.Series{TMDBID: m.TMDBID, Title: m.Title})
		}
	}
	return out, nil
}
