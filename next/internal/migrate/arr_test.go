package migrate

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/movies"
	"github.com/cineforgarr/cineforgarr/next/internal/release"
	"github.com/cineforgarr/cineforgarr/next/internal/television"
)

var t0 = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

// Original fixture written for this test in the shape of a Radarr v3 movie
// list response; unknown fields must be ignored.
const radarrExport = `[
 {"title":"First Fixture","year":2001,"tmdbId":1001,"imdbId":"tt0001001","monitored":true,"qualityProfileId":4,
  "rootFolderPath":"/data/movies/","path":"/data/movies/First Fixture (2001)","hasFile":true,"inCinemas":"2001-05-04T00:00:00Z",
  "digitalRelease":"2001-11-01T00:00:00Z","movieFile":{"relativePath":"First.Fixture.2001.1080p.mkv","quality":{"quality":{"name":"Bluray-1080p","resolution":1080}}},
  "images":[{"coverType":"poster"}],"added":"2020-01-01T00:00:00Z"},
 {"title":"Second Fixture","year":2010,"tmdbId":1002,"monitored":false,"qualityProfileId":4,"path":"/data/movies/Second Fixture (2010)","hasFile":false},
 {"title":"Kids Fixture","year":2015,"tmdbId":1003,"monitored":true,"qualityProfileId":7,"rootFolderPath":"/data/kids","hasFile":false},
 {"title":"Present Fixture","year":1999,"tmdbId":603,"monitored":true,"qualityProfileId":4,"rootFolderPath":"/data/movies"},
 {"title":"Removed Fixture","year":1998,"tmdbId":604,"monitored":true,"qualityProfileId":4,"rootFolderPath":"/data/movies"},
 {"title":"","tmdbId":1005,"qualityProfileId":4},
 {"title":"No Id","tmdbId":0,"qualityProfileId":4},
 {"title":"First Fixture again","year":2001,"tmdbId":1001,"qualityProfileId":4,"rootFolderPath":"/data/movies"}
]`

const sonarrExport = `[
 {"title":"Series Fixture","year":2020,"tvdbId":5001,"tmdbId":9001,"monitored":true,"qualityProfileId":1,"rootFolderPath":"/data/tv",
  "statistics":{"episodeFileCount":12},"seasons":[{"seasonNumber":1,"monitored":true}]},
 {"title":"Old Series","year":2005,"tvdbId":5002,"monitored":true,"qualityProfileId":1,"rootFolderPath":"/data/tv"}
]`

type seriesMeta struct{}

func (seriesMeta) SeriesDetails(_ context.Context, id int64) (television.Series, error) {
	return television.Series{TMDBID: id, TVDBID: 5001, Title: "Series Fixture", Status: television.Continuing, Seasons: []int{1},
		Episodes: []television.Episode{{ID: 1, Number: television.Number{Season: 1, Episode: 1}, Title: "One", AirDate: "2020-01-01"}}}, nil
}

type fixed movies.Metadata

func (f fixed) MovieDetails(context.Context, int64) (movies.Metadata, error) {
	return movies.Metadata(f), nil
}

func library(t *testing.T) *acquire.Store {
	t.Helper()
	ctx := context.Background()
	s, err := acquire.Open(ctx, filepath.Join(t.TempDir(), "library.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	steps := []error{
		s.SaveProfile(ctx, release.Profile{Key: "hd", Label: "HD", Selection: release.Preferences{QualityFallback: []string{"1080p"}}}),
		s.RefreshMovie(ctx, fixed{TMDBID: 603, Title: "Present"}, 603, t0),
		s.RefreshMovie(ctx, fixed{TMDBID: 604, Title: "Removed"}, 604, t0),
	}
	for _, err := range steps {
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []int64{603, 604} {
		if _, err := s.AddMovie(ctx, id, "hd", "films", true); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.RemoveMovie(ctx, 604, t0); err != nil {
		t.Fatal(err)
	}
	return s
}

func byTitle(p Plan) map[string]Row {
	out := map[string]Row{}
	for _, r := range p.Rows {
		out[r.Title] = r
	}
	return out
}

func TestRadarrPlanApplyIdempotent(t *testing.T) {
	ctx := context.Background()
	lib := library(t)
	m := Mapping{Profiles: map[string]string{"4": "hd"}, Roots: map[string]string{"/data/movies/": "films"}}
	plan, err := Build(ctx, Radarr, []byte(radarrExport), m, lib, false, Options{})
	if err != nil {
		t.Fatal(err)
	}
	rows := byTitle(plan)
	want := map[string]Outcome{"First Fixture": WouldAdd, "Second Fixture": WouldAdd, "Kids Fixture": NeedsMapping,
		"Present Fixture": AlreadyPresent, "Removed Fixture": RemovedBefore, "": Invalid, "No Id": Invalid, "First Fixture again": Invalid}
	for title, o := range want {
		if rows[title].Outcome != o {
			t.Errorf("%q: %s (%s), want %s", title, rows[title].Outcome, rows[title].Reason, o)
		}
	}
	if rows["First Fixture"].ExistingFile != "First.Fixture.2001.1080p.mkv (Bluray-1080p)" {
		t.Errorf("existing file: %q", rows["First Fixture"].ExistingFile)
	}
	if rows["Second Fixture"].Root != "films" {
		t.Errorf("root from path parent: %+v", rows["Second Fixture"])
	}
	if len(plan.Profiles) != 2 || plan.Profiles[0] != (Seen{Key: "4", Count: 7, MappedTo: "hd"}) || plan.Profiles[1].MappedTo != "" {
		t.Errorf("profiles seen %+v", plan.Profiles)
	}
	if present, _, _ := lib.CatalogMembership(ctx, "movie", 1001); present {
		t.Fatal("planning wrote to the library")
	}
	// Unknown target profile is a mapping problem, not a write.
	bad := Mapping{Profiles: map[string]string{"4": "hd", "7": "nope"}, Roots: map[string]string{"/data/movies": "films", "/data/kids": "kids"}}
	plan, _ = Build(ctx, Radarr, []byte(radarrExport), bad, lib, false, Options{})
	if r := byTitle(plan)["Kids Fixture"]; r.Outcome != NeedsMapping || r.Reason != `profile "nope" does not exist` {
		t.Errorf("unknown profile: %+v", r)
	}

	applied, err := Build(ctx, Radarr, []byte(radarrExport), m, lib, true, Options{Now: t0})
	if err != nil {
		t.Fatal(err)
	}
	if applied.Counts[Added] != 2 || applied.Counts[WouldAdd] != 0 {
		t.Fatalf("apply counts %+v", applied.Counts)
	}
	rec, err := lib.Movie(ctx, 1001)
	if err != nil || rec.Monitored || !rows["First Fixture"].Monitored || rec.ProfileKey != "hd" || rec.RootKey != "films" || rec.ReleaseDate != "2001-05-04" || rec.IMDbID != "tt0001001" {
		t.Fatalf("movie 1001: %+v %v", rec, err)
	}
	if rec, _ := lib.Movie(ctx, 1002); rec.Monitored || rec.ReleaseDate != "2010-01-01" {
		t.Fatalf("movie 1002: %+v", rec)
	}
	if _, removed, _ := lib.CatalogMembership(ctx, "movie", 604); !removed {
		t.Fatal("migration re-added a removed movie")
	}
	again, _ := Build(ctx, Radarr, []byte(radarrExport), m, lib, true, Options{Now: t0})
	if again.Counts[Added] != 0 || again.Counts[AlreadyPresent] != 3 {
		t.Fatalf("re-apply %+v", again.Counts)
	}
}

func TestSonarrNeedsProviderAndTMDBID(t *testing.T) {
	ctx := context.Background()
	lib := library(t)
	m := Mapping{Profiles: map[string]string{"1": "hd"}, Roots: map[string]string{"/data/tv": "tv"}}
	plan, err := Build(ctx, Sonarr, []byte(sonarrExport), m, lib, true, Options{Now: t0})
	if err != nil {
		t.Fatal(err)
	}
	rows := byTitle(plan)
	if rows["Series Fixture"].Outcome != NeedsMetadata || rows["Old Series"].Outcome != NeedsMetadata {
		t.Fatalf("without provider: %+v", plan.Rows)
	}
	plan, err = Build(ctx, Sonarr, []byte(sonarrExport), m, lib, true, Options{Now: t0, Series: seriesMeta{}})
	if err != nil {
		t.Fatal(err)
	}
	if r := byTitle(plan)["Series Fixture"]; r.Outcome != Added || r.ExistingFile != "12 episode files" {
		t.Fatalf("with provider: %+v", r)
	}
	ss, _ := lib.SeriesSummaries(ctx, t0)
	if len(ss) != 1 || ss[0].Monitoring.Mode != television.None || ss[0].Profile != "hd" || ss[0].Root != "tv" {
		t.Fatalf("series %+v", ss)
	}
}

func TestRejectsWrongShape(t *testing.T) {
	lib := library(t)
	for _, doc := range []string{`{"title":"x"}`, `not json`, `null`} {
		if _, err := Build(context.Background(), Radarr, []byte(doc), Mapping{}, lib, false, Options{}); !errors.Is(err, ErrInvalidExport) {
			t.Errorf("accepted %q", doc)
		}
	}
	if _, err := Build(context.Background(), "plex", []byte(`[]`), Mapping{}, lib, false, Options{}); !errors.Is(err, ErrInvalidExport) {
		t.Error("accepted unknown kind")
	}
}

func TestConcurrentStagingNeverRewritesCatalog(t *testing.T) {
	lib := library(t)
	ctx := context.Background()
	const id = 9100
	results := make(chan error, 8)
	var wg sync.WaitGroup
	for range cap(results) {
		wg.Go(func() {
			results <- lib.StageMigratedMovie(ctx, movies.Metadata{TMDBID: id, Title: "Stage once"}, "hd", "films", t0)
		})
	}
	wg.Wait()
	close(results)
	staged := 0
	for err := range results {
		switch {
		case err == nil:
			staged++
		case !errors.Is(err, acquire.ErrMigrationEntryExists):
			t.Fatal(err)
		}
	}
	if staged != 1 {
		t.Fatalf("staged %d entries, want one", staged)
	}
	if err := lib.StageMigratedMovie(ctx, movies.Metadata{TMDBID: 604, Title: "Do not resurrect"}, "hd", "films", t0); !errors.Is(err, acquire.ErrMigrationEntryExists) {
		t.Fatalf("removal conflict: %v", err)
	}
	if _, removed, err := lib.CatalogMembership(ctx, "movie", 604); err != nil || !removed {
		t.Fatalf("removal was not preserved: %v", err)
	}
}

func TestSonarrRejectsIdentityMismatchAndRollsBackFailedStage(t *testing.T) {
	ctx := context.Background()
	lib := library(t)
	m := Mapping{Profiles: map[string]string{"1": "hd"}, Roots: map[string]string{"/data/tv": "tv"}}
	doc := strings.Replace(sonarrExport, `"tvdbId":5001`, `"tvdbId":1234`, 1)
	p, err := Build(ctx, Sonarr, []byte(doc), m, lib, true, Options{Now: t0, Series: seriesMeta{}})
	if err != nil || p.Counts[Failed] != 1 {
		t.Fatalf("mismatched IDs allowed: %+v %v", p, err)
	}
	series, err := (seriesMeta{}).SeriesDetails(ctx, 9001)
	if err != nil {
		t.Fatal(err)
	}
	if err := lib.StageMigratedSeries(ctx, series, "unknown", "tv", t0); err == nil {
		t.Fatal("staging with unknown profile succeeded")
	}
	if present, _, err := lib.CatalogMembership(ctx, "series", 9001); err != nil || present {
		t.Fatalf("a failed insert left a catalog row: present=%v %v", present, err)
	}
}
