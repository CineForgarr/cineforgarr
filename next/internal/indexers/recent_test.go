package indexers

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/secrets"
)

// The recent feed pass uses the same gates as a search: disabled and
// kind-disabled indexers get no request, one indexer's outage does not hide
// another's feed, and no request carries a query or identity.
func TestRecentFeedIsolatesFaultsAndSkipsIneligibleIndexers(t *testing.T) {
	ctx := context.Background()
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
	type fake struct {
		name, mode string
		priority   int
		calls      atomic.Int32
	}
	fleet := []*fake{{name: "down", mode: "outage", priority: 1}, {name: "ok", priority: 2}, {name: "off", priority: 3}}
	for _, f := range fleet {
		key := f.name + "-fixture-credential"
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			if q.Get("apikey") != key {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			switch q.Get("t") {
			case "caps":
				fmt.Fprint(w, `<caps><searching><movie-search available="yes" supportedParams="q,imdbid"/><tv-search available="yes" supportedParams="q,tvdbid,season,ep"/></searching></caps>`)
			case "movie", "tvsearch":
				f.calls.Add(1)
				for _, k := range []string{"q", "imdbid", "tmdbid", "tvdbid", "season", "ep"} {
					if q.Has(k) {
						t.Errorf("%s: feed request sent %s", f.name, k)
					}
				}
				if f.mode == "outage" {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				fmt.Fprint(w, `<rss xmlns:newznab="http://www.newznab.com/DTD/2010/feeds/attributes/"><channel><item><title>Fixture.Forge.2050.1080p.WEB-DL</title><guid>g1</guid><enclosure url="https://fixture.invalid/g1" length="100"/><newznab:attr name="tmdbid" value="900001"/></item></channel></rss>`)
			default:
				w.WriteHeader(http.StatusBadRequest)
			}
		}))
		defer s.Close()
		if err := store.AddIndexer(ctx, acquire.IndexerConfig{Key: f.name, Label: f.name, Endpoint: s.URL,
			CredentialSlot: "indexer-" + f.name, DailyLimit: 50, Priority: f.priority}); err != nil {
			t.Fatal(err)
		}
		if err := vault.Put("indexer-"+f.name, key); err != nil {
			t.Fatal(err)
		}
	}
	fx := Fixtures{Registry: store, Credentials: vault}
	for _, f := range fleet[:2] {
		if d := fx.DiagnoseIndexer(ctx, f.name, vault); d.Outcome != "ok" {
			t.Fatalf("probe %s: %+v", f.name, d)
		}
		if err := store.SetIndexerEnabled(ctx, f.name, true); err != nil {
			t.Fatal(err)
		}
	}
	res, err := fx.Recent(ctx, Movies, 50, 6, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Pages) != 1 || res.Pages[0].Indexer != "ok" || len(res.Pages[0].Results) != 1 || res.Pages[0].Results[0].Attributes["tmdbid"] != "900001" {
		t.Fatalf("pages: %+v", res.Pages)
	}
	if len(res.Failed) != 1 || res.Failed[0].Indexer != "down" {
		t.Fatalf("failed: %+v", res.Failed)
	}
	if len(res.Skipped) != 1 || res.Skipped[0] != (Skipped{"off", "disabled"}) || fleet[2].calls.Load() != 0 {
		t.Fatalf("disabled indexer contacted or not reported: %+v %d", res.Skipped, fleet[2].calls.Load())
	}
	// At 96 passes a day (15 minutes) both kinds cost 192 requests, more
	// than a quarter of the 50-request limit: nothing is contacted.
	before := fleet[1].calls.Load()
	res, err = fx.Recent(ctx, Movies, 50, 96, time.Now())
	if err != nil || len(res.Pages) != 0 || fleet[1].calls.Load() != before || len(res.Skipped) != 3 ||
		res.Skipped[1].Reason != "feed would use more than a quarter of the daily request limit" {
		t.Fatalf("quota guard: %+v %v calls=%d", res, err, fleet[1].calls.Load()-before)
	}
	// The bound is a quarter: 7 passes cost 14 requests, over 12.5.
	before = fleet[1].calls.Load()
	if res, err = fx.Recent(ctx, Movies, 50, 7, time.Now()); err != nil || len(res.Pages) != 0 || fleet[1].calls.Load() != before {
		t.Fatalf("quarter bound: %+v %v", res, err)
	}
	if _, err := fx.Recent(ctx, MediaKind("music"), 50, 6, time.Now()); err == nil {
		t.Fatal("unknown kind accepted")
	}
}
