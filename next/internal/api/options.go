package api

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/movies"
	"github.com/cineforgarr/cineforgarr/next/internal/operatorflow"
	"github.com/cineforgarr/cineforgarr/next/internal/prefs"
	"github.com/cineforgarr/cineforgarr/next/internal/release"
	"github.com/cineforgarr/cineforgarr/next/internal/scheduler"
	"github.com/cineforgarr/cineforgarr/next/internal/television"
)

// Option is one choice in a backend-driven form control.
type Option struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// CatalogStatus says whether title search and adding are possible here, and
// why not when they are not.
type CatalogStatus struct {
	MovieSearch  bool   `json:"movie_search"`
	SeriesSearch bool   `json:"series_search"`
	SeriesAdd    bool   `json:"series_add"`
	Source       string `json:"source"`
	Reason       string `json:"reason,omitempty"`
}

// Options are the known values forms offer as choices instead of free text.
type Options struct {
	Release           map[string][]string `json:"release"`
	QualityPresets    []release.Preset    `json:"quality_presets"`
	LibraryRoots      []Option            `json:"library_roots"`
	AddRoot           string              `json:"add_root"`
	TaskKinds         []Option            `json:"task_kinds"`
	SeriesMonitoring  []Option            `json:"series_monitoring"`
	IndexerCategories []Option            `json:"indexer_categories"`
	DiscoverySources  []Option            `json:"discovery_sources"`
	Genres            []string            `json:"genres"`
	Languages         []Option            `json:"languages"`
	Catalog           CatalogStatus       `json:"catalog"`
	// Storage lists storage destinations and whether each can take new titles.
	Storage []StorageDestination `json:"storage_destinations"`
}

var taskKinds = []Option{
	{scheduler.KindMovieSearch, "Movie searches"}, {scheduler.KindEpisodeSearch, "Episode searches"},
	{scheduler.KindUpgradeSearch, "Upgrade searches"}, {scheduler.KindAvailability, "Availability checks"},
	{scheduler.KindDiscovery, "Discovery"}, {scheduler.KindImportPoll, "Import checks"}, {scheduler.KindFeedSync, "Feed sync"},
}

// seriesMonitoring are the modes offered when adding a series; seasons and
// episodes need explicit selections made on the series page.
var seriesMonitoring = []Option{
	{string(television.All), "All episodes"}, {string(television.Future), "Future episodes only"},
	{string(television.Missing), "Missing episodes"}, {string(television.None), "Do not monitor yet"},
}

// Standard Newznab categories; indexers may also report their own.
var indexerCategories = []Option{
	{"2000", "Movies (all)"}, {"2030", "Movies · SD"}, {"2040", "Movies · HD"}, {"2045", "Movies · UHD"}, {"2050", "Movies · Blu-ray"},
	{"5000", "TV (all)"}, {"5030", "TV · SD"}, {"5040", "TV · HD"}, {"5045", "TV · UHD"},
}

// TMDB's movie and TV genre names, which list candidates use.
var genres = []string{"Action", "Action & Adventure", "Adventure", "Animation", "Comedy", "Crime", "Documentary", "Drama",
	"Family", "Fantasy", "History", "Horror", "Kids", "Music", "Mystery", "News", "Reality", "Romance", "Sci-Fi & Fantasy",
	"Science Fiction", "Soap", "Talk", "Thriller", "War", "War & Politics", "Western"}

var languages = []Option{
	{"en", "English"}, {"fr", "French"}, {"de", "German"}, {"es", "Spanish"}, {"it", "Italian"}, {"ja", "Japanese"},
	{"ko", "Korean"}, {"zh", "Chinese"}, {"pt", "Portuguese"}, {"ru", "Russian"}, {"hi", "Hindi"}, {"nl", "Dutch"},
	{"sv", "Swedish"}, {"da", "Danish"}, {"no", "Norwegian"}, {"pl", "Polish"},
}

func (s *Server) catalogStatus() CatalogStatus {
	_, ms := s.MovieMetadata.(movies.Searcher)
	_, ss := s.SeriesMetadata.(television.Searcher)
	st := CatalogStatus{MovieSearch: ms, SeriesSearch: ss, SeriesAdd: s.SeriesMetadata != nil && s.virtualRuntime(), Source: "none"}
	if _, fixture := s.MovieMetadata.(operatorflow.Metadata); fixture {
		st.Source = "synthetic"
	} else if s.MovieMetadata != nil {
		st.Source = "live"
	}
	switch {
	case s.MovieMetadata == nil:
		st.Reason = "No metadata source is configured, so titles cannot be looked up or added."
	case !ms || !ss:
		st.Reason = "Title search is not available from the configured metadata source. Live TMDB title search is not enabled in this build; nothing is sent to a provider."
	}
	return st
}

func (s *Server) options(r *http.Request) (Options, error) {
	ctx := r.Context()
	o := Options{Release: release.Vocabulary(), QualityPresets: release.Presets(), AddRoot: s.acquisitionRoot(),
		TaskKinds: taskKinds, SeriesMonitoring: seriesMonitoring, IndexerCategories: indexerCategories,
		Genres: genres, Languages: languages, Catalog: s.catalogStatus(), DiscoverySources: []Option{}}
	roots := []string{s.acquisitionRoot()}
	if s.VirtualRoutes != nil {
		roots = append(roots, s.VirtualRoutes.Keys()...)
	}
	ms, err := s.Acquire.MovieSummaries(ctx, s.now())
	if err != nil {
		return o, err
	}
	for _, m := range ms {
		roots = append(roots, m.Root)
	}
	ss, err := s.Acquire.SeriesSummaries(ctx, s.now())
	if err != nil {
		return o, err
	}
	for _, x := range ss {
		roots = append(roots, x.Root)
	}
	for _, root := range roots {
		if root != "" && !slices.ContainsFunc(o.LibraryRoots, func(x Option) bool { return x.Value == root }) {
			label := root
			if root == operatorflow.RootKey {
				label = "Synthetic virtual library (fixture)"
			}
			o.LibraryRoots = append(o.LibraryRoots, Option{root, label})
		}
	}
	if o.Storage, err = s.destinations(ctx); err != nil {
		return o, err
	}
	if s.Discovery != nil {
		_, lists, err := s.Discovery.Lists(ctx)
		if err != nil {
			return o, err
		}
		for _, l := range lists {
			o.DiscoverySources = append(o.DiscoverySources, Option{"list:" + l.Name, "List: " + l.Name})
		}
	}
	return o, nil
}

// metadataFail explains metadata provider errors in words people can act on;
// anything else is an internal error.
func (s *Server) metadataFail(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, movies.ErrMetadataAuth):
		writeError(w, http.StatusBadGateway, "The metadata service refused the saved credentials. Check the API key or token in the metadata settings.")
	case errors.Is(err, movies.ErrMetadataRateLimit):
		writeError(w, http.StatusServiceUnavailable, "The metadata service asked us to slow down. Try the search again in a minute.")
	case errors.Is(err, movies.ErrMetadataUnavailable):
		writeError(w, http.StatusServiceUnavailable, "The metadata service could not be reached. Check the internet connection and try again.")
	default:
		s.fail(w, r, err)
	}
}

// CatalogResult is one title found by catalog search.
type CatalogResult struct {
	Media     string `json:"media"`
	TMDBID    int64  `json:"tmdb_id"`
	Title     string `json:"title"`
	Year      int    `json:"year,omitempty"`
	Status    string `json:"status,omitempty"`
	InLibrary bool   `json:"in_library"`
}

type CatalogSearch struct {
	CatalogStatus
	Results []CatalogResult `json:"results"`
}

const catalogLimit = 20

func (s *Server) optionRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/options", func(w http.ResponseWriter, r *http.Request) {
		o, err := s.options(r)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, o)
	})
	m.HandleFunc("GET /api/v1/catalog/search", func(w http.ResponseWriter, r *http.Request) {
		media, q := r.URL.Query().Get("media"), strings.TrimSpace(r.URL.Query().Get("q"))
		if media != "movie" && media != "series" {
			s.fail(w, r, badRequest("media must be movie or series"))
			return
		}
		if q == "" || utf8.RuneCountInString(q) > 100 {
			s.fail(w, r, badRequest("enter 1 to 100 characters"))
			return
		}
		ctx := r.Context()
		out := CatalogSearch{CatalogStatus: s.catalogStatus(), Results: []CatalogResult{}}
		if media == "movie" {
			search, ok := s.MovieMetadata.(movies.Searcher)
			if !ok {
				writeJSON(w, http.StatusOK, out)
				return
			}
			found, err := search.SearchMovies(ctx, q, catalogLimit)
			if err != nil {
				s.metadataFail(w, r, err)
				return
			}
			have, err := s.Acquire.MovieSummaries(ctx, s.now())
			if err != nil {
				s.fail(w, r, err)
				return
			}
			for _, md := range found {
				out.Results = append(out.Results, CatalogResult{Media: "movie", TMDBID: md.TMDBID, Title: md.Title, Year: md.Year(),
					InLibrary: slices.ContainsFunc(have, func(x acquire.MovieSummary) bool { return x.TMDBID == md.TMDBID })})
			}
		} else {
			search, ok := s.SeriesMetadata.(television.Searcher)
			if !ok {
				writeJSON(w, http.StatusOK, out)
				return
			}
			found, err := search.SearchSeries(ctx, q, catalogLimit)
			if err != nil {
				s.metadataFail(w, r, err)
				return
			}
			have, err := s.Acquire.SeriesSummaries(ctx, s.now())
			if err != nil {
				s.fail(w, r, err)
				return
			}
			for _, sr := range found {
				out.Results = append(out.Results, CatalogResult{Media: "series", TMDBID: sr.TMDBID, Title: sr.Title, Status: string(sr.Status),
					InLibrary: slices.ContainsFunc(have, func(x acquire.SeriesSummary) bool { return x.TMDBID == sr.TMDBID })})
			}
		}
		writeJSON(w, http.StatusOK, out)
	})
	m.HandleFunc("GET /api/v1/preferences", func(w http.ResponseWriter, r *http.Request) {
		var p prefs.Preferences
		if s.Prefs != nil {
			var err error
			if p, err = s.Prefs.Get(); err != nil {
				s.fail(w, r, err)
				return
			}
		}
		writeJSON(w, http.StatusOK, p)
	})
	m.HandleFunc("PUT /api/v1/preferences", func(w http.ResponseWriter, r *http.Request) {
		if s.Prefs == nil {
			writeError(w, http.StatusConflict, "preferences are not stored on this server")
			return
		}
		var p prefs.Preferences
		if !decode(w, r, &p) {
			return
		}
		if err := s.Prefs.Set(p); errors.Is(err, prefs.ErrInvalid) {
			s.fail(w, r, badRequest("invalid preferences"))
			return
		} else if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, p)
	})
}

// checkAddRoot accepts an empty root (the default) or the configured one.
func (s *Server) checkAddRoot(root string) error {
	if root != "" && root != s.acquisitionRoot() && !s.rootServed(root) {
		return badRequest("that storage is not available for new titles")
	}
	return nil
}
