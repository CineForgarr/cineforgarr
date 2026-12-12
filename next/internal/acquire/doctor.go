package acquire

import (
	"context"
	"time"
)

const (
	doctorLimit   = 100
	importGrace   = time.Hour
	failureWindow = 30 * 24 * time.Hour
)

type DoctorFinding struct {
	Code       string `json:"code"`
	Media      string `json:"media"`
	Subject    int64  `json:"subject"`
	Title      string `json:"title"`
	Affected   int    `json:"affected"`
	EvidenceAt int64  `json:"evidence_at"`
	// Reason is set for acquisition_needs_review only: the newest
	// affected item's sanitized "state:class" (for example
	// "requires_intervention:no_eligible_release" or
	// "operator_intervention:import:provider_outage"), so a release that
	// is not out yet is distinguishable from a credential or contract
	// problem. It never holds paths, URLs, receipts or credentials.
	Reason string `json:"reason,omitempty"`
}

type DoctorReport struct {
	At        int64           `json:"at"`
	Findings  []DoctorFinding `json:"findings"`
	Truncated bool            `json:"truncated"`
}

// DiagnoseLibrary reads bounded existing evidence; it never contacts a
// provider, checks files, creates a task, or changes an asset. The open
// incident and per-title decisions come from the same SQLite snapshot so
// outage-derived symptoms cannot turn into individual repair suggestions.
func (s *Store) DiagnoseLibrary(ctx context.Context, now time.Time) (DoctorReport, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out := DoctorReport{At: now.UnixMilli(), Findings: []DoctorFinding{}}
	rows, err := s.db.QueryContext(ctx, `
WITH incident AS (
	SELECT id, opened_at, max(affected, 0) AS affected FROM storage_incidents WHERE closed_at IS NULL
), movies AS (
	SELECT r.tmdb_id, coalesce(json_extract(m.definition, '$.title'), '') AS title
	FROM movie_records r JOIN movie_metadata m ON m.tmdb_id=r.tmdb_id WHERE r.removed_at IS NULL
), findings(rank, code, media, subject, title, affected, evidence_at, reason) AS (
	SELECT 0, 'storage_incident', 'storage', id, 'Correlated storage incident', affected, opened_at, '' FROM incident
	UNION ALL
	SELECT 1, 'acquisition_needs_review', 'movie', m.tmdb_id, m.title, count(*), max(g.created_at),
		(SELECT rtrim(j2.state||':'||j2.failure, ':') FROM movie_generations g2 JOIN jobs j2 ON j2.id=g2.job
		 WHERE g2.tmdb_id=m.tmdb_id AND j2.state IN ('submission_uncertain','requires_intervention')
		 ORDER BY g2.created_at DESC, j2.id DESC LIMIT 1)
	FROM movie_generations g JOIN jobs j ON j.id=g.job JOIN movies m ON m.tmdb_id=g.tmdb_id
	WHERE j.state IN ('submission_uncertain','requires_intervention')
	GROUP BY m.tmdb_id
	UNION ALL
	-- Open TV batches whose submission outcome is unknown or that the
	-- operator parked for review. Like the movie case this is acquisition
	-- state, not storage evidence, so an open incident does not hide it.
	SELECT 1, 'acquisition_needs_review', 'series', s.tmdb_id, s.title, count(*), max(b.created_at),
		(SELECT CASE WHEN w2.state='intervention' THEN rtrim('operator_intervention:'||w2.failure, ':')
		             ELSE rtrim(u2.state||':'||u2.failure, ':') END
		 FROM tv_batches b2 LEFT JOIN tv_submissions u2 ON u2.batch=b2.id LEFT JOIN operator_tv_work w2 ON w2.batch=b2.id
		 WHERE b2.series=s.tmdb_id AND b2.closed='' AND (u2.state IN ('submission_uncertain','requires_intervention') OR w2.state='intervention')
		 ORDER BY b2.created_at DESC, b2.id DESC LIMIT 1)
	FROM tv_batches b JOIN tv_series s ON s.tmdb_id=b.series
	LEFT JOIN tv_submissions u ON u.batch=b.id LEFT JOIN operator_tv_work w ON w.batch=b.id
	WHERE b.closed='' AND (u.state IN ('submission_uncertain','requires_intervention') OR w.state='intervention')
	GROUP BY s.tmdb_id
	UNION ALL
	SELECT 2, 'asset_missing', 'movie', m.tmdb_id, m.title, 1, a.availability_at, ''
	FROM movie_active ac JOIN movie_assets a ON a.asset_reference=ac.asset_reference JOIN movies m ON m.tmdb_id=ac.tmdb_id
	WHERE a.availability='missing' AND NOT EXISTS(SELECT 1 FROM incident)
	UNION ALL
	SELECT 2, 'previously_imported_episodes_absent', 'series', s.tmdb_id, s.title, count(*), max(v.observed_at), ''
	FROM tv_availability v JOIN tv_episodes e ON e.episode_id=v.episode_id JOIN tv_series s ON s.tmdb_id=e.series
	WHERE v.state='verified_absent' AND NOT EXISTS(SELECT 1 FROM incident)
	  AND EXISTS(SELECT 1 FROM tv_file_episodes x JOIN tv_files f ON f.asset_ref=x.asset_ref WHERE x.episode_id=e.episode_id AND f.imported_at IS NOT NULL)
	  AND NOT EXISTS(SELECT 1 FROM tv_episode_active ac WHERE ac.episode_id=e.episode_id)
	GROUP BY s.tmdb_id
	UNION ALL
	SELECT 3, 'incomplete_import', 'movie', m.tmdb_id, m.title, count(*), max(a.materialized_at), ''
	FROM movie_assets a JOIN movies m ON m.tmdb_id=a.tmdb_id JOIN jobs j ON j.id=a.job
	WHERE a.lifecycle='materialized' AND a.imported_at IS NULL AND a.materialized_at < ?
	  AND j.state='backend_ready' AND NOT EXISTS(SELECT 1 FROM incident)
	GROUP BY m.tmdb_id
	UNION ALL
	SELECT 3, 'incomplete_import', 'series', s.tmdb_id, s.title, count(*), max(b.created_at), ''
	FROM tv_files f JOIN tv_batches b ON b.id=f.batch JOIN tv_series s ON s.tmdb_id=b.series
	WHERE f.lifecycle='materialized' AND f.imported_at IS NULL AND b.closed='' AND b.created_at < ?
	  AND NOT EXISTS(SELECT 1 FROM incident)
	GROUP BY s.tmdb_id
	UNION ALL
	SELECT 4, 'indexing_unconfirmed', 'movie', m.tmdb_id, m.title, 1, a.imported_at, ''
	FROM movie_active ac JOIN movie_assets a ON a.asset_reference=ac.asset_reference JOIN movies m ON m.tmdb_id=ac.tmdb_id
	WHERE a.availability='available' AND a.origin='acquisition' AND a.imported_at < ?
	  AND a.indexed_at IS NULL AND NOT EXISTS(SELECT 1 FROM incident)
	UNION ALL
	SELECT 5, 'repeated_acquisition_failure', 'movie', m.tmdb_id, m.title, count(*), max(g.created_at), ''
	FROM movie_generations g JOIN jobs j ON j.id=g.job JOIN movies m ON m.tmdb_id=g.tmdb_id
	WHERE j.state='failed' AND g.created_at >= ? GROUP BY m.tmdb_id HAVING count(*) >= 2
)
SELECT code,media,subject,title,affected,evidence_at,coalesce(reason,'') FROM findings
ORDER BY rank,media,subject,code LIMIT ?`,
		now.Add(-importGrace).UnixMilli(), now.Add(-importGrace).UnixMilli(), now.Add(-importGrace).UnixMilli(),
		now.Add(-failureWindow).UnixMilli(), doctorLimit+1)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		if len(out.Findings) == doctorLimit {
			out.Truncated = true
			break
		}
		var finding DoctorFinding
		if err := rows.Scan(&finding.Code, &finding.Media, &finding.Subject, &finding.Title, &finding.Affected, &finding.EvidenceAt, &finding.Reason); err != nil {
			return out, err
		}
		out.Findings = append(out.Findings, finding)
	}
	return out, rows.Err()
}
