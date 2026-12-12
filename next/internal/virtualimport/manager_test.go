package virtualimport

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/silo"
	"github.com/cineforgarr/cineforgarr/next/internal/subtitles"
)

type fixtureResolver struct {
	mu      sync.Mutex
	sources map[string]Source
	errors  map[string]error
}

func (r *fixtureResolver) Resolve(_ context.Context, id string) (Source, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if e := r.errors[id]; e != nil {
		return Source{}, e
	}
	s, ok := r.sources[id]
	if !ok {
		return Source{}, ErrAssetUnavailable
	}
	return s, nil
}

type fixtureRoots struct {
	root, library, data string
	resolver            *fixtureResolver
	manager             *Manager
}

func setup(t *testing.T) *fixtureRoots {
	t.Helper()
	base := t.TempDir()
	source := filepath.Join(base, "virtual")
	library := filepath.Join(base, "library")
	data := filepath.Join(base, "app-data")
	for _, p := range []string{source, library, data} {
		if err := os.Mkdir(p, 0700); err != nil {
			t.Fatal(err)
		}
	}
	media := filepath.Join(source, "fixture.mkv")
	if err := os.WriteFile(media, []byte("synthetic-metadata-fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	r := &fixtureResolver{sources: map[string]Source{"movie-7": {AssetID: "movie-7", Generation: 1, StorageFileID: "backend-file-a", MountID: "fixture-mount", Path: media}}, errors: map[string]error{}}
	m, err := Open(context.Background(), filepath.Join(data, "imports.sqlite"), library, []string{source}, r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	return &fixtureRoots{root: source, library: library, data: data, resolver: r, manager: m}
}

func TestSubtitleChecksOnlyOwnedExactSidecars(t *testing.T) {
	f := setup(t)
	pub, err := f.manager.Publish(t.Context(), "movie-7")
	if err != nil {
		t.Fatal(err)
	}
	p := subtitles.Profile{Languages: []string{"en"}, Forced: subtitles.ForcedOnly, SDH: subtitles.SDHAllow}
	read := func(want subtitles.State) SubtitleCheck {
		t.Helper()
		rows, err := f.manager.SubtitleChecks(t.Context(), "movie-7@1", p)
		if err != nil || len(rows) != 1 || rows[0].State != want {
			t.Fatalf("inventory: %+v %v (want %s)", rows, err, want)
		}
		return rows[0]
	}
	p.IncludeEmbedded = true
	read(subtitles.Unobserved)
	p.IncludeEmbedded = false
	missing := read(subtitles.Missing)
	path := filepath.Join(f.manager.root, missing.PlannedPath)
	if !filepath.IsLocal(missing.PlannedPath) || filepath.Dir(path) != filepath.Dir(pub.LibraryPath) {
		t.Fatalf("unsafe plan %+v", missing)
	}
	if err := os.Symlink(pub.SourcePath, path); err != nil {
		t.Fatal(err)
	}
	if row := read(subtitles.Unobserved); row.PlannedPath != "" {
		t.Fatalf("offered to overwrite symlink: %+v", row)
	}
	p.Languages = []string{"fr"}
	plan := read(subtitles.Missing)
	if err := os.WriteFile(filepath.Join(f.library, plan.PlannedPath), []byte("fixture subtitle"), 0600); err != nil {
		t.Fatal(err)
	}
	read(subtitles.Present)
}

func TestRetireWillNotUnlinkFromAnUnownedReplacementDirectory(t *testing.T) {
	f := setup(t)
	pub, err := f.manager.Publish(t.Context(), "movie-7")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(pub.LibraryPath)
	moved := dir + "-owned"
	if err := os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(pub.SourcePath, pub.LibraryPath); err != nil {
		t.Fatal(err)
	}
	if err := f.manager.Retire(t.Context(), "movie-7@1"); !errors.Is(err, ErrIntervention) {
		t.Fatalf("unowned replacement directory was not rejected: %v", err)
	}
	if link, err := os.Readlink(pub.LibraryPath); err != nil || link != pub.SourcePath {
		t.Fatalf("unowned link modified: %q %v", link, err)
	}
	if link, err := os.Readlink(filepath.Join(moved, filepath.Base(pub.LibraryPath))); err != nil || link != pub.SourcePath {
		t.Fatalf("original link modified: %q %v", link, err)
	}
}

// Count visible assets and incidental files separately from the one
// documented witness. Unexpected staging files are still counted.
func readPublicationEntries(dir string) ([]fs.DirEntry, error) {
	entries, err := os.ReadDir(dir)
	out := entries[:0]
	for _, e := range entries {
		if e.Name() != sealName {
			out = append(out, e)
		}
	}
	return out, err
}

func TestRecoverPublicationRequiresOwnedDirectoryAndIsIdempotent(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	p, err := f.manager.Publish(ctx, "movie-7")
	if err != nil {
		t.Fatal(err)
	}
	s := f.resolver.sources["movie-7"]
	f.manager.mark(ctx, s, "requires_intervention")
	old := filepath.Dir(p.LibraryPath)
	moved := old + "-fixture-original"
	if err := os.Rename(old, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(old, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(p.SourcePath, p.LibraryPath); err != nil {
		t.Fatal(err)
	}
	if ok, err := f.manager.RecoverPublication(ctx, "movie-7@1"); ok || !errors.Is(err, ErrIntervention) {
		t.Fatalf("adopted a replacement directory: %v %v", ok, err)
	}
	if err := os.Rename(old, old+"-fixture-replacement"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(moved, old); err != nil {
		t.Fatal(err)
	}
	before, err := os.Lstat(p.LibraryPath)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := f.manager.RecoverPublication(ctx, "movie-7@1"); !ok || err != nil {
		t.Fatalf("original publication did not recover: %v %v", ok, err)
	}
	// Reopen after interruption between the publication and acquisition
	// journals. Replaying the still-held batch must not touch the link.
	if err := f.manager.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, filepath.Join(f.data, "imports.sqlite"), f.library, []string{f.root}, f.resolver)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if ok, err := reopened.RecoverPublication(ctx, "movie-7@1"); ok || err != nil {
		t.Fatalf("repeated recovery mutated the journal: %v %v", ok, err)
	}
	after, err := os.Lstat(p.LibraryPath)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("recovery replaced the existing link: %v", err)
	}
}

func TestNoCopyAtomicNoClobberAndIdempotentPublication(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	p, err := f.manager.Publish(ctx, "movie-7")
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(p.LibraryPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatal("library target is not a symlink; physical copy is prohibited")
	}
	target, err := os.Readlink(p.LibraryPath)
	canonicalSource, canonicalErr := filepath.EvalSymlinks(filepath.Join(f.root, "fixture.mkv"))
	if err != nil || canonicalErr != nil || target != canonicalSource {
		t.Fatalf("link=%q err=%v", target, err)
	}
	source, err := os.ReadFile(target)
	if err != nil || string(source) != "synthetic-metadata-fixture" {
		t.Fatalf("source changed: %q %v", source, err)
	}
	again, err := f.manager.Publish(ctx, "movie-7")
	if err != nil || again.LibraryPath != p.LibraryPath || again.State != "published" {
		t.Fatalf("repeat=%+v %v", again, err)
	}
	entries, err := readPublicationEntries(filepath.Dir(p.LibraryPath))
	if err != nil || len(entries) != 1 {
		t.Fatalf("unexpected generated entries=%v err=%v", entries, err)
	}
}

func TestPublicationTreatsARegularFileAsDurableCollisionAfterRestart(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	crash := errors.New("fixture interruption")
	f.manager.afterLink = func() error { return crash }
	p, err := f.manager.Publish(ctx, "movie-7")
	if !errors.Is(err, crash) || p.State != "directory_ready" {
		t.Fatalf("expected interrupted publication: %+v %v", p, err)
	}
	if err := os.Rename(p.LibraryPath, p.LibraryPath+".fixture-link"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.LibraryPath, []byte("fixture operator file"), 0600); err != nil {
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
	if _, err := m.Publish(ctx, "movie-7"); !errors.Is(err, ErrCollision) {
		t.Fatalf("regular-file occupant was not reported as a collision: %v", err)
	}
	if got, err := m.Get(ctx, "movie-7", 1); err != nil || got.State != "requires_intervention" {
		t.Fatalf("collision not held in journal: %+v %v", got, err)
	}
	if ok, err := m.RecoverPublication(ctx, "movie-7@1"); ok || !errors.Is(err, ErrIntervention) {
		t.Fatalf("recovery adopted an operator file: %v %v", ok, err)
	}
	if got, err := os.ReadFile(p.LibraryPath); err != nil || string(got) != "fixture operator file" {
		t.Fatalf("file changed: %q %v", got, err)
	}
}

func TestPublicationRejectsUnsafeNamesAndDirectoryReplacement(t *testing.T) {
	ctx := context.Background()
	f := setup(t)
	s := f.resolver.sources["movie-7"]
	s.Name = &PublicationName{Folder: "../escape", Stem: "film"}
	f.resolver.sources["movie-7"] = s
	if _, err := f.manager.Publish(ctx, "movie-7"); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("unsafe basename: %v", err)
	}
	s.Name = &PublicationName{Folder: "Catalog folder", Stem: "Catalog file"}
	f.resolver.sources["movie-7"] = s
	outside := t.TempDir()
	f.manager.beforeLink = func(p string) {
		dir := filepath.Dir(p)
		if err := os.Rename(dir, dir+"-moved"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, dir); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.manager.Publish(ctx, "movie-7"); !errors.Is(err, ErrIntervention) {
		t.Fatalf("directory replacement: %v", err)
	}
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
		t.Fatalf("publication reached unapproved directory: %v %v", entries, err)
	}
}

func TestRejectsWrongIdentityTraversalAndMountOutageWithoutDeletingLink(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	if _, err := f.manager.Publish(ctx, "movie-7"); err != nil {
		t.Fatal(err)
	}
	f.resolver.mu.Lock()
	s := f.resolver.sources["movie-7"]
	s.AssetID = "movie-other"
	f.resolver.sources["movie-7"] = s
	f.resolver.mu.Unlock()
	if _, err := f.manager.Publish(ctx, "movie-7"); !errors.Is(err, ErrIdentity) {
		t.Fatalf("wrong identity: %v", err)
	}
	f.resolver.mu.Lock()
	s = f.resolver.sources["movie-7"]
	s.AssetID = "movie-7"
	s.Path = filepath.Join(f.root, "..", "escape.mkv")
	f.resolver.sources["movie-7"] = s
	f.resolver.mu.Unlock()
	if _, err := f.manager.Publish(ctx, "movie-7"); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("traversal: %v", err)
	}
	f.resolver.mu.Lock()
	s = f.resolver.sources["movie-7"]
	s.Path = filepath.Join(f.root, "fixture.mkv")
	f.resolver.sources["movie-7"] = s
	f.resolver.errors["movie-7"] = ErrMountUnavailable
	f.resolver.mu.Unlock()
	p, err := f.manager.Get(ctx, "movie-7", 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.manager.Publish(ctx, "movie-7"); !errors.Is(err, ErrMountUnavailable) {
		t.Fatalf("mount outage: %v", err)
	}
	info, err := os.Lstat(p.LibraryPath)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("published link removed during outage: %v %v", info, err)
	}
	stored, err := f.manager.Get(ctx, "movie-7", 1)
	if err != nil || stored.State != "published" {
		t.Fatalf("outage changed publication: %+v %v", stored, err)
	}
}

func TestExistingUserPathAndRacingWriterAreNeverOverwrittenOrAdopted(t *testing.T) {
	ctx := context.Background()
	f := setup(t)
	s := f.resolver.sources["movie-7"]
	dest := pathFor(f.library, s, filepath.Join(f.root, "fixture.mkv"))
	if err := os.Mkdir(filepath.Dir(dest), 0750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dest, []byte("protected user file"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.manager.Publish(ctx, "movie-7"); !errors.Is(err, ErrCollision) {
		t.Fatalf("existing target: %v", err)
	}
	b, err := os.ReadFile(dest)
	if err != nil || string(b) != "protected user file" {
		t.Fatalf("user file changed: %q %v", b, err)
	}

	f2 := setup(t)
	f2.manager.beforeLink = func(path string) {
		if err := os.WriteFile(path, []byte("racing user file"), 0600); err != nil {
			t.Error(err)
		}
	}
	if _, err := f2.manager.Publish(ctx, "movie-7"); !errors.Is(err, ErrCollision) {
		t.Fatalf("race result: %v", err)
	}
	path := pathFor(f2.library, f2.resolver.sources["movie-7"], filepath.Join(f2.root, "fixture.mkv"))
	b, err = os.ReadFile(path)
	if err != nil || string(b) != "racing user file" {
		t.Fatalf("racing user file changed: %q %v", b, err)
	}
	p, err := f2.manager.Get(ctx, "movie-7", 1)
	if err != nil || p.State != "requires_intervention" {
		t.Fatalf("race not quarantined: %+v %v", p, err)
	}
}

func TestCrashAfterLinkIsReconciledAndConcurrentPublishIsIdempotent(t *testing.T) {
	ctx := context.Background()
	f := setup(t)
	f.manager.afterLink = func() error { return errors.New("synthetic process interruption") }
	if _, err := f.manager.Publish(ctx, "movie-7"); err == nil {
		t.Fatal("expected interruption")
	}
	p, err := f.manager.Get(ctx, "movie-7", 1)
	if err != nil || p.State != "directory_ready" {
		t.Fatalf("interrupted record=%+v %v", p, err)
	}
	if err = f.manager.Close(); err != nil {
		t.Fatal(err)
	}
	m, err := Open(ctx, filepath.Join(f.data, "imports.sqlite"), f.library, []string{f.root}, f.resolver)
	if err != nil {
		t.Fatal(err)
	}
	f.manager = m
	t.Cleanup(func() { _ = m.Close() })
	p, err = m.Publish(ctx, "movie-7")
	if err != nil || p.State != "published" {
		t.Fatalf("recovered=%+v %v", p, err)
	}
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			if _, e := m.Publish(ctx, "movie-7"); e != nil {
				t.Error(e)
			}
		})
	}
	wg.Wait()
}

func TestGenerationsRemainSeparateUntilAccessibleEvidence(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	old, err := f.manager.Publish(ctx, "movie-7")
	if err != nil {
		t.Fatal(err)
	}
	s := f.resolver.sources["movie-7"]
	s.Generation = 2
	s.StorageFileID = "backend-file-b"
	f.resolver.mu.Lock()
	f.resolver.sources["movie-7"] = s
	f.resolver.mu.Unlock()
	next, err := f.manager.Publish(ctx, "movie-7")
	if err != nil {
		t.Fatal(err)
	}
	if old.LibraryPath == next.LibraryPath {
		t.Fatal("generations share a link path")
	}
	if err = f.manager.VerifiedSupersede(ctx, "movie-7", 1, 2); !errors.Is(err, ErrEvidenceRequired) {
		t.Fatalf("replacement without persisted evidence accepted: %v", err)
	}
	server := &silo.Fixture{Caps: silo.Capabilities{Catalog: true, Accessible: true}, Files: []silo.File{{ID: "new-file", Path: next.LibraryPath}}, Observations: map[string]acquire.Evidence{
		"new-file|verified_asset_read": {Kind: acquire.AssetRead, Asset: "movie-7@2", Bytes: 1},
	}}
	coordinator, err := NewCoordinator(f.manager, server)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = coordinator.Observe(ctx, "movie-7@2", acquire.Catalog); err != nil {
		t.Fatal(err)
	}
	if _, err = coordinator.Observe(ctx, "movie-7@2", acquire.AssetRead); err != nil {
		t.Fatal(err)
	}
	if err = f.manager.VerifiedSupersede(ctx, "movie-7", 1, 2); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Lstat(old.LibraryPath); err != nil {
		t.Fatalf("old generation was removed: %v", err)
	}
	if p, err := f.manager.Get(ctx, "movie-7", 1); err != nil || p.State != "superseded" {
		t.Fatalf("old state=%+v %v", p, err)
	}
}

func TestSiloCapabilityLostResponseReconciliationAndEvidence(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	p, err := f.manager.Publish(ctx, "movie-7")
	if err != nil {
		t.Fatal(err)
	}
	ref := AssetReference(f.resolver.sources["movie-7"])
	server := &silo.Fixture{Caps: silo.Capabilities{Autoscan: true, Catalog: true, Accessible: true, PlaybackProgress: true},
		Observations: map[string]acquire.Evidence{}, LoseNextNotifyResponse: true}
	c, err := NewCoordinator(f.manager, server)
	if err != nil {
		t.Fatal(err)
	}
	if err = c.Notify(ctx, ref); err == nil {
		t.Fatal("lost response was not surfaced as uncertain")
	}
	if server.NotifyCalls != 1 {
		t.Fatalf("notify calls=%d", server.NotifyCalls)
	}
	if err = c.Notify(ctx, ref); err != nil {
		t.Fatalf("lost-response reconciliation: %v", err)
	}
	if server.NotifyCalls != 1 || server.FindCalls != 1 {
		t.Fatalf("unsafe Silo resend: notify=%d find=%d", server.NotifyCalls, server.FindCalls)
	}
	pub, err := f.manager.Get(ctx, "movie-7", 1)
	if err != nil || pub.MediaServerFileID != "fixture-file-1" {
		t.Fatalf("file identity not persisted: %+v %v", pub, err)
	}
	e, err := c.Observe(ctx, ref, acquire.Catalog)
	if err != nil || e.Kind != acquire.Catalog || e.Asset != ref {
		t.Fatalf("catalog evidence=%+v %v", e, err)
	}
	httpOnly := acquire.Evidence{Kind: acquire.HTTP, Asset: ref, Bytes: 1024, DecodedMS: 60000}
	server.Observations["fixture-file-1|"+string(acquire.AssetRead)] = httpOnly
	e, err = c.Observe(ctx, ref, acquire.AssetRead)
	if err != nil || e.Kind != acquire.HTTP {
		t.Fatalf("fixture evidence=%+v %v", e, err)
	}
	if _, ok := os.Stat(p.LibraryPath); ok != nil {
		t.Fatal(ok)
	}
	if !c.Supports(acquire.Decoded) {
		t.Fatal("declared playback capability not surfaced")
	}
}

func TestSiloUnsupportedOrUnresolvedDeliveryRequiresInterventionWithoutResend(t *testing.T) {
	ctx := context.Background()
	f := setup(t)
	_, err := f.manager.Publish(ctx, "movie-7")
	if err != nil {
		t.Fatal(err)
	}
	ref := AssetReference(f.resolver.sources["movie-7"])
	unsupported := &silo.Fixture{Caps: silo.Capabilities{}}
	c, _ := NewCoordinator(f.manager, unsupported)
	err = c.Notify(ctx, ref)
	var fault *acquire.Fault
	if !errors.As(err, &fault) || fault.Class != acquire.Contract || unsupported.NotifyCalls != 0 {
		t.Fatalf("unsupported response err=%v calls=%d", err, unsupported.NotifyCalls)
	}

	f2 := setup(t)
	_, err = f2.manager.Publish(ctx, "movie-7")
	if err != nil {
		t.Fatal(err)
	}
	ref = AssetReference(f2.resolver.sources["movie-7"])
	server := &silo.Fixture{Caps: silo.Capabilities{Autoscan: true, Catalog: true}, LoseNextNotifyResponse: true}
	c, _ = NewCoordinator(f2.manager, server)
	if err = c.Notify(ctx, ref); err == nil {
		t.Fatal("expected uncertain response")
	}
	server.Files = nil
	err = c.Notify(ctx, ref)
	if !errors.As(err, &fault) || fault.Class != acquire.Contract || server.NotifyCalls != 1 {
		t.Fatalf("missing receipt was replayed or accepted: %v calls=%d", err, server.NotifyCalls)
	}
	var state string
	if e := f2.manager.db.QueryRowContext(ctx, "SELECT state FROM notifications").Scan(&state); e != nil || state != "intervention" {
		t.Fatalf("notification state=%q %v", state, e)
	}
}

// InfiniDysk exposes named entries that symlink into an extensionless,
// content-addressed .ids tree. Publication must take the media type from the
// logical name, keep the link on the stable target, and still refuse a target
// whose own extension disagrees.
func TestPublicationAcceptsExtensionlessContentAddressedTarget(t *testing.T) {
	ctx := context.Background()
	f := setup(t)
	ids := filepath.Join(f.root, ".ids", "0", "1")
	if err := os.MkdirAll(ids, 0700); err != nil {
		t.Fatal(err)
	}
	blob := filepath.Join(ids, "01a253be-ec37-7115-8809-5765f9179e18")
	if err := os.WriteFile(blob, []byte("synthetic-content-addressed"), 0600); err != nil {
		t.Fatal(err)
	}
	named := filepath.Join(f.root, "completed", "Feature.(2010).720p.mp4")
	if err := os.MkdirAll(filepath.Dir(named), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(blob, named); err != nil {
		t.Fatal(err)
	}
	s := Source{AssetID: "movie-8", Generation: 1, StorageFileID: "ids-blob", MountID: "fixture-mount", Path: named,
		Name: &PublicationName{Folder: "movies/Feature (2010) {tmdb-8}", Stem: "Feature (2010) {tmdb-8}"}}
	f.resolver.sources["movie-8"] = s
	p, err := f.manager.Publish(ctx, "movie-8")
	if err != nil {
		t.Fatalf("publish extensionless target: %v", err)
	}
	if filepath.Base(p.LibraryPath) != "Feature (2010) {tmdb-8}.mp4" {
		t.Fatalf("library name %q", p.LibraryPath)
	}
	canonical, _ := filepath.EvalSymlinks(blob)
	if target, err := os.Readlink(p.LibraryPath); err != nil || target != canonical {
		t.Fatalf("link=%q err=%v", target, err)
	}

	wrong := filepath.Join(ids, "other.avi")
	if err := os.WriteFile(wrong, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	mislabeled := filepath.Join(f.root, "completed", "Other.mkv")
	if err := os.Symlink(wrong, mislabeled); err != nil {
		t.Fatal(err)
	}
	f.resolver.sources["movie-9"] = Source{AssetID: "movie-9", Generation: 1, StorageFileID: "ids-other", MountID: "fixture-mount", Path: mislabeled}
	if _, err := f.manager.Publish(ctx, "movie-9"); !errors.Is(err, ErrIdentity) {
		t.Fatalf("conflicting target extension: %v", err)
	}
	unnamed := filepath.Join(f.root, "completed", "Readme")
	if err := os.Symlink(blob, unnamed); err != nil {
		t.Fatal(err)
	}
	f.resolver.sources["movie-10"] = Source{AssetID: "movie-10", Generation: 1, StorageFileID: "ids-blob", MountID: "fixture-mount", Path: unnamed}
	if _, err := f.manager.Publish(ctx, "movie-10"); !errors.Is(err, ErrIdentity) {
		t.Fatalf("non-video logical name: %v", err)
	}
}
