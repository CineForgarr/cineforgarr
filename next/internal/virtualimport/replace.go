package virtualimport

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var (
	ErrPathMismatch    = errors.New("replacement publishes to a different library path; publish side by side and retire explicitly")
	ErrReplacementLive = errors.New("replacement already finished or abandoned")
)

// VerifyResult is backend verification evidence for one exact storage file,
// for example an InfiniDysk bounded verify job. Verified with zero sampled
// bytes is not sufficient evidence.
type VerifyResult struct {
	Verified     bool
	SampledBytes int64
	Detail       string
}

type StorageVerifier interface {
	VerifyStorageFile(ctx context.Context, mountID, storageFileID string) (VerifyResult, error)
}

// VerifyCandidate records backend verification for an exact replacement
// generation before any active library association changes. A failed or
// inconclusive check is recorded and returns ErrEvidenceRequired.
func (m *Manager) VerifyCandidate(ctx context.Context, ref string, v StorageVerifier) error {
	if v == nil {
		return ErrEvidenceRequired
	}
	id, generation, err := splitAssetReference(ref)
	if err != nil {
		return err
	}
	if err := m.verifyRoots(); err != nil {
		return err
	}
	s, _, err := m.validate(ctx, id)
	if err != nil {
		return err
	}
	if s.Generation != generation {
		return ErrIdentity
	}
	res, err := v.VerifyStorageFile(ctx, s.MountID, s.StorageFileID)
	kind, bytes := "backend_verified", res.SampledBytes
	if err != nil || !res.Verified || res.SampledBytes <= 0 {
		kind, bytes = "backend_verify_failed", 0
	}
	if _, e := m.db.ExecContext(ctx, `INSERT INTO observations(asset_id,generation,kind,evidence_asset,bytes,observed_at)
		VALUES(?,?,?,?,?,?)`, id, generation, kind, ref, bytes, time.Now().UnixMilli()); e != nil {
		return e
	}
	if err != nil {
		return errors.Join(ErrEvidenceRequired, err)
	}
	if kind != "backend_verified" {
		return errors.Join(ErrEvidenceRequired, ErrVerificationFailed)
	}
	return nil
}

func (m *Manager) hasReplacementEvidence(ctx context.Context, id string, generation int) (bool, error) {
	var n int
	err := m.db.QueryRowContext(ctx, `SELECT count(*) FROM observations WHERE asset_id=? AND generation=?
		AND kind IN ('backend_verified','verified_asset_read') AND evidence_asset=? AND bytes>0`,
		id, generation, fmt.Sprintf("%s@%d", id, generation)).Scan(&n)
	return n > 0, err
}

func stagingName(relative, ref string) string {
	h := sha256.Sum256([]byte(ref))
	return filepath.Join(filepath.Dir(relative), fmt.Sprintf(".cf-stage-%x%s", h[:8], strings.ToLower(filepath.Ext(relative))))
}

// Replace atomically swaps the symlink at an existing publication's path to
// a verified replacement generation using rename(2), so the library path is
// never absent and the previous link remains until the swap succeeds.
// It requires persisted verification evidence for the replacement and an
// unchanged previous link. Interrupted swaps resume idempotently.
// Different target paths (for example a different container extension)
// return ErrPathMismatch: publish the replacement side by side, then Retire.
func (m *Manager) Replace(ctx context.Context, oldRef, newRef string) (Publication, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.verifyRoots(); err != nil {
		return Publication{}, err
	}
	oldID, oldGen, err := splitAssetReference(oldRef)
	if err != nil {
		return Publication{}, err
	}
	newID, newGen, err := splitAssetReference(newRef)
	if err != nil {
		return Publication{}, err
	}
	if oldID == newID && oldGen == newGen {
		return Publication{}, ErrIdentity
	}
	root, err := os.OpenRoot(m.root)
	if err != nil {
		return Publication{}, ErrIntervention
	}
	defer root.Close()
	if info, e := root.Lstat("."); e != nil || !os.SameFile(info, m.rootInfo) {
		return Publication{}, ErrIntervention
	}
	old, err := m.Get(ctx, oldID, oldGen)
	if err != nil {
		return Publication{}, err
	}
	var journal string
	err = m.db.QueryRowContext(ctx, `SELECT state FROM replacements WHERE new_asset=? AND new_generation=?
		AND old_asset=? AND old_generation=?`, newID, newGen, oldID, oldGen).Scan(&journal)
	switch {
	case err == nil && journal == "complete":
		return m.Get(ctx, newID, newGen)
	case err == nil && journal == "abandoned":
		return Publication{}, ErrReplacementLive
	case err != nil && !errors.Is(err, sql.ErrNoRows):
		return Publication{}, err
	}
	s, source, err := m.validate(ctx, newID)
	if err != nil {
		return Publication{}, err
	}
	if s.Generation != newGen {
		return Publication{}, ErrIdentity
	}
	dest, relative, err := m.destination(s, source)
	if err != nil {
		return Publication{}, err
	}
	if dest != old.LibraryPath {
		return Publication{}, ErrPathMismatch
	}
	stage := stagingName(relative, newRef)
	if journal == "" {
		if old.State != "published" {
			return Publication{}, ErrNotPublished
		}
		if ok, e := m.hasReplacementEvidence(ctx, newID, newGen); e != nil || !ok {
			return Publication{}, errors.Join(ErrEvidenceRequired, e)
		}
		if target, e := root.Readlink(relative); e != nil || target != old.SourcePath {
			return Publication{}, ErrIntervention
		}
		tx, e := m.db.BeginTx(ctx, nil)
		if e != nil {
			return Publication{}, e
		}
		_, e = tx.ExecContext(ctx, `INSERT INTO publications(asset_id,generation,source_identity,source_path,library_path,state,staging_path)
			VALUES(?,?,?,?,?,'replacing',?)`, newID, newGen, identity(s), source, dest, filepath.Join(m.root, stage))
		if e == nil {
			_, e = tx.ExecContext(ctx, `INSERT INTO replacements(new_asset,new_generation,old_asset,old_generation,state,updated_at)
				VALUES(?,?,?,?,'staged',?)`, newID, newGen, oldID, oldGen, time.Now().UnixMilli())
		}
		if e != nil {
			tx.Rollback()
			return Publication{}, e
		}
		if e = tx.Commit(); e != nil {
			return Publication{}, e
		}
	}
	next, err := m.Get(ctx, newID, newGen)
	if err != nil {
		return Publication{}, err
	}
	if next.SourceIdentity != identity(s) || next.SourcePath != source || next.LibraryPath != dest {
		return next, ErrIntervention
	}
	current, err := root.Readlink(relative)
	if err != nil {
		return next, ErrIntervention
	}
	if current != source {
		if current != old.SourcePath {
			return next, ErrIntervention
		}
		if t, e := root.Readlink(stage); e == nil {
			if t != source {
				return next, ErrIntervention
			}
		} else if errors.Is(e, os.ErrNotExist) {
			if e = root.Symlink(source, stage); e != nil {
				return next, ErrCollision
			}
		} else {
			return next, e
		}
		if m.beforeLink != nil {
			m.beforeLink(dest)
		}
		if t, e := root.Readlink(relative); e != nil || t != old.SourcePath {
			return next, ErrIntervention
		}
		if err = root.Rename(stage, relative); err != nil {
			return next, err
		}
		if m.afterLink != nil {
			if err = m.afterLink(); err != nil {
				return next, err
			}
		}
	}
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return next, err
	}
	defer tx.Rollback()
	steps := []struct {
		q    string
		args []any
	}{
		{"UPDATE publications SET state='superseded' WHERE asset_id=? AND generation=? AND state='published'", []any{oldID, oldGen}},
		{"UPDATE publications SET state='published',staging_path='' WHERE asset_id=? AND generation=? AND state='replacing'", []any{newID, newGen}},
		{"UPDATE replacements SET state='complete',updated_at=? WHERE new_asset=? AND new_generation=?", []any{time.Now().UnixMilli(), newID, newGen}},
	}
	for _, st := range steps {
		if _, err = tx.ExecContext(ctx, st.q, st.args...); err != nil {
			return next, err
		}
	}
	if err = tx.Commit(); err != nil {
		return next, err
	}
	return m.Get(ctx, newID, newGen)
}

// AbandonReplacement stops a staged replacement before the swap. It removes
// only this manager's staging link and leaves the existing publication active.
func (m *Manager) AbandonReplacement(ctx context.Context, newRef string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	id, gen, err := splitAssetReference(newRef)
	if err != nil {
		return err
	}
	p, err := m.Get(ctx, id, gen)
	if err != nil {
		return err
	}
	if p.State != "replacing" {
		return ErrReplacementLive
	}
	root, err := os.OpenRoot(m.root)
	if err != nil {
		return ErrIntervention
	}
	defer root.Close()
	var staging string
	if err := m.db.QueryRowContext(ctx, "SELECT staging_path FROM publications WHERE asset_id=? AND generation=?", id, gen).Scan(&staging); err != nil {
		return err
	}
	rel, err := filepath.Rel(m.root, staging)
	libRel, libErr := filepath.Rel(m.root, p.LibraryPath)
	if err != nil || libErr != nil || !filepath.IsLocal(rel) || !filepath.IsLocal(libRel) {
		return ErrUnsafePath
	}
	if t, e := root.Readlink(libRel); e == nil && t == p.SourcePath {
		return ErrIntervention // the swap already happened; finish it with Replace instead
	}
	if t, e := root.Readlink(rel); e == nil {
		if t != p.SourcePath {
			return ErrIntervention
		}
		if e = root.Remove(rel); e != nil {
			return e
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		return e
	}
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "UPDATE publications SET state='replacement_abandoned',staging_path='' WHERE asset_id=? AND generation=?", id, gen); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE replacements SET state='abandoned',updated_at=? WHERE new_asset=? AND new_generation=?", time.Now().UnixMilli(), id, gen); err != nil {
		return err
	}
	return tx.Commit()
}

// Retire removes this manager's own published symlink for a superseded
// asset after its replacement coverage has been confirmed by the caller.
// It never removes media, unrelated files, or directories, and it refuses
// when the link no longer points to the recorded source.
func (m *Manager) Retire(ctx context.Context, ref string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.verifyRoots(); err != nil {
		return err
	}
	id, gen, err := splitAssetReference(ref)
	if err != nil {
		return err
	}
	p, err := m.Get(ctx, id, gen)
	if err != nil {
		return err
	}
	if p.State == "retired" || p.State == "superseded" {
		return nil
	}
	if p.State != "published" {
		return ErrNotPublished
	}
	root, err := os.OpenRoot(m.root)
	if err != nil {
		return ErrIntervention
	}
	defer root.Close()
	rel, err := filepath.Rel(m.root, p.LibraryPath)
	if err != nil || !filepath.IsLocal(rel) {
		return ErrUnsafePath
	}
	info, err := root.Lstat(".")
	if err != nil || !os.SameFile(m.rootInfo, info) || m.verifyOwnedDirs(ctx, root, filepath.Dir(rel)) != nil {
		return ErrIntervention
	}
	t, err := root.Readlink(rel)
	switch {
	case err == nil && t == p.SourcePath:
		if err = root.Remove(rel); err != nil {
			return err
		}
	case err == nil:
		return ErrIntervention
	case !errors.Is(err, os.ErrNotExist):
		return err
	}
	_, err = m.db.ExecContext(ctx, "UPDATE publications SET state='retired' WHERE asset_id=? AND generation=? AND state='published'", id, gen)
	return err
}

// ReplacementVerified reports whether an exact asset generation has persisted
// backend or read verification evidence. It satisfies the acquisition
// store's replacement probe without exposing manager internals.
func (m *Manager) ReplacementVerified(ctx context.Context, ref string) error {
	id, gen, err := splitAssetReference(ref)
	if err != nil {
		return err
	}
	ok, err := m.hasReplacementEvidence(ctx, id, gen)
	if err != nil {
		return err
	}
	if !ok {
		return ErrEvidenceRequired
	}
	return nil
}

// PublicationStarted is a durable witness used to avoid closing a batch
// whose swap may have reached disk before the catalog committed.
func (m *Manager) PublicationStarted(ctx context.Context, ref string) (bool, error) {
	id, gen, err := splitAssetReference(ref)
	if err != nil {
		return false, err
	}
	_, err = m.Get(ctx, id, gen)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// ErrVerificationFailed marks a definitive negative backend verification,
// as opposed to an unreachable verifier.
var ErrVerificationFailed = errors.New("backend verification failed")

// CheckAsset classifies one published asset without reading media content:
// mount_unavailable when a source root is gone or swapped, missing when the
// app-owned link is gone, retargeted or broken while storage is healthy, and
// unknown when the library root itself needs intervention.
func (m *Manager) CheckAsset(ctx context.Context, ref, storageID string) (string, error) {
	if err := m.verifyRoots(); err != nil {
		if errors.Is(err, ErrMountUnavailable) {
			return "mount_unavailable", nil
		}
		return "unknown", err
	}
	id, gen, err := splitAssetReference(ref)
	if err != nil {
		return "unknown", err
	}
	p, err := m.Get(ctx, id, gen)
	if err != nil {
		return "unknown", err
	}
	if p.State != "published" {
		return "unknown", ErrNotPublished
	}
	root, err := os.OpenRoot(m.root)
	if err != nil {
		return "unknown", ErrIntervention
	}
	defer root.Close()
	rel, err := filepath.Rel(m.root, p.LibraryPath)
	if err != nil || !filepath.IsLocal(rel) {
		return "unknown", ErrUnsafePath
	}
	target, err := root.Readlink(rel)
	if errors.Is(err, os.ErrNotExist) {
		if !m.Ready() {
			return "mount_unavailable", nil
		}
		return "missing", nil
	}
	if err != nil || target != p.SourcePath {
		return "unknown", ErrCollision
	}
	info, err := os.Stat(p.SourcePath)
	if errors.Is(err, os.ErrNotExist) {
		// Re-check the mount witness: a source disappearing together with its
		// root is an outage, not an individually missing file.
		if e := m.verifyRoots(); errors.Is(e, ErrMountUnavailable) {
			return "mount_unavailable", nil
		}
		return "missing", nil
	}
	if err != nil || !info.Mode().IsRegular() {
		return "unknown", ErrLibraryUnavailable
	}
	if storageID != "" && !strings.HasSuffix(p.SourceIdentity, "/"+storageID) {
		return "unknown", ErrIdentity
	}
	return "available", nil
}
