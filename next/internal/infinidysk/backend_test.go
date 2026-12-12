package infinidysk

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
)

type resolverFixture struct{}

func (resolverFixture) ResolveNZB(context.Context, string) ([]byte, error) {
	return []byte(fixtureNZB), nil
}

type progressFixture struct{}

func (progressFixture) ReadProgress(context.Context, Receipt) (acquire.Progress, error) {
	return acquire.Progress{}, nil
}

type libraryFixture struct{}

func (libraryFixture) Publish(context.Context, string) error { return nil }
func (libraryFixture) Notify(context.Context, string) error  { return nil }
func (libraryFixture) Supports(acquire.EvidenceKind) bool    { return false }
func (libraryFixture) Observe(context.Context, string, acquire.EvidenceKind) (acquire.Evidence, error) {
	return acquire.Evidence{}, nil
}

func TestLostAddfileResponseSurvivesRestartWithoutReplay(t *testing.T) {
	var mu sync.Mutex
	var uploaded string
	addCalls, queueCalls := 0, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("mode") {
		case "addfile":
			mu.Lock()
			addCalls++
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
			_ = f.Close()
			mu.Lock()
			uploaded = h.Filename
			mu.Unlock()
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
		case "queue":
			mu.Lock()
			queueCalls++
			name := uploaded
			mu.Unlock()
			fmt.Fprintf(w, `{"queue":{"slots":[{"nzo_id":"fixture-receipt-1","filename":%q}]}}`, name)
		case "history":
			fmt.Fprint(w, `{"history":{"slots":[]}}`)
		default:
			t.Errorf("unexpected mode %q", r.URL.Query().Get("mode"))
		}
	}))
	defer srv.Close()
	c, err := New(srv.URL+"/api", "fixture-secret", Options{})
	if err != nil {
		t.Fatal(err)
	}
	backend, err := NewBackend(c, resolverFixture{}, progressFixture{})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	dbPath := dir + "/state.sqlite"
	ctx := context.Background()
	store, err := acquire.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := acquire.NewService(store, backend, libraryFixture{}, acquire.Policy{DailyLimit: 2, MaxChecks: 5, Delay: time.Millisecond, CallTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	j, _, err := store.Create(ctx, "tmdb:9876", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err = svc.Step(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = svc.Step(ctx); err != nil {
		t.Fatalf("uncertain transition: %v", err)
	}
	j, err = store.Get(ctx, j.ID)
	if err != nil || j.State != acquire.Uncertain || j.Key == "" {
		t.Fatalf("state after lost response: %+v err=%v", j, err)
	}
	if err = store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = acquire.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	svc, err = acquire.NewService(store, backend, libraryFixture{}, acquire.Policy{DailyLimit: 2, MaxChecks: 5, Delay: time.Millisecond, CallTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if worked, e := svc.Step(ctx); e != nil || !worked {
		t.Fatalf("reconcile worked=%v err=%v", worked, e)
	}
	j, err = store.Get(ctx, j.ID)
	if err != nil || j.State != acquire.Accepted || j.Receipt != "fixture-receipt-1" {
		t.Fatalf("reconciled intent=%+v err=%v", j, err)
	}
	mu.Lock()
	gotAdds, gotQueue := addCalls, queueCalls
	mu.Unlock()
	if gotAdds != 1 || gotQueue != 1 {
		t.Fatalf("unsafe replay: addfile calls=%d queue calls=%d", gotAdds, gotQueue)
	}
}
