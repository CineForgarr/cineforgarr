// Package librarypreset defines ready-made, versioned library presets. A
// preset is a complete starting point: a release policy (quality profile),
// a storage preference, a set of feeds with bounded per-source limits and
// library goals. Presets never contain credentials, paths or hostnames.
//
// Applying a preset writes its profile and a discovery plan; it does not
// change the Autopilot mode, so Manual and Assisted keep asking before
// anything is added.
package librarypreset

import (
	"errors"
	"slices"
	"strings"

	"github.com/cineforgarr/cineforgarr/next/internal/discovery"
	"github.com/cineforgarr/cineforgarr/next/internal/feeds"
	"github.com/cineforgarr/cineforgarr/next/internal/release"
)

// Seed is one feed a preset subscribes to.
type Seed struct {
	// Option is a feeds.FeedOptions key, or "curator:<collection>".
	Option        string  `json:"option"`
	PerDay        int     `json:"per_day"`
	PerWeek       int     `json:"per_week"`
	MinRating     float64 `json:"min_rating,omitempty"`
	SeriesMonitor string  `json:"series_monitor,omitempty"`
	MaxItems      int     `json:"max_items,omitempty"`
}

// Preset is a versioned library preset.
type Preset struct {
	Key         string          `json:"key"`
	Version     int             `json:"version"`
	Label       string          `json:"label"`
	Tagline     string          `json:"tagline"`
	Description string          `json:"description"`
	Recommended bool            `json:"recommended"`
	Highlights  []string        `json:"highlights"`
	Profile     release.Profile `json:"profile"`
	// Storage lists storage kinds in order of preference.
	Storage []string        `json:"storage_preference"`
	Seeds   []Seed          `json:"feeds"`
	Goals   discovery.Goals `json:"goals"`
	// UsesServices means the preset builds on the operator's chosen
	// streaming services.
	UsesServices bool `json:"uses_services"`
}

// Rejections common to every preset: cam, telesync, DVD sources and 3D.
var (
	rejectedSources = []string{"cam", "telesync", "dvd"}
	rejectedTerms   = []string{"3d", "hsbs", "half sbs", "hou", "half ou"}
	revisions       = []string{"proper", "repack"}
)

var presets = []Preset{
	{Key: "founder", Version: 1, Label: "Founder", Recommended: true,
		Tagline:     "High-quality 1080p first, virtual storage first.",
		Description: "The owner's library: high-quality 1080p from Blu-ray and web sources, then 4K when no 1080p exists, then 720p as a last resort. English releases are preferred and dual-audio releases are allowed. Cam, telesync, DVD and 3D releases are refused. A 720p copy is upgraded when 1080p or 4K appears; 1080p and 4K copies are never replaced.",
		Highlights:  []string{"1080p HQ → 2160p → 720p", "English preferred · English DUAL allowed", "Rejects CAM, TS, DVD and 3D", "Virtual storage first"},
		Profile: release.Profile{Key: "founder-hq", Label: "Founder 1080p HQ", AllowUpgrades: true, UpgradeCutoff: "2160p",
			Selection: release.Preferences{QualityFallback: []string{"1080p", "2160p", "720p"}, Sources: []string{"bluray", "web-dl", "remux", "webrip"},
				Languages: []string{"en"}, RejectedSources: rejectedSources, RejectedTerms: rejectedTerms, Revisions: revisions}},
		Storage: []string{"virtual", "physical"},
		Seeds: []Seed{{Option: "tmdb-trending-movies", PerDay: 3, PerWeek: 10, MinRating: 6.5}, {Option: "tmdb-top-movies", PerDay: 2, PerWeek: 6, MinRating: 7.5},
			{Option: "tmdb-trending-series", PerDay: 1, PerWeek: 3, MinRating: 7}, {Option: "curator:prestige-drama-series", PerDay: 1, PerWeek: 2}},
		Goals: discovery.Goals{MaxAdmitsPerDay: 8, MaxMovies: 400, MaxSeries: 60}},
	{Key: "family", Version: 1, Label: "Family",
		Tagline:     "Family films and kids' series, nothing scary.",
		Description: "Well-rated family and animated films plus kids' series, in 1080p with 720p as a fallback. Horror is excluded from the family collection. Cam, telesync, DVD and 3D releases are refused.",
		Highlights:  []string{"1080p → 720p", "Family, animation and kids", "No horror in family picks", "Small daily limits"},
		Profile: release.Profile{Key: "family-1080p", Label: "Family 1080p", AllowUpgrades: true, UpgradeCutoff: "1080p",
			Selection: release.Preferences{QualityFallback: []string{"1080p", "720p"}, Sources: []string{"web-dl", "bluray", "webrip"},
				Languages: []string{"en"}, RejectedSources: rejectedSources, RejectedTerms: rejectedTerms, Revisions: revisions}},
		Storage: []string{"virtual", "physical"},
		Seeds: []Seed{{Option: "curator:family-night", PerDay: 2, PerWeek: 6}, {Option: "curator:animated-favourites", PerDay: 1, PerWeek: 4},
			{Option: "curator:kids-series", PerDay: 1, PerWeek: 2}},
		Goals: discovery.Goals{MaxAdmitsPerDay: 4, MaxMovies: 200, MaxSeries: 30}},
	{Key: "cinema-4k", Version: 1, Label: "Cinema 4K",
		Tagline:     "The best picture for a 4K screen.",
		Description: "4K with Dolby Vision or HDR when it exists, 1080p otherwise, upgrading to 4K later. Picks acclaimed and top-rated films. Needs a 4K screen and much more storage. Cam, telesync, DVD and 3D releases are refused.",
		Highlights:  []string{"2160p → 1080p", "Dolby Vision / HDR preferred", "Top-rated films", "Large files: tight limits"},
		Profile: release.Profile{Key: "cinema-4k", Label: "Cinema 4K", AllowUpgrades: true, UpgradeCutoff: "2160p",
			Selection: release.Preferences{QualityFallback: []string{"2160p", "1080p"}, Sources: []string{"remux", "bluray", "web-dl"},
				HDR: []string{"dolby-vision", "hdr10+", "hdr10"}, Languages: []string{"en"}, RejectedSources: rejectedSources, RejectedTerms: rejectedTerms, Revisions: revisions}},
		Storage: []string{"virtual", "physical"},
		Seeds: []Seed{{Option: "tmdb-top-movies", PerDay: 2, PerWeek: 5, MinRating: 7.8}, {Option: "curator:acclaimed-dramas", PerDay: 1, PerWeek: 3},
			{Option: "curator:science-fiction", PerDay: 1, PerWeek: 3}},
		Goals: discovery.Goals{MaxAdmitsPerDay: 4, MaxMovies: 250, MaxSeries: 20}},
	{Key: "storage-saver", Version: 1, Label: "Storage saver",
		Tagline:     "Small files, steady growth.",
		Description: "720p in efficient HEVC, never larger than 4 GB, with 1080p only when no 720p exists. No upgrades, so nothing is downloaded twice. Popular titles only, at a slow pace. Cam, telesync, DVD and 3D releases are refused.",
		Highlights:  []string{"720p → 1080p, max 4 GB", "HEVC preferred", "No upgrades", "2–3 titles a day"},
		Profile: release.Profile{Key: "storage-saver-720p", Label: "Storage saver 720p",
			Selection: release.Preferences{QualityFallback: []string{"720p", "1080p"}, Codecs: []string{"hevc"}, Sources: []string{"web-dl", "webrip"},
				MaxSizeBytes: 4 << 30, Languages: []string{"en"}, RejectedSources: rejectedSources, RejectedTerms: rejectedTerms}},
		Storage: []string{"virtual", "physical"},
		Seeds:   []Seed{{Option: "tmdb-popular-movies", PerDay: 2, PerWeek: 6, MinRating: 6.8}, {Option: "tmdb-popular-series", PerDay: 1, PerWeek: 2, MinRating: 7.5}},
		Goals:   discovery.Goals{MaxAdmitsPerDay: 3, MaxMovies: 150, MaxSeries: 25}},
	{Key: "streaming", Version: 1, Label: "Streaming mirror", UsesServices: true,
		Tagline:     "Keep up with the services you pick.",
		Description: "Follows the streaming services you choose in your region and adds their popular titles in 1080p, falling back to 720p. Turn services on and off at any time; titles already added stay. Cam, telesync, DVD and 3D releases are refused.",
		Highlights:  []string{"Your streaming services", "1080p → 720p", "Regional availability from TMDB", "Bounded daily limits"},
		Profile: release.Profile{Key: "streaming-1080p", Label: "Streaming 1080p", AllowUpgrades: true, UpgradeCutoff: "1080p",
			Selection: release.Preferences{QualityFallback: []string{"1080p", "720p"}, Sources: []string{"web-dl", "webrip", "bluray"},
				Languages: []string{"en"}, RejectedSources: rejectedSources, RejectedTerms: rejectedTerms, Revisions: revisions}},
		Storage: []string{"virtual", "physical"},
		Goals:   discovery.Goals{MaxAdmitsPerDay: 6, MaxMovies: 300, MaxSeries: 40}},
}

// All returns the presets in display order.
func All() []Preset {
	out := slices.Clone(presets)
	for i := range out {
		out[i].Seeds = slices.Clone(out[i].Seeds)
		out[i].Highlights = slices.Clone(out[i].Highlights)
	}
	return out
}

// ByKey finds a preset.
func ByKey(key string) (Preset, bool) {
	i := slices.IndexFunc(presets, func(p Preset) bool { return p.Key == key })
	if i < 0 {
		return Preset{}, false
	}
	return All()[i], true
}

// Origin is the provenance recorded on the preset's feeds.
func (p Preset) Origin() string { return "preset:" + p.Key + "@" + itoa(p.Version) }

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}

// Choices are the operator's inputs when applying a preset.
type Choices struct {
	// Roots maps each media kind to the storage root for admitted titles;
	// the server fills it from the operator's destinations, virtual first.
	Roots map[discovery.Media]string `json:"-"`
	// Region and Services apply to presets that use streaming services.
	Region   string   `json:"region,omitempty"`
	Services []string `json:"services,omitempty"`
}

// SeedFeed builds the feed for one seed.
func (p Preset) SeedFeed(s Seed, now int64) (discovery.Feed, error) {
	f := discovery.Feed{Enabled: true, MaxItems: discovery.DefaultFeedItems, MaxPerDay: s.PerDay, MaxPerWeek: s.PerWeek,
		MinRating: s.MinRating, SeriesMonitor: s.SeriesMonitor, Origin: p.Origin(), CreatedAt: now}
	if s.MaxItems > 0 {
		f.MaxItems = s.MaxItems
	}
	if key, ok := strings.CutPrefix(s.Option, "curator:"); ok {
		c, ok := feeds.CollectionByKey(key)
		if !ok {
			return discovery.Feed{}, errors.New("preset names an unknown collection")
		}
		f.Key, f.Kind, f.Label, f.Media, f.Params = "curator-"+key, discovery.FeedCurator, c.Title, c.Media, discovery.FeedParams{Collection: key}
	} else {
		i := slices.IndexFunc(feeds.FeedOptions(), func(o feeds.FeedOption) bool { return o.Key == s.Option })
		if i < 0 {
			return discovery.Feed{}, errors.New("preset names an unknown feed")
		}
		o := feeds.FeedOptions()[i]
		f.Key, f.Kind, f.Label, f.Media, f.Params = o.Key, o.Kind, o.Label, o.Media, o.Params
	}
	return f, f.Validate()
}

// ServiceFeed builds the feed for one streaming service in a region.
func ServiceFeed(service, region string, media discovery.Media, origin string, perDay, perWeek int, now int64) (discovery.Feed, error) {
	svc, ok := feeds.ServiceByKey(service)
	if !ok {
		return discovery.Feed{}, errors.New("unknown streaming service")
	}
	suffix, noun := "movies", "movies"
	if media == discovery.Series {
		suffix, noun = "series", "series"
	}
	f := discovery.Feed{Key: "svc-" + svc.Key + "-" + strings.ToLower(region) + "-" + suffix, Kind: discovery.FeedService,
		Label: svc.Name + " " + noun + " (" + region + ")", Media: media, Enabled: true, MaxItems: discovery.DefaultFeedItems,
		MaxPerDay: perDay, MaxPerWeek: perWeek, MinRating: 6.5, Params: discovery.FeedParams{Service: svc.Key, Region: region},
		Origin: origin, CreatedAt: now}
	return f, f.Validate()
}

// Plan builds the discovery plan for this preset. Feeds created by other
// presets that this one does not use are disabled (not deleted), so
// switching presets is a clean swap and rollback restores them.
func (p Preset) Plan(existing []discovery.Feed, rules []discovery.Rule, ch Choices, now int64) (discovery.Plan, error) {
	plan := discovery.Plan{Goals: &p.Goals}
	used := map[string]bool{}
	priority := 20
	add := func(f discovery.Feed) error {
		root := ch.Roots[f.Media]
		if root == "" {
			return errors.New("no storage destination is available for new " + string(f.Media) + " titles")
		}
		// Applying a preset resets the feeds it owns to its values; the
		// journal lets rollback restore the operator's previous settings.
		used[f.Key] = true
		plan.Feeds = append(plan.Feeds, f)
		plan.Rules = append(plan.Rules, f.Rule(p.Profile.Key, root, priority))
		priority = min(priority+1, 90)
		return nil
	}
	for _, s := range p.Seeds {
		f, err := p.SeedFeed(s, now)
		if err != nil {
			return discovery.Plan{}, err
		}
		if err := add(f); err != nil {
			return discovery.Plan{}, err
		}
	}
	if p.UsesServices {
		if len(ch.Services) > 0 && !regionOK(ch.Region) {
			return discovery.Plan{}, errors.New("choose a region for your streaming services")
		}
		if len(ch.Services) > 12 {
			return discovery.Plan{}, errors.New("choose at most 12 services")
		}
		for _, s := range ch.Services {
			for _, m := range []discovery.Media{discovery.Movie, discovery.Series} {
				perDay, perWeek := 2, 8
				if m == discovery.Series {
					perDay, perWeek = 1, 3
				}
				f, err := ServiceFeed(s, ch.Region, m, p.Origin(), perDay, perWeek, now)
				if err != nil {
					return discovery.Plan{}, err
				}
				if err := add(f); err != nil {
					return discovery.Plan{}, err
				}
			}
		}
	}
	for _, f := range existing {
		if used[f.Key] || !strings.HasPrefix(f.Origin, "preset:") || !f.Enabled {
			continue
		}
		f.Enabled = false
		plan.Feeds = append(plan.Feeds, f)
		if i := slices.IndexFunc(rules, func(r discovery.Rule) bool { return r.Key == f.RuleKey() }); i >= 0 {
			r := rules[i]
			r.Enabled = false
			plan.Rules = append(plan.Rules, r)
		}
	}
	return plan, nil
}

func regionOK(r string) bool {
	return len(r) == 2 && r[0] >= 'A' && r[0] <= 'Z' && r[1] >= 'A' && r[1] <= 'Z'
}
