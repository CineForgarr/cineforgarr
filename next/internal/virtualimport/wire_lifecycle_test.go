package virtualimport

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/indexers"
	"github.com/cineforgarr/cineforgarr/next/internal/infinidysk"
	"github.com/cineforgarr/cineforgarr/next/internal/movies"
	"github.com/cineforgarr/cineforgarr/next/internal/newznab"
	"github.com/cineforgarr/cineforgarr/next/internal/release"
	"github.com/cineforgarr/cineforgarr/next/internal/search"
	"github.com/cineforgarr/cineforgarr/next/internal/silo"
)

type registryMovieIndex struct{ indexers.Fixtures }

func (i registryMovieIndex) SearchMovie(ctx context.Context, req newznab.SearchRequest) ([]newznab.Result, error) {
	p, err := i.SearchMoviePage(ctx, "fixture-indexer", req)
	return p.Results, err
}

type registrySecrets struct{}

func (registrySecrets) ResolveIndexerKey(_ context.Context, slot string) (string, error) {
	if slot != "fixture-slot" {
		return "", fmt.Errorf("unrecognized fixture slot")
	}
	return "fixture-key", nil
}

type protectedFixture struct{}

func (protectedFixture) Store(_ context.Context, r newznab.Result) (string, error) {
	if !strings.Contains(r.Title, "1080p") || !strings.HasPrefix(r.ID, "sha256:") {
		return "", fmt.Errorf("unexpected fixture release")
	}
	return "fixture:" + r.ID, nil
}

func (protectedFixture) ResolveNZB(_ context.Context, ref string) ([]byte, error) {
	if !strings.HasPrefix(ref, "fixture:sha256:") {
		return nil, fmt.Errorf("unrecognized fixture reference")
	}
	return []byte(`<nzb><file subject="isolated-public-domain-fixture"/></nzb>`), nil
}

type materializationFixture struct{ available bool }

func (f *materializationFixture) ReadProgress(_ context.Context, receipt infinidysk.Receipt) (acquire.Progress, error) {
	if receipt.ID != "fixture-backend-receipt" {
		return acquire.Progress{}, &infinidysk.Fault{Kind: infinidysk.Contract}
	}
	if !f.available {
		return acquire.Progress{}, nil
	}
	return acquire.Progress{Ready: true, Asset: "movie-7@1"}, nil
}

func TestRegisteredNewznabToSABAndVirtualCatalogAcrossRestart(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 7, 13, 0, 0, 0, time.UTC)
	var submitCalls atomic.Int32
	var uploaded atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/3/movie/990001" {
			if r.Header.Get("Authorization") != "Bearer fixture-meta-key" {
				t.Error("unexpected metadata authorization")
			}
			fmt.Fprint(w, `{"id":990001,"title":"Fixture Movie","release_date":"2024-02-01","poster_path":"/fixture.jpg","external_ids":{"imdb_id":"tt9000001"}}`)
			return
		}
		switch r.URL.Query().Get("t") {
		case "caps":
			fmt.Fprint(w, `<caps><searching><movie-search available="yes" supportedParams="tmdbid"/></searching></caps>`)
			return
		case "movie":
			if r.URL.Query().Get("tmdbid") != "990001" {
				t.Errorf("unexpected fixture movie ID")
			}
			fmt.Fprint(w, `<rss><channel>
				<item><title>Wrong.Movie.2024.2160p.WEB-DL</title><guid>wrong</guid><enclosure url="https://fixture.invalid/wrong"/></item>
				<item><title>Fixture.Movie.2024.1080p.WEB-DL</title><guid>right</guid><enclosure url="https://fixture.invalid/right"/></item>
			</channel></rss>`)
			return
		}
		switch r.URL.Query().Get("mode") {
		case "addfile":
			submitCalls.Add(1)
			part, h, err := r.FormFile("name")
			if err != nil {
				t.Errorf("fixture submission: %v", err)
				return
			}
			part.Close()
			uploaded.Store(h.Filename)
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Errorf("fixture fault injection: %v", err)
				return
			}
			conn.Close()
		case "queue":
			fmt.Fprint(w, `{"queue":{"slots":[],"noofslots":0}}`)
		case "history":
			fmt.Fprintf(w, `{"history":{"slots":[{"nzo_id":"fixture-backend-receipt","nzb_name":%q}],"noofslots":1}}`, uploaded.Load())
		default:
			t.Errorf("unexpected fixture operation")
		}
	}))
	defer server.Close()
	db := filepath.Join(f.data, "app.sqlite")
	store, err := acquire.Open(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if store != nil {
			store.Close()
		}
	}()
	config := acquire.IndexerConfig{Key: "fixture-indexer", Label: "Fixture indexer", CredentialSlot: "fixture-slot", Endpoint: server.URL, DailyLimit: 4}
	if err := store.AddIndexer(ctx, config); err != nil {
		t.Fatal(err)
	}
	if err := store.SetIndexerEnabled(ctx, config.Key, true); err != nil {
		t.Fatal(err)
	}
	p := release.Profile{Key: "fixture-profile", Label: "Fixture profile", Selection: release.Preferences{QualityFallback: []string{"2160p", "1080p"}}}
	if err := store.SaveProfile(ctx, p); err != nil {
		t.Fatal(err)
	}
	tmdb, err := movies.NewTMDBFixture(server.URL, "fixture-meta-key")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RefreshMovie(ctx, tmdb, 990001, now); err != nil {
		t.Fatal(err)
	}
	if added, err := store.AddMovie(ctx, 990001, p.Key, "fixture-library", true); err != nil || !added {
		t.Fatalf("add monitored movie: %t %v", added, err)
	}
	record, err := store.Movie(ctx, 990001)
	if err != nil {
		t.Fatal(err)
	}
	folder, stem, err := record.LibraryName(movies.TitleYearTMDB, "")
	if err != nil {
		t.Fatal(err)
	}
	source := f.resolver.sources["movie-7"]
	source.Name = &PublicationName{Folder: folder, Stem: stem}
	f.resolver.sources["movie-7"] = source
	sab, err := infinidysk.New(server.URL, "fixture-sab-key", infinidysk.Options{})
	if err != nil {
		t.Fatal(err)
	}
	assets := &materializationFixture{}
	backend, err := infinidysk.NewBackend(sab, protectedFixture{}, assets)
	if err != nil {
		t.Fatal(err)
	}
	catalog := &silo.Fixture{Caps: silo.Capabilities{Autoscan: true, Catalog: true}, LoseNextNotifyResponse: true}
	lib, err := NewCoordinator(f.manager, catalog)
	if err != nil {
		t.Fatal(err)
	}
	newService := func() *acquire.Service {
		t.Helper()
		record, err := store.Movie(ctx, 990001)
		if err != nil || !record.Monitored || record.RootKey != "fixture-library" {
			t.Fatalf("movie record: %+v %v", record, err)
		}
		profile, err := store.Profile(ctx, record.ProfileKey)
		if err != nil {
			t.Fatal(err)
		}
		selectRelease := &search.Selector{Indexer: registryMovieIndex{indexers.Fixtures{Registry: store, Credentials: registrySecrets{}}},
			References: protectedFixture{}, Preferences: profile.Selection,
			Identity: search.FromMovieCatalog(store, func() time.Time { return now })}
		svc, err := acquire.NewServiceWithSearcher(store, backend, lib, selectRelease,
			acquire.Policy{DailyLimit: 1, MaxChecks: 4, Delay: time.Second, CallTimeout: time.Second, Now: func() time.Time { return now }})
		if err != nil {
			t.Fatal(err)
		}
		return svc
	}
	svc := newService()
	job, _, err := store.RequestMonitoredMovie(ctx, 990001, now)
	if err != nil {
		t.Fatal(err)
	}
	step := func(n int) {
		t.Helper()
		for range n {
			if ran, err := svc.Step(ctx); err != nil || !ran {
				t.Fatalf("worker active=%t err=%v", ran, err)
			}
		}
	}
	check := func(state acquire.State) {
		t.Helper()
		got, err := store.Get(ctx, job.ID)
		if err != nil || got.State != state {
			t.Fatalf("expected %s, got %+v (%v)", state, got, err)
		}
	}
	step(4)
	check(acquire.Uncertain)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = acquire.Open(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	svc = newService()
	step(1)
	check(acquire.Accepted)
	if rows, err := store.MovieAssets(ctx, 990001); err != nil || len(rows) != 0 {
		t.Fatalf("receipt got credit for a materialized asset: %+v %v", rows, err)
	}
	step(2) // start acquisition and observe the receipt without a materialized asset
	check(acquire.Acquiring)
	assets.available = true
	now = now.Add(time.Second)
	step(2)
	check(acquire.Published)
	step(1) // accept but lose catalog notification response
	check(acquire.Published)
	now = now.Add(time.Second)
	step(2)
	check(acquire.Indexed)
	got, events, attempts, err := store.DetailWithAttempts(ctx, job.ID)
	if err != nil || len(attempts) != 1 || len(events) < 11 || got.Asset != "movie-7@1" || submitCalls.Load() != 1 || catalog.NotifyCalls != 1 {
		t.Fatalf("evidence: %+v %d events %+v attempts, %d submits %d notifications (%v)", got, len(events), attempts, submitCalls.Load(), catalog.NotifyCalls, err)
	}
	pub, err := f.manager.Get(ctx, "movie-7", 1)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(pub.LibraryPath); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("published path is not a symlink: %v", err)
	}
	if got := filepath.Base(pub.LibraryPath); got != "Fixture Movie (2024) {tmdb-990001}.mkv" {
		t.Fatalf("unexpected canonical file %q", got)
	}
	rows, err := store.MovieAssets(ctx, 990001)
	if err != nil || len(rows) != 1 || rows[0].Reference != got.Asset || rows[0].Imported == nil || rows[0].Indexed == nil ||
		rows[0].Accessible != nil || rows[0].PlaybackVerified != nil {
		t.Fatalf("movie inventory evidence: %+v %v", rows, err)
	}
	if err := store.RemoveMovie(ctx, 990001, now); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Readlink(pub.LibraryPath); err != nil {
		t.Fatalf("removing monitor record modified published link: %v", err)
	}
	if rows, err := store.MovieAssets(ctx, 990001); err != nil || len(rows) != 1 {
		t.Fatalf("tombstone discarded movie asset evidence: %+v %v", rows, err)
	}
}
