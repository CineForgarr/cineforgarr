package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/infrastructure"
	"github.com/cineforgarr/cineforgarr/next/internal/operatorflow"
)

func TestOperatorU7BalancedProductAndBackupRestore(t *testing.T) {
	primaryDir := t.TempDir()
	backupDir := t.TempDir()
	restoreDir := t.TempDir()

	var diskFreeGiB atomic.Uint64
	diskFreeGiB.Store(40)

	startOperator := func(dir string, first bool) (base string, token string, stop func()) {
		t.Helper()
		cfg := operatorConfig{
			DataDir:            dir,
			Interval:           60 * time.Millisecond,
			Automation:         true,
			FixtureAcquisition: true,
			resourceSample: func(context.Context, *acquire.Store, string) infrastructure.Sample {
				free := diskFreeGiB.Load()
				return infrastructure.Sample{Observed: true, DataDiskFreeGiB: &free}
			},
		}
		socket, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		base = "http://" + socket.Addr().String()
		ctx, cancel := context.WithCancel(context.Background())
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
		}
		if first {
			select {
			case token = <-secret:
			case <-time.After(5 * time.Second):
				t.Fatal("operator setup not available")
			}
		}
		return base, token, stop
	}

	newClient := func() (*http.Client, *string) {
		jar, _ := cookiejar.New(nil)
		client := &http.Client{Jar: jar, Timeout: 3 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
		var csrf string
		return client, &csrf
	}

	call := func(client *http.Client, csrf *string, base, method, route string, in any, status int, out any) []byte {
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
		if *csrf != "" {
			req.Header.Set("X-CSRF-Token", *csrf)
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
		return payload
	}

	wait := func(label string, pred func() bool) {
		t.Helper()
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		timeout := time.NewTimer(12 * time.Second)
		defer timeout.Stop()
		for {
			if pred() {
				return
			}
			select {
			case <-tick.C:
			case <-timeout.C:
				t.Fatalf("timed out waiting for %s", label)
			}
		}
	}

	base, token, stop := startOperator(primaryDir, true)
	stopped := false
	t.Cleanup(func() {
		if !stopped {
			stop()
		}
	})

	client, csrf := newClient()
	password := map[string]string{"username": "warden", "password": "u7-balanced-strong-password"}
	call(client, csrf, base, "POST", "/setup", map[string]string{
		"token": token, "username": password["username"], "password": password["password"],
	}, http.StatusCreated, nil)
	var session struct{ CSRF string }
	call(client, csrf, base, "POST", "/session", password, http.StatusOK, &session)
	*csrf = session.CSRF

	// Configure synthetic indexer & discovery list/rule.
	call(client, csrf, base, "POST", "/indexers", map[string]any{
		"key": "forge-fixture", "label": "Synthetic indexer",
		"endpoint": base + "/fixtures/newznab", "credential": operatorflow.FixtureIndexKey,
		"daily_request_limit": 100, "movie_search": true, "tv_search": true,
	}, http.StatusCreated, nil)
	call(client, csrf, base, "POST", "/indexers/forge-fixture/enabled", map[string]bool{"enabled": true}, http.StatusNoContent, nil)
	call(client, csrf, base, "PUT", "/discovery/lists/synthetic", map[string]string{
		"document": "media,tmdb_id,title,year\nseries,900003,Fixture Citadel Series,2024\n",
	}, http.StatusOK, nil)
	call(client, csrf, base, "PUT", "/discovery/rules/synthetic", map[string]any{
		"key": "synthetic", "label": "Synthetic series", "media": "series", "enabled": true,
		"priority": 10, "sources": []string{"list:synthetic"}, "max_per_day": 1, "max_per_week": 5,
		"profile": "fixture-hd", "root": "fixture", "series_monitor": "all",
	}, http.StatusOK, nil)

	// Onboarding review + activation to Manual (off).
	var kingdom struct {
		Mode   string
		Review struct{ Revision string }
	}
	call(client, csrf, base, "PUT", "/onboarding/review", map[string]any{
		"confirm": true,
		"plan":    map[string]string{"mode": "manual", "storage": "virtual", "library": "fresh", "discovery": "lists"},
	}, http.StatusOK, &kingdom)
	reviewRev := kingdom.Review.Revision
	call(client, csrf, base, "POST", "/onboarding/activate", map[string]any{
		"revision": reviewRev, "expected_mode": "shadow", "confirm": true,
	}, http.StatusOK, &kingdom)
	if kingdom.Mode != "off" {
		t.Fatalf("expected manual activation to settle on off, got %+v", kingdom)
	}

	// Shadow mode: discovery run must not admit 900003.
	call(client, csrf, base, "PUT", "/autopilot/mode", map[string]string{"mode": "shadow"}, http.StatusNoContent, nil)
	call(client, csrf, base, "POST", "/discovery/run", nil, http.StatusOK, nil)
	call(client, csrf, base, "GET", "/series/900003", nil, http.StatusNotFound, nil)

	// Assisted mode: discovery run creates an approval proposal without admitting until approved.
	call(client, csrf, base, "PUT", "/autopilot/mode", map[string]any{"mode": "assisted", "confirm": true}, http.StatusNoContent, nil)
	call(client, csrf, base, "POST", "/discovery/run", nil, http.StatusOK, nil)
	var proposals []struct {
		Media  string `json:"media"`
		TMDBID int64  `json:"tmdb_id"`
	}
	call(client, csrf, base, "GET", "/autopilot/proposals", nil, http.StatusOK, &proposals)
	if len(proposals) == 0 || proposals[0].TMDBID != 900003 {
		t.Fatalf("expected assisted proposal for series 900003, got %+v", proposals)
	}
	call(client, csrf, base, "GET", "/series/900003", nil, http.StatusNotFound, nil)

	// Pause globally before approving and switching to Autonomous.
	call(client, csrf, base, "POST", "/pauses", map[string]string{
		"scope": "global", "reason": "u7 maintenance window",
	}, http.StatusNoContent, nil)

	call(client, csrf, base, "POST", "/autopilot/proposals/series/900003/approve", nil, http.StatusNoContent, nil)
	call(client, csrf, base, "PUT", "/autopilot/mode", map[string]any{"mode": "autonomous", "confirm": true}, http.StatusNoContent, nil)
	call(client, csrf, base, "POST", "/discovery/run", nil, http.StatusOK, nil)

	// Series is admitted, but global pause holds acquisition.
	wait("series 900003 admitted while held by global pause", func() bool {
		var detail acquire.SeriesDetail
		call(client, csrf, base, "GET", "/series/900003", nil, http.StatusOK, &detail)
		return detail.TMDBID == 900003 && detail.AiredAvailable == 0
	})

	// Clear global pause -> series 900003 completes pack + fallback.
	call(client, csrf, base, "DELETE", "/pauses/global", nil, http.StatusNoContent, nil)
	wait("series 900003 indexed after unpause", func() bool {
		var detail acquire.SeriesDetail
		call(client, csrf, base, "GET", "/series/900003", nil, http.StatusOK, &detail)
		return detail.AiredAvailable == 3 && detail.Episodes[0].Asset != "" && detail.Episodes[2].Asset != ""
	})

	// Simulate critical low disk pressure: new movie search is held until headroom returns.
	diskFreeGiB.Store(1)
	wait("infrastructure reports critical low disk", func() bool {
		var infra struct {
			Resources *struct {
				Signals []string `json:"signals"`
			} `json:"resources"`
		}
		call(client, csrf, base, "GET", "/infrastructure", nil, http.StatusOK, &infra)
		if infra.Resources == nil {
			return false
		}
		for _, sig := range infra.Resources.Signals {
			if sig == "data_disk_critically_low" {
				return true
			}
		}
		return false
	})
	call(client, csrf, base, "POST", "/movies", map[string]any{"id": 900001, "profile": "fixture-hd", "monitored": true}, http.StatusCreated, nil)
	call(client, csrf, base, "POST", "/movies/900001/search", nil, http.StatusAccepted, nil)
	time.Sleep(150 * time.Millisecond)
	var heldMovie acquire.MovieSummary
	call(client, csrf, base, "GET", "/movies/900001", nil, http.StatusOK, &heldMovie)
	if heldMovie.Asset != "" {
		t.Fatalf("expected movie 900001 to be held under critical disk pressure, got %+v", heldMovie)
	}

	// Stop primary operator for cold SQLite VACUUM INTO backup + config/fixture copy.
	stop()
	stopped = true
	diskFreeGiB.Store(40)

	for _, dbName := range []string{"library.sqlite", "scheduler.sqlite", "discovery.sqlite", "autopilot.sqlite"} {
		srcDSN := url.URL{Scheme: "file", Path: filepath.Join(primaryDir, dbName)}
		db, err := sql.Open("sqlite", srcDSN.String())
		if err != nil {
			t.Fatal(err)
		}
		dstPath := filepath.Join(backupDir, dbName)
		if _, err := db.Exec("VACUUM INTO ?", dstPath); err != nil {
			_ = db.Close()
			t.Fatalf("backup %s: %v", dbName, err)
		}
		_ = db.Close()
	}

	copyFile := func(src, dst string, mode os.FileMode) {
		t.Helper()
		data, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, data, mode); err != nil {
			t.Fatal(err)
		}
	}
	for _, cfgFile := range []string{"operator.json", "secrets.json"} {
		copyFile(filepath.Join(primaryDir, cfgFile), filepath.Join(backupDir, cfgFile), 0o600)
	}

	// Restore into an isolated directory.
	for _, name := range []string{"library.sqlite", "scheduler.sqlite", "discovery.sqlite", "autopilot.sqlite", "operator.json", "secrets.json"} {
		copyFile(filepath.Join(backupDir, name), filepath.Join(restoreDir, name), 0o600)
	}

	restoredBase, _, stopRestored := startOperator(restoreDir, false)
	defer stopRestored()

	// Old session cookie must be rejected after restart/restore.
	call(client, csrf, restoredBase, "GET", "/overview", nil, http.StatusUnauthorized, nil)

	// Re-authenticate against restored operator and verify durable state.
	restoredClient, restoredCSRF := newClient()
	call(restoredClient, restoredCSRF, restoredBase, "POST", "/session", password, http.StatusOK, &session)
	*restoredCSRF = session.CSRF

	var restoredSeries acquire.SeriesDetail
	call(restoredClient, restoredCSRF, restoredBase, "GET", "/series/900003", nil, http.StatusOK, &restoredSeries)
	if restoredSeries.AiredAvailable != 3 || restoredSeries.Episodes[0].Asset == "" || restoredSeries.Episodes[2].Asset == "" {
		t.Fatalf("restored series state incomplete: %+v", restoredSeries)
	}

	var restoredPilot struct {
		Mode string `json:"mode"`
	}
	call(restoredClient, restoredCSRF, restoredBase, "GET", "/autopilot", nil, http.StatusOK, &restoredPilot)
	if restoredPilot.Mode != "autonomous" {
		t.Fatalf("restored autopilot mode: got %q want autonomous", restoredPilot.Mode)
	}

	var restoredKingdom struct {
		Review struct{ Revision string }
	}
	call(restoredClient, restoredCSRF, restoredBase, "GET", "/onboarding", nil, http.StatusOK, &restoredKingdom)
	if restoredKingdom.Review.Revision != reviewRev {
		t.Fatalf("restored onboarding review mismatch: got %q want %q", restoredKingdom.Review.Revision, reviewRev)
	}

	exportRaw := call(restoredClient, restoredCSRF, restoredBase, "GET", "/config/export", nil, http.StatusOK, nil)
	if strings.Contains(string(exportRaw), operatorflow.FixtureIndexKey) {
		t.Fatal("config export leaked indexer credential")
	}

	call(restoredClient, restoredCSRF, restoredBase, "PUT", "/indexers/forge-fixture", map[string]any{
		"label": "Synthetic indexer", "endpoint": restoredBase + "/fixtures/newznab",
		"daily_request_limit": 100, "movie_search": true, "tv_search": true,
	}, http.StatusOK, nil)
	call(restoredClient, restoredCSRF, restoredBase, "POST", "/indexers/forge-fixture/enabled", map[string]bool{"enabled": true}, http.StatusNoContent, nil)
	call(restoredClient, restoredCSRF, restoredBase, "DELETE", "/indexers/forge-fixture/cooldown", nil, http.StatusNoContent, nil)
	call(restoredClient, restoredCSRF, restoredBase, "POST", "/movies/900001/search", nil, http.StatusAccepted, nil)

	wait("held movie 900001 completes after restore with healthy disk", func() bool {
		var m acquire.MovieSummary
		call(restoredClient, restoredCSRF, restoredBase, "GET", "/movies/900001", nil, http.StatusOK, &m)
		return m.JobState == "indexed" && m.Availability == "available" && m.Asset != ""
	})
}
