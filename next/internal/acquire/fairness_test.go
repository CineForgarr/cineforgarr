package acquire

import (
	"context"
	"testing"
	"time"
)

// flakyFirst fails status reads for the first accepted receipt only.
type flakyFirst struct {
	*fake
	failing string
}

func (b *flakyFirst) Submit(ctx context.Context, s Submission) (Receipt, error) {
	r, err := b.fake.Submit(ctx, s)
	if b.failing == "" {
		b.failing = r.ID
	}
	return r, err
}

func (b *flakyFirst) Status(ctx context.Context, r Receipt) (Progress, error) {
	if r.ID == b.failing {
		return Progress{}, &Fault{Class: Outage}
	}
	return b.fake.Status(ctx, r)
}

// The worker takes one job per step in (due, id) order. A job whose provider
// keeps failing must step aside after each retry, so it can never starve
// other jobs, and other jobs' progress must not spend its bounded check
// budget.
func TestRetryingJobDoesNotStarveOthers(t *testing.T) {
	r := setup(t, 5)
	backend := &flakyFirst{fake: r.b}
	var err error
	r.s, err = NewService(r.db, backend, r.l, r.p)
	if err != nil {
		t.Fatal(err)
	}
	r.s.now = func() time.Time { return r.now }

	a := r.add("tmdb:501")
	b := r.add("tmdb:502")
	// Ties on due go to the lower id: a runs to its first failed status read.
	r.step(5)
	r.check(a.ID, Acquiring, Outage)
	r.check(b.ID, Requested, "")

	// When both are due, the one that has waited longer goes first even
	// though the retrying job has the lower id.
	r.now = r.now.Add(r.p.Delay)
	r.step(1)
	r.check(b.ID, Admitted, "")
	r.check(a.ID, Acquiring, Outage)
	// Now tied on due again: a takes its second check.
	r.step(1)
	if got := r.check(a.ID, Acquiring, Outage); got.Checks != 2 {
		t.Fatalf("checks=%d", got.Checks)
	}

	// With the clock frozen, a is not due again, so b runs to completion
	// of its catalog evidence and the worker then goes idle.
	steps := 0
	for {
		ok, err := r.s.Step(bg)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			break
		}
		if steps++; steps > 20 {
			t.Fatal("worker never went idle")
		}
	}
	r.check(b.ID, Indexed, "")
	if got := r.check(a.ID, Acquiring, Outage); got.Checks != 2 {
		t.Fatalf("other jobs' progress spent the retrying job's checks: %d", got.Checks)
	}

	// Once due, a ends in intervention after its own bounded checks, not
	// earlier and not never.
	r.now = r.now.Add(r.p.Delay)
	r.step(1)
	r.check(a.ID, Intervention, Outage)
	r.idle()
}
