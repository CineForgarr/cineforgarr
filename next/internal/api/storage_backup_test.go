package api

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cineforgarr/cineforgarr/next/internal/discovery"
	"github.com/cineforgarr/cineforgarr/next/internal/operatorflow"
	"github.com/cineforgarr/cineforgarr/next/internal/prefs"
	"github.com/cineforgarr/cineforgarr/next/internal/release"
	"github.com/cineforgarr/cineforgarr/next/internal/storage"
)

func storageHarness(t *testing.T) *harness {
	h := newHarness(t)
	dir := t.TempDir()
	h.srv.Storage = storage.Open(filepath.Join(dir, "storage.json"))
	h.srv.Prefs = prefs.Open(filepath.Join(dir, "preferences.json"))
	h.h = h.srv.Handler()
	h.signIn()
	return h
}

func decodeAs[T any](t *testing.T, raw []byte) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("decode: %v: %s", err, raw)
	}
	return v
}

func TestStorageDestinationsAvailabilityAndProtection(t *testing.T) {
	h := storageHarness(t)
	list := decodeAs[[]StorageDestination](t, h.expectRaw(h.do("GET", "/api/v1/storage/destinations", nil), 200))
	if len(list) != 0 {
		t.Fatalf("no runtime should mean no built-in destination: %+v", list)
	}
	h.srv.FixtureIndex = http.NotFoundHandler()
	h.srv.MovieMetadata, h.srv.SeriesMetadata = operatorflow.Metadata{}, operatorflow.Metadata{}
	list = decodeAs[[]StorageDestination](t, h.expectRaw(h.do("GET", "/api/v1/storage/destinations", nil), 200))
	if len(list) != 1 || !list[0].Builtin || !list[0].Available || list[0].Root != "fixture" || len(list[0].DefaultFor) != 2 {
		t.Fatalf("built-in destination: %+v", list)
	}
	kids := map[string]any{"key": "kids", "label": "Kids movies", "kind": "virtual", "root": "kids", "media": []string{"movie"}, "default_for": []string{"movie"}}
	h.expect(h.do("PUT", "/api/v1/storage/destinations/kids", kids), 200)
	list = decodeAs[[]StorageDestination](t, h.expectRaw(h.do("GET", "/api/v1/storage/destinations", nil), 200))
	if len(list) != 2 || list[1].Available || list[1].Reason == "" || strings.Join(list[0].DefaultFor, ",") != "series" {
		t.Fatalf("unserved destination: %+v", list)
	}
	// A default that is not served is skipped; adding still lands in served storage.
	h.expect(h.do("POST", "/api/v1/movies", map[string]any{"id": 900007, "profile": "hd", "monitored": true, "destination": "kids"}), 409)
	h.expect(h.do("POST", "/api/v1/movies", map[string]any{"id": 900007, "profile": "hd", "monitored": true, "destination": "nowhere"}), 400)
	h.expect(h.do("POST", "/api/v1/movies", map[string]any{"id": 900007, "profile": "hd", "monitored": true, "destination": "library"}), 201)
	h.expect(h.do("POST", "/api/v1/series", map[string]any{"id": 900008, "profile": "hd", "monitoring": map[string]any{"mode": "all"}, "destination": "kids"}), 400)

	kids["root"] = "elsewhere"
	h.expect(h.do("PUT", "/api/v1/storage/destinations/kids", kids), 409)
	h.expect(h.do("PUT", "/api/v1/storage/destinations/disk", map[string]any{"key": "disk", "label": "Disk", "kind": "physical", "root": "disk", "media": []string{"movie"}}), 400)
	// The harness has a movie stored under "films": that destination cannot be removed.
	h.expect(h.do("PUT", "/api/v1/storage/destinations/films", map[string]any{"key": "films", "label": "Films", "kind": "virtual", "root": "films", "media": []string{"movie"}}), 200)
	h.expect(h.do("DELETE", "/api/v1/storage/destinations/films", nil), 409)
	h.expect(h.do("DELETE", "/api/v1/storage/destinations/kids", nil), 204)
	h.expect(h.do("DELETE", "/api/v1/storage/destinations/kids", nil), 404)
}

func TestConfigBackupRoundTripAndPreview(t *testing.T) {
	h := storageHarness(t)
	ctx := t.Context()
	rule := discovery.Rule{Key: "new-films", Label: "New films", Media: discovery.Movie, Enabled: true, Priority: 10, MaxPerDay: 2, MaxPerWeek: 5, Profile: "hd", Root: "films"}
	if err := h.srv.Discovery.SaveRule(ctx, rule); err != nil {
		t.Fatal(err)
	}
	if err := h.srv.Discovery.SetGoals(ctx, discovery.Goals{MaxMovies: 40, MaxSeries: 4, MaxAdmitsPerDay: 3}); err != nil {
		t.Fatal(err)
	}
	h.expect(h.do("PUT", "/api/v1/storage/destinations/films", map[string]any{"key": "films", "label": "Films", "kind": "virtual", "root": "films", "media": []string{"movie"}}), 200)
	h.expect(h.do("PUT", "/api/v1/preferences", map[string]any{"advanced": true}), 200)

	w := h.do("GET", "/api/v1/config/backup", nil)
	raw := h.expectRaw(w, 200)
	if !strings.Contains(w.Header().Get("Content-Disposition"), "cineforgarr-config-") {
		t.Fatalf("download name: %q", w.Header().Get("Content-Disposition"))
	}
	backup := decodeAs[ConfigBackup](t, raw)
	if backup.Format != backupFormat || backup.Schema != backupSchema || len(backup.Profiles) != 1 || len(backup.Rules) != 1 ||
		len(backup.Destinations) != 1 || backup.Goals.MaxMovies != 40 || !backup.Preferences.Advanced || len(backup.Excludes) == 0 {
		t.Fatalf("backup: %+v", backup)
	}
	for _, secret := range []string{"credential", "password", "endpoint", "token"} {
		if strings.Contains(strings.ToLower(string(raw)), `"`+secret) {
			t.Fatalf("backup carries %s: %s", secret, raw)
		}
	}

	// Change everything, then restore the file.
	changed := backup.Profiles[0]
	changed.Label = "Changed"
	if err := h.srv.Acquire.SaveProfile(ctx, changed); err != nil {
		t.Fatal(err)
	}
	if err := h.srv.Discovery.SetGoals(ctx, discovery.Goals{MaxMovies: 1}); err != nil {
		t.Fatal(err)
	}
	if err := h.srv.Discovery.DeleteRule(ctx, "new-films"); err != nil {
		t.Fatal(err)
	}
	h.expect(h.do("PUT", "/api/v1/preferences", map[string]any{"advanced": false}), 200)

	prev := decodeAs[RestorePreview](t, h.expectRaw(h.do("POST", "/api/v1/config/restore/preview", backup), 200))
	byKey := map[string]SectionPreview{}
	for _, s := range prev.Sections {
		byKey[s.Key] = s
	}
	if !prev.Compatible || byKey["quality_profiles"].Change != 1 || byKey["discovery_rules"].Add != 1 || byKey["discovery_goals"].Change != 1 ||
		byKey["storage_destinations"].Same != 1 || byKey["scheduler"].Same != 1 || byKey["preferences"].Change != 1 {
		t.Fatalf("preview: %+v", prev)
	}
	all := []string{"quality_profiles", "storage_destinations", "discovery_rules", "discovery_goals", "scheduler", "preferences"}
	h.expect(h.do("POST", "/api/v1/config/restore", map[string]any{"backup": backup, "sections": all}), 400)
	res := decodeAs[RestoreResult](t, h.expectRaw(h.do("POST", "/api/v1/config/restore", map[string]any{"backup": backup, "sections": all, "confirm": true}), 200))
	if res.Applied["discovery_rules"] != 1 || res.Previous.Goals.MaxMovies != 1 || res.Previous.Profiles[0].Label != "Changed" {
		t.Fatalf("restore result: %+v", res)
	}
	again := decodeAs[ConfigBackup](t, h.expectRaw(h.do("GET", "/api/v1/config/backup", nil), 200))
	again.CreatedAt = backup.CreatedAt
	a, _ := json.Marshal(again)
	b, _ := json.Marshal(backup)
	if string(a) != string(b) {
		t.Fatalf("round trip differs:\n%s\n%s", a, b)
	}
	if mode := h.expect(h.do("GET", "/api/v1/autopilot", nil), 200)["mode"]; mode != string(*backup.Mode) {
		t.Fatalf("mode changed by restore: %v", mode)
	}
}

func TestConfigRestoreRefusesIncompatibleOrInvalid(t *testing.T) {
	h := storageHarness(t)
	newer := ConfigBackup{Format: backupFormat, Schema: backupSchema + 1}
	p := decodeAs[RestorePreview](t, h.expectRaw(h.do("POST", "/api/v1/config/restore/preview", newer), 200))
	if p.Compatible || len(p.Problems) == 0 {
		t.Fatalf("newer schema accepted: %+v", p)
	}
	h.expect(h.do("POST", "/api/v1/config/restore", map[string]any{"backup": newer, "sections": []string{"scheduler"}, "confirm": true}), 409)
	foreign := map[string]any{"format": "something-else", "schema": 1}
	if p := decodeAs[RestorePreview](t, h.expectRaw(h.do("POST", "/api/v1/config/restore/preview", foreign), 200)); p.Compatible {
		t.Fatalf("foreign file accepted: %+v", p)
	}
	bad := ConfigBackup{Format: backupFormat, Schema: backupSchema,
		Profiles: []release.Profile{{Key: "BAD KEY", Label: ""}},
		Rules:    []discovery.Rule{{Key: "r", Label: "R", Media: discovery.Movie, Priority: 5, Profile: "missing", Root: "films"}}}
	p = decodeAs[RestorePreview](t, h.expectRaw(h.do("POST", "/api/v1/config/restore/preview", bad), 200))
	for _, s := range p.Sections {
		if (s.Key == "quality_profiles" || s.Key == "discovery_rules") && len(s.Problems) == 0 {
			t.Fatalf("%s problems not reported: %+v", s.Key, s)
		}
	}
	h.expect(h.do("POST", "/api/v1/config/restore", map[string]any{"backup": bad, "sections": []string{"discovery_rules"}, "confirm": true}), 409)
	h.expect(h.do("POST", "/api/v1/config/restore", map[string]any{"backup": bad, "sections": []string{"scheduler"}, "confirm": true}), 400)
	if rules, _ := h.srv.Discovery.Rules(t.Context()); len(rules) != 0 {
		t.Fatalf("refused restore wrote rules: %+v", rules)
	}
	old := map[string]any{"schema": 1, "quality_profiles": []any{}, "scheduler": nil}
	if p := decodeAs[RestorePreview](t, h.expectRaw(h.do("POST", "/api/v1/config/restore/preview", old), 200)); !p.Compatible {
		t.Fatalf("schema 1 export refused: %+v", p)
	}
}

func TestStorageRestorePreviewRejectsRootCollisionWithoutPartialWrites(t *testing.T) {
	h := storageHarness(t)
	saved := storage.Destination{Key: "films", Label: "Films", Kind: "virtual", Root: "films", Media: []string{"movie"}}
	h.expect(h.do("PUT", "/api/v1/storage/destinations/films", saved), 200)
	valid, conflict := saved, saved
	valid.Key, valid.Root = "extra", "extra"
	conflict.Key = "other"
	b := ConfigBackup{Format: backupFormat, Schema: backupSchema, Destinations: []storage.Destination{valid, conflict}}
	p := decodeAs[RestorePreview](t, h.expectRaw(h.do("POST", "/api/v1/config/restore/preview", b), 200))
	for _, section := range p.Sections {
		if section.Key == "storage_destinations" && len(section.Problems) != 1 {
			t.Fatalf("expected root collision in preview: %+v", section)
		}
	}
	h.expect(h.do("POST", "/api/v1/config/restore", map[string]any{"backup": b, "sections": []string{"storage_destinations"}, "confirm": true}), 409)
	list := decodeAs[[]StorageDestination](t, h.expectRaw(h.do("GET", "/api/v1/storage/destinations", nil), 200))
	if len(list) != 1 || list[0].Key != "films" || list[0].Titles == 0 {
		t.Fatalf("restore unexpectedly altered placement or registry: %+v", list)
	}
}

func TestStorageAddRejectsConflictingAndIncompatiblePlacement(t *testing.T) {
	h := storageHarness(t)
	h.srv.FixtureIndex = http.NotFoundHandler()
	h.srv.MovieMetadata, h.srv.SeriesMetadata = operatorflow.Metadata{}, operatorflow.Metadata{}
	d := storage.Destination{Key: "films-only", Label: "Films only", Kind: "virtual", Root: "fixture", Media: []string{"movie"}}
	h.expect(h.do("PUT", "/api/v1/storage/destinations/films-only", d), 200)
	h.expect(h.do("POST", "/api/v1/movies", map[string]any{"id": 900007, "profile": "hd", "destination": "films-only", "root": "another"}), 400)
	h.expect(h.do("POST", "/api/v1/series", map[string]any{"id": 900008, "profile": "hd", "monitoring": map[string]string{"mode": "all"}}), 409)
	h.expect(h.do("POST", "/api/v1/series", map[string]any{"id": 900008, "profile": "hd", "root": "fixture", "monitoring": map[string]string{"mode": "all"}}), 400)
	h.expect(h.do("POST", "/api/v1/movies", map[string]any{"id": 900007, "profile": "hd", "destination": "films-only", "root": "fixture"}), 201)
	got, err := h.srv.Acquire.Movie(t.Context(), 900007)
	if err != nil || got.RootKey != "fixture" {
		t.Fatalf("wrong catalog placement: %+v %v", got, err)
	}
}

func TestSyntheticIndexerAndStaleReview(t *testing.T) {
	h := storageHarness(t)
	// Never offered outside the fixture runtime.
	h.expect(h.do("POST", "/api/v1/indexers/synthetic", nil), 409)
	status := decodeAs[KingdomStatus](t, h.expectRaw(h.do("GET", "/api/v1/onboarding", nil), 200))
	if status.SyntheticIndexer {
		t.Fatal("synthetic indexer offered without the fixture runtime")
	}
	h.srv.FixtureIndex = http.NotFoundHandler()
	h.expect(h.do("POST", "/api/v1/indexers/synthetic", nil), 409)

	review := decodeAs[KingdomStatus](t, h.expectRaw(h.do("PUT", "/api/v1/onboarding/review", map[string]any{"confirm": true,
		"plan": map[string]string{"mode": "assisted", "storage": "virtual", "library": "fresh", "discovery": "later"}}), 200))
	if review.Review == nil || !review.Review.Current {
		t.Fatalf("fresh review should be current: %+v", review.Review)
	}

	h.srv.FixtureIndexURL = "http://127.0.0.1:1/fixtures/newznab"
	status = decodeAs[KingdomStatus](t, h.expectRaw(h.do("GET", "/api/v1/onboarding", nil), 200))
	if !status.SyntheticIndexer {
		t.Fatal("synthetic indexer not offered in the fixture runtime")
	}
	made := decodeAs[IndexerView](t, h.expectRaw(h.do("POST", "/api/v1/indexers/synthetic", nil), 201))
	if made.Key != "synthetic-test" || !made.HasCredential || made.Enabled || made.Endpoint != h.srv.FixtureIndexURL {
		t.Fatalf("synthetic indexer: %+v", made)
	}
	h.expect(h.do("POST", "/api/v1/indexers/synthetic", nil), 409)
	if strings.Contains(h.do("GET", "/api/v1/indexers", nil).Body.String(), operatorflow.FixtureIndexKey) {
		t.Fatal("indexer list leaked the fixture credential")
	}

	// Adding an indexer changes reviewed configuration: the wizard must be
	// told to save again instead of offering an activation the server refuses.
	status = decodeAs[KingdomStatus](t, h.expectRaw(h.do("GET", "/api/v1/onboarding", nil), 200))
	if status.Review == nil || status.Review.Current {
		t.Fatalf("review should be stale after an indexer was added: %+v", status.Review)
	}
	h.expect(h.do("POST", "/api/v1/onboarding/activate", map[string]any{"revision": status.Review.Revision, "expected_mode": status.Mode, "confirm": true}), 409)
}
