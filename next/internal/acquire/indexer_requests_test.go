package acquire

import (
	"context"
	"database/sql"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestIndexerLedgerMigratesV1AndPreservesJobs(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "version1.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, migration+`
		INSERT INTO jobs(movie,state,due) VALUES('tmdb:42','requested',0);
		PRAGMA user_version=1;
	`); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	j, err := s.Get(ctx, 1)
	if err != nil || j.Movie != "tmdb:42" || j.State != Requested {
		t.Fatalf("v1 job lost: %+v %v", j, err)
	}
	if id, wait, err := s.ReserveIndexerRequest(ctx, "fixture-a", "caps", 1, time.Now()); err != nil || id == 0 || wait != 0 {
		t.Fatalf("migration ledger unavailable: %d %v %v", id, wait, err)
	}
}

func TestIndexerRequestQuotaAndCooldownSurviveRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "ledger.sqlite")
	now := time.Date(2026, 12, 7, 23, 59, 30, 0, time.UTC)
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	reserve := func(key string, limit int, at time.Time) int64 {
		t.Helper()
		id, wait, err := s.ReserveIndexerRequest(ctx, key, "movie", limit, at)
		if err != nil || id == 0 || wait != 0 {
			t.Fatalf("reserve %s: %d %v %v", key, id, wait, err)
		}
		return id
	}
	first := reserve("fixture-a", 2, now)
	if err := s.CompleteIndexerRequest(ctx, first, "rate_limit", time.Minute, now); err != nil {
		t.Fatal(err)
	}
	reserve("fixture-b", 1, now) // crash before observation
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	blocked := func(key string, limit int, want time.Duration) {
		t.Helper()
		id, wait, err := s.ReserveIndexerRequest(ctx, key, "tvsearch", limit, now)
		if err != nil || id != 0 || wait != want {
			t.Fatalf("blocked %s: %d %v %v; want %v", key, id, wait, err, want)
		}
	}
	blocked("fixture-a", 2, time.Minute)
	blocked("fixture-b", 1, 30*time.Second)
	reserve("fixture-b", 1, now.Add(31*time.Second))
	reserve("fixture-a", 2, now.Add(time.Minute))
	h, err := s.IndexerHistory(ctx, "fixture-b", 2)
	if err != nil || len(h) != 2 || h[1].Outcome != "pending" || h[1].CompletedAt != nil {
		t.Fatalf("unobserved request history: %+v %v", h, err)
	}
	h, err = s.IndexerHistory(ctx, "fixture-a", 2)
	if err != nil || len(h) != 2 || h[1].Outcome != "rate_limit" || h[1].CompletedAt == nil {
		t.Fatalf("completed request history: %+v %v", h, err)
	}
}

func TestIndexerQuotaConcurrentReservation(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "quota.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var wg sync.WaitGroup
	var reserved atomic.Int32
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	for range 12 {
		wg.Go(func() {
			id, wait, err := s.ReserveIndexerRequest(ctx, "fixture-a", "caps", 3, now)
			switch {
			case err != nil:
				t.Error(err)
			case id != 0:
				reserved.Add(1)
			case wait != 12*time.Hour:
				t.Errorf("quota delay %v", wait)
			}
		})
	}
	wg.Wait()
	if reserved.Load() != 3 {
		t.Fatalf("concurrent reservations: %d", reserved.Load())
	}
}
