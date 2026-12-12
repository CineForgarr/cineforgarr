package api

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"slices"
	"testing"

	"github.com/cineforgarr/cineforgarr/next/internal/operatorflow"
	"github.com/cineforgarr/cineforgarr/next/internal/prefs"
)

func TestOptionsAndUnavailableCatalog(t *testing.T) {
	h := newHarness(t)
	h.expect(h.do("GET", "/api/v1/options", nil), 401)
	h.signIn()
	var o Options
	if err := json.Unmarshal(h.expectRaw(h.do("GET", "/api/v1/options", nil), 200), &o); err != nil {
		t.Fatal(err)
	}
	if o.Release["quality"][0] != "2160p" || len(o.QualityPresets) != 3 || o.AddRoot != "fixture" ||
		!slices.ContainsFunc(o.LibraryRoots, func(x Option) bool { return x.Value == "fixture" }) ||
		!slices.ContainsFunc(o.TaskKinds, func(x Option) bool { return x.Value == "feed_sync" }) {
		t.Fatalf("options: %+v", o)
	}
	// The harness metadata can look up IDs but cannot search: say so, call nothing.
	if o.Catalog.MovieSearch || o.Catalog.Reason == "" {
		t.Fatalf("catalog: %+v", o.Catalog)
	}
	var cs CatalogSearch
	if err := json.Unmarshal(h.expectRaw(h.do("GET", "/api/v1/catalog/search?media=movie&q=matrix", nil), 200), &cs); err != nil {
		t.Fatal(err)
	}
	if cs.MovieSearch || len(cs.Results) != 0 || cs.Reason == "" {
		t.Fatalf("unavailable search: %+v", cs)
	}
	h.expect(h.do("GET", "/api/v1/catalog/search?media=music&q=x", nil), 400)
	h.expect(h.do("GET", "/api/v1/catalog/search?media=movie&q=", nil), 400)
}

func TestCatalogSearchAddAndDuplicates(t *testing.T) {
	h := newHarness(t)
	h.srv.MovieMetadata, h.srv.SeriesMetadata, h.srv.FixtureIndex = operatorflow.Metadata{}, operatorflow.Metadata{}, http.NotFoundHandler()
	h.signIn()
	search := func(path string) CatalogSearch {
		var cs CatalogSearch
		if err := json.Unmarshal(h.expectRaw(h.do("GET", path, nil), 200), &cs); err != nil {
			t.Fatal(err)
		}
		return cs
	}
	cs := search("/api/v1/catalog/search?media=movie&q=lantern")
	if !cs.MovieSearch || cs.Source != "synthetic" || len(cs.Results) != 1 || cs.Results[0].TMDBID != 900007 || cs.Results[0].Year != 2025 || cs.Results[0].InLibrary {
		t.Fatalf("movie search: %+v", cs)
	}
	if cs := search("/api/v1/catalog/search?media=movie&q=900007"); len(cs.Results) != 1 {
		t.Fatalf("ID search: %+v", cs)
	}
	h.expect(h.do("POST", "/api/v1/movies", map[string]any{"id": 900007, "profile": "hd", "monitored": true, "root": "elsewhere"}), 400)
	h.expect(h.do("POST", "/api/v1/movies", map[string]any{"id": 900007, "profile": "hd", "monitored": true, "root": "fixture"}), 201)
	if cs := search("/api/v1/catalog/search?media=movie&q=lantern"); !cs.Results[0].InLibrary {
		t.Fatalf("added movie not marked: %+v", cs)
	}
	h.expect(h.do("POST", "/api/v1/movies", map[string]any{"id": 900007, "profile": "hd", "monitored": true}), 409)

	cs = search("/api/v1/catalog/search?media=series&q=harbor%20series")
	if !cs.SeriesSearch || !cs.SeriesAdd || len(cs.Results) != 1 || cs.Results[0].TMDBID != 900008 || cs.Results[0].Status != "ended" || cs.Results[0].InLibrary {
		t.Fatalf("series search: %+v", cs)
	}
	add := map[string]any{"id": 900008, "profile": "hd", "monitoring": map[string]any{"mode": "all", "include_specials": false}, "root": "fixture"}
	h.expect(h.do("POST", "/api/v1/series", add), 201)
	if cs := search("/api/v1/catalog/search?media=series&q=harbor"); !cs.Results[0].InLibrary {
		t.Fatalf("added series not marked: %+v", cs)
	}
	h.expect(h.do("POST", "/api/v1/series", add), 409)
	if cs := search("/api/v1/catalog/search?media=series&q=nothing+like+this"); len(cs.Results) != 0 {
		t.Fatalf("no-match search: %+v", cs)
	}
}

func TestPreferencesPersistAcrossServers(t *testing.T) {
	h := newHarness(t)
	h.signIn()
	if got := h.expect(h.do("GET", "/api/v1/preferences", nil), 200); got["advanced"] != false {
		t.Fatalf("default: %v", got)
	}
	h.expect(h.do("PUT", "/api/v1/preferences", map[string]any{"advanced": true}), 409)
	path := filepath.Join(t.TempDir(), "preferences.json")
	h.srv.Prefs = prefs.Open(path)
	h.expect(h.do("PUT", "/api/v1/preferences", map[string]any{"advanced": true}), 200)
	h.srv.Prefs = prefs.Open(path) // as after a restart
	if got := h.expect(h.do("GET", "/api/v1/preferences", nil), 200); got["advanced"] != true {
		t.Fatalf("after reopen: %v", got)
	}
}
