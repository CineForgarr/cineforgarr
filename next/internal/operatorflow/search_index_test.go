package operatorflow

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/indexers"
	"github.com/cineforgarr/cineforgarr/next/internal/newznab"
	"github.com/cineforgarr/cineforgarr/next/internal/secrets"
)

// The acquisition search adapter must not turn "every indexer is down"
// into an empty answer, which the movie and TV searches would record as
// no_eligible_release.
func TestSearchIndexReportsOutageInsteadOfNoRelease(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		status int
		want   newznab.ErrorKind
	}{
		{"indexer_down", http.StatusServiceUnavailable, newznab.ErrOutage},
		{"indexer_answers_empty", http.StatusOK, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const key = "fixture-indexer-credential"
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("apikey") != key {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				switch r.URL.Query().Get("t") {
				case "caps":
					fmt.Fprint(w, `<caps><searching><movie-search available="yes" supportedParams="q,tmdbid"/><tv-search available="yes" supportedParams="q,season,ep"/></searching></caps>`)
				default:
					if tc.status != http.StatusOK {
						w.WriteHeader(tc.status)
						return
					}
					fmt.Fprint(w, `<rss><channel></channel></rss>`)
				}
			}))
			defer srv.Close()
			dir := t.TempDir()
			store, err := acquire.Open(ctx, filepath.Join(dir, "app.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			vault, err := secrets.Open(filepath.Join(dir, "secrets.json"), "")
			if err != nil {
				t.Fatal(err)
			}
			if err := store.AddIndexer(ctx, acquire.IndexerConfig{Key: "one", Label: "one", Endpoint: srv.URL,
				CredentialSlot: "indexer-one", DailyLimit: 50, Priority: 1}); err != nil {
				t.Fatal(err)
			}
			if err := vault.Put("indexer-one", key); err != nil {
				t.Fatal(err)
			}
			fx := indexers.Fixtures{Registry: store, Credentials: vault}
			if d := fx.DiagnoseIndexer(ctx, "one", vault); d.Outcome != "ok" {
				t.Fatalf("probe: %+v", d)
			}
			if err := store.SetIndexerEnabled(ctx, "one", true); err != nil {
				t.Fatal(err)
			}
			idx := searchIndex{Fixtures: fx, book: newResultBook()}
			for _, call := range []func() error{
				func() error {
					_, err := idx.SearchMovie(ctx, newznab.SearchRequest{IDType: "tmdbid", ID: "603"})
					return err
				},
				func() error {
					season := 1
					_, err := idx.SearchTVPage(ctx, newznab.SearchRequest{Title: "Fixture Series", Season: &season})
					return err
				},
			} {
				err := call()
				var f *newznab.Fault
				switch {
				case tc.want == "" && err != nil:
					t.Fatalf("empty answer reported as error: %v", err)
				case tc.want != "" && (!errors.As(err, &f) || f.Kind != tc.want):
					t.Fatalf("got %v want %s", err, tc.want)
				}
			}
		})
	}
}
