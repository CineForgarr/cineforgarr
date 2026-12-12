package search

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"sort"
	"strconv"

	"github.com/cineforgarr/cineforgarr/next/internal/newznab"
	"github.com/cineforgarr/cineforgarr/next/internal/release"
	"github.com/cineforgarr/cineforgarr/next/internal/television"
)

type TVIndexer interface {
	SearchTVPage(context.Context, newznab.SearchRequest) (newznab.Page, error)
}

type TVRequest struct {
	SeriesTitle string
	TVDBID      int64
	Season      int
	Episode     *int
	// Wanted maps canonical aired numbers to episode IDs eligible for this
	// search. It comes from catalog/monitoring, not the indexer response.
	Wanted        map[int]int64
	PreferPack    bool
	Limit, Offset int
	// Year is the year the series first aired, from the catalog. Release
	// names may disambiguate a series with exactly this year between the
	// title and the season token ("Show.1954.S01"); no other year matches.
	Year int
}

type TVCandidate struct {
	release.Candidate
	AdvertisedEpisodeIDs []int64 `json:"advertised_episode_ids,omitempty"`
}

type TVPreview struct {
	Ranked     []TVCandidate       `json:"ranked"`
	Rejected   []release.Rejection `json:"rejected"`
	NextOffset int                 `json:"next_offset"`
}

var seasonToken = regexp.MustCompile(`^s[0-9]{1,3}(e[0-9]{1,4})*$`)

// PreviewTV ranks bounded Newznab episode/season results. Pack preference is
// explicit; an advertised pack gets no actual episode coverage here.
func PreviewTV(ctx context.Context, indexer TVIndexer, req TVRequest, prefs release.Preferences) (TVPreview, error) {
	title := titleTokens(req.SeriesTitle)
	if indexer == nil || !validTitle(req.SeriesTitle) || req.Season < 0 || req.Season > 999 || len(req.Wanted) == 0 || len(req.Wanted) > 200 {
		return TVPreview{}, errors.New("invalid television search request")
	}
	unique := map[int64]bool{}
	for number, id := range req.Wanted {
		if number < 1 || number > 9999 || !television.ValidID(id) || unique[id] {
			return TVPreview{}, errors.New("ambiguous requested episode scope")
		}
		unique[id] = true
	}
	if req.Episode != nil && (len(req.Wanted) != 1 || req.Wanted[*req.Episode] == 0) {
		return TVPreview{}, errors.New("episode search must target one known episode")
	}
	wire := newznab.SearchRequest{Title: req.SeriesTitle, Season: &req.Season, Episode: req.Episode, Limit: req.Limit, Offset: req.Offset}
	if req.TVDBID != 0 {
		if !television.ValidID(req.TVDBID) {
			return TVPreview{}, errors.New("invalid TVDB ID")
		}
		wire.Title, wire.IDType, wire.ID = "", "tvdbid", strconv.FormatInt(req.TVDBID, 10)
	}
	page, err := indexer.SearchTVPage(ctx, wire)
	if err != nil {
		return TVPreview{}, mapIndexerFault(err)
	}
	out := TVPreview{NextOffset: page.NextOffset}
	var candidates []release.Candidate
	advertised := map[string][]int64{}
	ids := map[string]int{}
	for _, r := range page.Results {
		ids[r.ID]++
	}
	for i, c := range parse(page.Results) {
		tokens := titleTokens(c.Title)
		why := ""
		if c.ID == "" || ids[c.ID] != 1 {
			why = "ambiguous_release_identity"
		} else if providerIDConflict(page.Results[i].Attributes, []string{"tvdbid", "tvdb"}, strconv.FormatInt(req.TVDBID, 10), false) {
			why = "series_provider_id_conflict"
		} else if !seriesTitleMatches(tokens, title, req.Year) {
			why = "series_title_mismatch"
		} else if c.TV.Evidence != release.Inferred || c.TV.Season == nil || *c.TV.Season != req.Season {
			why = "unresolved_episode_scope"
		} else if c.TV.Pack && req.Episode != nil {
			why = "season_pack_for_single_episode"
		}
		var predicted []int64
		if why == "" {
			for _, n := range c.TV.Episodes {
				id, ok := req.Wanted[n]
				if !ok {
					why = "contains_unrequested_episode"
					break
				}
				predicted = append(predicted, id)
			}
		}
		if why != "" {
			out.Rejected = append(out.Rejected, release.Rejection{ID: c.ID, Reason: why})
			continue
		}
		advertised[c.ID] = predicted
		prefix := len(title) + 1 // include the season/episode token
		if req.Year > 0 && tokens[len(title)] == strconv.Itoa(req.Year) {
			prefix++
		}
		candidates = append(candidates, releaseAfterIdentity(c, prefix))
	}
	ranked, rejected := release.Evaluate(candidates, prefs)
	out.Rejected = append(out.Rejected, rejected...)
	for _, c := range ranked {
		out.Ranked = append(out.Ranked, TVCandidate{Candidate: c, AdvertisedEpisodeIDs: advertised[c.ID]})
	}
	sort.SliceStable(out.Ranked, func(i, j int) bool {
		a, b := out.Ranked[i], out.Ranked[j]
		if a.Tier != b.Tier {
			return a.Tier < b.Tier
		}
		if a.TV.Pack != b.TV.Pack {
			return a.TV.Pack == req.PreferPack
		}
		return len(a.AdvertisedEpisodeIDs) > len(b.AdvertisedEpisodeIDs)
	})
	return out, nil
}

// seriesTitleMatches requires the release name to start with the series
// title, optionally followed by the series' own first-air year, and then a
// season token.
func seriesTitleMatches(tokens, title []string, year int) bool {
	if len(tokens) <= len(title) || !slices.Equal(tokens[:len(title)], title) {
		return false
	}
	rest := tokens[len(title):]
	if year > 0 && len(rest) > 1 && rest[0] == strconv.Itoa(year) {
		rest = rest[1:]
	}
	return seasonToken.MatchString(rest[0])
}
