package acquire

import (
	"context"
	"errors"
	"testing"
	"time"
)

type failingPublish struct {
	*library
	fail error
}

func (l *failingPublish) Publish(context.Context, string) error { return l.fail }

// A publication defect after backend_ready must be resumable once fixed,
// without a second submission or a new receipt.
func TestResumeAfterPublishDefectKeepsReceiptAndNeverResubmits(t *testing.T) {
	r := setup(t, 3)
	lib := &failingPublish{library: r.l, fail: &Fault{Class: Contract}}
	var err error
	if r.s, err = NewService(r.db, r.b, lib, r.p); err != nil {
		t.Fatal(err)
	}
	r.s.now = func() time.Time { return r.now }
	r.add("tmdb:45745")
	r.step(6)
	before := r.check(1, Intervention, Contract)
	if before.Receipt == "" || before.Asset == "" || r.b.submits != 1 {
		t.Fatalf("setup %+v submits=%d", before, r.b.submits)
	}
	r.idle()

	lib.fail = nil
	st, err := r.db.ResumeIntervention(bg, 1, r.now)
	if err != nil || st != Ready {
		t.Fatalf("resume %v %v", st, err)
	}
	after := r.check(1, Ready, "")
	if after.Receipt != before.Receipt || after.Key != before.Key || after.Asset != before.Asset {
		t.Fatalf("identity changed %+v -> %+v", before, after)
	}
	h, _ := r.db.History(bg, 1)
	if last := h[len(h)-1]; last.State != Ready || last.Reason != Resumed {
		t.Fatalf("audit %+v", last)
	}
	r.step(3)
	r.check(1, Indexed, "")
	if r.b.submits != 1 {
		t.Fatalf("resume resubmitted: %d", r.b.submits)
	}
	if _, err := r.db.ResumeIntervention(bg, 1, r.now); !errors.Is(err, ErrResumeUnsafe) {
		t.Fatalf("resume of non-intervention job: %v", err)
	}
}

// Interventions before a receipt exists need reconciliation, never a resume.
func TestResumeRefusesPreReceiptIntervention(t *testing.T) {
	r := setup(t, 3)
	r.b.submitFault = &Fault{Class: Unknown}
	r.add("tmdb:74")
	r.step(3)
	r.b.receipts = append(r.b.receipts, r.b.receipts[0])
	r.step(1)
	r.check(1, Intervention, Contract)
	if _, err := r.db.ResumeIntervention(bg, 1, r.now); !errors.Is(err, ErrResumeUnsafe) {
		t.Fatalf("pre-receipt resume: %v", err)
	}
	r.check(1, Intervention, Contract)
}
