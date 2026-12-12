package acquire

import (
	"context"
	"database/sql"
	"errors"

	"github.com/cineforgarr/cineforgarr/next/internal/television"
)

// TVBatchEvidence is a read-only snapshot of one television batch for
// recovery review: its submission and every materialized file with the
// episode numbers it covers, in a stable order. Read it from a stopped
// ledger; it performs no writes.
type TVBatchEvidence struct {
	Batch           int64
	Series          int64
	Season          int
	SubmissionState State
	Receipt         string
	Files           []TVBatchEvidenceFile
}

type TVBatchEvidenceFile struct {
	AssetRef  string
	StorageID string
	Lifecycle string
	Episodes  []int
}

func (s *Store) TVBatchEvidence(ctx context.Context, batch int64) (TVBatchEvidence, error) {
	out := TVBatchEvidence{Batch: batch}
	if err := s.db.QueryRowContext(ctx, "SELECT series,season FROM tv_batches WHERE id=?", batch).Scan(&out.Series, &out.Season); err != nil {
		return out, err
	}
	err := s.db.QueryRowContext(ctx, "SELECT state,coalesce(receipt,'') FROM tv_submissions WHERE batch=?", batch).
		Scan(&out.SubmissionState, &out.Receipt)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return out, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT f.asset_ref,f.storage_id,f.lifecycle,e.series,e.season,e.episode
		FROM tv_files f LEFT JOIN tv_file_episodes fe ON fe.asset_ref=f.asset_ref
		LEFT JOIN tv_episodes e ON e.episode_id=fe.episode_id
		WHERE f.batch=? ORDER BY f.asset_ref,e.season,e.episode`, batch)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var f TVBatchEvidenceFile
		var series sql.NullInt64
		var season, episode sql.NullInt64
		if err := rows.Scan(&f.AssetRef, &f.StorageID, &f.Lifecycle, &series, &season, &episode); err != nil {
			return out, err
		}
		if n := len(out.Files); n == 0 || out.Files[n-1].AssetRef != f.AssetRef {
			out.Files = append(out.Files, f)
		}
		if !episode.Valid {
			continue // a file without episode mappings stays visible and fails review
		}
		// A file mapped outside this batch's season would be misnumbered
		// by any per-season review: fail closed.
		if series.Int64 != out.Series || int(season.Int64) != out.Season {
			return out, television.ErrInvalidManifest
		}
		last := &out.Files[len(out.Files)-1]
		last.Episodes = append(last.Episodes, int(episode.Int64))
	}
	return out, rows.Err()
}
