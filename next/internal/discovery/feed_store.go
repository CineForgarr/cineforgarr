package discovery

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"
)

// schemaV3 adds feed subscriptions and the library-preset application
// journal. Existing rules, lists, admissions and approvals are untouched.
const schemaV3 = `
CREATE TABLE feeds (
    feed_key TEXT PRIMARY KEY,
    definition TEXT NOT NULL CHECK(length(definition) <= 16384)
);
CREATE TABLE preset_applications (
    id INTEGER PRIMARY KEY,
    preset TEXT NOT NULL,
    version INTEGER NOT NULL,
    at INTEGER NOT NULL,
    changes TEXT NOT NULL,
    rolled_back_at INTEGER
);
`

// Feeds returns every stored feed, enabled or not.
func (s *Store) Feeds(ctx context.Context) ([]Feed, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT definition FROM feeds ORDER BY feed_key")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Feed{}
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var f Feed
		if err := json.Unmarshal([]byte(raw), &f); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// Feed returns one feed, or sql.ErrNoRows.
func (s *Store) Feed(ctx context.Context, key string) (Feed, error) {
	var raw string
	if err := s.db.QueryRowContext(ctx, "SELECT definition FROM feeds WHERE feed_key=?", key).Scan(&raw); err != nil {
		return Feed{}, err
	}
	var f Feed
	return f, json.Unmarshal([]byte(raw), &f)
}

func putFeed(ctx context.Context, tx *sql.Tx, f Feed) error {
	if err := f.Validate(); err != nil {
		return err
	}
	raw, err := json.Marshal(f)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO feeds(feed_key,definition) VALUES(?,?)
		ON CONFLICT(feed_key) DO UPDATE SET definition=excluded.definition`, f.Key, string(raw))
	return err
}

func putRule(ctx context.Context, tx *sql.Tx, r Rule) error {
	if err := r.Validate(); err != nil {
		return err
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO rules(rule_key,definition) VALUES(?,?)
		ON CONFLICT(rule_key) DO UPDATE SET definition=excluded.definition`, r.Key, string(raw))
	return err
}

// SaveFeed stores a feed and its generated rule together, so a feed never
// exists without the budgets that bound it.
func (s *Store) SaveFeed(ctx context.Context, f Feed, r Rule) error {
	if r.Key != f.RuleKey() || len(r.Sources) != 1 || r.Sources[0] != f.SourceKey() {
		return errors.New("a feed's rule must be its generated rule")
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		if err := putFeed(ctx, tx, f); err != nil {
			return err
		}
		return putRule(ctx, tx, r)
	})
}

// DeleteFeed removes a feed and its generated rule. Titles it added, their
// admission history and any approvals are kept: removing a source never
// removes media.
func (s *Store) DeleteFeed(ctx context.Context, key string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "DELETE FROM feeds WHERE feed_key=?", key)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return sql.ErrNoRows
		}
		_, err = tx.ExecContext(ctx, "DELETE FROM rules WHERE rule_key=?", Feed{Key: key}.RuleKey())
		return err
	})
}

// StateChange is one item a library preset sets. A nil value means absent.
type StateChange struct {
	Type   string          `json:"type"` // "rule", "feed" or "goals"
	Key    string          `json:"key"`
	Before json.RawMessage `json:"before,omitempty"`
	After  json.RawMessage `json:"after,omitempty"`
}

// PresetApplication is a journal entry for one applied library preset.
type PresetApplication struct {
	ID           int64         `json:"id"`
	Preset       string        `json:"preset"`
	Version      int           `json:"version"`
	At           int64         `json:"at"`
	Changes      []StateChange `json:"changes"`
	RolledBackAt int64         `json:"rolled_back_at,omitempty"`
}

// Plan lists the rules, feeds and goals a preset wants. Items not named are
// left as they are.
type Plan struct {
	Rules []Rule `json:"rules"`
	Feeds []Feed `json:"feeds"`
	Goals *Goals `json:"goals,omitempty"`
}

func current(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, typ, key string) (json.RawMessage, error) {
	var raw string
	var err error
	switch typ {
	case "rule":
		err = q.QueryRowContext(ctx, "SELECT definition FROM rules WHERE rule_key=?", key).Scan(&raw)
	case "feed":
		err = q.QueryRowContext(ctx, "SELECT definition FROM feeds WHERE feed_key=?", key).Scan(&raw)
	case "goals":
		err = q.QueryRowContext(ctx, "SELECT value FROM settings WHERE name='goals'").Scan(&raw)
	default:
		return nil, errors.New("unknown state type")
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return json.RawMessage(raw), err
}

func canonical(v any) (json.RawMessage, error) {
	raw, err := json.Marshal(v)
	return json.RawMessage(raw), err
}

func sameJSON(a, b json.RawMessage) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return bytes.Equal(a, b)
	}
	ra, _ := json.Marshal(x)
	rb, _ := json.Marshal(y)
	return bytes.Equal(ra, rb)
}

// diffPlan returns what the plan would change, without writing.
func (s *Store) diffPlan(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, p Plan) ([]StateChange, error) {
	var out []StateChange
	add := func(typ, key string, v any) error {
		after, err := canonical(v)
		if err != nil {
			return err
		}
		before, err := current(ctx, q, typ, key)
		if err != nil {
			return err
		}
		if !sameJSON(before, after) {
			out = append(out, StateChange{Type: typ, Key: key, Before: before, After: after})
		}
		return nil
	}
	for _, f := range p.Feeds {
		if err := f.Validate(); err != nil {
			return nil, fmt.Errorf("feed %s: %w", f.Key, err)
		}
		if err := add("feed", f.Key, f); err != nil {
			return nil, err
		}
	}
	for _, r := range p.Rules {
		if err := r.Validate(); err != nil {
			return nil, fmt.Errorf("rule %s: %w", r.Key, err)
		}
		if err := add("rule", r.Key, r); err != nil {
			return nil, err
		}
	}
	if p.Goals != nil {
		if err := p.Goals.Validate(); err != nil {
			return nil, err
		}
		if err := add("goals", "goals", *p.Goals); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// PreviewPlan reports the changes a plan would make. It writes nothing.
func (s *Store) PreviewPlan(ctx context.Context, p Plan) ([]StateChange, error) {
	return s.diffPlan(ctx, s.db, p)
}

var presetKeyPattern = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)

// ApplyPlan writes a plan in one transaction and journals what changed so
// it can be rolled back.
func (s *Store) ApplyPlan(ctx context.Context, preset string, version int, p Plan, now time.Time) (PresetApplication, error) {
	if !presetKeyPattern.MatchString(preset) || version < 1 {
		return PresetApplication{}, errors.New("invalid preset identity")
	}
	app := PresetApplication{Preset: preset, Version: version, At: now.UnixMilli()}
	err := s.tx(ctx, func(tx *sql.Tx) error {
		changes, err := s.diffPlan(ctx, tx, p)
		if err != nil {
			return err
		}
		for _, c := range changes {
			if err := writeState(ctx, tx, c.Type, c.Key, c.After); err != nil {
				return err
			}
		}
		raw, err := json.Marshal(changes)
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, "INSERT INTO preset_applications(preset,version,at,changes) VALUES(?,?,?,?)", preset, version, app.At, string(raw))
		if err != nil {
			return err
		}
		app.ID, err = res.LastInsertId()
		app.Changes = changes
		return err
	})
	return app, err
}

func writeState(ctx context.Context, tx *sql.Tx, typ, key string, v json.RawMessage) error {
	switch typ {
	case "rule":
		if v == nil {
			_, err := tx.ExecContext(ctx, "DELETE FROM rules WHERE rule_key=?", key)
			return err
		}
		var r Rule
		if err := json.Unmarshal(v, &r); err != nil || r.Key != key {
			return errors.New("stored rule does not match its key")
		}
		return putRule(ctx, tx, r)
	case "feed":
		if v == nil {
			_, err := tx.ExecContext(ctx, "DELETE FROM feeds WHERE feed_key=?", key)
			return err
		}
		var f Feed
		if err := json.Unmarshal(v, &f); err != nil || f.Key != key {
			return errors.New("stored feed does not match its key")
		}
		return putFeed(ctx, tx, f)
	case "goals":
		var g Goals
		if v == nil || json.Unmarshal(v, &g) != nil || g.Validate() != nil {
			return errors.New("stored goals are invalid")
		}
		raw, _ := json.Marshal(g)
		_, err := tx.ExecContext(ctx, "UPDATE settings SET value=? WHERE name='goals'", string(raw))
		return err
	}
	return errors.New("unknown state type")
}

// PresetApplications returns the most recent journal entries, newest first.
func (s *Store) PresetApplications(ctx context.Context, limit int) ([]PresetApplication, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	rows, err := s.db.QueryContext(ctx, "SELECT id, preset, version, at, changes, COALESCE(rolled_back_at,0) FROM preset_applications ORDER BY id DESC LIMIT ?", limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PresetApplication{}
	for rows.Next() {
		var a PresetApplication
		var raw string
		if err := rows.Scan(&a.ID, &a.Preset, &a.Version, &a.At, &raw, &a.RolledBackAt); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &a.Changes); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// RollbackResult says what a rollback restored and what it left alone
// because the operator changed it after the preset was applied.
type RollbackResult struct {
	Restored []StateChange `json:"restored"`
	Kept     []StateChange `json:"kept_operator_changes"`
}

// ErrAlreadyRolledBack is returned for a second rollback of one application.
var ErrAlreadyRolledBack = errors.New("this preset application was already rolled back")

// RollbackPreset restores each item the application changed, but only if it
// still holds exactly what the preset wrote. Later operator edits win.
// Titles admitted in the meantime stay in the library.
func (s *Store) RollbackPreset(ctx context.Context, id int64, now time.Time) (RollbackResult, error) {
	res := RollbackResult{Restored: []StateChange{}, Kept: []StateChange{}}
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var raw string
		var rolled sql.NullInt64
		if err := tx.QueryRowContext(ctx, "SELECT changes, rolled_back_at FROM preset_applications WHERE id=?", id).Scan(&raw, &rolled); err != nil {
			return err
		}
		if rolled.Valid {
			return ErrAlreadyRolledBack
		}
		var changes []StateChange
		if err := json.Unmarshal([]byte(raw), &changes); err != nil {
			return err
		}
		for i := len(changes) - 1; i >= 0; i-- {
			c := changes[i]
			held, err := current(ctx, tx, c.Type, c.Key)
			if err != nil {
				return err
			}
			if !sameJSON(held, c.After) {
				res.Kept = append(res.Kept, c)
				continue
			}
			if c.Type == "goals" && c.Before == nil {
				res.Kept = append(res.Kept, c)
				continue
			}
			if err := writeState(ctx, tx, c.Type, c.Key, c.Before); err != nil {
				return err
			}
			res.Restored = append(res.Restored, c)
		}
		_, err := tx.ExecContext(ctx, "UPDATE preset_applications SET rolled_back_at=? WHERE id=?", now.UnixMilli(), id)
		return err
	})
	return res, err
}
