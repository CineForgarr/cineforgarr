package virtualimport

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/silo"
)

type lifecycleSearcher struct{}

func (lifecycleSearcher) Select(context.Context, string) (string, error) {
	return "fixture-release-reference", nil
}

type lifecycleBackend struct{ asset string }

func (b lifecycleBackend) Submit(_ context.Context, s acquire.Submission) (acquire.Receipt, error) {
	return acquire.Receipt{Key: s.Key, ID: "fixture-backend-receipt"}, nil
}
func (b lifecycleBackend) Find(_ context.Context, s acquire.Submission) ([]acquire.Receipt, error) {
	return []acquire.Receipt{{Key: s.Key, ID: "fixture-backend-receipt"}}, nil
}
func (b lifecycleBackend) Status(context.Context, acquire.Receipt) (acquire.Progress, error) {
	return acquire.Progress{Ready: true, Asset: b.asset}, nil
}

func TestSyntheticLifecyclePublishesNotifiesIndexesAndRequiresDistinctEvidence(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	asset := "movie-7@1"
	server := &silo.Fixture{Caps: silo.Capabilities{Autoscan: true, Catalog: true, Accessible: true, PlaybackProgress: true},
		Observations: map[string]acquire.Evidence{}, LoseNextNotifyResponse: true}
	library, err := NewCoordinator(f.manager, server)
	if err != nil {
		t.Fatal(err)
	}
	store, err := acquire.Open(ctx, filepath.Join(f.data, "acquisition.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	svc, err := acquire.NewServiceWithSearcher(store, lifecycleBackend{asset}, library, lifecycleSearcher{},
		acquire.Policy{DailyLimit: 1, MaxChecks: 4, Delay: time.Second, PlaybackPoll: time.Second, CallTimeout: time.Second, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	job, _, err := store.Create(ctx, "tmdb:603", now)
	if err != nil {
		t.Fatal(err)
	}
	step := func() {
		t.Helper()
		worked, e := svc.Step(ctx)
		if e != nil || !worked {
			t.Fatalf("step worked=%v err=%v", worked, e)
		}
	}
	for range 7 {
		step()
	}
	j, err := store.Get(ctx, job.ID)
	if err != nil || j.State != acquire.Published || j.Asset != asset {
		t.Fatalf("published state=%+v err=%v", j, err)
	}
	p, err := f.manager.Get(ctx, "movie-7", 1)
	if err != nil || p.State != "published" {
		t.Fatalf("link publication=%+v %v", p, err)
	}
	step() // Silo accepts notification but loses response; no replay.
	j, err = store.Get(ctx, job.ID)
	if err != nil || j.State != acquire.Published || j.Failure != acquire.Unknown {
		t.Fatalf("lost Silo response=%+v %v", j, err)
	}
	now = now.Add(2 * time.Second)
	step() // exact catalog path reconciles the uncertain notification.
	j, err = store.Get(ctx, job.ID)
	if err != nil || j.State != acquire.Notified {
		t.Fatalf("notification reconciliation=%+v %v", j, err)
	}
	step() // exact file association.
	j, err = store.Get(ctx, job.ID)
	if err != nil || j.State != acquire.Indexed {
		t.Fatalf("index evidence=%+v %v", j, err)
	}
	if server.NotifyCalls != 1 {
		t.Fatalf("uncertain Silo mutation replayed %d times", server.NotifyCalls)
	}

	server.Observations["fixture-file-1|"+string(acquire.AssetRead)] = acquire.Evidence{Kind: acquire.HTTP, Asset: asset, Bytes: 1 << 20}
	now = now.Add(2 * time.Second)
	step()
	j, err = store.Get(ctx, job.ID)
	if err != nil || j.State != acquire.Indexed || j.Failure != acquire.EvidencePending {
		t.Fatalf("HTTP-only access proof accepted: %+v %v", j, err)
	}
	server.Observations["fixture-file-1|"+string(acquire.AssetRead)] = acquire.Evidence{Kind: acquire.AssetRead, Asset: "other@1", Bytes: 1 << 20}
	now = now.Add(2 * time.Second)
	step()
	j, err = store.Get(ctx, job.ID)
	if err != nil || j.State != acquire.Indexed {
		t.Fatalf("wrong asset evidence accepted: %+v %v", j, err)
	}
	server.Observations["fixture-file-1|"+string(acquire.AssetRead)] = acquire.Evidence{Kind: acquire.AssetRead, Asset: asset, Bytes: 4}
	now = now.Add(2 * time.Second)
	step()
	j, err = store.Get(ctx, job.ID)
	if err != nil || j.State != acquire.Accessible {
		t.Fatalf("verified asset read not accepted: %+v %v", j, err)
	}

	server.Observations["fixture-file-1|"+string(acquire.Decoded)] = acquire.Evidence{Kind: acquire.HTTP, Asset: asset, DecodedMS: 60000}
	now = now.Add(2 * time.Second)
	step()
	j, err = store.Get(ctx, job.ID)
	if err != nil || j.State != acquire.Accessible {
		t.Fatalf("HTTP response claimed playback: %+v %v", j, err)
	}
	server.Observations["fixture-file-1|"+string(acquire.Decoded)] = acquire.Evidence{Kind: acquire.Decoded, Asset: "other@1", DecodedMS: 60000}
	now = now.Add(2 * time.Second)
	step()
	j, err = store.Get(ctx, job.ID)
	if err != nil || j.State != acquire.Accessible {
		t.Fatalf("wrong-asset decode claimed playback: %+v %v", j, err)
	}
	server.Observations["fixture-file-1|"+string(acquire.Decoded)] = acquire.Evidence{Kind: acquire.Decoded, Asset: asset, DecodedMS: 5000}
	now = now.Add(2 * time.Second)
	step()
	j, err = store.Get(ctx, job.ID)
	if err != nil || j.State != acquire.Sampled {
		t.Fatalf("synthetic decode evidence not recorded: %+v %v", j, err)
	}
	history, err := store.History(ctx, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, state := range []acquire.State{acquire.Published, acquire.Notified, acquire.Indexed, acquire.Accessible, acquire.Sampled} {
		found := false
		for _, event := range history {
			if event.State == state {
				found = true
			}
		}
		if !found {
			t.Errorf("missing state %s in history %v", state, history)
		}
	}
	if server.NotifyCalls != 1 {
		t.Fatalf("notification count=%d", server.NotifyCalls)
	}
}
