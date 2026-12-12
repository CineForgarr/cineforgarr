package acquire

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/movies"
)

type MovieAssetEvidence struct {
	Reference        string `json:"asset_reference"`
	Job              int64  `json:"job_id"`
	Origin           string `json:"origin"`
	Materialized     int64  `json:"materialized_unix_ms"`
	Imported         *int64 `json:"imported_unix_ms,omitempty"`
	Indexed          *int64 `json:"indexed_unix_ms,omitempty"`
	Accessible       *int64 `json:"accessible_unix_ms,omitempty"`
	PlaybackVerified *int64 `json:"playback_verified_unix_ms,omitempty"`
}

// ExistingAssetProbe checks a caller-selected existing library entry without
// creating, moving or touching the media. An unavailable mount must be an
// error, not a claim that an existing asset is missing.
type ExistingAssetProbe interface {
	InspectExisting(context.Context, string, string) (string, error)
}

// AdoptExistingMovieAsset records only positive source/link correlation
// from an approved probe. It does not establish indexing or playback.
func (s *Store) AdoptExistingMovieAsset(ctx context.Context, id int64, probe ExistingAssetProbe, alias, ref string, now time.Time) error {
	if !movies.ValidTMDBID(id) || probe == nil || len(ref) == 0 || len(ref) > 256 {
		return movies.ErrInvalidMetadata
	}
	got, err := probe.InspectExisting(ctx, alias, ref)
	if err != nil {
		return err
	}
	if got != ref {
		return movies.ErrIdentityConflict
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := readMovie(ctx, tx, id); err != nil {
			return err
		}
		var movieID int64
		err := tx.QueryRowContext(ctx, "SELECT tmdb_id FROM movie_assets WHERE asset_reference=?", ref).Scan(&movieID)
		switch {
		case err == nil && movieID == id:
			return nil
		case err == nil:
			return movies.ErrIdentityConflict
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		var active bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM jobs
			WHERE movie=? AND state IN ('submitting','submission_uncertain','accepted','acquiring','backend_ready','published','media_server_notified'))`,
			"tmdb:"+strconv.FormatInt(id, 10)).Scan(&active); err != nil {
			return err
		}
		if active {
			return ErrConflictingIntent
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO movie_assets(asset_reference,tmdb_id,origin,materialized_at,imported_at,lifecycle,availability,availability_at)
			VALUES(?,?,'adoption',?,?,'imported','available',?)`, ref, id, now.UnixMilli(), now.UnixMilli(), now.UnixMilli())
		if err != nil {
			return err
		}
		// The adopted link becomes the active asset unless one already exists.
		if _, err := tx.ExecContext(ctx, `INSERT INTO movie_active(tmdb_id,asset_reference,activated_at) VALUES(?,?,?)
			ON CONFLICT(tmdb_id) DO NOTHING`, id, ref, now.UnixMilli()); err != nil {
			return err
		}
		return movieHistory(ctx, tx, id, 0, "adopted", ref, "existing_link", now)
	})
}

// linkMovieEvidence projects positive evidence from a catalog-managed job
// into the movie inventory atomically. It never infers current availability
// from historical indexing, or materialization from a receipt.
func linkMovieEvidence(ctx context.Context, tx *sql.Tx, j Intent, now time.Time) error {
	var query string
	switch j.State {
	case Ready:
	case Published:
		query = "UPDATE movie_assets SET imported_at=coalesce(imported_at,?) WHERE asset_reference=? AND tmdb_id=? AND job=?"
	case Indexed:
		query = "UPDATE movie_assets SET indexed_at=coalesce(indexed_at,?) WHERE asset_reference=? AND tmdb_id=? AND job=? AND imported_at IS NOT NULL"
	case Accessible:
		query = "UPDATE movie_assets SET accessible_at=coalesce(accessible_at,?) WHERE asset_reference=? AND tmdb_id=? AND job=? AND indexed_at IS NOT NULL"
	case Sampled:
		query = "UPDATE movie_assets SET playback_verified_at=coalesce(playback_verified_at,?) WHERE asset_reference=? AND tmdb_id=? AND job=? AND accessible_at IS NOT NULL"
	default:
		return nil
	}
	var managed bool
	if err := tx.QueryRowContext(ctx, "SELECT catalog_managed FROM jobs WHERE id=?", j.ID).Scan(&managed); err != nil || !managed {
		return err
	}
	id, _, known := ParseMovieKey(j.Movie)
	if !known || len(j.Asset) == 0 || len(j.Asset) > 256 {
		return movies.ErrIdentityConflict
	}
	g, err := generationOf(ctx, tx, j.ID)
	if err != nil {
		return err
	}
	if j.State == Ready {
		result, err := tx.ExecContext(ctx, `INSERT INTO movie_assets(asset_reference,tmdb_id,job,materialized_at,advertised_resolution)
			VALUES(?,?,?,?,?) ON CONFLICT(asset_reference) DO NOTHING`, j.Asset, id, j.ID, now.UnixMilli(), g.Advertised)
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil || n != 1 {
			return errors.Join(movies.ErrIdentityConflict, err)
		}
		return movieHistory(ctx, tx, id, j.ID, "materialized", j.Asset, "", now)
	}
	result, err := tx.ExecContext(ctx, query, now.UnixMilli(), j.Asset, id, j.ID)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return errors.Join(movies.ErrIdentityConflict, err)
	}
	if j.State == Published {
		return activateMovieAsset(ctx, tx, id, j, g, now)
	}
	return nil
}

// activateMovieAsset makes an imported asset the movie's active asset. For
// an upgrade it supersedes exactly the asset the generation was created to
// replace; the library has already performed the verified switch.
func activateMovieAsset(ctx context.Context, tx *sql.Tx, id int64, j Intent, g movieGeneration, now time.Time) error {
	if _, err := tx.ExecContext(ctx, "UPDATE movie_assets SET lifecycle='imported',availability='available',availability_at=? WHERE asset_reference=?", now.UnixMilli(), j.Asset); err != nil {
		return err
	}
	var current string
	err := tx.QueryRowContext(ctx, "SELECT asset_reference FROM movie_active WHERE tmdb_id=?", id).Scan(&current)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if g.Purpose == "upgrade" {
			return movies.ErrIdentityConflict
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO movie_active(tmdb_id,asset_reference,activated_at) VALUES(?,?,?)", id, j.Asset, now.UnixMilli()); err != nil {
			return err
		}
		if g.Replaces != "" {
			if _, err := tx.ExecContext(ctx, "UPDATE movie_assets SET superseded_by=? WHERE asset_reference=? AND lifecycle='missing'", j.Asset, g.Replaces); err != nil {
				return err
			}
		}
		return movieHistory(ctx, tx, id, j.ID, "imported", j.Asset, g.Purpose, now)
	case err != nil:
		return err
	case current == j.Asset:
		return nil
	case g.Purpose != "upgrade" || current != g.Replaces:
		return movies.ErrIdentityConflict
	}
	if _, err := tx.ExecContext(ctx, "UPDATE movie_active SET asset_reference=?,activated_at=? WHERE tmdb_id=?", j.Asset, now.UnixMilli(), id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE movie_assets SET lifecycle='superseded',superseded_by=? WHERE asset_reference=?", j.Asset, current); err != nil {
		return err
	}
	return movieHistory(ctx, tx, id, j.ID, "replaced", j.Asset, "previous="+current, now)
}

func (s *Store) MovieAssets(ctx context.Context, tmdbID int64) ([]MovieAssetEvidence, error) {
	if !movies.ValidTMDBID(tmdbID) {
		return nil, movies.ErrInvalidMetadata
	}
	rows, err := s.db.QueryContext(ctx, `SELECT asset_reference,coalesce(job,0),origin,materialized_at,imported_at,indexed_at,accessible_at,playback_verified_at
		FROM movie_assets WHERE tmdb_id=? ORDER BY materialized_at DESC,asset_reference LIMIT 100`, tmdbID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MovieAssetEvidence{}
	for rows.Next() {
		var v MovieAssetEvidence
		if err := rows.Scan(&v.Reference, &v.Job, &v.Origin, &v.Materialized, &v.Imported, &v.Indexed, &v.Accessible, &v.PlaybackVerified); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
