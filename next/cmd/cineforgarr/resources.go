package main

import (
	"context"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/infrastructure"
	"golang.org/x/sys/unix"
)

// operatorResources reads only the application's own recorded incident and
// the volume containing its state. It never inspects a media mount, playback
// session or provider.
func operatorResources(ctx context.Context, store *acquire.Store, dataDir string) infrastructure.Sample {
	incidents, err := store.StorageIncidents(ctx, 1)
	var fs unix.Statfs_t
	diskErr := unix.Statfs(dataDir, &fs)
	sample := infrastructure.Sample{Observed: err == nil && diskErr == nil}
	if err == nil && len(incidents) > 0 && incidents[0].ClosedAt == 0 {
		sample.StorageUnavailable = true
	}
	if diskErr == nil {
		freeGiB := uint64(max(0, fs.Bavail)) * uint64(max(0, fs.Bsize)) / (1 << 30)
		sample.DataDiskFreeGiB = &freeGiB
	}
	return sample
}
