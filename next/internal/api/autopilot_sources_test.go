package api

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/cineforgarr/cineforgarr/next/internal/discovery"
	"github.com/cineforgarr/cineforgarr/next/internal/feeds"
	"github.com/cineforgarr/cineforgarr/next/internal/librarypreset"
	"github.com/cineforgarr/cineforgarr/next/internal/operatorflow"
)

func decodeInto[T any](t *testing.T, raw []byte) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("decode %T: %v (%s)", v, err, raw)
	}
	return v
}

func feedHarness(t *testing.T, simulated bool) *harness {
	t.Helper()
	h := newHarness(t)
	h.srv.Feeds = &feeds.Runtime{}
	if simulated {
		c, err := operatorflow.SimulatedTMDBClient()
		if err != nil {
			t.Fatal(err)
		}
		h.srv.Feeds = &feeds.Runtime{TMDB: c, TMDBSimulated: true}
	}
	h.h = h.srv.Handler()
	h.signIn()
	return h
}

func TestAutopilotSourcesWithoutProvidersSayWhatTheyNeed(t *testing.T) {
	h := feedHarness(t, false)
	cat := decodeInto[SourceCatalog](t, h.expectRaw(h.do("GET", "/api/v1/autopilot/catalog", nil), 200))
	for _, f := range cat.Feeds {
		if f.State != feeds.NeedsConnection || f.Reason == "" {
			t.Fatalf("feed %s state %s without a connection", f.Key, f.State)
		}
	}
	svc := decodeInto[[]ServiceToggle](t, h.expectRaw(h.do("GET", "/api/v1/autopilot/services?region=US", nil), 200))
	if len(svc) == 0 || svc[0].State != feeds.NeedsConnection || svc[0].Movies {
		t.Fatalf("services claim availability without TMDB: %+v", svc[0])
	}
	h.expect(h.do("GET", "/api/v1/autopilot/services?region=usa", nil), 400)
	// Subscribing still works: the source then reports why it cannot sync.
	h.expect(h.do("POST", "/api/v1/autopilot/sources", SubscribeRequest{Option: "tmdb-trending-movies"}), 200)
	views := decodeInto[[]SourceView](t, h.expectRaw(h.do("GET", "/api/v1/autopilot/sources", nil), 200))
	if len(views) != 1 || views[0].State != feeds.NeedsConnection || views[0].Profile != "hd" || views[0].Root == "" {
		t.Fatalf("sources %+v", views)
	}
	rep := decodeInto[discovery.Report](t, h.expectRaw(h.do("POST", "/api/v1/discovery/preview", nil), 200))
	found := false
	for _, s := range rep.Sources {
		if s.Source == "feed:tmdb-trending-movies" {
			found = strings.Contains(s.Error, "Connect TMDB")
		}
	}
	if !found {
		t.Fatalf("run did not explain the unconnected feed: %+v", rep.Sources)
	}
}

func TestAutopilotOneClickSourcesEndToEnd(t *testing.T) {
	h := feedHarness(t, true)
	cat := decodeInto[SourceCatalog](t, h.expectRaw(h.do("GET", "/api/v1/autopilot/catalog", nil), 200))
	states := map[string]feeds.State{}
	for _, p := range cat.Providers {
		states[p.Key] = p.State
	}
	if states["tmdb"] != feeds.Simulated || states["mdblist"] != feeds.NeedsConnection || states["imdb"] != feeds.Unsupported || states["trakt"] != feeds.NeedsConnection {
		t.Fatalf("provider states %v", states)
	}
	svc := decodeInto[[]ServiceToggle](t, h.expectRaw(h.do("GET", "/api/v1/autopilot/services?region=GB", nil), 200))
	for _, s := range svc {
		if s.Key == "hulu" && (s.Movies || s.Series) {
			t.Fatal("Hulu offered in GB")
		}
	}
	cur := decodeInto[[]CollectionView](t, h.expectRaw(h.do("GET", "/api/v1/autopilot/curator?q=family", nil), 200))
	if len(cur) == 0 || cur[0].Key != "family-night" {
		t.Fatalf("curator %+v", cur)
	}

	// Paste URLs: unsupported providers are explained, supported ones preview.
	pv := decodeInto[SourcePreview](t, h.expectRaw(h.do("POST", "/api/v1/autopilot/sources/preview", SubscribeRequest{URL: "https://www.imdb.com/list/ls055592025/"}), 200))
	if pv.State != feeds.Unsupported || !strings.Contains(pv.Reason, "scrape") || pv.Parsed == nil || pv.Parsed.Provider != "imdb" {
		t.Fatalf("imdb preview %+v", pv)
	}
	h.expect(h.do("POST", "/api/v1/autopilot/sources", SubscribeRequest{URL: "https://www.imdb.com/list/ls055592025/"}), 400)
	h.expect(h.do("POST", "/api/v1/autopilot/sources/preview", SubscribeRequest{URL: "https://evil.example/list/1"}), 400)
	listURL := fmt.Sprintf("https://www.themoviedb.org/list/%d", operatorflow.SimulatedTMDBList)
	pv = decodeInto[SourcePreview](t, h.expectRaw(h.do("POST", "/api/v1/autopilot/sources/preview", SubscribeRequest{URL: listURL, Media: discovery.Movie}), 200))
	if pv.State != feeds.Simulated || len(pv.Items) == 0 || pv.Feed.Key == "" {
		t.Fatalf("tmdb list preview %+v", pv)
	}
	h.expect(h.do("POST", "/api/v1/autopilot/sources", SubscribeRequest{URL: listURL, Media: discovery.Movie}), 200)
	h.expect(h.do("POST", "/api/v1/autopilot/sources", SubscribeRequest{URL: listURL + "-renamed", Media: discovery.Movie}), 200)

	// One-click service, feed and collection.
	h.expect(h.do("POST", "/api/v1/autopilot/sources", SubscribeRequest{Service: "netflix", Region: "US", Media: discovery.Movie}), 200)
	h.expect(h.do("POST", "/api/v1/autopilot/sources", SubscribeRequest{Option: "tmdb-popular-movies"}), 200)
	h.expect(h.do("POST", "/api/v1/autopilot/sources", SubscribeRequest{Collection: "family-night"}), 200)
	h.expect(h.do("POST", "/api/v1/autopilot/sources", SubscribeRequest{Option: "tmdb-popular-movies", Collection: "family-night"}), 400)
	views := decodeInto[[]SourceView](t, h.expectRaw(h.do("GET", "/api/v1/autopilot/sources", nil), 200))
	if len(views) != 4 {
		t.Fatalf("pasting one list twice made two sources: %d", len(views))
	}
	svcOn := decodeInto[[]ServiceToggle](t, h.expectRaw(h.do("GET", "/api/v1/autopilot/services?region=US", nil), 200))
	for _, s := range svcOn {
		if s.Key == "netflix" && (!s.MoviesOn || s.SeriesOn) {
			t.Fatalf("netflix toggle %+v", s)
		}
	}

	// Per-source settings are bounded.
	h.expect(h.do("PUT", "/api/v1/autopilot/sources/tmdb-popular-movies", SourceSettings{Enabled: true, MaxItems: 40, MaxPerDay: 99, MaxPerWeek: 100}), 400)
	h.expect(h.do("PUT", "/api/v1/autopilot/sources/tmdb-popular-movies", SourceSettings{Enabled: true, MaxItems: 40, MaxPerDay: 1, MaxPerWeek: 3, MinRating: 7}), 200)
	h.expect(h.do("PUT", "/api/v1/autopilot/sources/nope", SourceSettings{Enabled: true, MaxItems: 40, MaxPerDay: 1, MaxPerWeek: 3}), 404)

	// One run reads every feed and dedupes across them with provenance.
	rep := decodeInto[discovery.Report](t, h.expectRaw(h.do("POST", "/api/v1/discovery/preview", nil), 200))
	read := map[string]discovery.SourceResult{}
	for _, s := range rep.Sources {
		read[s.Source] = s
	}
	for _, key := range []string{"feed:svc-netflix-us-movies", "feed:tmdb-popular-movies", "feed:curator-family-night"} {
		if read[key].Error != "" || read[key].Items == 0 {
			t.Fatalf("%s: %+v", key, read[key])
		}
	}
	if read["feed:tmdb-popular-movies"].Items > 40 {
		t.Fatalf("max items ignored: %d", read["feed:tmdb-popular-movies"].Items)
	}
	multi := 0
	for _, d := range rep.Decisions {
		if len(d.Sources) > 1 {
			multi++
		}
	}
	if multi == 0 || rep.Counts[discovery.WouldAdmit] > 20 {
		t.Fatalf("dedup/provenance or budget broken: multi=%d counts=%v", multi, rep.Counts)
	}

	// Removing a source keeps the library.
	h.expect(h.do("DELETE", "/api/v1/autopilot/sources/tmdb-popular-movies", nil), 204)
	h.expect(h.do("DELETE", "/api/v1/autopilot/sources/tmdb-popular-movies", nil), 404)
	if movies := h.expectRaw(h.do("GET", "/api/v1/movies", nil), 200); !strings.Contains(string(movies), "Fixture Matrix") {
		t.Fatal("library changed when a source was removed")
	}
}

func TestLibraryPresetsApplySwapAndRollBack(t *testing.T) {
	h := feedHarness(t, true)
	list := decodeInto[[]LibraryPresetView](t, h.expectRaw(h.do("GET", "/api/v1/autopilot/library-presets", nil), 200))
	if len(list) != 5 || list[0].Key != "founder" || list[0].Active {
		t.Fatalf("presets %+v", list)
	}
	pv := decodeInto[LibraryPresetPreview](t, h.expectRaw(h.do("POST", "/api/v1/autopilot/library-presets/founder/preview", librarypreset.Choices{}), 200))
	if len(pv.Changes) == 0 || pv.ProfileStatus != "new" {
		t.Fatalf("preview %+v", pv)
	}
	if v := decodeInto[[]SourceView](t, h.expectRaw(h.do("GET", "/api/v1/autopilot/sources", nil), 200)); len(v) != 0 {
		t.Fatal("preview wrote sources")
	}
	modeBefore := h.expect(h.do("GET", "/api/v1/autopilot", nil), 200)["mode"]
	founder := decodeInto[LibraryPresetApplied](t, h.expectRaw(h.do("POST", "/api/v1/autopilot/library-presets/founder/apply", librarypreset.Choices{}), 200))
	if founder.Profile != "founder-hq" || founder.Application.ID == 0 {
		t.Fatalf("apply %+v", founder)
	}
	if modeAfter := h.expect(h.do("GET", "/api/v1/autopilot", nil), 200)["mode"]; modeAfter != modeBefore {
		t.Fatalf("applying a preset changed the autopilot mode %v -> %v", modeBefore, modeAfter)
	}
	if _, err := h.srv.Acquire.Profile(t.Context(), "founder-hq"); err != nil {
		t.Fatal(err)
	}
	views := decodeInto[[]SourceView](t, h.expectRaw(h.do("GET", "/api/v1/autopilot/sources", nil), 200))
	for _, v := range views {
		if v.Profile != "founder-hq" || !strings.HasPrefix(v.Feed.Origin, "preset:founder@1") {
			t.Fatalf("founder source %+v", v)
		}
	}
	// One-click sources added now use the active preset's profile.
	h.expect(h.do("POST", "/api/v1/autopilot/sources", SubscribeRequest{Option: "tmdb-on-the-air"}), 200)
	h.expect(h.do("POST", "/api/v1/autopilot/library-presets/streaming/apply", librarypreset.Choices{Region: "US", Services: []string{"netflix", "nope"}}), 400)
	streaming := decodeInto[LibraryPresetApplied](t, h.expectRaw(h.do("POST", "/api/v1/autopilot/library-presets/streaming/apply",
		librarypreset.Choices{Region: "GB", Services: []string{"netflix", "britbox"}}), 200))
	views = decodeInto[[]SourceView](t, h.expectRaw(h.do("GET", "/api/v1/autopilot/sources", nil), 200))
	enabled := map[string]bool{}
	for _, v := range views {
		enabled[v.Feed.Key] = v.Feed.Enabled
		if v.Feed.Key == "tmdb-on-the-air" && v.Profile != "founder-hq" {
			t.Fatalf("one-click source profile %q", v.Profile)
		}
	}
	if enabled["tmdb-trending-movies"] || !enabled["svc-britbox-gb-movies"] || !enabled["tmdb-on-the-air"] {
		t.Fatalf("after swap %v", enabled)
	}
	active := decodeInto[[]LibraryPresetView](t, h.expectRaw(h.do("GET", "/api/v1/autopilot/library-presets", nil), 200))
	for _, p := range active {
		if p.Active != (p.Key == "streaming") {
			t.Fatalf("active flags %+v", active)
		}
	}
	res := decodeInto[discovery.RollbackResult](t, h.expectRaw(h.do("POST", fmt.Sprintf("/api/v1/autopilot/library-presets/history/%d/rollback", streaming.Application.ID), nil), 200))
	if len(res.Restored) == 0 {
		t.Fatal("rollback restored nothing")
	}
	h.expect(h.do("POST", fmt.Sprintf("/api/v1/autopilot/library-presets/history/%d/rollback", streaming.Application.ID), nil), 409)
	h.expect(h.do("POST", "/api/v1/autopilot/library-presets/history/999/rollback", nil), 404)
	views = decodeInto[[]SourceView](t, h.expectRaw(h.do("GET", "/api/v1/autopilot/sources", nil), 200))
	for _, v := range views {
		enabled[v.Feed.Key] = v.Feed.Enabled
	}
	if _, still := enabled["svc-britbox-gb-movies"]; !enabled["tmdb-trending-movies"] || still && len(views) != 5 {
		t.Fatalf("rollback did not restore founder: %v (%d sources)", enabled, len(views))
	}
	hist := decodeInto[[]discovery.PresetApplication](t, h.expectRaw(h.do("GET", "/api/v1/autopilot/library-presets/history", nil), 200))
	if len(hist) != 2 || hist[0].RolledBackAt == 0 {
		t.Fatalf("history %+v", hist)
	}
	h.expect(h.do("POST", "/api/v1/autopilot/library-presets/nope/preview", librarypreset.Choices{}), 404)
}
