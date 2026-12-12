package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cineforgarr/cineforgarr/next/internal/feeds"
	"github.com/cineforgarr/cineforgarr/next/internal/operatorflow"
)

func privateFile(t *testing.T, dir, name, body string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

// The discovery file connects real providers for discovery only: exact
// egress hosts per configured provider, strict fields, owner-only secrets
// that never appear in errors, and no combination with live acquisition.
func TestDiscoveryConfig(t *testing.T) {
	dir := t.TempDir()
	const secret = "tok-0123456789abcdefSECRET"
	token := privateFile(t, dir, "tmdb", secret+"\n", 0o600)
	mdb := privateFile(t, dir, "mdb", "abcdefghijklmnopqrstu1234\n", 0o600)
	trakt := privateFile(t, dir, "trakt", "0123456789abcdef0123456789abcdef\n", 0o600)
	loose := privateFile(t, dir, "loose", secret+"\n", 0o644)

	full := privateFile(t, dir, "full.json", `{"tmdb_token_file":"`+token+`","mdblist_api_key_file":"`+mdb+`","trakt_client_id_file":"`+trakt+`","simkl_trending":true}`, 0o600)
	dp, err := loadDiscoveryConfig(full)
	if err != nil {
		t.Fatal(err)
	}
	if !dp.feeds.RealTMDB() || dp.feeds.Trakt == nil || dp.feeds.MDBList == nil || dp.feeds.Simkl == nil || dp.catalog == nil {
		t.Fatalf("providers not connected: %+v", dp.feeds)
	}
	if !slices.Equal(dp.hosts, []string{"api.themoviedb.org", "api.trakt.tv", "api.mdblist.com", "data.simkl.in"}) {
		t.Fatalf("egress hosts %v", dp.hosts)
	}
	states := map[string]feeds.State{}
	for _, p := range dp.feeds.Providers() {
		states[p.Key] = p.State
	}
	if states["tmdb"] != feeds.Ready || states["curator"] != feeds.Ready || states["mdblist"] != feeds.Ready || states["imdb"] != feeds.Unsupported {
		t.Fatalf("states %v", states)
	}

	only := privateFile(t, dir, "only.json", `{"tmdb_token_file":"`+token+`"}`, 0o600)
	dp, err = loadDiscoveryConfig(only)
	if err != nil || dp.feeds.Trakt != nil || dp.feeds.MDBList != nil || dp.feeds.Simkl != nil || !slices.Equal(dp.hosts, []string{"api.themoviedb.org"}) {
		t.Fatalf("TMDB-only config: %+v %v err=%v", dp.feeds, dp.hosts, err)
	}

	for name, body := range map[string]string{
		"unknown field":  `{"tmdb_token_file":"` + token + `","endpoint":"https://evil.example"}`,
		"no token":       `{"simkl_trending":true}`,
		"loose token":    `{"tmdb_token_file":"` + loose + `"}`,
		"relative token": `{"tmdb_token_file":"tmdb"}`,
		"trailing data":  `{"tmdb_token_file":"` + token + `"}{}`,
		"bad mdb key":    `{"tmdb_token_file":"` + token + `","mdblist_api_key_file":"` + token + `"}`,
	} {
		p := privateFile(t, dir, strings.ReplaceAll(name, " ", "-")+".json", body, 0o600)
		_, err := loadDiscoveryConfig(p)
		if err == nil {
			t.Fatalf("%s accepted", name)
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("%s leaked the secret: %v", name, err)
		}
	}
	world := privateFile(t, dir, "world.json", `{"tmdb_token_file":"`+token+`"}`, 0o644)
	if _, err := loadDiscoveryConfig(world); err == nil {
		t.Fatal("world-readable discovery config accepted")
	}

	t.Run("environment", func(t *testing.T) {
		for _, c := range []struct {
			name string
			env  map[string]string
			bad  bool
		}{
			{"fixture", map[string]string{"CF_FIXTURE_ACQUISITION": "on", "CF_DISCOVERY_CONFIG": only}, false},
			{"no acquisition", map[string]string{"CF_DISCOVERY_CONFIG": only}, false},
			{"relative", map[string]string{"CF_FIXTURE_ACQUISITION": "on", "CF_DISCOVERY_CONFIG": "only.json"}, true},
			{"with live", map[string]string{"CF_LIVE_CONFIG": filepath.Join(dir, "live.json"), "CF_DISCOVERY_CONFIG": only}, true},
			{"with showcase", map[string]string{"CF_FIXTURE_ACQUISITION": "on", "CF_FIXTURE_SHOWCASE": "on", "CF_DISCOVERY_CONFIG": only}, true},
		} {
			t.Run(c.name, func(t *testing.T) {
				t.Setenv("CF_DATA_DIR", t.TempDir())
				t.Setenv("CF_LISTEN", "127.0.0.1:0")
				t.Setenv("CF_AUTOMATION", "on")
				for k, v := range c.env {
					t.Setenv(k, v)
				}
				cfg, err := loadOperatorConfig()
				if c.bad != (err != nil) || (!c.bad && cfg.DiscoveryConfig != only) {
					t.Fatalf("cfg %+v err %v", cfg.DiscoveryConfig, err)
				}
			})
		}
	})
}

func TestFixtureCatalogIDs(t *testing.T) {
	if !operatorflow.FixtureCatalogID(false, 900001) || !operatorflow.FixtureCatalogID(true, 900002) || operatorflow.FixtureCatalogID(true, 900001) ||
		operatorflow.FixtureCatalogID(false, 911430) {
		t.Fatal("fixture catalog IDs misreported")
	}
}
