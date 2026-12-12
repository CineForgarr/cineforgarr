// Package autopilot decides how much Cineforgarr does on its own.
//
// Modes, from least to most autonomous:
//
//	off        – nothing is started automatically; operator actions still run;
//	shadow     – Autopilot works out what it would do and records it in the
//	             journal, but changes nothing;
//	assisted   – the library is maintained automatically (searches for
//	             monitored, missing titles), but every new title found by
//	             discovery waits for operator approval;
//	autonomous – discovery may also add titles, within rule budgets and
//	             library goals.
//
// Autopilot never bypasses the scheduler: budgets, windows, pressure and
// pauses apply in every mode. In off and shadow it holds system-origin work
// with origin pauses whose reason marks them as its own; it never lifts a
// pause the operator set.
package autopilot

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/backlog"
	"github.com/cineforgarr/cineforgarr/next/internal/discovery"
	"github.com/cineforgarr/cineforgarr/next/internal/scheduler"
)

type Mode string

const (
	Off        Mode = "off"
	Shadow     Mode = "shadow"
	Assisted   Mode = "assisted"
	Autonomous Mode = "autonomous"
)

func (m Mode) Valid() bool {
	return m == Off || m == Shadow || m == Assisted || m == Autonomous
}

// Acts reports whether the mode starts work on its own.
func (m Mode) Acts() bool { return m == Assisted || m == Autonomous }

// Explain is the plain-language description shown to the operator.
func (m Mode) Explain() string {
	switch m {
	case Off:
		return "Autopilot is off. Nothing starts on its own; searches you start yourself still run."
	case Shadow:
		return "Shadow mode: Autopilot works out what it would do and records it in the journal, but changes nothing."
	case Assisted:
		return "Assisted: missing monitored titles are searched automatically. New titles found by discovery wait for your approval."
	case Autonomous:
		return "Autonomous: missing titles are searched and discovery adds new titles on its own, within rule budgets and library goals."
	}
	return ""
}

// Origins held while Autopilot does not act: backlog searches and the daily
// system discovery task.
var heldOrigins = []string{"backlog", "system"}

func holdReason(m Mode) string { return "system: autopilot " + string(m) }

// isOwnHold reports whether a pause was set by Autopilot (any mode).
func isOwnHold(reason string) bool { return strings.HasPrefix(reason, "system: autopilot ") }

// BacklogEngine is the subset of backlog.Engine Autopilot drives.
type BacklogEngine interface {
	Refresh(context.Context, time.Time) (backlog.Report, error)
	Preview(context.Context, time.Time) (backlog.Report, error)
}

// DiscoveryPreview runs discovery without writing anything.
type DiscoveryPreview func(ctx context.Context, now time.Time) (discovery.Report, error)

type Pilot struct {
	Store     *Store
	Scheduler *scheduler.Store
	Backlog   BacklogEngine
	Discovery DiscoveryPreview
	// FeedEvery, when positive, schedules one recent-feed pass per interval
	// in assisted and autonomous modes. It is a system task, so holds apply.
	FeedEvery time.Duration
}

// DefaultFeedEvery is the owner-approved default feed interval.
const DefaultFeedEvery = 15 * time.Minute

// Action is one thing Autopilot did, or would have done in shadow mode.
type Action struct {
	Area    string `json:"area"` // "backlog", "discovery", "holds"
	Applied bool   `json:"applied"`
	Summary string `json:"summary"`
	Reason  string `json:"reason,omitempty"`
}

// Tick is one journal entry.
type Tick struct {
	ID      int64    `json:"id"`
	At      int64    `json:"at"`
	Until   int64    `json:"until"`
	Repeats int      `json:"repeats"`
	Mode    Mode     `json:"mode"`
	Actions []Action `json:"actions"`
}

func (t Tick) same(o Tick) bool {
	if t.Mode != o.Mode || len(t.Actions) != len(o.Actions) {
		return false
	}
	for i := range t.Actions {
		if t.Actions[i] != o.Actions[i] {
			return false
		}
	}
	return true
}

func backlogAction(r scheduler.SyncReport, applied bool) Action {
	if r.Added+r.Kept+r.Obsoleted+r.Blocked == 0 {
		return Action{Area: "backlog", Applied: applied, Summary: "nothing to search", Reason: "no monitored title is missing"}
	}
	return Action{Area: "backlog", Applied: applied, Summary: syncSummary(r, applied), Reason: "monitored titles missing from the library"}
}

func syncSummary(r scheduler.SyncReport, applied bool) string {
	verb := map[bool]string{true: "queued", false: "would queue"}[applied]
	s := fmt.Sprintf("%s %d new searches, kept %d", verb, r.Added, r.Kept)
	if r.Obsoleted > 0 {
		s += fmt.Sprintf(", %s %d no longer needed", map[bool]string{true: "dropped", false: "would drop"}[applied], r.Obsoleted)
	}
	if r.Blocked > 0 {
		s += fmt.Sprintf("; %d held for intervention", r.Blocked)
	}
	return s
}

// holds pauses or releases the system origins so the queue matches the mode.
func (p *Pilot) holds(ctx context.Context, m Mode, now time.Time) ([]Action, error) {
	pauses, err := p.Scheduler.Pauses(ctx)
	if err != nil {
		return nil, err
	}
	var out []Action
	for _, o := range heldOrigins {
		scope := "origin:" + o
		reason, paused := pauses[scope]
		switch {
		case m.Acts() && paused && isOwnHold(reason):
			if err := p.Scheduler.Resume(ctx, scope); err != nil {
				return nil, err
			}
			out = append(out, Action{Area: "holds", Applied: true, Summary: "released " + o + " work"})
		case !m.Acts() && !paused:
			if err := p.Scheduler.Pause(ctx, scope, holdReason(m), now); err != nil {
				return nil, err
			}
			out = append(out, Action{Area: "holds", Applied: true, Summary: "holding " + o + " work",
				Reason: "Autopilot is " + string(m)})
		case !m.Acts() && isOwnHold(reason) && reason != holdReason(m):
			// Keep the reason in step with the mode.
			if err := p.Scheduler.Pause(ctx, scope, holdReason(m), now); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

// Run performs one Autopilot pass and records it in the journal.
func (p *Pilot) Run(ctx context.Context, now time.Time) (Tick, error) {
	set, err := p.Store.Settings(ctx)
	if err != nil {
		return Tick{}, err
	}
	tick := Tick{At: now.UnixMilli(), Until: now.UnixMilli(), Mode: set.Mode, Actions: []Action{}}
	holds, err := p.holds(ctx, set.Mode, now)
	if err != nil {
		return tick, err
	}
	tick.Actions = append(tick.Actions, holds...)
	day := now.UTC().Format(time.DateOnly)
	switch set.Mode {
	case Shadow:
		rep, err := p.Backlog.Preview(ctx, now)
		switch {
		case err != nil:
			tick.Actions = append(tick.Actions, Action{Area: "backlog", Summary: "could not read the backlog", Reason: "backlog snapshot failed"})
		case rep.Suspended:
			tick.Actions = append(tick.Actions, Action{Area: "backlog", Summary: "would pause searching", Reason: "a storage incident is open"})
		default:
			tick.Actions = append(tick.Actions, backlogAction(rep.Sync, false))
		}
		if p.Discovery != nil && set.LastDiscoveryPreview != day {
			a := Action{Area: "discovery"}
			if rep, err := p.Discovery(ctx, now); err != nil {
				a.Summary, a.Reason = "could not preview discovery", "discovery preview failed"
			} else {
				a.Summary = fmt.Sprintf("would add %d new titles, %d held by budgets or goals", rep.Counts[discovery.WouldAdmit], rep.Counts[discovery.Deferred])
				a.Reason = fmt.Sprintf("%d candidates from your lists", rep.Unique)
			}
			tick.Actions = append(tick.Actions, a)
			if err := p.Store.setLastDiscoveryPreview(ctx, day); err != nil {
				return tick, err
			}
		}
	case Assisted, Autonomous:
		rep, err := p.Backlog.Refresh(ctx, now)
		switch {
		case err != nil:
			tick.Actions = append(tick.Actions, Action{Area: "backlog", Summary: "could not refresh the backlog", Reason: "backlog snapshot failed"})
		case rep.Suspended:
			tick.Actions = append(tick.Actions, Action{Area: "backlog", Applied: true, Summary: "searching paused", Reason: "a storage incident is open"})
		default:
			tick.Actions = append(tick.Actions, backlogAction(rep.Sync, true))
		}
		daily := scheduler.Task{Kind: scheduler.KindDiscovery, Subject: "discovery:" + day, Origin: "system", Priority: 20}
		if _, created, err := p.Scheduler.Enqueue(ctx, daily, now); err != nil && !errors.Is(err, scheduler.ErrIntervention) {
			return tick, err
		} else if created {
			how := "new titles will be added within budgets"
			if set.Mode == Assisted {
				how = "new titles will wait for your approval"
			}
			tick.Actions = append(tick.Actions, Action{Area: "discovery", Applied: true, Summary: "scheduled today's discovery pass", Reason: how})
		}
		if p.FeedEvery > 0 {
			slot := now.UTC().Truncate(p.FeedEvery).Format("2006-01-02T15:04")
			feed := scheduler.Task{Kind: scheduler.KindFeedSync, Subject: "feed:" + slot, Origin: "system", Priority: 30}
			if _, _, err := p.Scheduler.Enqueue(ctx, feed, now); err != nil && !errors.Is(err, scheduler.ErrIntervention) {
				return tick, err
			}
		}
	}
	if set.Mode == Off && len(tick.Actions) == 0 {
		return tick, nil
	}
	id, err := p.Store.record(ctx, tick)
	tick.ID = id
	return tick, err
}

// RequireApproval tells the discovery handler how to admit titles in the
// current mode. Only autonomous mode admits without approval.
func (p *Pilot) RequireApproval(ctx context.Context) (bool, error) {
	set, err := p.Store.Settings(ctx)
	if err != nil {
		return true, err
	}
	return set.Mode != Autonomous, nil
}
