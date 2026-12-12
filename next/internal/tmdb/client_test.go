package tmdb

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cineforgarr/cineforgarr/next/internal/television"
)

func server(t *testing.T, h http.HandlerFunc) (*Client, *httptest.Server) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer v4-token" || r.URL.Query().Has("api_key") {
			http.Error(w, `{"status_code":7}`, http.StatusUnauthorized)
			return
		}
		h(w, r)
	}))
	c, err := New(s.URL, "v4-token", Options{Client: s.Client(), MinInterval: 1})
	if err != nil {
		t.Fatal(err)
	}
	return c, s
}

func TestMovieSeriesAndSearchFollowV3Shapes(t *testing.T) {
	c, s := server(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/3/movie/949":
			if r.URL.Query().Get("append_to_response") != "external_ids,alternative_titles" {
				t.Errorf("append %q", r.URL.RawQuery)
			}
			fmt.Fprint(w, `{"id":949,"title":"Heat","original_title":"Heat","release_date":"1995-12-15","imdb_id":"tt0113277","poster_path":"/p.jpg","external_ids":{"imdb_id":"tt0113277"},"alternative_titles":{"titles":[{"title":"Fiebre"}]}}`)
		case "/3/tv/1396":
			fmt.Fprint(w, `{"id":1396,"name":"Breaking Bad","status":"Ended","external_ids":{"tvdb_id":81189},"seasons":[{"season_number":0,"episode_count":1},{"season_number":1,"episode_count":2}]}`)
		case "/3/tv/1396/season/0":
			fmt.Fprint(w, `{"season_number":0,"episodes":[{"id":62085,"episode_number":1,"season_number":0,"name":"Special","air_date":"2009-02-17"}]}`)
		case "/3/tv/1396/season/1":
			fmt.Fprint(w, `{"season_number":1,"episodes":[{"id":62086,"episode_number":1,"season_number":1,"name":"Pilot","air_date":"2008-01-20"},{"id":62087,"episode_number":2,"season_number":1,"name":"Cat's in the Bag...","air_date":"2008-01-27"}]}`)
		case "/3/search/movie":
			if r.URL.Query().Get("query") != "heat" || r.URL.Query().Get("year") != "1995" {
				t.Errorf("search %q", r.URL.RawQuery)
			}
			fmt.Fprint(w, `{"page":1,"results":[{"id":949,"title":"Heat","release_date":"1995-12-15"},{"id":0,"title":"bad"}]}`)
		default:
			http.NotFound(w, r)
		}
	})
	defer s.Close()
	ctx := context.Background()
	m, err := c.MovieDetails(ctx, 949)
	if err != nil || m.Title != "Heat" || m.IMDbID != "tt0113277" || m.Year() != 1995 || len(m.Aliases) == 0 {
		t.Fatalf("movie=%+v err=%v", m, err)
	}
	series, err := c.SeriesDetails(ctx, 1396)
	if err != nil || series.TVDBID != 81189 || series.Status != television.Ended || len(series.Episodes) != 3 || series.Episodes[0].Number.Season != 0 {
		t.Fatalf("series=%+v err=%v", series, err)
	}
	matches, err := c.Search(ctx, "movie", "heat", 1995)
	if err != nil || len(matches) != 1 || matches[0].TMDBID != 949 {
		t.Fatalf("matches=%+v err=%v", matches, err)
	}
	if _, err := c.MovieDetails(ctx, 1); !errors.Is(err, ErrMissing) {
		t.Fatalf("missing movie err=%v", err)
	}
	if strings.Contains(fmt.Sprintf("%v %#v", c, c), "v4-token") {
		t.Fatal("token leaked")
	}
}

func TestIdentityRateLimitAndPartialSeasonFailClosed(t *testing.T) {
	calls := 0
	c, s := server(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		switch r.URL.Path {
		case "/3/movie/5":
			fmt.Fprint(w, `{"id":6,"title":"Wrong"}`)
		case "/3/movie/7":
			w.Header().Set("Retry-After", "30")
			w.WriteHeader(http.StatusTooManyRequests)
		case "/3/tv/8":
			fmt.Fprint(w, `{"id":8,"name":"S","status":"Returning Series","seasons":[{"season_number":1,"episode_count":3}]}`)
		case "/3/tv/8/season/1":
			http.Error(w, "boom", http.StatusInternalServerError)
		}
	})
	defer s.Close()
	ctx := context.Background()
	if _, err := c.MovieDetails(ctx, 5); err == nil {
		t.Fatal("mismatched identity must be refused")
	}
	if _, err := c.MovieDetails(ctx, 7); !errors.Is(err, ErrRateLimit) {
		t.Fatalf("rate limit err=%v", err)
	}
	before := calls
	if _, err := c.MovieDetails(ctx, 5); !errors.Is(err, ErrRateLimit) || calls != before {
		t.Fatal("cooldown must suppress requests after a 429")
	}
	c.mu.Lock()
	c.cooldown = c.next
	c.mu.Unlock()
	if _, err := c.SeriesDetails(ctx, 8); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("a failed season must fail the refresh, got %v", err)
	}
}

// TMDB also documents v3 API keys passed as the api_key query parameter.
// Owners commonly hold only a v3 key; it must work and never leak.
func TestV3APIKeyUsesQueryParameterAndNoBearer(t *testing.T) {
	const key = "0123456789abcdef0123456789abcdef"
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("api_key") != key || r.Header.Get("Authorization") != "" {
			http.Error(w, `{"status_code":7}`, http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, `{"id":45745,"title":"Sintel","original_title":"Sintel","release_date":"2010-09-30","imdb_id":"tt1727587","external_ids":{"imdb_id":"tt1727587"},"alternative_titles":{"titles":[]}}`)
	}))
	defer s.Close()
	c, err := New(s.URL, key, Options{Client: s.Client(), MinInterval: 1})
	if err != nil {
		t.Fatal(err)
	}
	m, err := c.MovieDetails(context.Background(), 45745)
	if err != nil || m.Title != "Sintel" {
		t.Fatalf("v3 key: %+v %v", m, err)
	}
	if _, err := c.MovieDetails(context.Background(), 1); err == nil || strings.Contains(err.Error(), key) ||
		strings.Contains(fmt.Sprintf("%v %#v", c, c), key) {
		t.Fatalf("v3 key leaked or error missing: %v", err)
	}
}
