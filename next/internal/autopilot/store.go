package autopilot

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"syscall"
	"time"

	_ "modernc.org/sqlite"
)

const schemaV1 = `
CREATE TABLE settings (name TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE journal (
    id INTEGER PRIMARY KEY,
    at INTEGER NOT NULL,
    entry TEXT NOT NULL CHECK(length(entry) <= 16384)
);
INSERT INTO settings(name,value) VALUES('mode','shadow');
`

// journalLimit bounds the journal; older entries are dropped.
const journalLimit = 500

type Store struct {
	db   *sql.DB
	lock *os.File
}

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
		return nil, fmt.Errorf("exclusive autopilot lock: %w", err)
	}
	dsn := url.URL{Scheme: "file", Path: path, RawQuery: "_pragma=busy_timeout(5000)&_pragma=synchronous(FULL)&_txlock=immediate"}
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
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var v int
	if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&v); err != nil {
		return err
	}
	switch v {
	case 0:
		if _, err := tx.ExecContext(ctx, schemaV1); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "PRAGMA user_version=1"); err != nil {
			return err
		}
	case 1:
	default:
		return fmt.Errorf("autopilot schema version %d is newer than this build", v)
	}
	return tx.Commit()
}

type Settings struct {
	Mode                 Mode   `json:"mode"`
	LastDiscoveryPreview string `json:"-"`
}

func (s *Store) Settings(ctx context.Context) (Settings, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT name, value FROM settings")
	if err != nil {
		return Settings{}, err
	}
	defer rows.Close()
	var out Settings
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return Settings{}, err
		}
		switch k {
		case "mode":
			out.Mode = Mode(v)
		case "last_discovery_preview":
			out.LastDiscoveryPreview = v
		}
	}
	if err := rows.Err(); err != nil {
		return Settings{}, err
	}
	if !out.Mode.Valid() {
		return Settings{}, fmt.Errorf("stored autopilot mode %q is invalid", out.Mode)
	}
	return out, nil
}

func (s *Store) set(ctx context.Context, name, value string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO settings(name,value) VALUES(?,?)
		ON CONFLICT(name) DO UPDATE SET value=excluded.value`, name, value)
	return err
}

func (s *Store) setMode(ctx context.Context, m Mode) error {
	if !m.Valid() {
		return errors.New("mode must be off, shadow, assisted or autonomous")
	}
	return s.set(ctx, "mode", string(m))
}

func (s *Store) setLastDiscoveryPreview(ctx context.Context, day string) error {
	return s.set(ctx, "last_discovery_preview", day)
}

// record appends a tick, or folds it into the previous entry when nothing
// differs, so a quiet library does not flood the journal.
func (s *Store) record(ctx context.Context, t Tick) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var id int64
	var raw string
	err = tx.QueryRowContext(ctx, "SELECT id, entry FROM journal ORDER BY id DESC LIMIT 1").Scan(&id, &raw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	if err == nil {
		var last Tick
		if json.Unmarshal([]byte(raw), &last) == nil && last.same(t) {
			last.Until, last.Repeats = t.At, last.Repeats+1
			b, _ := json.Marshal(last)
			if _, err := tx.ExecContext(ctx, "UPDATE journal SET entry=? WHERE id=?", string(b), id); err != nil {
				return 0, err
			}
			return id, tx.Commit()
		}
	}
	b, err := json.Marshal(t)
	if err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, "INSERT INTO journal(at, entry) VALUES(?,?)", t.At, string(b))
	if err != nil {
		return 0, err
	}
	if id, err = res.LastInsertId(); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM journal WHERE id <= ?", id-journalLimit); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// Journal returns the newest entries first.
func (s *Store) Journal(ctx context.Context, limit int) ([]Tick, error) {
	if limit <= 0 || limit > journalLimit {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, "SELECT id, entry FROM journal ORDER BY id DESC LIMIT ?", limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Tick{}
	for rows.Next() {
		var id int64
		var raw string
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		var t Tick
		if err := json.Unmarshal([]byte(raw), &t); err != nil {
			return nil, err
		}
		t.ID = id
		out = append(out, t)
	}
	return out, rows.Err()
}

// SetMode changes the mode, applies the matching holds at once and records
// the change.
func (p *Pilot) SetMode(ctx context.Context, m Mode, now time.Time) error {
	set, err := p.Store.Settings(ctx)
	if err != nil {
		return err
	}
	if err := p.Store.setMode(ctx, m); err != nil {
		return err
	}
	if set.Mode == m {
		return nil
	}
	actions := []Action{{Area: "mode", Applied: true, Summary: fmt.Sprintf("mode changed from %s to %s", set.Mode, m), Reason: "operator"}}
	holds, err := p.holds(ctx, m, now)
	if err != nil {
		return err
	}
	if m == Shadow {
		// Preview discovery on the next pass.
		if err := p.Store.setLastDiscoveryPreview(ctx, ""); err != nil {
			return err
		}
	}
	_, err = p.Store.record(ctx, Tick{At: now.UnixMilli(), Until: now.UnixMilli(), Mode: m, Actions: append(actions, holds...)})
	return err
}
