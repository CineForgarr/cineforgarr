package virtualimport

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/cineforgarr/cineforgarr/next/internal/subtitles"
)

type SubtitleCheck struct {
	Language    string          `json:"language"`
	Kind        subtitles.Kind  `json:"kind"`
	State       subtitles.State `json:"state"`
	PlannedPath string          `json:"planned_path,omitempty"`
}

// SubtitleChecks examines only the requested sidecar filenames in an owned
// publication directory. It does not enumerate or open source media.
func (m *Manager) SubtitleChecks(ctx context.Context, ref string, p subtitles.Profile) ([]SubtitleCheck, error) {
	unchecked := subtitles.Inventory{}
	observed := m.CachedMedia(ref)
	if observed.Info != nil {
		unchecked.EmbeddedComplete = true
		for _, tr := range observed.Info.Tracks {
			if tr.Kind != "subtitle" {
				continue
			}
			lang := subtitles.ProbeLanguage(tr.Language)
			if lang == "" || tr.Forced == nil || (!*tr.Forced && tr.HearingImpaired == nil) {
				unchecked.EmbeddedComplete = false
				continue
			}
			kind := subtitles.Full
			if *tr.Forced {
				kind = subtitles.Forced
			} else if *tr.HearingImpaired {
				kind = subtitles.SDH
			}
			unchecked.Embedded = append(unchecked.Embedded, subtitles.Target{Language: lang, Kind: kind})
		}
	}
	project := func(in subtitles.Inventory, paths map[subtitles.Target]string) ([]SubtitleCheck, error) {
		needs, err := p.Needs(in)
		if err != nil {
			return nil, err
		}
		out := make([]SubtitleCheck, 0, len(needs))
		for _, n := range needs {
			row := SubtitleCheck{Language: n.Target.Language, Kind: n.Target.Kind, State: n.State}
			if n.State == subtitles.Missing {
				row.PlannedPath = paths[n.Target]
			}
			out = append(out, row)
		}
		return out, nil
	}
	if !m.mu.TryLock() {
		return project(unchecked, nil)
	}
	defer m.mu.Unlock()
	if !m.Ready() {
		return project(unchecked, nil)
	}
	id, gen, err := splitAssetReference(ref)
	if err != nil {
		return project(unchecked, nil)
	}
	pub, err := m.Get(ctx, id, gen)
	if err != nil || pub.State != "published" {
		return project(unchecked, nil)
	}
	rel, err := filepath.Rel(m.root, pub.LibraryPath)
	if err != nil || !filepath.IsLocal(rel) {
		return project(unchecked, nil)
	}
	root, err := os.OpenRoot(m.root)
	if err != nil {
		return project(unchecked, nil)
	}
	defer root.Close()
	info, err := root.Lstat(".")
	if err != nil || !os.SameFile(m.rootInfo, info) || m.verifyOwnedDirs(ctx, root, filepath.Dir(rel)) != nil {
		return project(unchecked, nil)
	}
	if link, err := root.Readlink(rel); err != nil || link != pub.SourcePath {
		return project(unchecked, nil)
	}
	published := subtitles.Publication{Asset: ref, RelativeLink: rel, Owned: true, Active: true, DirectoryVerified: true}
	list, err := p.Needs(subtitles.Inventory{})
	if err != nil {
		return nil, err
	}
	paths := map[subtitles.Target]string{}
	unchecked.ExternalComplete = true
	for _, n := range list {
		for _, kind := range []subtitles.Kind{subtitles.Full, subtitles.Forced, subtitles.SDH} {
			t := subtitles.Target{Language: n.Target.Language, Kind: kind}
			if _, checked := paths[t]; checked {
				continue
			}
			plan, err := subtitles.PlanSidecar(published, t)
			if err != nil {
				unchecked.ExternalComplete = false
				continue
			}
			paths[t] = plan.RelativeSidecar
			info, err := root.Lstat(plan.RelativeSidecar)
			switch {
			case errors.Is(err, os.ErrNotExist):
			case err == nil && info.Mode().IsRegular() && info.Size() > 0:
				unchecked.External = append(unchecked.External, t)
			default:
				unchecked.ExternalComplete = false // occupied or inaccessible is not safe to replace
			}
		}
	}
	if !m.Ready() || m.verifyOwnedDirs(ctx, root, filepath.Dir(rel)) != nil {
		return project(subtitles.Inventory{}, nil)
	}
	return project(unchecked, paths)
}
