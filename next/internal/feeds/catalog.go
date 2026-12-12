// Package feeds turns external catalogs (streaming services, TMDB, Trakt and
// Simkl charts, public lists and built-in curated collections) into bounded
// discovery sources. Feeds only report candidates: the discovery engine still
// deduplicates, records provenance, applies rules, budgets and approvals, and
// never removes a title when it disappears from a feed.
//
// Every adapter is written against the provider's official documentation
// and exercised with recorded-shape fixtures. A provider is never contacted
// unless the operator configured it and its network host is allowed.
package feeds

import (
	"slices"
	"strings"

	"github.com/cineforgarr/cineforgarr/next/internal/discovery"
	"github.com/cineforgarr/cineforgarr/next/internal/tmdb"
)

// State is whether a provider or feed can run on this server.
type State string

const (
	// Ready: configured and allowed to contact the provider.
	Ready State = "ready"
	// Simulated: served by the loopback simulator with fictional titles.
	Simulated State = "simulated"
	// NeedsConnection: supported, but the operator has not configured the
	// credential or network approval it needs.
	NeedsConnection State = "needs_connection"
	// Unsupported: no verified official contract; Cineforgarr will not sync it.
	Unsupported State = "unsupported"
)

// ProviderInfo describes one external catalog provider.
type ProviderInfo struct {
	Key         string `json:"key"`
	Name        string `json:"name"`
	State       State  `json:"state"`
	Reason      string `json:"reason"`
	Needs       string `json:"needs,omitempty"`
	Attribution string `json:"attribution,omitempty"`
	Docs        string `json:"docs"`
	// Contract says what the adapter was checked against.
	Contract string `json:"contract"`
}

// FeedOption is a one-click feed offered in the catalog.
type FeedOption struct {
	Key      string               `json:"key"`
	Provider string               `json:"provider"`
	Label    string               `json:"label"`
	Media    discovery.Media      `json:"media"`
	Kind     discovery.FeedKind   `json:"kind"`
	Params   discovery.FeedParams `json:"params"`
	Blurb    string               `json:"blurb"`
}

// FeedOptions are the built-in charts. Their keys double as feed keys.
func FeedOptions() []FeedOption {
	mk := func(key, provider, label string, media discovery.Media, kind discovery.FeedKind, p discovery.FeedParams, blurb string) FeedOption {
		return FeedOption{Key: key, Provider: provider, Label: label, Media: media, Kind: kind, Params: p, Blurb: blurb}
	}
	return []FeedOption{
		mk("tmdb-trending-movies", "tmdb", "Trending movies this week", discovery.Movie, discovery.FeedTMDBTrending, discovery.FeedParams{Window: "week"}, "What people are watching and talking about now."),
		mk("tmdb-popular-movies", "tmdb", "Popular movies", discovery.Movie, discovery.FeedTMDBChart, discovery.FeedParams{Chart: "popular"}, "TMDB's popularity chart."),
		mk("tmdb-top-movies", "tmdb", "Top rated movies", discovery.Movie, discovery.FeedTMDBChart, discovery.FeedParams{Chart: "top_rated"}, "Highly rated across many votes."),
		mk("tmdb-upcoming-movies", "tmdb", "Upcoming movies", discovery.Movie, discovery.FeedTMDBChart, discovery.FeedParams{Chart: "upcoming"}, "Releases coming soon; they wait until a release exists."),
		mk("tmdb-now-playing", "tmdb", "In cinemas now", discovery.Movie, discovery.FeedTMDBChart, discovery.FeedParams{Chart: "now_playing"}, "Current theatrical releases."),
		mk("tmdb-trending-series", "tmdb", "Trending series this week", discovery.Series, discovery.FeedTMDBTrending, discovery.FeedParams{Window: "week"}, "Series people are watching now."),
		mk("tmdb-popular-series", "tmdb", "Popular series", discovery.Series, discovery.FeedTMDBChart, discovery.FeedParams{Chart: "popular"}, "TMDB's series popularity chart."),
		mk("tmdb-top-series", "tmdb", "Top rated series", discovery.Series, discovery.FeedTMDBChart, discovery.FeedParams{Chart: "top_rated"}, "Highly rated series."),
		mk("tmdb-on-the-air", "tmdb", "Series on the air", discovery.Series, discovery.FeedTMDBChart, discovery.FeedParams{Chart: "on_the_air"}, "Series with episodes airing in the next week."),
		mk("trakt-trending-movies", "trakt", "Trakt trending movies", discovery.Movie, discovery.FeedTraktChart, discovery.FeedParams{Chart: "trending"}, "Movies Trakt members are watching right now."),
		mk("trakt-popular-movies", "trakt", "Trakt popular movies", discovery.Movie, discovery.FeedTraktChart, discovery.FeedParams{Chart: "popular"}, "Trakt's popularity chart."),
		mk("trakt-anticipated-movies", "trakt", "Trakt anticipated movies", discovery.Movie, discovery.FeedTraktChart, discovery.FeedParams{Chart: "anticipated"}, "Most-listed upcoming movies on Trakt."),
		mk("trakt-trending-series", "trakt", "Trakt trending series", discovery.Series, discovery.FeedTraktChart, discovery.FeedParams{Chart: "trending"}, "Series Trakt members are watching now."),
		mk("trakt-popular-series", "trakt", "Trakt popular series", discovery.Series, discovery.FeedTraktChart, discovery.FeedParams{Chart: "popular"}, "Trakt's series popularity chart."),
		mk("simkl-trending-movies", "simkl", "Simkl Trending movies (week)", discovery.Movie, discovery.FeedSimklTrending, discovery.FeedParams{Window: "week"}, "Simkl's weekly trending chart."),
		mk("simkl-trending-series", "simkl", "Simkl Trending series (week)", discovery.Series, discovery.FeedSimklTrending, discovery.FeedParams{Window: "week"}, "Simkl's weekly trending chart."),
	}
}

// Service is a streaming service offered as a one-click toggle. Its TMDB
// provider ID is never assumed: it is resolved per region from TMDB's own
// provider list by name, and a service TMDB does not list in that region
// is reported as unavailable there.
type Service struct {
	Key     string   `json:"key"`
	Name    string   `json:"name"`
	aliases []string // TMDB provider names, compared case-insensitively
}

var services = []Service{
	{Key: "netflix", Name: "Netflix", aliases: []string{"Netflix"}},
	{Key: "prime-video", Name: "Prime Video", aliases: []string{"Amazon Prime Video", "Prime Video"}},
	{Key: "disney-plus", Name: "Disney+", aliases: []string{"Disney Plus", "Disney+"}},
	{Key: "max", Name: "Max", aliases: []string{"Max", "HBO Max"}},
	{Key: "hulu", Name: "Hulu", aliases: []string{"Hulu"}},
	// TMDB lists the subscription as "Apple TV" since the 2025 rename;
	// "Apple TV Store" (rentals) is a different provider and never matches.
	{Key: "apple-tv-plus", Name: "Apple TV", aliases: []string{"Apple TV", "Apple TV Plus", "Apple TV+"}},
	{Key: "paramount-plus", Name: "Paramount+", aliases: []string{"Paramount Plus", "Paramount+", "Paramount Plus Premium", "Paramount Plus Essential"}},
	{Key: "peacock", Name: "Peacock", aliases: []string{"Peacock Premium", "Peacock", "Peacock Premium Plus"}},
	{Key: "crunchyroll", Name: "Crunchyroll", aliases: []string{"Crunchyroll"}},
	{Key: "mubi", Name: "MUBI", aliases: []string{"MUBI"}},
	{Key: "criterion-channel", Name: "Criterion Channel", aliases: []string{"Criterion Channel", "The Criterion Channel"}},
	{Key: "britbox", Name: "BritBox", aliases: []string{"BritBox", "Britbox"}},
}

// Services lists the one-click streaming services.
func Services() []Service { return slices.Clone(services) }

// ServiceByKey finds a service.
func ServiceByKey(key string) (Service, bool) {
	i := slices.IndexFunc(services, func(s Service) bool { return s.Key == key })
	if i < 0 {
		return Service{}, false
	}
	return services[i], true
}

// Matches reports whether a TMDB provider name is this service.
func (s Service) Matches(name string) bool {
	return slices.ContainsFunc(s.aliases, func(a string) bool { return strings.EqualFold(a, strings.TrimSpace(name)) })
}

// Find returns the TMDB provider ID for this service in a provider list,
// preferring earlier aliases (the main tier over add-on tiers), or 0.
// Exact names only: channels resold through another store never match.
func (s Service) Find(list []tmdb.Provider) int64 {
	for _, a := range s.aliases {
		for _, p := range list {
			if strings.EqualFold(a, strings.TrimSpace(p.Name)) {
				return p.ID
			}
		}
	}
	return 0
}

// Regions offered in the region picker. Any two-letter code is accepted by
// the API; TMDB decides what is actually available there.
var Regions = []string{"US", "GB", "CA", "AU", "NZ", "IE", "DE", "FR", "NL", "BE", "ES", "IT", "SE", "NO", "DK", "FI", "BR", "MX", "IN", "JP"}

// TMDB genre IDs (from /3/genre/movie/list and /3/genre/tv/list) mapped to
// the names discovery rules use.
var genreNames = map[int]string{
	28: "Action", 12: "Adventure", 16: "Animation", 35: "Comedy", 80: "Crime", 99: "Documentary", 18: "Drama",
	10751: "Family", 14: "Fantasy", 36: "History", 27: "Horror", 10402: "Music", 9648: "Mystery", 10749: "Romance",
	878: "Science Fiction", 10770: "TV Movie", 53: "Thriller", 10752: "War", 37: "Western",
	10759: "Action & Adventure", 10762: "Kids", 10763: "News", 10764: "Reality", 10765: "Sci-Fi & Fantasy",
	10766: "Soap", 10767: "Talk", 10768: "War & Politics",
}

// GenreNames converts TMDB genre IDs, dropping unknown ones.
func GenreNames(ids []int) []string {
	var out []string
	for _, id := range ids {
		if n, ok := genreNames[id]; ok && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}
