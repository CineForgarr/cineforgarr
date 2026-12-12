package tmdb

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestCatalogCoalescesLookupsAndSurvivesLeaderCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := NewCatalog(nil)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		started := make(chan struct{})
		leader := make(chan error, 1)
		go func() {
			_, err := get(ctx, c, "test", time.Hour, func() (string, error) {
				close(started)
				<-ctx.Done()
				return "", ErrUnavailable
			})
			leader <- err
		}()
		<-started
		follower := make(chan string, 1)
		go func() {
			answer, _ := get(t.Context(), c, "test", time.Hour, func() (string, error) { return "fresh", nil })
			follower <- answer
		}()
		synctest.Wait()
		select {
		case got := <-follower:
			t.Fatalf("follower started a second fetch before the first completed: %s", got)
		default:
		}
		cancel()
		if err := <-leader; !errors.Is(err, context.Canceled) {
			t.Fatalf("leader cancellation: %v", err)
		}
		if answer := <-follower; answer != "fresh" {
			t.Fatalf("canceled leader poisoned waiter: %q", answer)
		}
		if answer, err := get(t.Context(), c, "test", time.Hour, func() (string, error) { return "", ErrUnavailable }); answer != "fresh" || err != nil {
			t.Fatalf("healthy result not cached: %q %v", answer, err)
		}
	})
}

func TestCatalogDoesNotNegativeCacheMissingSeasonAndReturnsCopies(t *testing.T) {
	var seasonCalls atomic.Int32
	client, srv := server(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/3/tv/22":
			fmt.Fprint(w, `{"id":22,"name":"Fixture Series","status":"Ended","seasons":[{"season_number":1,"episode_count":1}]}`)
		case "/3/tv/22/season/1":
			if seasonCalls.Add(1) == 1 {
				http.NotFound(w, r)
				return
			}
			fmt.Fprint(w, `{"season_number":1,"episodes":[{"id":2201,"episode_number":1,"season_number":1,"name":"Original"}]}`)
		case "/3/movie/22":
			fmt.Fprint(w, `{"id":22,"title":"Fixture Movie","original_title":"Alias"}`)
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
		}
	})
	defer srv.Close()
	cat := NewCatalog(client)
	if _, err := cat.SearchSeries(t.Context(), "tmdb:22", 5); !errors.Is(err, ErrContract) || errors.Is(err, ErrMissing) {
		t.Fatalf("season drift masqueraded as title absence: %v", err)
	}
	s, err := cat.SeriesDetails(t.Context(), 22)
	if err != nil || len(s.Episodes) != 1 {
		t.Fatalf("series did not recover: %+v %v", s, err)
	}
	s.Episodes[0].Title, s.Seasons[0] = "Modified", 2
	if got, err := cat.SeriesDetails(t.Context(), 22); err != nil || got.Episodes[0].Title != "Original" || got.Seasons[0] != 1 || seasonCalls.Load() != 2 {
		t.Fatalf("series cache mutated or refetched: %+v %v", got, err)
	}
	m, err := cat.MovieDetails(t.Context(), 22)
	if err != nil || len(m.Aliases) != 1 {
		t.Fatalf("movie aliases: %+v %v", m, err)
	}
	m.Aliases[0] = "Modified"
	if got, err := cat.MovieDetails(t.Context(), 22); err != nil || got.Aliases[0] != "Alias" {
		t.Fatalf("movie cache mutated: %+v %v", got, err)
	}
}

// All responses here are synthetic; nothing is sent to TMDB.
func TestCatalogSearchMapsCachesAndIdentifies(t *testing.T) {
	var calls atomic.Int32
	c, s := server(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/3/search/movie":
			if r.URL.Query().Get("query") != "Forge  Night" || r.URL.Query().Get("include_adult") != "false" {
				t.Errorf("query %q", r.URL.RawQuery)
			}
			fmt.Fprint(w, `{"results":[{"id":11,"title":"Forge Night","release_date":"2001-02-03","poster_path":"/a.jpg"},{"id":11,"title":"Repeated ID"},{"id":12,"title":""},{"id":13,"title":"Forge Night II","release_date":"2004-01-01"},{"id":14,"title":"Forge Night III"}]}`)
		case "/3/search/tv":
			fmt.Fprint(w, `{"results":[{"id":21,"name":"Anvil Street","first_air_date":"2010-05-01"}]}`)
		case "/3/movie/603":
			fmt.Fprint(w, `{"id":603,"title":"Synthetic Matrix","release_date":"1999-03-31","external_ids":{}}`)
		case "/3/movie/604":
			http.Error(w, `{}`, http.StatusNotFound)
		default:
			t.Errorf("unexpected %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})
	defer s.Close()
	now := time.Unix(1_800_000_000, 0)
	cat := NewCatalog(c)
	cat.Now = func() time.Time { return now }

	got, err := cat.SearchMovies(t.Context(), "Forge  Night", 2)
	if err != nil || len(got) != 2 || got[0].TMDBID != 11 || got[0].ReleaseDate != "2001-02-03" || got[0].Year() != 2001 || got[1].TMDBID != 13 {
		t.Fatalf("search: %+v %v", got, err)
	}
	if _, err := cat.SearchMovies(t.Context(), "forge night", 20); err != nil || calls.Load() != 1 {
		t.Fatalf("same query (different case and spacing) should be cached: calls=%d %v", calls.Load(), err)
	}
	now = now.Add(11 * time.Minute)
	if _, err := cat.SearchMovies(t.Context(), "Forge  Night", 20); err != nil || calls.Load() != 2 {
		t.Fatalf("expired entry should be refetched: calls=%d", calls.Load())
	}
	byID, err := cat.SearchMovies(t.Context(), "tmdb:603", 20)
	if err != nil || len(byID) != 1 || byID[0].Title != "Synthetic Matrix" {
		t.Fatalf("id lookup: %+v %v", byID, err)
	}
	if _, err := cat.MovieDetails(t.Context(), 603); err != nil || calls.Load() != 3 {
		t.Fatalf("details after id search should be cached: calls=%d", calls.Load())
	}
	none, err := cat.SearchMovies(t.Context(), "604", 20)
	if err != nil || len(none) != 0 {
		t.Fatalf("unknown id should be an empty result: %+v %v", none, err)
	}
	tv, err := cat.SearchSeries(t.Context(), "anvil", 20)
	if err != nil || len(tv) != 1 || tv[0].TMDBID != 21 || tv[0].Title != "Anvil Street" {
		t.Fatalf("series search: %+v %v", tv, err)
	}
}

func TestCatalogDoesNotCacheFailuresAndHonoursRateLimits(t *testing.T) {
	var calls atomic.Int32
	var status atomic.Int32
	status.Store(http.StatusTooManyRequests)
	c, s := server(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch int(status.Load()) {
		case http.StatusTooManyRequests:
			w.Header().Set("Retry-After", "1")
			http.Error(w, `{}`, http.StatusTooManyRequests)
		case http.StatusInternalServerError:
			http.Error(w, `{}`, http.StatusInternalServerError)
		default:
			fmt.Fprint(w, `{"results":[{"id":1,"title":"Back"}]}`)
		}
	})
	defer s.Close()
	cat := NewCatalog(c)
	if _, err := cat.SearchMovies(t.Context(), "x", 5); !errors.Is(err, ErrRateLimit) {
		t.Fatalf("429: %v", err)
	}
	// During the cooldown no request is sent at all.
	if _, err := cat.SearchMovies(t.Context(), "x", 5); !errors.Is(err, ErrRateLimit) || calls.Load() != 1 {
		t.Fatalf("cooldown: calls=%d %v", calls.Load(), err)
	}
	c.mu.Lock()
	c.cooldown = time.Time{}
	c.mu.Unlock()
	status.Store(http.StatusInternalServerError)
	if _, err := cat.SearchMovies(t.Context(), "x", 5); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("500: %v", err)
	}
	status.Store(http.StatusOK)
	if got, err := cat.SearchMovies(t.Context(), "x", 5); err != nil || len(got) != 1 {
		t.Fatalf("failures must not be cached: %+v %v", got, err)
	}

	bad, s2 := server(t, func(w http.ResponseWriter, r *http.Request) {})
	defer s2.Close()
	bad.token = "wrong"
	if _, err := NewCatalog(bad).SearchSeries(t.Context(), "x", 5); !errors.Is(err, ErrAuth) {
		t.Fatalf("auth: %v", err)
	}
}

func TestCatalogCacheIsBounded(t *testing.T) {
	c, s := server(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"results":[]}`)
	})
	defer s.Close()
	cat := NewCatalog(c)
	cat.MaxEntries = 3
	tick := time.Unix(0, 0)
	cat.Now = func() time.Time { tick = tick.Add(time.Second); return tick }
	for i := range 10 {
		if _, err := cat.SearchMovies(t.Context(), fmt.Sprintf("q%d", i), 5); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(cat.cache); n != 3 {
		t.Fatalf("cache size %d", n)
	}
}

func TestPreviewExactSeriesLoadsNoSeasonsAndNeverIncludesAdultResults(t *testing.T) {
	var calls atomic.Int32
	client, srv := server(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/3/tv/11":
			fmt.Fprint(w, `{"id":11,"name":"Fixture","poster_path":"/a.jpg","seasons":[{"season_number":1,"episode_count":5}]}`)
		case "/3/movie/11":
			fmt.Fprint(w, `{"id":11,"title":"Filtered","adult":true}`)
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})
	defer srv.Close()
	cat := NewCatalog(client)
	for _, q := range []string{"11", "tmdb:11"} {
		got, err := cat.Preview(t.Context(), "tv", q)
		if err != nil || len(got) != 1 || got[0].Poster != "/a.jpg" || calls.Load() != 1 {
			t.Fatalf("preview %+v %v, requests %d", got, err, calls.Load())
		}
	}
	if got, err := cat.Preview(t.Context(), "movie", "11"); err != nil || len(got) != 0 || calls.Load() != 2 {
		t.Fatalf("adult filter or identity cache isolation: %+v %v", got, err)
	}
}
