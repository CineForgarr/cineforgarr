package tmdb

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
)

func TestFeedEndpointsFollowTheV3Reference(t *testing.T) {
	c, s := server(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch r.URL.Path {
		case "/3/trending/movie/week":
			fmt.Fprint(w, `{"page":1,"total_pages":500,"results":[{"id":1,"title":"One","release_date":"2024-01-01","vote_average":7.1,"vote_count":10,"genre_ids":[18]},{"id":2,"title":"Adult","adult":true},{"id":3,"media_type":"person","name":"Someone"}]}`)
		case "/3/movie/popular":
			if q.Get("region") != "GB" {
				t.Errorf("region %q", r.URL.RawQuery)
			}
			fmt.Fprint(w, `{"page":2,"total_pages":3,"results":[{"id":4,"title":"Four"}]}`)
		case "/3/tv/top_rated":
			if q.Has("region") {
				t.Errorf("region sent to a TV chart")
			}
			fmt.Fprint(w, `{"page":1,"total_pages":1,"results":[{"id":5,"name":"Five","first_air_date":"2020-02-02"}]}`)
		case "/3/discover/tv":
			want := map[string]string{"with_watch_providers": "8|9", "watch_region": "US", "with_watch_monetization_types": "flatrate",
				"with_genres": "16|10762", "without_genres": "27", "vote_average.gte": "7.0", "sort_by": "first_air_date.desc", "include_adult": "false"}
			for k, v := range want {
				if q.Get(k) != v {
					t.Errorf("%s=%q want %q", k, q.Get(k), v)
				}
			}
			fmt.Fprint(w, `{"page":1,"total_pages":1,"results":[]}`)
		case "/3/list/42":
			fmt.Fprint(w, `{"name":" Picks ","items":[{"id":6,"media_type":"movie","title":"Six"},{"id":7,"media_type":"tv","name":"Seven"},{"id":8,"title":"No type"}]}`)
		case "/3/watch/providers/movie":
			if q.Get("watch_region") != "US" {
				t.Errorf("providers query %q", r.URL.RawQuery)
			}
			fmt.Fprint(w, `{"results":[{"provider_id":9,"provider_name":"Second","display_priority":2},{"provider_id":8,"provider_name":"First","display_priority":1},{"provider_id":0,"provider_name":"Bad"}]}`)
		case "/3/movie/top_rated":
			fmt.Fprint(w, `{"page":7,"total_pages":9,"results":[]}`)
		default:
			http.NotFound(w, r)
		}
	})
	defer s.Close()
	ctx := context.Background()
	p, err := c.Trending(ctx, "movie", "week", 1)
	if err != nil || len(p.Items) != 1 || p.Items[0].Title != "One" || p.TotalPages != maxFeedPage {
		t.Fatalf("trending %+v err=%v", p, err)
	}
	if p, err = c.Chart(ctx, "movie", "popular", "GB", 2); err != nil || p.Items[0].ID != 4 {
		t.Fatalf("chart %+v err=%v", p, err)
	}
	if p, err = c.Chart(ctx, "tv", "top_rated", "GB", 1); err != nil || p.Items[0].Title != "Five" || p.Items[0].Media != "tv" {
		t.Fatalf("tv chart %+v err=%v", p, err)
	}
	if _, err = c.Discover(ctx, "tv", DiscoverQuery{Providers: []int64{8, 9}, Region: "US", Monetization: "flatrate", Genres: []int{16, 10762},
		WithoutGenres: []int{27}, MinRating: 7, SortBy: "primary_release_date.desc"}, 1); err != nil {
		t.Fatal(err)
	}
	name, items, err := c.ListItems(ctx, 42)
	if err != nil || name != "Picks" || len(items) != 2 || items[1].Media != "tv" {
		t.Fatalf("list %q %+v err=%v", name, items, err)
	}
	providers, err := c.WatchProviders(ctx, "movie", "US")
	if err != nil || len(providers) != 2 || providers[0].Name != "First" {
		t.Fatalf("providers %+v err=%v", providers, err)
	}
	if _, err := c.Chart(ctx, "movie", "top_rated", "", 1); !errors.Is(err, ErrContract) {
		t.Fatalf("page mismatch err=%v", err)
	}
	for _, bad := range []func() error{
		func() error { _, err := c.Trending(ctx, "person", "week", 1); return err },
		func() error { _, err := c.Chart(ctx, "movie", "latest", "", 1); return err },
		func() error { _, err := c.Chart(ctx, "movie", "popular", "gb", 1); return err },
		func() error { _, err := c.Trending(ctx, "movie", "week", maxFeedPage+1); return err },
		func() error {
			_, err := c.Discover(ctx, "movie", DiscoverQuery{Providers: []int64{8}}, 1)
			return err
		},
		func() error { _, err := c.Discover(ctx, "movie", DiscoverQuery{SortBy: "title; drop"}, 1); return err },
		func() error { _, err := c.WatchProviders(ctx, "movie", "USA"); return err },
	} {
		if bad() == nil {
			t.Fatal("invalid feed request accepted")
		}
	}
}
