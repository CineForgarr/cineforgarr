// Package tmdb is the live TMDB v3 metadata adapter. It is written against the
// public v3 reference (developer.themoviedb.org): /3/movie/{id},
// /3/tv/{id}, /3/tv/{id}/season/{n}, /3/search/movie and /3/search/tv with a
// v4 read access token sent as a Bearer header. It has not been exercised
// against the live service; live activation is separately gated.
package tmdb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/movies"
	"github.com/cineforgarr/cineforgarr/next/internal/television"
)

const DefaultEndpoint = "https://api.themoviedb.org"

var (
	ErrAuth        = movies.ErrMetadataAuth
	ErrMissing     = movies.ErrMetadataMissing
	ErrRateLimit   = movies.ErrMetadataRateLimit
	ErrUnavailable = movies.ErrMetadataUnavailable
	ErrContract    = errors.New("TMDB response does not match the expected v3 shape")
)

type Options struct {
	Client *http.Client
	// MinInterval spaces requests (default 100ms: well under TMDB's limits).
	MinInterval time.Duration
	// MaxSeasons bounds how many season documents one series refresh reads.
	MaxSeasons int
	Language   string
}

type Client struct {
	base     url.URL
	token    string
	v3Key    bool // a 32-hex v3 API key, sent as api_key; otherwise a v4 bearer token
	http     *http.Client
	interval time.Duration
	seasons  int
	language string
	mu       sync.Mutex
	next     time.Time
	cooldown time.Time
}

func New(endpoint, token string, o Options) (*Client, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, errors.New("invalid TMDB endpoint")
	}
	if strings.TrimSpace(token) == "" || strings.ContainsAny(token, "\r\n ") {
		return nil, ErrAuth
	}
	if o.Client == nil {
		return nil, errors.New("an egress-bound HTTP client is required")
	}
	if o.MinInterval <= 0 {
		o.MinInterval = 100 * time.Millisecond
	}
	if o.MaxSeasons <= 0 {
		o.MaxSeasons = 60
	}
	if o.Language == "" {
		o.Language = "en-US"
	}
	return &Client{base: *u, token: token, v3Key: v3Key.MatchString(token), http: o.Client, interval: o.MinInterval, seasons: o.MaxSeasons, language: o.Language}, nil
}

// v3Key matches a TMDB v3 API key. Anything else is used as a v4 read
// access token. Both are documented TMDB authentication methods.
var v3Key = regexp.MustCompile(`^[0-9a-f]{32}$`)

func (*Client) String() string   { return "TMDB client (authorization redacted)" }
func (*Client) GoString() string { return "TMDB client (authorization redacted)" }

func (c *Client) wait(ctx context.Context) error {
	c.mu.Lock()
	now := time.Now()
	if now.Before(c.cooldown) {
		c.mu.Unlock()
		return ErrRateLimit
	}
	slot := c.next
	if slot.Before(now) {
		slot = now
	}
	c.next = slot.Add(c.interval)
	c.mu.Unlock()
	if d := slot.Sub(now); d > 0 {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
	return nil
}

func (c *Client) get(ctx context.Context, q url.Values, dst any, parts ...string) error {
	if err := c.wait(ctx); err != nil {
		return err
	}
	u := c.base.JoinPath(parts...)
	if q == nil {
		q = url.Values{}
	}
	q.Set("language", c.language)
	if c.v3Key {
		// Errors below never include the URL, so the key cannot leak into logs.
		q.Set("api_key", c.token)
	}
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return ErrUnavailable
	}
	if !c.v3Key {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrUnavailable
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return ErrAuth
	case http.StatusNotFound:
		return ErrMissing
	case http.StatusTooManyRequests:
		d := 10 * time.Second
		if n, e := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); e == nil && n > 0 {
			d = min(time.Duration(n)*time.Second, 10*time.Minute)
		}
		c.mu.Lock()
		c.cooldown = time.Now().Add(d)
		c.mu.Unlock()
		return ErrRateLimit
	default:
		return ErrUnavailable
	}
	const maxBody = 1 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return ErrUnavailable
	}
	if len(data) > maxBody || json.Unmarshal(data, dst) != nil {
		return ErrContract
	}
	return nil
}

func validID(id int64) bool { return id > 0 && id <= 1<<31-1 }

func (c *Client) MovieDetails(ctx context.Context, id int64) (movies.Metadata, error) {
	if !validID(id) {
		return movies.Metadata{}, movies.ErrInvalidMetadata
	}
	var row struct {
		ID          int64  `json:"id"`
		Title       string `json:"title"`
		Original    string `json:"original_title"`
		ReleaseDate string `json:"release_date"`
		PosterPath  string `json:"poster_path"`
		IMDbID      string `json:"imdb_id"`
		External    struct {
			IMDbID string `json:"imdb_id"`
		} `json:"external_ids"`
		Alternatives struct {
			Titles []struct {
				Title string `json:"title"`
			} `json:"titles"`
		} `json:"alternative_titles"`
	}
	if err := c.get(ctx, url.Values{"append_to_response": {"external_ids,alternative_titles"}}, &row, "3", "movie", strconv.FormatInt(id, 10)); err != nil {
		return movies.Metadata{}, err
	}
	if row.ID != id || (row.IMDbID != "" && row.External.IMDbID != "" && row.IMDbID != row.External.IMDbID) {
		return movies.Metadata{}, movies.ErrIdentityConflict
	}
	m := movies.Metadata{TMDBID: row.ID, IMDbID: row.IMDbID, Title: row.Title, ReleaseDate: row.ReleaseDate, Poster: row.PosterPath}
	if m.IMDbID == "" {
		m.IMDbID = row.External.IMDbID
	}
	if strings.TrimSpace(row.Original) != "" && row.Original != row.Title {
		m.Aliases = append(m.Aliases, row.Original)
	}
	for i, v := range row.Alternatives.Titles {
		if i >= 20 {
			break
		}
		m.Aliases = append(m.Aliases, v.Title)
	}
	return m.Normalize()
}

func seriesStatus(s string) television.Status {
	switch s {
	case "Ended", "Canceled":
		return television.Ended
	case "Returning Series", "In Production", "Planned", "Pilot":
		return television.Continuing
	}
	return television.Unknown
}

// SeriesDetails reads the series document and then each season (bounded).
// A season that fails to load fails the refresh: a partial snapshot must not
// look complete. The television store already retains earlier episodes.
func (c *Client) SeriesDetails(ctx context.Context, id int64) (television.Series, error) {
	if !validID(id) {
		return television.Series{}, television.ErrInvalidMetadata
	}
	var row struct {
		ID       int64  `json:"id"`
		Name     string `json:"name"`
		Status   string `json:"status"`
		External struct {
			TVDBID *int64 `json:"tvdb_id"`
		} `json:"external_ids"`
		Seasons []struct {
			Number int `json:"season_number"`
			Count  int `json:"episode_count"`
		} `json:"seasons"`
	}
	if err := c.get(ctx, url.Values{"append_to_response": {"external_ids"}}, &row, "3", "tv", strconv.FormatInt(id, 10)); err != nil {
		return television.Series{}, err
	}
	if row.ID != id || strings.TrimSpace(row.Name) == "" {
		return television.Series{}, television.ErrIdentityConflict
	}
	out := television.Series{TMDBID: id, Title: strings.TrimSpace(row.Name), Status: seriesStatus(row.Status)}
	if row.External.TVDBID != nil && *row.External.TVDBID > 0 {
		out.TVDBID = *row.External.TVDBID
	}
	if len(row.Seasons) > c.seasons {
		return television.Series{}, fmt.Errorf("%w: %d seasons exceeds the refresh bound", ErrContract, len(row.Seasons))
	}
	for _, s := range row.Seasons {
		if s.Number < 0 || s.Number > 999 {
			return television.Series{}, ErrContract
		}
		out.Seasons = append(out.Seasons, s.Number)
		if s.Count == 0 {
			continue
		}
		var season struct {
			Number   int `json:"season_number"`
			Episodes []struct {
				ID      int64  `json:"id"`
				Number  int    `json:"episode_number"`
				Season  int    `json:"season_number"`
				Name    string `json:"name"`
				AirDate string `json:"air_date"`
			} `json:"episodes"`
		}
		if err := c.get(ctx, nil, &season, "3", "tv", strconv.FormatInt(id, 10), "season", strconv.Itoa(s.Number)); err != nil {
			if errors.Is(err, ErrMissing) {
				return television.Series{}, fmt.Errorf("%w: season listed by the series was not found", ErrContract)
			}
			return television.Series{}, err
		}
		if season.Number != s.Number || len(season.Episodes) > 2000 {
			return television.Series{}, ErrContract
		}
		for _, e := range season.Episodes {
			if e.Season != s.Number || !validID(e.ID) {
				return television.Series{}, ErrContract
			}
			out.Episodes = append(out.Episodes, television.Episode{ID: e.ID, Number: television.Number{Season: e.Season, Episode: e.Number},
				Title: strings.TrimSpace(e.Name), AirDate: e.AirDate})
		}
	}
	if err := out.Validate(); err != nil {
		return television.Series{}, ErrContract
	}
	return out, nil
}

type Match struct {
	TMDBID int64  `json:"tmdb_id"`
	Title  string `json:"title"`
	Date   string `json:"date,omitempty"`
	Poster string `json:"poster_reference,omitempty"`
}

func (c *Client) previewTitle(ctx context.Context, kind string, id int64) (Match, error) {
	var row struct {
		ID      int64  `json:"id"`
		Title   string `json:"title"`
		Name    string `json:"name"`
		Release string `json:"release_date"`
		First   string `json:"first_air_date"`
		Poster  string `json:"poster_path"`
		Adult   bool   `json:"adult"`
	}
	if err := c.get(ctx, nil, &row, "3", kind, strconv.FormatInt(id, 10)); err != nil {
		return Match{}, err
	}
	if row.Adult {
		return Match{}, ErrMissing
	}
	title, date := row.Title, row.Release
	if kind == "tv" {
		title, date = row.Name, row.First
	}
	title = strings.TrimSpace(title)
	if row.ID != id || title == "" {
		return Match{}, ErrContract
	}
	return Match{TMDBID: id, Title: title, Date: date, Poster: row.Poster}, nil
}

// Search returns at most one page (20 results) of movie or series matches for
// manual adds. Results are candidates; adding one still resolves full details.
func (c *Client) Search(ctx context.Context, kind, query string, year int) ([]Match, error) {
	query = strings.TrimSpace(query)
	if query == "" || len(query) > 200 || (kind != "movie" && kind != "tv") {
		return nil, errors.New("invalid metadata search")
	}
	q := url.Values{"query": {query}, "include_adult": {"false"}, "page": {"1"}}
	if year > 1800 && year < 3000 {
		if kind == "movie" {
			q.Set("year", strconv.Itoa(year))
		} else {
			q.Set("first_air_date_year", strconv.Itoa(year))
		}
	}
	var page struct {
		Results []struct {
			ID     int64  `json:"id"`
			Title  string `json:"title"`
			Name   string `json:"name"`
			Date   string `json:"release_date"`
			First  string `json:"first_air_date"`
			Poster string `json:"poster_path"`
			Adult  bool   `json:"adult"`
		} `json:"results"`
	}
	if err := c.get(ctx, q, &page, "3", "search", kind); err != nil {
		return nil, err
	}
	var out []Match
	seen := make(map[int64]bool)
	for i, r := range page.Results {
		if i >= 20 {
			break
		}
		if !validID(r.ID) || seen[r.ID] || r.Adult {
			continue
		}
		m := Match{TMDBID: r.ID, Title: r.Title, Date: r.Date, Poster: r.Poster}
		if kind == "tv" {
			m.Title, m.Date = r.Name, r.First
		}
		m.Title = strings.TrimSpace(m.Title)
		if m.Title == "" {
			continue
		}
		seen[r.ID] = true
		out = append(out, m)
	}
	return out, nil
}
