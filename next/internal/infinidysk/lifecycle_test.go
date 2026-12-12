package infinidysk

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/newznab"
	"github.com/cineforgarr/cineforgarr/next/internal/release"
	"github.com/cineforgarr/cineforgarr/next/internal/search"
)

type fixtureVault struct{ refs map[string][]byte }

func (v *fixtureVault) Store(_ context.Context, r newznab.Result) (string, error) {
	ref := "fixture:" + r.ID
	v.refs[ref] = []byte(fixtureNZB)
	return ref, nil
}
func (v *fixtureVault) ResolveNZB(_ context.Context, ref string) ([]byte, error) {
	b, ok := v.refs[ref]
	if !ok {
		return nil, fmt.Errorf("fixture not found")
	}
	return b, nil
}

func TestDurableQueueUsesNewznabAndSABFixturesAcrossRestart(t *testing.T) {
	ctx := context.Background()
	mu := sync.Mutex{}
	adds, capabilities, searches, queueReads, historyReads := 0, 0, 0, 0, 0
	receipts := map[string]string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/indexer/api" {
			switch r.URL.Query().Get("t") {
			case "caps":
				mu.Lock()
				capabilities++
				mu.Unlock()
				fmt.Fprint(w, `<caps><searching><movie-search available="yes" supportedParams="q,tmdbid"/></searching></caps>`)
			case "movie":
				mu.Lock()
				searches++
				mu.Unlock()
				if id := r.URL.Query().Get("tmdbid"); id != "603" && id != "604" {
					t.Errorf("wrong movie query: %s", r.URL.RawQuery)
				}
				fmt.Fprint(w, `<rss><channel>
					<item><title>Fixture.Movie.2024.720p.WEB-DL</title><guid>low</guid><enclosure url="https://fixture.invalid/low?nzb=1" length="100"/></item>
					<item><title>Fixture.Movie.2024.1080p.WEB-DL.x265.English-GROUP</title><guid>high</guid><enclosure url="https://fixture.invalid/high?nzb=2" length="200"/></item>
				</channel></rss>`)
			default:
				t.Errorf("unexpected Newznab mode %q", r.URL.Query().Get("t"))
			}
			return
		}
		switch r.URL.Query().Get("mode") {
		case "addfile":
			mu.Lock()
			adds++
			mu.Unlock()
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				t.Errorf("multipart: %v", err)
				return
			}
			f, h, err := r.FormFile("name")
			if err != nil {
				t.Errorf("file: %v", err)
				return
			}
			f.Close()
			if !strings.HasPrefix(h.Filename, "cf-") {
				t.Errorf("unsafe filename %q", h.Filename)
			}
			mu.Lock()
			receipts[h.Filename] = "fixture-receipt"
			mu.Unlock()
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
		case "queue", "history":
			mu.Lock()
			if r.URL.Query().Get("mode") == "queue" {
				queueReads++
			} else {
				historyReads++
			}
			var slots []string
			for name, id := range receipts {
				slots = append(slots, fmt.Sprintf(`{"nzo_id":%q,"filename":%q}`, id, name))
			}
			mu.Unlock()
			fmt.Fprintf(w, `{"%s":{"slots":[%s]}}`, r.URL.Query().Get("mode"), strings.Join(slots, ","))
		default:
			t.Errorf("unexpected SAB mode %q", r.URL.Query().Get("mode"))
		}
	}))
	defer server.Close()
	indexer, err := newznab.New(server.URL+"/indexer/api", "fixture-indexer-key", newznab.Options{MaxResults: 10})
	if err != nil {
		t.Fatal(err)
	}
	sab, err := New(server.URL+"/sab/api", "fixture-sab-key", Options{})
	if err != nil {
		t.Fatal(err)
	}
	vault := &fixtureVault{refs: map[string][]byte{}}
	backend, err := NewBackend(sab, vault, progressFixture{})
	if err != nil {
		t.Fatal(err)
	}
	selector := &search.Selector{Indexer: indexer, References: vault, Limit: 10, Preferences: release.Preferences{QualityFallback: []string{"1080p", "720p"}},
		Identity: func(context.Context, string) (search.MovieIdentity, error) {
			return search.MovieIdentity{Title: "Fixture Movie", Year: 2024}, nil
		}}
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "app.sqlite")
	policy := acquire.Policy{DailyLimit: 1, MaxChecks: 3, Delay: time.Millisecond, CallTimeout: time.Second}
	store, err := acquire.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := acquire.NewServiceWithSearcher(store, backend, libraryFixture{}, selector, policy)
	if err != nil {
		t.Fatal(err)
	}
	first, _, err := store.Create(ctx, "tmdb:603", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Pause(ctx, true); err != nil {
		t.Fatal(err)
	}
	if worked, err := svc.Step(ctx); err != nil || worked {
		t.Fatalf("paused service worked=%v err=%v", worked, err)
	}
	if capabilities != 0 || adds != 0 {
		t.Fatal("paused admission performed external fixture operations")
	}
	if err := svc.Pause(ctx, false); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if worked, err := svc.Step(ctx); err != nil || !worked {
			t.Fatalf("search step=%v err=%v", worked, err)
		}
	}
	j, err := store.Get(ctx, first.ID)
	if err != nil || j.State != acquire.Selected || !strings.HasPrefix(j.Release, "fixture:sha256:") {
		t.Fatalf("selected intent=%+v err=%v", j, err)
	}
	if !strings.Contains(j.Release, "sha256:") || strings.Contains(j.Release, "fixture.invalid") {
		t.Fatalf("unsafe persisted reference %q", j.Release)
	}
	if worked, err := svc.Step(ctx); err != nil || !worked {
		t.Fatalf("submission step=%v err=%v", worked, err)
	}
	j, err = store.Get(ctx, first.ID)
	if err != nil || j.State != acquire.Uncertain {
		t.Fatalf("lost response state=%+v err=%v", j, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	store, err = acquire.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	svc, err = acquire.NewServiceWithSearcher(store, backend, libraryFixture{}, selector, policy)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Pause(ctx, true); err != nil {
		t.Fatal(err)
	}
	if worked, err := svc.Step(ctx); err != nil || !worked {
		t.Fatalf("paused reconciliation worked=%v err=%v", worked, err)
	}
	j, err = store.Get(ctx, first.ID)
	if err != nil || j.State != acquire.Accepted || j.Receipt != "fixture-receipt" {
		t.Fatalf("recovered intent=%+v err=%v", j, err)
	}
	second, _, err := store.Create(ctx, "tmdb:604", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	secondNow, err := store.Get(ctx, second.ID)
	if err != nil || secondNow.State != acquire.Requested {
		t.Fatalf("pause failed for new work: %+v %v", secondNow, err)
	}
	if worked, err := svc.Step(ctx); err != nil || !worked {
		t.Fatalf("pause must permit post-write observation step %v %v", worked, err)
	}
	if adds != 1 {
		t.Fatalf("duplicate addfile: %d", adds)
	}
	if err := svc.Pause(ctx, false); err != nil {
		t.Fatal(err)
	}

	// A second search can proceed but its submission cannot exceed the one-item
	// UTC budget; this never retries or replays the first uncertain write.
	for range 8 {
		secondNow, err = store.Get(ctx, second.ID)
		if err != nil {
			t.Fatal(err)
		}
		if secondNow.State == acquire.Selected {
			break
		}
		if _, err := svc.Step(ctx); err != nil {
			t.Fatal(err)
		}
	}
	secondNow, err = store.Get(ctx, second.ID)
	if err != nil || secondNow.State != acquire.Selected {
		t.Fatalf("second selection=%+v %v", secondNow, err)
	}
	for range 20 {
		secondNow, err = store.Get(ctx, second.ID)
		if err != nil {
			t.Fatal(err)
		}
		if secondNow.Failure == acquire.Budget {
			break
		}
		if _, err := svc.Step(ctx); err != nil {
			t.Fatal(err)
		}
	}
	secondNow, err = store.Get(ctx, second.ID)
	if err != nil || secondNow.State != acquire.Selected || secondNow.Failure != acquire.Budget {
		t.Fatalf("budget state=%+v %v", secondNow, err)
	}
	reservations, err := store.ReservationsUsed(ctx, time.Now().UTC().Format(time.DateOnly))
	if err != nil {
		t.Fatal(err)
	}
	if reservations != 1 {
		t.Fatalf("budget reservation count=%d", reservations)
	}
	mu.Lock()
	defer mu.Unlock()
	if adds != 1 || capabilities != 2 || searches != 2 || queueReads != 1 || historyReads != 1 {
		t.Fatalf("fixture calls add=%d caps=%d search=%d queue=%d history=%d", adds, capabilities, searches, queueReads, historyReads)
	}
}
