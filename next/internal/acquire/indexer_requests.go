package acquire

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"time"
)

var indexerKey = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// ReserveIndexerRequest charges one request before I/O. A crashed request
// remains charged until the UTC day rolls over. It must never be replayed
// simply because provenance of its completion was lost.
func (s *Store) ReserveIndexerRequest(ctx context.Context, key, mode string, limit int, now time.Time) (id int64, wait time.Duration, err error) {
	if !indexerKey.MatchString(key) || limit < 1 || limit > 10_000 {
		return 0, 0, errors.New("invalid indexer identity or request limit")
	}
	if mode != "caps" && mode != "movie" && mode != "tvsearch" && mode != "get" {
		return 0, 0, errors.New("unsupported indexer request mode")
	}
	now = now.UTC()
	day := now.Format(time.DateOnly)
	err = s.tx(ctx, func(tx *sql.Tx) error {
		var until int64
		if err := tx.QueryRowContext(ctx, `SELECT coalesce((SELECT until_ms FROM indexer_cooldowns WHERE indexer_key=?),0)`, key).Scan(&until); err != nil {
			return err
		}
		if until > now.UnixMilli() {
			wait = time.UnixMilli(until).Sub(now)
		}
		var used int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM indexer_requests WHERE indexer_key=? AND utc_day=?`, key, day).Scan(&used); err != nil {
			return err
		}
		midnight := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, time.UTC)
		if used >= limit {
			wait = max(wait, midnight.Sub(now))
		}
		// Optional configured quotas (absent for unregistered fixture keys).
		var hourly, grabs int
		if err := tx.QueryRowContext(ctx, `SELECT coalesce((SELECT hourly_limit FROM indexer_configs WHERE indexer_key=?),0),
			coalesce((SELECT daily_grab_limit FROM indexer_configs WHERE indexer_key=?),0)`, key, key).Scan(&hourly, &grabs); err != nil {
			return err
		}
		if hourly > 0 {
			hourAgo := now.Add(-time.Hour).UnixMilli()
			var inHour int
			var oldest int64
			if err := tx.QueryRowContext(ctx, `SELECT count(*),coalesce(min(reserved_at),0) FROM (SELECT reserved_at FROM indexer_requests
				WHERE indexer_key=? AND reserved_at>? ORDER BY reserved_at DESC LIMIT ?)`, key, hourAgo, hourly).Scan(&inHour, &oldest); err != nil {
				return err
			}
			if inHour >= hourly {
				// The window frees up when the oldest of the last `hourly`
				// requests leaves it.
				wait = max(wait, time.UnixMilli(oldest).Add(time.Hour).Sub(now)+time.Millisecond)
			}
		}
		if mode == "get" && grabs > 0 {
			var grabbed int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM indexer_requests WHERE indexer_key=? AND utc_day=? AND mode='get'`,
				key, day).Scan(&grabbed); err != nil {
				return err
			}
			if grabbed >= grabs {
				wait = max(wait, midnight.Sub(now))
			}
		}
		if wait > 0 {
			return nil
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO indexer_requests(indexer_key,mode,utc_day,reserved_at) VALUES(?,?,?,?)`, key, mode, day, now.UnixMilli())
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		return err
	})
	if err != nil {
		return 0, 0, err
	}
	return id, wait, nil
}

// CompleteIndexerRequest records only a normalized outcome, not provider
// text, search terms, URLs or credentials. A shorter cooldown never reduces
// an existing longer cooldown.
func (s *Store) CompleteIndexerRequest(ctx context.Context, id int64, outcome string, cooldown time.Duration, now time.Time) error {
	switch outcome {
	case "ok", "authentication", "rate_limit", "provider_outage", "malformed_response", "unsafe_url", "unsupported_capability", "canceled":
	default:
		return errors.New("invalid indexer request outcome")
	}
	if id < 1 || cooldown < 0 || cooldown > 24*time.Hour {
		return errors.New("invalid indexer request completion")
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		var key string
		if err := tx.QueryRowContext(ctx, `UPDATE indexer_requests SET completed_at=?, outcome=? WHERE id=? AND completed_at IS NULL RETURNING indexer_key`, now.UnixMilli(), outcome, id).Scan(&key); err != nil {
			return err
		}
		if cooldown > 0 {
			_, err := tx.ExecContext(ctx, `INSERT INTO indexer_cooldowns(indexer_key,until_ms) VALUES(?,?)
				ON CONFLICT(indexer_key) DO UPDATE SET until_ms=max(until_ms,excluded.until_ms)`, key, now.Add(cooldown).UnixMilli())
			return err
		}
		return nil
	})
}

type IndexerRequestEvent struct {
	ID          int64  `json:"id"`
	Mode        string `json:"mode"`
	ReservedAt  int64  `json:"reserved_unix_ms"`
	CompletedAt *int64 `json:"completed_unix_ms,omitempty"`
	Outcome     string `json:"outcome"`
}

func (s *Store) IndexerHistory(ctx context.Context, key string, limit int) ([]IndexerRequestEvent, error) {
	if !indexerKey.MatchString(key) || limit < 1 || limit > 200 {
		return nil, errors.New("invalid indexer history request")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,mode,reserved_at,completed_at,outcome FROM indexer_requests
		WHERE indexer_key=? ORDER BY id DESC LIMIT ?`, key, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var events []IndexerRequestEvent
	for rows.Next() {
		var e IndexerRequestEvent
		if err := rows.Scan(&e.ID, &e.Mode, &e.ReservedAt, &e.CompletedAt, &e.Outcome); err != nil {
			return nil, err
		}
		events = append(events, e)
	}
	return events, rows.Err()
}
