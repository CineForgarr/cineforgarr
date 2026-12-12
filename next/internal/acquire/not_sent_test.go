package acquire

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A failure before any backend mutation (the NZB could not be fetched) must
// not become an uncertain write that needs reconciliation.
func TestNotSentSubmissionReturnsToSearchWithoutReconciliation(t *testing.T) {
	r := setup(t, 3)
	r.b.submitFault = &Fault{Class: NotSent}
	r.s.searcher = sameRelease{}
	j := r.add("tmdb:77")
	r.step(4) // requested -> admitted -> searching -> selected -> not sent
	got := r.check(j.ID, Searching, NotSent)
	if r.b.finds != 0 || got.Key != "" {
		t.Fatalf("a not-sent submission must not be reconciled: finds=%d key=%q", r.b.finds, got.Key)
	}
	var attempts int
	if err := r.db.db.QueryRow("SELECT count(*) FROM acquisition_attempts WHERE job=?", j.ID).Scan(&attempts); err != nil || attempts != 0 {
		t.Fatalf("the unsent reservation must be withdrawn: %d %v", attempts, err)
	}
	// The same release can be claimed again; repeated pre-send failures are
	// bounded and end in intervention rather than looping forever.
	for i := 1; i < maxUnsent; i++ {
		r.now = r.now.Add(2 * time.Second)
		r.step(2)
	}
	r.check(j.ID, Intervention, NotSent)
	if r.b.submits != maxUnsent || r.b.finds != 0 {
		t.Fatalf("submits=%d finds=%d", r.b.submits, r.b.finds)
	}
}

type sameRelease struct{}

func (sameRelease) Select(context.Context, string) (string, error) { return "release:alpha", nil }

func TestIndexerLedgerV17AcceptsNZBDownloadsAndPreservesHistory(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "version16.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	steps := []string{migration, indexerRequestsMigration, acquisitionAttemptsMigration, indexerConfigsMigration, qualityProfilesMigration,
		movieCatalogMigration, movieAssetsMigration, manualMoviesMigration, televisionCatalogMigration, televisionBatchesMigration,
		televisionSubmissionsMigration, televisionAssetsMigration, movieGenerationsMigration, indexerManagementMigration,
		notificationsMigration, operatorTVMigration,
		`INSERT INTO indexer_requests(indexer_key,mode,utc_day,reserved_at,completed_at,outcome,result_count) VALUES('alpha','movie','2026-12-07',1,2,'ok',4);
		 PRAGMA user_version=16;`}
	for _, sqlText := range steps {
		if _, err := db.ExecContext(ctx, sqlText); err != nil {
			db.Close()
			t.Fatal(err)
		}
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO indexer_requests(indexer_key,mode,utc_day,reserved_at) VALUES('alpha','get','2026-12-07',3)`); err == nil ||
		!strings.Contains(err.Error(), "CHECK") {
		t.Fatalf("v16 precondition: get must be rejected, err=%v", err)
	}
	db.Close()
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var mode, outcome string
	var results int
	if err := s.db.QueryRow("SELECT mode,outcome,result_count FROM indexer_requests WHERE id=1").Scan(&mode, &outcome, &results); err != nil ||
		mode != "movie" || outcome != "ok" || results != 4 {
		t.Fatalf("ledger history lost: %s %s %d %v", mode, outcome, results, err)
	}
	id, wait, err := s.ReserveIndexerRequest(ctx, "alpha", "get", 2, time.Now())
	if err != nil || id == 0 || wait != 0 {
		t.Fatalf("get reservation: %d %v %v", id, wait, err)
	}
	if _, wait, err := s.ReserveIndexerRequest(ctx, "alpha", "movie", 1, time.Now()); err != nil || wait == 0 {
		t.Fatalf("NZB downloads must share the daily limit with searches: wait=%v err=%v", wait, err)
	}
}
