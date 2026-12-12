// Package discovery finds titles worth adding and decides, with an
// explanation, whether each one is admitted to the library.
//
// The stages are deliberately separate:
//
//	discovery  – sources report candidates; they are deduplicated by TMDB ID
//	             and keep per-source provenance;
//	eligibility – rules decide whether a candidate fits (rating, votes, year,
//	             genres, language, sources);
//	admission  – budgets and library goals decide whether an eligible
//	             candidate is added now, later, or not at all;
//	acquisition – handled elsewhere: admission only adds a monitored title,
//	             and the scheduler's backlog does the rest.
//
// A preview runs every stage and writes nothing.
package discovery

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

type Media string

const (
	Movie  Media = "movie"
	Series Media = "series"
)

// Candidate is a normalized title reported by a source.
type Candidate struct {
	Media       Media    `json:"media"`
	TMDBID      int64    `json:"tmdb_id"`
	IMDbID      string   `json:"imdb_id,omitempty"`
	TVDBID      int64    `json:"tvdb_id,omitempty"`
	Title       string   `json:"title"`
	Year        int      `json:"year,omitempty"`
	ReleaseDate string   `json:"release_date,omitempty"`
	Rating      float64  `json:"rating,omitempty"` // 0..10
	Votes       int      `json:"votes,omitempty"`
	Popularity  float64  `json:"popularity,omitempty"`
	Genres      []string `json:"genres,omitempty"`
	Language    string   `json:"language,omitempty"`
	// Poster is a TMDB image path such as "/abc123.jpg" (never a URL); the
	// browser loads it from image.tmdb.org only when TMDB is really connected.
	Poster string `json:"poster,omitempty"`
	// Filled by the engine.
	Sources []Provenance `json:"sources,omitempty"`
}

type Provenance struct {
	Source string `json:"source"`
	Rank   int    `json:"rank"`
}

var imdbPattern = regexp.MustCompile(`^tt[0-9]{7,10}$`)

var posterPattern = regexp.MustCompile(`^/[A-Za-z0-9_-]{4,80}\.(jpg|jpeg|png|webp)$`)

// PosterPath returns p when it is a plain TMDB image path, else "".
func PosterPath(p string) string {
	if posterPattern.MatchString(p) {
		return p
	}
	return ""
}

func (c Candidate) Validate() error {
	if c.Media != Movie && c.Media != Series {
		return errors.New("candidate media must be movie or series")
	}
	if c.TMDBID < 1 || c.TMDBID > 1<<31-1 {
		return errors.New("candidate needs a valid TMDB ID")
	}
	if c.IMDbID != "" && !imdbPattern.MatchString(c.IMDbID) {
		return errors.New("invalid IMDb ID")
	}
	if c.Poster != "" && PosterPath(c.Poster) == "" {
		return errors.New("invalid poster path")
	}
	if strings.TrimSpace(c.Title) == "" || len(c.Title) > 300 || c.Rating < 0 || c.Rating > 10 || c.Votes < 0 || len(c.Genres) > 20 {
		return errors.New("candidate fields out of bounds")
	}
	return nil
}

func (c Candidate) Key() string { return fmt.Sprintf("%s:%d", c.Media, c.TMDBID) }

// Rule describes which candidates are eligible and how many may be admitted.
type Rule struct {
	Key           string   `json:"key"`
	Label         string   `json:"label"`
	Media         Media    `json:"media"`
	Enabled       bool     `json:"enabled"`
	Priority      int      `json:"priority"` // lower is evaluated first
	Sources       []string `json:"sources,omitempty"`
	MinRating     float64  `json:"min_rating,omitempty"`
	MinVotes      int      `json:"min_votes,omitempty"`
	YearFrom      int      `json:"year_from,omitempty"`
	YearTo        int      `json:"year_to,omitempty"`
	IncludeGenres []string `json:"include_genres,omitempty"`
	ExcludeGenres []string `json:"exclude_genres,omitempty"`
	Languages     []string `json:"languages,omitempty"`
	// Admission budgets (0 = no admissions).
	MaxPerDay  int `json:"max_per_day"`
	MaxPerWeek int `json:"max_per_week"`
	// Where admitted titles go.
	Profile string `json:"profile"`
	Root    string `json:"root"`
	// SeriesMonitor is the monitoring mode for admitted series
	// ("future" by default so discovery never floods the backlog).
	SeriesMonitor string `json:"series_monitor,omitempty"`
}

var keyPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// Validate bounds library goals; zero means no limit.
func (g Goals) Validate() error {
	if g.MaxMovies < 0 || g.MaxSeries < 0 || g.MaxAdmitsPerDay < 0 || g.MaxAdmitsPerDay > 1000 {
		return errors.New("goals out of range")
	}
	return nil
}

func (r Rule) Validate() error {
	if !keyPattern.MatchString(r.Key) || strings.TrimSpace(r.Label) == "" || len(r.Label) > 120 {
		return errors.New("rule needs a key and label")
	}
	if r.Media != Movie && r.Media != Series {
		return errors.New("rule media must be movie or series")
	}
	if r.Priority < 1 || r.Priority > 100 || r.MinRating < 0 || r.MinRating > 10 || r.MinVotes < 0 {
		return errors.New("rule priority or thresholds out of range")
	}
	if r.YearFrom < 0 || r.YearTo < 0 || (r.YearTo > 0 && r.YearFrom > r.YearTo) {
		return errors.New("rule year range invalid")
	}
	if r.MaxPerDay < 0 || r.MaxPerWeek < 0 || r.MaxPerDay > 500 || r.MaxPerWeek > 2000 {
		return errors.New("rule budgets out of range")
	}
	if !keyPattern.MatchString(r.Profile) || !keyPattern.MatchString(r.Root) {
		return errors.New("rule needs a profile and root")
	}
	switch r.SeriesMonitor {
	case "", "future", "all", "missing", "none":
	default:
		return errors.New("series monitor must be future, all, missing or none")
	}
	if len(r.Sources)+len(r.IncludeGenres)+len(r.ExcludeGenres)+len(r.Languages) > 100 {
		return errors.New("rule lists too long")
	}
	return nil
}

func foldContains(list []string, v string) bool {
	return slices.ContainsFunc(list, func(s string) bool { return strings.EqualFold(s, v) })
}

// Eligible returns "" when c satisfies r, otherwise the first failing check.
func (r Rule) Eligible(c Candidate) string {
	switch {
	case c.Media != r.Media:
		return "different media type"
	case len(r.Sources) > 0 && !slices.ContainsFunc(c.Sources, func(p Provenance) bool { return slices.Contains(r.Sources, p.Source) }):
		return "not reported by a selected source"
	case r.MinRating > 0 && c.Rating < r.MinRating:
		return fmt.Sprintf("rating %.1f below %.1f", c.Rating, r.MinRating)
	case r.MinVotes > 0 && c.Votes < r.MinVotes:
		return fmt.Sprintf("%d votes below %d", c.Votes, r.MinVotes)
	case r.YearFrom > 0 && (c.Year == 0 || c.Year < r.YearFrom):
		return fmt.Sprintf("year %d before %d", c.Year, r.YearFrom)
	case r.YearTo > 0 && (c.Year == 0 || c.Year > r.YearTo):
		return fmt.Sprintf("year %d after %d", c.Year, r.YearTo)
	case len(r.Languages) > 0 && !foldContains(r.Languages, c.Language):
		return fmt.Sprintf("language %q not selected", c.Language)
	}
	for _, g := range c.Genres {
		if foldContains(r.ExcludeGenres, g) {
			return fmt.Sprintf("excluded genre %q", g)
		}
	}
	if len(r.IncludeGenres) > 0 && !slices.ContainsFunc(c.Genres, func(g string) bool { return foldContains(r.IncludeGenres, g) }) {
		return "no selected genre"
	}
	return ""
}

// Goals cap the library as a whole. Zero means no cap.
type Goals struct {
	MaxMovies       int `json:"max_movies"`
	MaxSeries       int `json:"max_series"`
	MaxAdmitsPerDay int `json:"max_admissions_per_day"`
}

type Outcome string

const (
	Admitted       Outcome = "admitted"
	WouldAdmit     Outcome = "would_admit" // preview
	Ineligible     Outcome = "ineligible"
	AlreadyPresent Outcome = "already_present"
	Excluded       Outcome = "excluded"
	Deferred       Outcome = "deferred" // eligible, budget or goal reached
	Failed         Outcome = "admission_failed"
	// Awaiting means eligible and within budget, but the operator must
	// approve it first (Autopilot assisted mode).
	Awaiting Outcome = "awaiting_approval"
)

type Decision struct {
	Media   Media        `json:"media"`
	TMDBID  int64        `json:"tmdb_id"`
	Title   string       `json:"title"`
	Year    int          `json:"year,omitempty"`
	Rule    string       `json:"rule,omitempty"`
	Outcome Outcome      `json:"outcome"`
	Reason  string       `json:"reason"`
	Sources []Provenance `json:"sources"`
}
