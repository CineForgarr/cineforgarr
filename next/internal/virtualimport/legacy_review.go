package virtualimport

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const MaxLegacyAttestationBytes = 1 << 20

// LegacyAttestation is an independently retained, pre-remount mapping of the
// guest journal witnesses to host filesystem identities. The caller must
// authenticate its provenance and get its digest from a separate trusted
// record. A digest computed from a newly assembled manifest is not evidence.
type LegacyAttestation struct {
	Version     int
	HostRoot    string
	JournalRoot string
	Root        LegacyHostIdentity
	Directories map[string]LegacyAttestedDirectory
}

type LegacyHostIdentity struct {
	Device, Inode uint64
	BirthSec      int64
	BirthNsec     int64
	UID, GID      uint32
	Mode          uint32
}

type LegacyAttestedDirectory struct {
	JournalDevice, JournalInode int64
	Host                        LegacyHostIdentity
}

type LegacyDirectoryReview struct {
	Relative   string
	JournalDev int64
	JournalIno int64
	RecordedMS int64
	Host       LegacyHostIdentity
	Status     string
}

type LegacyPublicationReview struct {
	Relative          string
	Generation        int
	JournalState      string
	NotificationState string
	LinkStatus        string
	RecordSHA256      string
}

type LegacyReview struct {
	FormatVersion                    int
	HostRoot, JournalRoot            string
	HostRootIdentity                 LegacyHostIdentity
	AttestationSHA256                string
	IndependentContinuityEstablished bool
	Directories                      []LegacyDirectoryReview
	Publications                     []LegacyPublicationReview
	ProposedAction                   string
	SHA256                           string
}

// ReviewLegacyPublication verifies a stopped workspace, without modifying
// either the database or the library. It never follows publication symlinks
// into provider storage. Path equality proves only link integrity, not host
// directory ownership, provider availability, indexing, or playback.
func ReviewLegacyPublication(ctx context.Context, dbPath, hostRoot, journalRoot string, evidence []byte, trustedSHA256 string) (LegacyReview, error) {
	out := LegacyReview{FormatVersion: 2}
	var attest LegacyAttestation
	if !filepath.IsAbs(journalRoot) || filepath.Clean(journalRoot) != journalRoot || journalRoot == string(filepath.Separator) {
		return out, ErrUnsafePath
	}
	rootPath, err := canonicalDir(hostRoot)
	if err != nil {
		return out, err
	}
	out.HostRoot, out.JournalRoot = rootPath, journalRoot
	if len(evidence) > 0 || trustedSHA256 != "" {
		if len(evidence) == 0 || len(evidence) > MaxLegacyAttestationBytes {
			return out, errors.New("attestation size out of range")
		}
		out.AttestationSHA256 = fmt.Sprintf("%x", sha256.Sum256(evidence))
		if out.AttestationSHA256 != trustedSHA256 {
			return out, errors.New("attestation does not match the independently recorded digest")
		}
		if err := decodeLegacyAttestation(evidence, &attest); err != nil || attest.Version != 1 ||
			attest.HostRoot != rootPath || attest.JournalRoot != journalRoot || len(attest.Directories) == 0 {
			return out, errors.New("invalid or unrelated legacy attestation")
		}
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return out, err
	}
	defer root.Close()
	rootIdentity, rootErr := legacyIdentity(root, ".")
	out.HostRootIdentity = rootIdentity
	clean := rootErr == nil && rootIdentity == attest.Root

	db, closeDB, err := openStoppedLegacyJournal(dbPath, rootPath)
	if err != nil {
		return out, err
	}
	defer closeDB()
	rows, err := db.QueryContext(ctx, "SELECT relative,state,dev,ino,created_at FROM directories ORDER BY relative")
	if err != nil {
		return out, err
	}
	directories := make(map[string]bool)
	for rows.Next() {
		var d LegacyDirectoryReview
		var state string
		if err := rows.Scan(&d.Relative, &state, &d.JournalDev, &d.JournalIno, &d.RecordedMS); err != nil {
			rows.Close()
			return out, err
		}
		parent := filepath.Dir(d.Relative)
		prior, found := attest.Directories[d.Relative]
		var inspectErr error
		switch {
		case !validFolder(d.Relative) || (parent != "." && !directories[parent]):
			d.Status = "unsafe_or_unrecorded_parent"
		default:
			d.Host, inspectErr = legacyIdentity(root, d.Relative)
			switch {
			case inspectErr != nil:
				d.Status = "host_directory_unverified"
			case state != "ready" || d.JournalDev <= 0 || d.JournalIno <= 0:
				d.Status = "journal_directory_not_ready"
			case !found:
				d.Status = "no_independent_attestation"
			case rootErr != nil || rootIdentity != attest.Root || d.Host != prior.Host ||
				d.JournalDev != prior.JournalDevice || d.JournalIno != prior.JournalInode:
				d.Status = "identity_discrepancy"
			default:
				d.Status = "attested_identity_matches"
			}
			directories[d.Relative] = inspectErr == nil
		}
		clean = clean && d.Status == "attested_identity_matches"
		out.Directories = append(out.Directories, d)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return out, err
	}
	clean = clean && len(out.Directories) > 0 && len(out.Directories) == len(attest.Directories)

	rows, err = db.QueryContext(ctx, `SELECT p.library_path,p.source_path,p.generation,p.state,COALESCE(n.state,''),
		p.asset_id,p.source_identity,COALESCE(n.file_id,''),p.media_file_id,p.staging_path
		FROM publications p LEFT JOIN notifications n ON p.asset_id=n.asset_id AND p.generation=n.generation
		WHERE p.state NOT IN ('retired','superseded') ORDER BY p.library_path,p.generation`)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var p LegacyPublicationReview
		var source, destination, assetID, sourceIdentity, fileID, mediaFileID, stagingPath string
		if err := rows.Scan(&destination, &source, &p.Generation, &p.JournalState, &p.NotificationState, &assetID, &sourceIdentity, &fileID, &mediaFileID, &stagingPath); err != nil {
			return out, err
		}
		record, err := json.Marshal([]string{source, destination, assetID, sourceIdentity, fileID, mediaFileID, stagingPath})
		if err != nil {
			return out, err
		}
		p.RecordSHA256 = fmt.Sprintf("%x", sha256.Sum256(record))
		p.Relative, err = filepath.Rel(journalRoot, destination)
		switch {
		case err != nil || !filepath.IsAbs(destination) || filepath.Clean(destination) != destination ||
			!filepath.IsLocal(p.Relative) || !directories[filepath.Dir(p.Relative)] ||
			!filepath.IsAbs(source) || filepath.Clean(source) != source:
			p.LinkStatus = "unverified_path"
		default:
			target, err := root.Readlink(p.Relative)
			switch {
			case err == nil && target == source:
				p.LinkStatus = "exact_recorded_link"
			case errors.Is(err, os.ErrNotExist) && (p.JournalState == "claim" || p.JournalState == "directory_ready"):
				p.LinkStatus = "unpublished_claim"
			default:
				p.LinkStatus = "link_discrepancy"
			}
		}
		switch p.JournalState {
		case "claim", "directory_ready", "published", "requires_intervention":
		default:
			clean = false
		}
		clean = clean && (p.LinkStatus == "exact_recorded_link" || p.LinkStatus == "unpublished_claim") &&
			(p.NotificationState != "confirmed" || (fileID != "" && fileID == mediaFileID))
		out.Publications = append(out.Publications, p)
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	out.IndependentContinuityEstablished = clean
	out.ProposedAction = "hold; no ownership witness or publication changes authorized"
	if clean {
		out.ProposedAction = "submit continuity evidence for review; this tool does not enroll witnesses or resume acquisitions"
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return out, err
	}
	out.SHA256 = fmt.Sprintf("%x", sha256.Sum256(encoded))
	return out, nil
}

// Do not allow a pinned artifact to have multiple interpretations (Go's
// ordinary decoder accepts duplicate and case-variant object keys).
func decodeLegacyAttestation(data []byte, out *LegacyAttestation) error {
	d := json.NewDecoder(bytes.NewReader(data))
	if err := checkLegacyJSONValue(d, 0); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return errors.New("unexpected content after attestation")
	}
	d = json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	return d.Decode(out)
}

func checkLegacyJSONValue(d *json.Decoder, depth int) error {
	if depth > 8 {
		return errors.New("attestation is too deeply nested")
	}
	token, err := d.Token()
	if err != nil {
		return err
	}
	if token != json.Delim('{') {
		if _, ok := token.(json.Delim); ok {
			return errors.New("expected JSON object or scalar")
		}
		return nil
	}
	seen := map[string]bool{}
	for d.More() {
		key, err := d.Token()
		name, valid := key.(string)
		name = strings.ToLower(name)
		if err != nil || !valid || seen[name] {
			return errors.New("invalid or duplicate attestation key")
		}
		seen[name] = true
		if err := checkLegacyJSONValue(d, depth+1); err != nil {
			return err
		}
	}
	_, err = d.Token()
	return err
}

func legacyIdentity(root *os.Root, relative string) (LegacyHostIdentity, error) {
	info, err := root.Lstat(relative)
	if err != nil {
		return LegacyHostIdentity{}, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || info.Mode().Perm()&0022 != 0 || st.Uid != uint32(os.Geteuid()) {
		return LegacyHostIdentity{}, ErrIntervention
	}
	dir, err := root.OpenRoot(relative)
	if err != nil {
		return LegacyHostIdentity{}, err
	}
	defer dir.Close()
	opened, err := dir.Lstat(".")
	if err != nil || !os.SameFile(info, opened) {
		return LegacyHostIdentity{}, ErrIntervention
	}
	sec, nsec := legacyBirth(st)
	id := LegacyHostIdentity{uint64(st.Dev), uint64(st.Ino), sec, nsec, st.Uid, st.Gid, uint32(info.Mode().Perm())}
	if sec <= 0 {
		return id, ErrEvidenceRequired
	}
	return id, nil
}

func openStoppedLegacyJournal(path, library string) (*sql.DB, func(), error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, nil, err
	}
	parent, err := canonicalDir(filepath.Dir(absolute))
	if err != nil {
		return nil, nil, err
	}
	path = filepath.Join(parent, filepath.Base(absolute))
	if contained(library, path) {
		return nil, nil, ErrUnsafePath
	}
	// Same lock path as Open, but neither create it nor allow symlinks.
	f, err := os.OpenFile(path+".lock", os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	closeLock := func() { f.Close() }
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		closeLock()
		return nil, nil, ErrUnsafePath
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		closeLock()
		return nil, nil, fmt.Errorf("stop the publication manager before running the preview: %w", err)
	}
	info, err = os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		closeLock()
		return nil, nil, ErrUnsafePath
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if _, err := os.Lstat(path + suffix); !errors.Is(err, os.ErrNotExist) {
			closeLock()
			return nil, nil, errors.New("journal sidecar present or unreadable; refusing offline preview")
		}
	}
	// Immutable here prevents SQLite from creating sidecars. Only allowed
	// under the stopped manager's exclusive lock with no pending journal.
	dsn := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&immutable=1"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		closeLock()
		return nil, nil, err
	}
	return db, func() { db.Close(); closeLock() }, nil
}
