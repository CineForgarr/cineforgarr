package acquire

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/television"
)

type seriesFixture television.Series

func (f seriesFixture) SeriesDetails(context.Context, int64) (television.Series, error) {
	return television.Series(f), nil
}

func tvFixture() seriesFixture {
	return seriesFixture{TMDBID: 91, TVDBID: 810, Title: "Fixture Series", Status: television.Continuing,
		Seasons: []int{0, 1}, Episodes: []television.Episode{
			{ID: 500, Number: television.Number{Season: 0, Episode: 1}, Title: "Special", AirDate: "2024-05-03"},
			{ID: 501, Number: television.Number{Season: 1, Episode: 1}, Title: "First", AirDate: "2024-05-10",
				Alternates: []television.AlternateNumber{{Scheme: "dvd", Number: television.Number{Season: 1, Episode: 2}}}},
			{ID: 502, Number: television.Number{Season: 1, Episode: 2}, Title: "Second", AirDate: "2024-05-17"},
			{ID: 503, Number: television.Number{Season: 1, Episode: 3}, Title: "Third", AirDate: "2024-05-24"},
		}}
}

func TestTelevisionCatalogReopenAndRejectAmbiguousRenumbering(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "series.sqlite")
	now := time.Date(2026, 12, 7, 1, 0, 0, 0, time.UTC)
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	f := tvFixture()
	if err := db.RefreshSeries(ctx, f, f.TMDBID, now); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if m, err := db.SeriesMonitoring(ctx, f.TMDBID); err != nil || m.Mode != television.None {
		db.Close()
		t.Fatalf("series default monitored: %+v %v", m, err)
	}
	if err := db.SetSeriesMonitoring(ctx, f.TMDBID, television.Monitoring{Mode: television.Seasons, Seasons: []int{1}}); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	aired, err := db.ResolveEpisode(ctx, f.TMDBID, "aired", television.Number{Season: 1, Episode: 2})
	if err != nil || aired.ID != 502 {
		t.Fatalf("aired number: %+v %v", aired, err)
	}
	dvd, err := db.ResolveEpisode(ctx, f.TMDBID, "dvd", television.Number{Season: 1, Episode: 2})
	if err != nil || dvd.ID != 501 {
		t.Fatalf("alternate number: %+v %v", dvd, err)
	}
	changed := tvFixture()
	changed.Episodes[1].Episode = 2
	changed.Episodes = changed.Episodes[:2] // otherwise the duplicate is caught before SQLite
	if err := db.RefreshSeries(ctx, changed, f.TMDBID, now.Add(time.Minute)); !errors.Is(err, television.ErrIdentityConflict) {
		t.Fatalf("renumbering accepted: %v", err)
	}
	m, err := db.SeriesMonitoring(ctx, f.TMDBID)
	if err != nil || m.Mode != television.Seasons || !m.Decide(dvd, television.Absent, now).Eligible {
		t.Fatalf("monitoring after reopen: %+v %v", m, err)
	}
	if _, err := db.ResolveEpisode(ctx, f.TMDBID, "absolute", television.Number{Season: 1, Episode: 2}); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("unsupported scheme resolved by guessing: %v", err)
	}
}

func TestEpisodeClaimsWaitForCleanManifestBeforeFallback(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 7, 1, 0, 0, 0, time.UTC)
	db, err := Open(ctx, filepath.Join(t.TempDir(), "batches.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	f := tvFixture()
	if err := db.RefreshSeries(ctx, f, f.TMDBID, now); err != nil {
		t.Fatal(err)
	}
	if err := db.SetSeriesMonitoring(ctx, f.TMDBID, television.Monitoring{Mode: television.All}); err != nil {
		t.Fatal(err)
	}
	for _, episode := range f.Episodes {
		if err := db.ObserveEpisodeAvailability(ctx, episode.ID, television.Absent, now); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.ReserveTVBatch(ctx, f.TMDBID, 0, []int64{500}, now); !errors.Is(err, ErrEpisodeIneligible) {
		t.Fatalf("unwanted special claimed: %v", err)
	}
	batch, err := db.ReserveTVBatch(ctx, f.TMDBID, 1, []int64{501, 502, 503}, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, manifest := range []television.Manifest{
		{MountAvailable: false, Complete: true},
		{MountAvailable: true, Complete: false},
		{MountAvailable: true, Complete: true, Files: []television.FileEvidence{
			{StorageID: "wrong", AssetRef: "wrong@1", SeriesID: 999, EpisodeIDs: []int64{503}, Exact: true},
		}},
	} {
		if plan, err := db.ApplyTVManifest(ctx, batch, manifest); err != nil || !plan.Deferred || len(plan.Missing) != 0 {
			t.Fatalf("unsafe fallback: %+v %v", plan, err)
		}
		if _, err := db.ReserveTVBatch(ctx, f.TMDBID, 1, []int64{503}, now); !errors.Is(err, ErrEpisodeIneligible) {
			t.Fatalf("active episode claim duplicated: %v", err)
		}
	}
	plan, err := db.ApplyTVManifest(ctx, batch, television.Manifest{MountAvailable: true, Complete: true, Files: []television.FileEvidence{
		{StorageID: "fixture01", AssetRef: "asset01@1", SeriesID: f.TMDBID, EpisodeIDs: []int64{501, 502}, Exact: true},
	}})
	if err != nil || len(plan.Missing) != 1 || plan.Missing[0] != 503 || plan.Complete {
		t.Fatalf("incomplete pack: %+v %v", plan, err)
	}
	if _, err := db.ReserveTVBatch(ctx, f.TMDBID, 1, []int64{503}, now); err != nil {
		t.Fatalf("missing episode could not receive its own fallback: %v", err)
	}
	if _, err := db.ReserveTVBatch(ctx, f.TMDBID, 1, []int64{501}, now); !errors.Is(err, ErrEpisodeIneligible) {
		t.Fatalf("materialized episode reacquired: %v", err)
	}
}

func TestSingleEpisodeSubmissionSharesBudgetWithMovies(t *testing.T) {
	r := setup(t, 1)
	f := tvFixture()
	if err := r.db.RefreshSeries(bg, f, f.TMDBID, r.now); err != nil {
		t.Fatal(err)
	}
	if err := r.db.SetSeriesMonitoring(bg, f.TMDBID, television.Monitoring{Mode: television.Episodes, EpisodeIDs: []int64{501}}); err != nil {
		t.Fatal(err)
	}
	if err := r.db.ObserveEpisodeAvailability(bg, 501, television.Absent, r.now); err != nil {
		t.Fatal(err)
	}
	batch, err := r.db.ReserveTVBatch(bg, f.TMDBID, 1, []int64{501}, r.now)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.s.SubmitTV(bg, batch, "fixture:episode"); err != nil {
		t.Fatal(err)
	}
	x, err := r.db.TVSubmission(bg, batch)
	if err != nil || x.State != Accepted {
		t.Fatalf("single episode: %+v %v", x, err)
	}
	manifest := television.Manifest{MountAvailable: true, Complete: true, Files: []television.FileEvidence{
		{StorageID: "single-fixture", AssetRef: "single@1", SeriesID: f.TMDBID, EpisodeIDs: []int64{501}, Exact: true},
	}}
	if plan, err := r.db.ApplyTVReceiptManifest(bg, batch, x.Receipt, manifest); err != nil || !plan.Complete {
		t.Fatalf("exact episode: %+v %v", plan, err)
	}
	job := r.add("tmdb:19")
	r.step(3)
	r.check(job.ID, Selected, Budget)
	if r.b.submits != 1 {
		t.Fatalf("global submit quota exceeded: %d", r.b.submits)
	}
}
