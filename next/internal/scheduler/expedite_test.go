package scheduler

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

// A feed observation may bring a backed-off search forward once. It must
// never create work, rerun a running task, skip pauses, or let a recurring
// feed item defeat retry backoff.
func TestExpediteMovesBackedOffSearchOncePerCause(t *testing.T) {
	ctx := context.Background()
	s, _ := open(t, func(p *Policy) { p.BaseBackoff = time.Hour; p.MaxBackoff = 4 * time.Hour; p.MaxAttempts = 5 })
	id := add(t, s, KindMovieSearch, "movie:900001", "", 50, t0)

	// The search ran and backed off for an hour.
	ls, _ := s.Lease(ctx, Conditions{}, t0)
	if len(ls) != 1 {
		t.Fatal("not dispatched")
	}
	if err := s.Complete(ctx, ls[0], Outcome{Result: Retry, Detail: "no eligible release"}, t0); err != nil {
		t.Fatal(err)
	}
	now := t0.Add(time.Minute)
	if ls, _ := s.Lease(ctx, Conditions{}, now); len(ls) != 0 {
		t.Fatal("backoff not applied")
	}

	moved, err := s.Expedite(ctx, KindMovieSearch, "movie:900001", "demo:release-a", now)
	if err != nil || !moved {
		t.Fatalf("expedite: %v %v", moved, err)
	}
	task, _ := s.Task(ctx, id)
	if task.DueAt != now.UnixMilli() || task.Attempts != 1 || task.Detail != "expedited: demo:release-a" {
		t.Fatalf("task after expedite: %+v", task)
	}
	ls, _ = s.Lease(ctx, Conditions{}, now)
	if len(ls) != 1 || ls[0].Task.ID != id {
		t.Fatalf("expedited task not dispatched: %v", subjects(ls))
	}

	// While it runs, nothing is moved and the cause is not spent.
	if moved, err := s.Expedite(ctx, KindMovieSearch, "movie:900001", "demo:release-b", now); moved || err != nil {
		t.Fatalf("leased task moved: %v %v", moved, err)
	}
	if err := s.Complete(ctx, ls[0], Outcome{Result: Retry, Detail: "release rejected"}, now); err != nil {
		t.Fatal(err)
	}
	later := now.Add(time.Minute)
	// The same feed item again: already used, backoff stands.
	if moved, err := s.Expedite(ctx, KindMovieSearch, "movie:900001", "demo:release-a", later); moved || err != nil {
		t.Fatalf("recurring item defeated backoff: %v %v", moved, err)
	}
	if task, _ := s.Task(ctx, id); task.DueAt <= later.UnixMilli() {
		t.Fatalf("backoff lost: %+v", task)
	}
	// A different, new item may move it once more.
	if moved, err := s.Expedite(ctx, KindMovieSearch, "movie:900001", "demo:release-b", later); !moved || err != nil {
		t.Fatalf("new item ignored: %v %v", moved, err)
	}

	// Never creates work for an unknown subject.
	if moved, err := s.Expedite(ctx, KindMovieSearch, "movie:424242", "demo:release-c", later); moved || err != nil {
		t.Fatalf("created work: %v %v", moved, err)
	}
	if ts, _ := s.Tasks(ctx, []State{Queued, Leased}, 10); len(ts) != 1 {
		t.Fatalf("tasks: %d", len(ts))
	}

	// Pauses still apply after an expedite.
	if err := s.Pause(ctx, "global", "operator", later); err != nil {
		t.Fatal(err)
	}
	if ls, _ := s.Lease(ctx, Conditions{}, later); len(ls) != 0 {
		t.Fatal("expedite bypassed a pause")
	}

	// An already-due task is left as is, and the cause is recorded.
	other := add(t, s, KindEpisodeSearch, "tv:900002:s01", "", 50, later)
	if moved, err := s.Expedite(ctx, KindEpisodeSearch, "tv:900002:s01", "demo:pack", later.Add(time.Second)); moved || err != nil {
		t.Fatalf("due task: %v %v", moved, err)
	}
	if task, _ := s.Task(ctx, other); task.DueAt != later.UnixMilli() || task.Detail != "" {
		t.Fatalf("due task changed: %+v", task)
	}

	for _, bad := range [][3]string{{"Bad Kind", "s", "c"}, {KindMovieSearch, "", "c"}, {KindMovieSearch, "s", ""}, {KindMovieSearch, "s", "a\nb"}} {
		if _, err := s.Expedite(ctx, bad[0], bad[1], bad[2], later); !errors.Is(err, ErrInvalidTask) {
			t.Errorf("%q accepted: %v", bad, err)
		}
	}
}

// Old causes expire, so the table stays bounded.
func TestExpediteCausesExpire(t *testing.T) {
	ctx := context.Background()
	s, path := open(t, nil)
	if _, err := s.Expedite(ctx, KindMovieSearch, "movie:1", "demo:old", t0); err != nil {
		t.Fatal(err)
	}
	add(t, s, KindMovieSearch, "movie:1", "", 50, t0)
	if _, err := s.Expedite(ctx, KindMovieSearch, "movie:1", "demo:old", t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Expedite(ctx, KindMovieSearch, "movie:2", "demo:new", t0.Add(ExpediteRetention+2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow("SELECT count(*) FROM expedites").Scan(&n); err != nil || n != 0 {
		t.Fatalf("expired causes kept: %d %v", n, err)
	}
}

// A version 1 scheduler database is upgraded in place, keeping its tasks.
func TestSchedulerSchemaUpgradesFromV1(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v1.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(schemaV1 + `INSERT INTO settings(name,value) VALUES('policy','{}');
		INSERT INTO tasks(kind,subject,origin,priority,external_write,state,created_at,due_at,updated_at)
		VALUES('movie_search','movie:7','backlog',50,0,'queued',1,1,1); PRAGMA user_version=1;`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if ts, err := s.Tasks(ctx, []State{Queued}, 10); err != nil || len(ts) != 1 || ts[0].Subject != "movie:7" {
		t.Fatalf("v1 tasks lost: %+v %v", ts, err)
	}
	if _, err := s.Expedite(ctx, KindMovieSearch, "movie:7", "demo:x", time.UnixMilli(5)); err != nil {
		t.Fatalf("expedites table missing after upgrade: %v", err)
	}
}
