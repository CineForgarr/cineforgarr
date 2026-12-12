package indexers

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/newznab"
	"github.com/cineforgarr/cineforgarr/next/internal/secrets"
)

// modeIndexer answers capability probes normally but fails searches in a
// chosen way, so one indexer's fault can be isolated from the others.
type modeIndexer struct {
	key, mode, items string
	searches         atomic.Int32
}

func (m *modeIndexer) serve() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("apikey") != m.key {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Query().Get("t") {
		case "caps":
			fmt.Fprint(w, `<caps><searching><movie-search available="yes" supportedParams="q"/><tv-search available="yes" supportedParams="q,season,ep"/></searching></caps>`)
		case "movie":
			m.searches.Add(1)
			switch m.mode {
			case "outage":
				w.WriteHeader(http.StatusServiceUnavailable)
			case "malformed":
				fmt.Fprint(w, `<rss><channel><item><title>Film.2020`)
			case "rate":
				w.WriteHeader(http.StatusTooManyRequests)
			case "rate-retry":
				w.Header().Set("Retry-After", "120")
				w.WriteHeader(http.StatusTooManyRequests)
			default:
				fmt.Fprintf(w, `<rss><channel>%s</channel></rss>`, m.items)
			}
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
}

func TestMultiIndexerIsolatesFaultsAndBoundsFanout(t *testing.T) {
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
	ok := item("x1", "Film.2020.1080p.WEB-DL", 1000)
	fleet := []struct {
		name     string
		priority int
		ix       *modeIndexer
	}{
		{"down", 1, &modeIndexer{mode: "outage"}},
		{"broken", 2, &modeIndexer{mode: "malformed"}},
		// Equal priority: key order decides. Same title at a different
		// size is a different release; same title and size is a duplicate.
		{"b-ok", 3, &modeIndexer{items: ok + item("x2", "Film.2020.1080p.WEB-DL", 1001)}},
		{"a-ok", 3, &modeIndexer{items: ok}},
		{"c-ok", 4, &modeIndexer{items: item("x3", "Film.2020.720p.WEB-DL", 700)}},
		{"d-ok", 4, &modeIndexer{items: ok}},
		{"e-over", 5, &modeIndexer{items: item("x4", "Film.2020.2160p.WEB-DL", 9000)}},
	}
	for _, f := range fleet {
		f.ix.key = f.name + "-fixture-credential"
		s := f.ix.serve()
		defer s.Close()
		if err := store.AddIndexer(ctx, acquire.IndexerConfig{Key: f.name, Label: f.name, Endpoint: s.URL,
			CredentialSlot: "indexer-" + f.name, DailyLimit: 50, Priority: f.priority}); err != nil {
			t.Fatal(err)
		}
		if err := vault.Put("indexer-"+f.name, f.ix.key); err != nil {
			t.Fatal(err)
		}
	}
	fx := Fixtures{Registry: store, Credentials: vault}
	for _, f := range fleet {
		if d := fx.DiagnoseIndexer(ctx, f.name, vault); d.Outcome != "ok" {
			t.Fatalf("probe %s: %+v", f.name, d)
		}
		if err := store.SetIndexerEnabled(ctx, f.name, true); err != nil {
			t.Fatal(err)
		}
	}

	res, err := fx.Search(ctx, Movies, newznab.SearchRequest{Title: "Film 2020"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	failed := map[string]string{}
	for _, f := range res.Failed {
		failed[f.Indexer] = f.Reason
	}
	if len(failed) != 2 || failed["down"] != string(newznab.ErrOutage) || failed["broken"] != string(newznab.ErrMalformed) {
		t.Fatalf("fault classification: %+v", res.Failed)
	}
	var got []string
	for _, r := range res.Results {
		got = append(got, fmt.Sprintf("%s:%s:%d", r.Indexer, r.Result.Title, r.Result.SizeBytes))
	}
	want := "a-ok:Film.2020.1080p.WEB-DL:1000,b-ok:Film.2020.1080p.WEB-DL:1001,c-ok:Film.2020.720p.WEB-DL:700"
	if strings.Join(got, ",") != want || res.Duplicates != 2 {
		t.Fatalf("results %v dup=%d", got, res.Duplicates)
	}
	// Six searches were attempted, counting the two that failed; the
	// seventh eligible indexer is skipped without any request.
	last := fleet[len(fleet)-1].ix
	if last.searches.Load() != 0 || len(res.Skipped) != 1 || res.Skipped[0] != (Skipped{"e-over", "search fan-out limit reached"}) {
		t.Fatalf("fan-out bound: skipped=%+v searches=%d", res.Skipped, last.searches.Load())
	}
	for _, f := range fleet[:len(fleet)-1] {
		if f.ix.searches.Load() == 0 {
			t.Fatalf("%s was not searched", f.name)
		}
	}

	// A cancelled caller stops the search instead of reporting partial
	// results as a complete answer.
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := fx.Search(cancelled, Movies, newznab.SearchRequest{Title: "Film 2020"}, time.Now()); err == nil {
		t.Fatal("cancelled search returned success")
	}
	if _, err := fx.Search(ctx, "music", newznab.SearchRequest{Title: "Film 2020"}, time.Now()); err == nil {
		t.Fatal("accepted an unknown media kind")
	}
}
