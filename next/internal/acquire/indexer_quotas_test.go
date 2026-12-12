package acquire

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestIndexerHourlyAndGrabQuotas(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "quota.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.AddIndexer(ctx, IndexerConfig{Key: "lan", Label: "LAN", Endpoint: "http://192.168.1.20:5076/api", CredentialSlot: "indexer-lan",
		DailyLimit: 100, HourlyLimit: 3, DailyGrabLimit: 1}); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"http://hydra.lan/api", "http://203.0.113.9/api", "http://169.254.169.254/api"} {
		if err := s.AddIndexer(ctx, IndexerConfig{Key: "bad", Label: "Bad", Endpoint: bad, CredentialSlot: "indexer-bad", DailyLimit: 1}); err == nil {
			t.Fatalf("plain HTTP to %s must be refused", bad)
		}
	}
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	reserve := func(mode string, at time.Time) time.Duration {
		t.Helper()
		id, wait, err := s.ReserveIndexerRequest(ctx, "lan", mode, 100, at)
		if err != nil || (wait == 0) != (id > 0) {
			t.Fatalf("%s: id=%d wait=%v err=%v", mode, id, wait, err)
		}
		return wait
	}
	if reserve("get", now) != 0 {
		t.Fatal("first grab refused")
	}
	if w := reserve("get", now.Add(time.Second)); w < 13*time.Hour {
		t.Fatalf("second grab of the day must wait for UTC midnight, wait=%v", w)
	}
	if reserve("movie", now.Add(2*time.Minute)) != 0 || reserve("caps", now.Add(3*time.Minute)) != 0 {
		t.Fatal("searches within the hourly limit refused")
	}
	// The first grab, the search and caps fill the hourly window of three.
	if w := reserve("movie", now.Add(10*time.Minute)); w < 49*time.Minute || w > 51*time.Minute {
		t.Fatalf("fourth request in the hour must wait for the oldest to expire, wait=%v", w)
	}
	if reserve("movie", now.Add(61*time.Minute)) != 0 {
		t.Fatal("request after the oldest left the window refused")
	}
	cfg, err := s.Indexer(ctx, "lan")
	if err != nil || cfg.HourlyLimit != 3 || cfg.DailyGrabLimit != 1 {
		t.Fatalf("quota round trip: %+v %v", cfg, err)
	}
}
