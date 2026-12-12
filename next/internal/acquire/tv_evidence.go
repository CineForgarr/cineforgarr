package acquire

import (
	"context"
	"errors"
	"time"
)

// ErrTVEvidenceRejected reports evidence that does not belong to an imported
// television file or does not meet the evidence threshold.
var ErrTVEvidenceRejected = errors.New("television evidence does not match an imported file")

// TVEvidenceTarget is an imported television file that still lacks the next
// post-import evidence step. Read evidence always precedes playback evidence.
type TVEvidenceTarget struct {
	Asset string
	Need  EvidenceKind
}

// TVFilesAwaitingEvidence lists imported files of indexed operator batches
// that have not yet reached decoded-playback evidence.
func (s *Store) TVFilesAwaitingEvidence(ctx context.Context, limit int) ([]TVEvidenceTarget, error) {
	return s.TVFilesAwaitingEvidenceAfter(ctx, "", limit)
}

// TVFilesAwaitingEvidenceAfter is one page in asset order, strictly after
// the given asset reference. Decoded-playback evidence arrives only when
// someone watches, so the awaiting set grows with the library; callers page
// through it instead of always re-reading the same first page.
func (s *Store) TVFilesAwaitingEvidenceAfter(ctx context.Context, after string, limit int) ([]TVEvidenceTarget, error) {
	return s.TVFilesAwaitingEvidenceInRoot(ctx, "", after, limit)
}

func (s *Store) TVFilesAwaitingEvidenceInRoot(ctx context.Context, root, after string, limit int) ([]TVEvidenceTarget, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT f.asset_ref,
		  EXISTS(SELECT 1 FROM tv_file_evidence e WHERE e.asset_ref=f.asset_ref AND e.kind='verified_asset_read')
		FROM tv_files f JOIN operator_tv_work w ON w.batch=f.batch
		WHERE f.lifecycle='imported' AND w.state='indexed' AND f.asset_ref > ?
		  AND (?='' OR EXISTS(SELECT 1 FROM tv_batches b JOIN tv_series s ON s.tmdb_id=b.series WHERE b.id=f.batch AND s.root_key=?))
		  AND NOT EXISTS(SELECT 1 FROM tv_file_evidence e WHERE e.asset_ref=f.asset_ref AND e.kind='decoded_time_progress')
		ORDER BY f.asset_ref LIMIT ?`, after, root, root, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TVEvidenceTarget
	for rows.Next() {
		var t TVEvidenceTarget
		var read bool
		if err := rows.Scan(&t.Asset, &read); err != nil {
			return nil, err
		}
		t.Need = AssetRead
		if read {
			t.Need = Decoded
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// RecordTVFileEvidence stores read or decoded-playback evidence for one
// imported television file. Playback evidence is accepted only after read
// evidence exists, mirroring the movie lifecycle order.
func (s *Store) RecordTVFileEvidence(ctx context.Context, e Evidence, at time.Time) error {
	if (e.Kind != AssetRead && e.Kind != Decoded) || !supports(e, e.Kind, e.Asset) {
		return ErrTVEvidenceRejected
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO tv_file_evidence(asset_ref,kind,bytes,decoded_ms,observed_at)
		SELECT f.asset_ref,?,?,?,? FROM tv_files f WHERE f.asset_ref=? AND f.lifecycle='imported'
		  AND (?<>'decoded_time_progress' OR EXISTS(SELECT 1 FROM tv_file_evidence r WHERE r.asset_ref=f.asset_ref AND r.kind='verified_asset_read'))
		ON CONFLICT(asset_ref,kind) DO NOTHING`, e.Kind, e.Bytes, e.DecodedMS, at.UnixMilli(), e.Asset, e.Kind)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		var exists bool
		if err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM tv_file_evidence WHERE asset_ref=? AND kind=?)", e.Asset, e.Kind).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return ErrTVEvidenceRejected
		}
	}
	return nil
}
