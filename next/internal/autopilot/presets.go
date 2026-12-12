package autopilot

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/discovery"
	"github.com/cineforgarr/cineforgarr/next/internal/scheduler"
)

// Preset is a named bundle of scheduling and discovery settings. Applying a
// preset changes only the settings it lists; everything else is kept.
type Preset struct {
	Key         string `json:"key"`
	Label       string `json:"label"`
	Description string `json:"description"`

	maxConcurrent  int
	searchConc     int
	searchesPerDay int
	revisit        time.Duration
	admitsPerDay   int
}

var presets = []Preset{
	{Key: "cautious", Label: "Cautious", Description: "Few searches at a time, a small daily search allowance and at most 3 new titles a day. Easy on indexers and storage.",
		maxConcurrent: 2, searchConc: 1, searchesPerDay: 50, revisit: 72 * time.Hour, admitsPerDay: 3},
	{Key: "balanced", Label: "Balanced", Description: "A steady pace that suits most libraries: daily rechecks and up to 10 new titles a day.",
		maxConcurrent: 4, searchConc: 2, searchesPerDay: 200, revisit: 24 * time.Hour, admitsPerDay: 10},
	{Key: "ambitious", Label: "Ambitious", Description: "Grows the library quickly: more parallel searches, rechecks twice a day and up to 30 new titles a day. Uses more indexer requests.",
		maxConcurrent: 8, searchConc: 4, searchesPerDay: 1000, revisit: 12 * time.Hour, admitsPerDay: 30},
}

var searchKinds = []string{scheduler.KindMovieSearch, scheduler.KindEpisodeSearch}

// Change is one setting a preset would change.
type Change struct {
	Setting string `json:"setting"`
	From    string `json:"from"`
	To      string `json:"to"`
}

type PresetView struct {
	Preset
	Changes []Change `json:"changes"`
	Current bool     `json:"current"`
}

func (p Preset) apply(pol scheduler.Policy, g discovery.Goals) (scheduler.Policy, discovery.Goals) {
	pol.MaxConcurrent = p.maxConcurrent
	kc := map[string]int{}
	for k, v := range pol.KindConcurrent {
		kc[k] = v
	}
	for _, k := range searchKinds {
		kc[k] = p.searchConc
	}
	pol.KindConcurrent = kc
	budgets := slices.DeleteFunc(slices.Clone(pol.Budgets), func(b scheduler.Budget) bool {
		return b.Scope == scheduler.ScopeKind && slices.Contains(searchKinds, b.Key) && b.Window == 24*time.Hour
	})
	for _, k := range searchKinds {
		budgets = append(budgets, scheduler.Budget{Scope: scheduler.ScopeKind, Key: k, Window: 24 * time.Hour, Limit: p.searchesPerDay})
	}
	pol.Budgets = budgets
	pol.RevisitAfter = p.revisit
	g.MaxAdmitsPerDay = p.admitsPerDay
	return pol, g
}

func dailyBudget(pol scheduler.Policy, kind string) string {
	for _, b := range pol.Budgets {
		if b.Scope == scheduler.ScopeKind && b.Key == kind && b.Window == 24*time.Hour {
			return fmt.Sprint(b.Limit)
		}
	}
	return "unlimited"
}

func diff(pol scheduler.Policy, g discovery.Goals, np scheduler.Policy, ng discovery.Goals) []Change {
	var out []Change
	add := func(name, from, to string) {
		if from != to {
			out = append(out, Change{Setting: name, From: from, To: to})
		}
	}
	add("Searches running at once (all work)", fmt.Sprint(pol.MaxConcurrent), fmt.Sprint(np.MaxConcurrent))
	add("Movie searches at once", fmt.Sprint(pol.KindConcurrent[scheduler.KindMovieSearch]), fmt.Sprint(np.KindConcurrent[scheduler.KindMovieSearch]))
	add("Episode searches at once", fmt.Sprint(pol.KindConcurrent[scheduler.KindEpisodeSearch]), fmt.Sprint(np.KindConcurrent[scheduler.KindEpisodeSearch]))
	add("Movie searches per day", dailyBudget(pol, scheduler.KindMovieSearch), dailyBudget(np, scheduler.KindMovieSearch))
	add("Episode searches per day", dailyBudget(pol, scheduler.KindEpisodeSearch), dailyBudget(np, scheduler.KindEpisodeSearch))
	add("Recheck a title after", pol.RevisitAfter.String(), np.RevisitAfter.String())
	add("New titles per day (discovery)", fmt.Sprint(g.MaxAdmitsPerDay), fmt.Sprint(ng.MaxAdmitsPerDay))
	return out
}

// Presets returns each preset with the changes it would make now.
func (p *Pilot) Presets(ctx context.Context, goals GoalStore) ([]PresetView, error) {
	pol, err := p.Scheduler.Policy(ctx)
	if err != nil {
		return nil, err
	}
	g, err := goals.Goals(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]PresetView, 0, len(presets))
	for _, pr := range presets {
		np, ng := pr.apply(pol, g)
		ch := diff(pol, g, np, ng)
		if ch == nil {
			ch = []Change{}
		}
		out = append(out, PresetView{Preset: pr, Changes: ch, Current: len(ch) == 0})
	}
	return out, nil
}

// GoalStore is where discovery goals live.
type GoalStore interface {
	Goals(context.Context) (discovery.Goals, error)
	SetGoals(context.Context, discovery.Goals) error
}

var ErrUnknownPreset = errors.New("unknown preset")

// ApplyPreset writes the preset's settings and journals the changes.
func (p *Pilot) ApplyPreset(ctx context.Context, key string, goals GoalStore, now time.Time) ([]Change, error) {
	i := slices.IndexFunc(presets, func(pr Preset) bool { return pr.Key == key })
	if i < 0 {
		return nil, ErrUnknownPreset
	}
	pol, err := p.Scheduler.Policy(ctx)
	if err != nil {
		return nil, err
	}
	g, err := goals.Goals(ctx)
	if err != nil {
		return nil, err
	}
	np, ng := presets[i].apply(pol, g)
	changes := diff(pol, g, np, ng)
	if len(changes) == 0 {
		return []Change{}, nil
	}
	if err := np.Validate(); err != nil {
		return nil, err
	}
	if err := p.Scheduler.SetPolicy(ctx, np); err != nil {
		return nil, err
	}
	if err := goals.SetGoals(ctx, ng); err != nil {
		return nil, fmt.Errorf("scheduling updated but discovery goals were not: %w", err)
	}
	set, err := p.Store.Settings(ctx)
	if err != nil {
		return changes, err
	}
	actions := []Action{{Area: "preset", Applied: true, Summary: fmt.Sprintf("applied the %s preset (%d changes)", presets[i].Label, len(changes)), Reason: "operator"}}
	_, err = p.Store.record(ctx, Tick{At: now.UnixMilli(), Until: now.UnixMilli(), Mode: set.Mode, Actions: actions})
	return changes, err
}
