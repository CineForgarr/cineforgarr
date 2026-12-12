package acquire

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

type fake struct {
	submits, finds                      int
	receipts                            []Receipt
	submitFault, findFault, statusFault error
	after                               func()
}

func (b *fake) Submit(_ context.Context, s Submission) (Receipt, error) {
	b.submits++
	r := Receipt{Key: s.Key, ID: "r:" + s.Key}
	b.receipts = append(b.receipts, r)
	if b.after != nil {
		b.after()
	}
	return r, b.submitFault
}
func (b *fake) Find(context.Context, Submission) ([]Receipt, error) {
	b.finds++
	return b.receipts, b.findFault
}
func (b *fake) Status(context.Context, Receipt) (Progress, error) {
	return Progress{Ready: true, Asset: "asset-001"}, b.statusFault
}

type library struct {
	catalog, read, playback Evidence
	more                    bool
}

func (*library) Publish(context.Context, string) error { return nil }
func (*library) Notify(context.Context, string) error  { return nil }
func (l *library) Supports(k EvidenceKind) bool        { return k == Catalog || l.more }
func (l *library) Observe(_ context.Context, _ string, k EvidenceKind) (Evidence, error) {
	switch k {
	case Catalog:
		return l.catalog, nil
	case AssetRead:
		return l.read, nil
	default:
		return l.playback, nil
	}
}

type rig struct {
	path string
	t    *testing.T
	db   *Store
	s    *Service
	b    *fake
	l    *library
	now  time.Time
	p    Policy
}

var bg = context.Background()

func setup(t *testing.T, budget int) *rig {
	r := &rig{path: filepath.Join(t.TempDir(), "state.sqlite"), t: t, b: &fake{},
		l:   &library{catalog: Evidence{Kind: Catalog, Asset: "asset-001"}},
		now: time.Date(2026, 1, 12, 23, 59, 0, 0, time.UTC),
		p:   Policy{DailyLimit: budget, MaxChecks: 3, Delay: time.Second, CallTimeout: time.Second}}
	r.reopen()
	t.Cleanup(func() { _ = r.db.Close() })
	return r
}
func (r *rig) reopen() {
	r.t.Helper()
	if r.db != nil {
		if err := r.db.Close(); err != nil {
			r.t.Fatal(err)
		}
	}
	var err error
	r.db, err = Open(bg, r.path)
	if err != nil {
		r.t.Fatal(err)
	}
	r.s, err = NewService(r.db, r.b, r.l, r.p)
	if err != nil {
		r.t.Fatal(err)
	}
	r.s.now = func() time.Time { return r.now }
}
func (r *rig) add(movie string) Intent {
	r.t.Helper()
	j, _, err := r.db.Create(bg, movie, r.now)
	if err != nil {
		r.t.Fatal(err)
	}
	return j
}
func (r *rig) step(n int) {
	r.t.Helper()
	for range n {
		ok, err := r.s.Step(bg)
		if err != nil || !ok {
			r.t.Fatalf("step worked=%v err=%v", ok, err)
		}
	}
}
func (r *rig) idle() {
	r.t.Helper()
	if ok, err := r.s.Step(bg); ok || err != nil {
		r.t.Fatalf("expected idle, got %v %v", ok, err)
	}
}
func (r *rig) check(id int64, state State, reason Class) Intent {
	r.t.Helper()
	j, err := r.db.Get(bg, id)
	if err != nil || j.State != state || j.Failure != reason {
		r.t.Fatalf("want %s/%s, got %+v (%v)", state, reason, j, err)
	}
	return j
}

func TestConcurrentDuplicateIntentsAndSubmissions(t *testing.T) {
	r := setup(t, 3)
	var wg sync.WaitGroup
	request := func(movie string) {
		defer wg.Done()
		j, _, err := r.db.Create(bg, movie, r.now)
		if err != nil || j.ID != 1 {
			t.Errorf("create %v %v", j, err)
		}
	}
	for range 12 {
		wg.Add(2)
		go request("tmdb:00041")
		go request("tmdb:41")
	}
	wg.Wait()
	for range 12 {
		wg.Go(func() {
			if _, err := r.s.Step(bg); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	r.check(1, Indexed, "")
	r.idle()
	if r.b.submits != 1 {
		t.Fatalf("submits=%d", r.b.submits)
	}
	h, err := r.db.History(bg, 1)
	if err != nil || len(h) != 10 || h[0].State != Requested || h[3].State != Submitting || h[9].State != Indexed {
		t.Fatalf("unexpected history %+v (%v)", h, err)
	}
}

func TestInvalidAndStaleTransitionsAndClaimRollback(t *testing.T) {
	r := setup(t, 3)
	j := r.add("tmdb:19")
	if err := r.s.move(bg, j, Indexed, "", nil); !errors.Is(err, ErrTransition) {
		t.Fatal(err)
	}
	r.step(2)
	selected := r.check(j.ID, Selected, "")
	// A reservation failure must roll back the state and the event as well.
	if _, err := r.db.db.Exec(`CREATE TRIGGER fail_reservation BEFORE INSERT ON acquisition_attempts
		BEGIN SELECT RAISE(ABORT,'synthetic failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.Step(bg); err == nil {
		t.Fatal("expected claim failure")
	}
	r.check(j.ID, Selected, "")
	h, err := r.db.History(bg, j.ID)
	if err != nil || len(h) != 3 || r.b.submits != 0 {
		t.Fatalf("claim escaped rollback: %v %v", h, err)
	}
	if _, err := r.db.db.Exec("DROP TRIGGER fail_reservation"); err != nil {
		t.Fatal(err)
	}
	r.step(1)
	if _, granted, err := r.db.claim(bg, selected, r.now, 3); granted || !errors.Is(err, ErrTransition) {
		t.Fatal(granted, err)
	}
}

func TestInterruptedAfterReservationBeforeProviderCall(t *testing.T) {
	r := setup(t, 1)
	id := r.add("tmdb:70").ID
	r.step(2)
	selected := r.check(id, Selected, "")
	if _, granted, err := r.db.claim(bg, selected, r.now, 1); err != nil || !granted {
		t.Fatal(granted, err)
	}
	r.reopen()
	r.step(1)
	r.check(id, Uncertain, Unknown)
	for i := 0; i < r.p.MaxChecks; i++ {
		r.step(1)
		r.now = r.now.Add(time.Second)
	}
	r.check(id, Intervention, Missing)
	r.idle()
	if r.b.submits != 0 || r.b.finds != r.p.MaxChecks {
		t.Fatal(r.b)
	}
}

func TestInterruptedAfterProviderAcceptBeforeLocalCommit(t *testing.T) {
	r := setup(t, 3)
	r.add("tmdb:71")
	r.step(2)
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	r.b.after = cancel
	if _, err := r.s.Step(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected canceled persistence, got %v", err)
	}
	r.check(1, Submitting, "")
	r.reopen()
	r.step(2)
	r.check(1, Accepted, "")
	if r.b.submits != 1 || r.b.finds != 1 {
		t.Fatal(r.b)
	}
}

func TestLostResponseReconcilesWhilePausedAndWithoutDuplicate(t *testing.T) {
	r := setup(t, 3)
	r.b.submitFault = &Fault{Class: Unknown}
	r.add("tmdb:72")
	r.step(3)
	before := r.check(1, Uncertain, Unknown)
	r.add("tmdb:73")
	if err := r.s.Pause(bg, true); err != nil {
		t.Fatal(err)
	}
	r.reopen()
	r.step(3)
	ready := r.check(1, Ready, "")
	r.check(2, Requested, "")
	r.idle()
	if before.Key != ready.Key || r.b.submits != 1 {
		t.Fatal(ready, r.b)
	}
	if err := r.s.Pause(bg, false); err != nil {
		t.Fatal(err)
	}
	r.step(3)
	r.check(1, Indexed, "")
}

func TestAmbiguousReceiptNeverGuesses(t *testing.T) {
	r := setup(t, 3)
	r.b.submitFault = &Fault{Class: Unknown}
	r.add("tmdb:74")
	r.step(3)
	r.b.receipts = append(r.b.receipts, r.b.receipts[0])
	r.step(1)
	r.check(1, Intervention, Contract)
	r.idle()
	if r.b.submits != 1 {
		t.Fatal(r.b)
	}
}

func TestUncertainReservationConsumesDailyBudgetUntilRollover(t *testing.T) {
	r := setup(t, 1)
	r.b.submitFault = &Fault{Class: Unknown}
	r.b.findFault = &Fault{Class: Outage}
	r.add("tmdb:75")
	r.add("tmdb:76")
	r.step(7)
	r.check(1, Uncertain, Outage)
	r.check(2, Selected, Budget)
	r.reopen()
	r.idle()
	r.now = r.now.Add(time.Minute)
	r.step(2)
	r.check(2, Uncertain, Unknown)
	if r.b.submits != 2 {
		t.Fatal(r.b)
	}
}

func TestProviderFailuresAndRateLimits(t *testing.T) {
	for _, tc := range []struct {
		class      Class
		definitive bool
		want       State
	}{
		{Outage, false, Intervention}, {Auth, false, Intervention},
		{RateLimit, false, Intervention}, {Release, true, Failed}, {Release, false, Intervention},
	} {
		t.Run(string(tc.class)+"/"+string(tc.want), func(t *testing.T) {
			r := setup(t, 3)
			r.add("tmdb:801")
			r.step(4)
			f := &Fault{Class: tc.class, Definitive: tc.definitive}
			if tc.class == RateLimit {
				f.RetryAfter = time.Minute
			}
			r.b.statusFault = f
			r.step(1)
			if tc.want == Failed || tc.class == Auth {
				r.check(1, tc.want, tc.class)
			} else {
				j := r.check(1, Acquiring, tc.class)
				if j.Checks != 1 || j.Due != r.now.Add(max(r.p.Delay, f.RetryAfter)).UnixMilli() {
					t.Fatal(j)
				}
				r.reopen()
				r.idle()
				for range 2 {
					r.now = r.now.Add(max(r.p.Delay, f.RetryAfter))
					r.step(1)
				}
				r.check(1, Intervention, tc.class)
			}
			r.idle()
			if r.b.submits != 1 {
				t.Fatal(r.b)
			}
		})
	}
}

func TestFalsePositiveEvidence(t *testing.T) {
	r := setup(t, 3)
	r.l.more = true
	r.add("tmdb:901")
	r.step(7)
	r.l.catalog = Evidence{Kind: HTTP, Asset: "asset-001"}
	r.step(1)
	r.check(1, Notified, EvidencePending)
	r.now = r.now.Add(time.Second)
	r.l.catalog = Evidence{Kind: Catalog, Asset: "asset-001"}
	r.step(1)
	r.l.read = Evidence{Kind: Metadata, Asset: "asset-001", Bytes: 100}
	r.step(1)
	r.check(1, Indexed, EvidencePending)
	r.now = r.now.Add(time.Second)
	r.l.read = Evidence{Kind: AssetRead, Asset: "wrong-asset", Bytes: 100}
	r.step(1)
	r.check(1, Indexed, EvidencePending)
	r.now = r.now.Add(time.Second)
	r.l.read = Evidence{Kind: AssetRead, Asset: "asset-001", Bytes: 9}
	r.step(1)
	r.l.playback = Evidence{Kind: HTTP, Asset: "asset-001", DecodedMS: 1000}
	r.step(1)
	r.check(1, Accessible, EvidencePending)
	r.now = r.now.Add(DefaultPlaybackPoll) // playback checks are paced
	r.l.playback = Evidence{Kind: Decoded, Asset: "asset-001", DecodedMS: 0}
	r.step(1)
	r.check(1, Accessible, EvidencePending)
	h, err := r.db.History(bg, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range h {
		if e.State == Sampled {
			t.Fatal("reported playback without decoded progress")
		}
	}
}

func TestExclusiveStoreAndMissingJob(t *testing.T) {
	r := setup(t, 3)
	if s, err := Open(bg, r.path); err == nil {
		s.Close()
		t.Fatal("another process could open the same DB")
	}
	if _, err := r.db.Get(bg, 999); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
}

// Defect: a movie nobody had watched yet went from accessible to
// requires_intervention after a few polls for playback evidence. Waiting
// for playback is now paced and never escalates; real decoded progress
// still advances it, and nothing else is claimed meanwhile.
func TestUnwatchedMovieWaitsForPlaybackWithoutIntervention(t *testing.T) {
	r := setup(t, 3)
	r.p.PlaybackPoll = 10 * time.Second
	r.reopen()
	r.l.more = true
	r.add("tmdb:901")
	r.step(7)
	r.l.read = Evidence{Kind: AssetRead, Asset: "asset-001", Bytes: 9}
	r.step(2)
	r.check(1, Accessible, "")
	for range 20 {
		r.now = r.now.Add(r.p.PlaybackPoll)
		r.step(1)
		if j := r.check(1, Accessible, EvidencePending); j.Checks != 0 {
			t.Fatalf("waiting for playback spent the check budget: %+v", j)
		}
	}
	// Paced: nothing is due before the poll interval elapses.
	r.now = r.now.Add(r.p.PlaybackPoll / 2)
	r.idle()
	r.now = r.now.Add(r.p.PlaybackPoll)
	r.l.playback = Evidence{Kind: Decoded, Asset: "asset-001", DecodedMS: 1000}
	r.step(1)
	r.check(1, Sampled, "")
}
