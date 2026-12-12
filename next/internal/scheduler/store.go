package scheduler

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	_ "modernc.org/sqlite"
)

const schemaV1 = `
CREATE TABLE tasks (
    id INTEGER PRIMARY KEY,
    kind TEXT NOT NULL,
    subject TEXT NOT NULL CHECK(length(subject) BETWEEN 1 AND 200),
    library TEXT NOT NULL DEFAULT '',
    rule TEXT NOT NULL DEFAULT '',
    indexer TEXT NOT NULL DEFAULT '',
    origin TEXT NOT NULL CHECK(origin IN ('backlog','monitor','manual','discovery','system')),
    priority INTEGER NOT NULL CHECK(priority BETWEEN 0 AND 100),
    external_write INTEGER NOT NULL CHECK(external_write IN (0,1)),
    state TEXT NOT NULL CHECK(state IN ('queued','leased','done','failed','obsolete','canceled','requires_intervention')),
    created_at INTEGER NOT NULL,
    due_at INTEGER NOT NULL,
    attempts INTEGER NOT NULL DEFAULT 0,
    lease_until INTEGER,
    lease_token TEXT,
    last_outcome TEXT NOT NULL DEFAULT '',
    detail TEXT NOT NULL DEFAULT '' CHECK(length(detail) <= 500),
    updated_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX tasks_open ON tasks(kind,subject) WHERE state IN ('queued','leased');
CREATE INDEX tasks_state_due ON tasks(state,due_at);
CREATE TABLE dispatches (
    id INTEGER PRIMARY KEY,
    task INTEGER NOT NULL REFERENCES tasks(id),
    kind TEXT NOT NULL,
    library TEXT NOT NULL,
    rule TEXT NOT NULL,
    indexer TEXT NOT NULL,
    at INTEGER NOT NULL
);
CREATE INDEX dispatches_at ON dispatches(at);
CREATE TABLE pauses (
    scope TEXT PRIMARY KEY,
    reason TEXT NOT NULL CHECK(length(reason) <= 200),
    at INTEGER NOT NULL
);
CREATE TABLE settings (
    name TEXT PRIMARY KEY,
    value TEXT NOT NULL
);
`

// schemaV2 records which feed observations already moved a task forward,
// so one recurring feed item cannot defeat a task's retry backoff.
const schemaV2 = `
CREATE TABLE expedites (
    kind TEXT NOT NULL,
    subject TEXT NOT NULL,
    cause TEXT NOT NULL CHECK(length(cause) BETWEEN 1 AND 200),
    at INTEGER NOT NULL,
    PRIMARY KEY(kind,subject,cause)
);
CREATE INDEX expedites_at ON expedites(at);
`

var (
	ErrStaleLease   = errors.New("lease is not held (expired, completed or unknown)")
	ErrIntervention = errors.New("subject requires operator intervention before it can be scheduled again")
	ErrInvalidTask  = errors.New("invalid task")
)

type State string

const (
	Queued       State = "queued"
	Leased       State = "leased"
	Done         State = "done"
	Failed       State = "failed"
	Obsolete     State = "obsolete"
	Canceled     State = "canceled"
	Intervention State = "requires_intervention"
)

// Task is a unit of schedulable work. Subject identifies what the work is
// about (for example "movie:603" or "tv:1399:s01"); kind+subject is unique
// among open tasks.
type Task struct {
	ID            int64  `json:"id"`
	Kind          string `json:"kind"`
	Subject       string `json:"subject"`
	Library       string `json:"library,omitempty"`
	Rule          string `json:"rule,omitempty"`
	Indexer       string `json:"indexer,omitempty"`
	Origin        string `json:"origin"`
	Priority      int    `json:"priority"`
	ExternalWrite bool   `json:"external_write"`
	State         State  `json:"state"`
	CreatedAt     int64  `json:"created_at"`
	DueAt         int64  `json:"due_at"`
	Attempts      int    `json:"attempts"`
	LastOutcome   string `json:"last_outcome,omitempty"`
	Detail        string `json:"detail,omitempty"`
}

func (t Task) validate() error {
	if !kindName.MatchString(t.Kind) || t.Subject == "" || len(t.Subject) > 200 || strings.ContainsAny(t.Subject, "\n\r\t") ||
		len(t.Library) > 64 || len(t.Rule) > 64 || len(t.Indexer) > 64 || t.Priority < 0 || t.Priority > 100 {
		return ErrInvalidTask
	}
	switch t.Origin {
	case "backlog", "monitor", "manual", "discovery", "system":
	default:
		return ErrInvalidTask
	}
	return nil
}

type Store struct {
	db   *sql.DB
	lock *os.File
}

// Open takes an exclusive lock on path for the life of the process.
func Open(ctx context.Context, path string) (*Store, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		return nil, fmt.Errorf("exclusive scheduler lock: %w", err)
	}
	dsn := url.URL{Scheme: "file", Path: path, RawQuery: "_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=synchronous(FULL)&_txlock=immediate"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		lock.Close()
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db, lock: lock}
	if err := s.init(ctx); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error { return errors.Join(s.db.Close(), s.lock.Close()) }

func (s *Store) init(ctx context.Context) error {
	var journal string
	if err := s.db.QueryRowContext(ctx, "PRAGMA journal_mode=WAL").Scan(&journal); err != nil {
		return err
	}
	if journal != "wal" {
		return errors.New("SQLite WAL unavailable")
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		var v int
		if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&v); err != nil {
			return err
		}
		switch v {
		case 0:
			if _, err := tx.ExecContext(ctx, schemaV1); err != nil {
				return err
			}
			raw, _ := json.Marshal(DefaultPolicy())
			if _, err := tx.ExecContext(ctx, "INSERT INTO settings(name,value) VALUES('policy',?)", string(raw)); err != nil {
				return err
			}
			fallthrough
		case 1:
			if _, err := tx.ExecContext(ctx, schemaV2); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, "PRAGMA user_version=2")
			return err
		case 2:
			return nil
		default:
			return fmt.Errorf("scheduler schema version %d is newer than this build", v)
		}
	})
}

func (s *Store) tx(ctx context.Context, run func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := run(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func loadPolicy(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (Policy, error) {
	var raw string
	if err := q.QueryRowContext(ctx, "SELECT value FROM settings WHERE name='policy'").Scan(&raw); err != nil {
		return Policy{}, err
	}
	var p Policy
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return Policy{}, err
	}
	return p, p.Validate()
}

func (s *Store) Policy(ctx context.Context) (Policy, error) { return loadPolicy(ctx, s.db) }

func (s *Store) SetPolicy(ctx context.Context, p Policy) error {
	if err := p.Validate(); err != nil {
		return err
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, "UPDATE settings SET value=? WHERE name='policy'", string(raw))
	return err
}

// PauseScope names "global", "kind:<kind>", "library:<key>" or
// "origin:<origin>".
func validScope(scope string) bool {
	if scope == "global" {
		return true
	}
	k, v, ok := strings.Cut(scope, ":")
	return ok && (k == "kind" || k == "library" || k == "origin") && v != "" && len(v) <= 64
}

// Pause is durable across restarts. Leased work continues to completion;
// only new dispatch stops.
func (s *Store) Pause(ctx context.Context, scope, reason string, now time.Time) error {
	if !validScope(scope) || len(reason) > 200 {
		return errors.New("invalid pause scope or reason")
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO pauses(scope,reason,at) VALUES(?,?,?)
		ON CONFLICT(scope) DO UPDATE SET reason=excluded.reason`, scope, reason, now.UnixMilli())
	return err
}

func (s *Store) Resume(ctx context.Context, scope string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM pauses WHERE scope=?", scope)
	return err
}

var ErrSystemPause = errors.New("this hold belongs to the automation system")
var ErrPauseInput = errors.New("invalid pause scope or reason")

// OperatorPause cannot overwrite a system hold even when the automation
// loop publishes it concurrently with the operator's HTTP request.
func (s *Store) OperatorPause(ctx context.Context, scope, reason string, now time.Time) error {
	if !validScope(scope) || strings.TrimSpace(reason) == "" || len(reason) > 200 || strings.HasPrefix(reason, "system:") {
		return ErrPauseInput
	}
	r, err := s.db.ExecContext(ctx, `INSERT INTO pauses(scope,reason,at) VALUES(?,?,?)
		ON CONFLICT(scope) DO UPDATE SET reason=excluded.reason,at=excluded.at
		WHERE substr(pauses.reason,1,7) <> 'system:'`, scope, reason, now.UnixMilli())
	if err != nil {
		return err
	}
	if n, err := r.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrSystemPause
	}
	return nil
}

func (s *Store) OperatorResume(ctx context.Context, scope string) error {
	if !validScope(scope) {
		return ErrPauseInput
	}
	r, err := s.db.ExecContext(ctx, `DELETE FROM pauses WHERE scope=? AND substr(reason,1,7) <> 'system:'`, scope)
	if err != nil {
		return err
	}
	if n, err := r.RowsAffected(); err != nil {
		return err
	} else if n > 0 {
		return nil
	}
	var reason string
	err = s.db.QueryRowContext(ctx, "SELECT reason FROM pauses WHERE scope=?", scope).Scan(&reason)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if strings.HasPrefix(reason, "system:") {
		return ErrSystemPause
	}
	return nil
}

func (s *Store) Pauses(ctx context.Context) (map[string]string, error) {
	return pauses(ctx, s.db)
}

func pauses(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}) (map[string]string, error) {
	rows, err := q.QueryContext(ctx, "SELECT scope,reason FROM pauses")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, rows.Err()
}

// Enqueue adds a task or merges it into the open task for the same
// kind+subject: priority only rises, and creation time (aging) and due time
// are preserved. A subject whose last task requires intervention is refused.
// A subject that failed permanently is not retried before MaxBackoff, and one
// that succeeded is left alone for RevisitAfter (the existing ID is returned
// with created=false).
func (s *Store) Enqueue(ctx context.Context, t Task, now time.Time) (id int64, created bool, err error) {
	if err := t.validate(); err != nil {
		return 0, false, err
	}
	err = s.tx(ctx, func(tx *sql.Tx) error {
		id, created, err = enqueue(ctx, tx, t, now)
		return err
	})
	return id, created, err
}

func enqueue(ctx context.Context, tx *sql.Tx, t Task, now time.Time) (int64, bool, error) {
	var id int64
	err := tx.QueryRowContext(ctx, "SELECT id FROM tasks WHERE kind=? AND subject=? AND state IN ('queued','leased')", t.Kind, t.Subject).Scan(&id)
	if err == nil {
		_, err = tx.ExecContext(ctx, `UPDATE tasks SET priority=max(priority,?), library=?, rule=?, indexer=?, updated_at=? WHERE id=?`,
			t.Priority, t.Library, t.Rule, t.Indexer, now.UnixMilli(), id)
		return id, false, err
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, false, err
	}
	var last State
	var updated int64
	err = tx.QueryRowContext(ctx, "SELECT state,updated_at FROM tasks WHERE kind=? AND subject=? ORDER BY id DESC LIMIT 1", t.Kind, t.Subject).Scan(&last, &updated)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, false, err
	}
	due := now.UnixMilli()
	switch last {
	case Intervention:
		return 0, false, ErrIntervention
	case Failed, Done:
		p, err := loadPolicy(ctx, tx)
		if err != nil {
			return 0, false, err
		}
		if last == Failed {
			due = max(due, updated+p.MaxBackoff.Milliseconds())
		} else if now.UnixMilli() < updated+p.RevisitAfter.Milliseconds() {
			// Recently completed: nothing to do yet.
			var lastID int64
			err := tx.QueryRowContext(ctx, "SELECT id FROM tasks WHERE kind=? AND subject=? ORDER BY id DESC LIMIT 1", t.Kind, t.Subject).Scan(&lastID)
			return lastID, false, err
		}
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO tasks(kind,subject,library,rule,indexer,origin,priority,external_write,state,created_at,due_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,'queued',?,?,?)`, t.Kind, t.Subject, t.Library, t.Rule, t.Indexer, t.Origin, t.Priority, t.ExternalWrite,
		now.UnixMilli(), due, now.UnixMilli())
	if err != nil {
		return 0, false, err
	}
	id, err = res.LastInsertId()
	return id, true, err
}

type SyncReport struct {
	Added     int `json:"added"`
	Kept      int `json:"kept"`
	Obsoleted int `json:"obsoleted"`
	Blocked   int `json:"blocked_by_intervention"`
}

// Sync reconciles the queued tasks of one origin and set of kinds with the
// current desired set: new subjects are added, existing ones merged, and
// queued tasks no longer desired become obsolete. Leased tasks are never
// touched.
func (s *Store) Sync(ctx context.Context, origin string, kinds []string, desired []Task, now time.Time) (SyncReport, error) {
	return s.sync(ctx, origin, kinds, desired, now, true)
}

// SyncPreview reports what Sync would do and changes nothing: the same
// reconciliation runs inside a transaction that is always rolled back.
func (s *Store) SyncPreview(ctx context.Context, origin string, kinds []string, desired []Task, now time.Time) (SyncReport, error) {
	return s.sync(ctx, origin, kinds, desired, now, false)
}

var errRollback = errors.New("preview rollback")

func (s *Store) sync(ctx context.Context, origin string, kinds []string, desired []Task, now time.Time, commit bool) (SyncReport, error) {
	var rep SyncReport
	want := map[string]bool{}
	for _, t := range desired {
		if t.Origin != origin || !slices.Contains(kinds, t.Kind) {
			return rep, fmt.Errorf("%w: task outside sync scope", ErrInvalidTask)
		}
		if err := t.validate(); err != nil {
			return rep, err
		}
		want[t.Kind+"\x00"+t.Subject] = true
	}
	err := s.tx(ctx, func(tx *sql.Tx) error {
		rep = SyncReport{}
		for _, t := range desired {
			_, created, err := enqueue(ctx, tx, t, now)
			switch {
			case errors.Is(err, ErrIntervention):
				rep.Blocked++
			case err != nil:
				return err
			case created:
				rep.Added++
			default:
				rep.Kept++
			}
		}
		for _, k := range kinds {
			rows, err := tx.QueryContext(ctx, "SELECT id,subject FROM tasks WHERE origin=? AND kind=? AND state='queued'", origin, k)
			if err != nil {
				return err
			}
			var stale []int64
			for rows.Next() {
				var id int64
				var subject string
				if err := rows.Scan(&id, &subject); err != nil {
					rows.Close()
					return err
				}
				if !want[k+"\x00"+subject] {
					stale = append(stale, id)
				}
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
			for _, id := range stale {
				if _, err := tx.ExecContext(ctx, "UPDATE tasks SET state='obsolete', last_outcome='no_longer_wanted', updated_at=? WHERE id=?", now.UnixMilli(), id); err != nil {
					return err
				}
				rep.Obsoleted++
			}
		}
		if !commit {
			return errRollback
		}
		return nil
	})
	if errors.Is(err, errRollback) {
		err = nil
	}
	return rep, err
}

const taskFields = "id,kind,subject,library,rule,indexer,origin,priority,external_write,state,created_at,due_at,attempts,last_outcome,detail"

func scanTask(r interface{ Scan(...any) error }) (Task, error) {
	var t Task
	err := r.Scan(&t.ID, &t.Kind, &t.Subject, &t.Library, &t.Rule, &t.Indexer, &t.Origin, &t.Priority, &t.ExternalWrite, &t.State,
		&t.CreatedAt, &t.DueAt, &t.Attempts, &t.LastOutcome, &t.Detail)
	return t, err
}

func (s *Store) Task(ctx context.Context, id int64) (Task, error) {
	return scanTask(s.db.QueryRowContext(ctx, "SELECT "+taskFields+" FROM tasks WHERE id=?", id))
}

// Tasks lists tasks in the given states (all when empty), newest first.
func (s *Store) Tasks(ctx context.Context, states []State, limit int) ([]Task, error) {
	if limit < 1 || limit > 1000 {
		limit = 200
	}
	q := "SELECT " + taskFields + " FROM tasks"
	args := []any{}
	if len(states) > 0 {
		q += " WHERE state IN (" + strings.TrimSuffix(strings.Repeat("?,", len(states)), ",") + ")"
		for _, st := range states {
			args = append(args, st)
		}
	}
	q += " ORDER BY id DESC LIMIT ?"
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// Cancel removes a queued task. Leased tasks cannot be canceled here; their
// handler must finish or the lease must expire.
func (s *Store) Cancel(ctx context.Context, id int64, now time.Time) error {
	res, err := s.db.ExecContext(ctx, "UPDATE tasks SET state='canceled', last_outcome='canceled_by_operator', updated_at=? WHERE id=? AND state='queued'", now.UnixMilli(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return errors.New("only queued tasks can be canceled")
	}
	return nil
}

// ResolveIntervention records an operator decision for a task that needed
// intervention, allowing the subject to be scheduled again.
func (s *Store) ResolveIntervention(ctx context.Context, id int64, note string, now time.Time) error {
	if len(note) > 200 {
		return errors.New("note too long")
	}
	res, err := s.db.ExecContext(ctx, "UPDATE tasks SET state='canceled', last_outcome='intervention_resolved', detail=?, updated_at=? WHERE id=? AND state='requires_intervention'",
		note, now.UnixMilli(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return errors.New("task does not require intervention")
	}
	return nil
}

func token() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
