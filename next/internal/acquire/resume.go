package acquire

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Resumed marks an operator-confirmed return from requires_intervention.
const Resumed Class = "operator_resumed"

var ErrResumeUnsafe = errors.New("only a post-receipt, local-only stage can be resumed after intervention")

// resumable lists the stages whose next step is local (publish, notify,
// observe). Every one already holds an accepted receipt and a materialized
// asset, so resuming never sends, re-sends or searches at a provider.
var resumable = map[State]bool{Ready: true, Published: true, Notified: true, Indexed: true, Accessible: true}

// ResumeIntervention returns a movie job from requires_intervention to the
// exact stage it failed in, after the operator has corrected the cause. The
// receipt, asset and submission key are kept; the attempt budget restarts.
// Earlier stages (search, submission, acquiring) are refused: those require
// receipt reconciliation, not a resume.
func (s *Store) ResumeIntervention(ctx context.Context, id int64, now time.Time) (State, error) {
	var resumed State
	err := s.tx(ctx, func(tx *sql.Tx) error {
		j, err := scan(tx.QueryRowContext(ctx, "SELECT "+fields+" FROM jobs WHERE id=?", id))
		if err != nil {
			return err
		}
		if j.State != Intervention || j.Receipt == "" || j.Asset == "" || j.Key == "" {
			return ErrResumeUnsafe
		}
		rows, err := tx.QueryContext(ctx, "SELECT state FROM transitions WHERE job=? ORDER BY seq DESC LIMIT 2", id)
		if err != nil {
			return err
		}
		var states []State
		for rows.Next() {
			var st State
			if err := rows.Scan(&st); err != nil {
				rows.Close()
				return err
			}
			states = append(states, st)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		if len(states) != 2 || states[0] != Intervention || !resumable[states[1]] {
			return ErrResumeUnsafe
		}
		out := j
		out.State, out.Failure, out.Checks, out.Due = states[1], "", 0, now.UnixMilli()
		r, err := tx.ExecContext(ctx, `UPDATE jobs SET state=?,failure='',checks=0,due=? WHERE id=? AND state=? AND checks=? AND due=?`,
			out.State, out.Due, j.ID, j.State, j.Checks, j.Due)
		if err != nil {
			return err
		}
		if n, err := r.RowsAffected(); err != nil || n != 1 {
			return errors.Join(ErrTransition, err)
		}
		out.Failure = Resumed
		resumed = out.State
		return record(ctx, tx, out, now)
	})
	return resumed, err
}

// ResumeOperatorTV returns an operator TV batch from intervention to pending
// after the operator corrected the cause. Only batches whose submission
// already holds a receipt can be resumed, so the worker re-reads that exact
// receipt and never submits or searches again. The retry budget restarts.
func (s *Store) ResumeOperatorTV(ctx context.Context, batch int64, now time.Time) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if err := checkTVResume(ctx, tx, batch); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE operator_tv_work SET state='pending',retries=0,due=?,failure='' WHERE batch=? AND state='intervention'`,
			now.UnixMilli(), batch)
		return err
	})
}

func checkTVResume(ctx context.Context, tx *sql.Tx, batch int64) error {
	var state, receipt, closed string
	var submission State
	err := tx.QueryRowContext(ctx, `SELECT w.state,coalesce(x.receipt,''),b.closed,coalesce(x.state,'') FROM operator_tv_work w
		JOIN tv_batches b ON b.id=w.batch LEFT JOIN tv_submissions x ON x.batch=w.batch WHERE w.batch=?`, batch).
		Scan(&state, &receipt, &closed, &submission)
	if err != nil {
		return err
	}
	if state != "intervention" || submission != Accepted || receipt == "" || closed != "" {
		return ErrResumeUnsafe
	}
	return nil
}
