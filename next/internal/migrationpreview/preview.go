// Package migrationpreview produces in-memory, read-only migration advice.
// It never scans disk, adopts a path, or performs a filesystem operation.
package migrationpreview

import (
	"errors"
	"path/filepath"
	"strings"
)

type Candidate struct {
	TMDBID         int64
	RelativePath   string
	SourceIdentity string
	Generation     int
}
type Existing struct {
	RelativePath   string
	SourceIdentity string
	Managed        bool
}
type Decision string

const (
	WouldImport    Decision = "would_import"
	AlreadyManaged Decision = "already_managed"
	Conflict       Decision = "conflict"
)

type Row struct {
	Candidate        Candidate
	Decision         Decision
	Reason           string
	FilesystemAction string
}

func safeRelative(root, path string) (string, error) {
	if filepath.IsAbs(path) || strings.TrimSpace(path) == "" {
		return "", errors.New("path must be relative")
	}
	clean := filepath.Clean(path)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", errors.New("path escapes library root")
	}
	joined := filepath.Join(root, clean)
	rel, err := filepath.Rel(root, joined)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", errors.New("path escapes library root")
	}
	return filepath.ToSlash(rel), nil
}

// Preview compares caller-supplied snapshots only. It performs no reads or
// writes; every row explicitly carries FilesystemAction="none".
func Preview(root string, candidates []Candidate, existing []Existing) ([]Row, error) {
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	rootAbs = filepath.Clean(rootAbs)
	byPath := map[string][]Existing{}
	bySource := map[string][]Existing{}
	for _, x := range existing {
		p, e := safeRelative(rootAbs, x.RelativePath)
		if e != nil {
			return nil, e
		}
		x.RelativePath = p
		byPath[p] = append(byPath[p], x)
		if x.SourceIdentity != "" {
			bySource[x.SourceIdentity] = append(bySource[x.SourceIdentity], x)
		}
	}
	rows := make([]Row, 0, len(candidates))
	seenIDs := map[int64]bool{}
	seenPaths := map[string]bool{}
	for _, c := range candidates {
		row := Row{Candidate: c, Decision: Conflict, FilesystemAction: "none"}
		path, e := safeRelative(rootAbs, c.RelativePath)
		if e != nil || c.TMDBID < 1 || c.Generation < 1 || strings.TrimSpace(c.SourceIdentity) == "" {
			row.Reason = "invalid identity or unsafe target path"
			rows = append(rows, row)
			continue
		}
		row.Candidate.RelativePath = path
		switch {
		case seenIDs[c.TMDBID]:
			row.Reason = "duplicate movie identity in preview input"
		case seenPaths[path]:
			row.Reason = "duplicate target path in preview input"
		case len(byPath[path]) > 1:
			row.Reason = "ambiguous existing path"
		case len(byPath[path]) == 1:
			if byPath[path][0].Managed && byPath[path][0].SourceIdentity == c.SourceIdentity {
				row.Decision = AlreadyManaged
				row.Reason = "exact app-owned identity already exists"
			} else {
				row.Reason = "target path is occupied by a different or unowned asset"
			}
		case len(bySource[c.SourceIdentity]) > 0:
			if len(bySource[c.SourceIdentity]) == 1 && bySource[c.SourceIdentity][0].Managed {
				row.Decision = AlreadyManaged
				row.Reason = "exact app-owned source identity already exists at another path"
			} else {
				row.Reason = "source identity is ambiguous or unowned"
			}
		default:
			row.Decision = WouldImport
			row.Reason = "no collision in supplied snapshot"
		}
		seenIDs[c.TMDBID] = true
		seenPaths[path] = true
		rows = append(rows, row)
	}
	return rows, nil
}
