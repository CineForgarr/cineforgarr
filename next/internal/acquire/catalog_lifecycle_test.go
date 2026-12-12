package acquire

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/movies"
	"github.com/cineforgarr/cineforgarr/next/internal/television"
)

type refreshingSeries func(context.Context, int64) (television.Series, error)

func (f refreshingSeries) SeriesDetails(ctx context.Context, id int64) (television.Series, error) {
	return f(ctx, id)
}

func TestCatalogRefreshRetriesAndMergesNewEpisodeAfterRestart(t *testing.T) {
	ctx := t.Context()
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	db, _ := tvAssetStore(t, at)
	path := filepath.Join(t.TempDir(), "catalog.sqlite")
	st, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"hd"} {
		def, err := db.Profile(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.SaveProfile(ctx, def); err != nil {
			t.Fatal(err)
		}
	}
	initial := television.Series(tvFixture())
	if err := st.AddEmptyFixtureSeries(ctx, initial, "hd", "tv", television.Monitoring{Mode: television.All}, at); err != nil {
		t.Fatal(err)
	}
	calls := 0
	updated := initial
	updated.Episodes = append(append([]television.Episode{}, initial.Episodes...), television.Episode{
		ID: 601, Number: television.Number{Season: 2, Episode: 1}, Title: "New season", AirDate: "2026-01-03"})
	updated.Seasons = append(append([]int{}, initial.Seasons...), 2)
	updated.Episodes[0].Title = "Renamed special"
	providers := CatalogProviders{FixtureEmptyRoot: func(root string) bool { return root == "tv" }, Series: refreshingSeries(func(_ context.Context, id int64) (television.Series, error) {
		calls++
		if calls == 1 {
			return television.Series{}, movies.ErrMetadataRateLimit
		}
		return updated, nil
	})}
	now := at.Add(48 * time.Hour)
	if did, err := st.RefreshCatalogOnce(ctx, providers, now); err != nil || !did {
		t.Fatalf("first refresh %v %v", did, err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if did, err := st.RefreshCatalogOnce(ctx, providers, now.Add(30*time.Minute)); err != nil || did || calls != 1 {
		t.Fatalf("durable cooldown %v %v calls=%d", did, err, calls)
	}
	if did, err := st.RefreshCatalogOnce(ctx, providers, now.Add(time.Hour)); err != nil || !did {
		t.Fatalf("retry %v %v", did, err)
	}
	b, err := st.Backlog(ctx, now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range b.Seasons {
		if s.Season == 2 && len(s.Episodes) == 1 && s.Episodes[0] == 601 {
			found = true
		}
	}
	if !found {
		t.Fatalf("new fixture episode not routed to backlog: %+v", b)
	}
	if got, err := st.ResolveEpisode(ctx, 91, "aired", television.Number{Season: 0, Episode: 1}); err != nil || got.Title != "Renamed special" {
		t.Fatalf("missing title update: %+v %v", got, err)
	}
}

func TestMinimumMovieAvailabilityIsCheckedByBacklogAndAdmission(t *testing.T) {
	now := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	db, _ := tvAssetStore(t, now)
	ctx := t.Context()
	if err := db.SetCatalogPolicy(ctx, CatalogLifecyclePolicy{MovieDelayDays: 2}); err != nil {
		t.Fatal(err)
	}
	m := metadataFixture{TMDBID: 42, Title: "Fixture", ReleaseDate: "2026-01-01"}
	if err := db.RefreshMovie(ctx, m, 42, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AddMovie(ctx, 42, "hd", "films", true); err != nil {
		t.Fatal(err)
	}
	b, err := db.Backlog(ctx, now)
	if err != nil || len(b.Movies) != 0 {
		t.Fatalf("early backlog: %+v %v", b, err)
	}
	if _, _, err := db.RequestMonitoredMovie(ctx, 42, now); !errors.Is(err, ErrMovieNotEligible) {
		t.Fatalf("early intent: %v", err)
	}
	if _, created, err := db.RequestMonitoredMovie(ctx, 42, now.Add(24*time.Hour)); err != nil || !created {
		t.Fatalf("release window: %v %v", created, err)
	}
}

func TestCatalogRefreshDoesNotTurnMassDateCorrectionsIntoSearches(t *testing.T) {
	ctx := t.Context()
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	db, _ := tvAssetStore(t, at)
	initial := television.Series(tvFixture())
	initial.TMDBID, initial.TVDBID = 901, 0
	initial.Seasons = []int{1}
	initial.Episodes = nil
	for i := 1; i <= 9; i++ {
		initial.Episodes = append(initial.Episodes, television.Episode{ID: int64(800 + i), Number: television.Number{Season: 1, Episode: i},
			Title: "Future episode", AirDate: "2026-12-01"})
	}
	if err := db.AddEmptyFixtureSeries(ctx, initial, "hd", "tv", television.Monitoring{Mode: television.All}, at); err != nil {
		t.Fatal(err)
	}
	for i := range initial.Episodes {
		initial.Episodes[i].AirDate = "2026-01-01"
	}
	now := at.Add(48 * time.Hour)
	p := refreshingSeries(func(context.Context, int64) (television.Series, error) { return initial, nil })
	if err := db.refreshCatalogSeries(ctx, p, initial.TMDBID, true, now); err != nil {
		t.Fatal(err)
	}
	var blocked int
	if err := db.db.QueryRowContext(ctx, `SELECT count(*) FROM tv_availability a JOIN tv_episodes e USING(episode_id)
		WHERE e.series=? AND a.state='unobserved' AND e.air_date='2026-01-01'`, initial.TMDBID).Scan(&blocked); err != nil || blocked != 9 {
		t.Fatalf("mass correction: %d blocked, %v", blocked, err)
	}
}
