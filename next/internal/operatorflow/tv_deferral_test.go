package operatorflow

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
)

// limitedBackend answers every submission with a long InfiniDysk rate limit,
// so the submission becomes uncertain and is not due again for an hour.
type limitedBackend struct{ submits, finds int }

func (b *limitedBackend) Submit(context.Context, acquire.Submission) (acquire.Receipt, error) {
	b.submits++
	return acquire.Receipt{}, &acquire.Fault{Class: acquire.RateLimit, RetryAfter: time.Hour}
}

func (b *limitedBackend) Find(context.Context, acquire.Submission) ([]acquire.Receipt, error) {
	b.finds++
	return nil, nil
}

func (b *limitedBackend) Status(context.Context, acquire.Receipt) (acquire.Progress, error) {
	return acquire.Progress{}, &acquire.Fault{Class: acquire.Outage}
}

func pendingWork(t *testing.T, store *acquire.Store, at time.Time) (acquire.OperatorTVWork, bool) {
	t.Helper()
	w, err := store.NextOperatorTV(context.Background(), at, true)
	if errors.Is(err, sql.ErrNoRows) {
		return w, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return w, true
}

// A batch whose uncertain submission is not due for reconciliation must step
// aside: the worker takes one TV batch per tick in due order, so leaving its
// own due in the past would hand it every tick and starve every other batch
// until the submission's Retry-After passed. Waiting is not an attempt.
func TestStepTVStepsAsideWhileSubmissionIsNotDue(t *testing.T) {
	ctx := context.Background()
	f, store, _, batch, _ := prefetchFlow(t, nil)
	backend := &limitedBackend{}
	svc, err := acquire.NewServiceWithSearcher(store, backend, f.library, movieSelector{f}, f.policy)
	if err != nil {
		t.Fatal(err)
	}
	f.service = svc

	if err := f.StepTV(ctx, true); err != nil {
		t.Fatal(err)
	}
	sub, err := store.TVSubmission(ctx, batch)
	if err != nil || sub.State != acquire.Uncertain || backend.submits != 1 {
		t.Fatalf("submission %+v %v submits=%d", sub, err, backend.submits)
	}
	if err := f.StepTV(ctx, true); err != nil {
		t.Fatal(err)
	}
	if backend.submits != 1 || backend.finds != 0 {
		t.Fatalf("not-due submission was touched: submits=%d finds=%d", backend.submits, backend.finds)
	}
	if w, ok := pendingWork(t, store, time.Now()); ok {
		t.Fatalf("batch %d still heads the queue while its submission waits", w.Batch)
	}
	w, ok := pendingWork(t, store, time.UnixMilli(sub.Due))
	if !ok || w.Batch != batch || w.Retries != 0 {
		t.Fatalf("batch must be pending again when its submission is due, without spent attempts: %+v %v", w, ok)
	}
}

// A submission the store defers (paused acquisitions, daily budget, an
// existing reservation) never reached the provider. It must not count as a
// failed attempt, or a batch would reach intervention merely by waiting for
// tomorrow's budget.
func TestStepTVDeferredSubmissionIsNotAFailedAttempt(t *testing.T) {
	ctx := context.Background()
	f, store, _, batch, _ := prefetchFlow(t, nil)
	if err := store.Pause(ctx, true); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if err := f.StepTV(ctx, true); err != nil {
			t.Fatal(err)
		}
		w, ok := pendingWork(t, store, time.Now().Add(time.Hour))
		if !ok || w.Batch != batch || w.Retries != 0 {
			t.Fatalf("deferred submission spent an attempt: %+v %v", w, ok)
		}
		if _, ok := pendingWork(t, store, time.Now()); ok {
			t.Fatal("deferred batch was not paced")
		}
		// Let the pacing delay pass without touching the attempt count.
		if err := store.SetOperatorTVProgress(ctx, w, "pending", w.Retries, time.Now().Add(-time.Second), "fixture:rewind"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.TVSubmission(ctx, batch); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("a paused submission was recorded: %v", err)
	}
}
