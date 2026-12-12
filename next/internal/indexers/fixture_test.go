package indexers

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/newznab"
)

type secretsFunc func(context.Context, string) (string, error)

func (f secretsFunc) ResolveIndexerKey(ctx context.Context, slot string) (string, error) {
	return f(ctx, slot)
}

func TestRegisteredIndexerLifecycleUsesOnlyFixtureAndDurableQuota(t *testing.T) {
	ctx := context.Background()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Query().Get("apikey") != "synthetic-key" {
			t.Error("wrong credential slot used")
		}
		switch r.URL.Query().Get("t") {
		case "caps":
			fmt.Fprint(w, `<caps><searching><movie-search available="yes" supportedParams="q"/></searching></caps>`)
		case "movie":
			fmt.Fprint(w, `<rss><channel><item><title>Fixture.1080p.WEB-DL</title><guid>release</guid><enclosure url="https://fixture.invalid/file"/></item></channel></rss>`)
		default:
			t.Error("unsupported fixture operation")
		}
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "registry.sqlite")
	store, err := acquire.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if store != nil {
			store.Close()
		}
	}()
	cfg := acquire.IndexerConfig{Key: "indexer-a", Label: "Fixture", Endpoint: server.URL, CredentialSlot: "slot-a", DailyLimit: 3}
	if err := store.AddIndexer(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	f := Fixtures{Registry: store, Credentials: secretsFunc(func(_ context.Context, slot string) (string, error) {
		if slot != "slot-a" {
			t.Errorf("unexpected slot %q", slot)
		}
		return "synthetic-key", nil
	})}
	req := newznab.SearchRequest{Title: "Fixture"}
	if _, err := f.SearchMoviePage(ctx, cfg.Key, req); err == nil || calls.Load() != 0 {
		t.Fatalf("disabled fixture searched: %v, calls %d", err, calls.Load())
	}
	if caps, err := f.TestConnection(ctx, cfg.Key); err != nil || !caps.MovieSearch {
		t.Fatalf("connection test: %+v %v", caps, err)
	}
	if err := store.SetIndexerEnabled(ctx, cfg.Key, true); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = acquire.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	f.Registry = store
	if page, err := f.SearchMoviePage(ctx, cfg.Key, req); err != nil || len(page.Results) != 1 {
		t.Fatalf("after restart: %+v %v", page, err)
	}
	// The recorded probe is reused, so each search costs one request.
	if _, err := f.SearchMoviePage(ctx, cfg.Key, req); err != nil || calls.Load() != 3 {
		t.Fatalf("second search: %v, calls %d", err, calls.Load())
	}
	if _, err := f.SearchMoviePage(ctx, cfg.Key, req); err == nil || calls.Load() != 3 {
		t.Fatalf("quota bypass: %v, calls %d", err, calls.Load())
	}
}

func TestFixtureTestRefusesExternalTargetBeforeResolvingSecret(t *testing.T) {
	ctx := context.Background()
	store, err := acquire.Open(ctx, filepath.Join(t.TempDir(), "registry.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	cfg := acquire.IndexerConfig{Key: "indexer-b", Label: "Outside fixture", Endpoint: "https://fixture.invalid/api", CredentialSlot: "slot-b", DailyLimit: 1}
	if err := store.AddIndexer(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	f := Fixtures{Registry: store, Credentials: secretsFunc(func(context.Context, string) (string, error) {
		t.Error("non-loopback fixture requested resolution of credential")
		return "", nil
	})}
	if _, err := f.TestConnection(ctx, cfg.Key); err == nil {
		t.Fatal("simulated connection allowed non-loopback endpoint")
	}
}
