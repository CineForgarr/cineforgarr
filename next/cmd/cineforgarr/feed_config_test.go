package main

import (
	"path/filepath"
	"testing"
	"time"
)

// Feed sync is on by default only in the fixture runtime, uses the
// owner-approved 15-minute default, and live use needs an explicit opt-in.
func TestFeedSyncConfig(t *testing.T) {
	live := filepath.Join(t.TempDir(), "live.json")
	for _, c := range []struct {
		name string
		env  map[string]string
		want time.Duration
		bad  bool
	}{
		{"fixture default", map[string]string{"CF_FIXTURE_ACQUISITION": "on"}, 15 * time.Minute, false},
		{"fixture interval", map[string]string{"CF_FIXTURE_ACQUISITION": "on", "CF_FEED_SYNC_MINUTES": "30"}, 30 * time.Minute, false},
		{"fixture off", map[string]string{"CF_FIXTURE_ACQUISITION": "on", "CF_FEED_SYNC": "off"}, 0, false},
		{"live default off", map[string]string{"CF_LIVE_CONFIG": live}, 0, false},
		{"live explicit on", map[string]string{"CF_LIVE_CONFIG": live, "CF_FEED_SYNC": "on", "CF_FEED_SYNC_MINUTES": "60"}, time.Hour, false},
		{"no acquisition", map[string]string{"CF_FEED_SYNC": "on"}, 0, true},
		{"too often", map[string]string{"CF_FIXTURE_ACQUISITION": "on", "CF_FEED_SYNC_MINUTES": "4"}, 0, true},
		{"too rare", map[string]string{"CF_FIXTURE_ACQUISITION": "on", "CF_FEED_SYNC_MINUTES": "1441"}, 0, true},
		{"bad value", map[string]string{"CF_FIXTURE_ACQUISITION": "on", "CF_FEED_SYNC": "yes"}, 0, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("CF_DATA_DIR", t.TempDir())
			t.Setenv("CF_LISTEN", "127.0.0.1:0")
			t.Setenv("CF_AUTOMATION", "on")
			for k, v := range c.env {
				t.Setenv(k, v)
			}
			cfg, err := loadOperatorConfig()
			if c.bad {
				if err == nil {
					t.Fatal("accepted")
				}
				return
			}
			if err != nil || cfg.FeedEvery != c.want {
				t.Fatalf("FeedEvery %s, err %v; want %s", cfg.FeedEvery, err, c.want)
			}
		})
	}
}
