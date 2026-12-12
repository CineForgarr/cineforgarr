package discovery

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
)

// Library answers membership questions about the managed catalog.
type Library interface {
	CatalogMembership(ctx context.Context, media string, id int64) (present, removed bool, err error)
	CatalogCounts(ctx context.Context) (movies, series int, err error)
}

// Admitter adds an admitted candidate to the library as a monitored title.
type Admitter interface {
	Admit(ctx context.Context, c Candidate, r Rule, now time.Time) error
}

type Engine struct {
	Store    *Store
	Sources  []Source
	Library  Library
	Admitter Admitter
	// MaxPages bounds each source per run (default 4).
	MaxPages int
	// Redact scrubs source error text (for example credentials in URLs).
	Redact func(string) string
	// RequireApproval holds eligible, in-budget candidates as
	// awaiting_approval unless the operator approved them.
	RequireApproval bool
}

type SourceResult struct {
	Source  string `json:"source"`
	Items   int    `json:"items"`
	Invalid int    `json:"invalid"`
	Error   string `json:"error,omitempty"`
}

type Report struct {
	RunID     int64           `json:"run_id,omitempty"`
	At        int64           `json:"at"`
	Preview   bool            `json:"preview"`
	Sources   []SourceResult  `json:"sources"`
	Unique    int             `json:"unique_candidates"`
	Counts    map[Outcome]int `json:"counts"`
	Decisions []Decision      `json:"decisions"`
}

func bestRank(c Candidate) int {
	best := math.MaxInt
	for _, p := range c.Sources {
		best = min(best, p.Rank)
	}
	return best
}

// gather fetches every source (bounded) and merges candidates by TMDB ID.
// The first source to report a title supplies its fields; later sources
// only fill blanks. One source failing never hides another's results.
func (e *Engine) gather(ctx context.Context) ([]Candidate, []SourceResult) {
	pages := e.MaxPages
	if pages <= 0 {
		pages = 4
	}
	merged := map[string]*Candidate{}
	var order []string
	var results []SourceResult
	for _, src := range e.Sources {
		res := SourceResult{Source: src.Key()}
		rank := 0
		limit := pages
		if pl, ok := src.(PageLimiter); ok {
			limit = min(max(pl.PageLimit(), 1), MaxSourcePages)
		}
		for page := range limit {
			items, more, err := src.Fetch(ctx, page)
			if err != nil {
				msg := err.Error()
				if e.Redact != nil {
					msg = e.Redact(msg)
				}
				res.Error = msg
				break
			}
			for _, it := range items {
				rank++
				if it.Validate() != nil {
					res.Invalid++
					continue
				}
				res.Items++
				k := it.Key()
				c, ok := merged[k]
				if !ok {
					cp := it
					cp.Sources = nil
					merged[k] = &cp
					order = append(order, k)
					c = &cp
				} else {
					fill(c, it)
				}
				if !slices.ContainsFunc(c.Sources, func(p Provenance) bool { return p.Source == src.Key() }) {
					c.Sources = append(c.Sources, Provenance{Source: src.Key(), Rank: rank})
				}
			}
			if !more {
				break
			}
		}
		results = append(results, res)
	}
	out := make([]Candidate, 0, len(order))
	for _, k := range order {
		out = append(out, *merged[k])
	}
	slices.SortStableFunc(out, func(a, b Candidate) int {
		if c := cmp.Compare(bestRank(a), bestRank(b)); c != 0 {
			return c
		}
		if c := cmp.Compare(len(b.Sources), len(a.Sources)); c != 0 {
			return c
		}
		if c := cmp.Compare(b.Popularity, a.Popularity); c != 0 {
			return c
		}
		if c := strings.Compare(string(a.Media), string(b.Media)); c != 0 {
			return c
		}
		return cmp.Compare(a.TMDBID, b.TMDBID)
	})
	return out, results
}

func fill(dst *Candidate, src Candidate) {
	if dst.IMDbID == "" {
		dst.IMDbID = src.IMDbID
	}
	if dst.TVDBID == 0 {
		dst.TVDBID = src.TVDBID
	}
	if dst.Year == 0 {
		dst.Year = src.Year
	}
	if dst.ReleaseDate == "" {
		dst.ReleaseDate = src.ReleaseDate
	}
	if dst.Rating == 0 {
		dst.Rating, dst.Votes = src.Rating, src.Votes
	}
	if dst.Language == "" {
		dst.Language = src.Language
	}
	if len(dst.Genres) == 0 {
		dst.Genres = src.Genres
	}
	dst.Popularity = max(dst.Popularity, src.Popularity)
}

// Run executes discovery. With preview set it writes nothing (no candidate
// ingestion, no admissions, no run record) and reports would_admit.
func (e *Engine) Run(ctx context.Context, preview bool, now time.Time) (Report, error) {
	rep := Report{At: now.UnixMilli(), Preview: preview, Counts: map[Outcome]int{}, Decisions: []Decision{}}
	if e.Store == nil || e.Library == nil || (!preview && e.Admitter == nil) {
		return rep, errors.New("discovery engine is not fully configured")
	}
	cands, results := e.gather(ctx)
	rep.Sources, rep.Unique = results, len(cands)
	if !preview {
		if err := e.Store.ingest(ctx, cands, now); err != nil {
			return rep, err
		}
	}
	all, err := e.Store.Rules(ctx)
	if err != nil {
		return rep, err
	}
	var rules []Rule
	for _, r := range all {
		if r.Enabled {
			rules = append(rules, r)
		}
	}
	slices.SortStableFunc(rules, func(a, b Rule) int {
		if a.Priority != b.Priority {
			return a.Priority - b.Priority
		}
		return strings.Compare(a.Key, b.Key)
	})
	goals, err := e.Store.Goals(ctx)
	if err != nil {
		return rep, err
	}
	day, week, total, err := e.Store.admissionCounts(ctx, now)
	if err != nil {
		return rep, err
	}
	movieCount, seriesCount, err := e.Library.CatalogCounts(ctx)
	if err != nil {
		return rep, err
	}
	for _, c := range cands {
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		d := Decision{Media: c.Media, TMDBID: c.TMDBID, Title: c.Title, Year: c.Year, Sources: c.Sources}
		decide := func(o Outcome, reason string) {
			d.Outcome, d.Reason = o, reason
			rep.Counts[o]++
			rep.Decisions = append(rep.Decisions, d)
		}
		if reason, ok, err := e.Store.exclusion(ctx, c.Media, c.TMDBID); err != nil {
			return rep, err
		} else if ok {
			decide(Excluded, "excluded by operator: "+reason)
			continue
		}
		present, removed, err := e.Library.CatalogMembership(ctx, string(c.Media), c.TMDBID)
		if err != nil {
			return rep, err
		}
		if present {
			decide(AlreadyPresent, "already in the library")
			continue
		}
		if removed {
			decide(Excluded, "removed from the library by the operator; not re-added automatically")
			continue
		}
		if was, err := e.Store.admitted(ctx, c.Media, c.TMDBID); err != nil {
			return rep, err
		} else if was {
			decide(Excluded, "admitted before; not re-added automatically")
			continue
		}
		var rule *Rule
		firstReason := ""
		for i := range rules {
			if why := rules[i].Eligible(c); why == "" {
				rule = &rules[i]
				break
			} else if firstReason == "" && rules[i].Media == c.Media {
				firstReason = fmt.Sprintf("%s: %s", rules[i].Key, why)
			}
		}
		if rule == nil {
			if firstReason == "" {
				firstReason = "no enabled rule for " + string(c.Media)
			}
			decide(Ineligible, firstReason)
			continue
		}
		d.Rule = rule.Key
		switch {
		case day[rule.Key] >= rule.MaxPerDay:
			decide(Deferred, fmt.Sprintf("rule %s daily budget (%d) reached", rule.Key, rule.MaxPerDay))
			continue
		case week[rule.Key] >= rule.MaxPerWeek:
			decide(Deferred, fmt.Sprintf("rule %s weekly budget (%d) reached", rule.Key, rule.MaxPerWeek))
			continue
		case goals.MaxAdmitsPerDay > 0 && total >= goals.MaxAdmitsPerDay:
			decide(Deferred, fmt.Sprintf("global daily admission limit (%d) reached", goals.MaxAdmitsPerDay))
			continue
		case c.Media == Movie && goals.MaxMovies > 0 && movieCount >= goals.MaxMovies:
			decide(Deferred, fmt.Sprintf("library goal of %d movies reached", goals.MaxMovies))
			continue
		case c.Media == Series && goals.MaxSeries > 0 && seriesCount >= goals.MaxSeries:
			decide(Deferred, fmt.Sprintf("library goal of %d series reached", goals.MaxSeries))
			continue
		}
		approved := false
		if e.RequireApproval {
			if approved, err = e.Store.approved(ctx, c.Media, c.TMDBID); err != nil {
				return rep, err
			}
		}
		if e.RequireApproval && !approved {
			// Counted against local budgets so proposals never exceed
			// what could be admitted today.
			decide(Awaiting, "eligible under "+rule.Key+"; waiting for operator approval")
		} else if preview {
			decide(WouldAdmit, "eligible under "+rule.Key)
		} else {
			if err := e.Admitter.Admit(ctx, c, *rule, now); err != nil {
				msg := err.Error()
				if e.Redact != nil {
					msg = e.Redact(msg)
				}
				decide(Failed, msg)
				continue
			}
			if err := e.Store.recordAdmission(ctx, c, rule.Key, now); err != nil {
				return rep, err
			}
			decide(Admitted, "admitted under "+rule.Key)
		}
		day[rule.Key]++
		week[rule.Key]++
		total++
		if c.Media == Movie {
			movieCount++
		} else {
			seriesCount++
		}
	}
	if !preview {
		id, err := e.Store.saveRun(ctx, rep, now)
		if err != nil {
			return rep, err
		}
		rep.RunID = id
	}
	return rep, nil
}
