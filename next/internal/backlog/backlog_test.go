package backlog

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/scheduler"
)

type snapshot struct{ b acquire.Backlog }

func (s *snapshot) Backlog(context.Context, time.Time) (acquire.Backlog, error) { return s.b, nil }

func TestPlanPriorities(t *testing.T) {
	now := time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC)
	tasks := Plan(acquire.Backlog{
		Movies: []acquire.WantedMovie{
			{TMDBID: 1, ReleaseDate: "2026-06-01", Root: "films", Profile: "hd"},
			{TMDBID: 2, ReleaseDate: "2026-01-01"},
			{TMDBID: 3, ReleaseDate: "1999-01-01"},
			{TMDBID: 4, ReleaseDate: "2026-12-25"},
			{TMDBID: 5},
		},
		Seasons: []acquire.WantedSeason{
			{Series: 9, Season: 2, Episodes: []int64{7}, NewestAired: "2026-06-12"},
			{Series: 9, Season: 1, Episodes: []int64{3}, NewestAired: "2026-05-20"},
			{Series: 8, Season: 1, Episodes: []int64{4}, NewestAired: "2020-01-01"},
		},
		Unobserved: []int64{11},
	}, now)
	want := map[string]int{"movie:1": PriorityRecentMovie, "movie:2": PriorityMovie, "movie:3": PriorityOldMovie, "movie:5": PriorityOldMovie,
		"tv:9:s02": PriorityNewEpisode, "tv:9:s01": PriorityRecentSeason, "tv:8:s01": PriorityOldSeason, "episode:11": PriorityAvailability}
	if len(tasks) != len(want) {
		t.Fatalf("tasks: %+v", tasks)
	}
	for _, task := range tasks {
		if want[task.Subject] != task.Priority {
			t.Fatalf("%s priority %d, want %d", task.Subject, task.Priority, want[task.Subject])
		}
	}
	if tasks[0].Library != "films" || tasks[0].Rule != "hd" {
		t.Fatalf("library/rule not carried: %+v", tasks[0])
	}
}

func TestRefreshSuspendsDuringIncidentAndRespectsOperatorPause(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC)
	sched, err := scheduler.Open(ctx, filepath.Join(t.TempDir(), "s.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer sched.Close()
	src := &snapshot{b: acquire.Backlog{Movies: []acquire.WantedMovie{{TMDBID: 1}, {TMDBID: 2}}, Unobserved: []int64{5}}}
	e := Engine{Source: src, Scheduler: sched}
	rep, err := e.Refresh(ctx, now)
	if err != nil || rep.Sync.Added != 3 {
		t.Fatalf("refresh: %+v %v", rep, err)
	}
	// Operator pauses episode search independently.
	if err := sched.Pause(ctx, "kind:"+scheduler.KindEpisodeSearch, "operator", now); err != nil {
		t.Fatal(err)
	}
	src.b = acquire.Backlog{Suspended: true}
	if rep, err := e.Refresh(ctx, now.Add(time.Hour)); err != nil || !rep.Suspended {
		t.Fatalf("suspended refresh: %+v %v", rep, err)
	}
	queued, _ := sched.Tasks(ctx, []scheduler.State{scheduler.Queued}, 10)
	if len(queued) != 3 {
		t.Fatalf("queue changed during outage: %d", len(queued))
	}
	ls, _ := sched.Lease(ctx, scheduler.Conditions{}, now.Add(time.Hour))
	if len(ls) != 1 || ls[0].Task.Kind != scheduler.KindAvailability {
		t.Fatalf("acquisition dispatched during incident: %+v", ls)
	}
	src.b = acquire.Backlog{Movies: []acquire.WantedMovie{{TMDBID: 2}}}
	rep, err = e.Refresh(ctx, now.Add(2*time.Hour))
	if err != nil || rep.Sync.Obsoleted != 1 || rep.Sync.Kept != 1 {
		t.Fatalf("recovery refresh: %+v %v", rep, err)
	}
	p, _ := sched.Pauses(ctx)
	if _, ok := p["kind:"+scheduler.KindMovieSearch]; ok {
		t.Fatal("system pause not lifted after incident")
	}
	if p["kind:"+scheduler.KindEpisodeSearch] != "operator" {
		t.Fatalf("operator pause overwritten: %v", p)
	}
}
