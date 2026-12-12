package operatorflow

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/indexers"
	"github.com/cineforgarr/cineforgarr/next/internal/release"
	"github.com/cineforgarr/cineforgarr/next/internal/scheduler"
	"github.com/cineforgarr/cineforgarr/next/internal/secrets"
)

func TestTVPlannerSkipsCooledReleaseAndDoesNotDuplicateTheReplacement(t *testing.T) {
	for _, haveAlternative := range []bool{true, false} {
		t.Run(fmt.Sprintf("alternative=%t", haveAlternative), func(t *testing.T) {
			ctx := t.Context()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Query().Get("t") {
				case "caps":
					fmt.Fprint(w, `<caps><searching><tv-search available="yes" supportedParams="tvdbid,season,ep"/></searching></caps>`)
				case "tvsearch":
					fmt.Fprint(w, `<rss><channel><item><title>Fixture.Series.S01E02.1080p.WEB-DL</title><guid>best</guid><enclosure url="https://fixture.invalid/best"/></item>`)
					if haveAlternative {
						fmt.Fprint(w, `<item><title>Fixture.Series.S01E02.720p.WEB-DL</title><guid>next</guid><enclosure url="https://fixture.invalid/next"/></item>`)
					}
					fmt.Fprint(w, "</channel></rss>")
				default:
					t.Errorf("unexpected fixture request: %s", r.URL.Query().Get("t"))
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			defer server.Close()
			dir := t.TempDir()
			f, store, _, batch, ref := prefetchFlowIn(t, dir, nil)
			f.root = "tv"
			f.fixture = nil // use the injected catalog identity; transport stays synthetic
			vault, err := secrets.Open(filepath.Join(t.TempDir(), "fixture-vault.json"), "")
			if err != nil {
				t.Fatal(err)
			}
			f.indexers = indexers.Fixtures{Registry: store, Credentials: vault}
			for _, err := range []error{
				store.FailTVBatchUnsubmitted(ctx, batch, ref, "fixture seed closed", time.Hour, time.Now()),
				vault.Put("indexer-fixture", "synthetic-key"),
				store.AddIndexer(ctx, acquire.IndexerConfig{Key: "fixture", Label: "Fixture", Endpoint: server.URL, CredentialSlot: "indexer-fixture", DailyLimit: 30}),
				store.SaveProfile(ctx, release.Profile{Key: "hd", Label: "HD", Selection: release.Preferences{QualityFallback: []string{"1080p", "720p"}}}),
			} {
				if err != nil {
					t.Fatal(err)
				}
			}
			if d := f.indexers.DiagnoseIndexer(ctx, "fixture", vault); d.Outcome != "ok" {
				t.Fatalf("probe: %+v", d)
			}
			if err := store.SetIndexerEnabled(ctx, "fixture", true); err != nil {
				t.Fatal(err)
			}
			offers, err := f.Preview(ctx, "series", prefetchSeries, 1, 2)
			if err != nil || len(offers.Ranked) == 0 || offers.Ranked[0].Quality.Value != "1080p" {
				t.Fatalf("preview: %+v %v", offers, err)
			}
			bestRef, err := f.refs.Ref(ctx, "t", prefetchSeries, 2, offers.Ranked[0].ID)
			if err != nil {
				t.Fatal(err)
			}
			failed, err := store.ReserveOperatorTV(ctx, prefetchSeries, 1, []int64{7502}, bestRef, offers.Ranked[0].Candidate, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			work, ok := pendingWork(t, store, time.Now().Add(time.Second))
			if !ok || work.Batch != failed {
				t.Fatalf("selected batch missing: %+v", work)
			}
			now := time.Now()
			if err := store.FailTVBatchUnsubmitted(ctx, failed, work.Ref, "fixture definitive failure", time.Hour, now); err != nil {
				t.Fatal(err)
			}
			// Stop after the definitive failure transaction, before any
			// worker bookkeeping. Fresh state must not keep the batch queued.
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			store, err = acquire.Open(ctx, filepath.Join(dir, "app.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			f.store, f.indexers.Registry, f.book = store, store, newResultBook()
			task := scheduler.Task{Subject: fmt.Sprintf("tv:%d:s01", prefetchSeries), Library: f.root}
			out := f.TVHandler(ctx, task)
			if !haveAlternative {
				if out.Result != scheduler.Deferred || out.Detail != "waiting for release cooldown" || !out.Until.Equal(now.Truncate(time.Millisecond).Add(time.Hour)) {
					t.Fatalf("cooldown should not spend retry attempts: %+v", out)
				}
				if w, ok := pendingWork(t, store, now.Add(time.Second)); ok {
					t.Fatalf("cooled release was reserved again: %+v", w)
				}
				return
			}
			if out.Result != scheduler.Deferred {
				t.Fatalf("expected durable handoff: %+v", out)
			}
			w, ok := pendingWork(t, store, now.Add(time.Second))
			wantRef, _ := f.refs.Peek("t", prefetchSeries, 2, offers.Ranked[1].ID)
			if !ok || w.Batch == failed || w.Ref != wantRef {
				t.Fatalf("expected next candidate: %+v %v (wanted %q)", w, ok, wantRef)
			}
			_ = f.TVHandler(ctx, task)
			if rows, err := store.OperatorAcquisitions(ctx); err != nil || len(rows) != 3 {
				t.Fatalf("duplicate batch or missing history: %+v %v", rows, err)
			}
		})
	}
}
