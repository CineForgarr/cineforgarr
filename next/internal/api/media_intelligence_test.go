package api

import "testing"

func TestPhaseThreeSettingsContracts(t *testing.T) {
	h := storageHarness(t)
	h.expect(h.do("PUT", "/api/v1/catalog/maintenance", map[string]int{"movie_delay_days": 91}), 400)
	h.expect(h.do("PUT", "/api/v1/catalog/maintenance", map[string]int{"movie_delay_days": 14}), 200)
	if got := h.expect(h.do("GET", "/api/v1/catalog/maintenance", nil), 200); got["refresh_enabled"] != false {
		t.Fatalf("settings enabled a provider: %+v", got)
	}
	path := "/api/v1/subtitles/profile?root=films"
	h.expect(h.do("GET", path, nil), 404)
	h.expect(h.do("PUT", path, map[string]any{"languages": []string{"en", "fr"}, "forced": "also", "sdh": "prefer", "include_embedded": true}), 200)
	got := h.expect(h.do("GET", path, nil), 200)
	if got["forced"] != "also" || got["include_embedded"] != true {
		t.Fatalf("profile was not saved: %+v", got)
	}
	h.expect(h.do("GET", "/api/v1/subtitles/profile?root=films&media=movie&tmdb_id=23", nil), 400)
	h.expect(h.do("GET", "/api/v1/media/evidence?media=series&tmdb_id=23", nil), 400)
	h.expect(h.do("GET", "/api/v1/media/evidence?media=movie&tmdb_id=23", nil), 503)
}
