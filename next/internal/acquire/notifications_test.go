package acquire

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestDecreesDeduplicateAndIncidentReadStateSurvivesRestart(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 6, 2, 12, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "notices.sqlite")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { s.Close() }()
	old := now.Add(-24 * time.Hour).UnixMilli()
	if _, err := s.db.ExecContext(ctx, `INSERT INTO jobs(id,movie,state,due) VALUES(1,'tmdb:1','indexed',0),(2,'tmdb:2','failed',0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO transitions(job,state,reason,at) VALUES
		(1,'published','',?1),(1,'published','',?1),(1,'indexed','',?1),(2,'failed','',?1),
		(2,'indexed','',?2)`, old, now.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO storage_incidents(opened_at,reason,affected) VALUES(?,'mount_unavailable',88)`, old); err != nil {
		t.Fatal(err)
	}
	if err := s.GenerateRoyalDecrees(ctx, now); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkNoticeRead(ctx, "incident:1", now); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkNoticeRead(ctx, "incident:1", now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkNoticeRead(ctx, "incident:99", now); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("invalid notification accepted: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	s = reopened
	if err := s.GenerateRoyalDecrees(ctx, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	got, err := s.Notices(ctx)
	if err != nil || len(got) != 4 || got[0].ID != "incident:1" || !got[0].Active || got[0].ReadAt != now.UnixMilli() {
		t.Fatalf("notices or acknowledgment not retained: %+v %v", got, err)
	}
	for _, row := range got[1:] {
		if row.Period == "daily" {
			want := RoyalTotals{PublishedJobs: 1, IndexedJobs: 1, FailedJobs: 1, StorageIncidents: 1}
			if row.Totals == nil || *row.Totals != want || row.At != now.UnixMilli() {
				t.Fatalf("daily decree includes duplicate, current or wrong evidence: %+v", row)
			}
			return
		}
	}
	t.Fatal("no daily decree")
}
