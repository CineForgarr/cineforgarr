// Package health consolidates the operator's warnings (Library Doctor
// findings, work needing intervention, indexer cooldowns, resource pressure)
// into one list, and records acknowledgements.
//
// An acknowledgement hides an issue from the active view only while the
// issue is materially unchanged. Each issue carries a fingerprint of its
// material facts (for example the affected count and recorded reason, never
// timestamps); when the fingerprint changes, the issue resurfaces as active
// and is marked as changed since it was acknowledged. Acknowledgements are
// append-only, so the history of who acknowledged what, and when, is kept.
// Acknowledging never changes the underlying evidence or work.
package health

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

type Severity string

const (
	Critical Severity = "critical"
	Warning  Severity = "warning"
	Info     Severity = "info"
)

// Issue is one consolidated warning.
type Issue struct {
	Key         string   `json:"key"`
	Source      string   `json:"source"` // doctor, queue, indexer, resources
	Code        string   `json:"code"`
	Severity    Severity `json:"severity"`
	Title       string   `json:"title"`
	Detail      string   `json:"detail,omitempty"`
	Link        string   `json:"link,omitempty"`
	Fingerprint string   `json:"fingerprint"`
	// Ack is the newest acknowledgement of this key, if any.
	Ack *Ack `json:"ack,omitempty"`
	// Changed is set when the issue was acknowledged in a different state.
	Changed bool `json:"changed,omitempty"`
}

// Ack is one recorded acknowledgement.
type Ack struct {
	Key         string `json:"key"`
	Fingerprint string `json:"fingerprint"`
	Title       string `json:"title"`
	By          string `json:"by"`
	At          int64  `json:"at"`
}

// View is the consolidated health state.
type View struct {
	At           int64   `json:"at"`
	Active       []Issue `json:"active"`
	Acknowledged []Issue `json:"acknowledged"`
	History      []Ack   `json:"history"`
}

// Fingerprint hashes an issue's material facts.
func Fingerprint(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:8])
}

var (
	ErrUnknownIssue = errors.New("no current issue has this key")
	ErrStale        = errors.New("the issue changed since it was shown; review it again")
)

type Store struct{ db *sql.DB }

func Open(ctx context.Context, path string) (*Store, error) {
	dsn := url.URL{Scheme: "file", Path: path, RawQuery: "_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(FULL)"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS acks(
		id INTEGER PRIMARY KEY,
		key TEXT NOT NULL CHECK(length(key) BETWEEN 1 AND 300),
		fingerprint TEXT NOT NULL CHECK(length(fingerprint) BETWEEN 1 AND 64),
		title TEXT NOT NULL CHECK(length(title) <= 300),
		by TEXT NOT NULL CHECK(length(by) BETWEEN 1 AND 100),
		at INTEGER NOT NULL);
		CREATE INDEX IF NOT EXISTS acks_key ON acks(key, id);`); err != nil {
		db.Close()
		return nil, err
	}
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		if err := os.Chmod(p, 0o600); err != nil && !errors.Is(err, os.ErrNotExist) {
			db.Close()
			return nil, err
		}
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

// Acknowledge records that by has reviewed issue key in the state the
// fingerprint names. It is refused unless that is the issue's current state,
// so a person cannot acknowledge a change they have not seen.
func (s *Store) Acknowledge(ctx context.Context, current []Issue, key, fingerprint, by string, now time.Time) error {
	i := slices.IndexFunc(current, func(x Issue) bool { return x.Key == key })
	if i < 0 {
		return ErrUnknownIssue
	}
	if current[i].Fingerprint != fingerprint {
		return ErrStale
	}
	if by == "" || len(by) > 100 {
		return errors.New("acknowledging user is required")
	}
	title := current[i].Title
	if len(title) > 300 {
		title = title[:300]
	}
	_, err := s.db.ExecContext(ctx, "INSERT INTO acks(key,fingerprint,title,by,at) VALUES(?,?,?,?,?)",
		key, fingerprint, title, by, now.UnixMilli())
	return err
}

// History returns the newest acknowledgements first.
func (s *Store) History(ctx context.Context, limit int) ([]Ack, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT key,fingerprint,title,by,at FROM acks ORDER BY id DESC LIMIT ?", limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Ack{}
	for rows.Next() {
		var a Ack
		if err := rows.Scan(&a.Key, &a.Fingerprint, &a.Title, &a.By, &a.At); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) latest(ctx context.Context) (map[string]Ack, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT key,fingerprint,title,by,at FROM acks
		WHERE id IN (SELECT max(id) FROM acks GROUP BY key)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Ack{}
	for rows.Next() {
		var a Ack
		if err := rows.Scan(&a.Key, &a.Fingerprint, &a.Title, &a.By, &a.At); err != nil {
			return nil, err
		}
		out[a.Key] = a
	}
	return out, rows.Err()
}

var rank = map[Severity]int{Critical: 0, Warning: 1, Info: 2}

// View partitions the current issues by their newest acknowledgement.
func (s *Store) View(ctx context.Context, current []Issue, now time.Time) (View, error) {
	v := View{At: now.UnixMilli(), Active: []Issue{}, Acknowledged: []Issue{}}
	acks, err := s.latest(ctx)
	if err != nil {
		return v, err
	}
	for _, is := range current {
		if a, ok := acks[is.Key]; ok {
			is.Ack = &a
			if a.Fingerprint == is.Fingerprint {
				v.Acknowledged = append(v.Acknowledged, is)
				continue
			}
			is.Changed = true
		}
		v.Active = append(v.Active, is)
	}
	order := func(a, b Issue) int {
		if rank[a.Severity] != rank[b.Severity] {
			return rank[a.Severity] - rank[b.Severity]
		}
		return strings.Compare(a.Key, b.Key)
	}
	slices.SortStableFunc(v.Active, order)
	slices.SortStableFunc(v.Acknowledged, order)
	v.History, err = s.History(ctx, 100)
	return v, err
}
