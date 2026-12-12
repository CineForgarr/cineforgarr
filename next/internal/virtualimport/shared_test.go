package virtualimport

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

type verifierFixture struct {
	result VerifyResult
	err    error
	calls  int
}

func (v *verifierFixture) VerifyStorageFile(context.Context, string, string) (VerifyResult, error) {
	v.calls++
	return v.result, v.err
}

func addEpisodeSource(t *testing.T, f *fixtureRoots, id string, gen int, storage, file, folder, stem string) {
	t.Helper()
	path := filepath.Join(f.root, file)
	if _, err := os.Stat(path); err != nil {
		if err := os.WriteFile(path, []byte("synthetic-"+id), 0600); err != nil {
			t.Fatal(err)
		}
	}
	f.resolver.mu.Lock()
	defer f.resolver.mu.Unlock()
	f.resolver.sources[id] = Source{AssetID: id, Generation: gen, StorageFileID: storage, MountID: "fixture-mount", Path: path,
		Name: &PublicationName{Folder: folder, Stem: stem}}
}

const seasonDir = "Fixture Series (2024)/Season 01"

func TestEpisodesShareOwnedSeasonDirectoryAndPreserveUnrelatedFiles(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	addEpisodeSource(t, f, "ep1", 1, "file-1", "e1.mkv", seasonDir, "Fixture Series - S01E01")
	addEpisodeSource(t, f, "ep2", 1, "file-2", "e2.mkv", seasonDir, "Fixture Series - S01E02")
	addEpisodeSource(t, f, "ep3", 1, "file-3", "e3.mkv", seasonDir, "Fixture Series - S01E03")
	if _, err := f.manager.Publish(ctx, "ep1@1"); err != nil {
		t.Fatal(err)
	}
	unrelated := filepath.Join(f.library, filepath.FromSlash(seasonDir), "notes.txt")
	if err := os.WriteFile(unrelated, []byte("operator file"), 0600); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, ref := range []string{"ep2@1", "ep3@1"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = f.manager.Publish(ctx, ref)
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatalf("concurrent shared-directory publication: %v", err)
		}
	}
	entries, err := readPublicationEntries(filepath.Join(f.library, filepath.FromSlash(seasonDir)))
	if err != nil || len(entries) != 4 {
		t.Fatalf("season directory contents: %v %v", entries, err)
	}
	// Idempotent replay of every publication.
	for _, ref := range []string{"ep1@1", "ep2@1", "ep3@1"} {
		if p, err := f.manager.Publish(ctx, ref); err != nil || p.State != "published" {
			t.Fatalf("replay %s: %+v %v", ref, p, err)
		}
	}
	dirs, err := f.manager.OwnedDirectories(ctx)
	if err != nil || len(dirs) != 2 {
		t.Fatalf("owned directories: %v %v", dirs, err)
	}
	if err := f.manager.Retire(ctx, "ep2@1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(f.library, filepath.FromSlash(seasonDir), "Fixture Series - S01E02.mkv")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("retired link still present: %v", err)
	}
	for _, keep := range []string{unrelated, filepath.Join(f.root, "e2.mkv"), filepath.Join(f.library, filepath.FromSlash(seasonDir), "Fixture Series - S01E01.mkv")} {
		if _, err := os.Lstat(keep); err != nil {
			t.Fatalf("retirement removed %s: %v", keep, err)
		}
	}
	// Retirement never removes the shared directory, and a new episode can still join it.
	addEpisodeSource(t, f, "ep4", 1, "file-4", "e4.mkv", seasonDir, "Fixture Series - S01E04")
	if _, err := f.manager.Publish(ctx, "ep4@1"); err != nil {
		t.Fatal(err)
	}
}

func TestUnownedOrSwappedDirectoryIsNeverAdopted(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	if err := os.MkdirAll(filepath.Join(f.library, "Foreign Series"), 0700); err != nil {
		t.Fatal(err)
	}
	addEpisodeSource(t, f, "foreign", 1, "file-f", "f.mkv", "Foreign Series/Season 01", "Foreign - S01E01")
	if _, err := f.manager.Publish(ctx, "foreign@1"); !errors.Is(err, ErrCollision) {
		t.Fatalf("pre-existing unowned directory adopted: %v", err)
	}
	addEpisodeSource(t, f, "ep1", 1, "file-1", "e1.mkv", seasonDir, "Fixture Series - S01E01")
	if _, err := f.manager.Publish(ctx, "ep1@1"); err != nil {
		t.Fatal(err)
	}
	season := filepath.Join(f.library, filepath.FromSlash(seasonDir))
	if err := os.Rename(season, season+".moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(season, 0700); err != nil {
		t.Fatal(err)
	}
	addEpisodeSource(t, f, "ep2", 1, "file-2", "e2.mkv", seasonDir, "Fixture Series - S01E02")
	if _, err := f.manager.Publish(ctx, "ep2@1"); !errors.Is(err, ErrIntervention) {
		t.Fatalf("swapped owned directory accepted: %v", err)
	}
}

func TestClaimedEmptyDirectoryRecoversAfterCrash(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	if _, err := f.manager.db.ExecContext(ctx, "INSERT INTO directories(relative,state,created_at) VALUES('Crash Series','claim',0)"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(f.library, "Crash Series"), 0750); err != nil {
		t.Fatal(err)
	}
	addEpisodeSource(t, f, "c1", 1, "file-c", "c.mkv", "Crash Series", "Crash - S01E01")
	if _, err := f.manager.Publish(ctx, "c1@1"); err != nil {
		t.Fatalf("empty claimed directory not recovered: %v", err)
	}
}

func TestVerifiedAtomicSwapReplacementAndRestart(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	addEpisodeSource(t, f, "ep1-web", 1, "file-web", "web.mkv", seasonDir, "Fixture Series - S01E01")
	old, err := f.manager.Publish(ctx, "ep1-web@1")
	if err != nil {
		t.Fatal(err)
	}
	addEpisodeSource(t, f, "ep1-bluray", 1, "file-bluray", "bluray.mkv", seasonDir, "Fixture Series - S01E01")
	if _, err := f.manager.Replace(ctx, "ep1-web@1", "ep1-bluray@1"); !errors.Is(err, ErrEvidenceRequired) {
		t.Fatalf("unverified replacement switched: %v", err)
	}
	failing := &verifierFixture{result: VerifyResult{Verified: false}}
	if err := f.manager.VerifyCandidate(ctx, "ep1-bluray@1", failing); !errors.Is(err, ErrEvidenceRequired) {
		t.Fatalf("failed verification accepted: %v", err)
	}
	if target, _ := os.Readlink(old.LibraryPath); target != old.SourcePath {
		t.Fatal("failed verification changed the active link")
	}
	good := &verifierFixture{result: VerifyResult{Verified: true, SampledBytes: 4096}}
	if err := f.manager.VerifyCandidate(ctx, "ep1-bluray@1", good); err != nil {
		t.Fatal(err)
	}
	f.manager.afterLink = func() error { return errors.New("simulated crash after rename") }
	if _, err := f.manager.Replace(ctx, "ep1-web@1", "ep1-bluray@1"); err == nil {
		t.Fatal("expected simulated crash")
	}
	f.manager.afterLink = nil
	next, err := f.manager.Replace(ctx, "ep1-web@1", "ep1-bluray@1")
	if err != nil || next.State != "published" || next.LibraryPath != old.LibraryPath {
		t.Fatalf("resume swap: %+v %v", next, err)
	}
	if target, _ := os.Readlink(old.LibraryPath); target != next.SourcePath {
		t.Fatalf("active link target %q", target)
	}
	prior, _ := f.manager.Get(ctx, "ep1-web", 1)
	if prior.State != "superseded" {
		t.Fatalf("old publication state %q", prior.State)
	}
	if _, err := os.Stat(filepath.Join(f.root, "web.mkv")); err != nil {
		t.Fatal("replacement deleted the previous source media")
	}
	entries, _ := readPublicationEntries(filepath.Dir(old.LibraryPath))
	if len(entries) != 1 {
		t.Fatalf("staging residue: %v", entries)
	}
	if again, err := f.manager.Replace(ctx, "ep1-web@1", "ep1-bluray@1"); err != nil || again.State != "published" {
		t.Fatalf("replay completed replacement: %+v %v", again, err)
	}
}

func TestReplacementRefusesTamperedLinkAndAbandonPreservesOriginal(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	addEpisodeSource(t, f, "ep1-web", 1, "file-web", "web.mkv", seasonDir, "Fixture Series - S01E01")
	old, err := f.manager.Publish(ctx, "ep1-web@1")
	if err != nil {
		t.Fatal(err)
	}
	addEpisodeSource(t, f, "ep1-new", 1, "file-new", "new.mkv", seasonDir, "Fixture Series - S01E01")
	if err := f.manager.VerifyCandidate(ctx, "ep1-new@1", &verifierFixture{result: VerifyResult{Verified: true, SampledBytes: 1}}); err != nil {
		t.Fatal(err)
	}
	// Stage, then simulate the new source disappearing before the swap is finished.
	f.manager.beforeLink = func(string) {
		f.resolver.mu.Lock()
		f.resolver.errors["ep1-new"] = ErrAssetUnavailable
		f.resolver.mu.Unlock()
	}
	if _, err := f.manager.Replace(ctx, "ep1-web@1", "ep1-new@1"); err != nil {
		t.Fatalf("swap with source vanishing after staging: %v", err)
	}
	f.manager.beforeLink = nil
	// The previous step completed; now exercise abandonment on a fresh staged replacement.
	addEpisodeSource(t, f, "ep1-third", 1, "file-third", "third.mkv", seasonDir, "Fixture Series - S01E01")
	if err := f.manager.VerifyCandidate(ctx, "ep1-third@1", &verifierFixture{result: VerifyResult{Verified: true, SampledBytes: 1}}); err != nil {
		t.Fatal(err)
	}
	f.manager.afterLink = nil
	f.manager.beforeLink = func(path string) {
		// An operator replaced the active link with their own file mid-flight.
		os.Remove(path)
		os.WriteFile(path, []byte("operator"), 0600)
	}
	if _, err := f.manager.Replace(ctx, "ep1-new@1", "ep1-third@1"); !errors.Is(err, ErrIntervention) {
		t.Fatalf("tampered link replaced: %v", err)
	}
	f.manager.beforeLink = nil
	if data, err := os.ReadFile(old.LibraryPath); err != nil || string(data) != "operator" {
		t.Fatalf("operator file clobbered: %q %v", data, err)
	}
	if err := f.manager.AbandonReplacement(ctx, "ep1-third@1"); err != nil {
		t.Fatal(err)
	}
	entries, _ := readPublicationEntries(filepath.Dir(old.LibraryPath))
	if len(entries) != 1 {
		t.Fatalf("abandon left staging residue: %v", entries)
	}
}

func TestSideBySidePathMismatchRequiresExplicitRetire(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	addEpisodeSource(t, f, "ep1-mp4", 1, "file-mp4", "old.mp4", seasonDir, "Fixture Series - S01E01")
	if _, err := f.manager.Publish(ctx, "ep1-mp4@1"); err != nil {
		t.Fatal(err)
	}
	addEpisodeSource(t, f, "ep1-mkv", 1, "file-mkv", "new.mkv", seasonDir, "Fixture Series - S01E01")
	f.manager.VerifyCandidate(ctx, "ep1-mkv@1", &verifierFixture{result: VerifyResult{Verified: true, SampledBytes: 1}})
	if _, err := f.manager.Replace(ctx, "ep1-mp4@1", "ep1-mkv@1"); !errors.Is(err, ErrPathMismatch) {
		t.Fatalf("path mismatch: %v", err)
	}
	if _, err := f.manager.Publish(ctx, "ep1-mkv@1"); err != nil {
		t.Fatal(err)
	}
	if err := f.manager.Retire(ctx, "ep1-mp4@1"); err != nil {
		t.Fatal(err)
	}
	entries, _ := readPublicationEntries(filepath.Join(f.library, filepath.FromSlash(seasonDir)))
	if len(entries) != 1 || entries[0].Name() != "Fixture Series - S01E01.mkv" {
		t.Fatalf("side-by-side result: %v", entries)
	}
}

func TestImportSchemaV1MigratesWithoutLosingPublications(t *testing.T) {
	base := t.TempDir()
	for _, d := range []string{"virtual", "library", "data"} {
		os.Mkdir(filepath.Join(base, d), 0700)
	}
	dbPath := filepath.Join(base, "data", "imports.sqlite")
	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`CREATE TABLE publications(asset_id TEXT NOT NULL, generation INTEGER NOT NULL, source_identity TEXT NOT NULL,
		source_path TEXT NOT NULL, library_path TEXT NOT NULL UNIQUE, state TEXT NOT NULL,
		media_file_id TEXT NOT NULL DEFAULT '', PRIMARY KEY(asset_id,generation));
		CREATE TABLE notifications(asset_id TEXT NOT NULL, generation INTEGER NOT NULL, state TEXT NOT NULL,
		file_id TEXT NOT NULL DEFAULT '', PRIMARY KEY(asset_id,generation),
		FOREIGN KEY(asset_id,generation) REFERENCES publications(asset_id,generation));
		INSERT INTO publications VALUES('legacy',1,'m/f','/s','/l','published','');
		INSERT INTO notifications VALUES('legacy',1,'delivered','');`); err != nil {
		t.Fatal(err)
	}
	raw.Close()
	m, err := Open(context.Background(), dbPath, filepath.Join(base, "library"), []string{filepath.Join(base, "virtual")}, &fixtureResolver{sources: map[string]Source{}})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	p, err := m.Get(context.Background(), "legacy", 1)
	if err != nil || p.State != "published" || p.LibraryPath != "/l" {
		t.Fatalf("legacy publication: %+v %v", p, err)
	}
	var v, notes int
	m.db.QueryRow("PRAGMA user_version").Scan(&v)
	m.db.QueryRow("SELECT count(*) FROM notifications").Scan(&notes)
	if v != 2 || notes != 1 {
		t.Fatalf("schema version %d notifications %d", v, notes)
	}
}
