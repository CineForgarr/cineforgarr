package virtualimport

import (
	"context"
	"os"
	"path/filepath"
)

// InspectExisting verifies that one user-selected library symlink points at
// the exact canonical source for a witnessed asset generation. It never
// claims the path, writes a symlink, scans a root or reads the file body.
func (m *Manager) InspectExisting(ctx context.Context, relative, asset string) (string, error) {
	if !filepath.IsLocal(relative) || filepath.Clean(relative) != relative || relative == "." || len(relative) > 512 {
		return "", ErrUnsafePath
	}
	if err := m.verifyRoots(); err != nil {
		return "", err
	}
	root, err := os.OpenRoot(m.root)
	if err != nil {
		return "", ErrIntervention
	}
	defer root.Close()
	witness, err := root.Lstat(".")
	if err != nil || !os.SameFile(witness, m.rootInfo) {
		return "", ErrIntervention
	}
	for directory := filepath.Dir(relative); directory != "."; directory = filepath.Dir(directory) {
		d, err := root.Lstat(directory)
		if err != nil || !d.IsDir() {
			// Do not adopt through directory aliases, even if they resolve
			// inside the same library root.
			return "", ErrUnsafePath
		}
	}
	id, generation, err := splitAssetReference(asset)
	if err != nil {
		return "", ErrIdentity
	}
	s, source, err := m.validate(ctx, id)
	if err != nil {
		return "", err
	}
	if s.Generation != generation {
		return "", ErrIdentity
	}
	target, err := root.Readlink(relative)
	if err != nil || target != source {
		// The conservative initial adopter accepts only absolute exact
		// symlinks. Relative chains and physical media need a separate proof.
		return "", ErrIdentity
	}
	return AssetReference(s), nil
}
