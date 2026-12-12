package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/cineforgarr/cineforgarr/next/internal/discovery"
	"github.com/cineforgarr/cineforgarr/next/internal/feeds"
	"github.com/cineforgarr/cineforgarr/next/internal/librarypreset"
	"github.com/cineforgarr/cineforgarr/next/internal/storage"
	"github.com/cineforgarr/cineforgarr/next/internal/tmdb"
)

// SourceView is one subscribed feed with whether it can sync and what its
// last discovery run saw.
type SourceView struct {
	Feed     discovery.Feed `json:"feed"`
	Provider string         `json:"provider"`
	State    feeds.State    `json:"state"`
	Reason   string         `json:"reason"`
	Profile  string         `json:"profile"`
	Root     string         `json:"root"`
	// Last run: items read, titles admitted from this source, error.
	LastItems    int    `json:"last_items"`
	LastAdmitted int    `json:"last_admitted"`
	LastError    string `json:"last_error,omitempty"`
	LastRunAt    int64  `json:"last_run_at,omitempty"`
}

// FeedOptionView is a one-click feed with its state and subscription.
type FeedOptionView struct {
	feeds.FeedOption
	State      feeds.State `json:"state"`
	Reason     string      `json:"reason"`
	Subscribed bool        `json:"subscribed"`
	Enabled    bool        `json:"enabled"`
}

// ServiceToggle is a streaming service in a region with its subscriptions.
type ServiceToggle struct {
	feeds.ServiceView
	MoviesOn bool `json:"movies_on"`
	SeriesOn bool `json:"series_on"`
}

// CollectionView is a Curator collection with its subscription.
type CollectionView struct {
	feeds.Collection
	Subscribed bool `json:"subscribed"`
}

// SourceCatalog is everything the beginner Autopilot page offers.
type SourceCatalog struct {
	Providers []feeds.ProviderInfo `json:"providers"`
	Feeds     []FeedOptionView     `json:"feeds"`
	Regions   []string             `json:"regions"`
	Region    string               `json:"region"`
}

// SubscribeRequest adds one feed. Exactly one of Option, Service,
// Collection or URL is set.
type SubscribeRequest struct {
	Option     string          `json:"option,omitempty"`
	Service    string          `json:"service,omitempty"`
	Region     string          `json:"region,omitempty"`
	Media      discovery.Media `json:"media,omitempty"`
	Collection string          `json:"collection,omitempty"`
	URL        string          `json:"url,omitempty"`
}

// SourcePreview is what a subscription would add, before it is saved.
type SourcePreview struct {
	Feed   discovery.Feed        `json:"feed"`
	Parsed *feeds.ParsedList     `json:"parsed,omitempty"`
	State  feeds.State           `json:"state"`
	Reason string                `json:"reason"`
	Items  []discovery.Candidate `json:"items"`
	// Error is a fetch failure while previewing (the feed may still be saved).
	Error string `json:"error,omitempty"`
}

// SourceSettings are the per-source settings an operator may change.
type SourceSettings struct {
	Enabled       bool    `json:"enabled"`
	MaxItems      int     `json:"max_items"`
	MaxPerDay     int     `json:"max_per_day"`
	MaxPerWeek    int     `json:"max_per_week"`
	MinRating     float64 `json:"min_rating"`
	SeriesMonitor string  `json:"series_monitor,omitempty"`
	Profile       string  `json:"profile,omitempty"`
}

// LibraryPresetView is a library preset and whether it is active.
type LibraryPresetView struct {
	librarypreset.Preset
	Active        bool  `json:"active"`
	ApplicationID int64 `json:"application_id,omitempty"`
}

// LibraryPresetPreview lists what applying a preset would change.
type LibraryPresetPreview struct {
	Preset        string                  `json:"preset"`
	Version       int                     `json:"version"`
	Changes       []discovery.StateChange `json:"changes"`
	ProfileStatus string                  `json:"profile_status"` // "new", "same" or "updated"
}

// LibraryPresetApplied is the result of applying a preset.
type LibraryPresetApplied struct {
	Application discovery.PresetApplication `json:"application"`
	Profile     string                      `json:"profile"`
}

const defaultRegion = "US"

func feedProvider(k discovery.FeedKind) string {
	switch {
	case strings.HasPrefix(string(k), "tmdb."), k == discovery.FeedService:
		return "tmdb"
	case k == discovery.FeedCurator:
		return "curator"
	case strings.HasPrefix(string(k), "trakt."):
		return "trakt"
	case strings.HasPrefix(string(k), "simkl."):
		return "simkl"
	}
	return "unknown"
}

// libraryRoot picks the storage root for new titles of a media kind:
// an available virtual destination first, then the default destination.
func (s *Server) libraryRoot(ctx context.Context, media discovery.Media) (string, error) {
	list, err := s.destinations(ctx)
	if err != nil {
		return "", err
	}
	for _, d := range list {
		if d.Kind == storage.KindVirtual && d.Available && d.Holds(string(media)) && slices.Contains(d.DefaultFor, string(media)) {
			return d.Root, nil
		}
	}
	for _, d := range list {
		if d.Kind == storage.KindVirtual && d.Available && d.Holds(string(media)) {
			return d.Root, nil
		}
	}
	return s.resolveDestination(ctx, string(media), "", "")
}

// activeLibraryPreset returns the latest applied, not rolled back preset.
func (s *Server) activeLibraryPreset(ctx context.Context) (librarypreset.Preset, int64, bool, error) {
	apps, err := s.Discovery.PresetApplications(ctx, 50)
	if err != nil {
		return librarypreset.Preset{}, 0, false, err
	}
	for _, a := range apps {
		if a.RolledBackAt != 0 {
			continue
		}
		p, ok := librarypreset.ByKey(a.Preset)
		return p, a.ID, ok, nil
	}
	return librarypreset.Preset{}, 0, false, nil
}

// defaultProfile is the quality profile one-click sources use: the active
// library preset's profile, else the first stored profile.
func (s *Server) defaultProfile(ctx context.Context) (string, error) {
	if p, _, ok, err := s.activeLibraryPreset(ctx); err != nil {
		return "", err
	} else if ok {
		if _, err := s.Acquire.Profile(ctx, p.Profile.Key); err == nil {
			return p.Profile.Key, nil
		}
	}
	profiles, err := s.Acquire.Profiles(ctx)
	if err != nil {
		return "", err
	}
	if len(profiles) == 0 {
		return "", conflict("create a quality profile or apply a library preset first")
	}
	return profiles[0].Key, nil
}

// buildFeed turns a subscription request into a feed with bounded defaults.
func buildFeed(req SubscribeRequest, now int64) (discovery.Feed, *feeds.ParsedList, error) {
	set := 0
	for _, v := range []string{req.Option, req.Service, req.Collection, req.URL} {
		if v != "" {
			set++
		}
	}
	if set != 1 {
		return discovery.Feed{}, nil, badRequest("choose exactly one feed, service, collection or list URL")
	}
	f := discovery.Feed{Enabled: true, MaxItems: discovery.DefaultFeedItems, MaxPerDay: 2, MaxPerWeek: 6, MinRating: 6.5, CreatedAt: now}
	var parsed *feeds.ParsedList
	switch {
	case req.Option != "":
		i := slices.IndexFunc(feeds.FeedOptions(), func(o feeds.FeedOption) bool { return o.Key == req.Option })
		if i < 0 {
			return f, nil, badRequest("unknown feed")
		}
		o := feeds.FeedOptions()[i]
		f.Key, f.Kind, f.Label, f.Media, f.Params, f.Origin = o.Key, o.Kind, o.Label, o.Media, o.Params, "feed"
	case req.Service != "":
		region := strings.ToUpper(req.Region)
		if region == "" {
			region = defaultRegion
		}
		media := req.Media
		if media == "" {
			media = discovery.Movie
		}
		if media != discovery.Movie && media != discovery.Series {
			return f, nil, badRequest("media must be movie or series")
		}
		perDay, perWeek := 2, 8
		if media == discovery.Series {
			perDay, perWeek = 1, 3
		}
		var err error
		if f, err = librarypreset.ServiceFeed(req.Service, region, media, "service", perDay, perWeek, now); err != nil {
			return f, nil, badRequest(err.Error())
		}
	case req.Collection != "":
		c, ok := feeds.CollectionByKey(req.Collection)
		if !ok {
			return f, nil, badRequest("unknown Curator collection")
		}
		f.Key, f.Kind, f.Label, f.Media, f.Params, f.Origin = "curator-"+c.Key, discovery.FeedCurator, c.Title, c.Media, discovery.FeedParams{Collection: c.Key}, "curator"
		f.MinRating = 0
	case req.URL != "":
		p, err := feeds.ParseListURL(req.URL)
		if err != nil {
			return f, nil, badRequest(err.Error())
		}
		parsed = &p
		if !p.Supported {
			return f, parsed, badRequest(p.Reason)
		}
		media := p.Media
		if req.Media != "" {
			media = req.Media
		}
		if media != discovery.Movie && media != discovery.Series {
			return f, parsed, badRequest("choose whether this list holds movies or series")
		}
		f.Kind, f.Label, f.Media, f.Params, f.Origin = p.Kind, p.Label, media, p.Params, "url"
		f.Key = urlFeedKey(p, media)
		f.MinRating = 0
	}
	if f.Media == discovery.Series {
		f.MaxPerDay, f.MaxPerWeek = min(f.MaxPerDay, 1), min(f.MaxPerWeek, 3)
	}
	if err := f.Validate(); err != nil {
		return f, parsed, badRequest(err.Error())
	}
	return f, parsed, nil
}

// urlFeedKey derives a stable key from a list URL, so the same list pasted
// twice is one subscription.
func urlFeedKey(p feeds.ParsedList, media discovery.Media) string {
	id := p.Params.ListID
	if p.Params.User != "" {
		id = p.Params.User + "-" + id
	}
	var b strings.Builder
	for _, r := range strings.ToLower(id) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		} else if b.Len() > 0 && !strings.HasSuffix(b.String(), "-") {
			b.WriteByte('-')
		}
	}
	suffix := "m"
	if media == discovery.Series {
		suffix = "s"
	}
	key := strings.Trim(p.Provider+"-"+b.String(), "-")
	if len(key) > 44 {
		key = strings.TrimRight(key[:44], "-")
	}
	return key + "-" + suffix
}

func (s *Server) sourceViews(ctx context.Context) ([]SourceView, error) {
	fs, err := s.Discovery.Feeds(ctx)
	if err != nil {
		return nil, err
	}
	rules, err := s.Discovery.Rules(ctx)
	if err != nil {
		return nil, err
	}
	last, err := s.Discovery.LastRun(ctx)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	out := make([]SourceView, 0, len(fs))
	for _, f := range fs {
		v := SourceView{Feed: f, Provider: feedProvider(f.Kind)}
		v.State, v.Reason = s.Feeds.Status(f)
		if i := slices.IndexFunc(rules, func(r discovery.Rule) bool { return r.Key == f.RuleKey() }); i >= 0 {
			v.Profile, v.Root = rules[i].Profile, rules[i].Root
		}
		if err == nil {
			v.LastRunAt = last.At
			for _, res := range last.Sources {
				if res.Source == f.SourceKey() {
					v.LastItems, v.LastError = res.Items, res.Error
				}
			}
			for _, d := range last.Decisions {
				if d.Outcome == discovery.Admitted && d.Rule == f.RuleKey() {
					v.LastAdmitted++
				}
			}
		}
		out = append(out, v)
	}
	return out, nil
}

func (s *Server) saveNewFeed(ctx context.Context, f discovery.Feed) (discovery.Feed, error) {
	if old, err := s.Discovery.Feed(ctx, f.Key); err == nil {
		// Already subscribed: turn it back on, keep the operator's settings.
		if old.Enabled {
			return old, nil
		}
		f = old
		f.Enabled = true
	} else if !errors.Is(err, sql.ErrNoRows) {
		return f, err
	}
	feedsNow, err := s.Discovery.Feeds(ctx)
	if err != nil {
		return f, err
	}
	if len(feedsNow) >= 64 && !slices.ContainsFunc(feedsNow, func(x discovery.Feed) bool { return x.Key == f.Key }) {
		return f, conflict("at most 64 sources can be subscribed; remove one first")
	}
	profile, err := s.defaultProfile(ctx)
	if err != nil {
		return f, err
	}
	root, err := s.libraryRoot(ctx, f.Media)
	if err != nil {
		return f, err
	}
	rule := f.Rule(profile, root, 50)
	if rules, err := s.Discovery.Rules(ctx); err == nil {
		if i := slices.IndexFunc(rules, func(r discovery.Rule) bool { return r.Key == f.RuleKey() }); i >= 0 {
			prev := rules[i]
			rule.Profile, rule.Root, rule.Priority = prev.Profile, prev.Root, prev.Priority
		}
	}
	if err := s.Discovery.SaveFeed(ctx, f, rule); err != nil {
		return f, badRequest(err.Error())
	}
	return f, nil
}

func (s *Server) autopilotSourceRoutes(m *http.ServeMux) {
	guard := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if s.Discovery == nil {
				writeError(w, http.StatusConflict, "discovery is not configured")
				return
			}
			h(w, r)
		}
	}
	region := func(r *http.Request) (string, error) {
		v := strings.ToUpper(r.URL.Query().Get("region"))
		if v == "" {
			return defaultRegion, nil
		}
		if !tmdb.ValidRegion(v) {
			return "", badRequest("region must be a two-letter country code such as US")
		}
		return v, nil
	}
	m.HandleFunc("GET /api/v1/autopilot/catalog", guard(func(w http.ResponseWriter, r *http.Request) {
		fs, err := s.Discovery.Feeds(r.Context())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		out := SourceCatalog{Providers: s.Feeds.Providers(), Regions: slices.Clone(feeds.Regions), Region: defaultRegion, Feeds: []FeedOptionView{}}
		for _, o := range feeds.FeedOptions() {
			v := FeedOptionView{FeedOption: o}
			v.State, v.Reason = s.Feeds.Status(discovery.Feed{Kind: o.Kind, Params: o.Params})
			if i := slices.IndexFunc(fs, func(f discovery.Feed) bool { return f.Key == o.Key }); i >= 0 {
				v.Subscribed, v.Enabled = true, fs[i].Enabled
			}
			out.Feeds = append(out.Feeds, v)
		}
		writeJSON(w, http.StatusOK, out)
	}))
	m.HandleFunc("GET /api/v1/autopilot/services", guard(func(w http.ResponseWriter, r *http.Request) {
		reg, err := region(r)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		views, err := s.Feeds.ServiceAvailability(r.Context(), reg)
		if err != nil {
			s.logf("service availability %s: %v", reg, err)
			writeError(w, http.StatusBadGateway, "streaming availability could not be loaded right now")
			return
		}
		fs, err := s.Discovery.Feeds(r.Context())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		on := func(svc string, m discovery.Media) bool {
			return slices.ContainsFunc(fs, func(f discovery.Feed) bool {
				return f.Kind == discovery.FeedService && f.Enabled && f.Params.Service == svc && f.Params.Region == reg && f.Media == m
			})
		}
		out := make([]ServiceToggle, 0, len(views))
		for _, v := range views {
			out = append(out, ServiceToggle{ServiceView: v, MoviesOn: on(v.Key, discovery.Movie), SeriesOn: on(v.Key, discovery.Series)})
		}
		writeJSON(w, http.StatusOK, out)
	}))
	m.HandleFunc("GET /api/v1/autopilot/curator", guard(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if len(q.Get("q")) > 80 {
			s.fail(w, r, badRequest("search is too long"))
			return
		}
		fs, err := s.Discovery.Feeds(r.Context())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		out := []CollectionView{}
		for _, c := range feeds.Collections(q.Get("q"), discovery.Media(q.Get("media"))) {
			out = append(out, CollectionView{Collection: c, Subscribed: slices.ContainsFunc(fs, func(f discovery.Feed) bool {
				return f.Kind == discovery.FeedCurator && f.Params.Collection == c.Key && f.Enabled
			})})
		}
		writeJSON(w, http.StatusOK, out)
	}))
	m.HandleFunc("GET /api/v1/autopilot/sources", guard(func(w http.ResponseWriter, r *http.Request) {
		out, err := s.sourceViews(r.Context())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, out)
	}))
	m.HandleFunc("POST /api/v1/autopilot/sources/preview", guard(func(w http.ResponseWriter, r *http.Request) {
		var req SubscribeRequest
		if !decode(w, r, &req) {
			return
		}
		f, parsed, err := buildFeed(req, s.now().UnixMilli())
		if err != nil {
			if parsed != nil {
				// Recognised but unsupported or ambiguous: say so plainly.
				writeJSON(w, http.StatusOK, SourcePreview{Feed: f, Parsed: parsed, State: feeds.Unsupported, Reason: publicMessage(err, errBadRequest), Items: []discovery.Candidate{}})
				return
			}
			s.fail(w, r, err)
			return
		}
		out := SourcePreview{Feed: f, Parsed: parsed, Items: []discovery.Candidate{}}
		out.State, out.Reason = s.Feeds.Status(f)
		if out.State == feeds.Ready || out.State == feeds.Simulated {
			items, err := s.Feeds.Preview(r.Context(), f, 12)
			if err != nil {
				s.logf("source preview %s: %v", f.Key, err)
				out.Error = "The list could not be read right now. Check that it is public and try again."
			} else {
				out.Items = items
			}
		}
		writeJSON(w, http.StatusOK, out)
	}))
	m.HandleFunc("POST /api/v1/autopilot/sources", guard(func(w http.ResponseWriter, r *http.Request) {
		var req SubscribeRequest
		if !decode(w, r, &req) {
			return
		}
		f, _, err := buildFeed(req, s.now().UnixMilli())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		saved, err := s.saveNewFeed(r.Context(), f)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, saved)
	}))
	m.HandleFunc("PUT /api/v1/autopilot/sources/{key}", guard(func(w http.ResponseWriter, r *http.Request) {
		var body SourceSettings
		if !decode(w, r, &body) {
			return
		}
		f, err := s.Discovery.Feed(r.Context(), r.PathValue("key"))
		if err != nil {
			s.fail(w, r, err)
			return
		}
		rules, err := s.Discovery.Rules(r.Context())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		i := slices.IndexFunc(rules, func(x discovery.Rule) bool { return x.Key == f.RuleKey() })
		profile, root, priority := "", "", 50
		if i >= 0 {
			profile, root, priority = rules[i].Profile, rules[i].Root, rules[i].Priority
		}
		if body.Profile != "" {
			if _, err := s.Acquire.Profile(r.Context(), body.Profile); err != nil {
				s.fail(w, r, badRequest("unknown quality profile"))
				return
			}
			profile = body.Profile
		}
		if profile == "" {
			if profile, err = s.defaultProfile(r.Context()); err != nil {
				s.fail(w, r, err)
				return
			}
		}
		if root == "" {
			if root, err = s.libraryRoot(r.Context(), f.Media); err != nil {
				s.fail(w, r, err)
				return
			}
		}
		f.Enabled, f.MaxItems, f.MaxPerDay, f.MaxPerWeek, f.MinRating = body.Enabled, body.MaxItems, body.MaxPerDay, body.MaxPerWeek, body.MinRating
		if f.Media == discovery.Series {
			f.SeriesMonitor = body.SeriesMonitor
		}
		if err := s.Discovery.SaveFeed(r.Context(), f, f.Rule(profile, root, priority)); err != nil {
			s.fail(w, r, badRequest(err.Error()))
			return
		}
		writeJSON(w, http.StatusOK, f)
	}))
	m.HandleFunc("DELETE /api/v1/autopilot/sources/{key}", guard(func(w http.ResponseWriter, r *http.Request) {
		if err := s.Discovery.DeleteFeed(r.Context(), r.PathValue("key")); err != nil {
			s.fail(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	m.HandleFunc("GET /api/v1/autopilot/library-presets", guard(func(w http.ResponseWriter, r *http.Request) {
		active, id, ok, err := s.activeLibraryPreset(r.Context())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		out := []LibraryPresetView{}
		for _, p := range librarypreset.All() {
			v := LibraryPresetView{Preset: p}
			if ok && active.Key == p.Key {
				v.Active, v.ApplicationID = true, id
			}
			out = append(out, v)
		}
		writeJSON(w, http.StatusOK, out)
	}))
	plan := func(r *http.Request, ch librarypreset.Choices) (librarypreset.Preset, discovery.Plan, error) {
		p, ok := librarypreset.ByKey(r.PathValue("key"))
		if !ok {
			return p, discovery.Plan{}, sql.ErrNoRows
		}
		ch.Region = strings.ToUpper(ch.Region)
		if ch.Region == "" {
			ch.Region = defaultRegion
		}
		ch.Roots = map[discovery.Media]string{}
		for _, m := range []discovery.Media{discovery.Movie, discovery.Series} {
			root, err := s.libraryRoot(r.Context(), m)
			if err != nil {
				return p, discovery.Plan{}, err
			}
			ch.Roots[m] = root
		}
		fs, err := s.Discovery.Feeds(r.Context())
		if err != nil {
			return p, discovery.Plan{}, err
		}
		rules, err := s.Discovery.Rules(r.Context())
		if err != nil {
			return p, discovery.Plan{}, err
		}
		pl, err := p.Plan(fs, rules, ch, s.now().UnixMilli())
		if err != nil {
			return p, pl, badRequest(err.Error())
		}
		return p, pl, nil
	}
	profileStatus := func(ctx context.Context, p librarypreset.Preset) string {
		old, err := s.Acquire.Profile(ctx, p.Profile.Key)
		switch {
		case err != nil:
			return "new"
		case fmt.Sprint(old) == fmt.Sprint(p.Profile):
			return "same"
		}
		return "updated"
	}
	m.HandleFunc("POST /api/v1/autopilot/library-presets/{key}/preview", guard(func(w http.ResponseWriter, r *http.Request) {
		var ch librarypreset.Choices
		if !decode(w, r, &ch) {
			return
		}
		p, pl, err := plan(r, ch)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		changes, err := s.Discovery.PreviewPlan(r.Context(), pl)
		if err != nil {
			s.fail(w, r, badRequest(err.Error()))
			return
		}
		if changes == nil {
			changes = []discovery.StateChange{}
		}
		writeJSON(w, http.StatusOK, LibraryPresetPreview{Preset: p.Key, Version: p.Version, Changes: changes, ProfileStatus: profileStatus(r.Context(), p)})
	}))
	m.HandleFunc("POST /api/v1/autopilot/library-presets/{key}/apply", guard(func(w http.ResponseWriter, r *http.Request) {
		var ch librarypreset.Choices
		if !decode(w, r, &ch) {
			return
		}
		p, pl, err := plan(r, ch)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		// The quality profile is written first: rules refer to it. It is
		// keyed by the preset, so it never overwrites an operator profile.
		if err := s.Acquire.SaveProfile(r.Context(), p.Profile); err != nil {
			s.fail(w, r, err)
			return
		}
		app, err := s.Discovery.ApplyPlan(r.Context(), p.Key, p.Version, pl, s.now())
		if err != nil {
			s.fail(w, r, badRequest(err.Error()))
			return
		}
		writeJSON(w, http.StatusOK, LibraryPresetApplied{Application: app, Profile: p.Profile.Key})
	}))
	m.HandleFunc("GET /api/v1/autopilot/library-presets/history", guard(func(w http.ResponseWriter, r *http.Request) {
		apps, err := s.Discovery.PresetApplications(r.Context(), 20)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, apps)
	}))
	m.HandleFunc("POST /api/v1/autopilot/library-presets/history/{id}/rollback", guard(func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil || id < 1 {
			s.fail(w, r, badRequest("invalid identifier"))
			return
		}
		res, err := s.Discovery.RollbackPreset(r.Context(), id, s.now())
		if errors.Is(err, discovery.ErrAlreadyRolledBack) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, res)
	}))
}
