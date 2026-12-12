package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/infrastructure"
	"github.com/cineforgarr/cineforgarr/next/internal/operatorflow"
)

func TestOperatorFixtureMovieAndTelevisionLifecycle(t *testing.T) {
	testOperatorFixtureLifecycle(t, false, false, false)
}

func TestOperatorFixtureConcurrentVirtualRootsAcrossRestart(t *testing.T) {
	testOperatorFixtureLifecycle(t, true, false, false)
}

func TestOperatorScheduledMovieAndEpisodeUpgradeAcrossSwapInterruption(t *testing.T) {
	testOperatorFixtureLifecycle(t, false, true, false)
}

func TestOperatorScheduledUpgradePreservesEpisodeWhenQualityIsMislabelled(t *testing.T) {
	testOperatorFixtureLifecycle(t, false, true, true)
}

func TestOperatorScheduledSharedPackUpgradeAcrossSwapInterruption(t *testing.T) {
	testOperatorFixtureLifecycle(t, false, true, false, true)
}

func testOperatorFixtureLifecycle(t *testing.T, multi, upgrade, rejectEpisode bool, packMode ...bool) {
	path := t.TempDir()
	pack := len(packMode) > 0 && packMode[0]
	cfg := operatorConfig{DataDir: path, Interval: 110 * time.Millisecond, Automation: true,
		FixtureAcquisition: true, FixtureLoseResponse: true}
	tVBase := "acquisition-fixture"
	if multi {
		cfg.FixtureRoots = []string{"films", "shows"}
		tVBase = "acquisition-fixture-shows"
	}
	var upgrading, stoppedAtSwap atomic.Bool
	swapHit, resumeSwap := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	releaseSwap := func() { releaseOnce.Do(func() { close(resumeSwap) }) }
	defer releaseSwap()
	wait := func(label string, pred func() bool) {
		t.Helper()
		tick := time.NewTicker(15 * time.Millisecond)
		defer tick.Stop()
		timeout := time.NewTimer(12 * time.Second)
		defer timeout.Stop()
		for !pred() {
			select {
			case <-tick.C:
			case <-timeout.C:
				t.Fatalf("timed out waiting for %s", label)
			}
		}
	}
	if upgrade {
		cfg.FixtureLoseResponse = false
		cfg.fixtureQuality = func(_ context.Context, asset string) (string, error) {
			if upgrading.Load() && !(rejectEpisode && strings.HasPrefix(asset, "t-")) {
				return "1080p", nil
			}
			return "720p", nil
		}
		cfg.stageHook = func(stage string) {
			if ((!pack && stage == "after_movie_upgrade_swap") || (pack && stage == "after_tv_upgrade_swap")) && stoppedAtSwap.CompareAndSwap(false, true) {
				close(swapHit)
				<-resumeSwap
			}
		}
	}
	cfg.resourceSample = func(context.Context, *acquire.Store, string) infrastructure.Sample {
		free := uint64(40)
		return infrastructure.Sample{Observed: true, DataDiskFreeGiB: &free}
	}
	addr := "127.0.0.1:0"
	stop := func() {}
	t.Cleanup(func() { stop() })
	var token, base, csrf string
	var operatorContext context.Context
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, Timeout: 3 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	call := func(method, route string, in any, status int, out any) {
		t.Helper()
		var body io.Reader
		if in != nil {
			data, err := json.Marshal(in)
			if err != nil {
				t.Fatal(err)
			}
			body = bytes.NewReader(data)
		}
		req, err := http.NewRequest(method, base+"/api/v1"+route, body)
		if err != nil {
			t.Fatal(err)
		}
		if in != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if csrf != "" {
			req.Header.Set("X-CSRF-Token", csrf)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		payload, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		if err != nil || resp.StatusCode != status {
			t.Fatalf("%s %s: HTTP %d want %d; %s (%v)", method, route, resp.StatusCode, status, payload, err)
		}
		if out != nil {
			if err := json.Unmarshal(payload, out); err != nil {
				t.Fatal(err)
			}
		}
	}
	start := func(first bool) {
		t.Helper()
		socket, err := net.Listen("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		addr, base = socket.Addr().String(), "http://"+socket.Addr().String()
		ctx, cancel := context.WithCancel(context.Background())
		operatorContext = ctx
		done := make(chan error, 1)
		secret := make(chan string, 1)
		go func() { done <- runOperatorOn(ctx, cfg, socket, func(s string) { secret <- s }) }()
		stop = func() {
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("operator stopped: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Error("operator did not shut down")
			}
			stop = func() {}
		}
		if first {
			select {
			case token = <-secret:
			case <-time.After(5 * time.Second):
				t.Fatal("operator setup not available")
			}
		}
	}
	password := map[string]string{"username": "warden", "password": "fixture-test-strong-password"}
	login := func() {
		t.Helper()
		var session struct{ CSRF string }
		call("POST", "/session", password, http.StatusOK, &session)
		csrf = session.CSRF
		if csrf == "" {
			t.Fatal("empty CSRF")
		}
	}
	start(true)
	call("GET", "/acquisitions", nil, http.StatusUnauthorized, nil)
	call("POST", "/setup", map[string]string{"token": token, "username": password["username"], "password": password["password"]}, http.StatusCreated, nil)
	login()
	call("POST", "/indexers", map[string]any{"key": "forge-fixture", "label": "Synthetic indexer",
		"endpoint": base + "/fixtures/newznab", "credential": operatorflow.FixtureIndexKey, "daily_request_limit": 100,
		"movie_search": true, "tv_search": true}, http.StatusCreated, nil)
	var probe map[string]any
	call("POST", "/indexers/forge-fixture/test", nil, http.StatusOK, &probe)
	if probe["outcome"] != "ok" {
		t.Fatalf("fixture capability probe: %v", probe)
	}
	call("POST", "/indexers/forge-fixture/enabled", map[string]bool{"enabled": true}, http.StatusNoContent, nil)
	var kingdom struct {
		Mode   string
		Review struct{ Revision string }
	}
	call("PUT", "/onboarding/review", map[string]any{"confirm": true, "plan": map[string]string{
		"mode": "autopilot", "storage": "hybrid", "library": "fresh", "discovery": "lists"}}, http.StatusBadRequest, nil)
	call("PUT", "/onboarding/review", map[string]any{"confirm": true, "plan": map[string]string{
		"mode": "autopilot", "storage": "hybrid", "movies_storage": "virtual", "television_storage": "physical",
		"library": "fresh", "discovery": "lists"}}, http.StatusOK, &kingdom)
	call("POST", "/onboarding/activate", map[string]any{"revision": kingdom.Review.Revision, "expected_mode": "shadow", "confirm": true}, http.StatusConflict, nil)
	call("GET", "/onboarding", nil, http.StatusOK, &kingdom)
	if kingdom.Mode != "shadow" {
		t.Fatalf("unsupported hybrid storage changed mode: %s", kingdom.Mode)
	}
	call("PUT", "/onboarding/review", map[string]any{"confirm": true, "plan": map[string]string{
		"mode": "manual", "storage": "virtual", "library": "fresh", "discovery": "lists"}}, http.StatusOK, &kingdom)
	reviewRevision := kingdom.Review.Revision
	if reviewRevision == "" || kingdom.Mode != "shadow" {
		t.Fatalf("setup review activated unexpectedly: %+v", kingdom)
	}
	call("POST", "/onboarding/activate", map[string]any{"revision": reviewRevision, "expected_mode": "shadow", "confirm": true}, http.StatusOK, &kingdom)
	if kingdom.Mode != "off" {
		t.Fatalf("manual activation did not settle: %+v", kingdom)
	}
	if upgrade {
		call("PUT", "/profiles/fixture-hd", map[string]any{"key": "fixture-hd", "label": "720p fixture", "selection": map[string]any{"quality_fallback": []string{"720p"}}}, http.StatusOK, nil)
		call("POST", "/movies", map[string]any{"id": 900001, "profile": "fixture-hd", "monitored": true}, http.StatusCreated, nil)
		episodes := []int64{9000081}
		if pack {
			episodes = append(episodes, 9000082)
		}
		call("POST", "/series", map[string]any{"id": 900008, "profile": "fixture-hd", "monitoring": map[string]any{"mode": "episodes", "episode_ids": episodes}}, http.StatusCreated, nil)
		call("POST", "/movies/900001/search", nil, http.StatusAccepted, nil)
		call("POST", "/series/900008/search", nil, http.StatusAccepted, nil)
		read := func() (acquire.MovieSummary, acquire.EpisodeView, int) {
			var m acquire.MovieSummary
			var e acquire.SeriesDetail
			var jobs []acquire.OperatorAcquisition
			call("GET", "/movies/900001", nil, http.StatusOK, &m)
			call("GET", "/series/900008", nil, http.StatusOK, &e)
			if pack && e.Episodes[0].Asset != e.Episodes[1].Asset {
				t.Fatalf("shared episodes split: %+v", e.Episodes)
			}
			if e.Episodes[2].Asset != "" {
				t.Fatal("unmonitored episode acquired")
			}
			call("GET", "/acquisitions", nil, http.StatusOK, &jobs)
			n := 0
			for _, job := range jobs {
				if job.State == "indexed" {
					n++
				}
			}
			return m, e.Episodes[0], n
		}
		wait("both initial titles indexed at verified 720p", func() bool {
			m, e, n := read()
			return n == 2 && m.Quality == "720p" && m.QualityProof == "verified" && e.Quality == "720p" && e.QualityProof == "verified"
		})
		oldMovie, oldEpisode, _ := read()
		upgrading.Store(true)
		call("PUT", "/profiles/fixture-hd", map[string]any{"key": "fixture-hd", "label": "1080p cutoff", "allow_upgrades": true, "upgrade_cutoff": "1080p",
			"selection": map[string]any{"quality_fallback": []string{"1080p", "720p"}, "required_terms": []string{"WEB-DL"}}}, http.StatusOK, nil)
		call("PUT", "/autopilot/mode", map[string]any{"mode": "autonomous", "confirm": true}, http.StatusNoContent, nil)
		select {
		case <-swapHit:
		case <-time.After(12 * time.Second):
			releaseSwap()
			t.Fatal("scheduled upgrade did not reach swap")
		}
		// Cancel the operator after filesystem swap while its SQLite
		// active association still points at the original generation.
		stopAtSwap := stop
		stopped := make(chan struct{})
		go func() { stopAtSwap(); close(stopped) }()
		// The operator listener remains alive until its worker drains.
		// Wait for context cancellation explicitly before releasing the hook.
		<-operatorContext.Done()
		releaseSwap()
		<-stopped
		start(false)
		csrf = ""
		login()
		wait("verified 1080p replacements after restart", func() bool {
			m, e, n := read()
			if rejectEpisode {
				var rows []acquire.OperatorAcquisition
				call("GET", "/acquisitions", nil, http.StatusOK, &rows)
				var refused bool
				for _, row := range rows {
					refused = refused || row.Media == "series" && row.State == "failed" && row.Failure == "upgrade:replacement_verification_failed"
				}
				return refused && n == 3 && m.Asset != oldMovie.Asset && m.Quality == "1080p" && e.Asset == oldEpisode.Asset && e.Quality == "720p"
			}
			return n == 4 && m.Asset != oldMovie.Asset && e.Asset != oldEpisode.Asset && m.Quality == "1080p" && e.Quality == "1080p"
		})
		stop()
		// Same-path replacements update the existing catalog entries,
		// rather than creating second published copies.
		checkFixtureCounts(t, path, map[string][2]int{"acquisition-fixture": {4, 2}})
		return
	}
	if multi {
		for root, media := range map[string]string{"films": "movie", "shows": "series"} {
			call("PUT", "/storage/destinations/"+root, map[string]any{"key": root, "label": root, "kind": "virtual",
				"root": root, "media": []string{media}, "default_for": []string{media}}, http.StatusOK, nil)
		}
		call("POST", "/series", map[string]any{"id": 900002, "profile": "fixture-hd", "monitoring": map[string]string{"mode": "all"}}, http.StatusCreated, nil)
		call("POST", "/series/900002/search", nil, http.StatusAccepted, nil)
	}
	call("POST", "/movies", map[string]any{"id": 900001, "profile": "fixture-hd", "monitored": true}, http.StatusCreated, nil)
	var first, duplicate map[string]any
	call("POST", "/movies/900001/search", nil, http.StatusAccepted, &first)
	call("POST", "/movies/900001/search", nil, http.StatusAccepted, &duplicate)
	if first["task"] != duplicate["task"] {
		t.Fatalf("duplicate scheduled distinct work: %v %v", first, duplicate)
	}
	movie := func() acquire.MovieSummary {
		var out acquire.MovieSummary
		call("GET", "/movies/900001", nil, http.StatusOK, &out)
		return out
	}
	wait("lost SAB response in movie ledger", func() bool { return movie().JobState == "submission_uncertain" })
	stop()
	start(false)
	csrf = ""
	login()
	call("GET", "/onboarding", nil, http.StatusOK, &kingdom)
	if kingdom.Review.Revision != reviewRevision || kingdom.Mode != "off" {
		t.Fatalf("setup review did not survive restart: %+v", kingdom)
	}
	wait("movie indexed after restart", func() bool { return movie().JobState == "indexed" })
	if m := movie(); m.Asset == "" || m.Availability != "available" {
		t.Fatalf("movie library projection: %+v", m)
	}
	if multi {
		if m := movie(); m.Root != "films" {
			t.Fatalf("movie default chose %q", m.Root)
		}
		call("PATCH", "/movies/900001", map[string]string{"root": "fixture"}, http.StatusConflict, nil)
	}
	assertSeries := func(id int64, expectedBatches, expectedMissing int, manual bool) {
		t.Helper()
		if manual {
			call("POST", "/series", map[string]any{"id": id, "profile": "fixture-hd", "monitoring": map[string]any{"mode": "all"}}, http.StatusCreated, nil)
			call("POST", fmt.Sprintf("/series/%d/search", id), nil, http.StatusAccepted, nil)
		}
		wait(fmt.Sprintf("series %d batches indexed", id), func() bool {
			var out []acquire.OperatorAcquisition
			call("GET", "/acquisitions", nil, http.StatusOK, &out)
			count, covered, missing := 0, 0, 0
			for _, row := range out {
				if row.Media == "series" && row.Subject == id && row.State == "indexed" {
					count++
					covered += row.Covered
					missing += row.Missing
				}
			}
			return count == expectedBatches && covered == 3 && missing == expectedMissing
		})
		var out acquire.SeriesDetail
		call("GET", fmt.Sprintf("/series/%d", id), nil, http.StatusOK, &out)
		if len(out.Episodes) != 3 || out.AiredAvailable != 3 ||
			out.Episodes[0].Asset == "" || out.Episodes[0].Asset != out.Episodes[1].Asset || out.Episodes[2].Asset == out.Episodes[1].Asset {
			t.Fatalf("series associations: %+v", out)
		}
	}
	assertSeries(900002, 1, 0, !multi)
	if multi {
		source := filepath.Join(path, "acquisition-fixture-films", "materialized")
		stillOwned := source + "-fixture-outage"
		if err := os.Rename(source, stillOwned); err != nil {
			t.Fatal(err)
		}
		wait("isolated root outage", func() bool { return movie().Availability == "storage_unavailable" })
		var ds []struct {
			Root      string
			Available bool
		}
		call("GET", "/storage/destinations", nil, http.StatusOK, &ds)
		states := map[string]bool{}
		for _, d := range ds {
			states[d.Root] = d.Available
		}
		if states["films"] || !states["shows"] || !states["fixture"] {
			t.Fatalf("outage crossed roots: %+v", ds)
		}
		call("POST", "/movies", map[string]any{"id": 900007, "profile": "fixture-hd"}, http.StatusConflict, nil)
		call("GET", "/movies/900007", nil, http.StatusNotFound, nil)
		if err := os.Rename(stillOwned, source); err != nil {
			t.Fatal(err)
		}
		wait("same root recovered without reassignment", func() bool { return movie().Availability == "available" })
	}
	call("PUT", "/discovery/lists/synthetic", map[string]string{"document": "media,tmdb_id,title,year\nseries,900003,Fixture Citadel Series,2024\n"}, http.StatusOK, nil)
	call("PUT", "/discovery/rules/synthetic", map[string]any{"key": "synthetic", "label": "Synthetic series", "media": "series", "enabled": true,
		"priority": 10, "sources": []string{"list:synthetic"}, "max_per_day": 1, "max_per_week": 5,
		"profile": "fixture-hd", "root": "fixture", "series_monitor": "all"}, http.StatusOK, nil)
	call("PUT", "/autopilot/mode", map[string]string{"mode": "shadow"}, http.StatusNoContent, nil)
	call("POST", "/discovery/run", nil, http.StatusOK, nil)
	call("GET", "/series/900003", nil, http.StatusNotFound, nil)
	call("PUT", "/autopilot/mode", map[string]any{"mode": "autonomous", "confirm": true}, http.StatusNoContent, nil)
	assertSeries(900003, 2, 1, false)
	call("PUT", "/autopilot/mode", map[string]string{"mode": "off"}, http.StatusNoContent, nil)
	add := map[string]any{"id": 900004, "profile": "fixture-hd", "monitored": false}
	if multi {
		add["destination"] = "library"
	}
	call("POST", "/movies", add, http.StatusCreated, nil)
	var offers operatorflow.Offers
	call("GET", "/movies/900004/releases", nil, http.StatusOK, &offers)
	if len(offers.Ranked) != 1 || len(offers.Rejected) != 1 || offers.Ranked[0].Indexer != "forge-fixture" ||
		offers.Rejected[0].Reason != "resolution_not_allowed" {
		t.Fatalf("interactive ranking and policy rejection: %+v", offers)
	}
	pick := offers.Ranked[0].ID
	call("POST", "/movies/900004/releases/select", map[string]any{"candidate_id": pick}, http.StatusBadRequest, nil)
	call("POST", "/movies/900004/releases/select", map[string]any{"candidate_id": offers.Rejected[0].ID, "confirm": true}, http.StatusConflict, nil)
	call("POST", "/movies/900004/releases/select", map[string]any{"candidate_id": pick, "confirm": true}, http.StatusAccepted, nil)
	wait("explicit selection of an unmonitored movie indexed", func() bool {
		var out acquire.MovieSummary
		call("GET", "/movies/900004", nil, http.StatusOK, &out)
		if out.Monitored {
			t.Fatal("manual selection enabled monitoring")
		}
		return out.JobState == "indexed"
	})
	for _, title := range []string{"Fixture Forge Series [tmdb-900002]", "Fixture Citadel Series [tmdb-900003]"} {
		root := tVBase
		if strings.Contains(title, "900003") {
			root = "acquisition-fixture" // the discovery rule uses its explicit root
		}
		dir := filepath.Join(path, root, "library", title, "Season 01")
		entries, err := os.ReadDir(dir)
		links, witnesses := 0, 0
		for _, entry := range entries {
			switch {
			case entry.Type()&os.ModeSymlink != 0:
				links++
				target, err := os.Readlink(filepath.Join(dir, entry.Name()))
				source, sourceErr := filepath.EvalSymlinks(filepath.Join(path, root, "materialized"))
				relative, relErr := filepath.Rel(source, target)
				if err != nil || sourceErr != nil || relErr != nil || !filepath.IsLocal(relative) {
					t.Fatalf("cross-root TV publication: %q %v %v", target, err, relErr)
				}
			case entry.Name() == ".cineforgarr-directory-witness" && entry.Type().IsRegular():
				witnesses++
			}
		}
		if err != nil || len(entries) != 3 || links != 2 || witnesses != 1 {
			t.Fatalf("shared virtual season directory: %+v %v", entries, err)
		}
	}
	// The Doctor's publication view agrees with the real fixture library:
	// every publication is healthy, no systemic outage, no host paths.
	var health struct {
		Systemic    string
		Published   int
		Healthy     int
		Unconfirmed int
		Truncated   bool
		Findings    []struct{ Kind, Asset, Path string }
	}
	call("GET", "/doctor/publications", nil, http.StatusOK, &health)
	if health.Systemic != "" || health.Published != 6 || health.Healthy != 6 || health.Unconfirmed != 0 || len(health.Findings) != 0 || health.Truncated {
		t.Fatalf("publication doctor after a clean lifecycle: %+v", health)
	}
	var doctor struct {
		Findings []struct{ Code, Media string }
	}
	call("GET", "/doctor", nil, http.StatusOK, &doctor)
	for _, f := range doctor.Findings {
		if f.Code == "acquisition_needs_review" || f.Code == "incomplete_import" {
			t.Fatalf("clean lifecycle reported for review: %+v", doctor.Findings)
		}
	}
	// A link removed while the operator is down is reported after restart
	// as exactly one library-relative symptom, and nothing is repaired.
	season := filepath.Join(path, tVBase, "library", "Fixture Forge Series [tmdb-900002]", "Season 01")
	entries, err := os.ReadDir(season)
	if err != nil {
		t.Fatal(err)
	}
	var removed, target string
	for _, entry := range entries {
		if entry.Type()&os.ModeSymlink != 0 {
			removed = filepath.Join(season, entry.Name())
			break
		}
	}
	if target, err = os.Readlink(removed); err != nil {
		t.Fatal(err)
	}
	stop()
	if err := os.Remove(removed); err != nil {
		t.Fatal(err)
	}
	start(false)
	csrf = ""
	login()
	call("GET", "/doctor/publications", nil, http.StatusOK, &health)
	if health.Systemic != "" || health.Published != 6 || health.Healthy != 5 || len(health.Findings) != 1 ||
		health.Findings[0].Kind != "link_missing" || filepath.IsAbs(health.Findings[0].Path) ||
		filepath.Base(health.Findings[0].Path) != filepath.Base(removed) {
		t.Fatalf("removed link report: %+v", health)
	}
	if _, err := os.Lstat(removed); !os.IsNotExist(err) {
		t.Fatal("the doctor repaired or recreated a link")
	}
	stop()
	if err := os.Symlink(target, removed); err != nil {
		t.Fatal(err)
	}
	counts := map[string][2]int{"acquisition-fixture": {5, 6}}
	if multi {
		counts = map[string][2]int{"acquisition-fixture": {3, 3}, "acquisition-fixture-films": {1, 1}, "acquisition-fixture-shows": {1, 2}}
	}
	checkFixtureCounts(t, path, counts)
}

func checkFixtureCounts(t *testing.T, path string, counts map[string][2]int) {
	t.Helper()
	for root, want := range counts {
		dsn := url.URL{Scheme: "file", Path: filepath.Join(path, root, "services.sqlite"), RawQuery: "mode=ro"}
		db, err := sql.Open("sqlite", dsn.String())
		if err != nil {
			t.Fatal(err)
		}
		var got [2]int
		err = db.QueryRow("SELECT (SELECT count(*) FROM synthetic_receipts),(SELECT count(*) FROM synthetic_catalog)").Scan(&got[0], &got[1])
		db.Close()
		if err != nil || got != want {
			t.Fatalf("%s: wrong receipt and catalog counts: got %v want %v (%v)", root, got, want, err)
		}
	}
}
