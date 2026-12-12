package main

import (
	"bufio"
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
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/infrastructure"
	"github.com/cineforgarr/cineforgarr/next/internal/operatorflow"
)

// TestSIGKILLChild is an isolated subprocess entry point for real SIGKILL
// interruption tests. It returns immediately during normal test runs.
func TestSIGKILLChild(t *testing.T) {
	if os.Getenv("CF_SIGKILL_CHILD") != "1" {
		return
	}
	// Never outlive the parent test process: if it exits or is killed before
	// it reaps this child, the child would otherwise run forever (re-parented
	// to launchd/init) holding a port and the test data directory.
	parent := os.Getppid()
	go func() {
		deadline := time.Now().Add(3 * time.Minute)
		for range time.Tick(200 * time.Millisecond) {
			if os.Getppid() != parent || time.Now().After(deadline) {
				os.Exit(3)
			}
		}
	}()
	dir := os.Getenv("CF_SIGKILL_DIR")
	killStage := os.Getenv("CF_KILL_STAGE")
	cfg := operatorConfig{
		DataDir:            dir,
		Interval:           50 * time.Millisecond,
		Automation:         true,
		FixtureAcquisition: true,
		resourceSample: func(context.Context, *acquire.Store, string) infrastructure.Sample {
			free := uint64(40)
			return infrastructure.Sample{Observed: true, DataDiskFreeGiB: &free}
		},
		stageHook: func(stage string) {
			if killStage != "" && stage == killStage {
				fmt.Printf("KILL_READY:%s\n", stage)
				_ = os.Stdout.Sync()
				select {} // hold until parent sends SIGKILL
			}
		},
	}
	socket, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("LISTEN:http://%s\n", socket.Addr().String())
	_ = os.Stdout.Sync()

	err = runOperatorOn(context.Background(), cfg, socket, func(tok string) {
		fmt.Printf("TOKEN:%s\n", tok)
		_ = os.Stdout.Sync()
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRealSIGKILLAtCriticalStages(t *testing.T) {
	stages := []struct {
		name  string
		media string // "movie" | "series" | "replace"
	}{
		{name: "before_reservation", media: "movie"},
		{name: "after_reservation", media: "movie"},
		{name: "during_scheduler_exec", media: "movie"},
		{name: "during_submission", media: "movie"},
		{name: "after_accept_before_ack", media: "movie"},
		{name: "during_materialization", media: "movie"},
		{name: "during_virtual_import", media: "movie"},
		{name: "during_indexing_notify", media: "movie"},
		{name: "during_season_pack_import", media: "series"},
		{name: "during_replacement", media: "replace"},
	}

	for _, tc := range stages {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			spawnChild := func(killStage string, expectToken bool) (cmd *exec.Cmd, base string, token string, killCh chan string) {
				t.Helper()
				cmd = exec.Command(os.Args[0], "-test.run=^TestSIGKILLChild$")
				cmd.Env = append(os.Environ(),
					"CF_SIGKILL_CHILD=1",
					"CF_SIGKILL_DIR="+dir,
					"CF_KILL_STAGE="+killStage,
				)
				stdout, err := cmd.StdoutPipe()
				if err != nil {
					t.Fatal(err)
				}
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				listenCh := make(chan string, 1)
				tokenCh := make(chan string, 1)
				killCh = make(chan string, 1)
				go func() {
					sc := bufio.NewScanner(stdout)
					for sc.Scan() {
						line := sc.Text()
						switch {
						case strings.HasPrefix(line, "LISTEN:"):
							listenCh <- strings.TrimPrefix(line, "LISTEN:")
						case strings.HasPrefix(line, "TOKEN:"):
							tokenCh <- strings.TrimPrefix(line, "TOKEN:")
						case strings.HasPrefix(line, "KILL_READY:"):
							killCh <- strings.TrimPrefix(line, "KILL_READY:")
						}
					}
				}()
				select {
				case base = <-listenCh:
				case <-time.After(8 * time.Second):
					_ = cmd.Process.Kill()
					t.Fatalf("child did not emit LISTEN")
				}
				if expectToken {
					select {
					case token = <-tokenCh:
					case <-time.After(8 * time.Second):
						_ = cmd.Process.Kill()
						t.Fatalf("child did not emit TOKEN")
					}
				}
				return cmd, base, token, killCh
			}

			call := func(client *http.Client, csrf *string, base, method, route string, in any, status int, out any) {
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

			newClient := func() (*http.Client, *string) {
				jar, _ := cookiejar.New(nil)
				var csrf string
				return &http.Client{Jar: jar, Timeout: 3 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}, &csrf
			}

			password := map[string]string{"username": "warden", "password": "sigkill-test-strong-password"}
			setupAndIndex := func(client *http.Client, csrf *string, base, token string) {
				call(client, csrf, base, "POST", "/setup", map[string]string{
					"token": token, "username": password["username"], "password": password["password"],
				}, http.StatusCreated, nil)
				var sess struct{ CSRF string }
				call(client, csrf, base, "POST", "/session", password, http.StatusOK, &sess)
				*csrf = sess.CSRF
				call(client, csrf, base, "POST", "/indexers", map[string]any{
					"key": "forge-fixture", "label": "Synthetic indexer",
					"endpoint": base + "/fixtures/newznab", "credential": operatorflow.FixtureIndexKey,
					"daily_request_limit": 100, "movie_search": true, "tv_search": true,
				}, http.StatusCreated, nil)
				call(client, csrf, base, "POST", "/indexers/forge-fixture/enabled", map[string]bool{"enabled": true}, http.StatusNoContent, nil)
			}

			// For replacement, first acquire movie 900001 cleanly without killing,
			// then remove its materialized file and arm SIGKILL during_replacement.
			if tc.media == "replace" {
				prepCmd, prepBase, prepToken, _ := spawnChild("", true)
				c, csrf := newClient()
				setupAndIndex(c, csrf, prepBase, prepToken)
				call(c, csrf, prepBase, "POST", "/movies", map[string]any{"id": 900001, "profile": "fixture-hd", "monitored": true}, http.StatusCreated, nil)
				call(c, csrf, prepBase, "POST", "/movies/900001/search", nil, http.StatusAccepted, nil)
				wait("initial movie 900001 indexed", func() bool {
					var m acquire.MovieSummary
					call(c, csrf, prepBase, "GET", "/movies/900001", nil, http.StatusOK, &m)
					return m.JobState == "indexed"
				})
				var m acquire.MovieSummary
				call(c, csrf, prepBase, "GET", "/movies/900001", nil, http.StatusOK, &m)
				_ = prepCmd.Process.Kill()
				_ = prepCmd.Wait()

				assetFile := strings.Split(m.Asset, "@")[0] + ".mkv"
				if err := os.Remove(filepath.Join(dir, "acquisition-fixture", "materialized", assetFile)); err != nil {
					t.Fatal(err)
				}
			}

			killCmd, killBase, killToken, killCh := spawnChild(tc.name, tc.media != "replace")
			defer func() {
				if killCmd != nil && killCmd.Process != nil {
					_ = killCmd.Process.Kill()
					_ = killCmd.Wait()
				}
			}()

			c1, csrf1 := newClient()
			if tc.media == "replace" {
				var sess struct{ CSRF string }
				call(c1, csrf1, killBase, "POST", "/session", password, http.StatusOK, &sess)
				*csrf1 = sess.CSRF
				call(c1, csrf1, killBase, "PUT", "/indexers/forge-fixture", map[string]any{
					"label": "Synthetic indexer", "endpoint": killBase + "/fixtures/newznab",
					"daily_request_limit": 100, "movie_search": true, "tv_search": true,
				}, http.StatusOK, nil)
				call(c1, csrf1, killBase, "POST", "/indexers/forge-fixture/enabled", map[string]bool{"enabled": true}, http.StatusNoContent, nil)
				wait("movie 900001 missing before rerequest", func() bool {
					var m acquire.MovieSummary
					call(c1, csrf1, killBase, "GET", "/movies/900001", nil, http.StatusOK, &m)
					return m.Asset == "" && m.Status == "wanted"
				})
				call(c1, csrf1, killBase, "POST", "/movies/900001/rerequest", map[string]bool{"confirm": true}, http.StatusAccepted, nil)
			} else {
				setupAndIndex(c1, csrf1, killBase, killToken)
				if tc.media == "series" {
					call(c1, csrf1, killBase, "POST", "/series", map[string]any{"id": 900002, "profile": "fixture-hd", "monitoring": map[string]any{"mode": "all"}}, http.StatusCreated, nil)
					call(c1, csrf1, killBase, "POST", "/series/900002/search", nil, http.StatusAccepted, nil)
				} else {
					call(c1, csrf1, killBase, "POST", "/movies", map[string]any{"id": 900001, "profile": "fixture-hd", "monitored": true}, http.StatusCreated, nil)
					call(c1, csrf1, killBase, "POST", "/movies/900001/search", nil, http.StatusAccepted, nil)
				}
			}

			select {
			case got := <-killCh:
				if got != tc.name {
					t.Fatalf("unexpected kill stage %q want %q", got, tc.name)
				}
			case <-time.After(12 * time.Second):
				t.Fatalf("timed out waiting to reach stage %s", tc.name)
			}

			// Real OS SIGKILL without graceful shutdown.
			if err := killCmd.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			_ = killCmd.Wait()
			killCmd = nil

			// For scheduler-lease stages, verify the durable lease exists in
			// scheduler.sqlite and advance lease_until to test recoverLeases.
			if tc.name == "before_reservation" || tc.name == "during_scheduler_exec" {
				sDSN := url.URL{Scheme: "file", Path: filepath.Join(dir, "scheduler.sqlite")}
				sDB, err := sql.Open("sqlite", sDSN.String())
				if err != nil {
					t.Fatal(err)
				}
				var leased int
				if err := sDB.QueryRow("SELECT count(*) FROM tasks WHERE state='leased' AND lease_token IS NOT NULL").Scan(&leased); err != nil {
					_ = sDB.Close()
					t.Fatal(err)
				}
				if leased != 1 {
					_ = sDB.Close()
					t.Fatalf("stage %s: expected 1 durable leased task after SIGKILL, got %d", tc.name, leased)
				}
				if _, err := sDB.Exec("UPDATE tasks SET lease_until=1 WHERE state='leased'"); err != nil {
					_ = sDB.Close()
					t.Fatal(err)
				}
				_ = sDB.Close()
			}

			// Restart fresh OS process on the same data directory.
			recCmd, recBase, _, _ := spawnChild("", false)
			defer func() {
				if recCmd != nil && recCmd.Process != nil {
					_ = recCmd.Process.Kill()
					_ = recCmd.Wait()
				}
			}()

			c2, csrf2 := newClient()
			var sess struct{ CSRF string }
			call(c2, csrf2, recBase, "POST", "/session", password, http.StatusOK, &sess)
			*csrf2 = sess.CSRF
			call(c2, csrf2, recBase, "PUT", "/indexers/forge-fixture", map[string]any{
				"label": "Synthetic indexer", "endpoint": recBase + "/fixtures/newznab",
				"daily_request_limit": 100, "movie_search": true, "tv_search": true,
			}, http.StatusOK, nil)
			call(c2, csrf2, recBase, "POST", "/indexers/forge-fixture/enabled", map[string]bool{"enabled": true}, http.StatusNoContent, nil)
			call(c2, csrf2, recBase, "DELETE", "/indexers/forge-fixture/cooldown", nil, http.StatusNoContent, nil)

			if tc.media == "series" {
				wait("series 900002 completes after SIGKILL", func() bool {
					var d acquire.SeriesDetail
					call(c2, csrf2, recBase, "GET", "/series/900002", nil, http.StatusOK, &d)
					return d.AiredAvailable == 3 && d.Episodes[0].Asset != "" && d.Episodes[2].Asset != ""
				})
			} else if tc.name == "during_submission" {
				// SIGKILL before SAB receipt was written must quarantine to
				// requires_intervention instead of blindly resubmitting.
				wait("movie 900001 quarantined to requires_intervention", func() bool {
					var m acquire.MovieSummary
					call(c2, csrf2, recBase, "GET", "/movies/900001", nil, http.StatusOK, &m)
					return m.JobState == "requires_intervention"
				})
			} else {
				wait("movie 900001 completes after SIGKILL", func() bool {
					var m acquire.MovieSummary
					call(c2, csrf2, recBase, "GET", "/movies/900001", nil, http.StatusOK, &m)
					return m.JobState == "indexed" && m.Availability == "available" && m.Asset != ""
				})
			}

			_ = recCmd.Process.Kill()
			_ = recCmd.Wait()
			recCmd = nil

			// Verify zero duplicate backend receipts and zero duplicate active associations.
			svcDSN := url.URL{Scheme: "file", Path: filepath.Join(dir, "acquisition-fixture", "services.sqlite"), RawQuery: "mode=ro"}
			svcDB, err := sql.Open("sqlite", svcDSN.String())
			if err != nil {
				t.Fatal(err)
			}
			defer svcDB.Close()
			var receipts int
			if err := svcDB.QueryRow("SELECT count(*) FROM synthetic_receipts").Scan(&receipts); err != nil {
				t.Fatal(err)
			}
			wantReceipts := 1
			if tc.media == "replace" {
				wantReceipts = 2
			} else if tc.name == "during_submission" {
				wantReceipts = 0
			}
			if receipts != wantReceipts {
				t.Fatalf("stage %s: duplicate or missing backend receipts: got %d want %d", tc.name, receipts, wantReceipts)
			}

			libDSN := url.URL{Scheme: "file", Path: filepath.Join(dir, "library.sqlite"), RawQuery: "mode=ro"}
			libDB, err := sql.Open("sqlite", libDSN.String())
			if err != nil {
				t.Fatal(err)
			}
			defer libDB.Close()
			if tc.media == "series" {
				var activeEps int
				if err := libDB.QueryRow("SELECT count(*) FROM tv_episode_active").Scan(&activeEps); err != nil {
					t.Fatal(err)
				}
				if activeEps != 3 {
					t.Fatalf("stage %s: expected 3 active episodes, got %d", tc.name, activeEps)
				}
			} else {
				var activeMovies int
				if err := libDB.QueryRow("SELECT count(*) FROM movie_active WHERE tmdb_id=900001").Scan(&activeMovies); err != nil {
					t.Fatal(err)
				}
				wantActive := 1
				if tc.name == "during_submission" {
					wantActive = 0
				}
				if activeMovies != wantActive {
					t.Fatalf("stage %s: expected %d active movie association, got %d", tc.name, wantActive, activeMovies)
				}
			}
		})
	}
}
