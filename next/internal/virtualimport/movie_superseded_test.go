package virtualimport

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/release"
	"github.com/cineforgarr/cineforgarr/next/internal/silo"
)

// Defect (milestone 2 limitation): an upgrade can start while the original
// job is still collecting media-server evidence. After the verified swap,
// the original job kept observing the retired asset until its retry budget
// sent it to intervention. It now stops with an explicit reason, claims no
// evidence for the retired asset, and the upgrade job carries on.
func TestEarlierMovieJobStopsObservingAssetReplacedByUpgrade(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	const folder = "Fixture Movie (1999)"
	addEpisodeSource(t, f, "mv-a", 1, "sa", "a.mkv", folder, "Fixture Movie (1999)")
	addEpisodeSource(t, f, "mv-b", 1, "sb", "b.mkv", folder, "Fixture Movie (1999)")
	db, err := acquire.Open(ctx, f.data+"/movies.sqlite")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	server := &silo.Fixture{Caps: silo.Capabilities{Autoscan: true}}
	coordinator, err := NewCoordinator(f.manager, server)
	if err != nil {
		t.Fatal(err)
	}
	coordinator.Verifier = storageVerifier{bad: map[string]bool{}}
	backend := &queueBackend{queue: []string{"mv-a@1", "mv-b@1"}, byKey: map[string]string{}, rejected: map[string]bool{}}
	// A realistic evidence budget: the media server has not catalogued
	// mv-a yet when the upgrade completes.
	svc, err := acquire.NewServiceWithSearcher(db, backend, coordinator, rankedSearcher{refs: []string{"fixture:good-1"}},
		acquire.Policy{DailyLimit: 20, MaxChecks: 50, MaxAttempts: 1, Delay: time.Second, CallTimeout: time.Second,
			Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	drive := func(job int64, until ...acquire.State) acquire.Intent {
		t.Helper()
		for range 60 {
			j, err := db.Get(ctx, job)
			if err != nil {
				t.Fatal(err)
			}
			if slices.Contains(until, j.State) {
				return j
			}
			now = now.Add(2 * time.Second)
			if _, err := svc.Step(ctx); err != nil {
				t.Fatalf("step at %s: %v", j.State, err)
			}
		}
		j, _ := db.Get(ctx, job)
		t.Fatalf("job %d stuck at %+v", job, j)
		return j
	}
	if err := db.SaveProfile(ctx, release.Profile{Key: "hd", Label: "HD", AllowUpgrades: true, UpgradeCutoff: "1080p",
		Selection: release.Preferences{QualityFallback: []string{"1080p", "720p"}}}); err != nil {
		t.Fatal(err)
	}
	if err := db.RefreshMovie(ctx, acceptanceMetadata{}, 603, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AddMovie(ctx, 603, "hd", "movies", true); err != nil {
		t.Fatal(err)
	}
	job, _, err := db.RequestMonitoredMovie(ctx, 603, now)
	if err != nil {
		t.Fatal(err)
	}
	drive(job.ID, acquire.Notified)
	if err := db.RecordMovieVerifiedQuality(ctx, "mv-a@1", "720p"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ReconcileMovieAvailability(ctx, coordinator, acquire.AvailabilityPolicy{}, now); err != nil {
		t.Fatal(err)
	}
	up, err := db.RequestMovieUpgrade(ctx, 603, release.Parse("u1", "Fixture.Movie.1999.1080p.BluRay-GRP", 0), "fixture:upgrade-1", now)
	if err != nil {
		t.Fatal(err)
	}
	drive(up.ID, acquire.Notified)
	if a, _ := db.ActiveMovieAsset(ctx, 603); a != "mv-b@1" {
		t.Fatalf("upgrade not active: %q", a)
	}

	old := drive(job.ID, acquire.Canceled, acquire.Intervention, acquire.Indexed)
	if old.State != acquire.Canceled || old.Failure != acquire.Superseded || old.Asset != "mv-a@1" {
		t.Fatalf("earlier job: %+v", old)
	}
	upgrade, err := db.Get(ctx, up.ID)
	if err != nil || upgrade.State != acquire.Notified || upgrade.Asset != "mv-b@1" {
		t.Fatalf("upgrade job disturbed: %+v %v", upgrade, err)
	}
	// The earlier job stays ended; nothing resumes observing mv-a.
	for range 3 {
		now = now.Add(2 * time.Second)
		if _, err := svc.Step(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if j, _ := db.Get(ctx, job.ID); j.State != acquire.Canceled {
		t.Fatalf("earlier job resumed: %+v", j)
	}
}
