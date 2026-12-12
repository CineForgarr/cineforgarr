package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cineforgarr/cineforgarr/next/internal/operatorflow"
)

func TestValidateLiveRootsRequiresDifferentOriginsAndCanonicalDirectories(t *testing.T) {
	makeRoot := func(root, origin string) liveRuntime {
		dir := t.TempDir()
		return liveRuntime{sabOrigin: origin, cfg: operatorflow.LiveConfig{Root: root, LibraryDir: dir, StorageLocal: dir, MountProbe: dir}}
	}
	a, b := makeRoot("first", "one:443"), makeRoot("second", "two:443")
	if err := validateLiveRoots([]liveRuntime{a, b}); err != nil {
		t.Fatal(err)
	}
	bad := b
	bad.sabOrigin = a.sabOrigin
	if err := validateLiveRoots([]liveRuntime{a, bad}); err == nil {
		t.Fatal("shared backend accepted")
	}
	bad = b
	bad.cfg.StorageLocal = filepath.Join(t.TempDir(), "same-mount")
	if err := os.Symlink(a.cfg.StorageLocal, bad.cfg.StorageLocal); err != nil {
		t.Fatal(err)
	}
	if err := validateLiveRoots([]liveRuntime{a, bad}); err == nil {
		t.Fatal("aliased root accepted")
	}
}
