package virtualimport

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Schema v2 replaces the global UNIQUE(library_path) with a partial index on
// live publication states, so a superseded or retired generation can keep
// its historical path while a replacement owns it. It also adds the shared
// directory ledger and replacement journal.
const managerSchemaV2 = `
CREATE TABLE publications_v2(
	asset_id TEXT NOT NULL, generation INTEGER NOT NULL, source_identity TEXT NOT NULL,
	source_path TEXT NOT NULL, library_path TEXT NOT NULL, state TEXT NOT NULL,
	media_file_id TEXT NOT NULL DEFAULT '', staging_path TEXT NOT NULL DEFAULT '',
	PRIMARY KEY(asset_id,generation)
);
INSERT INTO publications_v2(asset_id,generation,source_identity,source_path,library_path,state,media_file_id)
	SELECT asset_id,generation,source_identity,source_path,library_path,state,media_file_id FROM publications;
DROP TABLE publications;
ALTER TABLE publications_v2 RENAME TO publications;
CREATE UNIQUE INDEX publications_live_path ON publications(library_path)
	WHERE state IN ('claim','directory_ready','published','requires_intervention');
CREATE TABLE directories(
	relative TEXT PRIMARY KEY,
	state TEXT NOT NULL CHECK(state IN ('claim','ready')),
	dev INTEGER NOT NULL DEFAULT 0,
	ino INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL
);
CREATE TABLE replacements(
	new_asset TEXT NOT NULL, new_generation INTEGER NOT NULL,
	old_asset TEXT NOT NULL, old_generation INTEGER NOT NULL,
	state TEXT NOT NULL CHECK(state IN ('staged','complete','abandoned')),
	updated_at INTEGER NOT NULL,
	PRIMARY KEY(new_asset,new_generation)
);`

// migrate follows SQLite's documented table-rebuild procedure on a single
// dedicated connection with foreign keys disabled only for the rebuild.
func (m *Manager) migrate(ctx context.Context) error {
	conn, err := m.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	var v int
	if err := conn.QueryRowContext(ctx, "PRAGMA user_version").Scan(&v); err != nil {
		return err
	}
	switch v {
	case 2:
		return nil
	case 0, 1:
	default:
		return errors.New("unsupported import schema version")
	}
	if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys=OFF"); err != nil {
		return err
	}
	defer conn.ExecContext(context.Background(), "PRAGMA foreign_keys=ON")
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, managerSchemaV2); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return err
	}
	bad := rows.Next()
	rows.Close()
	if bad {
		return errors.New("import schema migration would violate foreign keys")
	}
	if _, err := tx.ExecContext(ctx, "PRAGMA user_version=2"); err != nil {
		return err
	}
	return tx.Commit()
}

type witness struct{ dev, ino uint64 }

func witnessOf(info os.FileInfo) (witness, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return witness{}, false
	}
	return witness{dev: uint64(st.Dev), ino: uint64(st.Ino)}, true
}

// validFolder accepts one to three independently validated relative
// components, e.g. "Series (2020)/Season 01".
func validFolder(folder string) bool {
	parts := strings.Split(folder, "/")
	if len(parts) == 0 || len(parts) > 3 {
		return false
	}
	for _, p := range parts {
		if !validNamePart(p) {
			return false
		}
	}
	return true
}

// ensureDirs creates or verifies every directory between the library root
// and a publication. Directories created by this manager are durable shared
// ownership records: many publications may live in one directory, and no
// directory is removed when a publication is retired. A pre-existing
// directory that this manager did not claim is never adopted. A directory
// claimed before a crash is adopted only while it is still empty.
func (m *Manager) ensureDirs(ctx context.Context, root *os.Root, relDir string) error {
	if relDir == "." || relDir == "" {
		return nil
	}
	cur := ""
	for _, part := range strings.Split(relDir, string(filepath.Separator)) {
		cur = filepath.Join(cur, part)
		if !filepath.IsLocal(cur) {
			return ErrUnsafePath
		}
		var state string
		var dev, ino int64
		err := m.db.QueryRowContext(ctx, "SELECT state,dev,ino FROM directories WHERE relative=?", cur).Scan(&state, &dev, &ino)
		switch {
		case err == nil && state == "ready":
			if err := m.checkDirectory(ctx, root, cur, dev, ino, true); err != nil {
				return err
			}
			continue
		case errors.Is(err, sql.ErrNoRows):
			if _, e := root.Lstat(cur); e == nil {
				return ErrCollision
			} else if !errors.Is(e, os.ErrNotExist) {
				return e
			}
			if _, e := m.db.ExecContext(ctx, "INSERT INTO directories(relative,state,created_at) VALUES(?,'claim',?)", cur, time.Now().UnixMilli()); e != nil {
				return e
			}
		case err != nil:
			return err
		}
		mkErr := root.Mkdir(cur, 0750)
		if mkErr != nil && !errors.Is(mkErr, os.ErrExist) {
			return mkErr
		}
		info, e := root.Lstat(cur)
		if e != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return ErrCollision
		}
		if mkErr != nil {
			d, e := root.Open(cur)
			if e != nil {
				return ErrCollision
			}
			names, _ := d.Readdirnames(1)
			d.Close()
			if len(names) != 0 {
				return ErrCollision
			}
		}
		w, ok := witnessOf(info)
		if !ok {
			return ErrIntervention
		}
		if _, e := m.db.ExecContext(ctx, "UPDATE directories SET state='ready',dev=?,ino=? WHERE relative=? AND state='claim'",
			int64(w.dev), int64(w.ino), cur); e != nil {
			return e
		}
		if e := m.checkDirectory(ctx, root, cur, int64(w.dev), int64(w.ino), true); e != nil {
			return e
		}
	}
	return nil
}

// verifyOwnedDirs is read-only: recovery cannot adopt a replacement
// directory, even if it contains matching symlinks.
func (m *Manager) verifyOwnedDirs(ctx context.Context, root *os.Root, dir string) error {
	return m.checkOwnedDirs(ctx, root, dir, false)
}

func (m *Manager) checkOwnedDirs(ctx context.Context, root *os.Root, dir string, enroll bool) error {
	if dir == "." {
		return nil
	}
	if !filepath.IsLocal(dir) || filepath.Clean(dir) != dir {
		return ErrUnsafePath
	}
	cur := ""
	for _, part := range strings.Split(dir, string(filepath.Separator)) {
		cur = filepath.Join(cur, part)
		var dev, ino int64
		err := m.db.QueryRowContext(ctx, "SELECT dev,ino FROM directories WHERE relative=? AND state='ready'", cur).Scan(&dev, &ino)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrIntervention
		}
		if err != nil {
			return err
		}
		if err := m.checkDirectory(ctx, root, cur, dev, ino, enroll); err != nil {
			return err
		}
	}
	return nil
}

// OwnedDirectories lists the directories this manager created.
func (m *Manager) OwnedDirectories(ctx context.Context) ([]string, error) {
	rows, err := m.db.QueryContext(ctx, "SELECT relative FROM directories WHERE state='ready' ORDER BY relative")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var r string
		if err := rows.Scan(&r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// AdoptEmptyDirectory records an owner-configured top-level library directory
// (for example "movies") as owned, so media servers can be pointed at it
// before the first publication. It adopts only a real, empty directory that
// is a direct child of the library root; an already-recorded directory must
// still match its witness. Anything else is refused.
func (m *Manager) AdoptEmptyDirectory(ctx context.Context, rel string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if rel == "" || !filepath.IsLocal(rel) || strings.ContainsRune(rel, filepath.Separator) || !validNamePart(rel) {
		return ErrUnsafePath
	}
	root, err := os.OpenRoot(m.root)
	if err != nil {
		return ErrMountUnavailable
	}
	defer root.Close()
	if info, err := root.Lstat("."); err != nil || !os.SameFile(info, m.rootInfo) {
		return ErrIntervention
	}
	var state string
	var dev, ino int64
	err = m.db.QueryRowContext(ctx, "SELECT state,dev,ino FROM directories WHERE relative=?", rel).Scan(&state, &dev, &ino)
	if err == nil {
		// Recorded already: ensureDirs verifies or completes it.
		return m.ensureDirs(ctx, root, rel)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	info, err := root.Lstat(rel)
	if errors.Is(err, os.ErrNotExist) {
		return m.ensureDirs(ctx, root, rel)
	}
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return ErrCollision
	}
	d, err := root.Open(rel)
	if err != nil {
		return ErrCollision
	}
	names, _ := d.Readdirnames(1)
	d.Close()
	if len(names) != 0 {
		return ErrCollision
	}
	w, ok := witnessOf(info)
	if !ok {
		return ErrIntervention
	}
	_, err = m.db.ExecContext(ctx, "INSERT INTO directories(relative,state,dev,ino,created_at) VALUES(?,'ready',?,?,?)",
		rel, int64(w.dev), int64(w.ino), time.Now().UnixMilli())
	if err != nil {
		return err
	}
	return m.checkDirectory(ctx, root, rel, int64(w.dev), int64(w.ino), true)
}
