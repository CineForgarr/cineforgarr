package acquire

import (
	"context"
	"database/sql"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/notifications"
)

const noticeLimit = 100

type RoyalTotals struct {
	PublishedJobs    int `json:"published_jobs"`
	IndexedJobs      int `json:"indexed_jobs"`
	FailedJobs       int `json:"failed_jobs"`
	StorageIncidents int `json:"storage_incidents"`
}

type Notice struct {
	ID     string       `json:"id"`
	Kind   string       `json:"kind"`
	Level  string       `json:"level"`
	At     int64        `json:"at"`
	ReadAt int64        `json:"read_at,omitempty"`
	Active bool         `json:"active,omitempty"`
	Period string       `json:"period,omitempty"`
	Start  int64        `json:"start,omitempty"`
	End    int64        `json:"end,omitempty"`
	Totals *RoyalTotals `json:"totals,omitempty"`
}

const noticeRows = `
	WITH notices(id,kind,level,occurred,active,period,starts,ends,published,indexed,failed,incidents) AS (
		SELECT 'incident:'||id,'incident',CASE WHEN closed_at IS NULL THEN 'critical' ELSE 'info' END,
			opened_at,closed_at IS NULL,'',0,0,0,0,0,0 FROM storage_incidents
		UNION ALL
		SELECT period||':'||starts_at,'decree','info',generated_at,0,period,starts_at,ends_at,
			published_jobs,indexed_jobs,failed_jobs,storage_incidents FROM royal_decrees
	)`

// Notices derives one inbox entry per correlated incident and completed
// report. Acknowledging an incident never resolves it.
func (s *Store) Notices(ctx context.Context) ([]Notice, error) {
	rows, err := s.db.QueryContext(ctx, noticeRows+`
		SELECT n.id,n.kind,n.level,n.occurred,coalesce(r.read_at,0),n.active,n.period,n.starts,n.ends,
			n.published,n.indexed,n.failed,n.incidents
		FROM notices n LEFT JOIN notification_reads r ON r.id=n.id
		ORDER BY n.active DESC,n.occurred DESC,n.id DESC LIMIT ?`, noticeLimit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Notice{}
	for rows.Next() {
		var n Notice
		var totals RoyalTotals
		if err := rows.Scan(&n.ID, &n.Kind, &n.Level, &n.At, &n.ReadAt, &n.Active,
			&n.Period, &n.Start, &n.End, &totals.PublishedJobs, &totals.IndexedJobs, &totals.FailedJobs, &totals.StorageIncidents); err != nil {
			return nil, err
		}
		if n.Kind == "decree" {
			n.Totals = &totals
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

func (s *Store) MarkNoticeRead(ctx context.Context, id string, now time.Time) error {
	res, err := s.db.ExecContext(ctx, noticeRows+`
		INSERT INTO notification_reads(id,read_at)
		SELECT id,? FROM notices WHERE id=?
		ON CONFLICT(id) DO UPDATE SET read_at=notification_reads.read_at`, now.UnixMilli(), id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n != 1 {
		return sql.ErrNoRows
	}
	return err
}

// GenerateRoyalDecrees persists one summary per most recently completed UTC
// window. Outages or restarts cannot duplicate a window. Counts are distinct
// acquisition jobs with recorded transition evidence, not playback evidence.
func (s *Store) GenerateRoyalDecrees(ctx context.Context, now time.Time) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.tx(ctx, func(tx *sql.Tx) error {
		for _, p := range notifications.ClosedPeriods(now) {
			_, err := tx.ExecContext(ctx, `
				INSERT INTO royal_decrees(period,starts_at,ends_at,generated_at,published_jobs,indexed_jobs,failed_jobs,storage_incidents)
				SELECT ?1,?2,?3,?4,
					(SELECT count(DISTINCT job) FROM transitions WHERE at>=?2 AND at<?3 AND state='published'),
					(SELECT count(DISTINCT job) FROM transitions WHERE at>=?2 AND at<?3 AND state='indexed'),
					(SELECT count(DISTINCT job) FROM transitions WHERE at>=?2 AND at<?3 AND state='failed'),
					(SELECT count(*) FROM storage_incidents WHERE opened_at>=?2 AND opened_at<?3)
				WHERE NOT EXISTS(SELECT 1 FROM royal_decrees WHERE period=?1 AND starts_at=?2)`,
				p.Name, p.Start.UnixMilli(), p.End.UnixMilli(), now.UnixMilli())
			if err != nil {
				return err
			}
		}
		return nil
	})
}
