// Package migrate plans and applies a move from Radarr or Sonarr using the
// operator's own JSON exports (the documented `/api/v3/movie` and
// `/api/v3/series` list responses). It never contacts an ARR instance, never
// reads or touches media files, and never imports credentials or history.
//
// Planning is read-only. Applying adds catalog entries only; files the old
// tool already holds are reported so they can be adopted separately.
package migrate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/movies"
	"github.com/cineforgarr/cineforgarr/next/internal/release"
	"github.com/cineforgarr/cineforgarr/next/internal/television"
)

type Kind string

const (
	Radarr Kind = "radarr"
	Sonarr Kind = "sonarr"
)

// ErrInvalidExport marks problems with the uploaded document itself.
var ErrInvalidExport = errors.New("invalid export")

// MaxItems bounds one export.
const MaxItems = 50_000

// Only the fields used are decoded; everything else in an export is ignored.
type radarrMovie struct {
	Title            string `json:"title"`
	Year             int    `json:"year"`
	TMDBID           int64  `json:"tmdbId"`
	IMDbID           string `json:"imdbId"`
	Monitored        bool   `json:"monitored"`
	QualityProfileID int    `json:"qualityProfileId"`
	RootFolderPath   string `json:"rootFolderPath"`
	Path             string `json:"path"`
	HasFile          bool   `json:"hasFile"`
	InCinemas        string `json:"inCinemas"`
	DigitalRelease   string `json:"digitalRelease"`
	PhysicalRelease  string `json:"physicalRelease"`
	MovieFile        *struct {
		RelativePath string `json:"relativePath"`
		Quality      struct {
			Quality struct {
				Name       string `json:"name"`
				Resolution int    `json:"resolution"`
			} `json:"quality"`
		} `json:"quality"`
	} `json:"movieFile"`
}

type sonarrSeries struct {
	Title            string `json:"title"`
	Year             int    `json:"year"`
	TVDBID           int64  `json:"tvdbId"`
	TMDBID           int64  `json:"tmdbId"`
	Monitored        bool   `json:"monitored"`
	QualityProfileID int    `json:"qualityProfileId"`
	RootFolderPath   string `json:"rootFolderPath"`
	Path             string `json:"path"`
	Statistics       *struct {
		EpisodeFileCount int `json:"episodeFileCount"`
	} `json:"statistics"`
}

// Mapping translates the old tool's profiles and root folders. Keys are the
// ARR quality profile ID (as a string) and the root folder path.
type Mapping struct {
	Profiles map[string]string `json:"profiles"`
	Roots    map[string]string `json:"roots"`
}

type Outcome string

const (
	WouldAdd       Outcome = "would_add"
	Added          Outcome = "added"
	AlreadyPresent Outcome = "already_present"
	RemovedBefore  Outcome = "removed_by_operator"
	NeedsMapping   Outcome = "needs_mapping"
	NeedsMetadata  Outcome = "needs_metadata"
	Invalid        Outcome = "invalid"
	Failed         Outcome = "failed"
)

type Row struct {
	Media     string  `json:"media"`
	TMDBID    int64   `json:"tmdb_id,omitempty"`
	TVDBID    int64   `json:"tvdb_id,omitempty"`
	Title     string  `json:"title"`
	Year      int     `json:"year,omitempty"`
	Monitored bool    `json:"monitored"`
	Profile   string  `json:"profile,omitempty"`
	Root      string  `json:"root,omitempty"`
	Outcome   Outcome `json:"outcome"`
	Reason    string  `json:"reason"`
	// ExistingFile notes a file the old tool holds; nothing is done to it.
	ExistingFile string `json:"existing_file,omitempty"`
}

// Seen lists one ARR profile or root found in the export, with its mapping.
type Seen struct {
	Key      string `json:"key"`
	Count    int    `json:"count"`
	MappedTo string `json:"mapped_to,omitempty"`
}

type Plan struct {
	Kind     Kind            `json:"kind"`
	Applied  bool            `json:"applied"`
	Profiles []Seen          `json:"profiles"`
	Roots    []Seen          `json:"roots"`
	Counts   map[Outcome]int `json:"counts"`
	Rows     []Row           `json:"rows"`
}

type Catalog interface {
	CatalogMembership(ctx context.Context, media string, id int64) (present, removed bool, err error)
	Profiles(context.Context) ([]release.Profile, error)
}

// Writer is the catalog subset Apply needs.
type Writer interface {
	Catalog
	StageMigratedMovie(context.Context, movies.Metadata, string, string, time.Time) error
	StageMigratedSeries(context.Context, television.Series, string, string, time.Time) error
}

var _ Writer = (*acquire.Store)(nil)

// rootOf returns the root folder of an item, falling back to the parent of
// its path. Trailing separators are ignored.
func rootOf(root, p string) string {
	root = strings.TrimRight(root, "/\\")
	if root != "" {
		return root
	}
	p = strings.TrimRight(strings.ReplaceAll(p, "\\", "/"), "/")
	if p == "" {
		return ""
	}
	return path.Dir(p)
}

func normRoots(m map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range m {
		out[strings.TrimRight(k, "/\\")] = v
	}
	return out
}

// releaseDate picks the earliest known release date in YYYY-MM-DD form.
func releaseDate(dates ...string) string {
	best := ""
	for _, d := range dates {
		if len(d) < 10 {
			continue
		}
		if _, err := time.Parse(time.DateOnly, d[:10]); err != nil {
			continue
		}
		if best == "" || d[:10] < best {
			best = d[:10]
		}
	}
	return best
}

type item struct {
	row       Row
	profileID string
	rootPath  string
	meta      movies.Metadata
}

func decode(kind Kind, raw []byte) ([]item, error) {
	if raw = bytes.TrimSpace(raw); len(raw) == 0 || raw[0] != '[' {
		return nil, fmt.Errorf("%w: expected an array of titles", ErrInvalidExport)
	}
	var out []item
	switch kind {
	case Radarr:
		var list []radarrMovie
		if err := json.Unmarshal(raw, &list); err != nil {
			return nil, fmt.Errorf("%w: not a Radarr movie export (%v)", ErrInvalidExport, err)
		}
		if len(list) > MaxItems {
			return nil, fmt.Errorf("%w: more than %d movies", ErrInvalidExport, MaxItems)
		}
		for _, m := range list {
			it := item{row: Row{Media: "movie", TMDBID: m.TMDBID, Title: strings.TrimSpace(m.Title), Year: m.Year, Monitored: m.Monitored},
				profileID: strconv.Itoa(m.QualityProfileID), rootPath: rootOf(m.RootFolderPath, m.Path)}
			date := releaseDate(m.InCinemas, m.DigitalRelease, m.PhysicalRelease)
			if date == "" && m.Year > 1800 && m.Year < 3000 {
				date = fmt.Sprintf("%04d-01-01", m.Year)
			}
			it.meta = movies.Metadata{TMDBID: m.TMDBID, IMDbID: m.IMDbID, Title: it.row.Title, ReleaseDate: date}
			if m.HasFile && m.MovieFile != nil {
				q := m.MovieFile.Quality.Quality
				it.row.ExistingFile = m.MovieFile.RelativePath
				if q.Name != "" {
					it.row.ExistingFile += " (" + q.Name + ")"
				}
			} else if m.HasFile {
				it.row.ExistingFile = "file present"
			}
			out = append(out, it)
		}
	case Sonarr:
		var list []sonarrSeries
		if err := json.Unmarshal(raw, &list); err != nil {
			return nil, fmt.Errorf("%w: not a Sonarr series export (%v)", ErrInvalidExport, err)
		}
		if len(list) > MaxItems {
			return nil, fmt.Errorf("%w: more than %d series", ErrInvalidExport, MaxItems)
		}
		for _, s := range list {
			it := item{row: Row{Media: "series", TMDBID: s.TMDBID, TVDBID: s.TVDBID, Title: strings.TrimSpace(s.Title), Year: s.Year, Monitored: s.Monitored},
				profileID: strconv.Itoa(s.QualityProfileID), rootPath: rootOf(s.RootFolderPath, s.Path)}
			if s.Statistics != nil && s.Statistics.EpisodeFileCount > 0 {
				it.row.ExistingFile = fmt.Sprintf("%d episode files", s.Statistics.EpisodeFileCount)
			}
			out = append(out, it)
		}
	default:
		return nil, fmt.Errorf("%w: kind must be radarr or sonarr", ErrInvalidExport)
	}
	return out, nil
}

func seen(counts map[string]int, mapping map[string]string) []Seen {
	out := make([]Seen, 0, len(counts))
	for k, n := range counts {
		out = append(out, Seen{Key: k, Count: n, MappedTo: mapping[k]})
	}
	slices.SortFunc(out, func(a, b Seen) int { return strings.Compare(a.Key, b.Key) })
	return out
}

// Options controls Apply.
type Options struct {
	// Series resolves series episode lists; without it series cannot be added.
	Series television.MetadataProvider
	// Now stamps metadata refreshes and series monitoring.
	Now time.Time
	// ReviewedRows limits writes to source row indices that the operator
	// preview classified as eligible. Nil keeps the domain-only behavior.
	ReviewedRows map[int]bool
}

// Build plans a migration. With apply set (and a Writer), every would_add
// row is written; each row is independent, so one failure never blocks the
// rest, and re-running is idempotent (added titles become already_present).
func Build(ctx context.Context, kind Kind, raw []byte, m Mapping, cat Catalog, apply bool, opt Options) (Plan, error) {
	items, err := decode(kind, raw)
	if err != nil {
		return Plan{}, err
	}
	var w Writer
	if apply {
		var ok bool
		if w, ok = cat.(Writer); !ok {
			return Plan{}, errors.New("catalog cannot be written")
		}
	}
	ps, err := cat.Profiles(ctx)
	if err != nil {
		return Plan{}, err
	}
	known := map[string]bool{}
	for _, p := range ps {
		known[p.Key] = true
	}
	roots := normRoots(m.Roots)
	plan := Plan{Kind: kind, Applied: apply, Counts: map[Outcome]int{}, Rows: make([]Row, 0, len(items))}
	profileCounts, rootCounts := map[string]int{}, map[string]int{}
	seenIDs := map[string]bool{}
	for index, it := range items {
		if err := ctx.Err(); err != nil {
			return plan, err
		}
		r := it.row
		decide := func(o Outcome, reason string) {
			r.Outcome, r.Reason = o, reason
			plan.Counts[o]++
			plan.Rows = append(plan.Rows, r)
		}
		profileCounts[it.profileID]++
		if it.rootPath != "" {
			rootCounts[it.rootPath]++
		}
		key := fmt.Sprintf("%s:%d", r.Media, r.TMDBID)
		switch {
		case r.Title == "" || len(r.Title) > 300:
			decide(Invalid, "missing or overlong title")
			continue
		case r.Media == "movie" && !movies.ValidTMDBID(r.TMDBID):
			decide(Invalid, "no valid TMDB ID")
			continue
		case r.Media == "series" && !television.ValidID(r.TMDBID):
			decide(NeedsMetadata, "the export has no TMDB ID for this series (older Sonarr); add it by search instead")
			continue
		case seenIDs[key]:
			decide(Invalid, "duplicate entry in the export")
			continue
		}
		seenIDs[key] = true
		r.Profile, r.Root = m.Profiles[it.profileID], roots[it.rootPath]
		present, removed, err := cat.CatalogMembership(ctx, r.Media, r.TMDBID)
		if err != nil {
			return plan, err
		}
		switch {
		case present:
			decide(AlreadyPresent, "already in the library; left unchanged")
			continue
		case removed:
			decide(RemovedBefore, "you removed this title before; it is not re-added by migration")
			continue
		case r.Profile == "":
			decide(NeedsMapping, fmt.Sprintf("choose a profile for ARR quality profile %s", it.profileID))
			continue
		case !known[r.Profile]:
			decide(NeedsMapping, fmt.Sprintf("profile %q does not exist", r.Profile))
			continue
		case r.Root == "":
			decide(NeedsMapping, fmt.Sprintf("choose a library root for %q", it.rootPath))
			continue
		case !acquire.ValidMigrationRoot(r.Root):
			decide(NeedsMapping, "the target root must be a logical key, not a path")
			continue
		case r.Media == "series" && opt.Series == nil:
			decide(NeedsMetadata, "series need a metadata provider for their episode list; none is configured")
			continue
		}
		if !apply {
			decide(WouldAdd, addReason(r))
			continue
		}
		if opt.ReviewedRows != nil && !opt.ReviewedRows[index] {
			decide(Failed, "eligibility changed; preview this entry before staging")
			continue
		}
		if err := write(ctx, w, it, r, opt); err != nil {
			decide(Failed, "catalog entry could not be staged; check its metadata and mappings")
			continue
		}
		decide(Added, addReason(r))
	}
	plan.Profiles, plan.Roots = seen(profileCounts, m.Profiles), seen(rootCounts, roots)
	return plan, nil
}

func addReason(r Row) string {
	s := "staged unmonitored"
	if r.Monitored {
		s += "; monitored in the source, review before enabling"
	}
	if r.ExistingFile != "" {
		s += "; the existing file stays where it is until you adopt it"
	}
	return s
}

func write(ctx context.Context, w Writer, it item, r Row, opt Options) error {
	now := opt.Now
	if now.IsZero() {
		now = time.Now()
	}
	switch r.Media {
	case "movie":
		return w.StageMigratedMovie(ctx, it.meta, r.Profile, r.Root, now)
	case "series":
		series, err := opt.Series.SeriesDetails(ctx, r.TMDBID)
		if err != nil {
			return err
		}
		if series.TMDBID != r.TMDBID || (r.TVDBID != 0 && r.TVDBID != series.TVDBID) {
			return television.ErrIdentityConflict
		}
		return w.StageMigratedSeries(ctx, series, r.Profile, r.Root, now)
	}
	return errors.New("unknown media")
}
