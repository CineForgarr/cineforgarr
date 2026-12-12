package movies

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestTMDBFixtureBoundsAndNormalizesContract(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer synthetic-key" || r.URL.Query().Get("append_to_response") != "external_ids,alternative_titles" {
			t.Error("unexpected headers or metadata query")
		}
		switch r.URL.Path {
		case "/3/movie/10":
			fmt.Fprint(w, `{"id":10,"title":" Example ","original_title":"Example","release_date":"2050-02-01","poster_path":"/poster.jpg","external_ids":{"imdb_id":"tt1234567"},"alternative_titles":{"titles":[{"title":"Alternate"}]}}`)
		case "/3/movie/11":
			fmt.Fprint(w, `{"id":10,"title":"Wrong ID"}`)
		case "/3/movie/12":
			fmt.Fprint(w, `{"id":12,"title":"Unsafe poster","poster_path":"https://fixture.invalid/secret"}`)
		case "/3/movie/13":
			w.WriteHeader(http.StatusUnauthorized)
		case "/3/movie/14":
			w.WriteHeader(http.StatusTooManyRequests)
		default:
			t.Error("unexpected metadata endpoint")
		}
	}))
	defer server.Close()
	c, err := NewTMDBFixture(server.URL, "synthetic-key")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	m, err := c.MovieDetails(ctx, 10)
	if err != nil || m.Year() != 2050 || m.Title != "Example" || len(m.Aliases) != 1 || m.Aliases[0] != "Alternate" || m.IMDbID != "tt1234567" {
		t.Fatalf("metadata: %+v (%v)", m, err)
	}
	if r := (Record{Metadata: m, Monitored: true}); r.SearchEligibility(time.Now()) != "future_release" {
		t.Fatal("future movie eligible")
	}
	for id, want := range map[int64]error{11: ErrIdentityConflict, 12: ErrInvalidMetadata, 13: ErrMetadataAuth, 14: ErrMetadataRateLimit} {
		if _, err := c.MovieDetails(ctx, id); !errors.Is(err, want) {
			t.Errorf("ID %d: got %v expected %v", id, err, want)
		}
	}
	if _, err := NewTMDBFixture("https://fixture.invalid", "synthetic-key"); err == nil {
		t.Fatal("allowed external metadata endpoint")
	}
}
