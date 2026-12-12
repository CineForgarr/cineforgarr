package newznab

import (
	"context"
	"net/http"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
)

func TestRequestLedgerStopsRequestsDuringPersistedRateLimit(t *testing.T) {
	ctx := context.Background()
	store, err := acquire.Open(ctx, filepath.Join(t.TempDir(), "app.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var calls atomic.Int32
	c, srv := local(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusTooManyRequests)
	}), Options{IndexerKey: "fixture-a", DailyLimit: 10, Ledger: store})
	defer srv.Close()
	for range 2 {
		_, e := c.Capabilities(ctx)
		if f, ok := e.(*Fault); !ok || f.Kind != ErrRate || f.RetryAfter <= 0 || f.RetryAfter > time.Minute {
			t.Fatalf("rate limit: %v", e)
		}
	}
	events, err := store.IndexerHistory(ctx, "fixture-a", 5)
	if err != nil || calls.Load() != 1 || len(events) != 1 || events[0].Outcome != "rate_limit" || events[0].Mode != "caps" {
		t.Fatalf("calls=%d events=%+v err=%v", calls.Load(), events, err)
	}
}
