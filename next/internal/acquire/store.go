package acquire

import (
	"context"
	"crypto/rand"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/movies"
	_ "modernc.org/sqlite"
)

//go:embed 001_init.sql
var migration string

//go:embed 002_indexer_requests.sql
var indexerRequestsMigration string

//go:embed 003_acquisition_attempts.sql
var acquisitionAttemptsMigration string

//go:embed 004_indexer_configs.sql
var indexerConfigsMigration string

//go:embed 005_quality_profiles.sql
var qualityProfilesMigration string

//go:embed 006_movie_catalog.sql
var movieCatalogMigration string

//go:embed 007_movie_asset_evidence.sql
var movieAssetsMigration string

//go:embed 008_manual_movies.sql
var manualMoviesMigration string

//go:embed 009_television_catalog.sql
var televisionCatalogMigration string

//go:embed 010_television_batches.sql
var televisionBatchesMigration string

//go:embed 011_television_submissions.sql
var televisionSubmissionsMigration string

//go:embed 012_television_assets.sql
var televisionAssetsMigration string

//go:embed 013_movie_generations.sql
var movieGenerationsMigration string

//go:embed 014_indexer_management.sql
var indexerManagementMigration string

//go:embed 015_notifications.sql
var notificationsMigration string

//go:embed 016_operator_tv_work.sql
var operatorTVMigration string

//go:embed 017_indexer_request_get.sql
var indexerGetMigration string

//go:embed 018_indexer_quotas.sql
var indexerQuotasMigration string

//go:embed 019_operator_tv_failed.sql
var operatorTVFailedMigration string

//go:embed 020_tv_file_evidence.sql
var tvFileEvidenceMigration string

//go:embed 021_operator_tv_failure.sql
var operatorTVFailureMigration string

//go:embed 022_storage_scopes.sql
var storageScopesMigration string

//go:embed 023_catalog_lifecycle.sql
var catalogLifecycleMigration string

//go:embed 024_operator_policies.sql
var operatorPoliciesMigration string

var (
	ErrInvalidMovie = errors.New("movie must be tmdb:<positive integer>")
	ErrTransition   = errors.New("invalid or stale state transition")
	ErrCancelUnsafe = errors.New("cannot safely cancel an active or finished acquisition")
)

type Store struct {
	db   *sql.DB
	lock *os.File
}

// Open takes a nonblocking OS lock for the life of the worker. Do not share the
// data directory via network filesystems, alias the DB via links, or run a second writer.
func Open(ctx context.Context, path string) (*Store, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	dir, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	path = filepath.Join(dir, filepath.Base(path))
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return nil, errors.New("database must be a regular file")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		return nil, fmt.Errorf("exclusive database lock: %w", err)
	}
	dsn := url.URL{Scheme: "file", Path: path, RawQuery: "_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=synchronous(FULL)&_txlock=immediate"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		lock.Close()
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db, lock}
	if err := s.init(ctx); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error { return errors.Join(s.db.Close(), s.lock.Close()) }

func (s *Store) init(ctx context.Context) error {
	var journal string
	if err := s.db.QueryRowContext(ctx, "PRAGMA journal_mode=WAL").Scan(&journal); err != nil {
		return err
	}
	if journal != "wal" {
		return errors.New("SQLite WAL unavailable")
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		var v int
		if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&v); err != nil {
			return err
		}
		switch v {
		case 0:
			if _, err := tx.ExecContext(ctx, migration); err != nil {
				return err
			}
			fallthrough
		case 1:
			if _, err := tx.ExecContext(ctx, indexerRequestsMigration); err != nil {
				return err
			}
			fallthrough
		case 2:
			if _, err := tx.ExecContext(ctx, acquisitionAttemptsMigration); err != nil {
				return err
			}
			fallthrough
		case 3:
			if _, err := tx.ExecContext(ctx, indexerConfigsMigration); err != nil {
				return err
			}
			fallthrough
		case 4:
			if _, err := tx.ExecContext(ctx, qualityProfilesMigration); err != nil {
				return err
			}
			fallthrough
		case 5:
			if _, err := tx.ExecContext(ctx, movieCatalogMigration); err != nil {
				return err
			}
			fallthrough
		case 6:
			if _, err := tx.ExecContext(ctx, movieAssetsMigration); err != nil {
				return err
			}
			fallthrough
		case 7:
			if _, err := tx.ExecContext(ctx, manualMoviesMigration); err != nil {
				return err
			}
			fallthrough
		case 8:
			if _, err := tx.ExecContext(ctx, televisionCatalogMigration); err != nil {
				return err
			}
			fallthrough
		case 9:
			if _, err := tx.ExecContext(ctx, televisionBatchesMigration); err != nil {
				return err
			}
			fallthrough
		case 10:
			if _, err := tx.ExecContext(ctx, televisionSubmissionsMigration); err != nil {
				return err
			}
			fallthrough
		case 11:
			if _, err := tx.ExecContext(ctx, televisionAssetsMigration); err != nil {
				return err
			}
			fallthrough
		case 12:
			if _, err := tx.ExecContext(ctx, movieGenerationsMigration); err != nil {
				return err
			}
			fallthrough
		case 13:
			if _, err := tx.ExecContext(ctx, indexerManagementMigration); err != nil {
				return err
			}
			fallthrough
		case 14:
			if _, err := tx.ExecContext(ctx, notificationsMigration); err != nil {
				return err
			}
			fallthrough
		case 15:
			if _, err := tx.ExecContext(ctx, operatorTVMigration); err != nil {
				return err
			}
			fallthrough
		case 16:
			if _, err := tx.ExecContext(ctx, indexerGetMigration); err != nil {
				return err
			}
			fallthrough
		case 17:
			if _, err := tx.ExecContext(ctx, indexerQuotasMigration); err != nil {
				return err
			}
			fallthrough
		case 18:
			if _, err := tx.ExecContext(ctx, operatorTVFailedMigration); err != nil {
				return err
			}
			fallthrough
		case 19:
			if _, err := tx.ExecContext(ctx, tvFileEvidenceMigration); err != nil {
				return err
			}
			fallthrough
		case 20:
			if _, err := tx.ExecContext(ctx, operatorTVFailureMigration); err != nil {
				return err
			}
			fallthrough
		case 21:
			if _, err := tx.ExecContext(ctx, storageScopesMigration); err != nil {
				return err
			}
			fallthrough
		case 22:
			if _, err := tx.ExecContext(ctx, catalogLifecycleMigration); err != nil {
				return err
			}
			fallthrough
		case 23:
			if _, err := tx.ExecContext(ctx, operatorPoliciesMigration); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, "PRAGMA user_version=24")
			return err
		case 24:
			return nil
		default:
			return fmt.Errorf("unsupported schema version %d", v)
		}
	})
}

func (s *Store) tx(ctx context.Context, run func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := run(tx); err != nil {
		return err
	}
	return tx.Commit()
}

const fields = "id,movie,state,coalesce(submission_key,''),release,coalesce(receipt,''),asset,failure,checks,due"

func scan(row interface{ Scan(...any) error }) (Intent, error) {
	var j Intent
	err := row.Scan(&j.ID, &j.Movie, &j.State, &j.Key, &j.Release, &j.Receipt, &j.Asset, &j.Failure, &j.Checks, &j.Due)
	return j, err
}

func (s *Store) Create(ctx context.Context, movie string, now time.Time) (j Intent, created bool, err error) {
	movie, ok := strings.CutPrefix(movie, "tmdb:")
	n, parseErr := strconv.ParseUint(movie, 10, 63)
	if !ok || parseErr != nil || n == 0 {
		return j, false, ErrInvalidMovie
	}
	movie = "tmdb:" + strconv.FormatUint(n, 10)
	err = s.tx(ctx, func(tx *sql.Tx) error {
		var err error
		j, created, err = createIntent(ctx, tx, movie, false, now)
		return err
	})
	return
}

func createIntent(ctx context.Context, tx *sql.Tx, movie string, managed bool, now time.Time) (Intent, bool, error) {
	r, err := tx.ExecContext(ctx, `INSERT INTO jobs(movie,state,due,catalog_managed) VALUES(?,?,?,?)
		ON CONFLICT(movie) DO NOTHING`, movie, Requested, now.UnixMilli(), managed)
	if err != nil {
		return Intent{}, false, err
	}
	rows, err := r.RowsAffected()
	if err != nil {
		return Intent{}, false, err
	}
	j, err := scan(tx.QueryRowContext(ctx, "SELECT "+fields+" FROM jobs WHERE movie=?", movie))
	if err != nil {
		return Intent{}, false, err
	}
	if rows == 1 {
		err = record(ctx, tx, j, now)
	}
	return j, rows == 1, err
}

func (s *Store) Get(ctx context.Context, id int64) (Intent, error) {
	return scan(s.db.QueryRowContext(ctx, "SELECT "+fields+" FROM jobs WHERE id=?", id))
}

func (s *Store) History(ctx context.Context, id int64) ([]Event, error) {
	return history(ctx, s.db, id)
}

type eventReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// Detail returns the state and corresponding history from a single snapshot.
func (s *Store) Detail(ctx context.Context, id int64) (j Intent, h []Event, err error) {
	err = s.tx(ctx, func(tx *sql.Tx) error {
		var err error
		j, err = scan(tx.QueryRowContext(ctx, "SELECT "+fields+" FROM jobs WHERE id=?", id))
		if err != nil {
			return err
		}
		h, err = history(ctx, tx, id)
		return err
	})
	return
}

func history(ctx context.Context, r eventReader, id int64) ([]Event, error) {
	rows, err := r.QueryContext(ctx, "SELECT state,reason,at FROM transitions WHERE job=? ORDER BY seq", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := []Event{}
	for rows.Next() {
		var e Event
		if err := rows.Scan(&e.State, &e.Reason, &e.At); err != nil {
			return nil, err
		}
		events = append(events, e)
	}
	return events, rows.Err()
}

func (s *Store) Pause(ctx context.Context, pause bool) error {
	_, err := s.db.ExecContext(ctx, "UPDATE controls SET paused=? WHERE id=1", pause)
	return err
}

func (s *Store) ReservationsUsed(ctx context.Context, day string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, reservationsForDay, day, day).Scan(&n)
	return n, err
}

const reservationsForDay = `SELECT (SELECT count(*) FROM acquisition_attempts WHERE day=?)
	+ (SELECT count(*) FROM tv_submissions WHERE day=?)`

func (s *Store) next(ctx context.Context, now time.Time) (Intent, error) {
	return s.nextEligible(ctx, now, true)
}

func (s *Store) nextEligible(ctx context.Context, now time.Time, allowNew bool) (Intent, error) {
	return s.nextEligibleInRoot(ctx, now, allowNew, "")
}

func (s *Store) nextEligibleInRoot(ctx context.Context, now time.Time, allowNew bool, root string) (Intent, error) {
	return scan(s.db.QueryRowContext(ctx, "SELECT "+fields+` FROM jobs
		WHERE due <= ? AND state NOT IN ('failed','canceled','requires_intervention','sampled_playable')
		AND (?='' OR (catalog_managed=1 AND EXISTS(SELECT 1 FROM movie_records r
		  WHERE r.root_key=? AND r.tmdb_id=coalesce((SELECT tmdb_id FROM movie_generations g WHERE g.job=jobs.id),
		  CAST(substr(jobs.movie,6) AS INTEGER)))))
		AND ((? AND (SELECT paused FROM controls WHERE id=1)=0)
		  OR state IN ('submitting','submission_uncertain','accepted','acquiring','media_server_notified','indexed','accessible'))
		ORDER BY due,id LIMIT 1`, now.UnixMilli(), root, root, allowNew))
}

func record(ctx context.Context, tx *sql.Tx, j Intent, now time.Time) error {
	_, err := tx.ExecContext(ctx, "INSERT INTO transitions(job,state,reason,at) VALUES(?,?,?,?)", j.ID, j.State, j.Failure, now.UnixMilli())
	return err
}

func update(ctx context.Context, tx *sql.Tx, old, j Intent, now time.Time) error {
	r, err := tx.ExecContext(ctx, `UPDATE jobs SET state=?,submission_key=nullif(?,''),release=?,receipt=nullif(?,''),asset=?,
		failure=?,checks=?,due=? WHERE id=? AND state=? AND checks=? AND due=?`,
		j.State, j.Key, j.Release, j.Receipt, j.Asset, j.Failure, j.Checks, j.Due, j.ID, old.State, old.Checks, old.Due)
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrTransition
	}
	return record(ctx, tx, j, now)
}

func advance(ctx context.Context, tx *sql.Tx, old, j Intent, now time.Time) error {
	for _, next := range transitions[old.State] {
		if j.State == next {
			j.Checks = 0
			if err := linkMovieEvidence(ctx, tx, j, now); err != nil {
				if !errors.Is(err, movies.ErrIdentityConflict) {
					return err
				}
				j.State, j.Failure, j.Asset = Intervention, Contract, old.Asset
			}
			return update(ctx, tx, old, j, now)
		}
	}
	return ErrTransition
}

func (s *Store) change(ctx context.Context, old, j Intent, now time.Time) error {
	return s.tx(ctx, func(tx *sql.Tx) error { return advance(ctx, tx, old, j, now) })
}

func (s *Store) wait(ctx context.Context, old, j Intent, now time.Time) error {
	return s.tx(ctx, func(tx *sql.Tx) error { return update(ctx, tx, old, j, now) })
}

// claim persists permission to make exactly one adapter call. A second worker
// cannot get the same grant even if it has a stale copy of the job.
func (s *Store) claim(ctx context.Context, old Intent, now time.Time, limit int) (Intent, bool, error) {
	j, granted := old, false
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if old.State != Selected {
			return ErrTransition
		}
		var paused bool
		if err := tx.QueryRowContext(ctx, "SELECT paused FROM controls WHERE id=1").Scan(&paused); err != nil {
			return err
		}
		if paused {
			return nil
		}
		var managed, manual bool
		if err := tx.QueryRowContext(ctx, "SELECT catalog_managed,catalog_manual FROM jobs WHERE id=?", old.ID).Scan(&managed, &manual); err != nil {
			return err
		}
		if managed {
			n, _, ok := ParseMovieKey(j.Movie)
			if !ok {
				return ErrTransition
			}
			if err := eligibleGeneration(ctx, tx, j.ID, n, now, manual); err != nil {
				if !errors.Is(err, ErrMovieNotEligible) {
					return err
				}
				j.State, j.Failure, j.Due = Canceled, "", now.UnixMilli()
				return advance(ctx, tx, old, j, now)
			}
		}
		day := now.UTC().Format(time.DateOnly)
		var used int
		if err := tx.QueryRowContext(ctx, reservationsForDay, day, day).Scan(&used); err != nil {
			return err
		}
		if used >= limit {
			y, m, d := now.UTC().Date()
			j.Failure, j.Due = Budget, time.Date(y, m, d+1, 0, 0, 0, 0, time.UTC).UnixMilli()
			return update(ctx, tx, old, j, now)
		}
		key := make([]byte, 16)
		if _, err := rand.Read(key); err != nil {
			return err
		}
		j.Key, j.State, j.Failure = hex.EncodeToString(key), Submitting, ""
		if err := advance(ctx, tx, old, j, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO acquisition_attempts(job,submission_key,day,release) VALUES(?,?,?,?)", j.ID, j.Key, day, j.Release); err != nil {
			return err
		}
		granted = true
		return nil
	})
	return j, granted, err
}
