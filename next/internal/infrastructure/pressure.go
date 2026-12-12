// Package infrastructure turns read-only observations into scheduler hints.
// It doesn't start or stop external services, interrupt playback, or perform
// work; it only constrains new leases.
package infrastructure

import (
	"slices"
	"sync"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/scheduler"
)

const (
	// The data-disk thresholds protect the operator database; these aren't
	// inferred storage-backend or production capacity limits.
	LowDataDiskGiB      = 10
	CriticalDataDiskGiB = 3
	SlowStorageMS       = 500
	CriticalStorageMS   = 2000
	ElevatedQueue       = 25
	CriticalQueue       = 100
	RecoveryDwell       = 2 * time.Minute
)

// Sample contains only observations. Zero latency or queue depth does not
// imply a healthy integration; callers must disclose the signal source.
type Sample struct {
	Observed           bool
	Playback           bool
	StorageUnavailable bool
	DataDiskFreeGiB    *uint64
	StorageLatencyMS   int
	BackendQueueDepth  int
	ProviderOutage     bool
	RateLimited        bool // all eligible providers rate-limited, not just one
}

type Snapshot struct {
	ObservedAt      time.Time            `json:"observed_at,omitzero"`
	Conditions      scheduler.Conditions `json:"conditions"`
	Signals         []string             `json:"signals"`
	RecoverAfter    time.Time            `json:"recover_after,omitzero"`
	DataDiskFreeGiB *uint64              `json:"data_disk_free_gib,omitempty"`
}

// Evaluate escalates immediately but drops at most one level after each
// uninterrupted clean dwell interval. Unknown samples never clear a hold
// and out-of-order observations never affect a newer evaluation.
func Evaluate(prev Snapshot, sample Sample, at time.Time) Snapshot {
	if !prev.ObservedAt.IsZero() && !at.After(prev.ObservedAt) {
		return prev
	}
	next := Snapshot{ObservedAt: at, Signals: []string{}}
	if sample.DataDiskFreeGiB != nil {
		free := *sample.DataDiskFreeGiB
		next.DataDiskFreeGiB = &free
	}
	next.Conditions.Playback = sample.Playback
	add := func(on bool, level scheduler.Pressure, signal string) {
		if on {
			next.Signals = append(next.Signals, signal)
			next.Conditions.Pressure = max(next.Conditions.Pressure, level)
		}
	}
	add(sample.Playback, scheduler.PressureElevated, "active_playback")
	add(sample.StorageUnavailable, scheduler.PressureCritical, "storage_unavailable")
	add(sample.ProviderOutage, scheduler.PressureElevated, "provider_outage")
	add(sample.RateLimited, scheduler.PressureElevated, "indexers_rate_limited")
	if free := sample.DataDiskFreeGiB; free != nil {
		if *free < CriticalDataDiskGiB {
			add(true, scheduler.PressureCritical, "data_disk_critically_low")
		} else {
			add(*free < LowDataDiskGiB, scheduler.PressureElevated, "data_disk_low")
		}
	}
	if sample.StorageLatencyMS >= CriticalStorageMS {
		add(true, scheduler.PressureCritical, "storage_latency_critical")
	} else {
		add(sample.StorageLatencyMS >= SlowStorageMS, scheduler.PressureElevated, "storage_latency_elevated")
	}
	if sample.BackendQueueDepth >= CriticalQueue {
		add(true, scheduler.PressureCritical, "backend_queue_critical")
	} else {
		add(sample.BackendQueueDepth >= ElevatedQueue, scheduler.PressureElevated, "backend_queue_elevated")
	}

	old, desired := prev.Conditions.Pressure, next.Conditions.Pressure
	if !sample.Observed {
		next.Signals = append(next.Signals, "telemetry_incomplete")
		next.Conditions.Pressure = max(old, desired)
		next.Conditions.Playback = prev.Conditions.Playback || sample.Playback
		return next
	}
	if desired >= old {
		return next
	}
	deadline := prev.RecoverAfter
	if deadline.IsZero() {
		deadline = at.Add(RecoveryDwell)
	}
	if at.Before(deadline) {
		next.Conditions.Pressure = old
		next.RecoverAfter = deadline
	} else {
		next.Conditions.Pressure = old - 1
		if next.Conditions.Pressure > desired {
			next.RecoverAfter = at.Add(RecoveryDwell)
		}
	}
	if !next.RecoverAfter.IsZero() {
		next.Signals = append(next.Signals, "recovering")
	}
	return next
}

// Monitor shares the current evaluation with authenticated read-only clients
// and scheduler dispatch. A caller cannot mutate the retained signals.
type Monitor struct {
	mu    sync.Mutex
	state Snapshot
}

func (m *Monitor) Observe(sample Sample, at time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.state = Evaluate(m.state, sample, at)
}

func (m *Monitor) Current() Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := m.state
	out.Signals = slices.Clone(out.Signals)
	if out.DataDiskFreeGiB != nil {
		free := *out.DataDiskFreeGiB
		out.DataDiskFreeGiB = &free
	}
	return out
}
