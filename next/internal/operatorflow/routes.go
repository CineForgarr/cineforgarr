package operatorflow

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"slices"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/scheduler"
	"github.com/cineforgarr/cineforgarr/next/internal/virtualimport"
)

var routeKey = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

func ValidRouteKey(root string) bool { return routeKey.MatchString(root) }

// Routes owns the immutable runtime mapping from catalog keys to independent
// receipt and publication pipelines. Lookup never falls back to another root.
type Routes struct {
	store *acquire.Store
	flows map[string]*Flow
	keys  []string
}

var ErrNoActiveMedia = errors.New("title has no active asset to inspect")

type RootHealth struct {
	Root   string                          `json:"root"`
	Ready  bool                            `json:"ready"`
	Report virtualimport.PublicationHealth `json:"report"`
}

func (r *Routes) StorageHealth(ctx context.Context) ([]RootHealth, error) {
	out := []RootHealth{}
	for _, f := range r.Flows() {
		report, err := f.importer.DetailedHealth(ctx)
		if err != nil {
			return nil, err
		}
		out = append(out, RootHealth{Root: f.root, Ready: f.StorageHealthy(), Report: report})
	}
	return out, nil
}

func (r *Routes) mediaAsset(ctx context.Context, media string, id, ep int64) (*Flow, string, error) {
	route := media
	if media == "movie" {
		route = "movies"
	}
	f, err := r.title(ctx, route, id)
	if err != nil {
		return nil, "", err
	}
	if media == "movie" && ep == 0 {
		ref, err := r.store.ActiveMovieAsset(ctx, id)
		if errors.Is(err, sql.ErrNoRows) || err == nil && ref == "" {
			return nil, "", ErrNoActiveMedia
		}
		return f, ref, err
	}
	if media == "series" && ep > 0 {
		s, err := r.store.SeriesDetail(ctx, id, time.Now())
		if err != nil {
			return nil, "", err
		}
		for _, x := range s.Episodes {
			if x.ID == ep && x.Asset != "" {
				return f, x.Asset, nil
			}
		}
	}
	return nil, "", ErrNoActiveMedia
}

func (r *Routes) MediaEvidence(ctx context.Context, media string, id, ep int64) (virtualimport.MediaEvidence, error) {
	f, ref, err := r.mediaAsset(ctx, media, id, ep)
	if err != nil {
		return virtualimport.MediaEvidence{}, err
	}
	return f.importer.CachedMedia(ref), nil
}

func (r *Routes) SubtitleNeeds(ctx context.Context, media string, id, ep int64) ([]virtualimport.SubtitleCheck, error) {
	f, ref, err := r.mediaAsset(ctx, media, id, ep)
	if err != nil {
		return nil, err
	}
	p, err := r.store.EffectiveSubtitleProfile(ctx, f.root, media, id)
	if errors.Is(err, sql.ErrNoRows) {
		return []virtualimport.SubtitleCheck{}, nil
	}
	if err != nil {
		return nil, err
	}
	return f.importer.SubtitleChecks(ctx, ref, p)
}

func NewRoutes(store *acquire.Store, flows ...*Flow) (*Routes, error) {
	if store == nil || len(flows) == 0 || len(flows) > 4 {
		return nil, errors.New("one to four acquisition roots are required")
	}
	r := &Routes{store: store, flows: make(map[string]*Flow)}
	for _, f := range flows {
		if f == nil || f.root == "" || f.store != store || r.flows[f.root] != nil {
			return nil, errors.New("invalid or duplicate acquisition root")
		}
		r.flows[f.root] = f
		r.keys = append(r.keys, f.root)
	}
	for _, f := range flows {
		f.scoped = true
	}
	return r, nil
}

func (r *Routes) Keys() []string { return slices.Clone(r.keys) }

func (r *Routes) Healthy(root string) bool {
	f := r.flows[root]
	return f != nil && f.StorageHealthy()
}

func (r *Routes) Flows() []*Flow {
	out := make([]*Flow, 0, len(r.keys))
	for _, key := range r.keys {
		out = append(out, r.flows[key])
	}
	return out
}

func (r *Routes) title(ctx context.Context, media string, id int64) (*Flow, error) {
	var root string
	switch media {
	case "movies":
		m, err := r.store.Movie(ctx, id)
		if err != nil {
			return nil, err
		}
		root = m.RootKey
	case "series":
		var err error
		root, err = r.store.SeriesRoot(ctx, id)
		if err != nil {
			return nil, err
		}
	default:
		return nil, ErrReleaseSelection
	}
	f := r.flows[root]
	if f == nil || !f.StorageHealthy() {
		return nil, ErrReleaseSelection
	}
	return f, nil
}

func (r *Routes) Preview(ctx context.Context, media string, id int64, season, episode int) (Offers, error) {
	f, err := r.title(ctx, media, id)
	if err != nil {
		return Offers{}, err
	}
	return f.Preview(ctx, media, id, season, episode)
}

func (r *Routes) Select(ctx context.Context, media string, id int64, season, episode int, selection string) (int64, error) {
	f, err := r.title(ctx, media, id)
	if err != nil {
		return 0, err
	}
	return f.Select(ctx, media, id, season, episode, selection)
}

func (r *Routes) ReRequest(ctx context.Context, id int64) (int64, error) {
	f, err := r.title(ctx, "movies", id)
	if err != nil {
		return 0, err
	}
	return f.ReRequest(ctx, id)
}

func (r *Routes) ResumeTV(ctx context.Context, batch int64, now time.Time) (int, error) {
	root, err := r.store.TVBatchRoot(ctx, batch)
	if err != nil {
		return 0, err
	}
	if f := r.flows[root]; f != nil && f.StorageHealthy() {
		return f.ResumeTV(ctx, batch, now)
	}
	return 0, acquire.ErrResumeUnsafe
}

func (r *Routes) PublicationHealth(ctx context.Context) (virtualimport.PublicationHealth, error) {
	if len(r.keys) == 1 {
		return r.flows[r.keys[0]].PublicationHealth(ctx)
	}
	out := virtualimport.PublicationHealth{Findings: []virtualimport.HealthFinding{}}
	for _, f := range r.Flows() {
		h, err := f.PublicationHealth(ctx)
		if err != nil {
			return out, err
		}
		out.Published += h.Published
		out.Healthy += h.Healthy
		out.Unconfirmed += h.Unconfirmed
		if h.Systemic != "" {
			out.Systemic = "one_or_more_storage_roots_unavailable"
		}
		for _, finding := range h.Findings {
			if len(out.Findings) == 500 {
				out.Truncated = true
				break
			}
			finding.Root = f.Root()
			out.Findings = append(out.Findings, finding)
		}
		out.Truncated = out.Truncated || h.Truncated
	}
	return out, nil
}

func (r *Routes) Handler(kind string) scheduler.Handler {
	return func(ctx context.Context, task scheduler.Task) scheduler.Outcome {
		f := r.flows[task.Library]
		if f == nil {
			return scheduler.Outcome{Result: scheduler.Deferred, Until: time.Now().Add(time.Minute), Detail: "assigned acquisition root is not configured"}
		}
		switch kind {
		case scheduler.KindMovieSearch:
			return f.MovieHandler(ctx, task)
		case scheduler.KindEpisodeSearch:
			return f.TVHandler(ctx, task)
		case scheduler.KindUpgradeSearch:
			return f.UpgradeHandler(ctx, task)
		default:
			return scheduler.Outcome{Result: scheduler.PermanentFailure, Detail: "unknown acquisition work"}
		}
	}
}
