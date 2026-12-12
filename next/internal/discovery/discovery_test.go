package discovery

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/release"
	"github.com/cineforgarr/cineforgarr/next/internal/television"
)

var t0 = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

type failingSource struct{}

func (failingSource) Key() string { return "broken" }
func (failingSource) Fetch(context.Context, int) ([]Candidate, bool, error) {
	return nil, false, errors.New("GET https://provider.invalid/list?api_key=topsecret failed")
}

type seriesProvider struct{}

func (seriesProvider) SeriesDetails(_ context.Context, id int64) (television.Series, error) {
	return television.Series{TMDBID: id, TVDBID: id + 1000, Title: "Discovered Series", Status: television.Continuing, Seasons: []int{1},
		Episodes: []television.Episode{{ID: id*10 + 1, Number: television.Number{Season: 1, Episode: 1}, Title: "Pilot", AirDate: "2026-01-01"}}}, nil
}

type rig struct {
	lib    *acquire.Store
	store  *Store
	engine *Engine
}

func setup(t *testing.T, sources ...Source) rig {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	lib, err := acquire.Open(ctx, filepath.Join(dir, "library.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lib.Close() })
	if err := lib.SaveProfile(ctx, release.Profile{Key: "hd", Label: "HD", Selection: release.Preferences{QualityFallback: []string{"1080p"}}}); err != nil {
		t.Fatal(err)
	}
	st, err := Open(ctx, filepath.Join(dir, "discovery.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	e := &Engine{Store: st, Sources: sources, Library: lib, Admitter: LibraryAdmitter{Store: lib, Series: seriesProvider{}},
		Redact: func(s string) string { return strings.ReplaceAll(s, "topsecret", "[redacted]") }}
	return rig{lib, st, e}
}

func movie(id int64, title string, year int, rating float64, genres ...string) Candidate {
	return Candidate{Media: Movie, TMDBID: id, Title: title, Year: year, Rating: rating, Votes: 500, Genres: genres, Language: "en"}
}

func outcomes(r Report) map[int64]Decision {
	out := map[int64]Decision{}
	for _, d := range r.Decisions {
		out[d.TMDBID] = d
	}
	return out
}

func TestDiscoveryDedupProvenanceAndSourceIsolation(t *testing.T) {
	file := filepath.Join(t.TempDir(), "trending.json")
	if err := os.WriteFile(file, []byte(`[
		{"media":"movie","tmdb_id":11,"title":"Alpha","year":2024,"rating":7.5,"votes":900,"imdb_id":"tt0000011"},
		{"media":"movie","tmdb_id":12,"title":"Bravo","year":2023,"rating":6.0},
		{"media":"movie","tmdb_id":0,"title":"Invalid"}
	]`), 0o600); err != nil {
		t.Fatal(err)
	}
	list := ListSource{Name: "my-list", Items: []Candidate{
		{Media: Movie, TMDBID: 12, Title: "Bravo (list)", Genres: []string{"Drama"}},
		{Media: Movie, TMDBID: 13, Title: "Charlie", Year: 2020},
	}}
	r := setup(t, FileSource{Name: "trending", Path: file}, failingSource{}, list)
	rep, err := r.engine.Run(context.Background(), true, t0)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Unique != 3 || rep.Sources[0].Items != 2 || rep.Sources[0].Invalid != 1 {
		t.Fatalf("gather: %+v", rep)
	}
	if !strings.Contains(rep.Sources[1].Error, "[redacted]") || strings.Contains(rep.Sources[1].Error, "topsecret") {
		t.Fatalf("source error not isolated/redacted: %+v", rep.Sources[1])
	}
	d := outcomes(rep)
	if len(d[12].Sources) != 2 || d[12].Title != "Bravo" {
		t.Fatalf("dedup/provenance: %+v", d[12])
	}
	// Ties on best rank go to titles reported by more sources.
	if rep.Decisions[0].TMDBID != 12 || rep.Decisions[1].TMDBID != 11 || rep.Decisions[2].TMDBID != 13 {
		t.Fatalf("rank order: %+v", rep.Decisions)
	}
	if d[11].Outcome != Ineligible || !strings.Contains(d[11].Reason, "no enabled rule") {
		t.Fatalf("no rules: %+v", d[11])
	}
}

func TestPreviewWritesNothingAndApplyRespectsRulesBudgetsAndGoals(t *testing.T) {
	ctx := context.Background()
	items := []Candidate{
		movie(1, "One", 2024, 8.1, "Action"),
		movie(2, "Two", 2024, 7.9, "Horror"),
		movie(3, "Three", 2024, 5.0, "Action"),
		movie(4, "Four", 2024, 7.5, "Action"),
		movie(5, "Five", 2024, 7.4, "Action"),
		movie(6, "Six", 2024, 7.3, "Action"),
		{Media: Series, TMDBID: 70, Title: "Show", Year: 2026, Rating: 8, Votes: 100, Language: "en"},
	}
	items[5].Language = "fr"
	r := setup(t, ListSource{Name: "fixture", Items: items})
	for _, rule := range []Rule{
		{Key: "good-movies", Label: "Good movies", Media: Movie, Enabled: true, Priority: 10, MinRating: 7, ExcludeGenres: []string{"horror"},
			Languages: []string{"en"}, MaxPerDay: 2, MaxPerWeek: 3, Profile: "hd", Root: "films"},
		{Key: "series", Label: "Series", Media: Series, Enabled: true, Priority: 20, MaxPerDay: 5, MaxPerWeek: 5, Profile: "hd", Root: "tv"},
	} {
		if err := r.store.SaveRule(ctx, rule); err != nil {
			t.Fatal(err)
		}
	}
	// Movie 4 is already present; movie 5 was removed by the operator.
	existing := []Candidate{items[3], items[4]}
	for _, m := range existing {
		if err := (LibraryAdmitter{Store: r.lib}).Admit(ctx, m, Rule{Profile: "hd", Root: "films"}, t0); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.lib.RemoveMovie(ctx, 5, t0); err != nil {
		t.Fatal(err)
	}

	preview, err := r.engine.Run(ctx, true, t0)
	if err != nil {
		t.Fatal(err)
	}
	pd := outcomes(preview)
	if pd[1].Outcome != WouldAdmit || pd[70].Outcome != WouldAdmit {
		t.Fatalf("preview: %+v", preview.Decisions)
	}
	if present, _, _ := r.lib.CatalogMembership(ctx, "movie", 1); present {
		t.Fatal("preview admitted a movie")
	}
	if _, err := r.store.LastRun(ctx); err == nil {
		t.Fatal("preview stored a run")
	}
	var n int
	_ = r.store.db.QueryRow("SELECT count(*) FROM candidates").Scan(&n)
	if n != 0 {
		t.Fatal("preview ingested candidates")
	}

	rep, err := r.engine.Run(ctx, false, t0)
	if err != nil {
		t.Fatal(err)
	}
	d := outcomes(rep)
	want := map[int64]Outcome{1: Admitted, 2: Ineligible, 3: Ineligible, 4: AlreadyPresent, 5: Excluded, 6: Ineligible, 70: Admitted}
	for id, o := range want {
		if d[id].Outcome != o {
			t.Fatalf("movie %d: %+v, want %s", id, d[id], o)
		}
	}
	if !strings.Contains(d[2].Reason, "excluded genre") || !strings.Contains(d[3].Reason, "rating 5.0") || !strings.Contains(d[6].Reason, "language") {
		t.Fatalf("explanations: %+v %+v %+v", d[2], d[3], d[6])
	}
	if !strings.Contains(d[5].Reason, "removed") {
		t.Fatalf("removed title: %+v", d[5])
	}
	if ms, _ := r.lib.MovieSummaries(ctx, t0); len(ms) != 2 { // 1 admitted + 4 existing (5 removed)
		t.Fatalf("library after run: %+v", ms)
	}
	if m, err := r.lib.SeriesMonitoring(ctx, 70); err != nil || m.Mode != television.Future || m.StartedOn != "2026-06-01" {
		t.Fatalf("series admitted with monitoring %+v %v", m, err)
	}
	if last, err := r.store.LastRun(ctx); err != nil || last.Counts[Admitted] != 2 {
		t.Fatalf("run record: %+v %v", last, err)
	}

	// Budgets: more eligible movies arrive; daily budget 2 (1 used).
	extra := ListSource{Name: "fixture", Items: append(items, movie(8, "Eight", 2024, 9, "Action"), movie(9, "Nine", 2024, 9, "Action"), movie(10, "Ten", 2024, 9, "Action"))}
	r.engine.Sources = []Source{extra}
	rep, _ = r.engine.Run(ctx, false, t0.Add(time.Hour))
	d = outcomes(rep)
	if d[8].Outcome != Admitted || d[9].Outcome != Deferred || !strings.Contains(d[9].Reason, "daily budget") || d[1].Outcome != AlreadyPresent {
		t.Fatalf("daily budget: 8=%+v 9=%+v 1=%+v", d[8], d[9], d[1])
	}
	// Next day the weekly budget (3) allows exactly one more.
	rep, _ = r.engine.Run(ctx, false, t0.Add(25*time.Hour))
	d = outcomes(rep)
	if d[9].Outcome != Admitted || d[10].Outcome != Deferred || !strings.Contains(d[10].Reason, "weekly budget") {
		t.Fatalf("weekly budget: 9=%+v 10=%+v", d[9], d[10])
	}
	// Library goal: cap movies at the current size.
	if err := r.store.SaveRule(ctx, Rule{Key: "good-movies", Label: "Good movies", Media: Movie, Enabled: true, Priority: 10, MinRating: 7,
		MaxPerDay: 50, MaxPerWeek: 50, Profile: "hd", Root: "films"}); err != nil {
		t.Fatal(err)
	}
	movies, _, _ := r.lib.CatalogCounts(ctx)
	if err := r.store.SetGoals(ctx, Goals{MaxMovies: movies, MaxAdmitsPerDay: 100}); err != nil {
		t.Fatal(err)
	}
	rep, _ = r.engine.Run(ctx, false, t0.Add(26*time.Hour))
	if d = outcomes(rep); d[10].Outcome != Deferred || !strings.Contains(d[10].Reason, "library goal") {
		t.Fatalf("goal: %+v", d[10])
	}
	// Operator exclusion wins over everything.
	if err := r.store.SetGoals(ctx, Goals{}); err != nil {
		t.Fatal(err)
	}
	if err := r.store.Exclude(ctx, Movie, 10, "not interested", t0); err != nil {
		t.Fatal(err)
	}
	rep, _ = r.engine.Run(ctx, false, t0.Add(27*time.Hour))
	if d = outcomes(rep); d[10].Outcome != Excluded || !strings.Contains(d[10].Reason, "not interested") {
		t.Fatalf("exclusion: %+v", d[10])
	}
}

func TestParseListFormats(t *testing.T) {
	cs, err := ParseList(strings.NewReader("media,tmdb_id,title,year\nmovie,603,The Fixture,1999\n# comment\nseries,91,Show\n"))
	if err != nil || len(cs) != 2 || cs[0].Year != 1999 || cs[1].Media != Series {
		t.Fatalf("csv: %+v %v", cs, err)
	}
	for _, bad := range []string{"movie,abc,Title", "film,1,Title", `[{"media":"movie","tmdb_id":1,"title":""}]`, "{}"} {
		if _, err := ParseList(strings.NewReader(bad)); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	if _, err := ParseList(strings.NewReader(strings.Repeat("x", maxListBytes+1))); err == nil {
		t.Fatal("oversized list accepted")
	}
}

func TestApprovalRequiredHoldsWithinBudgetAndAdmitsApproved(t *testing.T) {
	ctx := context.Background()
	items := []Candidate{movie(1, "One", 2024, 8), movie(2, "Two", 2024, 8), movie(3, "Three", 2024, 8)}
	r := setup(t, ListSource{Name: "fixture", Items: items})
	if err := r.store.SaveRule(ctx, Rule{Key: "all", Label: "All", Media: Movie, Enabled: true, Priority: 1, MaxPerDay: 2, MaxPerWeek: 10,
		Profile: "hd", Root: "films"}); err != nil {
		t.Fatal(err)
	}
	r.engine.RequireApproval = true
	rep, err := r.engine.Run(ctx, false, t0)
	if err != nil {
		t.Fatal(err)
	}
	got := outcomes(rep)
	if got[1].Outcome != Awaiting || got[2].Outcome != Awaiting || got[3].Outcome != Deferred {
		t.Fatalf("awaiting must respect budgets: %+v", rep.Decisions)
	}
	if present, _, _ := r.lib.CatalogMembership(ctx, "movie", 1); present {
		t.Fatal("awaiting title was added")
	}
	props, err := r.store.Proposals(ctx)
	if err != nil || len(props) != 2 || props[0].Approved {
		t.Fatalf("proposals %+v %v", props, err)
	}
	if err := r.store.Approve(ctx, Movie, 2, t0); err != nil {
		t.Fatal(err)
	}
	if err := r.store.Exclude(ctx, Movie, 1, "rejected in review", t0); err != nil {
		t.Fatal(err)
	}
	props, _ = r.store.Proposals(ctx)
	if len(props) != 1 || props[0].TMDBID != 2 || !props[0].Approved {
		t.Fatalf("after review: %+v", props)
	}
	rep, err = r.engine.Run(ctx, false, t0.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	got = outcomes(rep)
	if got[1].Outcome != Excluded || got[2].Outcome != Admitted || got[3].Outcome != Awaiting {
		t.Fatalf("second pass: %+v", rep.Decisions)
	}
	if present, _, _ := r.lib.CatalogMembership(ctx, "movie", 2); !present {
		t.Fatal("approved title not added")
	}
	if n, _ := r.store.AdmittedToday(ctx, t0.Add(time.Minute)); n != 1 {
		t.Fatalf("admitted today %d", n)
	}
	props, _ = r.store.Proposals(ctx)
	if len(props) != 1 || props[0].TMDBID != 3 {
		t.Fatalf("proposals after admission: %+v", props)
	}
}

// A real title whose TMDB ID the fixture acquisition catalog owns is never
// added, so it cannot be paired with a synthetic release.
func TestReservedIDsAreNeverAdmitted(t *testing.T) {
	ctx := context.Background()
	r := setup(t)
	a := LibraryAdmitter{Store: r.lib, Reserved: func(c Candidate) bool { return c.Media == Movie && c.TMDBID == 900001 }}
	real := Candidate{Media: Movie, TMDBID: 900001, Title: "A real film with a colliding ID", Year: 2021}
	if err := a.Admit(ctx, real, Rule{Profile: "hd", Root: "films"}, t0); !errors.Is(err, ErrReservedID) {
		t.Fatalf("reserved ID admitted: %v", err)
	}
	if present, _, _ := r.lib.CatalogMembership(ctx, "movie", 900001); present {
		t.Fatal("reserved title reached the library")
	}
	other := Candidate{Media: Movie, TMDBID: 911430, Title: "F1", Year: 2025}
	if err := a.Admit(ctx, other, Rule{Profile: "hd", Root: "films"}, t0); err != nil {
		t.Fatalf("unreserved ID refused: %v", err)
	}
}
