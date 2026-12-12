package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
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

func TestOperatorFaultsTVSelectionAndReplacement(t *testing.T) {
	path := t.TempDir()
	var rejectVerify atomic.Bool
	cfg := operatorConfig{
		DataDir:            path,
		Interval:           60 * time.Millisecond,
		Automation:         true,
		FixtureAcquisition: true,
		rejectVerify:       &rejectVerify,
		resourceSample: func(context.Context, *acquire.Store, string) infrastructure.Sample {
			free := uint64(40)
			return infrastructure.Sample{Observed: true, DataDiskFreeGiB: &free}
		},
	}

	addr := "127.0.0.1:0"
	stop := func() {}
	t.Cleanup(func() { stop() })
	var token, base, csrf string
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

	wait := func(label string, pred func() bool) {
		t.Helper()
		tick := time.NewTicker(15 * time.Millisecond)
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

	// Secondary loopback indexer that triggers HTTP 429 rate-limit on search.
	rateSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("t") == "caps" {
			w.Header().Set("Content-Type", "application/xml")
			_, _ = io.WriteString(w, `<caps><searching><movie-search available="yes" supportedParams="tmdbid"/><tv-search available="yes" supportedParams="q,tvdbid,season,ep"/></searching></caps>`)
			return
		}
		w.Header().Set("Retry-After", "120")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer rateSrv.Close()

	start(true)
	password := map[string]string{"username": "warden", "password": "fixture-test-strong-password"}
	call("POST", "/setup", map[string]string{"token": token, "username": password["username"], "password": password["password"]}, http.StatusCreated, nil)
	var session struct{ CSRF string }
	call("POST", "/session", password, http.StatusOK, &session)
	csrf = session.CSRF

	// 1. Auth fault (401) -> cooldown -> credential recovery -> ok.
	call("POST", "/indexers", map[string]any{
		"key": "forge-fixture", "label": "Synthetic indexer",
		"endpoint": base + "/fixtures/newznab", "credential": "wrong-key",
		"daily_request_limit": 100, "movie_search": true, "tv_search": true, "priority": 10,
	}, http.StatusCreated, nil)
	var probe map[string]any
	call("POST", "/indexers/forge-fixture/test", nil, http.StatusOK, &probe)
	if probe["outcome"] != "authentication" {
		t.Fatalf("expected authentication probe outcome, got %v", probe)
	}
	call("PUT", "/indexers/forge-fixture/credential", map[string]string{"credential": operatorflow.FixtureIndexKey}, http.StatusNoContent, nil)
	call("DELETE", "/indexers/forge-fixture/cooldown", nil, http.StatusNoContent, nil)
	call("POST", "/indexers/forge-fixture/test", nil, http.StatusOK, &probe)
	if probe["outcome"] != "ok" {
		t.Fatalf("expected ok after credential recovery, got %v", probe)
	}
	call("POST", "/indexers/forge-fixture/enabled", map[string]bool{"enabled": true}, http.StatusNoContent, nil)

	// 2. Rate-limit fault (429) on secondary indexer while primary still succeeds.
	call("POST", "/indexers", map[string]any{
		"key": "rate-fault", "label": "Rate-limited indexer",
		"endpoint": rateSrv.URL, "credential": "rate-key",
		"daily_request_limit": 100, "movie_search": true, "tv_search": true, "priority": 1,
	}, http.StatusCreated, nil)
	call("POST", "/indexers/rate-fault/enabled", map[string]bool{"enabled": true}, http.StatusNoContent, nil)

	// Add movie 900001 and search: rate-fault hits 429 and cools down, forge-fixture still fulfills.
	call("POST", "/movies", map[string]any{"id": 900001, "profile": "fixture-hd", "monitored": true}, http.StatusCreated, nil)
	call("POST", "/movies/900001/search", nil, http.StatusAccepted, nil)

	movie := func() acquire.MovieSummary {
		var out acquire.MovieSummary
		call("GET", "/movies/900001", nil, http.StatusOK, &out)
		return out
	}
	wait("movie 900001 indexed despite rate-fault indexer", func() bool { return movie().JobState == "indexed" })
	firstAsset := movie().Asset
	if firstAsset == "" || movie().Availability != "available" {
		t.Fatalf("expected indexed available movie, got %+v", movie())
	}
	var idxList []map[string]any
	call("GET", "/indexers", nil, http.StatusOK, &idxList)
	var sawRateCooldown bool
	for _, row := range idxList {
		if v, ok := row["cooldown_until_unix_ms"].(float64); row["key"] == "rate-fault" && ok && v > 0 {
			sawRateCooldown = true
		}
	}
	if !sawRateCooldown {
		t.Fatalf("expected rate-fault indexer to enter cooldown, got %+v", idxList)
	}
	// Disable rate-fault so subsequent tests only hit forge-fixture.
	call("POST", "/indexers/rate-fault/enabled", map[string]bool{"enabled": false}, http.StatusNoContent, nil)

	// 3. Mount outage -> storage_unavailable + open incident -> recovery -> available.
	matDir := filepath.Join(path, "acquisition-fixture", "materialized")
	awayDir := filepath.Join(path, "acquisition-fixture", "materialized.away")
	if err := os.Rename(matDir, awayDir); err != nil {
		t.Fatal(err)
	}
	wait("mount outage incident and storage_unavailable", func() bool {
		var inc []acquire.StorageIncident
		call("GET", "/incidents", nil, http.StatusOK, &inc)
		return len(inc) > 0 && inc[0].ClosedAt == 0 && movie().Availability == "storage_unavailable"
	})
	if movie().Asset != firstAsset {
		t.Fatalf("mount outage altered active asset: got %q want %q", movie().Asset, firstAsset)
	}
	if err := os.Rename(awayDir, matDir); err != nil {
		t.Fatal(err)
	}
	wait("mount outage closed and movie available", func() bool {
		var inc []acquire.StorageIncident
		call("GET", "/incidents", nil, http.StatusOK, &inc)
		return len(inc) > 0 && inc[0].ClosedAt != 0 && movie().Availability == "available"
	})

	// 4. Single missing movie asset -> failed replacement leaves original untouched -> successful rerequest replaces asset.
	assetFile := strings.Split(firstAsset, "@")[0] + ".mkv"
	if err := os.Remove(filepath.Join(matDir, assetFile)); err != nil {
		t.Fatal(err)
	}
	wait("single movie marked missing and active asset cleared", func() bool { return movie().Asset == "" && movie().Status == "wanted" })

	rejectVerify.Store(true)
	call("POST", "/movies/900001/rerequest", map[string]bool{"confirm": true}, http.StatusAccepted, nil)
	wait("failed replacement preserves missing state without activating rejected asset", func() bool { return movie().JobState == "failed" })
	if movie().Asset != "" || movie().Status != "wanted" {
		t.Fatalf("failed replacement altered active asset: %+v", movie())
	}

	rejectVerify.Store(false)
	call("POST", "/movies/900001/rerequest", map[string]bool{"confirm": true}, http.StatusAccepted, nil)
	wait("successful rerequest indexes replacement", func() bool {
		m := movie()
		return m.JobState == "indexed" && m.Availability == "available" && m.Asset != "" && m.Asset != firstAsset
	})

	// 5. Separate TV manual selection.
	call("POST", "/series", map[string]any{
		"id":         900002,
		"profile":    "fixture-hd",
		"monitoring": map[string]any{"mode": "all"},
	}, http.StatusCreated, nil)

	var tvOffers operatorflow.Offers
	call("GET", "/series/900002/releases?season=1&episode=1", nil, http.StatusOK, &tvOffers)
	if len(tvOffers.Ranked) == 0 {
		t.Fatalf("expected ranked TV episode offers, got %+v", tvOffers)
	}
	// A release cooling down after a definitive failure is listed as
	// unavailable, with its expiry, and refused at selection.
	cooled := tvOffers.Ranked[0]
	ref := fmt.Sprintf("fixture-t-900002-1-%x", sha256.Sum256([]byte(cooled.ID)))
	until := time.Now().Add(time.Hour).UTC().Truncate(time.Millisecond)
	coolDB, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: filepath.Join(path, "library.sqlite"),
		RawQuery: "_pragma=busy_timeout(5000)"}).String())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := coolDB.Exec("INSERT INTO release_cooldowns(release,until,reason) VALUES(?,?,?)", ref, until.UnixMilli(), "test"); err != nil {
		t.Fatal(err)
	}
	var marked operatorflow.Offers
	call("GET", "/series/900002/releases?season=1&episode=1", nil, http.StatusOK, &marked)
	found := false
	for _, row := range marked.Ranked {
		if row.ID == cooled.ID {
			t.Fatalf("cooling release still offered for selection: %+v", marked)
		}
	}
	for _, row := range marked.Rejected {
		if row.ID == cooled.ID {
			found = row.Reason == operatorflow.ReasonCoolingDown && row.CooldownUntil != nil && row.CooldownUntil.Equal(until)
		}
	}
	if !found {
		t.Fatalf("cooling release not marked with its expiry: %+v", marked.Rejected)
	}
	call("POST", "/series/900002/releases/select?season=1&episode=1", map[string]any{
		"candidate_id": cooled.ID,
		"confirm":      true,
	}, http.StatusConflict, nil)
	if _, err := coolDB.Exec("DELETE FROM release_cooldowns WHERE release=?", ref); err != nil {
		t.Fatal(err)
	}
	coolDB.Close()
	call("GET", "/series/900002/releases?season=1&episode=1", nil, http.StatusOK, &tvOffers)
	if len(tvOffers.Ranked) == 0 || tvOffers.Ranked[0].ID != cooled.ID {
		t.Fatalf("expired cooldown did not restore the release: %+v", tvOffers)
	}
	call("POST", "/series/900002/releases/select?season=1&episode=1", map[string]any{
		"candidate_id": tvOffers.Ranked[0].ID,
		"confirm":      false,
	}, http.StatusBadRequest, nil)
	call("POST", "/series/900002/releases/select?season=1&episode=1", map[string]any{
		"candidate_id": tvOffers.Ranked[0].ID,
		"confirm":      true,
	}, http.StatusAccepted, nil)

	wait("manually selected TV episode 1 indexed", func() bool {
		var detail acquire.SeriesDetail
		call("GET", "/series/900002", nil, http.StatusOK, &detail)
		return len(detail.Episodes) == 3 && detail.Episodes[0].Asset != "" && detail.Episodes[1].Asset == ""
	})
}
