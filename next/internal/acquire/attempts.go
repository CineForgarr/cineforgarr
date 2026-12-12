package acquire

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type Attempt struct {
	Key     string `json:"submission_key"`
	UTCDay  string `json:"utc_day"`
	Release string `json:"release_reference"`
	Receipt string `json:"receipt,omitempty"`
	Failed  bool   `json:"definitive_release_failure"`
}

func attemptHistory(ctx context.Context, r eventReader, id int64) ([]Attempt, error) {
	rows, err := r.QueryContext(ctx, `SELECT submission_key,day,release,coalesce(receipt,''),definitive_failure
		FROM acquisition_attempts WHERE job=? ORDER BY rowid LIMIT 5`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Attempt{}
	for rows.Next() {
		var a Attempt
		if err := rows.Scan(&a.Key, &a.UTCDay, &a.Release, &a.Receipt, &a.Failed); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// DetailWithAttempts returns an internally consistent operator view. Archived
// attempts stay visible after reselection; receipts are never reassigned.
func (s *Store) DetailWithAttempts(ctx context.Context, id int64) (j Intent, h []Event, attempts []Attempt, err error) {
	err = s.tx(ctx, func(tx *sql.Tx) error {
		var err error
		j, err = scan(tx.QueryRowContext(ctx, "SELECT "+fields+" FROM jobs WHERE id=?", id))
		if err != nil {
			return err
		}
		h, err = history(ctx, tx, id)
		if err != nil {
			return err
		}
		attempts, err = attemptHistory(ctx, tx, id)
		return err
	})
	return
}

func (s *Store) failedReleaseRefs(ctx context.Context, id int64) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT release FROM acquisition_attempts
		WHERE job=? AND definitive_failure=1 ORDER BY rowid LIMIT 5`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var refs []string
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			return nil, err
		}
		refs = append(refs, ref)
	}
	return refs, rows.Err()
}

// maxUnsent bounds how often one job may fail before reaching the backend
// within a day before an operator must look at it.
const maxUnsent = 5

// unsent withdraws a reservation whose adapter call failed before any backend
// mutation, so the same release may be claimed again. It is safe because no
// submission key was ever sent; the job returns to search.
func (s *Store) unsent(ctx context.Context, old Intent, now time.Time, delay time.Duration) error {
	if old.State != Submitting || old.Key == "" {
		return ErrTransition
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		r, err := tx.ExecContext(ctx, `DELETE FROM acquisition_attempts
			WHERE job=? AND submission_key=? AND receipt IS NULL AND definitive_failure=0`, old.ID, old.Key)
		if err != nil {
			return err
		}
		if n, err := r.RowsAffected(); err != nil || n != 1 {
			return errors.Join(ErrTransition, err)
		}
		var recent int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM transitions WHERE job=? AND reason=? AND at>?",
			old.ID, NotSent, now.Add(-24*time.Hour).UnixMilli()).Scan(&recent); err != nil {
			return err
		}
		j := old
		j.Key, j.State, j.Failure, j.Due = "", Searching, NotSent, now.Add(delay).UnixMilli()
		if recent+1 >= maxUnsent {
			j.State, j.Due = Intervention, now.UnixMilli()
		}
		return advance(ctx, tx, old, j, now)
	})
}

func (s *Store) failRelease(ctx context.Context, old Intent, now time.Time, delay time.Duration, maxAttempts int) error {
	if old.State != Submitting && old.State != Acquiring {
		return ErrTransition
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		r, err := tx.ExecContext(ctx, `UPDATE acquisition_attempts SET definitive_failure=1
			WHERE job=? AND submission_key=? AND definitive_failure=0`, old.ID, old.Key)
		if err != nil {
			return err
		}
		if n, err := r.RowsAffected(); err != nil || n != 1 {
			return errors.Join(ErrTransition, err)
		}
		var attempts int
		var manual bool
		if err := tx.QueryRowContext(ctx, `SELECT catalog_manual,
			(SELECT count(*) FROM acquisition_attempts WHERE job=jobs.id) FROM jobs WHERE id=?`, old.ID).Scan(&manual, &attempts); err != nil {
			return err
		}
		if err := addReleaseCooldown(ctx, tx, old.Release, "definitive_release_failure", now.Add(DefaultReleaseCooldown)); err != nil {
			return err
		}
		j := old
		j.State, j.Failure, j.Due = Failed, Release, now.UnixMilli()
		if !manual && attempts < maxAttempts {
			j.State, j.Due = Searching, now.Add(delay).UnixMilli()
			j.Key, j.Receipt, j.Asset, j.Release = "", "", "", ""
		}
		return advance(ctx, tx, old, j, now)
	})
}
