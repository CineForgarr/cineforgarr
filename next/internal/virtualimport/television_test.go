package virtualimport

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/infinidysk"
	"github.com/cineforgarr/cineforgarr/next/internal/newznab"
	"github.com/cineforgarr/cineforgarr/next/internal/release"
	"github.com/cineforgarr/cineforgarr/next/internal/search"
	"github.com/cineforgarr/cineforgarr/next/internal/silo"
	"github.com/cineforgarr/cineforgarr/next/internal/television"
)

type tvImportFixture struct{}

func (tvImportFixture) SeriesDetails(_ context.Context, id int64) (television.Series, error) {
	return television.Series{TMDBID: id, Title: "Fixture Series", Status: television.Ended, Seasons: []int{1},
		Episodes: []television.Episode{
			{ID: 41, Number: television.Number{Season: 1, Episode: 1}, Title: "First", AirDate: "2024-01-01"},
			{ID: 42, Number: television.Number{Season: 1, Episode: 2}, Title: "Second", AirDate: "2024-01-08"},
			{ID: 43, Number: television.Number{Season: 1, Episode: 3}, Title: "Third", AirDate: "2024-01-15"},
		}}, nil
}

func TestTVMultiFileImportPersistsPartialCoverageAcrossRestart(t *testing.T) {
	runTVImportFixture(t, true)
}

func TestTVIndividualEpisodeSearchSubmitAndImportAcrossRestart(t *testing.T) {
	runTVImportFixture(t, false)
}

func runTVImportFixture(t *testing.T, pack bool) {
	t.Helper()
	f := setup(t)
	ctx := context.Background()
	now := time.Now()
	source := filepath.Join(f.root, "fixture-second.mkv")
	if err := os.WriteFile(source, []byte("synthetic-media-fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	f.resolver.sources["tv-second"] = Source{AssetID: "tv-second", Generation: 1, StorageFileID: "backend-file-b",
		MountID: "fixture-mount", Path: source}
	path := filepath.Join(f.data, "tv.sqlite")
	db, err := acquire.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if db != nil {
			db.Close()
		}
	}()
	const series int64 = 90
	if err := db.RefreshSeries(ctx, tvImportFixture{}, series, now); err != nil {
		t.Fatal(err)
	}
	if err := db.SetSeriesMonitoring(ctx, series, television.Monitoring{Mode: television.All}); err != nil {
		t.Fatal(err)
	}
	ids := []int64{41, 42, 43}
	wanted := map[int]int64{1: 41, 2: 42, 3: 43}
	var episode *int
	var releaseTitle = "Fixture.Series.S01.1080p.WEB-DL"
	if !pack {
		ids, wanted = ids[:1], map[int]int64{1: 41}
		n := 1
		episode = &n
		releaseTitle = "Fixture.Series.S01E01.1080p.WEB-DL"
		asset := f.resolver.sources["movie-7"]
		asset.Name = &PublicationName{Folder: "Fixture Series (Season 01)", Stem: "Fixture Series - S01E01 - First"}
		f.resolver.sources["movie-7"] = asset
	}
	for _, id := range ids {
		if err := db.ObserveEpisodeAvailability(ctx, id, television.Absent, now); err != nil {
			t.Fatal(err)
		}
	}
	batch, err := db.ReserveTVBatch(ctx, series, 1, ids, now)
	if err != nil {
		t.Fatal(err)
	}
	var uploads atomic.Int32
	var uploaded atomic.Value
	wire := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("t") {
		case "caps":
			fmt.Fprint(w, `<caps><searching><tv-search available="yes" supportedParams="q,season,ep"/></searching></caps>`)
			return
		case "tvsearch":
			if got := r.URL.Query().Get("ep"); (pack && got != "") || (!pack && got != "1") {
				t.Errorf("wrong TV search scope: %q", got)
			}
			fmt.Fprintf(w, `<rss><channel><item><title>%s</title><guid>tv-release</guid>
				<enclosure url="https://fixture.invalid/release"/></item></channel></rss>`, releaseTitle)
			return
		}
		switch r.URL.Query().Get("mode") {
		case "addfile":
			uploads.Add(1)
			part, h, err := r.FormFile("name")
			if err != nil {
				t.Errorf("TV fixture upload: %v", err)
				return
			}
			part.Close()
			uploaded.Store(h.Filename)
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				conn.Close()
			}
		case "queue":
			fmt.Fprint(w, `{"queue":{"slots":[],"noofslots":0}}`)
		case "history":
			fmt.Fprintf(w, `{"history":{"slots":[{"nzo_id":"fixture-tv-receipt","nzb_name":%q}],"noofslots":1}}`, uploaded.Load())
		default:
			t.Error("unexpected TV fixture operation")
		}
	}))
	defer wire.Close()
	indexer, err := newznab.New(wire.URL, "fixture-indexer-key", newznab.Options{})
	if err != nil {
		t.Fatal(err)
	}
	preview, err := search.PreviewTV(ctx, indexer, search.TVRequest{SeriesTitle: "Fixture Series", Season: 1,
		Wanted: wanted, Episode: episode, PreferPack: pack}, release.Preferences{QualityFallback: []string{"1080p"}})
	if err != nil || len(preview.Ranked) != 1 || preview.Ranked[0].TV.Pack != pack ||
		(pack && len(preview.Ranked[0].AdvertisedEpisodeIDs) != 0) || (!pack && len(preview.Ranked[0].AdvertisedEpisodeIDs) != 1) {
		t.Fatalf("indexer TV result: %+v, %v", preview, err)
	}
	ref := "fixture:" + preview.Ranked[0].ID
	sab, err := infinidysk.New(wire.URL, "fixture-sab-key", infinidysk.Options{})
	if err != nil {
		t.Fatal(err)
	}
	backend, err := infinidysk.NewBackend(sab, protectedFixture{}, &materializationFixture{})
	if err != nil {
		t.Fatal(err)
	}
	makeWorker := func() *acquire.Service {
		t.Helper()
		lib, err := NewCoordinator(f.manager, &silo.Fixture{})
		if err != nil {
			t.Fatal(err)
		}
		worker, err := acquire.NewService(db, backend, lib, acquire.Policy{DailyLimit: 1, MaxChecks: 3,
			Delay: time.Second, CallTimeout: time.Second, Now: func() time.Time { return now }})
		if err != nil {
			t.Fatal(err)
		}
		return worker
	}
	if err := makeWorker().SubmitTV(ctx, batch, ref); err != nil {
		t.Fatal(err)
	}
	if state, err := db.TVSubmission(ctx, batch); err != nil || state.State != acquire.Uncertain {
		t.Fatalf("uncertain TV submission: %+v %v", state, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = acquire.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	worker := makeWorker()
	if err := worker.Pause(ctx, true); err != nil {
		t.Fatal(err)
	}
	if err := worker.ReconcileTV(ctx, batch); err != nil {
		t.Fatal(err)
	}
	if err := worker.SubmitTV(ctx, batch, ref); err == nil || uploads.Load() != 1 {
		t.Fatalf("TV uncertain write replayed: %v", err)
	}
	receipt, err := db.TVSubmission(ctx, batch)
	if err != nil || receipt.State != acquire.Accepted || receipt.Receipt != "fixture-tv-receipt" {
		t.Fatalf("TV receipt: %+v %v", receipt, err)
	}
	manifest := television.Manifest{MountAvailable: true, Complete: true, Files: []television.FileEvidence{
		{StorageID: "backend-file-a", AssetRef: "movie-7@1", SeriesID: series, EpisodeIDs: []int64{41, 42}, Exact: true},
		{StorageID: "backend-file-b", AssetRef: "tv-second@1", SeriesID: series, EpisodeIDs: []int64{43}, Exact: true},
	}}
	if !pack {
		manifest.Files = manifest.Files[:1]
		manifest.Files[0].EpisodeIDs = ids
	}
	if _, err := db.ApplyTVReceiptManifest(ctx, batch, "wrong-receipt", manifest); err == nil {
		t.Fatal("unrelated receipt advanced TV materialization")
	}
	if plan, err := db.ApplyTVReceiptManifest(ctx, batch, receipt.Receipt, manifest); err != nil || !plan.Complete {
		t.Fatalf("materialized pack: %+v %v", plan, err)
	}
	if err := db.ConfirmTVImport(ctx, batch, "movie-7@1", f.manager, now); err == nil {
		t.Fatal("unpublished file marked imported")
	}
	published, err := f.manager.Publish(ctx, "movie-7@1")
	if err != nil {
		t.Fatal(err)
	}
	if !pack && filepath.Base(published.LibraryPath) != "Fixture Series - S01E01 - First.mkv" {
		t.Fatalf("individual episode filename: %q", published.LibraryPath)
	}
	if err := f.manager.ConfirmStorageFile(ctx, "movie-7@1", "unrelated-file"); err == nil {
		t.Fatal("published link claimed a different materialized file identity")
	}
	if err := db.ConfirmTVImport(ctx, batch, "movie-7@1", f.manager, now); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = acquire.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	states, err := db.TVBatch(ctx, batch)
	if !pack {
		if err != nil || len(states) != 1 || states[0].State != "imported" {
			t.Fatalf("individual episode lost on restart: %+v %v", states, err)
		}
		if _, err := db.ReserveTVBatch(ctx, series, 1, ids, now); err == nil {
			t.Fatal("individual imported episode unexpectedly became eligible")
		}
		return
	}
	if err != nil || len(states) != 3 || states[0].State != "imported" || states[1].State != "imported" || states[2].State != "materialized" {
		t.Fatalf("partial import lost on restart: %+v %v", states, err)
	}
	if _, err := f.manager.Publish(ctx, "tv-second@1"); err != nil {
		t.Fatal(err)
	}
	if err := db.ConfirmTVImport(ctx, batch, "tv-second@1", f.manager, now); err != nil {
		t.Fatal(err)
	}
	for _, e := range ids {
		if _, err := db.ReserveTVBatch(ctx, series, 1, []int64{e}, now); err == nil {
			t.Fatalf("imported episode %d became eligible for duplicate coverage", e)
		}
	}
	states, err = db.TVBatch(ctx, batch)
	if err != nil || len(states) != 3 || states[2].State != "imported" {
		t.Fatalf("remaining import: %+v %v", states, err)
	}
}
