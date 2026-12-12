package acquire

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/television"
)

type outageProbe struct{}

func (outageProbe) CheckAsset(context.Context, string, string) (AssetCheck, error) {
	return AssetMountUnavailable, nil
}

type healthyProbe struct{}

func (healthyProbe) CheckAsset(context.Context, string, string) (AssetCheck, error) {
	return AssetAvailable, nil
}

func TestBacklogReflectsMonitoringAssetsClaimsAndIncidents(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	db, _ := tvAssetStore(t, now)
	// Movies: one wanted, one unmonitored, one with an active job.
	for _, m := range []metadataFixture{
		{TMDBID: 42, IMDbID: "tt0000042", Title: "Wanted", ReleaseDate: "2025-12-20"},
		{TMDBID: 43, IMDbID: "tt0000043", Title: "Ignored", ReleaseDate: "2020-01-01"},
		{TMDBID: 44, IMDbID: "tt0000044", Title: "Busy", ReleaseDate: "2020-01-01"},
	} {
		if err := db.RefreshMovie(ctx, m, m.TMDBID, now); err != nil {
			t.Fatal(err)
		}
		if _, err := db.AddMovie(ctx, m.TMDBID, "hd", "films", m.TMDBID != 43); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := db.RequestMonitoredMovie(ctx, 44, now); err != nil {
		t.Fatal(err)
	}
	// TV: 501 imported (active), 502 verified missing, 503 unobserved,
	// 500 is a special (excluded by default).
	importEpisode(t, db, 91, 501, "a@501", "s-501", now)
	if err := db.ObserveEpisodeAvailability(ctx, 502, television.Absent, now); err != nil {
		t.Fatal(err)
	}
	b, err := db.Backlog(ctx, now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if b.Suspended || len(b.Movies) != 1 || b.Movies[0].TMDBID != 42 || b.Movies[0].ReleaseDate != "2025-12-20" || b.Movies[0].Root != "films" {
		t.Fatalf("movies: %+v", b)
	}
	if len(b.Seasons) != 1 || !slices.Equal(b.Seasons[0].Episodes, []int64{502}) || b.Seasons[0].Profile != "hd" || b.Seasons[0].NewestAired != "2024-05-17" {
		t.Fatalf("seasons: %+v", b.Seasons)
	}
	if !slices.Equal(b.Unobserved, []int64{503}) {
		t.Fatalf("unobserved: %v", b.Unobserved)
	}
	// Stale absence evidence is not trusted.
	if b, _ := db.Backlog(ctx, now.Add(48*time.Hour)); len(b.Seasons) != 0 || !slices.Contains(b.Unobserved, 502) {
		t.Fatalf("stale evidence trusted: %+v", b)
	}
	// A claim removes the episode from the backlog.
	if _, err := db.ReserveTVBatch(ctx, 91, 1, []int64{502}, now); err != nil {
		t.Fatal(err)
	}
	if b, _ := db.Backlog(ctx, now.Add(time.Hour)); len(b.Seasons) != 0 {
		t.Fatalf("claimed episode still wanted: %+v", b.Seasons)
	}
	// An open storage incident suspends the whole backlog.
	if _, err := db.ReconcileTVAvailability(ctx, outageProbe{}, AvailabilityPolicy{}, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if b, _ := db.Backlog(ctx, now.Add(time.Hour)); !b.Suspended || len(b.Movies) != 0 {
		t.Fatalf("backlog during outage: %+v", b)
	}
	if _, err := db.ReconcileTVAvailability(ctx, healthyProbe{}, AvailabilityPolicy{}, now.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if b, _ := db.Backlog(ctx, now.Add(2*time.Hour)); b.Suspended || len(b.Movies) != 1 {
		t.Fatalf("backlog after recovery: %+v", b)
	}
}
