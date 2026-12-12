// Package physicalimport publishes completed files inside explicitly opened
// private roots. It does not contact a provider or delete source media.
package physicalimport

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"golang.org/x/sys/unix"
)

const stateDir = ".cineforgarr-import"

var (
	ErrEvidence  = errors.New("completed asset evidence is missing or changed")
	ErrCollision = errors.New("destination belongs to another file")
	ErrPolicy    = errors.New("unsafe or unsupported physical import policy")
	ErrCapacity  = errors.New("insufficient destination free space")
	key          = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
)

type Policy string

const (
	Copy     Policy = "copy"
	Hardlink Policy = "hardlink"
)

// Plan is already resolved against the selected library and backend.
// Complete, size and digest must come from trusted local evidence, never
// from an unverified result title or a path supplied by a public API.
type Plan struct {
	ID, Library, Backend, Receipt, Asset string
	Source, Destination                  string
	Policy                               Policy
	Complete                             bool
	Bytes                                int64
	SHA256                               string
}

type identity struct{ Device, Inode uint64 }

type record struct {
	Plan                                Plan
	SourceRoot, DestinationRoot, Staged identity
}

type Manager struct {
	src, dst     *os.Root
	srcID, dstID identity
	lock         *os.File
	minFree      uint64
	mu           sync.Mutex
	// Set only in tests before starting a worker.
	stageHook func(string)
}

// Open requires disjoint roots owned by the current user with no group/world
// access. Only the dedicated worker may modify their directory structure.
// Download clients may write source files before completion. Hardlink
// explicitly relies on an immutable, read-only completed source.
func Open(source, destination string, minimumFreeBytes uint64) (*Manager, error) {
	s, sID, sName, err := openPrivateRoot(source)
	if err != nil {
		return nil, err
	}
	d, dID, dName, err := openPrivateRoot(destination)
	if err != nil {
		s.Close()
		return nil, err
	}
	m := &Manager{src: s, dst: d, srcID: sID, dstID: dID, minFree: minimumFreeBytes}
	if sID == dID || within(sName, dName) || within(dName, sName) {
		m.Close()
		return nil, ErrPolicy
	}
	if err := m.mkdir(stateDir, 0700); err != nil {
		m.Close()
		return nil, err
	}
	m.lock, err = m.dst.OpenFile(stateDir+"/lock", os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0600)
	if err != nil {
		m.Close()
		return nil, err
	}
	if err := unix.Flock(int(m.lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		m.Close()
		return nil, fmt.Errorf("physical importer already open or locking unavailable: %w", err)
	}
	return m, nil
}

func within(base, candidate string) bool {
	relative, err := filepath.Rel(base, candidate)
	return err == nil && filepath.IsLocal(relative)
}

func openPrivateRoot(path string) (*os.Root, identity, string, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, identity{}, "", ErrPolicy
	}
	before, err := os.Lstat(path)
	if err != nil || !before.IsDir() || before.Mode().Perm()&0077 != 0 {
		return nil, identity{}, "", ErrPolicy
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, identity{}, "", err
	}
	root, err := os.OpenRoot(canonical)
	if err != nil {
		return nil, identity{}, "", err
	}
	file, err := root.Open(".")
	if err != nil {
		root.Close()
		return nil, identity{}, "", err
	}
	defer file.Close()
	opened, e := file.Stat()
	id, st, err := stat(file)
	if e != nil || err != nil || !os.SameFile(before, opened) || st.Uid != uint32(os.Geteuid()) {
		root.Close()
		return nil, identity{}, "", ErrPolicy
	}
	return root, id, canonical, nil
}

func stat(f *os.File) (identity, unix.Stat_t, error) {
	var st unix.Stat_t
	err := unix.Fstat(int(f.Fd()), &st)
	return identity{uint64(st.Dev), uint64(st.Ino)}, st, err
}

func (m *Manager) Close() error {
	var err error
	if m.lock != nil {
		err = m.lock.Close()
	}
	return errors.Join(err, m.src.Close(), m.dst.Close())
}

func mediaPath(s string) bool {
	if !filepath.IsLocal(s) || filepath.Clean(s) != s || len(s) > 512 || strings.ContainsAny(s, "\\:\r\n\x00") {
		return false
	}
	for _, v := range strings.Split(s, string(filepath.Separator)) {
		if strings.HasPrefix(v, ".") || strings.HasSuffix(v, " ") || strings.HasSuffix(v, ".") {
			return false
		}
	}
	switch strings.ToLower(filepath.Ext(s)) {
	case ".mkv", ".mp4", ".m4v", ".avi", ".ts", ".webm":
		return true
	}
	return false
}

func (p Plan) validate() error {
	if !p.Complete || p.Bytes < 1 || len(p.SHA256) != 64 || strings.ToLower(p.SHA256) != p.SHA256 {
		return ErrEvidence
	}
	if _, err := hex.DecodeString(p.SHA256); err != nil {
		return ErrEvidence
	}
	if !key.MatchString(p.ID) || !key.MatchString(p.Library) || !key.MatchString(p.Backend) ||
		!key.MatchString(p.Receipt) || !key.MatchString(p.Asset) || !mediaPath(p.Source) || !mediaPath(p.Destination) ||
		(p.Policy != Copy && p.Policy != Hardlink) {
		return ErrPolicy
	}
	return nil
}

// Import is idempotent for the same immutable plan. Existing destinations
// are never overwritten nor deduplicated by filename or checksum alone.
func (m *Manager) Import(ctx context.Context, p Plan) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := p.validate(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := m.checkRoots(); err != nil {
		return err
	}
	op := stateDir + "/" + p.ID
	if err := m.mkdir(op, 0700); err != nil {
		return err
	}
	intent := op + "/intent.json"
	r := record{Plan: p, SourceRoot: m.srcID, DestinationRoot: m.dstID}
	if err := m.read(intent, &r); errors.Is(err, fs.ErrNotExist) {
		if err := m.persist(op, "intent.json", r); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if r.Plan != p || r.SourceRoot != m.srcID || r.DestinationRoot != m.dstID {
		return ErrEvidence
	}
	stage := op + "/staged"
	var saved record
	if err := m.read(op+"/published.json", &saved); err == nil {
		if saved.Plan != p || saved.SourceRoot != m.srcID || saved.DestinationRoot != m.dstID {
			return ErrEvidence
		}
		id, err := checkFile(ctx, m.dst, p.Destination, p)
		if err != nil || id != saved.Staged {
			return ErrEvidence
		}
		return nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := m.read(op+"/sealed.json", &saved); errors.Is(err, fs.ErrNotExist) {
		if _, err := m.dst.Lstat(p.Destination); !errors.Is(err, fs.ErrNotExist) {
			if err == nil {
				return ErrCollision
			}
			return err
		}
		if err := m.makeStage(ctx, stage, p); err != nil {
			return err
		}
		id, err := checkFile(ctx, m.dst, stage, p)
		if err != nil {
			return err
		}
		r.Staged = id
		if err := m.persist(op, "sealed.json", r); err != nil {
			return err
		}
	} else if err != nil {
		return err
	} else {
		if saved.Plan != p || saved.SourceRoot != m.srcID || saved.DestinationRoot != m.dstID {
			return ErrEvidence
		}
		r = saved
	}
	id, err := checkFile(ctx, m.dst, stage, p)
	if err != nil || id != r.Staged {
		return ErrEvidence
	}
	parent := filepath.Dir(p.Destination)
	if err := m.makeParents(parent); err != nil {
		return err
	}
	if err := m.checkRoots(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := m.dst.Link(stage, p.Destination); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	m.hook("published_link")
	id, err = checkFile(ctx, m.dst, p.Destination, p)
	if err != nil || id != r.Staged {
		return ErrCollision
	}
	if err := syncDir(m.dst, parent); err != nil {
		return err
	}
	return m.persist(op, "published.json", r)
}

// Confirmed verifies a published journal and its exact owned file without
// retrying, adopting, or changing filesystem state.
func (m *Manager) Confirmed(ctx context.Context, p Plan) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := p.validate(); err != nil {
		return false, err
	}
	if err := m.checkRoots(); err != nil {
		return false, err
	}
	var saved record
	if err := m.read(stateDir+"/"+p.ID+"/published.json", &saved); errors.Is(err, fs.ErrNotExist) || errors.Is(err, ErrPolicy) {
		// A new fixture has no operation directory. Do not disguise an
		// unsafe existing directory as a missing journal.
		if _, statErr := m.dst.Lstat(stateDir + "/" + p.ID); errors.Is(statErr, fs.ErrNotExist) {
			return false, nil
		}
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, err
	} else if err != nil {
		return false, err
	}
	if saved.Plan != p || saved.SourceRoot != m.srcID || saved.DestinationRoot != m.dstID {
		return false, ErrEvidence
	}
	id, err := checkFile(ctx, m.dst, p.Destination, p)
	if err != nil || id != saved.Staged {
		return false, ErrEvidence
	}
	return true, nil
}

func (m *Manager) checkRoots() error {
	for _, v := range []struct {
		root *os.Root
		id   identity
	}{{m.src, m.srcID}, {m.dst, m.dstID}} {
		before, err := os.Lstat(v.root.Name())
		if err != nil || !before.IsDir() || before.Mode().Perm()&0077 != 0 {
			return ErrPolicy
		}
		current, err := os.Open(v.root.Name())
		if err != nil {
			return err
		}
		info, infoErr := current.Stat()
		id, st, e := stat(current)
		current.Close()
		if e != nil || infoErr != nil || !os.SameFile(before, info) || id != v.id || st.Uid != uint32(os.Geteuid()) {
			return ErrPolicy
		}
	}
	return nil
}

func (m *Manager) makeStage(ctx context.Context, stage string, p Plan) error {
	f, err := openRegular(m.src, p.Source)
	if err != nil {
		return err
	}
	defer f.Close()
	id, st, err := stat(f)
	if err != nil || st.Size != p.Bytes || id.Device != m.srcID.Device {
		return ErrEvidence
	}
	if p.Policy == Hardlink {
		if id.Device != m.dstID.Device || st.Mode&0222 != 0 {
			return ErrPolicy
		}
		if err := verify(ctx, f, p); err != nil {
			return err
		}
		// Link requires both names to be under one Root. Use trusted,
		// already pinned roots and a descriptor-relative kernel link.
		src, err := m.src.Open(filepath.Dir(p.Source))
		if err != nil {
			return err
		}
		defer src.Close()
		dst, err := m.dst.Open(filepath.Dir(stage))
		if err != nil {
			return err
		}
		defer dst.Close()
		if err := unix.Linkat(int(src.Fd()), filepath.Base(p.Source), int(dst.Fd()), filepath.Base(stage), 0); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
		m.hook("hardlinked")
		got, err := checkFile(ctx, m.dst, stage, p)
		if err != nil || got != id {
			return ErrEvidence
		}
		return syncDir(m.dst, filepath.Dir(stage))
	}
	if err := m.capacity(p.Bytes); err != nil {
		return err
	}
	out, err := m.dst.OpenFile(stage, os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0600)
	if err != nil {
		return err
	}
	defer out.Close()
	_, file, err := stat(out)
	if err != nil || file.Mode&unix.S_IFMT != unix.S_IFREG || file.Nlink != 1 || file.Uid != uint32(os.Geteuid()) {
		return ErrPolicy
	}
	if err := out.Truncate(0); err != nil {
		return err
	}
	buff := make([]byte, 128*1024)
	hash := sha256.New()
	n, err := io.CopyBuffer(io.MultiWriter(out, hash), io.LimitReader(contextReader{ctx, f, func() { m.hook("copying") }}, p.Bytes), buff)
	if err != nil {
		return err
	}
	_, after, err := stat(f)
	if err != nil || n != p.Bytes || after.Size != p.Bytes || hex.EncodeToString(hash.Sum(nil)) != p.SHA256 {
		return ErrEvidence
	}
	if err := out.Sync(); err != nil {
		return err
	}
	return syncDir(m.dst, filepath.Dir(stage))
}

func (m *Manager) capacity(bytes int64) error {
	f, err := m.dst.Open(".")
	if err != nil {
		return err
	}
	defer f.Close()
	var st unix.Statfs_t
	if err := unix.Fstatfs(int(f.Fd()), &st); err != nil {
		return err
	}
	block := uint64(st.Bsize)
	needed := uint64(bytes) + m.minFree
	if block == 0 || needed < m.minFree || uint64(st.Bavail) < needed/block+1 {
		return ErrCapacity
	}
	return nil
}

func (m *Manager) hook(stage string) {
	if m.stageHook != nil {
		m.stageHook(stage)
	}
}

type contextReader struct {
	ctx  context.Context
	f    io.Reader
	read func()
}

func (r contextReader) Read(b []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := r.f.Read(b)
	if r.read != nil {
		r.read()
	}
	return n, err
}

func openRegular(root *os.Root, name string) (*os.File, error) {
	if err := checkDirs(root, filepath.Dir(name)); err != nil {
		return nil, err
	}
	f, err := root.OpenFile(name, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	_, st, err := stat(f)
	if err != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Uid != uint32(os.Geteuid()) {
		f.Close()
		return nil, ErrPolicy
	}
	return f, nil
}

func checkFile(ctx context.Context, root *os.Root, name string, p Plan) (identity, error) {
	f, err := openRegular(root, name)
	if err != nil {
		return identity{}, err
	}
	defer f.Close()
	id, _, err := stat(f)
	if err != nil {
		return identity{}, err
	}
	return id, verify(ctx, f, p)
}

func verify(ctx context.Context, f *os.File, p Plan) error {
	_, st, err := stat(f)
	if err != nil || st.Size != p.Bytes {
		return ErrEvidence
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(contextReader{ctx: ctx, f: f}, p.Bytes))
	_, after, afterErr := stat(f)
	if err != nil {
		return err
	}
	if afterErr != nil || n != p.Bytes || after.Size != st.Size || hex.EncodeToString(h.Sum(nil)) != p.SHA256 {
		return ErrEvidence
	}
	return nil
}

func checkDirs(root *os.Root, dir string) error {
	for dir != "." {
		st, err := root.Lstat(dir)
		if err != nil || !st.IsDir() || st.Mode().Perm()&0022 != 0 {
			return ErrPolicy
		}
		dir = filepath.Dir(dir)
	}
	return nil
}

func (m *Manager) mkdir(dir string, mode fs.FileMode) error {
	if err := m.checkDestinationDirectory(filepath.Dir(dir)); err != nil {
		return err
	}
	if err := m.dst.Mkdir(dir, mode); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	if err := m.checkDestinationDirectory(dir); err != nil {
		return err
	}
	return syncDir(m.dst, filepath.Dir(dir))
}

func (m *Manager) checkDestinationDirectory(dir string) error {
	if err := checkDirs(m.dst, dir); err != nil {
		return err
	}
	f, err := m.dst.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	id, st, err := stat(f)
	if err != nil || st.Mode&unix.S_IFMT != unix.S_IFDIR || id.Device != m.dstID.Device || st.Uid != uint32(os.Geteuid()) {
		return ErrPolicy
	}
	return nil
}

func (m *Manager) makeParents(dir string) error {
	if dir == "." {
		return nil
	}
	if err := m.makeParents(filepath.Dir(dir)); err != nil {
		return err
	}
	return m.mkdir(dir, 0700)
}

func syncDir(root *os.Root, name string) error {
	f, err := root.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func (m *Manager) read(name string, r *record) error {
	f, err := openRegular(m.dst, name)
	if err != nil {
		return err
	}
	defer f.Close()
	body, err := io.ReadAll(io.LimitReader(f, 8193))
	if err != nil {
		return err
	}
	if len(body) > 8192 {
		return ErrEvidence
	}
	return json.Unmarshal(body, r)
}

func (m *Manager) persist(dir, name string, r record) error {
	f, err := m.dst.OpenFile(dir+"/journal-next", os.O_CREATE|os.O_WRONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, info, err := stat(f)
	if err != nil || info.Mode&unix.S_IFMT != unix.S_IFREG || info.Nlink != 1 || info.Uid != uint32(os.Geteuid()) {
		return ErrPolicy
	}
	if err := f.Truncate(0); err != nil {
		return err
	}
	if err := json.NewEncoder(f).Encode(r); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := m.dst.Rename(dir+"/journal-next", dir+"/"+name); err != nil {
		return err
	}
	return syncDir(m.dst, dir)
}
