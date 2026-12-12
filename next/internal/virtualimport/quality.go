package virtualimport

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/mediaprobe"
)

type mediaObservation struct {
	file           os.FileInfo
	info           mediaprobe.Info
	at             time.Time
	path, identity string
}

type MediaEvidence struct {
	State      string           `json:"state"`
	ObservedAt int64            `json:"observed_at,omitempty"`
	Info       *mediaprobe.Info `json:"info,omitempty"`
}

// CachedMedia is observation history, not a live health check. HTTP
// callers cannot cause a provider read by requesting this evidence.
func (m *Manager) CachedMedia(ref string) MediaEvidence {
	none := MediaEvidence{State: "unavailable"}
	if !m.probeMu.TryLock() {
		return none
	}
	defer m.probeMu.Unlock()
	obs, ok := m.probes[ref]
	if !ok || time.Since(obs.at) >= 15*time.Minute {
		return none
	}
	info := obs.info // immutable; never modified once inserted
	return MediaEvidence{State: "verified_container_metadata", ObservedAt: obs.at.UnixMilli(), Info: &info}
}

// ProbeResolution reads bounded container metadata from the exact
// generation's pinned storage root. Unsupported containers are not quality
// evidence and the probe never classifies release titles as verified.
func (m *Manager) ProbeResolution(ctx context.Context, ref string) (string, error) {
	info, err := m.probeMedia(ctx, ref)
	if err != nil {
		if errors.Is(err, mediaprobe.ErrUnsupported) || errors.Is(err, mediaprobe.ErrCorrupt) ||
			errors.Is(err, mediaprobe.ErrContradictory) || errors.Is(err, mediaprobe.ErrBudget) {
			return "", acquire.ErrQualityUnverified
		}
		return "", err
	}
	res := info.Resolution()
	if info.Seconds <= 0 || res == "" {
		return "", acquire.ErrQualityUnverified
	}
	return res, nil
}

func (m *Manager) probeMedia(ctx context.Context, ref string) (mediaprobe.Info, error) {
	var zero mediaprobe.Info
	// A busy root never builds a probe backlog behind an unresponsive
	// mount. The normal acquisition retry policy paces another attempt.
	if !m.probeMu.TryLock() {
		return zero, &acquire.Fault{Class: acquire.Outage}
	}
	defer m.probeMu.Unlock()
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	if err := m.verifyRoots(); err != nil {
		return zero, importFault(err)
	}
	id, gen, err := splitAssetReference(ref)
	if err != nil {
		return zero, acquire.ErrQualityUnverified
	}
	src, pathname, err := m.validate(ctx, id)
	if err != nil {
		return zero, importFault(err)
	}
	ext := strings.ToLower(filepath.Ext(src.Path))
	if src.Generation != gen || (ext != ".mp4" && ext != ".m4v" && ext != ".mkv" && ext != ".webm") {
		return zero, acquire.ErrQualityUnverified
	}
	for i, path := range m.roots {
		rel, err := filepath.Rel(path, pathname)
		if err != nil || !filepath.IsLocal(rel) || rel == "." {
			continue
		}
		root, err := os.OpenRoot(path)
		if err != nil {
			return zero, importFault(ErrMountUnavailable)
		}
		defer root.Close()
		ri, err := root.Lstat(".")
		if err != nil || !os.SameFile(m.rootInfos[i], ri) {
			return zero, importFault(ErrMountUnavailable)
		}
		before, err := root.Lstat(rel)
		if err != nil || !before.Mode().IsRegular() {
			return zero, importFault(ErrMountUnavailable)
		}
		file, err := root.Open(rel)
		if err != nil {
			return zero, importFault(ErrMountUnavailable)
		}
		defer file.Close()
		info, err := file.Stat()
		if err != nil || !os.SameFile(before, info) {
			return zero, importFault(ErrMountUnavailable)
		}
		cached, ok := m.probes[ref]
		if ok && cached.path == pathname && cached.identity == identity(src) && time.Since(cached.at) < 15*time.Minute &&
			os.SameFile(cached.file, info) && info.Size() == cached.file.Size() && info.ModTime().Equal(cached.file.ModTime()) {
			return cached.info, nil
		}
		parsed, err := mediaprobe.ProbeWithLimits(ctx, file, info.Size(), mediaprobe.Limits{})
		if ctx.Err() != nil {
			return zero, ctx.Err()
		}
		after, statErr := root.Lstat(rel)
		if statErr != nil || m.verifyRoots() != nil || !os.SameFile(info, after) || after.Size() != info.Size() || !after.ModTime().Equal(info.ModTime()) {
			return zero, importFault(ErrMountUnavailable)
		}
		if err != nil {
			return zero, err
		}
		if (ext == ".mkv" && parsed.Container != "mkv") || (ext == ".webm" && parsed.Container != "webm") ||
			((ext == ".mp4" || ext == ".m4v") && parsed.Container != "mp4") {
			return zero, mediaprobe.ErrContradictory
		}
		if m.probes == nil || len(m.probes) >= 128 {
			m.probes = make(map[string]mediaObservation)
		}
		m.probes[ref] = mediaObservation{info: parsed, file: info, at: time.Now(), path: pathname, identity: identity(src)}
		return parsed, nil
	}
	return zero, importFault(ErrUnsafePath)
}
