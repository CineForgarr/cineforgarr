package scheduler

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// ExpediteRetention bounds how long an expedite cause is remembered.
const ExpediteRetention = 30 * 24 * time.Hour

// Expedite moves an existing queued task forward to now because of new
// evidence, for example a release for the subject appearing in an indexer
// feed. It never creates work, never touches a leased, completed, failed or
// intervention task, and never bypasses pauses, budgets or concurrency:
// dispatch still applies them. Each cause moves a subject at most once, so a
// feed item that keeps reappearing cannot defeat the task's retry backoff.
// It reports whether the task was moved.
func (s *Store) Expedite(ctx context.Context, kind, subject, cause string, now time.Time) (bool, error) {
	if !kindName.MatchString(kind) || subject == "" || len(subject) > 200 || cause == "" || len(cause) > 200 ||
		strings.ContainsAny(subject+cause, "\n\r\t") {
		return false, ErrInvalidTask
	}
	moved := false
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM expedites WHERE at < ?", now.Add(-ExpediteRetention).UnixMilli()); err != nil {
			return err
		}
		var seen bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM expedites WHERE kind=? AND subject=? AND cause=?)", kind, subject, cause).
			Scan(&seen); err != nil || seen {
			return err
		}
		var id, due int64
		err := tx.QueryRowContext(ctx, "SELECT id,due_at FROM tasks WHERE kind=? AND subject=? AND state='queued'", kind, subject).Scan(&id, &due)
		if errors.Is(err, sql.ErrNoRows) {
			return nil // nothing queued (absent, running or closed): leave the cause unused
		}
		if err != nil {
			return err
		}
		if due > now.UnixMilli() {
			detail := "expedited: " + cause
			if _, err := tx.ExecContext(ctx, "UPDATE tasks SET due_at=?, detail=?, updated_at=? WHERE id=? AND state='queued'",
				now.UnixMilli(), detail, now.UnixMilli(), id); err != nil {
				return err
			}
			moved = true
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO expedites(kind,subject,cause,at) VALUES(?,?,?,?)", kind, subject, cause, now.UnixMilli())
		return err
	})
	return moved, err
}
