package acquire

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"
)

var ErrTVSubmissionDeferred = errors.New("television submission is paused, already reserved, ineligible or over budget")

// The two deferrals that resolve by waiting, as opposed to an ineligible or
// already reserved batch. Both match ErrTVSubmissionDeferred.
var (
	ErrTVSubmissionPaused = fmt.Errorf("%w: acquisitions are paused", ErrTVSubmissionDeferred)
	ErrTVSubmissionBudget = fmt.Errorf("%w: daily submission budget is used", ErrTVSubmissionDeferred)
)

type TVSubmission struct {
	Batch   int64
	Key     string
	Release string
	State   State
	Receipt string
	Failure Class
	Checks  int
	Due     int64
}

const tvSubmissionFields = "batch,submission_key,release,state,coalesce(receipt,''),failure,checks,due"

func scanTVSubmission(row *sql.Row) (TVSubmission, error) {
	var x TVSubmission
	err := row.Scan(&x.Batch, &x.Key, &x.Release, &x.State, &x.Receipt, &x.Failure, &x.Checks, &x.Due)
	return x, err
}

func (s *Store) TVSubmission(ctx context.Context, batch int64) (TVSubmission, error) {
	return scanTVSubmission(s.db.QueryRowContext(ctx, "SELECT "+tvSubmissionFields+" FROM tv_submissions WHERE batch=?", batch))
}

func (s *Store) claimTVSubmission(ctx context.Context, batch int64, ref string, at time.Time, limit int) (TVSubmission, error) {
	var out TVSubmission
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var paused, already bool
		if err := tx.QueryRowContext(ctx, `SELECT paused,EXISTS(SELECT 1 FROM tv_submissions WHERE batch=?) FROM controls WHERE id=1`, batch).Scan(&paused, &already); err != nil {
			return err
		}
		if already {
			return ErrTVSubmissionDeferred
		}
		if paused {
			return ErrTVSubmissionPaused
		}
		day := at.UTC().Format(time.DateOnly)
		var used int
		if err := tx.QueryRowContext(ctx, reservationsForDay, day, day).Scan(&used); err != nil {
			return err
		}
		if used >= limit {
			return ErrTVSubmissionBudget
		}
		if err := releaseCooling(ctx, tx, ref, at); err != nil {
			return err
		}
		if err := recheckTVBatch(ctx, tx, batch, at); err != nil {
			return err
		}
		key := make([]byte, 16)
		if _, err := rand.Read(key); err != nil {
			return err
		}
		out = TVSubmission{Batch: batch, Key: hex.EncodeToString(key), Release: ref, State: Submitting, Due: at.UnixMilli()}
		_, err := tx.ExecContext(ctx, `INSERT INTO tv_submissions(batch,submission_key,day,release,state,due) VALUES(?,?,?,?,?,?)`,
			batch, out.Key, day, ref, out.State, out.Due)
		return err
	})
	if err != nil {
		return TVSubmission{}, err
	}
	return out, nil
}

func (s *Store) finishTVSubmission(ctx context.Context, old, out TVSubmission) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if out.Receipt != "" {
			var duplicate bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM acquisition_attempts WHERE receipt=?)
				OR EXISTS(SELECT 1 FROM tv_submissions WHERE receipt=? AND batch<>?)`, out.Receipt, out.Receipt, out.Batch).Scan(&duplicate); err != nil {
				return err
			}
			if duplicate {
				out.State, out.Failure, out.Receipt = Intervention, Contract, ""
			}
		}
		res, err := tx.ExecContext(ctx, `UPDATE tv_submissions SET state=?,receipt=nullif(?,''),failure=?,checks=?,due=?
			WHERE batch=? AND submission_key=? AND state=? AND checks=? AND due=?`,
			out.State, out.Receipt, out.Failure, out.Checks, out.Due, old.Batch, old.Key, old.State, old.Checks, old.Due)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return errors.Join(ErrTransition, err)
		}
		if out.State == Failed && out.Failure == Release {
			if err := addReleaseCooldown(ctx, tx, out.Release, "definitive_release_failure", time.UnixMilli(out.Due).Add(DefaultReleaseCooldown)); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO tv_episode_history(episode_id,at,kind,batch,detail)
				SELECT episode_id,?,'release_failed',batch,? FROM tv_batch_members WHERE batch=? AND state='reserved'`,
				out.Due, out.Release, out.Batch); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE tv_batch_members SET state='failed_release' WHERE batch=? AND state='reserved'`, out.Batch); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, "DELETE FROM tv_episode_claims WHERE batch=?", out.Batch)
			return err
		}
		return nil
	})
}

// SubmitTV grants one durable SAB/backend mutation for an exact batch and
// opaque result. Pending, ambiguous, or accepted reservations cannot resend.
func (s *Service) SubmitTV(ctx context.Context, batch int64, ref string) error {
	if batch <= 0 || !ValidReleaseReference(ref) {
		return ErrTVSubmissionDeferred
	}
	s.worker.Lock()
	defer s.worker.Unlock()
	old, err := s.store.claimTVSubmission(ctx, batch, ref, s.now(), s.policy.DailyLimit)
	if err != nil {
		return err
	}
	io, cancel := context.WithTimeout(ctx, s.policy.CallTimeout)
	defer cancel()
	receipt, err := s.backend.Submit(io, Submission{Key: old.Key, Release: old.Release})
	out := old
	out.State, out.Failure = Uncertain, Contract
	if err != nil {
		f := classify(err)
		out.Failure = f.Class
		if f.Class == Release && f.Definitive {
			out.State = Failed
		}
		if f.RetryAfter > 0 {
			out.Due = s.now().Add(max(s.policy.Delay, f.RetryAfter)).UnixMilli()
		}
	} else if receipt.Key == old.Key && receipt.ID != "" {
		out.State, out.Receipt, out.Failure = Accepted, receipt.ID, ""
	}
	return s.store.finishTVSubmission(ctx, old, out)
}

// ReconcileTV never submits. It settles only exact receipt evidence with
// bounded retries, even while the application is paused.
func (s *Service) ReconcileTV(ctx context.Context, batch int64) error {
	s.worker.Lock()
	defer s.worker.Unlock()
	old, err := s.store.TVSubmission(ctx, batch)
	if err != nil {
		return err
	}
	if old.State != Uncertain && old.State != Submitting {
		return nil
	}
	if s.now().UnixMilli() < old.Due {
		return ErrTVSubmissionDeferred
	}
	io, cancel := context.WithTimeout(ctx, s.policy.CallTimeout)
	defer cancel()
	rows, err := s.backend.Find(io, Submission{Key: old.Key, Release: old.Release})
	out := old
	out.State, out.Failure, out.Checks = Uncertain, Missing, old.Checks+1
	out.Due = s.now().Add(s.policy.Delay).UnixMilli()
	switch {
	case err != nil:
		f := classify(err)
		out.Failure = f.Class
		out.Due = s.now().Add(max(s.policy.Delay, f.RetryAfter)).UnixMilli()
	case len(rows) > 1 || (len(rows) == 1 && (rows[0].Key != old.Key || rows[0].ID == "")):
		out.State, out.Failure = Intervention, Contract
	case len(rows) == 1:
		out.State, out.Failure, out.Receipt = Accepted, "", rows[0].ID
	}
	if out.State == Uncertain && (out.Checks >= s.policy.MaxChecks || out.Failure == Auth || out.Failure == Contract) {
		out.State = Intervention
	}
	return s.store.finishTVSubmission(ctx, old, out)
}
