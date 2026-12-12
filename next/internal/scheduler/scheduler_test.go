package scheduler

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 3, 2, 12, 0, 0, 0, time.UTC) // a Monday

func open(t *testing.T, mutate func(*Policy)) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "scheduler.sqlite")
	s, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if mutate != nil {
		p := DefaultPolicy()
		mutate(&p)
		if err := s.SetPolicy(context.Background(), p); err != nil {
			t.Fatal(err)
		}
	}
	return s, path
}

func add(t *testing.T, s *Store, kind, subject, library string, priority int, now time.Time) int64 {
	t.Helper()
	id, _, err := s.Enqueue(context.Background(), Task{Kind: kind, Subject: subject, Library: library, Origin: "manual", Priority: priority}, now)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func subjects(ls []Lease) []string {
	var out []string
	for _, l := range ls {
		out = append(out, l.Task.Subject)
	}
	return out
}

func finishAll(t *testing.T, s *Store, ls []Lease, now time.Time) {
	t.Helper()
	for _, l := range ls {
		if err := s.Complete(context.Background(), l, Outcome{Result: Succeeded}, now); err != nil {
			t.Fatal(err)
		}
	}
}

func reasonFor(t *testing.T, s *Store, cond Conditions, now time.Time, subject string) Explanation {
	t.Helper()
	ex, err := s.Explain(context.Background(), cond, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ex {
		if e.Subject == subject {
			return e
		}
	}
	t.Fatalf("no explanation for %s", subject)
	return Explanation{}
}

func TestPriorityAgingAndFairness(t *testing.T) {
	ctx := context.Background()
	s, _ := open(t, func(p *Policy) {
		p.MaxConcurrent = 1
		p.AgingStep = time.Hour
		p.AgingCap = 30
	})
	add(t, s, KindMovieSearch, "old-low", "a", 40, t0)
	add(t, s, KindMovieSearch, "new-high", "a", 50, t0.Add(5*time.Hour))
	// At t0+5h old-low has aged to 45 < 50.
	ls, _ := s.Lease(ctx, Conditions{}, t0.Add(5*time.Hour))
	if got := subjects(ls); !slices.Equal(got, []string{"new-high"}) {
		t.Fatalf("before aging: %v", got)
	}
	finishAll(t, s, ls, t0.Add(5*time.Hour))
	add(t, s, KindMovieSearch, "newer-high", "a", 50, t0.Add(11*time.Hour))
	// At t0+11h old-low is 40+11 = 51 > 50.
	ls, _ = s.Lease(ctx, Conditions{}, t0.Add(11*time.Hour))
	if got := subjects(ls); !slices.Equal(got, []string{"old-low"}) {
		t.Fatalf("aging did not promote waiting work: %v", got)
	}
	e := reasonFor(t, s, Conditions{}, t0.Add(11*time.Hour), "newer-high")
	if e.Eligible || e.Reason != "concurrency_global" {
		t.Fatalf("explanation: %+v", e)
	}
	finishAll(t, s, ls, t0.Add(11*time.Hour))

	// Fairness: equal priority work alternates between libraries.
	f, _ := open(t, func(p *Policy) { p.MaxConcurrent = 4; p.KindConcurrent = nil })
	for i := range 3 {
		add(t, f, KindMovieSearch, fmt.Sprintf("a%d", i), "a", 50, t0)
		add(t, f, KindMovieSearch, fmt.Sprintf("b%d", i), "b", 50, t0.Add(time.Minute))
	}
	ls, _ = f.Lease(ctx, Conditions{}, t0.Add(time.Hour))
	if got := subjects(ls); !slices.Equal(got, []string{"a0", "b0", "a1", "b1"}) {
		t.Fatalf("fairness order: %v", got)
	}
}

func TestConcurrencyBudgetsAndWindows(t *testing.T) {
	ctx := context.Background()
	s, _ := open(t, func(p *Policy) {
		p.MaxConcurrent = 3
		p.KindConcurrent = map[string]int{KindMovieSearch: 1}
		p.Budgets = []Budget{{Scope: ScopeLibrary, Key: "films", Window: time.Hour, Limit: 2}}
		p.Windows = []Window{{Kinds: []string{KindEpisodeSearch}, Start: 22 * 60, End: 2 * 60, Days: []time.Weekday{time.Monday}}}
	})
	add(t, s, KindMovieSearch, "m1", "films", 50, t0)
	add(t, s, KindMovieSearch, "m2", "films", 50, t0)
	add(t, s, KindMovieSearch, "m3", "films", 50, t0)
	add(t, s, KindEpisodeSearch, "tv1", "tv", 90, t0)

	ls, _ := s.Lease(ctx, Conditions{}, t0)
	if got := subjects(ls); !slices.Equal(got, []string{"m1"}) {
		t.Fatalf("kind concurrency: %v", got)
	}
	if e := reasonFor(t, s, Conditions{}, t0, "m2"); e.Reason != "concurrency_kind" {
		t.Fatalf("m2: %+v", e)
	}
	e := reasonFor(t, s, Conditions{}, t0, "tv1")
	if e.Reason != "outside_window" || !e.NotBefore.Equal(time.Date(2026, 3, 2, 22, 0, 0, 0, time.UTC)) {
		t.Fatalf("window: %+v", e)
	}
	finishAll(t, s, ls, t0)
	ls, _ = s.Lease(ctx, Conditions{}, t0.Add(10*time.Minute))
	finishAll(t, s, ls, t0.Add(10*time.Minute))
	if e := reasonFor(t, s, Conditions{}, t0.Add(20*time.Minute), "m3"); e.Reason != "budget_exhausted library:films" {
		t.Fatalf("budget: %+v", e)
	}
	// Sliding window: the first dispatch ages out after an hour.
	ls, _ = s.Lease(ctx, Conditions{}, t0.Add(61*time.Minute))
	if got := subjects(ls); !slices.Equal(got, []string{"m3"}) {
		t.Fatalf("budget did not slide: %v", got)
	}
	// The wrapping window covers Monday 22:00 to Tuesday 02:00 only.
	if ls, _ := s.Lease(ctx, Conditions{}, time.Date(2026, 3, 3, 1, 0, 0, 0, time.UTC)); !slices.Contains(subjects(ls), "tv1") {
		t.Fatalf("wrapped window (Tuesday 01:00 belongs to Monday) not honoured: %v", subjects(ls))
	}
}

func TestDurablePausePressureAndPlayback(t *testing.T) {
	ctx := context.Background()
	s, path := open(t, func(p *Policy) { p.MaxConcurrent = 4; p.KindConcurrent = nil })
	add(t, s, KindMovieSearch, "low", "", 40, t0)
	add(t, s, KindMovieSearch, "high", "", 70, t0)
	add(t, s, KindImportPoll, "poll", "", 10, t0)
	add(t, s, KindAvailability, "check", "", 10, t0)
	if err := s.Pause(ctx, "global", "maintenance", t0); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if ls, _ := s.Lease(ctx, Conditions{}, t0); len(ls) != 0 {
		t.Fatalf("pause lost on restart: %v", subjects(ls))
	}
	if e := reasonFor(t, s, Conditions{}, t0, "high"); e.Reason != "paused: maintenance" {
		t.Fatalf("pause reason: %+v", e)
	}
	if err := s.Resume(ctx, "global"); err != nil {
		t.Fatal(err)
	}
	// Critical pressure: essential kinds only, one at a time.
	ls, _ := s.Lease(ctx, Conditions{Pressure: PressureCritical}, t0)
	if len(ls) != 1 || (ls[0].Task.Kind != KindImportPoll && ls[0].Task.Kind != KindAvailability) {
		t.Fatalf("critical pressure: %v", subjects(ls))
	}
	finishAll(t, s, ls, t0)
	// Playback: low-priority background work yields; high and essential run.
	ls, _ = s.Lease(ctx, Conditions{Playback: true}, t0)
	got := subjects(ls)
	slices.Sort(got)
	if len(got) != 2 || slices.Contains(got, "low") {
		t.Fatalf("playback: %v", got)
	}
	if e := reasonFor(t, s, Conditions{Playback: true}, t0, "low"); e.Reason != "pressure_elevated_low_priority" {
		t.Fatalf("playback reason: %+v", e)
	}
	finishAll(t, s, ls, t0)
	if ls, _ := s.Lease(ctx, Conditions{}, t0); !slices.Equal(subjects(ls), []string{"low"}) {
		t.Fatalf("recovery after playback: %v", subjects(ls))
	}
}

func TestRetryBackoffDeferralAndFailure(t *testing.T) {
	ctx := context.Background()
	s, _ := open(t, func(p *Policy) {
		p.BaseBackoff = 10 * time.Minute
		p.MaxBackoff = time.Hour
		p.MaxAttempts = 4
	})
	id := add(t, s, KindMovieSearch, "flaky", "", 50, t0)
	now := t0
	var waits []time.Duration
	for i := range 4 {
		ls, _ := s.Lease(ctx, Conditions{}, now)
		if len(ls) != 1 {
			t.Fatalf("attempt %d not dispatched", i+1)
		}
		if err := s.Complete(ctx, ls[0], Outcome{Result: Retry, Detail: "indexer outage"}, now); err != nil {
			t.Fatal(err)
		}
		task, _ := s.Task(ctx, id)
		if task.State == Failed {
			break
		}
		wait := time.UnixMilli(task.DueAt).Sub(now)
		waits = append(waits, wait)
		if e := reasonFor(t, s, Conditions{}, now, "flaky"); e.Reason != "retry_backoff" {
			t.Fatalf("backoff reason: %+v", e)
		}
		now = time.UnixMilli(task.DueAt)
	}
	if !slices.Equal(waits, []time.Duration{10 * time.Minute, 20 * time.Minute, 40 * time.Minute}) {
		t.Fatalf("backoff sequence: %v", waits)
	}
	if task, _ := s.Task(ctx, id); task.State != Failed || !strings.Contains(task.Detail, "gave up after 4") {
		t.Fatalf("final: %+v", task)
	}
	// A failed subject is not immediately re-queued by a later sync.
	nid, created, _ := s.Enqueue(ctx, Task{Kind: KindMovieSearch, Subject: "flaky", Origin: "backlog", Priority: 50}, now)
	if task, _ := s.Task(ctx, nid); !created || time.UnixMilli(task.DueAt).Sub(now) != time.Hour {
		t.Fatalf("failed subject re-queued immediately: %+v", task)
	}

	// Deferral does not consume attempts.
	did := add(t, s, KindEpisodeSearch, "cooling", "", 50, t0)
	ls, _ := s.Lease(ctx, Conditions{}, now)
	for _, l := range ls {
		if l.Task.ID == did {
			if err := s.Complete(ctx, l, Outcome{Result: Deferred, Until: now.Add(15 * time.Minute), Detail: "indexers cooling"}, now); err != nil {
				t.Fatal(err)
			}
		}
	}
	if task, _ := s.Task(ctx, did); task.Attempts != 0 || task.State != Queued || task.LastOutcome != "deferred" {
		t.Fatalf("deferral: %+v", task)
	}
}

func TestLeaseExpiryNeverReplaysExternalWrites(t *testing.T) {
	ctx := context.Background()
	s, path := open(t, nil)
	readOnly, _, _ := s.Enqueue(ctx, Task{Kind: KindAvailability, Subject: "episode:1", Origin: "system", Priority: 50}, t0)
	write, _, _ := s.Enqueue(ctx, Task{Kind: "submit_release", Subject: "movie:603", Origin: "system", Priority: 50, ExternalWrite: true}, t0)
	ls, err := s.Lease(ctx, Conditions{}, t0)
	if err != nil || len(ls) != 2 {
		t.Fatalf("lease: %v %v", subjects(ls), err)
	}
	// Simulated crash: the process stops without completing.
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	pol, _ := s.Policy(ctx)
	later := t0.Add(pol.LeaseTTL + time.Second)
	ls2, _ := s.Lease(ctx, Conditions{}, later)
	if got := subjects(ls2); !slices.Equal(got, []string{"episode:1"}) {
		t.Fatalf("recovered leases: %v", got)
	}
	if err := s.Complete(ctx, ls[0], Outcome{Result: Succeeded}, later); !errors.Is(err, ErrStaleLease) {
		t.Fatalf("stale lease accepted: %v", err)
	}
	if task, _ := s.Task(ctx, write); task.State != Intervention {
		t.Fatalf("external write replayed or lost: %+v", task)
	}
	if _, _, err := s.Enqueue(ctx, Task{Kind: "submit_release", Subject: "movie:603", Origin: "backlog", Priority: 90}, later); !errors.Is(err, ErrIntervention) {
		t.Fatalf("intervention bypassed: %v", err)
	}
	if err := s.ResolveIntervention(ctx, write, "operator confirmed no submission", later); err != nil {
		t.Fatal(err)
	}
	if _, created, err := s.Enqueue(ctx, Task{Kind: "submit_release", Subject: "movie:603", Origin: "backlog", Priority: 90}, later); err != nil || !created {
		t.Fatalf("after resolution: %v", err)
	}
	if task, _ := s.Task(ctx, readOnly); task.Attempts != 2 {
		t.Fatalf("read-only task attempts: %+v", task)
	}
}

func TestSyncMergesAndObsoletes(t *testing.T) {
	ctx := context.Background()
	s, _ := open(t, nil)
	kinds := []string{KindMovieSearch}
	task := func(subject string, p int) Task {
		return Task{Kind: KindMovieSearch, Subject: subject, Origin: "backlog", Priority: p}
	}
	rep, err := s.Sync(ctx, "backlog", kinds, []Task{task("movie:1", 40), task("movie:2", 40)}, t0)
	if err != nil || rep.Added != 2 {
		t.Fatalf("first sync: %+v %v", rep, err)
	}
	manual := add(t, s, KindMovieSearch, "movie:9", "", 50, t0)
	rep, _ = s.Sync(ctx, "backlog", kinds, []Task{task("movie:1", 70)}, t0.Add(time.Hour))
	if rep.Kept != 1 || rep.Obsoleted != 1 {
		t.Fatalf("second sync: %+v", rep)
	}
	ex, _ := s.Explain(ctx, Conditions{}, t0.Add(time.Hour))
	var m1 Explanation
	for _, e := range ex {
		if e.Subject == "movie:1" {
			m1 = e
		}
	}
	// Priority raised to 70, aging preserved from t0 (not reset by merge).
	if m1.EffectivePriority != 70 {
		t.Fatalf("merge: %+v", m1)
	}
	if task, _ := s.Task(ctx, manual); task.State != Queued {
		t.Fatalf("sync touched another origin: %+v", task)
	}
	if _, err := s.Sync(ctx, "backlog", kinds, []Task{{Kind: KindDiscovery, Subject: "x", Origin: "backlog", Priority: 1}}, t0); err == nil {
		t.Fatal("out-of-scope sync accepted")
	}
}

// Two stores fed the same inputs must make identical decisions over a
// simulated three-day run with windows, budgets, retries and pressure.
func TestDeterministicSimulatedRun(t *testing.T) {
	run := func() []string {
		ctx := context.Background()
		s, _ := open(t, func(p *Policy) {
			p.MaxConcurrent = 2
			p.KindConcurrent = map[string]int{KindEpisodeSearch: 1}
			p.Budgets = []Budget{{Scope: ScopeGlobal, Window: 6 * time.Hour, Limit: 5}}
			p.Windows = []Window{{Kinds: []string{KindMovieSearch}, Start: 1 * 60, End: 6 * 60}}
			p.BaseBackoff = 30 * time.Minute
		})
		for i := range 12 {
			kind := KindMovieSearch
			if i%3 == 0 {
				kind = KindEpisodeSearch
			}
			add(t, s, kind, fmt.Sprintf("s%02d", i), []string{"a", "b"}[i%2], 30+i*3, t0.Add(time.Duration(i)*time.Minute))
		}
		var log []string
		for step := range 72 * 4 {
			now := t0.Add(time.Duration(step) * 15 * time.Minute)
			cond := Conditions{Playback: step%17 == 0}
			rep, err := s.RunOnce(ctx, cond, now, map[string]Handler{
				KindMovieSearch: func(_ context.Context, task Task) Outcome {
					if task.Attempts < 2 && strings.HasSuffix(task.Subject, "1") {
						return Outcome{Result: Retry}
					}
					return Outcome{Result: Succeeded}
				},
				KindEpisodeSearch: func(context.Context, Task) Outcome { return Outcome{Result: Succeeded} },
			})
			if err != nil {
				t.Fatal(err)
			}
			if rep.Dispatched > 0 {
				log = append(log, fmt.Sprintf("%s:%v", now.Format("02T15:04"), rep.Results))
			}
		}
		done, _ := s.Tasks(ctx, []State{Done}, 100)
		if len(done) != 12 {
			t.Fatalf("not all work completed in simulated run: %d", len(done))
		}
		return log
	}
	a, b := run(), run()
	if !slices.Equal(a, b) || len(a) == 0 {
		t.Fatalf("non-deterministic:\n%v\n%v", a, b)
	}
}

func TestPolicyValidation(t *testing.T) {
	for _, mut := range []func(*Policy){
		func(p *Policy) { p.MaxConcurrent = 0 },
		func(p *Policy) { p.Budgets = []Budget{{Scope: ScopeLibrary, Window: time.Hour, Limit: 1}} },
		func(p *Policy) { p.Budgets = []Budget{{Scope: "planet", Key: "x", Window: time.Hour, Limit: 1}} },
		func(p *Policy) { p.Windows = []Window{{Kinds: []string{"Bad Kind"}, Start: 0, End: 10}} },
		func(p *Policy) { p.Location = "Mars/Olympus" },
		func(p *Policy) { p.MaxBackoff = time.Second },
	} {
		p := DefaultPolicy()
		mut(&p)
		if p.Validate() == nil {
			t.Fatalf("invalid policy accepted: %+v", p)
		}
	}
}

func TestRevisitAfterSuccess(t *testing.T) {
	ctx := context.Background()
	s, _ := open(t, func(p *Policy) { p.RevisitAfter = 12 * time.Hour })
	id := add(t, s, KindMovieSearch, "movie:1", "", 50, t0)
	ls, _ := s.Lease(ctx, Conditions{}, t0)
	finishAll(t, s, ls, t0)
	again, created, err := s.Enqueue(ctx, Task{Kind: KindMovieSearch, Subject: "movie:1", Origin: "backlog", Priority: 50}, t0.Add(time.Hour))
	if err != nil || created || again != id {
		t.Fatalf("re-queued within revisit window: %d %v %v", again, created, err)
	}
	rep, _ := s.Sync(ctx, "backlog", []string{KindMovieSearch}, []Task{{Kind: KindMovieSearch, Subject: "movie:1", Origin: "backlog", Priority: 50}}, t0.Add(2*time.Hour))
	if rep.Added != 0 {
		t.Fatalf("sync re-added recently completed work: %+v", rep)
	}
	if _, created, _ := s.Enqueue(ctx, Task{Kind: KindMovieSearch, Subject: "movie:1", Origin: "backlog", Priority: 50}, t0.Add(13*time.Hour)); !created {
		t.Fatal("subject not revisited after the window")
	}
}

func TestOriginPauseLeavesOtherOrigins(t *testing.T) {
	ctx := context.Background()
	s, _ := open(t, nil)
	add(t, s, KindMovieSearch, "movie:1", "", 50, t0) // manual
	if _, _, err := s.Enqueue(ctx, Task{Kind: KindMovieSearch, Subject: "movie:2", Origin: "backlog", Priority: 90}, t0); err != nil {
		t.Fatal(err)
	}
	if err := s.Pause(ctx, "origin:backlog", "system: autopilot shadow", t0); err != nil {
		t.Fatal(err)
	}
	if e := reasonFor(t, s, Conditions{}, t0, "movie:2"); !strings.HasPrefix(e.Reason, "origin paused") {
		t.Fatalf("backlog task not held: %+v", e)
	}
	ls, err := s.Lease(ctx, Conditions{}, t0)
	if err != nil || !slices.Equal(subjects(ls), []string{"movie:1"}) {
		t.Fatalf("leased %v %v", subjects(ls), err)
	}
	if err := s.Pause(ctx, "origin:", "x", t0); err == nil {
		t.Fatal("empty origin scope accepted")
	}
}

func TestSyncPreviewWritesNothing(t *testing.T) {
	ctx := context.Background()
	s, _ := open(t, nil)
	desired := []Task{{Kind: KindMovieSearch, Subject: "movie:1", Origin: "backlog", Priority: 50}}
	if _, err := s.Sync(ctx, "backlog", []string{KindMovieSearch}, desired, t0); err != nil {
		t.Fatal(err)
	}
	next := []Task{{Kind: KindMovieSearch, Subject: "movie:2", Origin: "backlog", Priority: 50}, {Kind: KindMovieSearch, Subject: "movie:3", Origin: "backlog", Priority: 50}}
	rep, err := s.SyncPreview(ctx, "backlog", []string{KindMovieSearch}, next, t0.Add(time.Minute))
	if err != nil || rep.Added != 2 || rep.Obsoleted != 1 {
		t.Fatalf("preview %+v %v", rep, err)
	}
	ts, err := s.Tasks(ctx, nil, 100)
	if err != nil || len(ts) != 1 || ts[0].Subject != "movie:1" || ts[0].State != Queued {
		t.Fatalf("preview changed the queue: %+v %v", ts, err)
	}
	real, err := s.Sync(ctx, "backlog", []string{KindMovieSearch}, next, t0.Add(time.Minute))
	if err != nil || real != rep {
		t.Fatalf("preview %+v differs from sync %+v (%v)", rep, real, err)
	}
}
