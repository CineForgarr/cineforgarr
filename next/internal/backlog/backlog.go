// Package backlog turns the acquisition store's read-only backlog snapshot
// into scheduler tasks with explainable priorities, and suspends acquisition
// kinds while a storage incident is open.
package backlog

import (
	"context"
	"fmt"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/scheduler"
)

// Kinds are the task kinds owned by the backlog origin.
var Kinds = []string{scheduler.KindMovieSearch, scheduler.KindEpisodeSearch, scheduler.KindAvailability, scheduler.KindUpgradeSearch}

// Suspendable kinds are paused while storage is unhealthy; availability
// checks keep running because they are what closes the incident.
var suspendable = []string{scheduler.KindMovieSearch, scheduler.KindEpisodeSearch, scheduler.KindUpgradeSearch}

const incidentReason = "system: storage incident open"

// Priority bands. They are deliberately coarse so operators can predict them.
const (
	PriorityNewEpisode   = 80 // aired within 7 days
	PriorityRecentMovie  = 70 // released within 30 days
	PriorityRecentSeason = 60 // newest wanted episode within 30 days
	PriorityAvailability = 55
	PriorityMovie        = 50 // released within a year
	PriorityOldSeason    = 40
	PriorityOldMovie     = 35
)

func daysSince(date string, now time.Time) (int, bool) {
	d, err := time.Parse(time.DateOnly, date)
	if err != nil {
		return 0, false
	}
	return int(now.UTC().Sub(d).Hours() / 24), true
}

// Plan converts a snapshot into tasks. Movies with a future release date are
// not searched yet.
func Plan(b acquire.Backlog, now time.Time) []scheduler.Task {
	var out []scheduler.Task
	for _, m := range b.Movies {
		p := PriorityOldMovie
		if days, ok := daysSince(m.ReleaseDate, now); ok {
			switch {
			case days < 0:
				continue
			case days <= 30:
				p = PriorityRecentMovie
			case days <= 365:
				p = PriorityMovie
			}
		}
		out = append(out, scheduler.Task{Kind: scheduler.KindMovieSearch, Subject: fmt.Sprintf("movie:%d", m.TMDBID),
			Library: m.Root, Rule: m.Profile, Origin: "backlog", Priority: p})
	}
	for _, s := range b.Seasons {
		p := PriorityOldSeason
		if days, ok := daysSince(s.NewestAired, now); ok {
			switch {
			case days <= 7:
				p = PriorityNewEpisode
			case days <= 30:
				p = PriorityRecentSeason
			}
		}
		out = append(out, scheduler.Task{Kind: scheduler.KindEpisodeSearch, Subject: fmt.Sprintf("tv:%d:s%02d", s.Series, s.Season),
			Library: s.Root, Rule: s.Profile, Origin: "backlog", Priority: p})
	}
	for _, ep := range b.Unobserved {
		out = append(out, scheduler.Task{Kind: scheduler.KindAvailability, Subject: fmt.Sprintf("episode:%d", ep),
			Origin: "backlog", Priority: PriorityAvailability})
	}
	for _, m := range b.MovieUpgrades {
		out = append(out, scheduler.Task{Kind: scheduler.KindUpgradeSearch, Subject: fmt.Sprintf("movie:%d", m.TMDBID),
			Library: m.Root, Rule: m.Profile, Origin: "backlog", Priority: 25})
	}
	packCounts := map[string]int{}
	for _, ep := range b.TVUpgrades {
		packCounts[fmt.Sprintf("tv:%d:s%02d:pack", ep.Series, ep.Season)]++
	}
	for _, ep := range b.TVUpgrades {
		subject := fmt.Sprintf("tv:%d:s%02d:pack", ep.Series, ep.Season)
		if packCounts[subject] > 1 {
			out = append(out, scheduler.Task{Kind: scheduler.KindUpgradeSearch, Subject: subject, Library: ep.Root, Rule: ep.Profile, Origin: "backlog", Priority: 27})
			delete(packCounts, subject)
		}
		if ep.Shared {
			continue
		}
		out = append(out, scheduler.Task{Kind: scheduler.KindUpgradeSearch, Subject: fmt.Sprintf("tv:%d:s%02d:e%02d", ep.Series, ep.Season, ep.Episode),
			Library: ep.Root, Rule: ep.Profile, Origin: "backlog", Priority: 25})
	}
	return out
}

type Source interface {
	Backlog(context.Context, time.Time) (acquire.Backlog, error)
}

type Engine struct {
	Source    Source
	Scheduler *scheduler.Store
	// UpgradeRoots enables planning only where an exact-asset quality probe
	// and a verified replacement pipeline are both wired.
	UpgradeRoots map[string]bool
}

func (e Engine) plan(b acquire.Backlog, now time.Time) []scheduler.Task {
	filtered := make([]acquire.WantedMovie, 0, len(b.MovieUpgrades))
	for _, m := range b.MovieUpgrades {
		if e.UpgradeRoots[m.Root] {
			filtered = append(filtered, m)
		}
	}
	b.MovieUpgrades = filtered
	tv := make([]acquire.WantedEpisodeUpgrade, 0, len(b.TVUpgrades))
	for _, ep := range b.TVUpgrades {
		if e.UpgradeRoots[ep.Root] {
			tv = append(tv, ep)
		}
	}
	b.TVUpgrades = tv
	return Plan(b, now)
}

type Report struct {
	Suspended bool                 `json:"suspended"`
	Sync      scheduler.SyncReport `json:"sync"`
}

// Refresh synchronizes backlog tasks. During a storage incident the queue is
// left untouched (no evidence is trusted) and acquisition kinds are paused
// with a system reason; they resume automatically once the incident closes.
// Operator pauses are never lifted by Refresh.
func (e Engine) Refresh(ctx context.Context, now time.Time) (Report, error) {
	b, err := e.Source.Backlog(ctx, now)
	if err != nil {
		return Report{}, err
	}
	pauses, err := e.Scheduler.Pauses(ctx)
	if err != nil {
		return Report{}, err
	}
	if b.Suspended {
		for _, k := range suspendable {
			if _, paused := pauses["kind:"+k]; paused {
				continue
			}
			if err := e.Scheduler.Pause(ctx, "kind:"+k, incidentReason, now); err != nil {
				return Report{}, err
			}
		}
		return Report{Suspended: true}, nil
	}
	for _, k := range suspendable {
		if pauses["kind:"+k] == incidentReason {
			if err := e.Scheduler.Resume(ctx, "kind:"+k); err != nil {
				return Report{}, err
			}
		}
	}
	rep, err := e.Scheduler.Sync(ctx, "backlog", Kinds, e.plan(b, now), now)
	return Report{Sync: rep}, err
}

// Preview reports what Refresh would do without pausing, resuming or
// changing any task.
func (e Engine) Preview(ctx context.Context, now time.Time) (Report, error) {
	b, err := e.Source.Backlog(ctx, now)
	if err != nil {
		return Report{}, err
	}
	if b.Suspended {
		return Report{Suspended: true}, nil
	}
	rep, err := e.Scheduler.SyncPreview(ctx, "backlog", Kinds, e.plan(b, now), now)
	return Report{Sync: rep}, err
}
