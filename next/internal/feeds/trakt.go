package feeds

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/discovery"
)

// Trakt v2 adapter, written against Trakt's API blueprint: requests carry
// "trakt-api-key: <client id>" and "trakt-api-version: 2". The endpoints used
// here are documented as not requiring OAuth: /movies|shows/{trending,
// popular,anticipated}, /lists/{id}/items/{type} and, for public users,
// /users/{id}/lists/{list_id}/items/{type}. Paging uses page and limit with
// X-Pagination-Page-Count in the response. Items carry ids.tmdb.
type Trakt struct {
	base     url.URL
	clientID string
	http     *http.Client
	mu       sync.Mutex
	next     time.Time
	interval time.Duration
}

const TraktEndpoint = "https://api.trakt.tv"

var traktClientID = regexp.MustCompile(`^[A-Za-z0-9]{16,128}$`)

// NewTrakt builds a client. httpClient must be egress-bound.
func NewTrakt(endpoint, clientID string, httpClient *http.Client) (*Trakt, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, errors.New("invalid Trakt endpoint")
	}
	if !traktClientID.MatchString(clientID) {
		return nil, errors.New("the Trakt client ID is not in the expected format")
	}
	if httpClient == nil {
		return nil, errors.New("an egress-bound HTTP client is required")
	}
	// Trakt documents 1000 GET requests per 5 minutes; stay far below it.
	return &Trakt{base: *u, clientID: clientID, http: httpClient, interval: 500 * time.Millisecond}, nil
}

func (*Trakt) String() string { return "Trakt client (client ID redacted)" }

var errTraktAuth = errors.New("Trakt refused the client ID")

func (t *Trakt) wait(ctx context.Context) error {
	t.mu.Lock()
	now := time.Now()
	slot := t.next
	if slot.Before(now) {
		slot = now
	}
	t.next = slot.Add(t.interval)
	t.mu.Unlock()
	if d := slot.Sub(now); d > 0 {
		timer := time.NewTimer(d)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
		}
	}
	return nil
}

func (t *Trakt) get(ctx context.Context, page, limit int, dst any, parts ...string) (pageCount int, err error) {
	if err := t.wait(ctx); err != nil {
		return 0, err
	}
	u := t.base.JoinPath(parts...)
	u.RawQuery = url.Values{"page": {strconv.Itoa(page)}, "limit": {strconv.Itoa(limit)}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return 0, errors.New("could not build the Trakt request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("trakt-api-version", "2")
	req.Header.Set("trakt-api-key", t.clientID)
	resp, err := t.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		return 0, errors.New("Trakt could not be reached")
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return 0, errTraktAuth
	case http.StatusNotFound:
		return 0, errors.New("Trakt says this list does not exist or is private")
	case http.StatusTooManyRequests:
		return 0, errors.New("Trakt asked us to slow down; the next sync will try again")
	default:
		return 0, errors.New("Trakt returned an unexpected status " + strconv.Itoa(resp.StatusCode))
	}
	const maxBody = 2 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil || len(data) > maxBody || json.Unmarshal(data, dst) != nil {
		return 0, errors.New("Trakt response did not match the documented shape")
	}
	if n, err := strconv.Atoi(resp.Header.Get("X-Pagination-Page-Count")); err == nil && n >= 0 {
		pageCount = n
	}
	return pageCount, nil
}

type traktIDs struct {
	TMDB int64  `json:"tmdb"`
	IMDb string `json:"imdb"`
	TVDB int64  `json:"tvdb"`
}

type traktTitle struct {
	Title string   `json:"title"`
	Year  int      `json:"year"`
	IDs   traktIDs `json:"ids"`
}

// traktRow accepts both documented item shapes: flat (popular) and wrapped
// under "movie" or "show" (trending, anticipated, list items).
type traktRow struct {
	traktTitle
	Type  string      `json:"type"`
	Movie *traktTitle `json:"movie"`
	Show  *traktTitle `json:"show"`
}

func (r traktRow) candidate(media discovery.Media) (discovery.Candidate, bool) {
	t := r.traktTitle
	switch {
	case media == discovery.Movie && r.Movie != nil:
		t = *r.Movie
	case media == discovery.Series && r.Show != nil:
		t = *r.Show
	case r.Movie != nil || r.Show != nil || r.Type != "":
		return discovery.Candidate{}, false // a wrapped item of the other media kind
	}
	c := discovery.Candidate{Media: media, TMDBID: t.IDs.TMDB, Title: strings.TrimSpace(t.Title), Year: t.Year, TVDBID: t.IDs.TVDB}
	if imdbID.MatchString(t.IDs.IMDb) {
		c.IMDbID = t.IDs.IMDb
	}
	return c, true
}

var imdbID = regexp.MustCompile(`^tt[0-9]{7,10}$`)

func traktType(media discovery.Media) (plural, singular string) {
	if media == discovery.Series {
		return "shows", "show"
	}
	return "movies", "movie"
}

// Page reads one page (1-based) of a chart or list as candidates. Items
// without a TMDB ID are returned with TMDBID 0 and counted invalid by the
// discovery engine.
func (t *Trakt) Page(ctx context.Context, f discovery.Feed, page, limit int) ([]discovery.Candidate, bool, error) {
	plural, singular := traktType(f.Media)
	var parts []string
	switch {
	case f.Kind == discovery.FeedTraktChart:
		parts = []string{plural, f.Params.Chart}
	case f.Kind == discovery.FeedTraktList && f.Params.User != "":
		parts = []string{"users", f.Params.User, "lists", f.Params.ListID, "items", singular}
	case f.Kind == discovery.FeedTraktList:
		parts = []string{"lists", f.Params.ListID, "items", singular}
	default:
		return nil, false, errors.New("not a Trakt feed")
	}
	var rows []traktRow
	count, err := t.get(ctx, page, limit, &rows, parts...)
	if err != nil {
		return nil, false, err
	}
	if len(rows) > 200 {
		return nil, false, errors.New("Trakt returned more items than requested")
	}
	out := make([]discovery.Candidate, 0, len(rows))
	for _, r := range rows {
		if c, ok := r.candidate(f.Media); ok {
			out = append(out, c)
		}
	}
	return out, count > page, nil
}
