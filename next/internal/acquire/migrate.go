package acquire

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/movies"
	"github.com/cineforgarr/cineforgarr/next/internal/television"
)

var ErrMigrationEntryExists = errors.New("catalog entry already exists")

// ValidMigrationRoot checks a logical root key, not a filesystem path or a
// claim that the root has been configured.
func ValidMigrationRoot(key string) bool { return indexerKey.MatchString(key) }

// StageMigratedMovie writes metadata and an unmonitored record in the same
// transaction. An existing record (including a removal) is never rewritten.
func (s *Store) StageMigratedMovie(ctx context.Context, m movies.Metadata, profile, root string, now time.Time) error {
	return s.AddOperatorMovie(ctx, m, profile, root, false, now)
}

func (s *Store) AddOperatorMovie(ctx context.Context, m movies.Metadata, profile, root string, monitored bool, now time.Time) error {
	m, err := m.Normalize()
	if err != nil {
		return err
	}
	if !ValidMigrationRoot(root) {
		return movies.ErrInvalidMetadata
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		if err := migrationEntryAbsent(ctx, tx, "SELECT EXISTS(SELECT 1 FROM movie_records WHERE tmdb_id=?)", m.TMDBID); err != nil {
			return err
		}
		if err := refreshMovie(ctx, tx, m, now); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO movie_records(tmdb_id,monitored,profile_key,root_key) VALUES(?,?,?,?)", m.TMDBID, monitored, profile, root)
		return err
	})
}

// StageMigratedSeries inserts metadata and mappings atomically. The series
// table's default monitoring mode is none.
func (s *Store) StageMigratedSeries(ctx context.Context, series television.Series, profile, root string, now time.Time) error {
	if err := series.Validate(); err != nil {
		return err
	}
	if !ValidMigrationRoot(root) {
		return television.ErrInvalidMetadata
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		if err := migrationEntryAbsent(ctx, tx, "SELECT EXISTS(SELECT 1 FROM tv_series WHERE tmdb_id=?)", series.TMDBID); err != nil {
			return err
		}
		if err := refreshSeries(ctx, tx, series, now); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "UPDATE tv_series SET profile_key=?,root_key=? WHERE tmdb_id=?", profile, root, series.TMDBID)
		return err
	})
}

func migrationEntryAbsent(ctx context.Context, tx *sql.Tx, query string, id int64) error {
	var exists bool
	if err := tx.QueryRowContext(ctx, query, id).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return ErrMigrationEntryExists
	}
	return nil
}
