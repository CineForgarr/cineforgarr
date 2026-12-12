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

// MDBList adapter, written against MDBList's published OpenAPI schema
// (https://api.mdblist.com/schema/?format=json, checked 2026-12-09):
// GET /lists/{username}/{listname}/items and GET /lists/{listid}/items,
// authenticated with the "apikey" query parameter, returning
// {"movies":[...],"shows":[...],"pagination":{...}} where each row carries
// ids.tmdb, imdb_id and release_year. The free tier allows 1,000 requests a
// day per account, shared by every key and app on it, so one sync is one
// request: the whole bounded page (at most MaxFeedItems) at once.
type MDBList struct {
	base     url.URL
	key      string
	http     *http.Client
	mu       sync.Mutex
	next     time.Time
	interval time.Duration
}

const MDBListEndpoint = "https://api.mdblist.com"

var mdblistKey = regexp.MustCompile(`^[A-Za-z0-9]{12,128}$`)

// NewMDBList builds a client. httpClient must be egress-bound.
func NewMDBList(endpoint, key string, httpClient *http.Client) (*MDBList, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, errors.New("invalid MDBList endpoint")
	}
	if !mdblistKey.MatchString(key) {
		return nil, errors.New("the MDBList API key is not in the expected format")
	}
	if httpClient == nil {
		return nil, errors.New("an egress-bound HTTP client is required")
	}
	return &MDBList{base: *u, key: key, http: httpClient, interval: time.Second}, nil
}

func (*MDBList) String() string { return "MDBList client (API key redacted)" }

func (m *MDBList) wait(ctx context.Context) error {
	m.mu.Lock()
	now := time.Now()
	slot := m.next
	if slot.Before(now) {
		slot = now
	}
	m.next = slot.Add(m.interval)
	m.mu.Unlock()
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

type mdblistRow struct {
	Title       string `json:"title"`
	IMDbID      string `json:"imdb_id"`
	ReleaseYear int    `json:"release_year"`
	Language    string `json:"language"`
	Adult       int    `json:"adult"`
	Mediatype   string `json:"mediatype"`
	IDs         struct {
		TMDB int64  `json:"tmdb"`
		IMDb string `json:"imdb"`
		TVDB int64  `json:"tvdb"`
	} `json:"ids"`
}

// ListItems reads up to limit titles of one media type from a public list.
// The key travels only in the query string of the request itself: no error
// returned here ever contains the request URL.
func (m *MDBList) ListItems(ctx context.Context, f discovery.Feed, limit int) ([]discovery.Candidate, error) {
	if f.Kind != discovery.FeedMDBList {
		return nil, errors.New("not an MDBList feed")
	}
	if limit < 1 || limit > discovery.MaxFeedItems {
		return nil, errors.New("MDBList page size out of range")
	}
	if err := m.wait(ctx); err != nil {
		return nil, err
	}
	var u *url.URL
	if f.Params.User != "" {
		u = m.base.JoinPath("lists", f.Params.User, f.Params.ListID, "items")
	} else {
		u = m.base.JoinPath("lists", f.Params.ListID, "items")
	}
	mediatype := "movie"
	if f.Media == discovery.Series {
		mediatype = "show"
	}
	u.RawQuery = url.Values{"limit": {strconv.Itoa(limit)}, "mediatype": {mediatype}, "apikey": {m.key}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, errors.New("could not build the MDBList request")
	}
	req.Header.Set("Accept", "application/json")
	resp, err := m.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("MDBList could not be reached")
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, errors.New("MDBList refused the API key")
	case http.StatusNotFound:
		return nil, errors.New("MDBList says this list does not exist or is private")
	case http.StatusTooManyRequests:
		return nil, errors.New("MDBList's request limit was reached; the next sync will try again")
	default:
		return nil, errors.New("MDBList returned an unexpected status " + strconv.Itoa(resp.StatusCode))
	}
	const maxBody = 2 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	var body struct {
		Movies []mdblistRow `json:"movies"`
		Shows  []mdblistRow `json:"shows"`
	}
	if err != nil || len(data) > maxBody || json.Unmarshal(data, &body) != nil || len(body.Movies)+len(body.Shows) > 1000 {
		return nil, errors.New("MDBList response did not match the documented shape")
	}
	rows := body.Movies
	if f.Media == discovery.Series {
		rows = body.Shows
	}
	out := make([]discovery.Candidate, 0, min(len(rows), limit))
	for _, r := range rows {
		if r.Adult != 0 || len(out) == limit {
			continue
		}
		c := discovery.Candidate{Media: f.Media, TMDBID: r.IDs.TMDB, Title: strings.TrimSpace(r.Title), TVDBID: r.IDs.TVDB}
		if r.ReleaseYear >= 1870 && r.ReleaseYear <= 2200 {
			c.Year = r.ReleaseYear
		}
		for _, id := range []string{r.IDs.IMDb, r.IMDbID} {
			if imdbID.MatchString(id) {
				c.IMDbID = id
				break
			}
		}
		if l := strings.TrimSpace(r.Language); len(l) == 2 {
			c.Language = strings.ToLower(l)
		}
		out = append(out, c)
	}
	return out, nil
}
