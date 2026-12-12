package virtualimport

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestDirectorySealSurvivesRemountButRejectsReplacement(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	p, err := f.manager.Publish(ctx, "movie-7")
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.Lstat(p.LibraryPath)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a VM remount renumbering both parts of the guest
	// directory witness while keeping the backing storage intact.
	if _, err := f.manager.db.ExecContext(ctx, "UPDATE directories SET dev=dev+1, ino=ino+1"); err != nil {
		t.Fatal(err)
	}
	if err := f.manager.Close(); err != nil {
		t.Fatal(err)
	}
	m, err := Open(ctx, filepath.Join(f.data, "imports.sqlite"), f.library, []string{f.root}, f.resolver)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	got, err := m.Publish(ctx, "movie-7")
	if err != nil || got.LibraryPath != p.LibraryPath {
		t.Fatalf("remount continuity: %v", err)
	}
	after, err := os.Lstat(got.LibraryPath)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("link was republished: %v", err)
	}
	dir := filepath.Dir(p.LibraryPath)
	if err := os.Rename(dir, dir+"-original"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(p.SourcePath, p.LibraryPath); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Publish(ctx, "movie-7"); !errors.Is(err, ErrIntervention) {
		t.Fatalf("replacement directory with an exact link was accepted: %v", err)
	}
}

func TestUnsealedRenumberedDirectoryCannotEnroll(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	p, err := f.manager.Publish(ctx, "movie-7")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.manager.db.ExecContext(ctx, "DELETE FROM directory_seals; UPDATE directories SET dev=dev+1, ino=ino+1"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.manager.Publish(ctx, "movie-7"); !errors.Is(err, ErrIntervention) {
		t.Fatalf("legacy renumbered directory accepted: %v", err)
	}
	var count int
	if err := f.manager.db.QueryRowContext(ctx, "SELECT count(*) FROM directory_seals").Scan(&count); err != nil || count != 0 {
		t.Fatalf("created witness for a changed directory: %d %v", count, err)
	}
	if target, err := os.Readlink(p.LibraryPath); err != nil || target != p.SourcePath {
		t.Fatalf("changed the existing link: %v", err)
	}
}

func TestDirectorySealRejectsPermissionDrift(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	p, err := f.manager.Publish(ctx, "movie-7")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(p.LibraryPath)
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, info.Mode().Perm()|0020); err != nil {
		t.Fatal(err)
	}
	if _, err := f.manager.Publish(ctx, "movie-7"); !errors.Is(err, ErrIntervention) {
		t.Fatalf("accepted broadened directory permissions on the same inode: %v", err)
	}
}
