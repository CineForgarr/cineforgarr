package infrastructure

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/scheduler"
	"github.com/cineforgarr/cineforgarr/next/internal/silo"
)

func TestPressureSignalsAndStepwiseRecovery(t *testing.T) {
	start := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	free := uint64(2)
	critical := Evaluate(Snapshot{}, Sample{Observed: true, Playback: true, StorageUnavailable: true,
		StorageLatencyMS: 2500, BackendQueueDepth: 110, DataDiskFreeGiB: &free,
		ProviderOutage: true, RateLimited: true}, start)
	want := []string{"active_playback", "storage_unavailable", "provider_outage", "indexers_rate_limited",
		"data_disk_critically_low", "storage_latency_critical", "backend_queue_critical"}
	if critical.Conditions.Pressure != scheduler.PressureCritical || !critical.Conditions.Playback || !reflect.DeepEqual(critical.Signals, want) {
		t.Fatalf("critical: %+v", critical)
	}
	clean := Sample{Observed: true}
	if stale := Evaluate(critical, clean, start.Add(-time.Second)); !reflect.DeepEqual(stale, critical) {
		t.Fatalf("out-of-order sample changed pressure: %+v", stale)
	}
	first := Evaluate(critical, clean, start.Add(time.Minute))
	if first.Conditions.Pressure != scheduler.PressureCritical || first.Conditions.Playback || !first.RecoverAfter.Equal(start.Add(3*time.Minute)) {
		t.Fatalf("recovery started incorrectly: %+v", first)
	}
	unknown := Evaluate(first, Sample{}, start.Add(2*time.Minute))
	if unknown.Conditions.Pressure != scheduler.PressureCritical || !unknown.RecoverAfter.IsZero() {
		t.Fatalf("incomplete telemetry must break the clean dwell: %+v", unknown)
	}
	first = Evaluate(unknown, clean, start.Add(3*time.Minute))
	second := Evaluate(first, clean, start.Add(5*time.Minute))
	if second.Conditions.Pressure != scheduler.PressureElevated || !second.RecoverAfter.Equal(start.Add(7*time.Minute)) {
		t.Fatalf("must recover one level at a time: %+v", second)
	}
	flap := Evaluate(second, Sample{Observed: true, StorageUnavailable: true}, start.Add(6*time.Minute))
	if flap.Conditions.Pressure != scheduler.PressureCritical || !flap.RecoverAfter.IsZero() {
		t.Fatalf("renewed outage did not reset recovery: %+v", flap)
	}
	last := Evaluate(second, clean, start.Add(7*time.Minute))
	if last.Conditions.Pressure != scheduler.PressureNormal || !last.RecoverAfter.IsZero() {
		t.Fatalf("clean dwell failed to recover: %+v", last)
	}
}

func TestPressureHintsConstrainNewLeases(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	store, err := scheduler.Open(ctx, filepath.Join(t.TempDir(), "scheduler.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	_, _, err = store.Enqueue(ctx, scheduler.Task{Kind: scheduler.KindDiscovery, Subject: "discovery", Origin: "discovery", Priority: 10}, at)
	if err != nil {
		t.Fatal(err)
	}
	m := &Monitor{}
	m.Observe(Sample{Observed: true, Playback: true}, at)
	read := m.Current()
	read.Signals[0] = "corrupted copy"
	if m.Current().Signals[0] != "active_playback" {
		t.Fatal("monitor exposed mutable snapshot")
	}
	if leases, err := store.Lease(ctx, m.Current().Conditions, at); err != nil || len(leases) != 0 {
		t.Fatalf("playback allowed expensive background work: %+v %v", leases, err)
	}
	m.Observe(Sample{Observed: true}, at.Add(time.Minute))
	m.Observe(Sample{Observed: true}, at.Add(3*time.Minute))
	if leases, err := store.Lease(ctx, m.Current().Conditions, at.Add(3*time.Minute)); err != nil || len(leases) != 1 {
		t.Fatalf("recovery did not release queued work: %+v %v", leases, err)
	}
}

func TestSiloFixtureCapabilityDiscoveryDoesNotRequestPlayback(t *testing.T) {
	f := &silo.Fixture{Caps: silo.Capabilities{Catalog: true, PlaybackProgress: true}}
	got := DescribeSiloFixture(context.Background(), f)
	if got.Status != "fixture_only" || !reflect.DeepEqual(got.Features, []string{"catalog lookup", "playback progress evidence"}) {
		t.Fatalf("capabilities: %+v", got)
	}
	if f.ObserveCalls != 0 || f.NotifyCalls != 0 || f.FindCalls != 0 {
		t.Fatalf("capability detection changed the fixture: %+v", f)
	}
	f.Fail = silo.ErrUnavailable
	if got := DescribeSiloFixture(context.Background(), f); got.Status != "fixture_unavailable" || len(got.Features) != 0 {
		t.Fatalf("unavailable fixture: %+v", got)
	}
}
