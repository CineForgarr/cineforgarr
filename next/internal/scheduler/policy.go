// Package scheduler is the durable work queue shared by movie, television,
// upgrade, availability and discovery work. It decides what may run and
// when; it never performs external writes itself. Handlers own their own
// idempotency, and tasks marked ExternalWrite are never replayed after an
// ambiguous loss of their lease.
//
// Every decision takes an explicit time so tests can drive a simulated
// clock deterministically.
package scheduler

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"
)

// Well-known task kinds. Kinds are open strings so later milestones (discovery,
// doctor) can add their own without a schema change.
const (
	KindMovieSearch   = "movie_search"
	KindEpisodeSearch = "episode_search"
	KindUpgradeSearch = "upgrade_search"
	KindAvailability  = "availability_check"
	KindDiscovery     = "discovery"
	KindImportPoll    = "import_poll"
	// KindFeedSync reads indexers' recent feeds and brings matching backlog
	// searches forward (internal/rsssync). It never grabs or creates work.
	KindFeedSync = "feed_sync"
)

var kindName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)

type Scope string

const (
	ScopeGlobal  Scope = "global"
	ScopeKind    Scope = "kind"
	ScopeLibrary Scope = "library"
	ScopeRule    Scope = "rule"
	ScopeIndexer Scope = "indexer"
)

// Budget limits dispatches within a sliding window for one scope.
type Budget struct {
	Scope  Scope         `json:"scope"`
	Key    string        `json:"key,omitempty"`
	Window time.Duration `json:"window"`
	Limit  int           `json:"limit"`
}

// Window restricts the listed kinds to a daily time range in Location.
// Start == End means all day. A range may wrap past midnight.
type Window struct {
	Kinds []string       `json:"kinds"`
	Start int            `json:"start_minute"`
	End   int            `json:"end_minute"`
	Days  []time.Weekday `json:"days,omitempty"`
}

// Policy is the complete scheduling configuration.
type Policy struct {
	MaxConcurrent  int            `json:"max_concurrent"`
	KindConcurrent map[string]int `json:"kind_concurrent,omitempty"`
	Budgets        []Budget       `json:"budgets,omitempty"`
	Windows        []Window       `json:"windows,omitempty"`
	Location       string         `json:"location,omitempty"`
	// AgingStep adds one priority point per step waited, up to AgingCap.
	AgingStep time.Duration `json:"aging_step"`
	AgingCap  int           `json:"aging_cap"`
	// Retries back off exponentially from BaseBackoff up to MaxBackoff.
	BaseBackoff time.Duration `json:"base_backoff"`
	MaxBackoff  time.Duration `json:"max_backoff"`
	MaxAttempts int           `json:"max_attempts"`
	LeaseTTL    time.Duration `json:"lease_ttl"`
	// RevisitAfter is how long a subject whose task succeeded is left alone
	// before the same work may be queued again.
	RevisitAfter time.Duration `json:"revisit_after"`
	// FairnessWindow is how far back library dispatch counts are compared.
	FairnessWindow time.Duration `json:"fairness_window"`
	// Essential kinds keep running under critical pressure (one at a time).
	Essential []string `json:"essential,omitempty"`
	// ElevatedMinPriority is the lowest effective priority dispatched under
	// elevated pressure or active playback.
	ElevatedMinPriority int `json:"elevated_min_priority"`
}

func DefaultPolicy() Policy {
	return Policy{
		MaxConcurrent:       4,
		KindConcurrent:      map[string]int{KindMovieSearch: 2, KindEpisodeSearch: 2, KindUpgradeSearch: 1, KindDiscovery: 1, KindFeedSync: 1},
		Location:            "UTC",
		AgingStep:           6 * time.Hour,
		AgingCap:            30,
		BaseBackoff:         15 * time.Minute,
		MaxBackoff:          24 * time.Hour,
		MaxAttempts:         8,
		LeaseTTL:            30 * time.Minute,
		RevisitAfter:        24 * time.Hour,
		FairnessWindow:      24 * time.Hour,
		Essential:           []string{KindImportPoll, KindAvailability},
		ElevatedMinPriority: 60,
	}
}

func (p Policy) Validate() error {
	if p.MaxConcurrent < 1 || p.MaxConcurrent > 64 {
		return errors.New("max_concurrent must be 1..64")
	}
	for k, n := range p.KindConcurrent {
		if !kindName.MatchString(k) || n < 0 || n > 64 {
			return fmt.Errorf("invalid kind concurrency for %q", k)
		}
	}
	for _, b := range p.Budgets {
		switch b.Scope {
		case ScopeGlobal:
			if b.Key != "" {
				return errors.New("global budget takes no key")
			}
		case ScopeKind, ScopeLibrary, ScopeRule, ScopeIndexer:
			if b.Key == "" || len(b.Key) > 64 {
				return fmt.Errorf("%s budget needs a key", b.Scope)
			}
		default:
			return fmt.Errorf("unknown budget scope %q", b.Scope)
		}
		if b.Window < time.Minute || b.Window > 31*24*time.Hour || b.Limit < 0 || b.Limit > 1_000_000 {
			return errors.New("budget window must be 1m..31d and limit 0..1e6")
		}
	}
	for _, w := range p.Windows {
		if len(w.Kinds) == 0 || w.Start < 0 || w.Start >= 1440 || w.End < 0 || w.End >= 1440 {
			return errors.New("window needs kinds and minutes in 0..1439")
		}
		for _, k := range w.Kinds {
			if !kindName.MatchString(k) {
				return fmt.Errorf("invalid window kind %q", k)
			}
		}
		for _, d := range w.Days {
			if d < time.Sunday || d > time.Saturday {
				return errors.New("invalid window weekday")
			}
		}
	}
	if _, err := time.LoadLocation(p.Location); err != nil {
		return fmt.Errorf("invalid location: %w", err)
	}
	if p.AgingStep < time.Minute || p.AgingCap < 0 || p.AgingCap > 100 {
		return errors.New("aging_step must be >= 1m and aging_cap 0..100")
	}
	if p.BaseBackoff < time.Second || p.MaxBackoff < p.BaseBackoff || p.MaxBackoff > 30*24*time.Hour {
		return errors.New("invalid backoff range")
	}
	if p.MaxAttempts < 1 || p.MaxAttempts > 100 || p.LeaseTTL < time.Minute || p.LeaseTTL > 24*time.Hour {
		return errors.New("invalid attempts or lease TTL")
	}
	if p.RevisitAfter < 0 || p.RevisitAfter > 90*24*time.Hour {
		return errors.New("revisit_after must be 0..90 days")
	}
	if p.FairnessWindow < time.Minute || p.ElevatedMinPriority < 0 || p.ElevatedMinPriority > 200 {
		return errors.New("invalid fairness window or elevated priority")
	}
	return nil
}

// windowOpen reports whether kind may run at now. Kinds with no window
// configured may always run.
func (p Policy) windowOpen(kind string, now time.Time) (bool, time.Time) {
	loc, err := time.LoadLocation(p.Location)
	if err != nil {
		return false, time.Time{}
	}
	local := now.In(loc)
	restricted := false
	for _, w := range p.Windows {
		if !slices.Contains(w.Kinds, kind) {
			continue
		}
		restricted = true
		if w.covers(local) {
			return true, time.Time{}
		}
	}
	if !restricted {
		return true, time.Time{}
	}
	// Next opening: scan forward minute-aligned by up to 8 days.
	next := local.Truncate(time.Minute).Add(time.Minute)
	for range 8 * 1440 {
		for _, w := range p.Windows {
			if slices.Contains(w.Kinds, kind) && w.covers(next) {
				return false, next.UTC()
			}
		}
		next = next.Add(time.Minute)
	}
	return false, time.Time{}
}

func (w Window) covers(local time.Time) bool {
	m := local.Hour()*60 + local.Minute()
	day := local.Weekday()
	if w.Start == w.End {
		return len(w.Days) == 0 || slices.Contains(w.Days, day)
	}
	if w.Start < w.End {
		return m >= w.Start && m < w.End && (len(w.Days) == 0 || slices.Contains(w.Days, day))
	}
	// Wrapping range: the part after midnight belongs to the previous day.
	if m >= w.Start {
		return len(w.Days) == 0 || slices.Contains(w.Days, day)
	}
	if m < w.End {
		prev := (day + 6) % 7
		return len(w.Days) == 0 || slices.Contains(w.Days, prev)
	}
	return false
}

func (p Policy) backoff(attempts int) time.Duration {
	d := p.BaseBackoff
	for i := 1; i < attempts && d < p.MaxBackoff; i++ {
		d *= 2
	}
	return min(d, p.MaxBackoff)
}

func (p Policy) effectivePriority(base int, created, now time.Time) int {
	waited := now.Sub(created)
	if waited <= 0 {
		return base
	}
	return base + min(p.AgingCap, int(waited/p.AgingStep))
}
