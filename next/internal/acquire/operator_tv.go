package acquire

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/television"
)

type OperatorTVWork struct {
	Batch, Series   int64
	Season, Retries int
	Ref             string
	Purpose         string
}

type OperatorAcquisition struct {
	ID      int64  `json:"id"`
	Media   string `json:"media"`
	Subject int64  `json:"subject"`
	Season  int    `json:"season,omitempty"`
	State   string `json:"state"`
	Covered int    `json:"covered,omitempty"`
	Missing int    `json:"missing,omitempty"`
	Failure string `json:"failure,omitempty"`
	// Accessible and PlaybackVerified count imported items (episodes for a
	// batch, 1 for a movie) with read and decoded-playback evidence.
	Accessible       int `json:"accessible,omitempty"`
	PlaybackVerified int `json:"playback_verified,omitempty"`
	// Playback summarizes that evidence for imported items: "verified",
	// "partial" or "not_verified". It is empty before anything is imported.
	Playback string `json:"playback,omitempty"`
}

// Playback summaries. Only measured, decoded progress reported by the media
// server for the exact file counts as verified; indexing never does.
const (
	PlaybackVerified    = "verified"
	PlaybackPartial     = "partial"
	PlaybackNotVerified = "not_verified"
)

// OperatorAcquisitions reports acquisition-ledger state, not scheduler lease
// state. Keys, receipts, release URLs and storage paths stay private.
func (s *Store) OperatorAcquisitions(ctx context.Context) ([]OperatorAcquisition, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,media,subject,season,
		  CASE WHEN media='series' AND state='indexed' AND covered>0 AND verified>=covered THEN 'sampled_playable'
		       WHEN media='series' AND state='indexed' AND covered>0 AND accessible>=covered THEN 'accessible'
		       ELSE state END,
		  covered,missing,failure,accessible,verified
		FROM (
		  SELECT j.id,'movie' AS media,
		    coalesce(g.tmdb_id,CAST(substr(j.movie,6,CASE WHEN instr(j.movie,'~')>0 THEN instr(j.movie,'~')-6 ELSE length(j.movie) END) AS INTEGER)) AS subject,
		    0 AS season,j.state AS state,0 AS covered,0 AS missing,j.failure AS failure,
		    (j.state IN ('accessible','sampled_playable')) AS accessible,(j.state='sampled_playable') AS verified,
		    coalesce(g.created_at,(SELECT min(t.at) FROM transitions t WHERE t.job=j.id),j.due) AS created
		  -- Catalog jobs created before initial generations were recorded have
		  -- no generation row; they still belong in the ledger.
		  FROM jobs j LEFT JOIN movie_generations g ON g.job=j.id
		  WHERE j.catalog_managed=1 AND j.movie LIKE 'tmdb:%'
		  UNION ALL
		  SELECT b.id,'series',b.series,b.season,CASE WHEN w.state='pending' THEN coalesce(x.state,'reserved') ELSE w.state END,
		    (SELECT count(*) FROM tv_batch_members WHERE batch=b.id AND state='imported'),
		    (SELECT count(*) FROM tv_batch_members WHERE batch=b.id AND state='missing_from_manifest'),
		    CASE WHEN w.failure<>'' THEN w.failure ELSE coalesce(x.failure,'') END,
		    (SELECT count(DISTINCT fe.episode_id) FROM tv_files f JOIN tv_file_episodes fe ON fe.asset_ref=f.asset_ref
		       JOIN tv_file_evidence e ON e.asset_ref=f.asset_ref AND e.kind='verified_asset_read'
		       WHERE f.batch=b.id AND f.lifecycle='imported'),
		    (SELECT count(DISTINCT fe.episode_id) FROM tv_files f JOIN tv_file_episodes fe ON fe.asset_ref=f.asset_ref
		       JOIN tv_file_evidence e ON e.asset_ref=f.asset_ref AND e.kind='decoded_time_progress'
		       WHERE f.batch=b.id AND f.lifecycle='imported'),
		    b.created_at
		  FROM operator_tv_work w JOIN tv_batches b ON b.id=w.batch LEFT JOIN tv_submissions x ON x.batch=b.id
		) ORDER BY created DESC,media,id DESC LIMIT 100`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []OperatorAcquisition{}
	for rows.Next() {
		var row OperatorAcquisition
		if err := rows.Scan(&row.ID, &row.Media, &row.Subject, &row.Season, &row.State, &row.Covered, &row.Missing, &row.Failure,
			&row.Accessible, &row.PlaybackVerified); err != nil {
			return nil, err
		}
		row.Playback = playbackSummary(row)
		out = append(out, row)
	}
	return out, rows.Err()
}

// TVResumeAssets checks that this is an accepted, open batch held for
// intervention, then lists only files with durable import and active ownership.
func (s *Store) TVResumeAssets(ctx context.Context, batch int64) ([]string, error) {
	var assets []string
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if err := checkTVResume(ctx, tx, batch); err != nil {
			return err
		}
		var err error
		assets, err = tvResumeAssets(ctx, tx, batch)
		return err
	})
	return assets, err
}

func tvResumeAssets(ctx context.Context, tx *sql.Tx, batch int64) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT asset_ref FROM tv_files f
		WHERE f.batch=? AND f.imported_at IS NOT NULL AND f.lifecycle='imported'
		AND EXISTS (SELECT 1 FROM tv_episode_active a WHERE a.asset_ref=f.asset_ref)
		ORDER BY asset_ref`, batch)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// TVFileImported reports whether a television file is imported.
func (s *Store) TVFileImported(ctx context.Context, asset string) (bool, error) {
	var ok bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM tv_files WHERE asset_ref=? AND lifecycle='imported')", asset).Scan(&ok)
	return ok, err
}

// TVBatchImported counts a batch's episodes already imported.
func (s *Store) TVBatchImported(ctx context.Context, batch int64) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM tv_batch_members WHERE batch=? AND state='imported'", batch).Scan(&n)
	return n, err
}

// playbackSummary reports playback only for imported items, from evidence.
func playbackSummary(row OperatorAcquisition) string {
	imported := row.Covered
	switch {
	case row.Media == "movie" && (row.State == string(Indexed) || row.State == string(Accessible) || row.State == string(Sampled)):
		imported = 1
	case row.Media == "movie":
		return ""
	case imported == 0 || (row.State != string(Indexed) && row.State != string(Accessible) && row.State != string(Sampled)):
		return ""
	}
	switch {
	case row.PlaybackVerified >= imported:
		return PlaybackVerified
	case row.PlaybackVerified > 0:
		return PlaybackPartial
	}
	return PlaybackNotVerified
}

func (s *Store) NextOperatorTV(ctx context.Context, at time.Time, allowNew bool) (OperatorTVWork, error) {
	return s.NextOperatorTVInRoot(ctx, at, allowNew, "")
}

func (s *Store) NextOperatorTVInRoot(ctx context.Context, at time.Time, allowNew bool, root string) (OperatorTVWork, error) {
	var out OperatorTVWork
	err := s.db.QueryRowContext(ctx, `SELECT w.batch,b.series,b.season,w.retries,w.release_ref,b.purpose
		FROM operator_tv_work w JOIN tv_batches b ON b.id=w.batch LEFT JOIN tv_submissions x ON x.batch=w.batch
		WHERE w.state='pending' AND w.due<=?
		  AND (?='' OR EXISTS(SELECT 1 FROM tv_series s WHERE s.tmdb_id=b.series AND s.root_key=?))
		  AND (? OR x.state IN ('submitting','submission_uncertain','requires_intervention','failed'))
		ORDER BY w.due,w.batch LIMIT 1`, at.UnixMilli(), root, root, allowNew).
		Scan(&out.Batch, &out.Series, &out.Season, &out.Retries, &out.Ref, &out.Purpose)
	return out, err
}

func (s *Store) TVBatchRoot(ctx context.Context, batch int64) (string, error) {
	var root string
	err := s.db.QueryRowContext(ctx, `SELECT s.root_key FROM tv_series s
		JOIN tv_batches b ON b.series=s.tmdb_id WHERE b.id=?`, batch).Scan(&root)
	return root, err
}

func (s *Store) SeriesRoot(ctx context.Context, id int64) (string, error) {
	var root string
	err := s.db.QueryRowContext(ctx, "SELECT root_key FROM tv_series WHERE tmdb_id=?", id).Scan(&root)
	return root, err
}

func (s *Store) OperatorTVSeasonState(ctx context.Context, series int64, season int) (pending, intervention bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT
		coalesce(max(w.state='pending'),0),coalesce(max(w.state='intervention'),0)
		FROM operator_tv_work w JOIN tv_batches b ON b.id=w.batch WHERE b.series=? AND b.season=?`, series, season).
		Scan(&pending, &intervention)
	return
}

// SetOperatorTVProgress moves pending work on. failure is the sanitized
// reason for a failed step ("stage:class"), or empty after progress.
func (s *Store) SetOperatorTVProgress(ctx context.Context, w OperatorTVWork, state string, retries int, next time.Time, failure string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE operator_tv_work SET state=?, retries=?, due=?, failure=? WHERE batch=? AND state='pending'`,
		state, retries, next.UnixMilli(), failure, w.Batch)
	return err
}

// AddEmptyFixtureSeries is only for the explicitly isolated empty synthetic
// library. Real metadata providers cannot assert absence during add.
func (s *Store) AddEmptyFixtureSeries(ctx context.Context, series television.Series, profile, root string, monitoring television.Monitoring, at time.Time) error {
	return s.addSeries(ctx, series, profile, root, monitoring, at, true)
}

// AddCatalogSeries stages metadata and monitoring atomically without
// asserting absence based only on the metadata provider's response.
func (s *Store) AddCatalogSeries(ctx context.Context, series television.Series, profile, root string, monitoring television.Monitoring, at time.Time) error {
	return s.addSeries(ctx, series, profile, root, monitoring, at, false)
}

func (s *Store) addSeries(ctx context.Context, series television.Series, profile, root string, monitoring television.Monitoring, at time.Time, empty bool) error {
	if err := series.Validate(); err != nil {
		return err
	}
	if err := monitoring.Validate(); err != nil {
		return err
	}
	for _, season := range monitoring.Seasons {
		found := false
		for _, known := range series.Seasons {
			found = found || season == known
		}
		if !found {
			return television.ErrInvalidMonitoring
		}
	}
	for _, id := range monitoring.EpisodeIDs {
		found := false
		for _, episode := range series.Episodes {
			found = found || id == episode.ID
		}
		if !found {
			return television.ErrInvalidMonitoring
		}
	}
	m, err := json.Marshal(monitoring)
	if err != nil || len(m) > 8192 || !ValidMigrationRoot(root) {
		return television.ErrInvalidMonitoring
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		if err := migrationEntryAbsent(ctx, tx, "SELECT EXISTS(SELECT 1 FROM tv_series WHERE tmdb_id=?)", series.TMDBID); err != nil {
			return err
		}
		if err := refreshSeries(ctx, tx, series, at); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE tv_series SET monitor=?,profile_key=?,root_key=? WHERE tmdb_id=?", string(m), profile, root, series.TMDBID); err != nil {
			return err
		}
		if !empty {
			return nil
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO tv_availability(episode_id,state,observed_at)
			SELECT episode_id,'verified_absent',? FROM tv_episodes WHERE series=?`, at.UnixMilli(), series.TMDBID)
		return err
	})
}
