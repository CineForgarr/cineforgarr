package acquire

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/movies"
	"github.com/cineforgarr/cineforgarr/next/internal/release"
)

// recordInitialGeneration gives a newly created first acquisition its
// generation row, so the acquisition ledger lists it and its asset inherits
// the advertised resolution. Unrecognised labels are stored as unknown.
func recordInitialGeneration(ctx context.Context, tx *sql.Tx, j Intent, id int64, advertised string, now time.Time) error {
	if release.QualityFromLabel(advertised).Evidence != release.Verified {
		advertised = ""
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO movie_generations(job,tmdb_id,generation,purpose,replaces_asset,advertised_resolution,created_at)
		VALUES(?,?,1,'initial','',?,?) ON CONFLICT(job) DO NOTHING`, j.ID, id, advertised, now.UnixMilli())
	return err
}

var (
	ErrMovieNotEligible  = errors.New("movie is not eligible for monitored acquisition")
	ErrUnmanagedIntent   = errors.New("movie already has a separate unmanaged acquisition intent")
	ErrConflictingIntent = errors.New("movie already has an acquisition intent with different selection")
)

// RequestMonitoredMovie keeps the catalog check and acquisition admission in
// one SQLite transaction. The worker rechecks these conditions before claim.
func (s *Store) RequestMonitoredMovie(ctx context.Context, id int64, now time.Time) (j Intent, created bool, err error) {
	if !movies.ValidTMDBID(id) {
		return j, false, movies.ErrInvalidMetadata
	}
	err = s.tx(ctx, func(tx *sql.Tx) error {
		r, err := eligibleMovie(ctx, tx, id, now, false)
		if err != nil {
			return err
		}
		j, created, err = createIntent(ctx, tx, r.CanonicalKey(), true, now)
		if err == nil && created {
			err = recordInitialGeneration(ctx, tx, j, id, "", now)
		}
		if err == nil && !created {
			var managed bool
			err = tx.QueryRowContext(ctx, "SELECT catalog_managed FROM jobs WHERE id=?", j.ID).Scan(&managed)
			if err == nil && !managed {
				err = ErrUnmanagedIntent
				j = Intent{}
			}
		}
		return err
	})
	return
}

// RequestManualMovie locks in an explicitly selected, already verified opaque
// release reference. It does not replace a pre-existing active request.
func (s *Store) RequestManualMovie(ctx context.Context, id int64, protectedRef string, now time.Time) (j Intent, created bool, err error) {
	return s.RequestManualMovieRelease(ctx, id, protectedRef, "", now)
}

// RequestManualMovieRelease is RequestManualMovie that also records the
// selected release's advertised resolution (e.g. "720p" parsed from its
// title) on the initial generation, so the imported asset carries it.
func (s *Store) RequestManualMovieRelease(ctx context.Context, id int64, protectedRef, advertised string, now time.Time) (j Intent, created bool, err error) {
	if !movies.ValidTMDBID(id) || !ValidReleaseReference(protectedRef) {
		return j, false, movies.ErrInvalidMetadata
	}
	err = s.tx(ctx, func(tx *sql.Tx) error {
		r, err := eligibleMovie(ctx, tx, id, now, true)
		if err != nil {
			return err
		}
		j, created, err = createIntent(ctx, tx, r.CanonicalKey(), true, now)
		if err != nil {
			return err
		}
		if !created {
			var manual bool
			if err := tx.QueryRowContext(ctx, "SELECT catalog_manual FROM jobs WHERE id=?", j.ID).Scan(&manual); err != nil {
				return err
			}
			if !manual || j.Release != protectedRef {
				return ErrConflictingIntent
			}
			return nil
		}
		if err := recordInitialGeneration(ctx, tx, j, id, advertised, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE jobs SET catalog_manual=1 WHERE id=?", j.ID); err != nil {
			return err
		}
		admitted := j
		admitted.State = Admitted
		if err := advance(ctx, tx, j, admitted, now); err != nil {
			return err
		}
		j.State, j.Release = Selected, protectedRef
		return advance(ctx, tx, admitted, j, now)
	})
	if err != nil {
		return Intent{}, false, err
	}
	return
}

func eligibleMovie(ctx context.Context, tx *sql.Tx, id int64, now time.Time, manual bool) (movies.Record, error) {
	r, err := readMovie(ctx, tx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return r, ErrMovieNotEligible
	}
	if err != nil {
		return r, err
	}
	if err := storageIncidentGuard(ctx, tx, r.RootKey); err != nil {
		return r, fmt.Errorf("%w: %w", ErrMovieNotEligible, err)
	}
	check := r
	if manual {
		check.Monitored = true // only for explicit user selection; do not persist it
	}
	reason, err := movieReleaseEligibility(ctx, tx, check, now)
	if err != nil {
		return r, err
	}
	if reason != "eligible_by_monitor_and_release_date" {
		return r, fmt.Errorf("%w: %s", ErrMovieNotEligible, reason)
	}
	var known bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM movie_assets WHERE tmdb_id=?)", id).Scan(&known); err != nil {
		return r, err
	}
	if known {
		return r, fmt.Errorf("%w: known_asset_requires_explicit_rerequest_policy", ErrMovieNotEligible)
	}
	return r, nil
}

// RefreshMovie queries the injected provider and persists only normalized
// matching metadata. Existing IDs cannot silently change on refresh.
func (s *Store) RefreshMovie(ctx context.Context, provider movies.MetadataProvider, id int64, at time.Time) error {
	if provider == nil || !movies.ValidTMDBID(id) {
		return movies.ErrInvalidMetadata
	}
	m, err := provider.MovieDetails(ctx, id)
	if err != nil {
		return err
	}
	if m.TMDBID != id {
		return movies.ErrIdentityConflict
	}
	m, err = m.Normalize()
	if err != nil {
		return err
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		return refreshMovie(ctx, tx, m, at)
	})
}

func refreshMovie(ctx context.Context, tx *sql.Tx, m movies.Metadata, at time.Time) error {
	id := m.TMDBID
	var priorID, priorDefinition string
	var refreshedAt int64
	err := tx.QueryRowContext(ctx, `SELECT coalesce(imdb_id,''),refreshed_at,definition FROM movie_metadata WHERE tmdb_id=?`, id).Scan(&priorID, &refreshedAt, &priorDefinition)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil && at.UnixMilli() < refreshedAt {
		return nil
	}
	if priorID != "" {
		if m.IMDbID != "" && m.IMDbID != priorID {
			return movies.ErrIdentityConflict
		}
		m.IMDbID = priorID // a partial refresh cannot discard an established mapping
	}
	if err == nil && m.ReleaseDate == "" {
		var old movies.Metadata
		if json.Unmarshal([]byte(priorDefinition), &old) == nil {
			m.ReleaseDate = old.ReleaseDate
		}
	}
	if m.IMDbID != "" {
		var other int64
		err := tx.QueryRowContext(ctx, `SELECT tmdb_id FROM movie_metadata WHERE imdb_id=? AND tmdb_id<>?`, m.IMDbID, id).Scan(&other)
		switch {
		case err == nil:
			return movies.ErrIdentityConflict
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
	}
	payload, err := json.Marshal(m)
	if err != nil || len(payload) > 8192 {
		return movies.ErrInvalidMetadata
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO movie_metadata(tmdb_id,imdb_id,definition,refreshed_at)
			VALUES(?,nullif(?,''),?,?) ON CONFLICT(tmdb_id) DO UPDATE
			SET imdb_id=excluded.imdb_id,definition=excluded.definition,refreshed_at=excluded.refreshed_at`, id, m.IMDbID, string(payload), at.UnixMilli())
	return err
}

// AddMovie binds cached metadata to a profile and logical root. It never
// reads or creates a media path, and re-adding an active movie is idempotent.
func (s *Store) AddMovie(ctx context.Context, id int64, profile, root string, monitored bool) (bool, error) {
	if !movies.ValidTMDBID(id) || !indexerKey.MatchString(profile) || !indexerKey.MatchString(root) {
		return false, movies.ErrInvalidMetadata
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO movie_records(tmdb_id,monitored,profile_key,root_key)
		VALUES(?,?,?,?) ON CONFLICT(tmdb_id) DO UPDATE SET
		monitored=excluded.monitored,profile_key=excluded.profile_key,root_key=excluded.root_key,removed_at=NULL
		WHERE movie_records.removed_at IS NOT NULL`, id, monitored, profile, root)
	if err != nil {
		return false, rootBindingError(err)
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (s *Store) Movie(ctx context.Context, id int64) (movies.Record, error) {
	return readMovie(ctx, s.db, id)
}

func readMovie(ctx context.Context, query interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, id int64) (movies.Record, error) {
	var r movies.Record
	var raw string
	err := query.QueryRowContext(ctx, `SELECT m.definition,m.refreshed_at,r.monitored,r.profile_key,r.root_key
		FROM movie_records r JOIN movie_metadata m ON m.tmdb_id=r.tmdb_id
		WHERE r.tmdb_id=? AND r.removed_at IS NULL`, id).Scan(&raw, &r.RefreshedAt, &r.Monitored, &r.ProfileKey, &r.RootKey)
	if err != nil {
		return movies.Record{}, err
	}
	if err := json.Unmarshal([]byte(raw), &r.Metadata); err != nil || r.TMDBID != id {
		return movies.Record{}, movies.ErrInvalidMetadata
	}
	return r, nil
}

func (s *Store) SetMovieMonitored(ctx context.Context, id int64, monitored bool) error {
	return s.SetMoviesMonitored(ctx, []int64{id}, monitored)
}

// SetMoviesMonitored applies a bounded all-or-nothing monitoring update.
func (s *Store) SetMoviesMonitored(ctx context.Context, ids []int64, monitored bool) error {
	if len(ids) == 0 || len(ids) > 100 {
		return movies.ErrInvalidMetadata
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		seen := map[int64]bool{}
		for _, id := range ids {
			if !movies.ValidTMDBID(id) {
				return movies.ErrInvalidMetadata
			}
			if seen[id] {
				continue
			}
			seen[id] = true
			res, err := tx.ExecContext(ctx, `UPDATE movie_records SET monitored=? WHERE tmdb_id=? AND removed_at IS NULL`, monitored, id)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if n != 1 {
				return sql.ErrNoRows
			}
		}
		return nil
	})
}

// RemoveMovie tombstones monitored intent only. It has no filesystem or
// provider path and preserves metadata and existing acquisition history.
func (s *Store) RemoveMovie(ctx context.Context, id int64, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE movie_records SET monitored=0,removed_at=?
		WHERE tmdb_id=? AND removed_at IS NULL`, at.UnixMilli(), id)
	return err
}
