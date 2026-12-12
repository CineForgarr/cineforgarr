// Package insight summarizes the library and points out what needs
// attention: upgrade gaps, unverified quality, incomplete series and titles
// that cannot progress. It only reads; every finding links to a place where
// the operator can act.
package insight

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/release"
)

type Library interface {
	MovieSummaries(context.Context, time.Time) ([]acquire.MovieSummary, error)
	SeriesSummaries(context.Context, time.Time) ([]acquire.SeriesSummary, error)
	Profiles(context.Context) ([]release.Profile, error)
}

// Item is one title a finding refers to.
type Item struct {
	Media  string `json:"media"`
	TMDBID int64  `json:"tmdb_id"`
	Title  string `json:"title"`
	Detail string `json:"detail,omitempty"`
}

type Severity string

const (
	Info      Severity = "info"
	Attention Severity = "attention"
	Problem   Severity = "problem"
)

type Finding struct {
	Key      string   `json:"key"`
	Severity Severity `json:"severity"`
	Title    string   `json:"title"`
	Detail   string   `json:"detail"`
	Action   string   `json:"action"`
	Count    int      `json:"count"`
	Items    []Item   `json:"items"`
}

type Bucket struct {
	Key   string `json:"key"`
	Count int    `json:"count"`
}

type Report struct {
	At            int64     `json:"at"`
	Movies        int       `json:"movies"`
	Series        int       `json:"series"`
	MovieStatus   []Bucket  `json:"movie_status"`
	Quality       []Bucket  `json:"quality"`
	Roots         []Bucket  `json:"roots"`
	Profiles      []Bucket  `json:"profiles"`
	EpisodesAired int       `json:"episodes_aired"`
	EpisodesHeld  int       `json:"episodes_available"`
	Findings      []Finding `json:"findings"`
}

// maxItems bounds the titles listed per finding; Count is always complete.
const maxItems = 50

func buckets(m map[string]int) []Bucket {
	out := make([]Bucket, 0, len(m))
	for k, v := range m {
		out = append(out, Bucket{Key: k, Count: v})
	}
	slices.SortFunc(out, func(a, b Bucket) int {
		if c := cmp.Compare(b.Count, a.Count); c != 0 {
			return c
		}
		return cmp.Compare(a.Key, b.Key)
	})
	return out
}

type collector struct {
	f Finding
}

func (c *collector) add(it Item) {
	c.f.Count++
	if len(c.f.Items) < maxItems {
		c.f.Items = append(c.f.Items, it)
	}
}

func Analyze(ctx context.Context, lib Library, now time.Time) (Report, error) {
	rep := Report{At: now.UnixMilli(), Findings: []Finding{}}
	ms, err := lib.MovieSummaries(ctx, now)
	if err != nil {
		return rep, err
	}
	ss, err := lib.SeriesSummaries(ctx, now)
	if err != nil {
		return rep, err
	}
	ps, err := lib.Profiles(ctx)
	if err != nil {
		return rep, err
	}
	profiles := map[string]release.Profile{}
	for _, p := range ps {
		profiles[p.Key] = p
	}
	status, quality, roots, profUse := map[string]int{}, map[string]int{}, map[string]int{}, map[string]int{}
	upgrade := &collector{Finding{Key: "below_cutoff", Severity: Attention, Title: "Below the quality you asked for",
		Detail: "These available movies have verified resolution below their profile's upgrade cutoff.", Action: "Review the movie and its quality evidence."}}
	unverified := &collector{Finding{Key: "unverified_quality", Severity: Info, Title: "Quality not verified",
		Detail: "The resolution comes from the release name only. Upgrades are not considered until it is verified by probing the file.", Action: "Run a media probe when one is configured."}}
	noProfile := &collector{Finding{Key: "missing_profile", Severity: Problem, Title: "Profile no longer exists",
		Detail: "These titles point at a quality profile that was deleted, so they cannot be searched.", Action: "Choose a profile on the title's page."}}
	missing := &collector{Finding{Key: "missing_files", Severity: Problem, Title: "Files missing from storage",
		Detail: "A file was recorded for these movies but storage no longer reports it.", Action: "Check storage health, then re-request from the movie's page."}}
	unmonitoredWanted := &collector{Finding{Key: "unmonitored_without_file", Severity: Info, Title: "Not monitored and not held",
		Detail: "Nothing will happen to these movies: they have no file and are not monitored.", Action: "Monitor them, or remove them to keep the library tidy."}}
	for _, m := range ms {
		rep.Movies++
		status[m.Status]++
		roots[m.Root]++
		profUse[m.Profile]++
		item := Item{Media: "movie", TMDBID: m.TMDBID, Title: m.Title}
		p, ok := profiles[m.Profile]
		if !ok {
			noProfile.add(item)
		}
		switch m.Status {
		case "missing":
			missing.add(item)
		case "unmonitored":
			if m.Asset == "" {
				unmonitoredWanted.add(item)
			}
		}
		if m.Asset == "" || m.Quality == "" {
			continue
		}
		quality[m.Quality]++
		if m.QualityProof != "verified" {
			unverified.add(Item{Media: "movie", TMDBID: m.TMDBID, Title: m.Title, Detail: "advertised " + m.Quality})
		}
		if ok && m.Availability == "available" && m.QualityProof == "verified" && p.CutoffStatus(m.Quality) == "below" {
			upgrade.add(Item{Media: "movie", TMDBID: m.TMDBID, Title: m.Title, Detail: fmt.Sprintf("%s, cutoff %s", m.Quality, p.UpgradeCutoff)})
		}
	}
	gaps := &collector{Finding{Key: "series_gaps", Severity: Attention, Title: "Series without confirmed coverage",
		Detail: "Some aired episodes have no confirmed available asset. This does not establish that an asset is missing.", Action: "Open the series to review episode evidence and monitoring."}}
	for _, s := range ss {
		rep.Series++
		roots[s.Root]++
		if s.Profile != "" {
			profUse[s.Profile]++
			if _, ok := profiles[s.Profile]; !ok {
				noProfile.add(Item{Media: "series", TMDBID: s.TMDBID, Title: s.Title})
			}
		}
		rep.EpisodesAired += s.Aired
		rep.EpisodesHeld += s.AiredAvailable
		if s.Aired > s.AiredAvailable {
			gaps.add(Item{Media: "series", TMDBID: s.TMDBID, Title: s.Title, Detail: fmt.Sprintf("%d of %d aired episodes confirmed available", s.AiredAvailable, s.Aired)})
		}
	}
	rep.MovieStatus, rep.Quality, rep.Roots, rep.Profiles = buckets(status), buckets(quality), buckets(roots), buckets(profUse)
	for _, c := range []*collector{noProfile, missing, upgrade, gaps, unverified, unmonitoredWanted} {
		if c.f.Count > 0 {
			rep.Findings = append(rep.Findings, c.f)
		}
	}
	// Problems first, then attention, then information; stable otherwise.
	order := map[Severity]int{Problem: 0, Attention: 1, Info: 2}
	slices.SortStableFunc(rep.Findings, func(a, b Finding) int { return cmp.Compare(order[a.Severity], order[b.Severity]) })
	return rep, nil
}
