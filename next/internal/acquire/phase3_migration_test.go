package acquire

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/cineforgarr/cineforgarr/next/internal/subtitles"
)

func TestPhaseThreeMigratesStoppedVersion22Backup(t *testing.T) {
	ctx := t.Context()
	base := t.TempDir()
	original := filepath.Join(base, "v22.sqlite")
	legacy, err := sql.Open("sqlite", original)
	if err != nil {
		t.Fatal(err)
	}
	steps := []string{migration, indexerRequestsMigration, acquisitionAttemptsMigration, indexerConfigsMigration, qualityProfilesMigration,
		movieCatalogMigration, movieAssetsMigration, manualMoviesMigration, televisionCatalogMigration, televisionBatchesMigration,
		televisionSubmissionsMigration, televisionAssetsMigration, movieGenerationsMigration, indexerManagementMigration,
		notificationsMigration, operatorTVMigration, indexerGetMigration, indexerQuotasMigration, operatorTVFailedMigration,
		tvFileEvidenceMigration, operatorTVFailureMigration, storageScopesMigration,
		`INSERT INTO indexer_configs(indexer_key,label,endpoint,credential_slot,daily_limit,min_interval_ms,enabled)
			VALUES ('fixture','Fixture','http://127.0.0.1:1','fixture-key',20,0,0);
		INSERT INTO indexer_requests(indexer_key,mode,utc_day,reserved_at,completed_at,outcome,result_count)
			VALUES ('fixture','tvsearch','2026-12-07',1,2,'ok',3);
		PRAGMA user_version=22;`}
	for i, step := range steps {
		if _, err := legacy.ExecContext(ctx, step); err != nil {
			legacy.Close()
			t.Fatalf("v22 setup at step %d: %v", i+1, err)
		}
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}
	// This fixture is stopped and was deliberately created without WAL.
	// Production backup requires a coordinated snapshot, not a file copy.
	snapshot, err := os.ReadFile(original)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(base, "restored.sqlite")
	if err := os.WriteFile(path, snapshot, 0600); err != nil {
		t.Fatal(err)
	}
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var version, resultCount int
	if err := db.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil || version != 24 {
		t.Fatalf("version: %d %v", version, err)
	}
	if err := db.db.QueryRowContext(ctx, "SELECT result_count FROM indexer_requests WHERE indexer_key='fixture'").Scan(&resultCount); err != nil || resultCount != 3 {
		t.Fatalf("request history: %d %v", resultCount, err)
	}
	if p, err := db.CatalogPolicy(ctx); err != nil || p.MovieDelayDays != 0 {
		t.Fatalf("default delay: %+v %v", p, err)
	}
	if u, err := db.IndexerUsage(ctx, "fixture"); err != nil || !u.Automatic || !u.Interactive || !u.Feed {
		t.Fatalf("legacy indexer permissions: %+v %v", u, err)
	}
	if err := db.SetIndexerUsage(ctx, "fixture", IndexerUsage{Interactive: true}); err != nil {
		t.Fatal(err)
	}
	if err := db.SetSubtitleProfile(ctx, "fixture", "", 0, subtitles.Profile{Languages: []string{"en"}, Forced: subtitles.ForcedAlso, SDH: subtitles.SDHAllow}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if u, err := db.IndexerUsage(ctx, "fixture"); err != nil || u.Automatic || !u.Interactive || u.Feed {
		t.Fatalf("stored indexer permissions: %+v %v", u, err)
	}
	if p, err := db.EffectiveSubtitleProfile(ctx, "fixture", "movie", 42); err != nil || len(p.Languages) != 1 || p.Languages[0] != "en" {
		t.Fatalf("stored subtitle profile: %+v %v", p, err)
	}
}
