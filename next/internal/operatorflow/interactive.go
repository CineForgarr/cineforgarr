package operatorflow

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/indexers"
	"github.com/cineforgarr/cineforgarr/next/internal/newznab"
	"github.com/cineforgarr/cineforgarr/next/internal/release"
	"github.com/cineforgarr/cineforgarr/next/internal/search"
	"github.com/cineforgarr/cineforgarr/next/internal/secrets"
)

var ErrReleaseSelection = errors.New("release no longer eligible or outside the selected scope")

var ErrSiloNotReady = errors.New("live acquisition requires Silo file scan and catalog path access")

type OfferedRelease struct {
	release.Candidate
	Indexer string `json:"indexer"`
	Reason  string `json:"reason"`
}

type RejectedRelease struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Indexer string `json:"indexer"`
	Reason  string `json:"reason"`
	// CooldownUntil is set when the release failed definitively earlier and
	// cannot be selected again before this time.
	CooldownUntil *time.Time `json:"cooldown_until,omitempty"`
}

// ReasonCoolingDown marks a ranked release withheld from selection because an
// earlier attempt with it failed definitively.
const ReasonCoolingDown = "release_cooling_down"

type Offers struct {
	Ranked   []OfferedRelease  `json:"ranked"`
	Rejected []RejectedRelease `json:"rejected"`
}

type previewIndex struct {
	indexers.Fixtures
	seen  map[string]indexers.Sourced
	book  *resultBook
	usage indexers.Usage
}

func (p *previewIndex) collect(ctx context.Context, kind indexers.MediaKind, req newznab.SearchRequest) (newznab.Page, error) {
	found, err := p.Fixtures.SearchFor(ctx, kind, req, time.Now(), p.usage)
	found.Results = p.book.usable(found.Results)
	p.book.record(found.Results)
	out := newznab.Page{NextOffset: -1}
	for _, result := range found.Results {
		out.Results = append(out.Results, result.Result)
		p.seen[result.Result.ID] = result
	}
	return out, err
}
func (p *previewIndex) SearchMovie(ctx context.Context, req newznab.SearchRequest) ([]newznab.Result, error) {
	out, err := p.collect(ctx, indexers.Movies, req)
	return out.Results, err
}
func (p *previewIndex) SearchTVPage(ctx context.Context, req newznab.SearchRequest) (newznab.Page, error) {
	return p.collect(ctx, indexers.Television, req)
}

// offerScope identifies how Select will reference a release, so the preview
// can look up cooldowns for exactly the reference a selection would use.
type offerScope struct {
	kind    string
	subject int64
	episode int
}

func (f *Flow) materializeOffers(ctx context.Context, scope offerScope, index *previewIndex, accepted []release.Candidate, rejected []release.Rejection) (Offers, error) {
	redact := func(s string) string {
		s = secrets.RedactQuery(s)
		if vault, ok := f.indexers.Credentials.(indexers.Redactor); ok {
			s = vault.Redact(s)
		}
		return s
	}
	refs := map[string]string{}
	var lookup []string
	for _, row := range accepted {
		if ref, ok := f.refs.Peek(scope.kind, scope.subject, scope.episode, row.ID); ok {
			refs[row.ID] = ref
			lookup = append(lookup, ref)
		}
	}
	cooling, err := f.store.ReleaseCooldowns(ctx, lookup, time.Now())
	if err != nil {
		return Offers{}, err
	}
	out := Offers{Ranked: []OfferedRelease{}, Rejected: []RejectedRelease{}}
	for _, row := range accepted {
		if until, ok := cooling[refs[row.ID]]; ok {
			out.Rejected = append(out.Rejected, RejectedRelease{ID: row.ID, Title: redact(row.Title), Indexer: index.seen[row.ID].Indexer,
				Reason: ReasonCoolingDown, CooldownUntil: &until})
			continue
		}
		row.Title = redact(row.Title)
		for _, attr := range []*release.Attribute{&row.Quality, &row.Source, &row.Codec, &row.Audio, &row.Language, &row.HDR, &row.Group, &row.Revision, &row.Edition} {
			attr.Value = redact(attr.Value)
		}
		out.Ranked = append(out.Ranked, OfferedRelease{Candidate: row, Indexer: index.seen[row.ID].Indexer,
			Reason: fmt.Sprintf("Quality tier %d (0 is preferred); preference score %d. Release-name attributes are not verified.", row.Tier, row.Score)})
	}
	for _, row := range rejected {
		source := index.seen[row.ID]
		out.Rejected = append(out.Rejected, RejectedRelease{ID: row.ID, Title: redact(source.Result.Title), Indexer: source.Indexer, Reason: row.Reason})
	}
	return out, nil
}

// coolingDown reports whether the preview withheld selection because the
// release is cooling down.
func (o Offers) coolingDown(id string) bool {
	for _, row := range o.Rejected {
		if row.ID == id && row.Reason == ReasonCoolingDown {
			return true
		}
	}
	return false
}

func (f *Flow) movieOffers(ctx context.Context, id int64) (Offers, error) {
	return f.movieOffersFor(ctx, id, indexers.Interactive)
}

func (f *Flow) movieOffersFor(ctx context.Context, id int64, usage indexers.Usage) (Offers, error) {
	if err := f.knownMovie(ctx, id); err != nil {
		return Offers{}, err
	}
	rec, err := f.store.Movie(ctx, id)
	if err != nil {
		return Offers{}, err
	}
	if rec.RootKey != f.root {
		return Offers{}, ErrReleaseSelection
	}
	profile, err := f.store.Profile(ctx, rec.ProfileKey)
	if err != nil {
		return Offers{}, err
	}
	index := &previewIndex{Fixtures: f.indexers, seen: map[string]indexers.Sourced{}, book: f.book, usage: usage}
	p, err := search.PreviewMovie(ctx, index, search.MovieRequest{IDType: "tmdbid", ID: strconv.FormatInt(id, 10), Limit: 20, IMDbID: rec.IMDbID},
		search.MovieIdentity{Title: rec.Title, Year: rec.Year(), Aliases: rec.Aliases}, profile.Selection)
	if err != nil {
		return Offers{}, err
	}
	return f.materializeOffers(ctx, offerScope{"m", id, 0}, index, p.Ranked, p.Rejected)
}

func (f *Flow) tvOffers(ctx context.Context, id int64, season, episode int) (Offers, []int64, error) {
	if episode < 0 || episode > 9999 || season < 0 || season > 999 || (f.fixture != nil && (season != 1 || episode > fixtureMaxEpisode(id))) {
		return Offers{}, nil, ErrReleaseSelection
	}
	detail, err := f.store.SeriesDetail(ctx, id, time.Now())
	if err != nil {
		return Offers{}, nil, err
	}
	if detail.Root != f.root {
		return Offers{}, nil, ErrReleaseSelection
	}
	title, tvdb, err := f.seriesIdentity(ctx, id, detail.Title)
	if err != nil {
		return Offers{}, nil, err
	}
	states, err := f.store.SeasonStates(ctx, id, season, time.Now())
	if err != nil {
		return Offers{}, nil, err
	}
	profile, err := f.store.Profile(ctx, detail.Profile)
	if err != nil {
		return Offers{}, nil, err
	}
	wanted := map[int]int64{}
	var targets []int64
	for _, st := range states {
		if !st.Missing || st.Claimed || st.HasActiveAsset {
			continue
		}
		for _, ep := range detail.Episodes {
			if st.ID == ep.ID && (episode == 0 || ep.Episode == episode) {
				wanted[ep.Episode] = ep.ID
				targets = append(targets, ep.ID)
			}
		}
	}
	if len(targets) == 0 {
		return Offers{}, nil, ErrReleaseSelection
	}
	req := search.TVRequest{SeriesTitle: title, TVDBID: tvdb, Season: season, Wanted: wanted, PreferPack: episode == 0, Limit: tvSearchLimit(episode == 0, 20), Year: seriesYear(detail.Episodes)}
	if episode != 0 {
		req.Episode = &episode
	}
	index := &previewIndex{Fixtures: f.indexers, seen: map[string]indexers.Sourced{}, book: f.book, usage: indexers.Interactive}
	p, err := search.PreviewTV(ctx, index, req, profile.Selection)
	if err != nil {
		return Offers{}, nil, err
	}
	var ranked []release.Candidate
	for _, row := range p.Ranked {
		if row.TV.Pack != (episode == 0) {
			p.Rejected = append(p.Rejected, release.Rejection{ID: row.ID, Reason: "release_does_not_match_selection_scope"})
		} else {
			ranked = append(ranked, row.Candidate)
		}
	}
	out, err := f.materializeOffers(ctx, offerScope{"t", id, episode}, index, ranked, p.Rejected)
	if err != nil {
		return Offers{}, nil, err
	}
	return out, targets, nil
}

func (f *Flow) Preview(ctx context.Context, media string, id int64, season, episode int) (Offers, error) {
	if media == "movies" {
		return f.movieOffers(ctx, id)
	}
	out, _, err := f.tvOffers(ctx, id, season, episode)
	return out, err
}

func (f *Flow) Select(ctx context.Context, media string, id int64, season, episode int, selection string) (int64, error) {
	if selection == "" || len(selection) > 128 || !f.StorageHealthy() {
		return 0, ErrReleaseSelection
	}
	if f.Live() {
		// A catalog-only credential can see a title but cannot trigger a file
		// scan. Check before creating a reservation that could spend a grab.
		caps, err := f.library.Server.Capabilities(ctx)
		if err != nil || !caps.Autoscan || !caps.Catalog {
			return 0, ErrSiloNotReady
		}
	}
	now := time.Now()
	if media == "movies" {
		out, err := f.movieOffers(ctx, id)
		if err != nil {
			return 0, err
		}
		for _, row := range out.Ranked {
			if row.ID == selection {
				ref, err := f.refs.Ref(ctx, "m", id, 0, selection)
				if err != nil {
					return 0, err
				}
				j, _, err := f.store.RequestManualMovieRelease(ctx, id, ref, row.Quality.Value, now)
				return j.ID, err
			}
		}
		if out.coolingDown(selection) {
			return 0, acquire.ErrReleaseCooldown
		}
		return 0, ErrReleaseSelection
	}
	out, targets, err := f.tvOffers(ctx, id, season, episode)
	if err != nil {
		return 0, err
	}
	for _, row := range out.Ranked {
		if row.ID == selection {
			ref, err := f.refs.Ref(ctx, "t", id, episode, selection)
			if err != nil {
				return 0, err
			}
			return f.store.ReserveOperatorTV(ctx, id, season, targets, ref, row.Candidate, now)
		}
	}
	if out.coolingDown(selection) {
		return 0, acquire.ErrReleaseCooldown
	}
	return 0, ErrReleaseSelection
}

func (f *Flow) ReRequest(ctx context.Context, id int64) (int64, error) {
	if !f.StorageHealthy() {
		return 0, ErrReleaseSelection
	}
	if err := f.knownMovie(ctx, id); err != nil {
		return 0, err
	}
	r, err := f.store.Movie(ctx, id)
	if err != nil {
		return 0, err
	}
	if r.RootKey != f.root {
		return 0, ErrReleaseSelection
	}
	j, err := f.store.RequestMovieReacquisition(ctx, id, "", time.Now())
	return j.ID, err
}
