// Package rsssync watches the indexers' recent feeds for releases of titles
// that are already wanted, the way an ARR's RSS sync does, but more narrowly.
//
// A feed item is matched only on exact identity attributes the indexer
// supplies: tmdbid or imdb for movies, tvdbid plus season for television.
// Titles are never parsed. An item that names no usable identity, that names
// two different wanted titles, or whose identities disagree is counted as
// ambiguous and ignored.
//
// A match never grabs a release and never creates work. It only asks the
// scheduler to bring the title's existing backlog search forward, once per
// (title, indexer item). The search then applies the normal profile,
// eligibility, budget, pause and approval rules.
package rsssync

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/indexers"
	"github.com/cineforgarr/cineforgarr/next/internal/movies"
	"github.com/cineforgarr/cineforgarr/next/internal/newznab"
	"github.com/cineforgarr/cineforgarr/next/internal/scheduler"
)

// FeedLimit is the number of newest items read from each feed per pass.
const FeedLimit = 100

// Movie is one wanted movie's identities.
type Movie struct {
	TMDB int64
	IMDb string // digits only, without "tt"; empty when unknown
}

// Season is one wanted season, keyed by the series' TVDB identifier.
type Season struct {
	Series int64 // TMDB series id, used in the task subject
	TVDB   int64
	Season int
}

// Wanted is the set of titles the backlog is currently searching for.
type Wanted struct {
	Movies  []Movie
	Seasons []Season
}

// Hit is a feed item that names exactly one wanted title.
type Hit struct {
	Kind, Subject, Cause string
}

// Feeds reads recent feed pages; indexers.Fixtures implements it.
type Feeds interface {
	Recent(ctx context.Context, kind indexers.MediaKind, limit, passesPerDay int, now time.Time) (indexers.RecentResult, error)
}

// Expediter brings an existing queued task forward; scheduler.Store
// implements it.
type Expediter interface {
	Expedite(ctx context.Context, kind, subject, cause string, now time.Time) (bool, error)
}

// Report summarizes one pass. Failed feeds do not hide other feeds' items.
type Report struct {
	Items     int                `json:"items"`
	Matched   int                `json:"matched"`
	Ambiguous int                `json:"ambiguous"`
	Expedited int                `json:"expedited"`
	Feeds     int                `json:"feeds"`
	Skipped   []indexers.Skipped `json:"skipped,omitempty"`
	Failed    []indexers.Skipped `json:"failed,omitempty"`
}

func (r Report) String() string {
	return fmt.Sprintf("%d feeds, %d items, %d matched, %d ambiguous, %d searches brought forward, %d feeds failed",
		r.Feeds, r.Items, r.Matched, r.Ambiguous, r.Expedited, len(r.Failed))
}

func imdbDigits(v string) string {
	v = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(v)), "tt")
	if v == "" || len(v) > 12 {
		return ""
	}
	for _, c := range v {
		if c < '0' || c > '9' {
			return ""
		}
	}
	return strings.TrimLeft(v, "0")
}

func positive(v string) int64 {
	n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

func cause(indexer string, r newznab.Result) string {
	return indexer + ":" + r.ID
}

// MatchMovies maps movie feed items to wanted movies. It returns the hits
// and the number of ambiguous items.
func MatchMovies(w []Movie, pages []indexers.FeedPage) ([]Hit, int) {
	byTMDB := map[int64]int64{}
	byIMDb := map[string]int64{}
	for _, m := range w {
		byTMDB[m.TMDB] = m.TMDB
		if d := imdbDigits(m.IMDb); d != "" {
			byIMDb[d] = m.TMDB
		}
	}
	var hits []Hit
	ambiguous := 0
	for _, p := range pages {
		for _, r := range p.Results {
			tmdb := positive(r.Attributes["tmdbid"])
			imdb := imdbDigits(r.Attributes["imdb"])
			if imdb == "" {
				imdb = imdbDigits(r.Attributes["imdbid"])
			}
			if tmdb == 0 && imdb == "" {
				continue // no identity: not a candidate, not ambiguous
			}
			a, okA := byTMDB[tmdb]
			b, okB := byIMDb[imdb]
			var target int64
			switch {
			case okA && okB && a != b:
				ambiguous++ // two wanted titles
				continue
			case okA:
				// A supplied IMDb id that belongs to no wanted title still
				// must agree with this title's, when that is known.
				if imdb != "" && !okB && knownIMDb(w, a) {
					ambiguous++
					continue
				}
				target = a
			case okB:
				if tmdb != 0 {
					ambiguous++ // TMDB names some other title
					continue
				}
				target = b
			default:
				continue
			}
			hits = append(hits, Hit{scheduler.KindMovieSearch, fmt.Sprintf("movie:%d", target), cause(p.Indexer, r)})
		}
	}
	return hits, ambiguous
}

func knownIMDb(w []Movie, tmdb int64) bool {
	for _, m := range w {
		if m.TMDB == tmdb {
			return imdbDigits(m.IMDb) != ""
		}
	}
	return false
}

// MatchSeasons maps TV feed items to wanted seasons by TVDB id and the
// item's season attribute. Items without a season are not season packs or
// episodes we can place, so they are ignored.
func MatchSeasons(w []Season, pages []indexers.FeedPage) ([]Hit, int) {
	type key struct {
		tvdb   int64
		season int
	}
	want := map[key][]int64{}
	for _, s := range w {
		if s.TVDB > 0 {
			k := key{s.TVDB, s.Season}
			want[k] = append(want[k], s.Series)
		}
	}
	var hits []Hit
	ambiguous := 0
	for _, p := range pages {
		for _, r := range p.Results {
			tvdb := positive(r.Attributes["tvdbid"])
			raw := strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(r.Attributes["season"])), "S")
			season, err := strconv.Atoi(raw)
			if tvdb == 0 || err != nil || season < 0 || season > 1000 {
				continue
			}
			series := want[key{tvdb, season}]
			switch len(series) {
			case 0:
				continue
			case 1:
				hits = append(hits, Hit{scheduler.KindEpisodeSearch, fmt.Sprintf("tv:%d:s%02d", series[0], season), cause(p.Indexer, r)})
			default:
				ambiguous++ // two library series share a TVDB id
			}
		}
	}
	return hits, ambiguous
}

// Run reads the movie feed when movies are wanted and the TV feed when
// seasons are wanted, and expedites each hit. Nothing is read when nothing
// is wanted.
func Run(ctx context.Context, feeds Feeds, w Wanted, exp Expediter, passesPerDay int, now time.Time) (Report, error) {
	var rep Report
	pass := func(kind indexers.MediaKind, match func([]indexers.FeedPage) ([]Hit, int)) error {
		res, err := feeds.Recent(ctx, kind, FeedLimit, passesPerDay, now)
		if err != nil {
			return err
		}
		rep.Feeds += len(res.Pages)
		rep.Skipped = append(rep.Skipped, res.Skipped...)
		rep.Failed = append(rep.Failed, res.Failed...)
		for _, p := range res.Pages {
			rep.Items += len(p.Results)
		}
		hits, amb := match(res.Pages)
		rep.Ambiguous += amb
		rep.Matched += len(hits)
		for _, h := range hits {
			moved, err := exp.Expedite(ctx, h.Kind, h.Subject, h.Cause, now)
			if err != nil {
				return err
			}
			if moved {
				rep.Expedited++
			}
		}
		return nil
	}
	if len(w.Movies) > 0 {
		if err := pass(indexers.Movies, func(p []indexers.FeedPage) ([]Hit, int) { return MatchMovies(w.Movies, p) }); err != nil {
			return rep, err
		}
	}
	if len(w.Seasons) > 0 {
		if err := pass(indexers.Television, func(p []indexers.FeedPage) ([]Hit, int) { return MatchSeasons(w.Seasons, p) }); err != nil {
			return rep, err
		}
	}
	return rep, nil
}

// Library is what WantedFrom reads; acquire.Store implements it.
type Library interface {
	Backlog(ctx context.Context, now time.Time) (acquire.Backlog, error)
	Movie(ctx context.Context, id int64) (movies.Record, error)
	SeriesTVDB(ctx context.Context, id int64) (int64, error)
}

// WantedFrom builds the wanted set from the backlog snapshot. A suspended
// backlog (open storage incident) wants nothing. Seasons of series without
// a TVDB id cannot be matched and are left out.
func WantedFrom(ctx context.Context, lib Library, now time.Time) (Wanted, error) {
	var w Wanted
	b, err := lib.Backlog(ctx, now)
	if err != nil || b.Suspended {
		return w, err
	}
	for _, m := range b.Movies {
		rec, err := lib.Movie(ctx, m.TMDBID)
		if err != nil {
			return w, err
		}
		w.Movies = append(w.Movies, Movie{TMDB: m.TMDBID, IMDb: rec.IMDbID})
	}
	tvdb := map[int64]int64{}
	for _, s := range b.Seasons {
		id, ok := tvdb[s.Series]
		if !ok {
			if id, err = lib.SeriesTVDB(ctx, s.Series); err != nil {
				return w, err
			}
			tvdb[s.Series] = id
		}
		if id > 0 {
			w.Seasons = append(w.Seasons, Season{Series: s.Series, TVDB: id, Season: s.Season})
		}
	}
	return w, nil
}
