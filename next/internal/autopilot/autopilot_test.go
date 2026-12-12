package autopilot

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/backlog"
	"github.com/cineforgarr/cineforgarr/next/internal/discovery"
	"github.com/cineforgarr/cineforgarr/next/internal/scheduler"
)

var t0 = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

type snapshot struct{ b acquire.Backlog }

func (s *snapshot) Backlog(context.Context, time.Time) (acquire.Backlog, error) { return s.b, nil }

type rig struct {
	pilot    *Pilot
	sched    *scheduler.Store
	disc     *discovery.Store
	src      *snapshot
	previews int
}

func setup(t *testing.T) *rig {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	sched, err := scheduler.Open(ctx, filepath.Join(dir, "scheduler.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sched.Close() })
	st, err := Open(ctx, filepath.Join(dir, "autopilot.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	disc, err := discovery.Open(ctx, filepath.Join(dir, "discovery.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { disc.Close() })
	r := &rig{sched: sched, disc: disc, src: &snapshot{b: acquire.Backlog{Movies: []acquire.WantedMovie{{TMDBID: 1}, {TMDBID: 2}}}}}
	r.pilot = &Pilot{Store: st, Scheduler: sched, Backlog: backlog.Engine{Source: r.src, Scheduler: sched},
		Discovery: func(context.Context, time.Time) (discovery.Report, error) {
			r.previews++
			return discovery.Report{Unique: 4, Counts: map[discovery.Outcome]int{discovery.WouldAdmit: 3, discovery.Deferred: 1}}, nil
		}}
	return r
}

func (r *rig) tasks(t *testing.T) []scheduler.Task {
	t.Helper()
	ts, err := r.sched.Tasks(context.Background(), []scheduler.State{scheduler.Queued}, 100)
	if err != nil {
		t.Fatal(err)
	}
	return ts
}

func TestShadowChangesNothingAndExplains(t *testing.T) {
	ctx := context.Background()
	r := setup(t)
	set, _ := r.pilot.Store.Settings(ctx)
	if set.Mode != Shadow {
		t.Fatalf("default mode %s, want shadow", set.Mode)
	}
	tick, err := r.pilot.Run(ctx, t0)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(r.tasks(t)); n != 0 {
		t.Fatalf("shadow queued %d tasks", n)
	}
	text := ""
	for _, a := range tick.Actions {
		if a.Area != "holds" && a.Applied {
			t.Fatalf("shadow applied %+v", a)
		}
		text += a.Summary + "|"
	}
	if !strings.Contains(text, "would queue 2 new searches") || !strings.Contains(text, "would add 3 new titles") {
		t.Fatalf("shadow journal: %s", text)
	}
	pauses, _ := r.sched.Pauses(ctx)
	if pauses["origin:backlog"] != "system: autopilot shadow" || pauses["origin:system"] == "" {
		t.Fatalf("holds %v", pauses)
	}
	// Same day: no second discovery preview; identical ticks fold together.
	if _, err := r.pilot.Run(ctx, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pilot.Run(ctx, t0.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if r.previews != 1 {
		t.Fatalf("discovery previews %d", r.previews)
	}
	j, _ := r.pilot.Store.Journal(ctx, 10)
	if len(j) != 2 || j[0].Repeats != 1 || j[0].Until != t0.Add(2*time.Minute).UnixMilli() {
		t.Fatalf("journal not folded: %+v", j)
	}
	// Manual work still runs while Autopilot holds system work.
	if _, _, err := r.sched.Enqueue(ctx, scheduler.Task{Kind: scheduler.KindMovieSearch, Subject: "movie:9", Origin: "manual", Priority: 50}, t0); err != nil {
		t.Fatal(err)
	}
	ls, err := r.sched.Lease(ctx, scheduler.Conditions{}, t0.Add(3*time.Minute))
	if err != nil || len(ls) != 1 || ls[0].Task.Subject != "movie:9" {
		t.Fatalf("manual task blocked: %+v %v", ls, err)
	}
}

func TestAssistedActsAndKeepsOperatorPauses(t *testing.T) {
	ctx := context.Background()
	r := setup(t)
	if _, err := r.pilot.Run(ctx, t0); err != nil {
		t.Fatal(err)
	}
	// The operator pauses discovery work themselves.
	if err := r.sched.Pause(ctx, "origin:system", "operator: holiday", t0); err != nil {
		t.Fatal(err)
	}
	if err := r.pilot.SetMode(ctx, Assisted, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	pauses, _ := r.sched.Pauses(ctx)
	if _, held := pauses["origin:backlog"]; held || pauses["origin:system"] != "operator: holiday" {
		t.Fatalf("pauses after assisted: %v", pauses)
	}
	if _, err := r.pilot.Run(ctx, t0.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	kinds := map[string]int{}
	for _, task := range r.tasks(t) {
		kinds[task.Kind]++
	}
	// Feed sync is off unless the operator enables it.
	if kinds[scheduler.KindMovieSearch] != 2 || kinds[scheduler.KindDiscovery] != 1 || kinds[scheduler.KindFeedSync] != 0 {
		t.Fatalf("assisted queue %v", kinds)
	}
	if need, _ := r.pilot.RequireApproval(ctx); !need {
		t.Fatal("assisted must require approval")
	}
	if err := r.pilot.SetMode(ctx, Autonomous, t0.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if need, _ := r.pilot.RequireApproval(ctx); need {
		t.Fatal("autonomous must not require approval")
	}
	if err := r.pilot.SetMode(ctx, "reckless", t0); err == nil {
		t.Fatal("invalid mode accepted")
	}
	// Turning off holds system work again without a journal entry per tick.
	if err := r.pilot.SetMode(ctx, Off, t0.Add(4*time.Minute)); err != nil {
		t.Fatal(err)
	}
	pauses, _ = r.sched.Pauses(ctx)
	if pauses["origin:backlog"] != "system: autopilot off" || pauses["origin:system"] != "operator: holiday" {
		t.Fatalf("off holds %v", pauses)
	}
	before, _ := r.pilot.Store.Journal(ctx, 100)
	if _, err := r.pilot.Run(ctx, t0.Add(5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	after, _ := r.pilot.Store.Journal(ctx, 100)
	if len(after) != len(before) {
		t.Fatal("idle off tick was journaled")
	}
	ls, _ := r.sched.Lease(ctx, scheduler.Conditions{}, t0.Add(6*time.Minute))
	if len(ls) != 0 {
		t.Fatalf("off mode dispatched %+v", ls)
	}
}

func TestIncidentReportedNotActedOn(t *testing.T) {
	ctx := context.Background()
	r := setup(t)
	r.src.b.Suspended = true
	tick, err := r.pilot.Run(ctx, t0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, a := range tick.Actions {
		found = found || (a.Area == "backlog" && a.Reason == "a storage incident is open" && !a.Applied)
	}
	if !found {
		t.Fatalf("incident not explained: %+v", tick.Actions)
	}
	if pauses, _ := r.sched.Pauses(ctx); pauses["kind:movie_search"] != "" {
		t.Fatal("shadow paused kinds for the incident")
	}
}

func TestPresetsShowDiffAndApply(t *testing.T) {
	ctx := context.Background()
	r := setup(t)
	pol := scheduler.DefaultPolicy()
	pol.Budgets = []scheduler.Budget{{Scope: scheduler.ScopeIndexer, Key: "alpha", Window: time.Hour, Limit: 7}}
	if err := r.sched.SetPolicy(ctx, pol); err != nil {
		t.Fatal(err)
	}
	views, err := r.pilot.Presets(ctx, r.disc)
	if err != nil || len(views) != 3 {
		t.Fatalf("presets %+v %v", views, err)
	}
	for _, v := range views {
		if v.Current || len(v.Changes) == 0 {
			t.Fatalf("%s should differ from defaults: %+v", v.Key, v)
		}
	}
	changes, err := r.pilot.ApplyPreset(ctx, "cautious", r.disc, t0)
	if err != nil || len(changes) == 0 {
		t.Fatalf("apply %+v %v", changes, err)
	}
	got, _ := r.sched.Policy(ctx)
	if got.MaxConcurrent != 2 || got.KindConcurrent[scheduler.KindDiscovery] != 1 || got.RevisitAfter != 72*time.Hour {
		t.Fatalf("policy %+v", got)
	}
	indexerKept, daily := false, 0
	for _, b := range got.Budgets {
		indexerKept = indexerKept || (b.Scope == scheduler.ScopeIndexer && b.Limit == 7)
		if b.Scope == scheduler.ScopeKind && b.Window == 24*time.Hour && b.Limit == 50 {
			daily++
		}
	}
	if !indexerKept || daily != 2 {
		t.Fatalf("budgets %+v", got.Budgets)
	}
	if g, _ := r.disc.Goals(ctx); g.MaxAdmitsPerDay != 3 {
		t.Fatalf("goals %+v", g)
	}
	views, _ = r.pilot.Presets(ctx, r.disc)
	if !views[0].Current || views[1].Current {
		t.Fatalf("current preset not detected: %+v", views)
	}
	again, err := r.pilot.ApplyPreset(ctx, "cautious", r.disc, t0)
	if err != nil || len(again) != 0 {
		t.Fatalf("re-apply %+v %v", again, err)
	}
	if _, err := r.pilot.ApplyPreset(ctx, "turbo", r.disc, t0); err != ErrUnknownPreset {
		t.Fatalf("unknown preset: %v", err)
	}
	j, _ := r.pilot.Store.Journal(ctx, 5)
	if len(j) == 0 || !strings.Contains(j[0].Actions[0].Summary, "Cautious") {
		t.Fatalf("preset not journaled: %+v", j)
	}
}

// Feed sync is one system task per slot in acting modes, merged within a
// slot, never queued in shadow mode, and held like other system work.
func TestFeedSyncScheduledPerSlotOnlyWhenActing(t *testing.T) {
	ctx := context.Background()
	r := setup(t)
	r.pilot.FeedEvery = DefaultFeedEvery
	feeds := func() []string {
		var out []string
		for _, task := range r.tasks(t) {
			if task.Kind == scheduler.KindFeedSync {
				out = append(out, task.Subject)
			}
		}
		return out
	}
	if _, err := r.pilot.Run(ctx, t0); err != nil {
		t.Fatal(err)
	}
	if f := feeds(); len(f) != 0 {
		t.Fatalf("shadow queued feed sync %v", f)
	}
	if err := r.pilot.SetMode(ctx, Assisted, t0); err != nil {
		t.Fatal(err)
	}
	for _, d := range []time.Duration{0, time.Minute, 14 * time.Minute} {
		if _, err := r.pilot.Run(ctx, t0.Truncate(DefaultFeedEvery).Add(d)); err != nil {
			t.Fatal(err)
		}
	}
	if f := feeds(); len(f) != 1 || f[0] != "feed:"+t0.UTC().Truncate(DefaultFeedEvery).Format("2006-01-02T15:04") {
		t.Fatalf("one slot: %v", f)
	}
	if _, err := r.pilot.Run(ctx, t0.Truncate(DefaultFeedEvery).Add(DefaultFeedEvery)); err != nil {
		t.Fatal(err)
	}
	if f := feeds(); len(f) != 2 {
		t.Fatalf("next slot: %v", f)
	}
	// An operator hold on system work holds feed sync too.
	if err := r.sched.Pause(ctx, "origin:system", "operator: quiet", t0); err != nil {
		t.Fatal(err)
	}
	ls, _ := r.sched.Lease(ctx, scheduler.Conditions{}, t0.Add(time.Hour))
	for _, l := range ls {
		if l.Task.Kind == scheduler.KindFeedSync {
			t.Fatal("feed sync dispatched under a system hold")
		}
	}
}
