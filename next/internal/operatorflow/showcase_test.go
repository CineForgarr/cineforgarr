package operatorflow

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func withShowcase(t *testing.T) {
	t.Helper()
	EnableShowcase()
	t.Cleanup(func() { showcaseOn.Store(false) })
}

func TestShowcaseIsOffByDefault(t *testing.T) {
	if _, err := (Metadata{}).MovieDetails(context.Background(), 910001); err == nil {
		t.Fatal("showcase movie resolved without opting in")
	}
	got, _ := (Metadata{}).SearchMovies(context.Background(), "crown", 20)
	if len(got) != 0 {
		t.Fatalf("search found showcase titles without opting in: %v", got)
	}
	if got := fixtureDailyLimit(); got != 30 {
		t.Fatalf("fixture daily limit without the showcase = %d, want 30", got)
	}
}

func TestShowcaseRaisesFixtureDailyLimit(t *testing.T) {
	withShowcase(t)
	if got := fixtureDailyLimit(); got != 150 {
		t.Fatalf("showcase daily limit = %d, want 150", got)
	}
}

func TestShowcaseCatalog(t *testing.T) {
	withShowcase(t)
	ctx := context.Background()
	if len(showcaseMovies) < ShowcaseLibraryMovies || len(showcaseSeriesList) < ShowcaseLibrarySeries {
		t.Fatal("seeded counts exceed the catalog")
	}
	md, err := (Metadata{}).MovieDetails(ctx, 910001)
	if err != nil || md.Title != "The Ashen Crown" || md.ReleaseDate == "" {
		t.Fatalf("movie = %+v, %v", md, err)
	}
	// The original fixture catalog is unchanged.
	if md, err := (Metadata{}).MovieDetails(ctx, 900001); err != nil || md.Title != "Fixture Forge Movie" {
		t.Fatalf("fixture movie = %+v, %v", md, err)
	}
	s, err := (Metadata{}).SeriesDetails(ctx, 920003)
	if err != nil || s.Title != "Kingdom of Wolves" || len(s.Seasons) != 3 || len(s.Episodes) != 22 {
		t.Fatalf("series = %+v, %v", s, err)
	}
	seen := map[int64]bool{}
	for _, e := range s.Episodes {
		if seen[e.ID] {
			t.Fatalf("duplicate episode id %d", e.ID)
		}
		seen[e.ID] = true
	}
	if got, _ := (Metadata{}).SearchMovies(ctx, "lantern", 20); len(got) < 3 {
		t.Fatalf("search lantern = %v", got)
	}
	// Future releases and no-release titles get no offer.
	for _, id := range []int64{910020, 910037} {
		if _, offered, ok := showcaseMovieRelease(id); !ok || offered {
			t.Fatalf("%d offered=%v ok=%v", id, offered, ok)
		}
	}
}

func TestShowcaseIndex(t *testing.T) {
	withShowcase(t)
	get := func(query string) string {
		rr := httptest.NewRecorder()
		Index(rr, httptest.NewRequest("GET", "/?apikey="+FixtureIndexKey+"&"+query, nil))
		return rr.Body.String()
	}
	if body := get("t=movie&tmdbid=910001"); !strings.Contains(body, "The.Ashen.Crown.") {
		t.Fatalf("movie release missing: %s", body)
	}
	if body := get("t=movie&tmdbid=910020"); strings.Contains(body, "<item>") {
		t.Fatalf("no-release movie offered: %s", body)
	}
	if body := get("t=tvsearch&tvdbid=920001&season=1&ep=7"); !strings.Contains(body, "S01E07") {
		t.Fatalf("episode 7 missing: %s", body)
	}
	if body := get("t=tvsearch&tvdbid=920010&season=1"); strings.Contains(body, "<item>") {
		t.Fatalf("no-release series offered: %s", body)
	}
	// The original fixture keeps its three-episode limit.
	if body := get("t=tvsearch&tvdbid=900002&season=1&ep=4"); strings.Contains(body, "<item>") {
		t.Fatalf("fixture episode 4 offered: %s", body)
	}
}

func TestShowcaseSlowDownloads(t *testing.T) {
	withShowcase(t)
	now := time.Now()
	if !showcaseHeld(910012, "mock-slow-test", now) {
		t.Fatal("slow title not held")
	}
	if showcaseHeld(910012, "mock-slow-test", now.Add(4*time.Hour)) {
		t.Fatal("slow title held forever")
	}
	if showcaseHeld(910001, "mock-fast-test", now) {
		t.Fatal("ordinary title held")
	}
	if fixtureEpisodeID(900002, 1, 2) != 9000022 || fixtureEpisodeID(920001, 1, 2) != 920001102 {
		t.Fatal("episode identifiers changed")
	}
}
