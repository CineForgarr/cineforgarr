package virtualimport

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
)

const sealName = ".cineforgarr-directory-witness"

const directorySealSchema = `
CREATE TABLE IF NOT EXISTS directory_seals(
	relative TEXT PRIMARY KEY REFERENCES directories(relative),
	token BLOB NOT NULL CHECK(length(token)=32),
	uid INTEGER NOT NULL, gid INTEGER NOT NULL, mode INTEGER NOT NULL
);`

type directorySeal struct {
	token    []byte
	uid, gid uint32
	mode     os.FileMode
}

// checkDirectory ties a remount to a witness planted while the original
// kernel identity still matched. No witness may be minted using a new inode.
// The directory and witness must remain under the operator's OS identity.
// As with the private journal, the operator's OS account is trusted.
func (m *Manager) checkDirectory(ctx context.Context, root *os.Root, rel string, dev, ino int64, enroll bool) error {
	info, err := root.Lstat(rel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ErrIntervention
		}
		return fmt.Errorf("%w: %v", ErrLibraryUnavailable, err)
	}
	w, ok := witnessOf(info)
	st, statOK := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || !ok || !statOK {
		return ErrIntervention
	}
	same := w.dev == uint64(dev) && w.ino == uint64(ino)
	var s directorySeal
	err = m.db.QueryRowContext(ctx, "SELECT token,uid,gid,mode FROM directory_seals WHERE relative=?", rel).
		Scan(&s.token, &s.uid, &s.gid, &s.mode)
	if errors.Is(err, sql.ErrNoRows) {
		if !same {
			return fmt.Errorf("%w: directory changed without a prior remount witness", ErrIntervention)
		}
		// Preserve exact-inode behavior on filesystems/configurations
		// that cannot safely store a witness owned by the operator.
		if !enroll || st.Uid != uint32(os.Geteuid()) || info.Mode().Perm()&0022 != 0 {
			return nil
		}
		s = directorySeal{token: make([]byte, 32), uid: st.Uid, gid: st.Gid, mode: info.Mode().Perm()}
		if _, err := rand.Read(s.token); err != nil {
			return err
		}
		if _, err := m.db.ExecContext(ctx, "INSERT INTO directory_seals(relative,token,uid,gid,mode) VALUES(?,?,?,?,?)",
			rel, s.token, s.uid, s.gid, s.mode); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if s.uid != st.Uid || s.gid != st.Gid || s.mode != info.Mode().Perm() || s.mode&0022 != 0 {
		return fmt.Errorf("%w: sealed directory metadata changed", ErrIntervention)
	}
	dir, err := root.OpenRoot(rel)
	if err != nil {
		return err
	}
	defer dir.Close()
	opened, err := dir.Lstat(".")
	if err != nil || !os.SameFile(info, opened) {
		return ErrIntervention
	}
	err = readDirectorySeal(dir, s)
	if errors.Is(err, os.ErrNotExist) && same && enroll {
		// Interrupted enrollment can finish only at the original inode.
		if err := writeDirectorySeal(dir, s.token); err != nil {
			return err
		}
		err = readDirectorySeal(dir, s)
	}
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: directory witness missing", ErrIntervention)
	}
	return err
}

func readDirectorySeal(dir *os.Root, s directorySeal) error {
	f, err := dir.OpenFile(sealName, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return ErrIntervention
		}
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || info.Mode().Perm() != 0400 || st.Uid != s.uid || len(s.token) != 32 || info.Size() != 32 {
		return ErrIntervention
	}
	got, err := io.ReadAll(io.LimitReader(f, 33))
	if err != nil {
		return err
	}
	if subtle.ConstantTimeCompare(s.token, got) != 1 {
		return ErrIntervention
	}
	return nil
}

// Publish only a complete, synced witness. A crash can leave a private
// staging file, but cannot expose partial bytes at the witness path.
func writeDirectorySeal(dir *os.Root, token []byte) error {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return err
	}
	tmp := sealName + "-" + hex.EncodeToString(id[:])
	f, err := dir.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0400)
	if err != nil {
		return err
	}
	defer dir.Remove(tmp)
	n, err := f.Write(token)
	if err == nil && n != len(token) {
		err = io.ErrShortWrite
	}
	if err == nil {
		err = f.Sync()
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err := dir.Link(tmp, sealName); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	parent, err := dir.Open(".")
	if err != nil {
		return err
	}
	defer parent.Close()
	return parent.Sync()
}
