// Package virtualimport safely publishes app-owned symlinks to validated,
// provider-owned media targets. It never copies or deletes source media.
package virtualimport

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"

	_ "modernc.org/sqlite"
)

var (
	ErrMountUnavailable = errors.New("storage mount unavailable")
	ErrAssetUnavailable = errors.New("asset unavailable")
	ErrIdentity         = errors.New("source asset identity mismatch")
	ErrUnsafePath       = errors.New("source path is outside its allowed root")
	ErrCollision        = errors.New("publication target is occupied or ambiguous")
	ErrIntervention     = errors.New("publication requires operator intervention")
	ErrNotPublished     = errors.New("asset is not published")
	ErrEvidenceRequired = errors.New("replacement requires persisted exact-asset evidence")
	// ErrLibraryUnavailable is a transient failure to inspect the library
	// tree. It is retried and never marks a publication for intervention.
	ErrLibraryUnavailable = errors.New("library path temporarily unavailable")
)

type Source struct {
	AssetID       string
	Generation    int
	StorageFileID string
	MountID       string
	Path          string
	// Optional name planned by the catalog; never copy a provider filesystem
	// path here. Both components are validated independently before publication.
	Name *PublicationName
}

type PublicationName struct {
	Folder string
	Stem   string
}

func validNamePart(v string) bool {
	return v != "" && len(v) <= 200 && strings.Trim(v, ". ") == v && filepath.IsLocal(v) &&
		strings.IndexFunc(v, func(r rune) bool { return r < 32 || r == 127 || strings.ContainsRune(`/\:<>|"*?`, r) }) < 0
}

type Resolver interface {
	Resolve(context.Context, string) (Source, error)
}

type Publication struct {
	AssetID           string
	Generation        int
	SourceIdentity    string
	SourcePath        string
	LibraryPath       string
	State             string
	MediaServerFileID string
}

type Manager struct {
	db         *sql.DB
	lock       *os.File
	root       string
	rootInfo   os.FileInfo
	roots      []string
	rootInfos  []os.FileInfo
	resolver   Resolver
	mu         sync.Mutex
	probeMu    sync.Mutex
	healthMu   sync.Mutex
	probes     map[string]mediaObservation
	beforeLink func(string)
	afterLink  func() error
}

func canonicalDir(path string) (string, error) {
	a, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	p, err := filepath.EvalSymlinks(a)
	if err != nil {
		return "", err
	}
	i, err := os.Stat(p)
	if err != nil {
		return "", err
	}
	if !i.IsDir() {
		return "", fmt.Errorf("%q is not a directory", path)
	}
	return filepath.Clean(p), nil
}

func contained(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func Open(ctx context.Context, dbPath, libraryRoot string, sourceRoots []string, resolver Resolver) (*Manager, error) {
	if resolver == nil || len(sourceRoots) == 0 {
		return nil, errors.New("resolver and source roots required")
	}
	root, err := canonicalDir(libraryRoot)
	if err != nil {
		return nil, err
	}
	rootInfo, err := os.Lstat(root)
	if err != nil {
		return nil, err
	}
	roots := make([]string, 0, len(sourceRoots))
	rootInfos := make([]os.FileInfo, 0, len(sourceRoots))
	for _, raw := range sourceRoots {
		r, e := canonicalDir(raw)
		if e != nil {
			return nil, e
		}
		if contained(r, root) || contained(root, r) {
			return nil, errors.New("library and source roots must be disjoint")
		}
		ri, e := os.Lstat(r)
		if e != nil {
			return nil, e
		}
		roots = append(roots, r)
		rootInfos = append(rootInfos, ri)
	}
	dbPath, err = filepath.Abs(dbPath)
	if err != nil {
		return nil, err
	}
	dbPath = filepath.Clean(dbPath)
	if err = os.MkdirAll(filepath.Dir(dbPath), 0700); err != nil {
		return nil, err
	}
	realParent, err := filepath.EvalSymlinks(filepath.Dir(dbPath))
	if err != nil {
		return nil, err
	}
	dbPath = filepath.Join(realParent, filepath.Base(dbPath))
	if contained(root, dbPath) {
		return nil, errors.New("import database must be outside library and source roots")
	}
	for _, r := range roots {
		if contained(r, dbPath) {
			return nil, errors.New("import database must be outside library and source roots")
		}
	}
	if info, e := os.Lstat(dbPath); e == nil && !info.Mode().IsRegular() {
		return nil, errors.New("import database must be a regular file")
	} else if e != nil && !errors.Is(e, os.ErrNotExist) {
		return nil, e
	}
	if info, e := os.Lstat(dbPath + ".lock"); e == nil && !info.Mode().IsRegular() {
		return nil, errors.New("import lock must be a regular file")
	} else if e != nil && !errors.Is(e, os.ErrNotExist) {
		return nil, e
	}
	lock, err := os.OpenFile(dbPath+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		return nil, fmt.Errorf("exclusive import database lock: %w", err)
	}
	dsn := url.URL{Scheme: "file", Path: dbPath, RawQuery: "_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=synchronous(FULL)&_txlock=immediate"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		lock.Close()
		return nil, err
	}
	db.SetMaxOpenConns(1)
	var journal string
	if err = db.QueryRowContext(ctx, "PRAGMA journal_mode=WAL").Scan(&journal); err != nil || journal != "wal" {
		db.Close()
		lock.Close()
		if err != nil {
			return nil, err
		}
		return nil, errors.New("SQLite WAL unavailable")
	}
	m := &Manager{db: db, lock: lock, root: root, rootInfo: rootInfo, roots: roots, rootInfos: rootInfos, resolver: resolver}
	schema := `CREATE TABLE IF NOT EXISTS publications(
		asset_id TEXT NOT NULL, generation INTEGER NOT NULL, source_identity TEXT NOT NULL,
		source_path TEXT NOT NULL, library_path TEXT NOT NULL UNIQUE, state TEXT NOT NULL,
		media_file_id TEXT NOT NULL DEFAULT '', PRIMARY KEY(asset_id,generation)
	);
	CREATE TABLE IF NOT EXISTS notifications(
		asset_id TEXT NOT NULL, generation INTEGER NOT NULL, state TEXT NOT NULL,
		file_id TEXT NOT NULL DEFAULT '', PRIMARY KEY(asset_id,generation),
		FOREIGN KEY(asset_id,generation) REFERENCES publications(asset_id,generation)
	);
	CREATE TABLE IF NOT EXISTS observations(
		id INTEGER PRIMARY KEY, asset_id TEXT NOT NULL, generation INTEGER NOT NULL,
		kind TEXT NOT NULL, evidence_asset TEXT NOT NULL, bytes INTEGER NOT NULL DEFAULT 0,
		decoded_ms INTEGER NOT NULL DEFAULT 0, observed_at INTEGER NOT NULL
	);`
	if _, err = db.ExecContext(ctx, schema); err != nil {
		m.Close()
		return nil, err
	}
	if err = m.migrate(ctx); err != nil {
		m.Close()
		return nil, err
	}
	if _, err = db.ExecContext(ctx, directorySealSchema); err != nil {
		m.Close()
		return nil, err
	}
	return m, nil
}

func (m *Manager) verifyRoots() error {
	current, err := os.Lstat(m.root)
	if err != nil || !current.IsDir() || current.Mode()&os.ModeSymlink != 0 || !os.SameFile(m.rootInfo, current) {
		return ErrIntervention
	}
	for i, root := range m.roots {
		now, e := os.Lstat(root)
		if e != nil || !now.IsDir() || now.Mode()&os.ModeSymlink != 0 || !os.SameFile(m.rootInfos[i], now) {
			return ErrMountUnavailable
		}
	}
	return nil
}

// Ready checks the pinned directory identities without following a media link.
func (m *Manager) Ready() bool { return m.verifyRoots() == nil }

func (m *Manager) Close() error { return errors.Join(m.db.Close(), m.lock.Close()) }

func (m *Manager) allowed(path string) (string, error) {
	a, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	a = filepath.Clean(a)
	parent, err := filepath.EvalSymlinks(filepath.Dir(a))
	if err != nil {
		return "", ErrAssetUnavailable
	}
	candidate := filepath.Join(parent, filepath.Base(a))
	inside := false
	for _, root := range m.roots {
		if contained(root, candidate) {
			inside = true
			break
		}
	}
	if !inside {
		return "", ErrUnsafePath
	}
	p, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", ErrAssetUnavailable
	}
	p = filepath.Clean(p)
	for _, root := range m.roots {
		if contained(root, p) {
			return p, nil
		}
	}
	return "", ErrUnsafePath
}

func AssetReference(s Source) string { return fmt.Sprintf("%s@%d", s.AssetID, s.Generation) }

func splitAssetReference(ref string) (string, int, error) {
	i := strings.LastIndexByte(ref, '@')
	if i <= 0 || i == len(ref)-1 {
		return "", 0, ErrIdentity
	}
	n, err := strconv.ParseUint(ref[i+1:], 10, 31)
	if err != nil || n < 1 {
		return "", 0, ErrIdentity
	}
	return ref[:i], int(n), nil
}

func (m *Manager) validate(ctx context.Context, asset string) (Source, string, error) {
	s, err := m.resolver.Resolve(ctx, asset)
	if err != nil {
		return Source{}, "", err
	}
	if s.AssetID != asset || s.Generation < 1 || s.StorageFileID == "" || s.MountID == "" || s.Path == "" {
		return Source{}, "", ErrIdentity
	}
	path, err := m.allowed(s.Path)
	if err != nil {
		return Source{}, "", err
	}
	info, err := os.Stat(path)
	if err != nil {
		return Source{}, "", ErrAssetUnavailable
	}
	if !info.Mode().IsRegular() {
		return Source{}, "", ErrAssetUnavailable
	}
	// The media type belongs to the logical file name. Content-addressed
	// backing stores (InfiniDysk's .ids tree) resolve to extensionless
	// targets; a target that does carry an extension must agree with it.
	ext := mediaExt(s.Path)
	if ext == "" {
		return Source{}, "", ErrIdentity
	}
	if target := strings.ToLower(filepath.Ext(path)); target != "" && target != ext {
		return Source{}, "", ErrIdentity
	}
	return s, path, nil
}

// mediaExt returns the lowercase video extension of a logical source path,
// or "" when it is not a supported video container.
func mediaExt(p string) string {
	ext := strings.ToLower(filepath.Ext(p))
	switch ext {
	case ".mkv", ".mp4", ".m4v", ".mov", ".avi", ".ts", ".webm":
		return ext
	}
	return ""
}

func identity(s Source) string { return s.MountID + "/" + s.StorageFileID }
func pathFor(root string, s Source, sourcePath string) string {
	h := sha256.Sum256([]byte(s.AssetID))
	dir := fmt.Sprintf("asset-%x-g%d", h[:10], s.Generation)
	return filepath.Join(root, dir, "media"+strings.ToLower(filepath.Ext(sourcePath)))
}

func (m *Manager) Publish(ctx context.Context, asset string) (Publication, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.publishLocked(ctx, asset)
}

func (m *Manager) destination(s Source, _ string) (string, string, error) {
	// Name by the logical source path: the resolved target may be extensionless.
	dest := pathFor(m.root, s, s.Path)
	if s.Name != nil {
		if !validFolder(s.Name.Folder) || !validNamePart(s.Name.Stem) {
			return "", "", ErrUnsafePath
		}
		dest = filepath.Join(m.root, filepath.FromSlash(s.Name.Folder), s.Name.Stem+mediaExt(s.Path))
	}
	relative, err := filepath.Rel(m.root, dest)
	if err != nil || !filepath.IsLocal(relative) {
		return "", "", ErrUnsafePath
	}
	return dest, relative, nil
}

func (m *Manager) publishLocked(ctx context.Context, asset string) (Publication, error) {
	if err := m.verifyRoots(); err != nil {
		return Publication{}, err
	}
	root, err := os.OpenRoot(m.root)
	if err != nil {
		return Publication{}, ErrIntervention
	}
	defer root.Close()
	info, err := root.Lstat(".")
	if err != nil || !os.SameFile(info, m.rootInfo) {
		return Publication{}, ErrIntervention
	}
	id, generation, splitErr := splitAssetReference(asset)
	if splitErr != nil {
		id = asset
		generation = 0
	}
	s, source, err := m.validate(ctx, id)
	if err != nil {
		return Publication{}, err
	}
	if generation > 0 && generation != s.Generation {
		return Publication{}, ErrIdentity
	}
	dest, relative, err := m.destination(s, source)
	if err != nil {
		return Publication{}, err
	}
	var p Publication
	err = m.db.QueryRowContext(ctx, `SELECT asset_id,generation,source_identity,source_path,library_path,state,media_file_id
		FROM publications WHERE asset_id=? AND generation=?`, s.AssetID, s.Generation).
		Scan(&p.AssetID, &p.Generation, &p.SourceIdentity, &p.SourcePath, &p.LibraryPath, &p.State, &p.MediaServerFileID)
	if err == nil {
		if p.SourceIdentity != identity(s) || p.SourcePath != source || p.LibraryPath != dest || p.State == "requires_intervention" {
			return p, ErrIntervention
		}
		if p.State == "claim" {
			if err = m.ensureDirs(ctx, root, filepath.Dir(relative)); err != nil {
				if errors.Is(err, ErrIntervention) || errors.Is(err, ErrCollision) || errors.Is(err, ErrUnsafePath) {
					m.mark(ctx, s, "requires_intervention")
				}
				return p, err
			}
			if err = m.setState(ctx, s, "directory_ready"); err != nil {
				return p, err
			}
			p.State = "directory_ready"
		}
		return m.reconcile(ctx, root, relative, p, source)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return p, err
	}
	// Claims are durable before any filesystem publication. Existing paths are
	// never adopted, even when they happen to point at the requested asset.
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return p, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO publications(asset_id,generation,source_identity,source_path,library_path,state)
		VALUES(?,?,?,?,?,'claim')`, s.AssetID, s.Generation, identity(s), source, dest)
	if err != nil {
		tx.Rollback()
		return p, err
	}
	if err = tx.Commit(); err != nil {
		return p, err
	}
	p = Publication{AssetID: s.AssetID, Generation: s.Generation, SourceIdentity: identity(s), SourcePath: source, LibraryPath: dest, State: "claim"}
	if err = m.ensureDirs(ctx, root, filepath.Dir(relative)); err != nil {
		if errors.Is(err, ErrIntervention) || errors.Is(err, ErrCollision) || errors.Is(err, ErrUnsafePath) {
			m.mark(ctx, s, "requires_intervention")
		}
		return p, err
	}
	if err = m.setState(ctx, s, "directory_ready"); err != nil {
		return p, err
	}
	p.State = "directory_ready"
	return m.reconcile(ctx, root, relative, p, source)
}

func (m *Manager) reconcile(ctx context.Context, root *os.Root, relative string, p Publication, source string) (Publication, error) {
	dir := filepath.Dir(relative)
	if err := m.checkOwnedDirs(ctx, root, dir, true); err != nil {
		if errors.Is(err, ErrIntervention) {
			m.mark(ctx, Source{AssetID: p.AssetID, Generation: p.Generation}, "requires_intervention")
		}
		return p, err
	}
	info, err := root.Lstat(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		// A failed stat (I/O error, interrupted call, stale handle on a
		// network or virtualized filesystem) proves nothing about the
		// directory. Retry later; never record a durable intervention.
		return p, fmt.Errorf("%w: %v", ErrLibraryUnavailable, err)
	}
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		m.mark(ctx, Source{AssetID: p.AssetID, Generation: p.Generation}, "requires_intervention")
		return p, ErrIntervention
	}
	target, err := root.Readlink(relative)
	if err == nil {
		if target != p.SourcePath {
			m.mark(ctx, Source{AssetID: p.AssetID, Generation: p.Generation}, "requires_intervention")
			return p, ErrCollision
		}
		// A matching link is recoverable only inside this app-created,
		// exclusively-created generation directory after the durable claim.
		if p.State != "directory_ready" && p.State != "published" {
			return p, ErrIntervention
		}
		if p.State != "published" {
			if err = m.setState(ctx, Source{AssetID: p.AssetID, Generation: p.Generation}, "published"); err != nil {
				return p, err
			}
			p.State = "published"
		}
		return p, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		// Readlink fails both for a non-link at the destination and for
		// temporary I/O errors. Only confirmed occupancy is a collision.
		leaf, statErr := root.Lstat(relative)
		if statErr == nil && leaf.Mode()&os.ModeSymlink == 0 {
			m.mark(ctx, Source{AssetID: p.AssetID, Generation: p.Generation}, "requires_intervention")
			return p, ErrCollision
		}
		return p, fmt.Errorf("%w: %v", ErrLibraryUnavailable, err)
	}
	if p.State != "directory_ready" {
		return p, ErrIntervention
	}
	if m.beforeLink != nil {
		m.beforeLink(p.LibraryPath)
	}
	current, err := root.Lstat(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return p, fmt.Errorf("%w: %v", ErrLibraryUnavailable, err)
	}
	if err != nil || !os.SameFile(info, current) {
		m.mark(ctx, Source{AssetID: p.AssetID, Generation: p.Generation}, "requires_intervention")
		return p, ErrIntervention
	}
	// Symlink(2) is an atomic no-clobber operation: EEXIST leaves the
	// unrelated path untouched.
	if err = root.Symlink(source, relative); err != nil {
		if errors.Is(err, os.ErrExist) {
			m.mark(ctx, Source{AssetID: p.AssetID, Generation: p.Generation}, "requires_intervention")
			return p, ErrCollision
		}
		return p, fmt.Errorf("%w: %v", ErrLibraryUnavailable, err)
	}
	if m.afterLink != nil {
		if err = m.afterLink(); err != nil {
			return p, err
		}
	}
	if err = m.setState(ctx, Source{AssetID: p.AssetID, Generation: p.Generation}, "published"); err != nil {
		return p, err
	}
	p.State = "published"
	return p, nil
}

// RecoverPublication returns a publication from requires_intervention to
// published only when every definitive check passes again: the source still
// validates with the recorded identity and path, the destination is
// unchanged, its directory is a real directory and the link points at
// exactly the recorded source. Otherwise it stays in intervention.
func (m *Manager) RecoverPublication(ctx context.Context, asset string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.verifyRoots(); err != nil {
		return false, err
	}
	id, generation, err := splitAssetReference(asset)
	if err != nil {
		return false, ErrIdentity
	}
	p, err := m.Get(ctx, id, generation)
	if err != nil {
		return false, err
	}
	if p.State != "requires_intervention" {
		return false, nil
	}
	s, source, err := m.validate(ctx, id)
	if err != nil {
		return false, err
	}
	dest, relative, err := m.destination(s, source)
	if err != nil {
		return false, err
	}
	if s.Generation != generation || p.SourceIdentity != identity(s) || p.SourcePath != source || p.LibraryPath != dest {
		return false, ErrIntervention
	}
	root, err := os.OpenRoot(m.root)
	if err != nil {
		return false, ErrIntervention
	}
	defer root.Close()
	if info, err := root.Lstat("."); err != nil || !os.SameFile(info, m.rootInfo) {
		return false, ErrIntervention
	}
	if err := m.verifyOwnedDirs(ctx, root, filepath.Dir(relative)); err != nil {
		return false, err
	}
	if target, err := root.Readlink(relative); err != nil || target != p.SourcePath {
		return false, ErrIntervention
	}
	r, err := m.db.ExecContext(ctx, "UPDATE publications SET state='published' WHERE asset_id=? AND generation=? AND state='requires_intervention'", id, generation)
	if err != nil {
		return false, err
	}
	n, err := r.RowsAffected()
	return n == 1, err
}

func (m *Manager) setState(ctx context.Context, s Source, state string) error {
	_, err := m.db.ExecContext(ctx, "UPDATE publications SET state=? WHERE asset_id=? AND generation=?", state, s.AssetID, s.Generation)
	return err
}
func (m *Manager) mark(ctx context.Context, s Source, state string) {
	_, _ = m.db.ExecContext(ctx, "UPDATE publications SET state=? WHERE asset_id=? AND generation=?", state, s.AssetID, s.Generation)
}

func (m *Manager) Get(ctx context.Context, asset string, generation int) (Publication, error) {
	var p Publication
	err := m.db.QueryRowContext(ctx, `SELECT asset_id,generation,source_identity,source_path,library_path,state,media_file_id
	FROM publications WHERE asset_id=? AND generation=?`, asset, generation).Scan(&p.AssetID, &p.Generation, &p.SourceIdentity, &p.SourcePath, &p.LibraryPath, &p.State, &p.MediaServerFileID)
	return p, err
}

func (m *Manager) Path(ctx context.Context, asset string) (string, error) {
	if err := m.verifyRoots(); err != nil {
		return "", err
	}
	id, generation, splitErr := splitAssetReference(asset)
	if splitErr != nil {
		id = asset
		generation = 0
	}
	s, source, err := m.validate(ctx, id)
	if err != nil {
		return "", err
	}
	if generation > 0 && s.Generation != generation {
		return "", ErrIdentity
	}
	p, err := m.Get(ctx, s.AssetID, s.Generation)
	if err != nil {
		return "", err
	}
	if p.SourceIdentity != identity(s) || p.SourcePath != source || p.State != "published" {
		return "", ErrIntervention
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
	relative, err := filepath.Rel(m.root, p.LibraryPath)
	if err != nil || !filepath.IsLocal(relative) {
		return "", ErrUnsafePath
	}
	target, err := root.Readlink(relative)
	if err != nil || target != source {
		return "", ErrIntervention
	}
	return p.LibraryPath, nil
}

// ConfirmStorageFile verifies a receipt manifest's file ID against both the
// current virtual asset identity and the already-owned publication.
func (m *Manager) ConfirmStorageFile(ctx context.Context, asset, storageID string) error {
	id, generation, err := splitAssetReference(asset)
	if err != nil {
		return err
	}
	s, _, err := m.validate(ctx, id)
	if err != nil {
		return err
	}
	if s.Generation != generation || s.StorageFileID != storageID || storageID == "" {
		return ErrIdentity
	}
	p, err := m.Get(ctx, id, generation)
	if err != nil {
		return err
	}
	if p.SourceIdentity != identity(s) {
		return ErrIdentity
	}
	_, err = m.Path(ctx, asset)
	return err
}

// VerifiedSupersede records that a newer generation passed exact-asset
// accessible evidence persisted by the media-server adapter. It retains old links.
func (m *Manager) VerifiedSupersede(ctx context.Context, asset string, oldGen, newGen int) error {
	if oldGen < 1 || newGen <= oldGen {
		return ErrIdentity
	}
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var state string
	if err = tx.QueryRowContext(ctx, "SELECT state FROM publications WHERE asset_id=? AND generation=?", asset, newGen).Scan(&state); err != nil {
		return err
	}
	if state != "published" {
		return ErrNotPublished
	}
	var evidenceCount int
	ref := fmt.Sprintf("%s@%d", asset, newGen)
	if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM observations WHERE asset_id=? AND generation=? AND kind=? AND evidence_asset=? AND bytes>0", asset, newGen, "verified_asset_read", ref).Scan(&evidenceCount); err != nil {
		return err
	}
	if evidenceCount < 1 {
		return ErrEvidenceRequired
	}
	var old string
	if err = tx.QueryRowContext(ctx, "SELECT state FROM publications WHERE asset_id=? AND generation=?", asset, oldGen).Scan(&old); err != nil {
		return err
	}
	if old != "published" {
		return ErrNotPublished
	}
	_, err = tx.ExecContext(ctx, "UPDATE publications SET state='superseded' WHERE asset_id=? AND generation=?", asset, oldGen)
	if err != nil {
		return err
	}
	return tx.Commit()
}
