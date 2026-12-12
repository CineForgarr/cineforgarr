package discovery

import (
	"errors"
	"regexp"
	"slices"
	"strings"
)

// FeedKind names a supported (or explicitly unsupported) feed shape. The
// adapters live in package feeds; this package only stores and validates.
type FeedKind string

const (
	FeedTMDBTrending  FeedKind = "tmdb.trending"
	FeedTMDBChart     FeedKind = "tmdb.chart"
	FeedTMDBList      FeedKind = "tmdb.list"
	FeedService       FeedKind = "service"
	FeedCurator       FeedKind = "curator"
	FeedTraktChart    FeedKind = "trakt.chart"
	FeedTraktList     FeedKind = "trakt.list"
	FeedSimklTrending FeedKind = "simkl.trending"
	FeedMDBList       FeedKind = "mdblist.list"
)

// Feed is a subscription to an external catalog. Syncing a feed only reports
// candidates; the generated rule decides eligibility and budgets. Disabling
// or deleting a feed never removes titles that it helped add.
type Feed struct {
	Key     string     `json:"key"`
	Kind    FeedKind   `json:"kind"`
	Label   string     `json:"label"`
	Media   Media      `json:"media"`
	Enabled bool       `json:"enabled"`
	Params  FeedParams `json:"params"`
	// MaxItems bounds how many titles one sync reads.
	MaxItems int `json:"max_items"`
	// Per-source admission settings, copied into the feed's rule.
	MaxPerDay     int     `json:"max_per_day"`
	MaxPerWeek    int     `json:"max_per_week"`
	SeriesMonitor string  `json:"series_monitor,omitempty"`
	MinRating     float64 `json:"min_rating,omitempty"`
	// Origin records why the feed exists: "service", "curator", "url",
	// "feed" or "preset:<key>@<version>".
	Origin    string `json:"origin"`
	CreatedAt int64  `json:"created_at"`
}

type FeedParams struct {
	Window     string `json:"window,omitempty"`
	Chart      string `json:"chart,omitempty"`
	Region     string `json:"region,omitempty"`
	Service    string `json:"service,omitempty"`
	ListID     string `json:"list_id,omitempty"`
	User       string `json:"user,omitempty"`
	Collection string `json:"collection,omitempty"`
	URL        string `json:"url,omitempty"`
}

// SourceKey is the provenance name the feed's candidates carry.
func (f Feed) SourceKey() string { return "feed:" + f.Key }

// RuleKey is the generated rule that admits this feed's candidates.
func (f Feed) RuleKey() string { return "src-" + f.Key }

var (
	feedKeyPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,47}$`)
	slugPattern    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,99}$`)
	regionPattern  = regexp.MustCompile(`^[A-Z]{2}$`)
	numericPattern = regexp.MustCompile(`^[1-9][0-9]{0,9}$`)
	originPattern  = regexp.MustCompile(`^(service|curator|url|feed|preset:[a-z0-9-]{1,32}@[1-9][0-9]{0,3})$`)
)

const (
	MinFeedItems     = 20
	MaxFeedItems     = 200
	DefaultFeedItems = 60
)

func oneOf(v string, allowed ...string) bool { return slices.Contains(allowed, v) }

// Validate checks the stored shape. Whether a kind can run is decided by
// the feeds runtime (credentials, network approval, verified contracts).
func (f Feed) Validate() error {
	if !feedKeyPattern.MatchString(f.Key) {
		return errors.New("feed key must be 1-48 lowercase letters, digits or hyphens")
	}
	if l := strings.TrimSpace(f.Label); l == "" || l != f.Label || len(l) > 120 {
		return errors.New("feed needs a label")
	}
	if f.Media != Movie && f.Media != Series {
		return errors.New("feed media must be movie or series")
	}
	if f.MaxItems < MinFeedItems || f.MaxItems > MaxFeedItems {
		return errors.New("feed size must be between 20 and 200 titles per sync")
	}
	if f.MaxPerDay < 0 || f.MaxPerDay > 50 || f.MaxPerWeek < 0 || f.MaxPerWeek > 200 || (f.MaxPerWeek > 0 && f.MaxPerDay > f.MaxPerWeek) {
		return errors.New("feed limits must be 0-50 a day and 0-200 a week, with the daily limit not above the weekly one")
	}
	if f.MinRating < 0 || f.MinRating > 10 {
		return errors.New("minimum rating must be 0-10")
	}
	if !oneOf(f.SeriesMonitor, "", "future", "all", "missing", "none") {
		return errors.New("series monitoring must be future, all, missing or none")
	}
	if !originPattern.MatchString(f.Origin) {
		return errors.New("feed origin is invalid")
	}
	p := f.Params
	if p.Region != "" && !regionPattern.MatchString(p.Region) {
		return errors.New("region must be a two-letter country code such as US")
	}
	if len(p.URL) > 300 || strings.ContainsAny(p.URL, " \r\n") {
		return errors.New("feed URL is invalid")
	}
	movie := f.Media == Movie
	switch f.Kind {
	case FeedTMDBTrending, FeedTraktChart:
		if f.Kind == FeedTMDBTrending && !oneOf(p.Window, "day", "week") {
			return errors.New("TMDB trending needs a day or week window")
		}
		if f.Kind == FeedTraktChart && !oneOf(p.Chart, "trending", "popular", "anticipated") {
			return errors.New("Trakt chart must be trending, popular or anticipated")
		}
	case FeedTMDBChart:
		if (movie && !oneOf(p.Chart, "popular", "top_rated", "upcoming", "now_playing")) ||
			(!movie && !oneOf(p.Chart, "popular", "top_rated", "airing_today", "on_the_air")) {
			return errors.New("unsupported TMDB chart for this media")
		}
	case FeedTMDBList:
		if !numericPattern.MatchString(p.ListID) {
			return errors.New("TMDB list ID must be a number")
		}
	case FeedService:
		if !feedKeyPattern.MatchString(p.Service) || !regionPattern.MatchString(p.Region) {
			return errors.New("streaming service feeds need a service and a region")
		}
	case FeedCurator:
		if !feedKeyPattern.MatchString(p.Collection) {
			return errors.New("curator feeds need a collection")
		}
	case FeedTraktList:
		if !slugPattern.MatchString(p.ListID) || (p.User != "" && !slugPattern.MatchString(p.User)) {
			return errors.New("Trakt list needs a list ID or slug")
		}
	case FeedMDBList:
		if !slugPattern.MatchString(p.ListID) || (p.User != "" && !slugPattern.MatchString(p.User)) ||
			(p.User == "" && !numericPattern.MatchString(p.ListID)) {
			return errors.New("MDBList list needs a numeric list ID or a user and list slug")
		}
	case FeedSimklTrending:
		if !oneOf(p.Window, "today", "week", "month") {
			return errors.New("Simkl trending needs a today, week or month window")
		}
	default:
		return errors.New("unknown feed kind")
	}
	return nil
}

// Rule builds the generated rule for this feed. Feeds only reach the library
// through it, so the rule's budgets bound what a feed can add.
func (f Feed) Rule(profile, root string, priority int) Rule {
	r := Rule{Key: f.RuleKey(), Label: f.Label, Media: f.Media, Enabled: f.Enabled, Priority: priority,
		Sources: []string{f.SourceKey()}, MinRating: f.MinRating, MaxPerDay: f.MaxPerDay, MaxPerWeek: f.MaxPerWeek,
		Profile: profile, Root: root}
	if f.Media == Series {
		r.SeriesMonitor = f.SeriesMonitor
		if r.SeriesMonitor == "" {
			r.SeriesMonitor = "future"
		}
	}
	return r
}
