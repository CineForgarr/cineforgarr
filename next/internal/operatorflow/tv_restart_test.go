package operatorflow

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/indexers"
	"github.com/cineforgarr/cineforgarr/next/internal/release"
	"github.com/cineforgarr/cineforgarr/next/internal/television"
)

// uncertainBackend loses every submission response: the write may or may
// not have happened, and InfiniDysk never shows a matching job.
type uncertainBackend struct {
	submits, finds int
	keys           map[string]int
}

func (b *uncertainBackend) Submit(_ context.Context, s acquire.Submission) (acquire.Receipt, error) {
	b.submits++
	if b.keys == nil {
		b.keys = map[string]int{}
	}
	b.keys[s.Key]++
	return acquire.Receipt{}, &acquire.Fault{Class: acquire.Unknown}
}

func (b *uncertainBackend) Find(context.Context, acquire.Submission) ([]acquire.Receipt, error) {
	b.finds++
	return nil, nil
}

func (b *uncertainBackend) Status(context.Context, acquire.Receipt) (acquire.Progress, error) {
	return acquire.Progress{}, &acquire.Fault{Class: acquire.Outage}
}

type workRow struct {
	State, Failure string
	Retries        int
	Due            int64
}

// readWork reads one operator TV work row from the test's own database,
// read-only, so assertions do not depend on queue order.
func readWork(t *testing.T, dir string, batch int64) workRow {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "app.sqlite")+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var w workRow
	if err := db.QueryRow(`SELECT state,failure,retries,due FROM operator_tv_work WHERE batch=?`, batch).
		Scan(&w.State, &w.Failure, &w.Retries, &w.Due); err != nil {
		t.Fatal(err)
	}
	return w
}

// tvRestartRig is the prefetch fixture with a second reserved batch, a
// scripted backend and a way to restart the flow on the same data.
type tvRestartRig struct {
	t       *testing.T
	dir     string
	store   *acquire.Store
	flow    *Flow
	backend acquire.Backend
	policy  acquire.Policy
}

func newTVRestartRig(t *testing.T, backend acquire.Backend, policy acquire.Policy) (*tvRestartRig, int64, int64) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	f, store, _, first, _ := prefetchFlowIn(t, dir, nil)
	r := &tvRestartRig{t: t, dir: dir, store: store, flow: f, backend: backend, policy: policy}
	now := time.Now()
	if err := store.ObserveEpisodeAvailability(ctx, 7501, television.Absent, now); err != nil {
		t.Fatal(err)
	}
	ref, err := fixtureRefs{}.Ref(ctx, "t", prefetchSeries, 1, "synthetic-first")
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.ReserveOperatorTV(ctx, prefetchSeries, 1, []int64{7501}, ref,
		release.Candidate{ID: "synthetic-first", Title: "Fixture.Series.S01E01.1080p.WEB-DL-GRP"}, now)
	if err != nil {
		t.Fatal(err)
	}
	r.wire()
	return r, first, second
}

func (r *tvRestartRig) wire() {
	r.t.Helper()
	svc, err := acquire.NewServiceWithSearcher(r.store, r.backend, r.flow.library, movieSelector{r.flow}, r.policy)
	if err != nil {
		r.t.Fatal(err)
	}
	r.flow.service = svc
}

// restart closes the flow and store as a process exit would and reopens
// both on the same data directory.
func (r *tvRestartRig) restart() {
	r.t.Helper()
	ctx := context.Background()
	r.flow.Close()
	if err := r.store.Close(); err != nil {
		r.t.Fatal(err)
	}
	store, err := acquire.Open(ctx, filepath.Join(r.dir, "app.sqlite"))
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { store.Close() })
	f, err := Open(ctx, r.dir, store, indexers.Fixtures{}, false)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(f.Close)
	r.store, r.flow = store, f
	r.wire()
}

func (r *tvRestartRig) step() {
	r.t.Helper()
	if err := r.flow.StepTV(context.Background(), true); err != nil {
		r.t.Fatal(err)
	}
}

// rewind lets a pacing delay pass without touching the attempt count.
func (r *tvRestartRig) rewind(batch int64) {
	r.t.Helper()
	w := readWork(r.t, r.dir, batch)
	if err := r.store.SetOperatorTVProgress(context.Background(), acquire.OperatorTVWork{Batch: batch}, "pending", w.Retries,
		time.Now().Add(-time.Second), w.Failure); err != nil {
		r.t.Fatal(err)
	}
}

func nextUTCDay(now time.Time) int64 {
	y, m, d := now.UTC().Date()
	return time.Date(y, m, d+1, 0, 0, 0, 0, time.UTC).UnixMilli()
}

// Two TV batches under pause, resume, an uncertain write, the daily budget
// and a process restart: waiting never spends attempts, a waiting batch
// never blocks the other, the budget deferral resumes at the next UTC day,
// and the uncertain write is reconciled, never resent, across the restart.
func TestOperatorTVFairnessAcrossPauseBudgetAndRestart(t *testing.T) {
	ctx := context.Background()
	backend := &uncertainBackend{}
	r, first, second := newTVRestartRig(t, backend, acquire.Policy{DailyLimit: 1, MaxChecks: 8, Delay: time.Hour, CallTimeout: time.Second})

	// Paused: both batches wait in turn, unpenalised.
	if err := r.store.Pause(ctx, true); err != nil {
		t.Fatal(err)
	}
	r.step()
	r.step()
	for _, b := range []int64{first, second} {
		if w := readWork(t, r.dir, b); w.State != "pending" || w.Retries != 0 || w.Failure != "submit:paused" || w.Due <= time.Now().UnixMilli() {
			t.Fatalf("paused batch %d: %+v", b, w)
		}
	}
	if backend.submits != 0 {
		t.Fatalf("submitted while paused: %d", backend.submits)
	}

	// Resumed: the first batch uses the only daily reservation and its
	// response is lost; it reconciles once and then steps aside.
	if err := r.store.Pause(ctx, false); err != nil {
		t.Fatal(err)
	}
	r.rewind(first)
	r.rewind(second)
	r.step() // first: submit, uncertain
	r.step() // first: reconcile, nothing found, next check in an hour
	r.step() // first: not due, steps aside
	if backend.submits != 1 || backend.finds != 1 {
		t.Fatalf("submits=%d finds=%d", backend.submits, backend.finds)
	}
	if w := readWork(t, r.dir, first); w.Retries != 0 || w.Due <= time.Now().UnixMilli() {
		t.Fatalf("waiting batch: %+v", w)
	}
	// The second batch now runs and finds the budget used: it waits for the
	// next UTC day without spending an attempt.
	r.step()
	now := time.Now()
	w := readWork(t, r.dir, second)
	if w.State != "pending" || w.Retries != 0 || w.Failure != "submit:"+string(acquire.Budget) || w.Due != nextUTCDay(now) {
		t.Fatalf("over-budget batch: %+v (next day %d)", w, nextUTCDay(now))
	}

	// Restart: the durable waits survive and nothing is resent.
	before := []workRow{readWork(t, r.dir, first), readWork(t, r.dir, second)}
	r.restart()
	r.step()
	if backend.submits != 1 || backend.finds != 1 {
		t.Fatalf("restart touched waiting work: submits=%d finds=%d", backend.submits, backend.finds)
	}
	if after := []workRow{readWork(t, r.dir, first), readWork(t, r.dir, second)}; after[0] != before[0] || after[1] != before[1] {
		t.Fatalf("restart changed waiting work: %+v -> %+v", before, after)
	}
	sub, err := r.store.TVSubmission(ctx, first)
	if err != nil || sub.State != acquire.Uncertain || sub.Checks != 1 {
		t.Fatalf("uncertain submission after restart: %+v %v", sub, err)
	}
}

// An uncertain TV write is reconciled until its bounded checks end in
// intervention, across a restart, and is never submitted a second time.
func TestOperatorTVUncertainWriteIsNeverResent(t *testing.T) {
	ctx := context.Background()
	backend := &uncertainBackend{}
	policy := acquire.Policy{DailyLimit: 30, MaxChecks: 3, Delay: time.Millisecond, CallTimeout: time.Second}
	r, first, _ := newTVRestartRig(t, backend, policy)
	r.step()
	original, err := r.store.TVSubmission(ctx, first)
	if err != nil || original.State != acquire.Uncertain {
		t.Fatalf("lost write not recorded as uncertain: %+v %v", original, err)
	}
	r.restart()
	for i := 0; i < 20; i++ {
		sub, err := r.store.TVSubmission(ctx, first)
		if err != nil {
			t.Fatal(err)
		}
		if sub.State == acquire.Intervention {
			break
		}
		time.Sleep(3 * time.Millisecond)
		r.step()
	}
	sub, err := r.store.TVSubmission(ctx, first)
	if err != nil || sub.State != acquire.Intervention {
		t.Fatalf("uncertain write did not reach intervention: %+v %v", sub, err)
	}
	if backend.submits != 1 || backend.finds != policy.MaxChecks {
		t.Fatalf("submits=%d finds=%d", backend.submits, backend.finds)
	}
	// Later steps close the work and may submit the other batch; the
	// uncertain write itself is never sent again under any key.
	for range 3 {
		time.Sleep(3 * time.Millisecond)
		r.step()
	}
	if w := readWork(t, r.dir, first); w.State != "intervention" {
		t.Fatalf("work: %+v", w)
	}
	after, err := r.store.TVSubmission(ctx, first)
	if err != nil || after.Key != original.Key || after.State != acquire.Intervention {
		t.Fatalf("submission replaced: %+v -> %+v %v", original, after, err)
	}
	for key, n := range backend.keys {
		if n != 1 {
			t.Fatalf("submission key %s sent %d times", key, n)
		}
	}
	if backend.keys[original.Key] != 1 || backend.submits > 2 {
		t.Fatalf("uncertain write was resent: keys=%v submits=%d", backend.keys, backend.submits)
	}
}
