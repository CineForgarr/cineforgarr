package indexers

import (
	"context"
	"encoding/json"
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

type fixtureIndexer struct {
	key      string
	items    string
	rate     atomic.Bool
	calls    atomic.Int32
	searches atomic.Int32
}

func (fi *fixtureIndexer) serve(t *testing.T) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fi.calls.Add(1)
		if r.URL.Query().Get("apikey") != fi.key {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Query().Get("t") {
		case "caps":
			fmt.Fprint(w, `<caps><searching><movie-search available="yes" supportedParams="q,imdbid"/><tv-search available="yes" supportedParams="q,season,ep"/></searching></caps>`)
		case "movie", "tvsearch":
			fi.searches.Add(1)
			if fi.rate.Load() {
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			fmt.Fprintf(w, `<rss><channel>%s</channel></rss>`, fi.items)
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
}

func item(guid, title string, size int64) string {
	return fmt.Sprintf(`<item><title>%s</title><guid>%s</guid><enclosure url="https://fixture.invalid/%s" length="%d"/></item>`, title, guid, guid, size)
}

func TestMultiIndexerManagementOffline(t *testing.T) {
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
	alpha := &fixtureIndexer{key: "alpha-secret-key", items: item("a1", "Film.2020.1080p.WEB-DL", 1000) + item("a2", "Film.2020.2160p.WEB-DL", 4000)}
	beta := &fixtureIndexer{key: "beta-secret-key", items: item("b1", "film 2020 1080p web dl", 1000) + item("b2", "Film.2020.720p.HDTV", 500)}
	tvOnly := &fixtureIndexer{key: "tv-secret-key", items: item("c1", "Show.S01E01.1080p", 900)}
	var servers []*httptest.Server
	for _, fi := range []*fixtureIndexer{alpha, beta, tvOnly} {
		s := fi.serve(t)
		servers = append(servers, s)
		defer s.Close()
	}
	configs := []acquire.IndexerConfig{
		{Key: "alpha", Label: "Alpha", Endpoint: servers[0].URL, CredentialSlot: "indexer-alpha", DailyLimit: 50, Priority: 10, RateLimitCooldownS: 300},
		{Key: "beta", Label: "Beta", Endpoint: servers[1].URL, CredentialSlot: "indexer-beta", DailyLimit: 50, Priority: 20, MovieSearch: true, AuthCooldownS: 120},
		{Key: "gamma", Label: "Gamma", Endpoint: servers[2].URL, CredentialSlot: "indexer-gamma", DailyLimit: 50, Priority: 5, TVSearch: true},
		{Key: "delta", Label: "Delta", Endpoint: servers[2].URL, CredentialSlot: "indexer-delta", DailyLimit: 50, Priority: 1},
	}
	for _, c := range configs {
		if err := store.AddIndexer(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	for slot, v := range map[string]string{"indexer-alpha": alpha.key, "indexer-beta": beta.key, "indexer-gamma": tvOnly.key, "indexer-delta": "delta-secret"} {
		if err := vault.Put(slot, v); err != nil {
			t.Fatal(err)
		}
	}
	f := Fixtures{Registry: store, Credentials: vault}
	for _, key := range []string{"alpha", "beta", "gamma"} {
		if d := f.DiagnoseIndexer(ctx, key, vault); !d.Reachable || d.Outcome != "ok" {
			t.Fatalf("diagnose %s: %+v", key, d)
		}
		if caps, err := store.IndexerCapabilitiesFor(ctx, key); err != nil || !caps.MovieSearch || caps.ProbedAt == 0 {
			t.Fatalf("capabilities for %s not recorded: %+v %v", key, caps, err)
		}
		if err := store.SetIndexerEnabled(ctx, key, true); err != nil {
			t.Fatal(err)
		}
	}

	now := time.Now()
	movies, err := f.Search(ctx, Movies, newznab.SearchRequest{Title: "Film 2020"}, now)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range movies.Results {
		got = append(got, r.Indexer+":"+r.Result.Title)
	}
	if strings.Join(got, ",") != "alpha:Film.2020.1080p.WEB-DL,alpha:Film.2020.2160p.WEB-DL,beta:Film.2020.720p.HDTV" || movies.Duplicates != 1 {
		t.Fatalf("priority/dedup order: %v dup=%d", got, movies.Duplicates)
	}
	skipped := map[string]string{}
	for _, s := range movies.Skipped {
		skipped[s.Indexer] = s.Reason
	}
	if skipped["delta"] != "disabled" || !strings.HasPrefix(skipped["gamma"], "not enabled") || tvOnly.searches.Load() != 0 {
		t.Fatalf("skips: %+v gamma searches=%d", movies.Skipped, tvOnly.searches.Load())
	}
	tv, err := f.Search(ctx, Television, newznab.SearchRequest{Title: "Show", Season: new(1), Episode: new(1)}, now)
	if err != nil || len(tv.Results) < 1 || tv.Results[0].Indexer != "gamma" {
		t.Fatalf("tv search priority: %+v %v", tv, err)
	}
	for _, s := range tv.Skipped {
		if s.Indexer == "beta" && !strings.HasPrefix(s.Reason, "not enabled") {
			t.Fatalf("movie-only indexer used for tv: %+v", s)
		}
	}

	// Credential replacement with a wrong value: beta fails authentication,
	// alpha's results survive, and beta's configured auth cooldown applies.
	if err := vault.Put("indexer-beta", "beta-wrong-key"); err != nil {
		t.Fatal(err)
	}
	movies, err = f.Search(ctx, Movies, newznab.SearchRequest{Title: "Film 2020"}, time.Now())
	if err != nil || len(movies.Results) != 2 || len(movies.Failed) != 1 || movies.Failed[0] != (Skipped{"beta", "authentication"}) {
		t.Fatalf("isolation after auth failure: %+v %v", movies, err)
	}
	until, err := store.IndexerCooldown(ctx, "beta", time.Now())
	if err != nil || until.IsZero() || time.Until(until) < 100*time.Second || time.Until(until) > 121*time.Second {
		t.Fatalf("auth cooldown not taken from config: %v %v", until, err)
	}
	before := beta.calls.Load()
	movies, _ = f.Search(ctx, Movies, newznab.SearchRequest{Title: "Film 2020"}, time.Now())
	if beta.calls.Load() != before {
		t.Fatal("cooling indexer was contacted")
	}
	if err := store.ClearIndexerCooldown(ctx, "beta"); err != nil {
		t.Fatal(err)
	}
	d := f.DiagnoseIndexer(ctx, "beta", vault)
	encoded, _ := json.Marshal(d)
	if d.Outcome != "authentication" || d.Reachable || strings.Contains(string(encoded), "beta-wrong-key") || strings.Contains(string(encoded), "secret") {
		t.Fatalf("auth diagnosis: %s", encoded)
	}
	if err := vault.Put("indexer-beta", beta.key); err != nil {
		t.Fatal(err)
	}
	if err := store.ClearIndexerCooldown(ctx, "beta"); err != nil {
		t.Fatal(err)
	}
	if d := f.DiagnoseIndexer(ctx, "beta", vault); d.Outcome != "ok" {
		t.Fatalf("after credential replacement: %+v", d)
	}

	// Rate limiting without Retry-After uses the configured cooldown.
	alpha.rate.Store(true)
	movies, err = f.Search(ctx, Movies, newznab.SearchRequest{Title: "Film 2020"}, time.Now())
	if err != nil || len(movies.Failed) != 1 || movies.Failed[0].Reason != "rate_limit" || len(movies.Results) != 2 {
		t.Fatalf("rate limit isolation: %+v %v", movies, err)
	}
	until, _ = store.IndexerCooldown(ctx, "alpha", time.Now())
	if time.Until(until) < 290*time.Second || time.Until(until) > 301*time.Second {
		t.Fatalf("rate cooldown: %v", time.Until(until))
	}

	stats, err := store.IndexerStats(ctx, "alpha", 7, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	// Every search also performs a capability request; only search
	// responses carry result counts.
	if stats.Requests != int(alpha.calls.Load()) || stats.Successes != stats.Requests-1 || stats.RateLimits != 1 ||
		stats.ResultsTotal != 2*int(alpha.searches.Load()-1) || stats.CooldownUntil == 0 || stats.Reliability <= 0 || stats.Reliability >= 1 {
		t.Fatalf("alpha stats: %+v", stats)
	}
	betaStats, _ := store.IndexerStats(ctx, "beta", 7, time.Now())
	if betaStats.AuthFailures != 2 || betaStats.Reliability >= stats.Reliability {
		t.Fatalf("beta stats: %+v", betaStats)
	}
	if empty, _ := store.IndexerStats(ctx, "delta", 7, time.Now()); empty.Reliability != 0.5 || !strings.Contains(empty.Explanation, "neutral") {
		t.Fatalf("neutral prior: %+v", empty)
	}

	// Removal keeps history, hands back the slot for deletion.
	slot, err := store.RemoveIndexer(ctx, "delta")
	if err != nil || slot != "indexer-delta" {
		t.Fatalf("remove: %q %v", slot, err)
	}
	if err := vault.Delete(slot); err != nil || vault.Has(slot) {
		t.Fatal("credential not removed")
	}
	if h, err := store.IndexerHistory(ctx, "alpha", 50); err != nil || len(h) != int(alpha.calls.Load()) {
		t.Fatalf("history retained: %d %v", len(h), err)
	}
}
