package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/auth"
	"github.com/cineforgarr/cineforgarr/next/internal/autopilot"
	"github.com/cineforgarr/cineforgarr/next/internal/backlog"
	"github.com/cineforgarr/cineforgarr/next/internal/discovery"
	"github.com/cineforgarr/cineforgarr/next/internal/indexers"
	"github.com/cineforgarr/cineforgarr/next/internal/infrastructure"
	"github.com/cineforgarr/cineforgarr/next/internal/movies"
	"github.com/cineforgarr/cineforgarr/next/internal/operatorflow"
	"github.com/cineforgarr/cineforgarr/next/internal/release"
	"github.com/cineforgarr/cineforgarr/next/internal/scheduler"
	"github.com/cineforgarr/cineforgarr/next/internal/secrets"
	"github.com/cineforgarr/cineforgarr/next/internal/television"
	"github.com/cineforgarr/cineforgarr/next/internal/webui"
)

var now = time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)

func TestOperatorCannotClearSystemHold(t *testing.T) {
	h := newHarness(t)
	h.signIn()
	if err := h.srv.Scheduler.Pause(t.Context(), "origin:backlog", "system: autopilot shadow", now); err != nil {
		t.Fatal(err)
	}
	h.expect(h.do("POST", "/api/v1/pauses", map[string]string{"scope": "origin:backlog", "reason": "replace hold"}), 409)
	h.expect(h.do("DELETE", "/api/v1/pauses/origin:backlog", nil), 409)
	pauses := h.expect(h.do("GET", "/api/v1/pauses", nil), 200)
	if pauses["origin:backlog"] != "system: autopilot shadow" {
		t.Fatalf("system hold changed: %v", pauses)
	}
}

func TestAtomicCatalogAndQualityPreview(t *testing.T) {
	h := newHarness(t)
	h.signIn()
	h.expect(h.do("PATCH", "/api/v1/movies/603", map[string]any{"monitored": false, "profile": "not-found"}), 400)
	if h.expect(h.do("GET", "/api/v1/movies/603", nil), 200)["monitored"] != true {
		t.Fatal("rejected patch changed monitoring")
	}
	p := release.Profile{Key: "custom", Label: "Custom", Selection: release.Preferences{
		QualityFallback: []string{"1080p"}, RequiredTerms: []string{"web dl"},
		RejectedTerms: []string{"sample"}, TermScores: []release.TermScore{{Term: "proper", Score: 9}},
	}}
	h.expect(h.do("PUT", "/api/v1/profiles/custom", p, func(r *http.Request) { r.Header.Del(csrfHeader) }), 403)
	h.expect(h.do("PUT", "/api/v1/profiles/custom", p), 200)
	h.expect(h.do("PATCH", "/api/v1/movies/bulk", map[string]any{"ids": []int{603, 604}, "monitored": false, "profile": "custom"}), 400)
	got := h.expect(h.do("GET", "/api/v1/movies/603", nil), 200)
	if got["monitored"] != true || got["profile"] != "hd" {
		t.Fatalf("bulk update leaked: %v", got)
	}
	h.expect(h.do("PATCH", "/api/v1/movies/bulk", map[string]any{"ids": []int{603, 603}, "monitored": false, "profile": "custom"}), 204)
	got = h.expect(h.do("GET", "/api/v1/movies/603", nil), 200)
	if got["monitored"] != false || got["profile"] != "custom" {
		t.Fatalf("bulk update not persisted: %v", got)
	}
	preview := h.expect(h.do("POST", "/api/v1/profiles/preview", map[string]any{"profile": p, "releases": []map[string]any{
		{"title": "Fixture.1080p.WEB-DL", "size_bytes": 100},
		{"title": "Fixture.1080p.WEB-DL.PROPER", "size_bytes": 200},
		{"title": "Fixture.1080p.WEB-DL.SAMPLE", "size_bytes": 50},
	}}), 200)
	if preview["ranked"].([]any)[0].(map[string]any)["id"] != "2" ||
		preview["rejected"].([]any)[0].(map[string]any)["reason"] != "release_term_rejected" {
		t.Fatalf("unexpected ranking: %v", preview)
	}
}

type movieMeta movies.Metadata

func (m movieMeta) MovieDetails(context.Context, int64) (movies.Metadata, error) {
	return movies.Metadata(m), nil
}

type seriesMeta television.Series

func (s seriesMeta) SeriesDetails(context.Context, int64) (television.Series, error) {
	return television.Series(s), nil
}

type harness struct {
	t      *testing.T
	srv    *Server
	h      http.Handler
	cookie *http.Cookie
	csrf   string
	token  string
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	store, err := acquire.Open(ctx, filepath.Join(dir, "app.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	sched, err := scheduler.Open(ctx, filepath.Join(dir, "scheduler.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sched.Close() })
	disc, err := discovery.Open(ctx, filepath.Join(dir, "discovery.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { disc.Close() })
	vault, err := secrets.Open(filepath.Join(dir, "secrets.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	a, err := auth.Open(filepath.Join(dir, "operator.json"))
	if err != nil {
		t.Fatal(err)
	}
	ap, err := autopilot.Open(ctx, filepath.Join(dir, "autopilot.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ap.Close() })
	pilot := &autopilot.Pilot{Store: ap, Scheduler: sched, Backlog: backlog.Engine{Source: store, Scheduler: sched},
		Discovery: func(ctx context.Context, at time.Time) (discovery.Report, error) {
			sources, _, err := disc.Lists(ctx)
			if err != nil {
				return discovery.Report{}, err
			}
			return (&discovery.Engine{Store: disc, Sources: sources, Library: store}).Run(ctx, true, at)
		}}
	srv := &Server{Acquire: store, Scheduler: sched, Discovery: disc, Autopilot: pilot, Automation: true, Vault: vault, Auth: a, Clock: func() time.Time { return now },
		Indexers: indexers.Fixtures{Registry: store, Credentials: vault}, Version: "test",
		Web: fstest.MapFS{"index.html": {Data: []byte("<!doctype html><title>Cineforgarr</title>")}, "assets/app.js": {Data: []byte("1")}}}
	p := release.Profile{Key: "hd", Label: "HD", AllowUpgrades: true, UpgradeCutoff: "1080p", Selection: release.Preferences{QualityFallback: []string{"1080p", "720p"}}}
	steps := []error{
		store.SaveProfile(ctx, p),
		store.RefreshMovie(ctx, movieMeta{TMDBID: 603, IMDbID: "tt0133093", Title: "Fixture Matrix", ReleaseDate: "1999-03-31"}, 603, now),
		store.RefreshSeries(ctx, seriesMeta{TMDBID: 91, TVDBID: 810, Title: "Fixture Series", Status: television.Continuing, Seasons: []int{1},
			Episodes: []television.Episode{{ID: 501, Number: television.Number{Season: 1, Episode: 1}, Title: "One", AirDate: "2026-01-01"}}}, 91, now),
	}
	if _, err := store.AddMovie(ctx, 603, "hd", "films", true); err != nil {
		steps = append(steps, err)
	}
	for _, err := range steps {
		if err != nil {
			t.Fatal(err)
		}
	}
	return &harness{t: t, srv: srv, h: srv.Handler(), token: a.SetupToken()}
}

func (h *harness) do(method, path string, body any, mutate ...func(*http.Request)) *httptest.ResponseRecorder {
	h.t.Helper()
	var rd io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rd = bytes.NewReader(raw)
	}
	r := httptest.NewRequest(method, path, rd)
	r.RemoteAddr = "192.0.2.10:5000"
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	if h.cookie != nil {
		r.AddCookie(h.cookie)
	}
	if h.csrf != "" {
		r.Header.Set(csrfHeader, h.csrf)
	}
	for _, m := range mutate {
		m(r)
	}
	w := httptest.NewRecorder()
	h.h.ServeHTTP(w, r)
	return w
}

func (h *harness) expectRaw(w *httptest.ResponseRecorder, status int) []byte {
	h.t.Helper()
	if w.Code != status {
		h.t.Fatalf("status %d, want %d: %s", w.Code, status, w.Body.String())
	}
	return w.Body.Bytes()
}

func (h *harness) expect(w *httptest.ResponseRecorder, status int) map[string]any {
	h.t.Helper()
	if w.Code != status {
		h.t.Fatalf("status %d, want %d: %s", w.Code, status, w.Body.String())
	}
	var v map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &v)
	return v
}

func (h *harness) signIn() {
	h.t.Helper()
	h.expect(h.do("POST", "/api/v1/setup", map[string]string{"token": h.token, "username": "warden", "password": "correct horse battery"}), 201)
	w := h.do("POST", "/api/v1/session", map[string]string{"username": "warden", "password": "correct horse battery"})
	v := h.expect(w, 200)
	h.csrf = v["csrf"].(string)
	for _, c := range w.Result().Cookies() {
		if c.Name == cookieName {
			h.cookie = c
		}
	}
}

func TestSetupLoginSessionAndCSRF(t *testing.T) {
	h := newHarness(t)
	v := h.expect(h.do("GET", "/api/v1/status", nil), 200)
	if v["configured"] != false || v["authenticated"] != false {
		t.Fatalf("status: %v", v)
	}
	h.expect(h.do("GET", "/api/v1/movies", nil), 401)
	h.expect(h.do("POST", "/api/v1/setup", map[string]string{"token": "wrong", "username": "warden", "password": "correct horse battery"}), 403)
	h.expect(h.do("POST", "/api/v1/setup", map[string]string{"token": h.token, "username": "warden", "password": "short"}), 400)
	h.expect(h.do("POST", "/api/v1/setup", map[string]string{"token": h.token, "username": "warden", "password": "correct horse battery"},
		func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") }), 403)
	h.expect(h.do("POST", "/api/v1/setup", map[string]string{"token": h.token, "username": "warden", "password": "correct horse battery"}), 201)
	h.expect(h.do("POST", "/api/v1/setup", map[string]string{"token": h.token, "username": "x", "password": "another long password"}), 409)

	for range 5 {
		h.expect(h.do("POST", "/api/v1/session", map[string]string{"username": "warden", "password": "wrong password!"}), 401)
	}
	h.expect(h.do("POST", "/api/v1/session", map[string]string{"username": "warden", "password": "correct horse battery"}), 429)
	// Another client is not affected by the throttle.
	w := h.do("POST", "/api/v1/session", map[string]string{"username": "warden", "password": "correct horse battery"},
		func(r *http.Request) { r.RemoteAddr = "192.0.2.11:5000" })
	v = h.expect(w, 200)
	var c *http.Cookie
	for _, ck := range w.Result().Cookies() {
		if ck.Name == cookieName {
			c = ck
		}
	}
	if c == nil || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode {
		t.Fatalf("cookie attributes: %+v", c)
	}
	h.cookie, h.csrf = c, ""
	h.expect(h.do("GET", "/api/v1/movies", nil), 200)
	h.expect(h.do("POST", "/api/v1/movies/603/search", nil), 403)
	h.csrf = v["csrf"].(string)
	h.expect(h.do("POST", "/api/v1/movies/603/search", nil, func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }), 403)
	h.expect(h.do("POST", "/api/v1/movies/603/search", nil), 202)
	if s := h.expect(h.do("GET", "/api/v1/status", nil), 200); s["authenticated"] != true || s["username"] != "warden" {
		t.Fatalf("status after login: %v", s)
	}
	h.expect(h.do("POST", "/api/v1/account/password", map[string]string{"current": "nope", "next": "another long password"}), 400)
	h.expect(h.do("POST", "/api/v1/account/password", map[string]string{"current": "correct horse battery", "next": "another long password"}), 204)
	h.expect(h.do("GET", "/api/v1/movies", nil), 401) // password change ends sessions
}

func TestLibraryAndQueueContract(t *testing.T) {
	h := newHarness(t)
	h.signIn()
	var list []acquire.MovieSummary
	w := h.do("GET", "/api/v1/movies", nil)
	_ = json.Unmarshal(w.Body.Bytes(), &list)
	if len(list) != 1 || list[0].Status != "wanted" || list[0].Title != "Fixture Matrix" || list[0].Year != 1999 {
		t.Fatalf("movies: %s", w.Body.String())
	}
	v := h.expect(h.do("PATCH", "/api/v1/movies/603", map[string]any{"monitored": false}), 200)
	if v["status"] != "unmonitored" {
		t.Fatalf("patch: %v", v)
	}
	h.expect(h.do("PATCH", "/api/v1/movies/603", map[string]any{"profile": "missing-profile"}), 400)
	h.expect(h.do("PATCH", "/api/v1/movies/603", map[string]any{"unknown": 1}), 400)
	h.expect(h.do("GET", "/api/v1/movies/999", nil), 404)
	h.expect(h.do("GET", "/api/v1/movies/abc", nil), 400)
	d := h.expect(h.do("GET", "/api/v1/movies/603", nil), 200)
	if _, ok := d["history"].([]any); !ok {
		t.Fatalf("detail: %v", d)
	}
	h.expect(h.do("POST", "/api/v1/movies/603/search", nil), 202)

	q := h.expect(h.do("GET", "/api/v1/queue", nil), 200)
	tasks := q["tasks"].([]any)
	if len(tasks) != 1 || tasks[0].(map[string]any)["subject"] != "movie:603" || tasks[0].(map[string]any)["eligible"] != true {
		t.Fatalf("queue: %v", q)
	}
	h.expect(h.do("POST", "/api/v1/pauses", map[string]string{"scope": "global", "reason": "system: forged"}), 400)
	h.expect(h.do("POST", "/api/v1/pauses", map[string]string{"scope": "global", "reason": "maintenance"}), 204)
	q = h.expect(h.do("GET", "/api/v1/queue", nil), 200)
	if r := q["tasks"].([]any)[0].(map[string]any)["reason"]; r != "paused: maintenance" {
		t.Fatalf("pause explanation: %v", r)
	}
	o := h.expect(h.do("GET", "/api/v1/overview", nil), 200)
	if o["pauses"].(map[string]any)["global"] != "maintenance" || o["queue"].(map[string]any)["queued"] != 1.0 {
		t.Fatalf("overview: %v", o)
	}
	h.expect(h.do("DELETE", "/api/v1/pauses/global", nil), 204)
	id := int(tasks[0].(map[string]any)["task_id"].(float64))
	h.expect(h.do("POST", fmt.Sprintf("/api/v1/tasks/%d/cancel", id), nil), 204)
	h.expect(h.do("POST", fmt.Sprintf("/api/v1/tasks/%d/cancel", id), nil), 409)
	h.expect(h.do("GET", "/api/v1/tasks?state=bogus", nil), 400)

	h.expect(h.do("PUT", "/api/v1/series/91/monitoring", map[string]any{"mode": "seasons"}), 400)
	sd := h.expect(h.do("PUT", "/api/v1/series/91/monitoring", map[string]any{"mode": "all"}), 200)
	eps := sd["episode_list"].([]any)
	if len(eps) != 1 || eps[0].(map[string]any)["decision"] != "availability_unobserved" {
		t.Fatalf("series detail: %v", sd)
	}
	h.expect(h.do("POST", "/api/v1/series/91/search", nil), 409)
	if err := h.srv.Acquire.ObserveEpisodeAvailability(context.Background(), 501, television.Absent, now); err != nil {
		t.Fatal(err)
	}
	h.expect(h.do("POST", "/api/v1/series/91/search", nil), 202)
	h.expect(h.do("GET", "/api/v1/series/92", nil), 404)

	pol := h.expect(h.do("GET", "/api/v1/scheduler/policy", nil), 200)
	pol["max_concurrent"] = 0
	h.expect(h.do("PUT", "/api/v1/scheduler/policy", pol), 400)
	h.expect(h.do("POST", "/api/v1/backlog/refresh", nil), 200)
	h.expect(h.do("DELETE", "/api/v1/movies/603", nil), 204)
	h.expect(h.do("GET", "/api/v1/movies/603", nil), 404)
	h.expect(h.do("GET", "/api/v1/incidents", nil), 200)
	h.expect(h.do("GET", "/api/v1/nope", nil), 404)
}

func TestIndexerCredentialsAreWriteOnly(t *testing.T) {
	h := newHarness(t)
	h.signIn()
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("apikey") != "super-secret-value-1" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, `<caps><searching><movie-search available="yes" supportedParams="q"/></searching></caps>`)
	}))
	defer fixture.Close()
	body := map[string]any{"key": "alpha", "label": "Alpha", "endpoint": fixture.URL, "daily_request_limit": 20, "credential": "wrong-secret-value"}
	h.expect(h.do("POST", "/api/v1/indexers", map[string]any{"key": "Bad Key", "label": "x", "endpoint": fixture.URL, "daily_request_limit": 1, "credential": "x"}), 400)
	v := h.expect(h.do("POST", "/api/v1/indexers", body), 201)
	if v["has_credential"] != true || v["enabled"] != false {
		t.Fatalf("create: %v", v)
	}
	h.expect(h.do("POST", "/api/v1/indexers", body), 409)
	test := h.expect(h.do("POST", "/api/v1/indexers/alpha/test", nil), 200)
	if test["outcome"] != "authentication" {
		t.Fatalf("diagnose: %v", test)
	}
	h.expect(h.do("DELETE", "/api/v1/indexers/alpha/cooldown", nil), 204)
	h.expect(h.do("PUT", "/api/v1/indexers/alpha/credential", map[string]string{"credential": "super-secret-value-1"}), 204)
	if test = h.expect(h.do("POST", "/api/v1/indexers/alpha/test", nil), 200); test["outcome"] != "ok" {
		t.Fatalf("diagnose after replacement: %v", test)
	}
	h.expect(h.do("POST", "/api/v1/indexers/alpha/enabled", map[string]bool{"enabled": true}), 204)
	update := map[string]any{"label": "Alpha Prime", "endpoint": fixture.URL, "daily_request_limit": 30, "priority": 5, "movie_search": true}
	if v = h.expect(h.do("PUT", "/api/v1/indexers/alpha", update), 200); v["priority"] != 5.0 || v["enabled"] != true {
		t.Fatalf("update: %v", v)
	}
	for _, path := range []string{"/api/v1/indexers", "/api/v1/indexers/alpha/history", "/api/v1/overview"} {
		w := h.do("GET", path, nil)
		if w.Code != 200 || strings.Contains(w.Body.String(), "secret-value") || strings.Contains(w.Body.String(), "indexer-alpha") {
			t.Fatalf("%s leaked a credential or slot: %s", path, w.Body.String())
		}
	}
	h.expect(h.do("DELETE", "/api/v1/indexers/alpha", nil), 204)
	if h.srv.Vault.Has("indexer-alpha") {
		t.Fatal("credential kept after indexer removal")
	}
	h.expect(h.do("POST", "/api/v1/indexers/alpha/test", nil), 404)
}

func TestStaticShellAndSecurityHeaders(t *testing.T) {
	h := newHarness(t)
	w := h.do("GET", "/movies/603", nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Cineforgarr") {
		t.Fatalf("SPA fallback: %d %s", w.Code, w.Body.String())
	}
	for _, header := range []string{"Content-Security-Policy", "X-Content-Type-Options", "Referrer-Policy", "X-Frame-Options"} {
		if w.Header().Get(header) == "" {
			t.Fatalf("missing %s", header)
		}
	}
	if w := h.do("GET", "/assets/app.js", nil); !strings.Contains(w.Header().Get("Cache-Control"), "immutable") {
		t.Fatalf("asset caching: %v", w.Header())
	}
	if w := h.do("POST", "/", nil); w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("static POST: %d", w.Code)
	}
	if w := h.do("GET", "/api/v1/status", nil); w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("API responses must not be cached")
	}
}

func TestBundledPWA(t *testing.T) {
	s := &Server{Web: webui.FS()}
	h := s.static()
	for url, mediaType := range map[string]string{
		"/manifest.webmanifest": "application/manifest+json",
		"/worker.js":            "text/javascript",
		"/offline.html":         "text/html",
	} {
		r := httptest.NewRecorder()
		h.ServeHTTP(r, httptest.NewRequest("GET", url, nil))
		if r.Code != 200 || !strings.HasPrefix(r.Header().Get("Content-Type"), mediaType) || r.Header().Get("Cache-Control") != "no-cache" {
			t.Errorf("%s: HTTP %d, headers %v", url, r.Code, r.Header())
		}
	}
	r := httptest.NewRecorder()
	h.ServeHTTP(r, httptest.NewRequest("GET", "/assets/expired-bundle.js", nil))
	if r.Code != 404 {
		t.Fatalf("missing asset was not rejected: HTTP %d", r.Code)
	}
}

func TestInfrastructureStatusReflectsReadOnlyResourceSnapshot(t *testing.T) {
	h := newHarness(t)
	h.expect(h.do("GET", "/api/v1/infrastructure", nil), 401)
	h.signIn()
	h.srv.Resources = &infrastructure.Monitor{}
	h.srv.Resources.Observe(infrastructure.Sample{Observed: true, StorageUnavailable: true}, now)
	w := h.expect(h.do("GET", "/api/v1/infrastructure", nil), 200)
	if !strings.Contains(fmt.Sprint(w["resources"]), "storage_unavailable") || h.srv.conditions().Pressure != scheduler.PressureCritical {
		t.Fatalf("unavailable storage not reflected in conditions: %v", w)
	}
	idx := w["integrations"].([]any)
	classifications := map[string]string{}
	for _, row := range idx {
		fields := row.(map[string]any)
		classifications[fields["name"].(string)] = fields["status"].(string)
	}
	for name, want := range map[string]string{"InfiniDysk": "fixture_only", "Silo": "fixture_only", "Native Newznab": "fixture_only",
		"Physical storage": "planned", "Hybrid storage": "planned", "SABnzbd": "planned", "Local discovery lists": "supported"} {
		if got := classifications[name]; got != want {
			t.Errorf("%s: capability %q, want %q", name, got, want)
		}
	}
	h.expect(h.do("POST", "/api/v1/infrastructure", nil), 405)
}

func TestLibraryDoctorAPIIsReadOnly(t *testing.T) {
	h := newHarness(t)
	h.expect(h.do("GET", "/api/v1/doctor", nil), 401)
	h.signIn()
	w := h.expect(h.do("GET", "/api/v1/doctor", nil), 200)
	if found, ok := w["findings"].([]any); !ok || len(found) != 0 {
		t.Fatalf("a new catalog with unobserved media is not an incident: %v", w)
	}
	h.expect(h.do("POST", "/api/v1/doctor", nil), 405)

	// Publication health needs a publication journal; it is read-only.
	h.expect(h.do("GET", "/api/v1/doctor/publications", nil), 409)
	flow, err := operatorflow.Open(context.Background(), t.TempDir(), h.srv.Acquire, indexers.Fixtures{}, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(flow.Close)
	h.srv.ReleaseFlow = flow
	w = h.expect(h.do("GET", "/api/v1/doctor/publications", nil), 200)
	if found, ok := w["findings"].([]any); !ok || len(found) != 0 || w["published"] != float64(0) || w["systemic"] != nil {
		t.Fatalf("empty journal report: %v", w)
	}
	h.expect(h.do("POST", "/api/v1/doctor/publications", nil), 405)
}

func TestOperatorLivenessAndPrivateConfigAllowlist(t *testing.T) {
	h := newHarness(t)
	health := h.expect(h.do("GET", "/healthz", nil), 200)
	if len(health) != 1 || health["status"] != "ok" {
		t.Fatalf("health leaks runtime details: %v", health)
	}
	h.expect(h.do("GET", "/api/v1/config/export", nil), 401)
	h.expect(h.do("GET", "/api/v1/notifications", nil), 401)
	h.signIn()
	h.expect(h.do("POST", "/api/v1/indexers", map[string]any{
		"key": "exportfixture", "label": "Identifier not exportable", "endpoint": "http://127.0.0.1:5151",
		"credential": "fixture-not-for-export", "movie_search": true, "daily_request_limit": 20,
	}), 201)
	w := h.do("GET", "/api/v1/config/export", nil)
	if w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("private attachment headers: %v", w.Header())
	}
	cfg := h.expect(w, 200)
	allowed := []string{"schema", "mode", "quality_profiles", "scheduler", "discovery_goals"}
	if len(cfg) != len(allowed) {
		t.Fatalf("config export did not match allow-list: %v", cfg)
	}
	for _, field := range allowed {
		if _, ok := cfg[field]; !ok {
			t.Fatalf("config export missing %s", field)
		}
	}
	for _, value := range []string{"5151", "fixture-not-for-export", "exportfixture", "Identifier not exportable", "Fixture Matrix"} {
		if strings.Contains(w.Body.String(), value) {
			t.Fatalf("export contained excluded test data %q", value)
		}
	}
	if err := h.srv.Acquire.GenerateRoyalDecrees(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	var notices []acquire.Notice
	if err := json.Unmarshal(h.expectRaw(h.do("GET", "/api/v1/notifications", nil), 200), &notices); err != nil || len(notices) != 3 {
		t.Fatalf("inbox: %+v %v", notices, err)
	}
	path := "/api/v1/notifications/" + notices[0].ID + "/read"
	h.expect(h.do("PUT", path, nil, func(r *http.Request) { r.Header.Del(csrfHeader) }), 403)
	h.expect(h.do("PUT", path, nil), 204)
	h.expect(h.do("PUT", "/api/v1/notifications/unknown/read", nil), 404)
}

func TestDiscoveryRoutes(t *testing.T) {
	h := newHarness(t)
	h.signIn()
	doc := "media,tmdb_id,title,year\nmovie,700,Discovered One,2025\nmovie,603,Fixture Matrix,1999\nmovie,701,Discovered Two,2025\n"
	h.expect(h.do("PUT", "/api/v1/discovery/lists/picks", map[string]string{"document": "movie,abc,Broken"}), 400)
	if v := h.expect(h.do("PUT", "/api/v1/discovery/lists/picks", map[string]string{"document": doc}), 200); v["items"] != 3.0 {
		t.Fatalf("list import: %v", v)
	}
	rule := map[string]any{"key": "picks", "label": "My picks", "media": "movie", "enabled": true, "priority": 10,
		"sources": []string{"list:picks"}, "max_per_day": 1, "max_per_week": 5, "profile": "hd", "root": "films"}
	h.expect(h.do("PUT", "/api/v1/discovery/rules/other", rule), 400)
	bad := map[string]any{}
	for k, v := range rule {
		bad[k] = v
	}
	bad["profile"] = "nope"
	h.expect(h.do("PUT", "/api/v1/discovery/rules/picks", bad), 400)
	h.expect(h.do("PUT", "/api/v1/discovery/rules/picks", rule), 200)

	var preview discovery.Report
	w := h.do("POST", "/api/v1/discovery/preview", nil)
	_ = json.Unmarshal(w.Body.Bytes(), &preview)
	if w.Code != 200 || preview.Counts[discovery.WouldAdmit] != 1 || preview.Counts[discovery.AlreadyPresent] != 1 || preview.Counts[discovery.Deferred] != 1 {
		t.Fatalf("preview: %s", w.Body.String())
	}
	if w := h.do("GET", "/api/v1/discovery/last", nil); w.Code != 204 {
		t.Fatalf("preview recorded a run: %d", w.Code)
	}
	h.expect(h.do("POST", "/api/v1/discovery/exclusions", map[string]any{"media": "movie", "tmdb_id": 700, "reason": "seen it"}), 204)
	var run discovery.Report
	w = h.do("POST", "/api/v1/discovery/run", nil)
	if err := json.Unmarshal(w.Body.Bytes(), &run); err != nil || w.Code != 200 || run.Counts[discovery.WouldAdmit] != 1 || run.Counts[discovery.Admitted] != 0 {
		t.Fatalf("shadow run: %s (%v)", w.Body.String(), err)
	}
	h.expect(h.do("GET", "/api/v1/movies/701", nil), 404)
	h.expect(h.do("PUT", "/api/v1/autopilot/mode", map[string]string{"mode": "off"}), 204)
	run = discovery.Report{}
	w = h.do("POST", "/api/v1/discovery/run", nil)
	_ = json.Unmarshal(w.Body.Bytes(), &run)
	if run.Counts[discovery.Admitted] != 1 || run.Counts[discovery.Excluded] != 1 {
		t.Fatalf("run: %s", w.Body.String())
	}
	var movies []acquire.MovieSummary
	_ = json.Unmarshal(h.do("GET", "/api/v1/movies", nil).Body.Bytes(), &movies)
	if len(movies) != 2 || movies[1].TMDBID != 701 || movies[1].Status != "wanted" {
		t.Fatalf("admitted movie not in library: %+v", movies)
	}
	h.expect(h.do("GET", "/api/v1/discovery/last", nil), 200)
	h.expect(h.do("DELETE", "/api/v1/discovery/exclusions/movie/700", nil), 204)
	h.expect(h.do("PUT", "/api/v1/discovery/goals", map[string]int{"max_movies": -1}), 400)
	h.expect(h.do("PUT", "/api/v1/discovery/goals", map[string]int{"max_movies": 10, "max_admissions_per_day": 5}), 200)
}

func TestAutopilotRoutes(t *testing.T) {
	h := newHarness(t)
	h.expect(h.do("GET", "/api/v1/autopilot", nil), 401)
	h.signIn()
	st := h.expect(h.do("GET", "/api/v1/autopilot", nil), 200)
	if st["mode"] != "shadow" || st["explanation"] == "" {
		t.Fatalf("status %v", st)
	}
	if p := st["progress"].(map[string]any); p["movies"] != 1.0 || p["wanted_movies"] != 1.0 {
		t.Fatalf("progress %v", p)
	}
	// A shadow pass explains and queues nothing.
	h.expect(h.do("POST", "/api/v1/autopilot/run", nil), 200)
	backlogTasks := func() int {
		var tasks []scheduler.Task
		if err := json.Unmarshal(h.expectRaw(h.do("GET", "/api/v1/tasks", nil), 200), &tasks); err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, task := range tasks {
			if task.Origin == "backlog" {
				n++
			}
		}
		return n
	}
	if n := backlogTasks(); n != 0 {
		t.Fatalf("shadow queued %d backlog tasks", n)
	}
	h.expect(h.do("PUT", "/api/v1/autopilot/mode", map[string]string{"mode": "warp"}), 400)
	// Acting modes need confirmation and supported storage, checked by the server.
	h.expect(h.do("PUT", "/api/v1/autopilot/mode", map[string]any{"mode": "assisted"}), 400)
	h.expect(h.do("PUT", "/api/v1/autopilot/mode", map[string]any{"mode": "assisted", "confirm": true}), 409)
	var checks []ModeCheck
	if err := json.Unmarshal(h.expectRaw(h.do("GET", "/api/v1/autopilot/mode/check", nil), 200), &checks); err != nil || len(checks) != 4 ||
		!checks[0].Allowed || checks[2].Allowed || len(checks[2].Blockers) != 1 {
		t.Fatalf("mode checks %+v %v", checks, err)
	}
	h.srv.FixtureIndex = http.NotFoundHandler()
	h.expect(h.do("PUT", "/api/v1/autopilot/mode", map[string]any{"mode": "assisted", "confirm": true}), 204)
	h.expect(h.do("POST", "/api/v1/autopilot/run", nil), 200)
	if n := backlogTasks(); n != 1 {
		t.Fatalf("assisted queued %d backlog tasks, want 1", n)
	}

	// Discovery in assisted mode proposes; the operator approves or rejects.
	doc := "media,tmdb_id,title,year\nmovie,700,Discovered One,2025\nmovie,701,Discovered Two,2025\n"
	h.expect(h.do("PUT", "/api/v1/discovery/lists/picks", map[string]string{"document": doc}), 200)
	h.expect(h.do("PUT", "/api/v1/discovery/rules/picks", map[string]any{"key": "picks", "label": "Picks", "media": "movie", "enabled": true,
		"priority": 1, "max_per_day": 5, "max_per_week": 5, "profile": "hd", "root": "films"}), 200)
	sources, _, _ := h.srv.Discovery.Lists(context.Background())
	e := &discovery.Engine{Store: h.srv.Discovery, Sources: sources, Library: h.srv.Acquire,
		Admitter: discovery.LibraryAdmitter{Store: h.srv.Acquire}, RequireApproval: true}
	if _, err := e.Run(context.Background(), false, now); err != nil {
		t.Fatal(err)
	}
	var props []discovery.Proposal
	_ = json.Unmarshal(h.do("GET", "/api/v1/autopilot/proposals", nil).Body.Bytes(), &props)
	if len(props) != 2 {
		t.Fatalf("proposals %+v", props)
	}
	h.expect(h.do("POST", "/api/v1/autopilot/proposals/movie/999/approve", nil), 404)
	h.expect(h.do("POST", "/api/v1/autopilot/proposals/movie/700/approve", nil), 204)
	h.expect(h.do("POST", "/api/v1/autopilot/proposals/movie/701/reject", nil), 204)
	_ = json.Unmarshal(h.do("GET", "/api/v1/autopilot/proposals", nil).Body.Bytes(), &props)
	if len(props) != 1 || !props[0].Approved {
		t.Fatalf("after review %+v", props)
	}

	var presets []autopilot.PresetView
	_ = json.Unmarshal(h.do("GET", "/api/v1/autopilot/presets", nil).Body.Bytes(), &presets)
	if len(presets) != 3 || len(presets[1].Changes) == 0 {
		t.Fatalf("presets %+v", presets)
	}
	h.expect(h.do("POST", "/api/v1/autopilot/presets/turbo", nil), 404)
	h.do("POST", "/api/v1/autopilot/presets/balanced", nil)
	if w := h.do("POST", "/api/v1/autopilot/presets/balanced", nil); w.Code != 200 || strings.TrimSpace(w.Body.String()) != "[]" {
		t.Fatalf("re-apply: %d %s", w.Code, w.Body.String())
	}
	var journal []autopilot.Tick
	_ = json.Unmarshal(h.do("GET", "/api/v1/autopilot/journal", nil).Body.Bytes(), &journal)
	if len(journal) < 3 {
		t.Fatalf("journal %+v", journal)
	}
	h.srv.Automation = false
	h.expect(h.do("POST", "/api/v1/autopilot/run", nil), 409)
}

func TestInsightsAndMigrationRoutes(t *testing.T) {
	h := newHarness(t)
	h.signIn()
	rep := h.expect(h.do("GET", "/api/v1/insights", nil), 200)
	if rep["movies"] != 1.0 || rep["series"] != 1.0 {
		t.Fatalf("insights %v", rep)
	}
	export := json.RawMessage(`[{"title":"Imported","year":2020,"tmdbId":4242,"monitored":true,"qualityProfileId":3,"rootFolderPath":"/m"},
		{"title":"Fixture Matrix","year":1999,"tmdbId":603,"qualityProfileId":3,"rootFolderPath":"/m"}]`)
	req := map[string]any{"kind": "radarr", "export": export, "mapping": map[string]any{"profiles": map[string]string{"3": "hd"}, "roots": map[string]string{"/m": "films"}}}
	var plan struct {
		Counts       map[string]int `json:"counts"`
		ReviewDigest string         `json:"review_digest"`
	}
	if err := json.Unmarshal(h.expectRaw(h.do("POST", "/api/v1/migration/plan", req), 200), &plan); err != nil {
		t.Fatal(err)
	}
	if plan.Counts["would_add"] != 1 || plan.Counts["already_present"] != 1 {
		t.Fatalf("plan %+v", plan)
	}
	h.expect(h.do("GET", "/api/v1/movies/4242", nil), 404)
	h.expect(h.do("POST", "/api/v1/migration/apply", req), 400)
	h.expect(h.do("GET", "/api/v1/movies/4242", nil), 404)
	req["confirm"] = true
	h.expect(h.do("POST", "/api/v1/migration/apply", req), 409)
	req["review_digest"] = plan.ReviewDigest
	req["mapping"] = map[string]any{"profiles": map[string]string{"3": "hd"}, "roots": map[string]string{"/m": "changed"}}
	h.expect(h.do("POST", "/api/v1/migration/apply", req), 409)
	h.expect(h.do("GET", "/api/v1/movies/4242", nil), 404)
	req["mapping"] = map[string]any{"profiles": map[string]string{"3": "hd"}, "roots": map[string]string{"/m": "films"}}
	if err := json.Unmarshal(h.expectRaw(h.do("POST", "/api/v1/migration/apply", req), 200), &plan); err != nil || plan.Counts["added"] != 1 {
		t.Fatalf("apply %+v %v", plan, err)
	}
	if movie := h.expect(h.do("GET", "/api/v1/movies/4242", nil), 200); movie["monitored"] != false {
		t.Fatalf("imported movie must not be monitored: %v", movie)
	}
	h.expect(h.do("POST", "/api/v1/migration/apply", req), 409)
	h.expect(h.do("POST", "/api/v1/migration/plan", map[string]any{"kind": "radarr", "export": json.RawMessage(`{"x":1}`)}), 400)
	h.expect(h.do("POST", "/api/v1/migration/plan", map[string]any{"kind": "kodi", "export": json.RawMessage(`[]`)}), 400)
}

func TestKingdomReviewAndExplicitActivation(t *testing.T) {
	h := newHarness(t)
	h.srv.Automation = false
	h.expect(h.do("GET", "/api/v1/onboarding", nil), 401)
	h.signIn()
	base := "/api/v1/onboarding"
	initial := h.expect(h.do("GET", base, nil), 200)
	if initial["review"] != nil || initial["mode"] != "shadow" {
		t.Fatalf("unexpected initial setup: %v", initial)
	}
	plan := autopilot.KingdomPlan{Mode: "autopilot", Storage: "virtual", Library: "migrate", Discovery: "later"}
	body := map[string]any{"plan": plan}
	h.expect(h.do("PUT", base+"/review", body), 400)
	body["confirm"] = true
	h.expect(h.do("PUT", base+"/review", body, func(r *http.Request) { r.Header.Del(csrfHeader) }), 403)
	h.expect(h.do("PUT", base+"/review", map[string]any{"plan": autopilot.KingdomPlan{}, "confirm": true}), 400)
	status := h.expect(h.do("PUT", base+"/review", body), 200)
	if status["mode"] != "shadow" || status["automation"] != false {
		t.Fatalf("review changed the runtime: %v", status)
	}
	revision := status["review"].(map[string]any)["revision"].(string)
	activation := map[string]any{"revision": revision, "expected_mode": "shadow", "confirm": false}
	h.expect(h.do("POST", base+"/activate", activation), 400)
	activation["confirm"], activation["revision"] = true, "stale"
	h.expect(h.do("POST", base+"/activate", activation), 409)
	activation["revision"] = revision
	h.expect(h.do("POST", base+"/activate", activation), 409)
	h.srv.Automation = true // Fixture only: models the separately configured process opt-in.
	h.expect(h.do("POST", base+"/activate", activation), 409)
	status = h.expect(h.do("PUT", base+"/review", body), 200)
	activation["revision"] = status["review"].(map[string]any)["revision"]
	h.expect(h.do("POST", base+"/activate", activation), 409) // No virtual runtime.
	h.srv.FixtureIndex = http.NotFoundHandler()
	status = h.expect(h.do("PUT", base+"/review", body), 200)
	activation["revision"] = status["review"].(map[string]any)["revision"]
	h.expect(h.do("POST", base+"/activate", activation), 409) // No tested, enabled indexer.
	h.expect(h.do("POST", "/api/v1/indexers", map[string]any{
		"key": "fixture", "label": "Synthetic Newznab", "endpoint": "http://127.0.0.1:9099/fixtures/newznab",
		"credential": "synthetic-only", "daily_request_limit": 10, "movie_search": true,
	}), 201)
	if err := h.srv.Acquire.RecordIndexerCapabilities(context.Background(), "fixture", acquire.IndexerCapabilities{MovieSearch: true}, now); err != nil {
		t.Fatal(err)
	}
	h.expect(h.do("POST", "/api/v1/indexers/fixture/enabled", map[string]bool{"enabled": true}), 204)
	status = h.expect(h.do("PUT", base+"/review", body), 200)
	activation["revision"] = status["review"].(map[string]any)["revision"]
	if err := h.srv.Acquire.SaveProfile(context.Background(), release.Profile{Key: "fresh-hd", Label: "New Profile",
		Selection: release.Preferences{QualityFallback: []string{"1080p"}}}); err != nil {
		t.Fatal(err)
	}
	h.expect(h.do("POST", base+"/activate", activation), 409)
	status = h.expect(h.do("PUT", base+"/review", body), 200)
	activation["revision"] = status["review"].(map[string]any)["revision"]
	status = h.expect(h.do("POST", base+"/activate", activation), 200)
	if status["mode"] != "autonomous" {
		t.Fatalf("explicit activation did not select Autopilot: %v", status)
	}
	h.expect(h.do("POST", base+"/activate", activation), 409)
	if tasks, err := h.srv.Scheduler.Tasks(context.Background(), []scheduler.State{scheduler.Queued}, 10); err != nil || len(tasks) != 0 {
		t.Fatalf("mode change unexpectedly enqueued work: %v %v", tasks, err)
	}
}
