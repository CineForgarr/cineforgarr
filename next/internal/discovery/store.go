package discovery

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
CREATE TABLE candidates (
    media TEXT NOT NULL,
    tmdb_id INTEGER NOT NULL,
    definition TEXT NOT NULL CHECK(length(definition) <= 16384),
    first_seen INTEGER NOT NULL,
    last_seen INTEGER NOT NULL,
    PRIMARY KEY(media, tmdb_id)
);
CREATE TABLE provenance (
    media TEXT NOT NULL,
    tmdb_id INTEGER NOT NULL,
    source TEXT NOT NULL,
    rank INTEGER NOT NULL,
    seen_at INTEGER NOT NULL,
    PRIMARY KEY(media, tmdb_id, source)
);
CREATE TABLE rules (
    rule_key TEXT PRIMARY KEY,
    definition TEXT NOT NULL CHECK(length(definition) <= 16384)
);
CREATE TABLE settings (name TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE admissions (
    media TEXT NOT NULL,
    tmdb_id INTEGER NOT NULL,
    rule_key TEXT NOT NULL,
    at INTEGER NOT NULL,
    PRIMARY KEY(media, tmdb_id)
);
CREATE INDEX admissions_at ON admissions(at);
CREATE TABLE exclusions (
    media TEXT NOT NULL,
    tmdb_id INTEGER NOT NULL,
    reason TEXT NOT NULL CHECK(length(reason) <= 200),
    at INTEGER NOT NULL,
    PRIMARY KEY(media, tmdb_id)
);
CREATE TABLE lists (
    name TEXT PRIMARY KEY,
    items TEXT NOT NULL,
    updated_at INTEGER NOT NULL
);
CREATE TABLE runs (
    id INTEGER PRIMARY KEY,
    at INTEGER NOT NULL,
    report TEXT NOT NULL
);
`

const schemaV2 = `
CREATE TABLE approvals (
    media TEXT NOT NULL,
    tmdb_id INTEGER NOT NULL,
    at INTEGER NOT NULL,
    PRIMARY KEY(media, tmdb_id)
);
`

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
		return nil, fmt.Errorf("exclusive discovery lock: %w", err)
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
			raw, _ := json.Marshal(Goals{MaxAdmitsPerDay: 20})
			if _, err := tx.ExecContext(ctx, "INSERT INTO settings(name,value) VALUES('goals',?)", string(raw)); err != nil {
				return err
			}
			fallthrough
		case 1:
			if _, err := tx.ExecContext(ctx, schemaV2); err != nil {
				return err
			}
			fallthrough
		case 2:
			if _, err := tx.ExecContext(ctx, schemaV3); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, "PRAGMA user_version=3")
			return err
		case 3:
			return nil
		}
		return fmt.Errorf("discovery schema version %d is newer than this build", v)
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

func (s *Store) SaveRule(ctx context.Context, r Rule) error {
	if err := r.Validate(); err != nil {
		return err
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO rules(rule_key,definition) VALUES(?,?)
		ON CONFLICT(rule_key) DO UPDATE SET definition=excluded.definition`, r.Key, string(raw))
	return err
}

func (s *Store) DeleteRule(ctx context.Context, key string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM rules WHERE rule_key=?", key)
	return err
}

func (s *Store) Rules(ctx context.Context) ([]Rule, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT definition FROM rules ORDER BY rule_key")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Rule{}
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var r Rule
		if err := json.Unmarshal([]byte(raw), &r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) Goals(ctx context.Context) (Goals, error) {
	var raw string
	if err := s.db.QueryRowContext(ctx, "SELECT value FROM settings WHERE name='goals'").Scan(&raw); err != nil {
		return Goals{}, err
	}
	var g Goals
	return g, json.Unmarshal([]byte(raw), &g)
}

func (s *Store) SetGoals(ctx context.Context, g Goals) error {
	if err := g.Validate(); err != nil {
		return err
	}
	raw, _ := json.Marshal(g)
	_, err := s.db.ExecContext(ctx, "UPDATE settings SET value=? WHERE name='goals'", string(raw))
	return err
}

// Exclude prevents a title from ever being admitted automatically.
func (s *Store) Exclude(ctx context.Context, media Media, id int64, reason string, now time.Time) error {
	if (media != Movie && media != Series) || id < 1 || len(reason) > 200 {
		return errors.New("invalid exclusion")
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO exclusions(media,tmdb_id,reason,at) VALUES(?,?,?,?)
		ON CONFLICT(media,tmdb_id) DO UPDATE SET reason=excluded.reason`, media, id, reason, now.UnixMilli())
	return err
}

func (s *Store) Unexclude(ctx context.Context, media Media, id int64) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM exclusions WHERE media=? AND tmdb_id=?", media, id)
	return err
}

func (s *Store) exclusion(ctx context.Context, media Media, id int64) (string, bool, error) {
	var reason string
	err := s.db.QueryRowContext(ctx, "SELECT reason FROM exclusions WHERE media=? AND tmdb_id=?", media, id).Scan(&reason)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return reason, err == nil, err
}

// Approve lets an awaiting candidate be admitted by the next applied run
// that requires approval; budgets and goals still apply then.
func (s *Store) Approve(ctx context.Context, media Media, id int64, now time.Time) error {
	if (media != Movie && media != Series) || id < 1 {
		return errors.New("invalid approval")
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO approvals(media,tmdb_id,at) VALUES(?,?,?)
		ON CONFLICT(media,tmdb_id) DO NOTHING`, media, id, now.UnixMilli())
	return err
}

func (s *Store) approved(ctx context.Context, media Media, id int64) (bool, error) {
	var ok bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM approvals WHERE media=? AND tmdb_id=?)", media, id).Scan(&ok)
	return ok, err
}

// Proposal is a title the last applied run left awaiting approval.
type Proposal struct {
	Decision
	Approved bool `json:"approved"`
}

// Proposals lists the awaiting decisions of the latest applied run that
// have not since been excluded, admitted or added to the library.
func (s *Store) Proposals(ctx context.Context) ([]Proposal, error) {
	out := []Proposal{}
	r, err := s.LastRun(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return out, nil
	} else if err != nil {
		return nil, err
	}
	for _, d := range r.Decisions {
		if d.Outcome != Awaiting {
			continue
		}
		if _, ex, err := s.exclusion(ctx, d.Media, d.TMDBID); err != nil {
			return nil, err
		} else if ex {
			continue
		}
		if was, err := s.admitted(ctx, d.Media, d.TMDBID); err != nil {
			return nil, err
		} else if was {
			continue
		}
		ok, err := s.approved(ctx, d.Media, d.TMDBID)
		if err != nil {
			return nil, err
		}
		out = append(out, Proposal{Decision: d, Approved: ok})
	}
	return out, nil
}

// AdmittedToday counts admissions in the last 24 hours.
func (s *Store) AdmittedToday(ctx context.Context, now time.Time) (int, error) {
	_, _, total, err := s.admissionCounts(ctx, now)
	return total, err
}

func (s *Store) admitted(ctx context.Context, media Media, id int64) (bool, error) {
	var ok bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM admissions WHERE media=? AND tmdb_id=?)", media, id).Scan(&ok)
	return ok, err
}

// admissionCounts returns admissions per rule in the last day and week, and
// the global count in the last day.
func (s *Store) admissionCounts(ctx context.Context, now time.Time) (day, week map[string]int, total int, err error) {
	day, week = map[string]int{}, map[string]int{}
	rows, err := s.db.QueryContext(ctx, "SELECT rule_key, at FROM admissions WHERE at>?", now.Add(-7*24*time.Hour).UnixMilli())
	if err != nil {
		return nil, nil, 0, err
	}
	defer rows.Close()
	dayStart := now.Add(-24 * time.Hour).UnixMilli()
	for rows.Next() {
		var k string
		var at int64
		if err := rows.Scan(&k, &at); err != nil {
			return nil, nil, 0, err
		}
		week[k]++
		if at > dayStart {
			day[k]++
			total++
		}
	}
	return day, week, total, rows.Err()
}

func (s *Store) recordAdmission(ctx context.Context, c Candidate, rule string, now time.Time) error {
	_, err := s.db.ExecContext(ctx, "INSERT OR IGNORE INTO admissions(media,tmdb_id,rule_key,at) VALUES(?,?,?,?)", c.Media, c.TMDBID, rule, now.UnixMilli())
	return err
}

func (s *Store) ingest(ctx context.Context, cs []Candidate, now time.Time) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		for _, c := range cs {
			srcs := c.Sources
			c.Sources = nil
			raw, err := json.Marshal(c)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO candidates(media,tmdb_id,definition,first_seen,last_seen) VALUES(?,?,?,?,?)
				ON CONFLICT(media,tmdb_id) DO UPDATE SET definition=excluded.definition,last_seen=excluded.last_seen`,
				c.Media, c.TMDBID, string(raw), now.UnixMilli(), now.UnixMilli()); err != nil {
				return err
			}
			for _, p := range srcs {
				if _, err := tx.ExecContext(ctx, `INSERT INTO provenance(media,tmdb_id,source,rank,seen_at) VALUES(?,?,?,?,?)
					ON CONFLICT(media,tmdb_id,source) DO UPDATE SET rank=excluded.rank,seen_at=excluded.seen_at`,
					c.Media, c.TMDBID, p.Source, p.Rank, now.UnixMilli()); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func (s *Store) saveRun(ctx context.Context, r Report, now time.Time) (int64, error) {
	raw, err := json.Marshal(r)
	if err != nil {
		return 0, err
	}
	var id int64
	err = s.tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "INSERT INTO runs(at,report) VALUES(?,?)", now.UnixMilli(), string(raw))
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "DELETE FROM runs WHERE id <= ?", id-50)
		return err
	})
	return id, err
}

// LastRun returns the most recent applied run report.
func (s *Store) LastRun(ctx context.Context) (Report, error) {
	var raw string
	var id int64
	if err := s.db.QueryRowContext(ctx, "SELECT id, report FROM runs ORDER BY id DESC LIMIT 1").Scan(&id, &raw); err != nil {
		return Report{}, err
	}
	var r Report
	err := json.Unmarshal([]byte(raw), &r)
	r.RunID = id
	return r, err
}

// SaveList stores an operator-curated list (validated strictly).
func (s *Store) SaveList(ctx context.Context, name string, items []Candidate, now time.Time) error {
	if !keyPattern.MatchString(name) || len(items) > 20000 {
		return errors.New("list needs a lowercase name and at most 20000 entries")
	}
	for _, c := range items {
		if err := c.Validate(); err != nil {
			return err
		}
	}
	raw, err := json.Marshal(items)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO lists(name,items,updated_at) VALUES(?,?,?)
		ON CONFLICT(name) DO UPDATE SET items=excluded.items, updated_at=excluded.updated_at`, "list:"+name, string(raw), now.UnixMilli())
	return err
}

func (s *Store) DeleteList(ctx context.Context, name string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM lists WHERE name=?", "list:"+name)
	return err
}

type ListInfo struct {
	Name      string `json:"name"`
	Items     int    `json:"items"`
	UpdatedAt int64  `json:"updated_at"`
}

// Lists returns stored lists as sources (named "list:<name>") and summaries.
func (s *Store) Lists(ctx context.Context) ([]Source, []ListInfo, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT name, items, updated_at FROM lists ORDER BY name")
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var sources []Source
	infos := []ListInfo{}
	for rows.Next() {
		var name, raw string
		var at int64
		if err := rows.Scan(&name, &raw, &at); err != nil {
			return nil, nil, err
		}
		var items []Candidate
		if err := json.Unmarshal([]byte(raw), &items); err != nil {
			return nil, nil, err
		}
		sources = append(sources, ListSource{Name: name, Items: items})
		infos = append(infos, ListInfo{Name: name, Items: len(items), UpdatedAt: at})
	}
	return sources, infos, rows.Err()
}

type Exclusion struct {
	Media  Media  `json:"media"`
	TMDBID int64  `json:"tmdb_id"`
	Reason string `json:"reason"`
	At     int64  `json:"at"`
}

func (s *Store) Exclusions(ctx context.Context) ([]Exclusion, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT media, tmdb_id, reason, at FROM exclusions ORDER BY at DESC LIMIT 1000")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Exclusion{}
	for rows.Next() {
		var e Exclusion
		if err := rows.Scan(&e.Media, &e.TMDBID, &e.Reason, &e.At); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
