package virtualimport

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/movies"
	"github.com/cineforgarr/cineforgarr/next/internal/release"
)

type fixtureMovieMetadata struct{}

func (fixtureMovieMetadata) MovieDetails(_ context.Context, id int64) (movies.Metadata, error) {
	return movies.Metadata{TMDBID: id, Title: "Existing Fixture", ReleaseDate: "2024-01-01"}, nil
}

func TestAdoptExistingLinkDoesNotReacquireOrClaimFilesystemOwnership(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	store, err := acquire.Open(ctx, filepath.Join(f.data, "catalog.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	p := release.Profile{Key: "fixture", Label: "Fixture", Selection: release.Preferences{QualityFallback: []string{"1080p"}}}
	if err := store.SaveProfile(ctx, p); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for _, id := range []int64{1, 2} {
		if err := store.RefreshMovie(ctx, fixtureMovieMetadata{}, id, now); err != nil {
			t.Fatal(err)
		}
		if _, err := store.AddMovie(ctx, id, p.Key, "root", true); err != nil {
			t.Fatal(err)
		}
	}
	library, err := filepath.EvalSymlinks(f.library)
	if err != nil {
		t.Fatal(err)
	}
	source, err := filepath.EvalSymlinks(filepath.Join(f.root, "fixture.mkv"))
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(library, "already-present.mkv")
	if err := os.Symlink(source, link); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(library, "directory-alias")
	if err := os.Symlink(".", alias); err != nil {
		t.Fatal(err)
	}
	if _, err := f.manager.InspectExisting(ctx, "directory-alias/already-present.mkv", "movie-7@1"); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("directory alias was accepted: %v", err)
	}
	for range 2 {
		if err := store.AdoptExistingMovieAsset(ctx, 1, f.manager, "already-present.mkv", "movie-7@1", now); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.AdoptExistingMovieAsset(ctx, 2, f.manager, "already-present.mkv", "movie-7@1", now); !errors.Is(err, movies.ErrIdentityConflict) {
		t.Fatalf("existing asset reassigned: %v", err)
	}
	if _, _, err := store.RequestMonitoredMovie(ctx, 1, now); !errors.Is(err, acquire.ErrMovieNotEligible) {
		t.Fatalf("existing asset reacquired: %v", err)
	}
	assets, err := store.MovieAssets(ctx, 1)
	if err != nil || len(assets) != 1 || assets[0].Origin != "adoption" || assets[0].Job != 0 ||
		assets[0].Indexed != nil || assets[0].Accessible != nil {
		t.Fatalf("adoption evidence: %+v %v", assets, err)
	}
	if _, err := f.manager.Get(ctx, "movie-7", 1); err == nil {
		t.Fatal("adoption claimed symlink as owned publication")
	}
	if target, err := os.Readlink(link); err != nil || target != source {
		t.Fatalf("adoption changed existing link: %q %v", target, err)
	}
}
