package virtualimport

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
)

// HealthFinding is one publication-journal symptom with the safe next step.
// Paths are relative to the library root; nothing here names provider
// storage, credentials or receipts.
type HealthFinding struct {
	Root   string `json:"root,omitempty"`
	Kind   string `json:"kind"`
	Asset  string `json:"asset"`
	Path   string `json:"path,omitempty"`
	Action string `json:"action"`
}

type PublicationHealth struct {
	// Systemic is set when the library or a source root cannot be
	// verified. Per-asset link symptoms are then suppressed: an outage is
	// never reported as missing media.
	Systemic  string `json:"systemic,omitempty"`
	Published int    `json:"published"`
	Healthy   int    `json:"healthy"`
	// Unconfirmed counts published links whose media-server notification
	// was delivered (or never sent) but no catalog lookup has associated a
	// file yet. It is not a finding: indexing may simply be pending. It
	// stays visible so a delivered-but-never-indexed item is not silent.
	Unconfirmed int             `json:"unconfirmed"`
	Findings    []HealthFinding `json:"findings"`
	Truncated   bool            `json:"truncated"`
}

const maxHealthFindings = 500

var healthActions = map[string]string{
	"source_not_visible":         "check whether virtual storage is still materializing this file; no reacquisition was requested",
	"source_metadata_unreadable": "check the mounted storage; a metadata failure is not evidence of absence",
	"interrupted_import":         "repeat the publication; it reconciles the existing claim and never claims twice",
	"interrupted_replacement":    "resume or abandon the replacement; the current asset stays active until a verified swap",
	"publication_intervention":   "review the recorded mismatch; recover only when every identity check passes again",
	"link_missing":               "confirm absence with a storage check before any reacquisition",
	"link_altered":               "review the changed link; it is not adopted or rewritten automatically",
	"library_unreadable":         "retry later; a failed read is not evidence of absence",
	"notification_unreconciled":  "reconcile with a media-server lookup; never resend blindly",
	"notification_intervention":  "review the media-server lookup that matched zero or several files",
	"media_file_mismatch":        "review the media-server association before trusting indexing evidence",
	"duplicate_live_generations": "retire the older generation only after the newer one is verified",
}

// Health reports publication-journal symptoms without writing anything:
// no journal change, no link change, no media-server request, and links
// are read, never followed into provider storage.
func (m *Manager) Health(ctx context.Context) (PublicationHealth, error) {
	return m.health(ctx, false)
}

// DetailedHealth checks only exact journaled source paths and does not open
// media or turn missing metadata into permission to reacquire.
func (m *Manager) DetailedHealth(ctx context.Context) (PublicationHealth, error) {
	if !m.healthMu.TryLock() {
		return PublicationHealth{Systemic: "diagnostics_busy", Findings: []HealthFinding{}}, nil
	}
	defer m.healthMu.Unlock()
	return m.health(ctx, true)
}

func (m *Manager) health(ctx context.Context, checkSources bool) (PublicationHealth, error) {
	m.mu.Lock()
	locked := true
	defer func() {
		if locked {
			m.mu.Unlock()
		}
	}()
	out := PublicationHealth{Findings: []HealthFinding{}}
	add := func(kind, asset, path string) {
		if len(out.Findings) == maxHealthFindings {
			out.Truncated = true
			return
		}
		out.Findings = append(out.Findings, HealthFinding{Kind: kind, Asset: asset, Path: path, Action: healthActions[kind]})
	}
	var root *os.Root
	switch err := m.verifyRoots(); {
	case errors.Is(err, ErrMountUnavailable):
		out.Systemic = "mount_unavailable"
	case err != nil:
		out.Systemic = "library_root_unverified"
	default:
		r, err := os.OpenRoot(m.root)
		if err != nil {
			out.Systemic = "library_root_unverified"
			break
		}
		defer r.Close()
		if info, err := r.Lstat("."); err != nil || !os.SameFile(info, m.rootInfo) {
			out.Systemic = "library_root_unverified"
			break
		}
		root = r
	}

	rows, err := m.db.QueryContext(ctx, `SELECT p.asset_id,p.generation,p.source_path,p.library_path,p.state,
		COALESCE(n.state,''),COALESCE(n.file_id,''),p.media_file_id
		FROM publications p LEFT JOIN notifications n ON n.asset_id=p.asset_id AND n.generation=p.generation
		WHERE p.state NOT IN ('retired','superseded','replacement_abandoned')
		ORDER BY p.library_path,p.asset_id,p.generation`)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	live := map[string]int{}
	type sourceCheck struct {
		asset, source, library string
		healthy                bool
	}
	var sources []sourceCheck
	scanned := 0
	for rows.Next() {
		if checkSources && scanned == maxHealthFindings {
			out.Truncated = true
			break
		}
		scanned++
		if err := ctx.Err(); err != nil {
			return out, err
		}
		var id, source, library, state, note, fileID, mediaFileID string
		var generation int
		if err := rows.Scan(&id, &generation, &source, &library, &state, &note, &fileID, &mediaFileID); err != nil {
			return out, err
		}
		asset := AssetReference(Source{AssetID: id, Generation: generation})
		rel, err := filepath.Rel(m.root, library)
		if err != nil || !filepath.IsLocal(rel) {
			add("publication_intervention", asset, "")
			continue
		}
		switch state {
		case "claim", "directory_ready":
			add("interrupted_import", asset, rel)
		case "replacing":
			add("interrupted_replacement", asset, rel)
		case "requires_intervention":
			add("publication_intervention", asset, rel)
		case "published":
			out.Published++
			live[id]++
			healthy := true
			if root != nil {
				target, err := root.Readlink(rel)
				switch {
				case errors.Is(err, os.ErrNotExist):
					add("link_missing", asset, rel)
					healthy = false
				case err != nil:
					add("library_unreadable", asset, rel)
					healthy = false
				case target != source:
					add("link_altered", asset, rel)
					healthy = false
				default:
					// The exact expected link is still present.
				}
			} else {
				healthy = false
			}
			linkOK := healthy
			switch note {
			case "sending", "uncertain":
				add("notification_unreconciled", asset, rel)
				healthy = false
			case "intervention":
				add("notification_intervention", asset, rel)
				healthy = false
			case "confirmed":
				if fileID == "" || fileID != mediaFileID {
					add("media_file_mismatch", asset, rel)
					healthy = false
				}
			default: // "delivered" or no notification row
				out.Unconfirmed++
			}
			if healthy {
				out.Healthy++
			}
			if checkSources && linkOK {
				sources = append(sources, sourceCheck{asset, source, rel, healthy})
			}
		default:
			add("publication_intervention", asset, rel)
		}
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	if err := rows.Close(); err != nil {
		return out, err
	}
	// Slow FUSE metadata must not pin the publication mutex or the sole
	// SQLite connection. Source findings describe this journal snapshot.
	m.mu.Unlock()
	locked = false
	for _, check := range sources {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		if !m.Ready() {
			out.Systemic = "mount_changed_during_check"
			out.Healthy = 0
			return out, nil
		}
		if kind := m.sourceHealth(check.source); kind != "" {
			add(kind, check.asset, check.library)
			if check.healthy {
				out.Healthy--
			}
		}
	}
	ids := make([]string, 0, len(live))
	for id, n := range live {
		if n > 1 {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	for _, id := range ids {
		add("duplicate_live_generations", id, "")
	}
	return out, nil
}

func (m *Manager) sourceHealth(path string) string {
	for i, base := range m.roots {
		rel, err := filepath.Rel(base, path)
		if err != nil || !filepath.IsLocal(rel) || rel == "." {
			continue
		}
		root, err := os.OpenRoot(base)
		if err != nil {
			return "source_metadata_unreadable"
		}
		defer root.Close()
		dir, err := root.Lstat(".")
		if err != nil || !os.SameFile(dir, m.rootInfos[i]) {
			return "source_metadata_unreadable"
		}
		info, err := root.Lstat(rel)
		switch {
		case errors.Is(err, os.ErrNotExist):
			return "source_not_visible"
		case err != nil || !info.Mode().IsRegular():
			return "source_metadata_unreadable"
		}
		return ""
	}
	return "source_metadata_unreadable"
}
