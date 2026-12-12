package acquire

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/movies"
	"github.com/cineforgarr/cineforgarr/next/internal/release"
)

type metadataFixture movies.Metadata

func (m metadataFixture) MovieDetails(context.Context, int64) (movies.Metadata, error) {
	return movies.Metadata(m), nil
}

func TestMovieCatalogPreservesIdentityAndMetadataAcrossRemovalAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "movie.sqlite")
	s, err := Open(bg, path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	p := release.Profile{Key: "low", Label: "Fixture", Selection: release.Preferences{QualityFallback: []string{"720p"}}}
	if err := s.SaveProfile(bg, p); err != nil {
		s.Close()
		t.Fatal(err)
	}
	f := metadataFixture{TMDBID: 42, IMDbID: "tt1234567", Title: "Fixture Classic", ReleaseDate: "2024-01-01", Aliases: []string{"Fixture Original", "fixture original"}}
	if err := s.RefreshMovie(bg, f, 42, now); err != nil {
		s.Close()
		t.Fatal(err)
	}
	if added, err := s.AddMovie(bg, 42, p.Key, "vault", true); !added || err != nil {
		s.Close()
		t.Fatalf("add: %t %v", added, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(bg, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if added, err := s.AddMovie(bg, 42, p.Key, "other-root", false); added || err != nil {
		t.Fatalf("duplicate add: %t %v", added, err)
	}
	m, err := s.Movie(bg, 42)
	if err != nil || m.RootKey != "vault" || len(m.Aliases) != 1 || m.SearchEligibility(now) != "eligible_by_monitor_and_release_date" {
		t.Fatalf("loaded %+v (%v)", m, err)
	}
	if err := s.SetMoviesMonitored(bg, []int64{42, 999}, false); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("partial bulk update not rejected: %v", err)
	}
	if got, err := s.Movie(bg, 42); err != nil || !got.Monitored {
		t.Fatalf("rejected bulk update changed monitored movie: %+v %v", got, err)
	}
	conflict := f
	conflict.TMDBID = 43
	if err := s.RefreshMovie(bg, conflict, 43, now); !errors.Is(err, movies.ErrIdentityConflict) {
		t.Fatalf("duplicate IMDb mapping accepted: %v", err)
	}
	f.IMDbID = "tt7654321"
	if err := s.RefreshMovie(bg, f, 42, now.Add(time.Hour)); !errors.Is(err, movies.ErrIdentityConflict) {
		t.Fatalf("IMDb mapping silently changed: %v", err)
	}
	f.IMDbID = ""
	f.Title = "Out of order"
	if err := s.RefreshMovie(bg, f, 42, now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := s.SetMovieMonitored(bg, 42, false); err != nil {
		t.Fatal(err)
	}
	m, err = s.Movie(bg, 42)
	if err != nil || m.Title != "Fixture Classic" || m.IMDbID != "tt1234567" || m.SearchEligibility(now) != "unmonitored" {
		t.Fatalf("stale refresh or monitor changed wrong fields: %+v (%v)", m, err)
	}
	originalJob, _, err := s.Create(bg, m.CanonicalKey(), now)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveMovie(bg, 42, now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Movie(bg, 42); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("removed movie still active: %v", err)
	}
	if _, err := s.Get(bg, originalJob.ID); err != nil {
		t.Fatalf("tombstone removed acquisition history: %v", err)
	}
	if added, err := s.AddMovie(bg, 42, p.Key, "vault", true); !added || err != nil {
		t.Fatalf("re-adopt cached metadata: %t %v", added, err)
	}
}

func TestManagedMovieReservationRechecksMonitoring(t *testing.T) {
	r := setup(t, 1)
	p := release.Profile{Key: "fixture", Label: "Fixture", Selection: release.Preferences{QualityFallback: []string{"1080p"}}}
	if err := r.db.SaveProfile(bg, p); err != nil {
		t.Fatal(err)
	}
	m := metadataFixture{TMDBID: 321, Title: "Fixture", ReleaseDate: "2024-05-15"}
	if err := r.db.RefreshMovie(bg, m, 321, r.now); err != nil {
		t.Fatal(err)
	}
	if added, err := r.db.AddMovie(bg, 321, p.Key, "root", false); err != nil || !added {
		t.Fatal(added, err)
	}
	if _, _, err := r.db.RequestMonitoredMovie(bg, 321, r.now); !errors.Is(err, ErrMovieNotEligible) {
		t.Fatalf("unmonitored movie admitted: %v", err)
	}
	if err := r.db.SetMovieMonitored(bg, 321, true); err != nil {
		t.Fatal(err)
	}
	intent, created, err := r.db.RequestMonitoredMovie(bg, 321, r.now)
	if err != nil || !created {
		t.Fatal(created, err)
	}
	if j, created, err := r.db.RequestMonitoredMovie(bg, 321, r.now); err != nil || created || j.ID != intent.ID {
		t.Fatalf("duplicate monitored request: %+v %t %v", j, created, err)
	}
	r.step(2)
	r.check(intent.ID, Selected, "")
	if err := r.db.SetMovieMonitored(bg, 321, false); err != nil {
		t.Fatal(err)
	}
	r.step(1)
	r.check(intent.ID, Canceled, "")
	if r.b.submits != 0 {
		t.Fatal("unmonitored intent reached backend dispatch")
	}
}

func TestExactAssetCannotBeAssociatedWithTwoMovies(t *testing.T) {
	r := setup(t, 3)
	p := release.Profile{Key: "fixture", Label: "Fixture", Selection: release.Preferences{QualityFallback: []string{"1080p"}}}
	if err := r.db.SaveProfile(bg, p); err != nil {
		t.Fatal(err)
	}
	setupMovie := func(id int64) Intent {
		t.Helper()
		if err := r.db.RefreshMovie(bg, metadataFixture{TMDBID: id, Title: "Fixture", ReleaseDate: "2024-05-15"}, id, r.now); err != nil {
			t.Fatal(err)
		}
		if added, err := r.db.AddMovie(bg, id, p.Key, "root", true); err != nil || !added {
			t.Fatal(added, err)
		}
		j, _, err := r.db.RequestMonitoredMovie(bg, id, r.now)
		if err != nil {
			t.Fatal(err)
		}
		return j
	}
	first := setupMovie(21)
	r.step(8)
	r.check(first.ID, Indexed, "")
	second := setupMovie(22)
	r.step(5)
	r.check(second.ID, Intervention, Contract)
	firstAssets, err := r.db.MovieAssets(bg, 21)
	if err != nil || len(firstAssets) != 1 || firstAssets[0].Indexed == nil {
		t.Fatalf("original movie evidence: %+v %v", firstAssets, err)
	}
	if assets, err := r.db.MovieAssets(bg, 22); err != nil || len(assets) != 0 {
		t.Fatalf("asset was assigned to second movie: %+v %v", assets, err)
	}
}

func TestManualSelectionOnUnmonitoredMovieNeverFallsThrough(t *testing.T) {
	r := setup(t, 3)
	p := release.Profile{Key: "fixture", Label: "Fixture", Selection: release.Preferences{QualityFallback: []string{"1080p"}}}
	if err := r.db.SaveProfile(bg, p); err != nil {
		t.Fatal(err)
	}
	if err := r.db.RefreshMovie(bg, metadataFixture{TMDBID: 88, Title: "Fixture", ReleaseDate: "2024-05-15"}, 88, r.now); err != nil {
		t.Fatal(err)
	}
	if _, err := r.db.AddMovie(bg, 88, p.Key, "root", false); err != nil {
		t.Fatal(err)
	}
	j, created, err := r.db.RequestManualMovie(bg, 88, "fixture:chosen", r.now)
	if err != nil || !created || j.State != Selected {
		t.Fatalf("manual request: %+v %t %v", j, created, err)
	}
	if _, _, err := r.db.RequestManualMovie(bg, 88, "fixture:other", r.now); !errors.Is(err, ErrConflictingIntent) {
		t.Fatalf("manual request was overwritten: %v", err)
	}
	r.reopen()
	alt := &alternativesFixture{selected: "fixture:other"}
	policy := r.p
	policy.MaxAttempts = 3
	policy.Now = func() time.Time { return r.now }
	r.s, err = NewServiceWithSearcher(r.db, r.b, r.l, alt, policy)
	if err != nil {
		t.Fatal(err)
	}
	r.b.submitFault = &Fault{Class: Release, Definitive: true}
	r.step(1)
	r.check(j.ID, Failed, Release)
	r.idle()
	if len(alt.excluded) != 0 || r.b.submits != 1 {
		t.Fatal("manual selection implicitly reselected another release")
	}
	if m, err := r.db.Movie(bg, 88); err != nil || m.Monitored {
		t.Fatalf("manual selection changed monitoring: %+v %v", m, err)
	}
}
