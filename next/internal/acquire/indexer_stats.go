package acquire

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"time"
)

// RecordIndexerResults stores only the number of results a completed request
// returned. Titles, terms and URLs are never stored.
func (s *Store) RecordIndexerResults(ctx context.Context, id int64, count int) error {
	if id < 1 || count < 0 || count > 100_000 {
		return errors.New("invalid indexer result count")
	}
	res, err := s.db.ExecContext(ctx, `UPDATE indexer_requests SET result_count=? WHERE id=? AND outcome='ok'`, count, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return errors.New("indexer request is not a completed success")
	}
	return nil
}

// IndexerStats summarizes recent request evidence for one indexer. Requests
// still in flight (or abandoned by a crash) are counted as Unfinished and
// excluded from the success rate; canceled requests are excluded as well
// because they say nothing about the provider.
type IndexerStats struct {
	Key          string  `json:"key"`
	WindowDays   int     `json:"window_days"`
	Requests     int     `json:"requests"`
	Successes    int     `json:"successes"`
	AuthFailures int     `json:"authentication_failures"`
	RateLimits   int     `json:"rate_limits"`
	Outages      int     `json:"outages"`
	Malformed    int     `json:"malformed"`
	Unsupported  int     `json:"unsupported"`
	Canceled     int     `json:"canceled"`
	Unfinished   int     `json:"unfinished"`
	ResultsTotal int     `json:"results_total"`
	EmptyResults int     `json:"empty_results"`
	AvgLatencyMS int64   `json:"average_latency_ms"`
	SuccessRate  float64 `json:"success_rate"`
	// Reliability is a Laplace-smoothed success rate in [0,1] with an extra
	// penalty for authentication failures, which never heal on their own.
	Reliability   float64 `json:"reliability"`
	CooldownUntil int64   `json:"cooldown_until_unix_ms,omitempty"`
	Explanation   string  `json:"explanation"`
	UsedToday     int     `json:"requests_today"`
}

func (s *Store) IndexerStats(ctx context.Context, key string, windowDays int, now time.Time) (IndexerStats, error) {
	if !indexerKey.MatchString(key) || windowDays < 1 || windowDays > 90 {
		return IndexerStats{}, errors.New("invalid indexer statistics request")
	}
	st := IndexerStats{Key: key, WindowDays: windowDays}
	since := now.Add(-time.Duration(windowDays) * 24 * time.Hour).UnixMilli()
	rows, err := s.db.QueryContext(ctx, `SELECT reserved_at, completed_at, outcome, result_count FROM indexer_requests
		WHERE indexer_key=? AND reserved_at>=?`, key, since)
	if err != nil {
		return st, err
	}
	defer rows.Close()
	var latencySum, latencyN int64
	for rows.Next() {
		var reserved int64
		var completed sql.NullInt64
		var outcome sql.NullString
		var results sql.NullInt64
		if err := rows.Scan(&reserved, &completed, &outcome, &results); err != nil {
			return st, err
		}
		st.Requests++
		if !completed.Valid {
			st.Unfinished++
			continue
		}
		switch outcome.String {
		case "ok":
			st.Successes++
			if results.Valid {
				st.ResultsTotal += int(results.Int64)
				if results.Int64 == 0 {
					st.EmptyResults++
				}
			}
		case "authentication":
			st.AuthFailures++
		case "rate_limit":
			st.RateLimits++
		case "provider_outage":
			st.Outages++
		case "malformed_response":
			st.Malformed++
		case "unsupported_capability":
			st.Unsupported++
		case "canceled":
			st.Canceled++
		}
		if outcome.String != "canceled" && completed.Int64 >= reserved {
			latencySum += completed.Int64 - reserved
			latencyN++
		}
	}
	if err := rows.Err(); err != nil {
		return st, err
	}
	if latencyN > 0 {
		st.AvgLatencyMS = latencySum / latencyN
	}
	judged := st.Requests - st.Unfinished - st.Canceled
	if judged > 0 {
		st.SuccessRate = float64(st.Successes) / float64(judged)
	}
	st.Reliability = (float64(st.Successes) + 1) / (float64(judged) + 2)
	if st.AuthFailures > 0 {
		st.Reliability *= 0.5
	}
	st.Reliability = math.Round(st.Reliability*1000) / 1000
	if until, err := s.IndexerCooldown(ctx, key, now); err == nil && !until.IsZero() {
		st.CooldownUntil = until.UnixMilli()
	} else if err != nil {
		return st, err
	}
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM indexer_requests WHERE indexer_key=? AND utc_day=?`,
		key, now.UTC().Format(time.DateOnly)).Scan(&st.UsedToday); err != nil {
		return st, err
	}
	st.Explanation = explainIndexer(st)
	return st, nil
}

func explainIndexer(st IndexerStats) string {
	switch {
	case st.Requests == 0:
		return "no requests in the window; reliability is a neutral prior"
	case st.AuthFailures > 0 && st.Successes == 0:
		return fmt.Sprintf("%d authentication failures and no successes: check the credential", st.AuthFailures)
	case st.CooldownUntil > 0:
		return fmt.Sprintf("cooling down after provider responses; %d of %d judged requests succeeded", st.Successes, st.Requests-st.Unfinished-st.Canceled)
	case st.RateLimits > st.Successes:
		return "rate limited more often than successful: lower the daily limit or raise the interval"
	default:
		return fmt.Sprintf("%d of %d judged requests succeeded (%d results)", st.Successes, st.Requests-st.Unfinished-st.Canceled, st.ResultsTotal)
	}
}
