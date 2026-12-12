package acquire

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/release"
	"github.com/cineforgarr/cineforgarr/next/internal/television"
)

type probeFixture struct{ verified error }

func (probeFixture) ConfirmStorageFile(context.Context, string, string) error { return nil }

type replacementProbe struct {
	probeFixture
}

func (p replacementProbe) ReplacementVerified(context.Context, string) error { return p.verified }

func tvAssetStore(t *testing.T, now time.Time) (*Store, []int64) {
	t.Helper()
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "assets.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	f := tvFixture()
	for _, step := range []error{
		db.RefreshSeries(ctx, f, f.TMDBID, now),
		db.SetSeriesMonitoring(ctx, f.TMDBID, television.Monitoring{Mode: television.All}),
		db.SaveProfile(ctx, release.Profile{Key: "hd", Label: "HD", AllowUpgrades: true, UpgradeCutoff: "1080p",
			Selection: release.Preferences{QualityFallback: []string{"1080p", "720p"}}}),
		db.SetSeriesProfile(ctx, f.TMDBID, "hd", "tv"),
	} {
		if step != nil {
			t.Fatal(step)
		}
	}
	return db, []int64{501, 502, 503}
}

func importEpisode(t *testing.T, db *Store, series, ep int64, asset, storage string, now time.Time) {
	t.Helper()
	ctx := context.Background()
	if err := db.ObserveEpisodeAvailability(ctx, ep, television.Absent, now); err != nil {
		t.Fatal(err)
	}
	b, err := db.ReserveTVBatch(ctx, series, 1, []int64{ep}, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ApplyTVManifest(ctx, b, television.Manifest{MountAvailable: true, Complete: true, Files: []television.FileEvidence{
		{StorageID: storage, AssetRef: asset, SeriesID: series, EpisodeIDs: []int64{ep}, Exact: true}}}); err != nil {
		t.Fatal(err)
	}
	if err := db.ConfirmTVImport(ctx, b, asset, probeFixture{}, now); err != nil {
		t.Fatal(err)
	}
}

func TestUpgradeActivationRequiresReplacementVerification(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	db, _ := tvAssetStore(t, now)
	importEpisode(t, db, 91, 501, "orig@1", "s-orig", now)
	if err := db.RecordTVVerifiedQuality(ctx, "orig@1", "720p", now); err != nil {
		t.Fatal(err)
	}
	if err := db.RecordTVVerifiedQuality(ctx, "orig@1", "999p", now); err == nil {
		t.Fatal("unknown verified quality accepted")
	}
	if err := db.ObserveEpisodeAvailability(ctx, 501, television.Available, now); err != nil {
		t.Fatal(err)
	}
	c := release.Parse("r", "Fixture.Series.S01E01.1080p.WEB-DL-GRP", 0)
	b, err := db.ReserveTVUpgrade(ctx, 91, 1, []int64{501}, c, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ReserveTVUpgrade(ctx, 91, 1, []int64{501}, c, now); err == nil {
		t.Fatal("duplicate upgrade claim")
	}
	if _, err := db.ApplyTVManifest(ctx, b, television.Manifest{MountAvailable: true, Complete: true, Files: []television.FileEvidence{
		{StorageID: "s-new", AssetRef: "new@1", SeriesID: 91, EpisodeIDs: []int64{501}, Exact: true}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ConfirmTVImportDetailed(ctx, b, "new@1", probeFixture{}, now); err == nil {
		t.Fatal("upgrade activated without replacement probe")
	}
	if _, err := db.ConfirmTVImportDetailed(ctx, b, "new@1", replacementProbe{probeFixture{verified: errors.New("unverified")}}, now); err == nil {
		t.Fatal("upgrade activated without verification evidence")
	}
	assets, _ := db.EpisodeAssets(ctx, 501)
	if len(assets) != 2 || assets[1].AssetRef != "orig@1" || !assets[1].Active {
		t.Fatalf("original lost before verification: %+v", assets)
	}
	r, err := db.ConfirmTVImportDetailed(ctx, b, "new@1", replacementProbe{}, now)
	if err != nil || len(r.Superseded) != 1 {
		t.Fatalf("verified upgrade: %+v %v", r, err)
	}
	if err := db.RecordTVAssetRetired(ctx, "orig@1"); err != nil {
		t.Fatal(err)
	}
	// Re-running the confirmation is idempotent and reports nothing new.
	if r, err := db.ConfirmTVImportDetailed(ctx, b, "new@1", replacementProbe{}, now); err != nil || len(r.Activated) != 0 {
		t.Fatalf("replay: %+v %v", r, err)
	}
}

func TestDefinitiveFailureCoolsDownReleaseAndFailRefusesAmbiguousWrite(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	db, _ := tvAssetStore(t, now)
	if err := db.ObserveEpisodeAvailability(ctx, 502, television.Absent, now); err != nil {
		t.Fatal(err)
	}
	b, err := db.ReserveTVBatch(ctx, 91, 1, []int64{502}, now)
	if err != nil {
		t.Fatal(err)
	}
	x, err := db.claimTVSubmission(ctx, b, "fixture:bad-release", now, 10)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.FailTVBatch(ctx, b, "operator", 0, now); !errors.Is(err, ErrBatchActive) {
		t.Fatalf("in-flight submission failed locally: %v", err)
	}
	out := x
	out.State, out.Failure = Failed, Release
	if err := db.finishTVSubmission(ctx, x, out); err != nil {
		t.Fatal(err)
	}
	b2, err := db.ReserveTVBatch(ctx, 91, 1, []int64{502}, now)
	if err != nil {
		t.Fatalf("definitive failure did not free claim: %v", err)
	}
	if _, err := db.claimTVSubmission(ctx, b2, "fixture:bad-release", now.Add(time.Hour), 10); !errors.Is(err, ErrReleaseCooldown) {
		t.Fatalf("failed release reused during cooldown: %v", err)
	}
	later := now.Add(DefaultReleaseCooldown + time.Hour)
	if err := db.ObserveEpisodeAvailability(ctx, 502, television.Absent, later); err != nil {
		t.Fatal(err)
	}
	if _, err := db.claimTVSubmission(ctx, b2, "fixture:bad-release", later, 10); err != nil {
		t.Fatalf("release still blocked after cooldown expiry: %v", err)
	}
	h, err := db.EpisodeHistory(ctx, 502, 10)
	if err != nil || len(h) == 0 || h[0].Kind != "release_failed" {
		t.Fatalf("history: %+v %v", h, err)
	}
}

func TestSchemaV11AssociationsBecomeActiveAssets(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "legacy.sqlite")
	// Build a genuine v11 database from the embedded historical migrations.
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{migration, indexerRequestsMigration, acquisitionAttemptsMigration, indexerConfigsMigration,
		qualityProfilesMigration, movieCatalogMigration, movieAssetsMigration, manualMoviesMigration,
		televisionCatalogMigration, televisionBatchesMigration, televisionSubmissionsMigration} {
		if _, err := raw.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		"PRAGMA user_version=11",
		"INSERT INTO tv_series(tmdb_id,title,status,refreshed_at) VALUES(91,'Fixture Series','continuing',0)",
		"INSERT INTO tv_seasons VALUES(91,1)",
		"INSERT INTO tv_episodes VALUES(501,91,1,1,'First','2024-05-10')",
		"INSERT INTO tv_batches(id,series,season,created_at) VALUES(1,91,1,0)",
		"INSERT INTO tv_files VALUES('legacy@1','s-legacy',1,5)",
		"INSERT INTO tv_file_episodes VALUES(501,'legacy@1')",
	} {
		if _, err := raw.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	raw.Close()
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	assets, err := db.EpisodeAssets(ctx, 501)
	if err != nil || len(assets) != 1 || !assets[0].Active || assets[0].Lifecycle != "imported" {
		t.Fatalf("migrated ledger: %+v %v", assets, err)
	}
}
