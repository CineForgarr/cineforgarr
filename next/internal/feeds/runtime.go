package feeds

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/discovery"
	"github.com/cineforgarr/cineforgarr/next/internal/tmdb"
)

// Runtime holds the provider clients this server is allowed to use. A nil
// client means the provider is not connected; no request is ever made for it.
type Runtime struct {
	TMDB *tmdb.Client
	// TMDBSimulated marks the loopback TMDB simulator (fictional titles).
	TMDBSimulated bool
	Trakt         *Trakt
	Simkl         *Simkl
	MDBList       *MDBList
	Now           func() time.Time

	mu        sync.Mutex
	providers map[string]providerCache
}

type providerCache struct {
	at   time.Time
	list []tmdb.Provider
	err  error
}

const tmdbAttribution = "This product uses the TMDB API but is not endorsed or certified by TMDB. Streaming availability comes from JustWatch via TMDB."

func (rt *Runtime) now() time.Time {
	if rt != nil && rt.Now != nil {
		return rt.Now()
	}
	return time.Now()
}

// RealTMDB reports whether a real (not simulated) TMDB client is connected,
// which is the only case where TMDB artwork may be shown.
func (rt *Runtime) RealTMDB() bool { return rt != nil && rt.TMDB != nil && !rt.TMDBSimulated }

func (rt *Runtime) tmdbState() (State, string) {
	switch {
	case rt == nil || rt.TMDB == nil:
		return NeedsConnection, "Connect TMDB: add a TMDB read access token to the owner configuration and allow api.themoviedb.org."
	case rt.TMDBSimulated:
		return Simulated, "Simulated TMDB on this demo server: fictional titles and simulated streaming availability. No request leaves the computer."
	}
	return Ready, "Connected to TMDB."
}

// Providers describes every provider and whether it can run here.
func (rt *Runtime) Providers() []ProviderInfo {
	ts, tr := rt.tmdbState()
	out := []ProviderInfo{{Key: "tmdb", Name: "TMDB", State: ts, Reason: tr, Needs: "TMDB read access token and network approval for api.themoviedb.org",
		Attribution: tmdbAttribution, Docs: "https://developer.themoviedb.org/reference",
		Contract: "TMDB v3 reference (trending, charts, discover, lists, watch providers). Fixture tests plus a live read-only check on 2026-12-09: charts, 12 services in 4 regions, every Curator collection and a public list."},
		{Key: "curator", Name: "Curator", State: ts, Reason: "Built-in collections defined as TMDB discover queries. " + tr,
			Docs: "https://developer.themoviedb.org/reference/discover-movie", Contract: "Uses the TMDB discover endpoint; each collection shows its exact query."}}
	trakt := ProviderInfo{Key: "trakt", Name: "Trakt", Needs: "a Trakt API client ID and network approval for api.trakt.tv", Docs: "https://trakt.docs.apiary.io/",
		Contract: "Trakt API v2 blueprint: charts and public lists with a client ID only. Tested with recorded-shape fixtures; not yet run against live Trakt."}
	if rt != nil && rt.Trakt != nil {
		trakt.State, trakt.Reason = Ready, "Connected to Trakt."
	} else {
		trakt.State, trakt.Reason = NeedsConnection, "Connect Trakt: add a Trakt API client ID to the owner configuration and allow api.trakt.tv."
	}
	simkl := ProviderInfo{Key: "simkl", Name: "Simkl", Needs: "network approval for data.simkl.in", Attribution: SimklAttribution,
		Docs: "https://api.simkl.org/api-reference/trending", Contract: "Simkl trending CDN files (no token). Live read-only check on 2026-12-09; the parser follows the observed shape (MM/DD/YYYY dates, nested ratings)."}
	if rt != nil && rt.Simkl != nil {
		simkl.State, simkl.Reason = Ready, "Connected to Simkl Trending."
	} else {
		simkl.State, simkl.Reason = NeedsConnection, "Allow data.simkl.in in the owner configuration to use Simkl Trending."
	}
	mdblist := ProviderInfo{Key: "mdblist", Name: "MDBList", Needs: "an MDBList API key (free, from mdblist.com Preferences → API) and network approval for api.mdblist.com",
		Docs: "https://api.mdblist.com/docs/", Contract: "MDBList OpenAPI schema (api.mdblist.com/schema): public list items by user and slug or by ID, API key in the apikey query parameter. One request per sync; the free tier allows 1,000 requests a day per account."}
	if rt != nil && rt.MDBList != nil {
		mdblist.State, mdblist.Reason = Ready, "Connected to MDBList. Each list sync uses one of the account's daily API requests."
	} else {
		mdblist.State, mdblist.Reason = NeedsConnection, "Connect MDBList: add an MDBList API key to the owner configuration and allow api.mdblist.com."
	}
	return append(out, trakt, simkl,
		mdblist,
		ProviderInfo{Key: "imdb", Name: "IMDb", State: Unsupported, Docs: "https://developer.imdb.com/",
			Reason: "Not synced: IMDb offers no official public API for lists or charts (its data is licensed through AWS Data Exchange), and Cineforgarr does not scrape web pages.", Contract: "None available."})
}

// Status reports whether one feed can sync now, and why not.
func (rt *Runtime) Status(f discovery.Feed) (State, string) {
	switch f.Kind {
	case discovery.FeedTMDBTrending, discovery.FeedTMDBChart, discovery.FeedTMDBList:
		return rt.tmdbState()
	case discovery.FeedService:
		if _, ok := ServiceByKey(f.Params.Service); !ok {
			return Unsupported, "unknown streaming service"
		}
		return rt.tmdbState()
	case discovery.FeedCurator:
		if _, ok := CollectionByKey(f.Params.Collection); !ok {
			return Unsupported, "unknown Curator collection"
		}
		return rt.tmdbState()
	case discovery.FeedTraktChart, discovery.FeedTraktList:
		for _, p := range rt.Providers() {
			if p.Key == "trakt" {
				return p.State, p.Reason
			}
		}
	case discovery.FeedMDBList:
		for _, p := range rt.Providers() {
			if p.Key == "mdblist" {
				return p.State, p.Reason
			}
		}
	case discovery.FeedSimklTrending:
		for _, p := range rt.Providers() {
			if p.Key == "simkl" {
				return p.State, p.Reason
			}
		}
	}
	return Unsupported, "unsupported feed kind"
}

func runnable(s State) bool { return s == Ready || s == Simulated }

// Sources turns enabled feeds into discovery sources. A feed that cannot
// run still yields a source, whose error explains why; other feeds are not
// affected.
func (rt *Runtime) Sources(fs []discovery.Feed) []discovery.Source {
	var out []discovery.Source
	for _, f := range fs {
		if f.Enabled {
			out = append(out, &feedSource{rt: rt, feed: f})
		}
	}
	return out
}

const pageSize = 20

// PageLimit bounds the engine's reads of this feed by its MaxItems.
func (s *feedSource) PageLimit() int { return (s.feed.MaxItems + pageSize - 1) / pageSize }

type feedSource struct {
	rt   *Runtime
	feed discovery.Feed
}

func (s *feedSource) Key() string { return s.feed.SourceKey() }

func tmdbMedia(m discovery.Media) string {
	if m == discovery.Series {
		return "tv"
	}
	return "movie"
}

func fromTMDB(it tmdb.FeedItem) discovery.Candidate {
	media := discovery.Movie
	if it.Media == "tv" {
		media = discovery.Series
	}
	c := discovery.Candidate{Media: media, TMDBID: it.ID, Title: it.Title, Rating: it.Rating, Votes: it.Votes,
		Popularity: it.Popularity, Genres: GenreNames(it.GenreIDs), Language: it.Language, Poster: discovery.PosterPath(it.Poster)}
	if len(it.Date) >= 4 {
		c.Year, _ = strconv.Atoi(it.Date[:4])
	}
	if media == discovery.Movie && len(it.Date) == 10 {
		c.ReleaseDate = it.Date
	}
	return c
}

// Fetch reads one 0-based page, stopping at the feed's MaxItems.
func (s *feedSource) Fetch(ctx context.Context, page int) ([]discovery.Candidate, bool, error) {
	f := s.feed
	if state, reason := s.rt.Status(f); !runnable(state) {
		return nil, false, errors.New(reason)
	}
	pages := (f.MaxItems + pageSize - 1) / pageSize
	if page < 0 || page >= pages {
		return nil, false, nil
	}
	var items []discovery.Candidate
	more := false
	switch f.Kind {
	case discovery.FeedTMDBTrending, discovery.FeedTMDBChart, discovery.FeedService, discovery.FeedCurator:
		var fp tmdb.FeedPage
		var err error
		media := tmdbMedia(f.Media)
		switch f.Kind {
		case discovery.FeedTMDBTrending:
			fp, err = s.rt.TMDB.Trending(ctx, media, f.Params.Window, page+1)
		case discovery.FeedTMDBChart:
			fp, err = s.rt.TMDB.Chart(ctx, media, f.Params.Chart, f.Params.Region, page+1)
		case discovery.FeedService:
			var id int64
			if id, err = s.rt.ResolveService(ctx, f.Params.Service, f.Params.Region, media); err == nil {
				fp, err = s.rt.TMDB.Discover(ctx, media, tmdb.DiscoverQuery{Providers: []int64{id}, Region: f.Params.Region, Monetization: "flatrate"}, page+1)
			}
		case discovery.FeedCurator:
			c, _ := CollectionByKey(f.Params.Collection)
			if c.Media != f.Media {
				return nil, false, errors.New("collection is for a different media type")
			}
			fp, err = s.rt.TMDB.Discover(ctx, media, c.Query(s.rt.now()), page+1)
		}
		if err != nil {
			return nil, false, err
		}
		for _, it := range fp.Items {
			items = append(items, fromTMDB(it))
		}
		more = page+1 < pages && fp.TotalPages > page+1
	case discovery.FeedTMDBList:
		if page > 0 {
			return nil, false, nil
		}
		id, _ := strconv.ParseInt(f.Params.ListID, 10, 64)
		_, rows, err := s.rt.TMDB.ListItems(ctx, id)
		if err != nil {
			return nil, false, err
		}
		for _, it := range rows {
			if c := fromTMDB(it); c.Media == f.Media {
				items = append(items, c)
			}
		}
	case discovery.FeedTraktChart, discovery.FeedTraktList:
		var err error
		items, more, err = s.rt.Trakt.Page(ctx, f, page+1, pageSize)
		if err != nil {
			return nil, false, err
		}
		more = more && page+1 < pages
	case discovery.FeedMDBList:
		// One request per sync: the whole bounded list at once.
		if page > 0 {
			return nil, false, nil
		}
		var err error
		if items, err = s.rt.MDBList.ListItems(ctx, f, f.MaxItems); err != nil {
			return nil, false, err
		}
	case discovery.FeedSimklTrending:
		if page > 0 {
			return nil, false, nil
		}
		var err error
		if items, err = s.rt.Simkl.Trending(ctx, f.Media, f.Params.Window); err != nil {
			return nil, false, err
		}
	default:
		return nil, false, errors.New("unsupported feed kind")
	}
	if !s.rt.RealTMDB() {
		for i := range items {
			items[i].Poster = ""
		}
	}
	// Never read past MaxItems, whatever the provider returned.
	if room := f.MaxItems - page*pageSize; len(items) > room {
		items, more = items[:max(room, 0)], false
	}
	return items, more, nil
}

// Preview returns up to n candidates from the feed's first page. It is used
// to show a list before subscribing; it writes nothing.
func (rt *Runtime) Preview(ctx context.Context, f discovery.Feed, n int) ([]discovery.Candidate, error) {
	src := &feedSource{rt: rt, feed: f}
	items, _, err := src.Fetch(ctx, 0)
	if err != nil {
		return nil, err
	}
	valid := items[:0:0]
	for _, c := range items {
		if c.Validate() == nil {
			valid = append(valid, c)
		}
	}
	return valid[:min(n, len(valid))], nil
}

func (rt *Runtime) providerList(ctx context.Context, media, region string) ([]tmdb.Provider, error) {
	key := media + ":" + region
	rt.mu.Lock()
	if c, ok := rt.providers[key]; ok && rt.now().Sub(c.at) < 6*time.Hour && c.err == nil {
		rt.mu.Unlock()
		return c.list, nil
	}
	rt.mu.Unlock()
	list, err := rt.TMDB.WatchProviders(ctx, media, region)
	if err == nil {
		rt.mu.Lock()
		if rt.providers == nil {
			rt.providers = map[string]providerCache{}
		}
		rt.providers[key] = providerCache{at: rt.now(), list: list}
		rt.mu.Unlock()
	}
	return list, err
}

// ErrNotInRegion means TMDB does not list the service in that region.
var ErrNotInRegion = errors.New("TMDB does not list this service in that region")

// ResolveService finds the TMDB provider ID for a service in a region.
func (rt *Runtime) ResolveService(ctx context.Context, service, region, media string) (int64, error) {
	svc, ok := ServiceByKey(service)
	if !ok {
		return 0, errors.New("unknown streaming service")
	}
	if state, reason := rt.tmdbState(); !runnable(state) {
		return 0, errors.New(reason)
	}
	list, err := rt.providerList(ctx, media, region)
	if err != nil {
		return 0, err
	}
	if id := svc.Find(list); id != 0 {
		return id, nil
	}
	return 0, ErrNotInRegion
}

// ServiceView is a one-click service with its availability in a region.
type ServiceView struct {
	Key        string `json:"key"`
	Name       string `json:"name"`
	State      State  `json:"state"`
	Reason     string `json:"reason,omitempty"`
	Movies     bool   `json:"movies"`
	Series     bool   `json:"series"`
	ProviderID int64  `json:"provider_id,omitempty"`
}

// ServiceAvailability reports each service in a region. Without TMDB, every
// service shows the connection it needs instead of a guess.
func (rt *Runtime) ServiceAvailability(ctx context.Context, region string) ([]ServiceView, error) {
	if !tmdb.ValidRegion(region) {
		return nil, errors.New("region must be a two-letter country code such as US")
	}
	state, reason := rt.tmdbState()
	out := make([]ServiceView, 0, len(services))
	if !runnable(state) {
		for _, s := range services {
			out = append(out, ServiceView{Key: s.Key, Name: s.Name, State: state, Reason: reason})
		}
		return out, nil
	}
	movies, merr := rt.providerList(ctx, "movie", region)
	series, serr := rt.providerList(ctx, "tv", region)
	if merr != nil && serr != nil {
		return nil, merr
	}
	for _, s := range services {
		m, t := s.Find(movies), s.Find(series)
		v := ServiceView{Key: s.Key, Name: s.Name, State: state, Movies: m != 0, Series: t != 0, ProviderID: max(m, t)}
		if m == 0 && t == 0 {
			v.Reason = "Not listed by TMDB in " + strings.ToUpper(region) + "."
		}
		out = append(out, v)
	}
	return out, nil
}
