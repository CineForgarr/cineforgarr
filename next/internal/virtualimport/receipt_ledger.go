package virtualimport

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
)

// The independent receipt verifier answers one question for a batch route:
// which receipt materialized this storage file, according to the storage
// adapter's own records rather than the acquisition ledger. The contract is
// deliberately small so that any read-only source can satisfy it without
// this package assuming the storage provider's schema or API.
//
// What is not known about the real storage provider and must be settled
// before a live adapter exists (known and unknown parts of each are in
// docs/BATCH-3-RECOVERY-APPROVAL.md; idkreceipts.DerivedReceipts is the
// fixture-tested source for job-derived storage IDs):
//   - whether its ledger records the submitting receipt per storage file at
//     all, or only per job;
//   - whether storage file IDs are stable across remounts and re-indexing;
//   - how a read-only export or lookup is obtained without credentials that
//     can also submit or delete;
//   - which independently retained record supplies the trusted digest.

var (
	// ErrReceiptUnknown: the ledger has no record of the storage file. The
	// route treats it as a mismatch, never as an outage.
	ErrReceiptUnknown = errors.New("storage ledger has no record of this storage file")
	// ErrReceiptLedgerContract: the source answered outside the contract.
	ErrReceiptLedgerContract = errors.New("storage receipt ledger answered outside its contract")
	// ErrReceiptExport: an export file failed verification or decoding.
	ErrReceiptExport = errors.New("storage receipt ledger export is not trusted")
)

const (
	ReceiptPresent = "present" // the file is materialized in storage
	ReceiptRemoved = "removed" // the ledger knows the file but it is gone
)

// ReceiptRecord is the storage ledger's record of one file.
type ReceiptRecord struct {
	StorageID string `json:"storage_id"`
	Receipt   string `json:"receipt"`
	State     string `json:"state"`
}

// ReceiptRecordSource is the read-only lookup a storage adapter provides.
// It returns ErrReceiptUnknown for an unknown file; any other error is an
// outage and is propagated unchanged.
type ReceiptRecordSource interface {
	LookupReceipt(ctx context.Context, storageID string) (ReceiptRecord, error)
}

// CheckedReceiptLedger adapts a source to ReceiptLedger and enforces the
// contract: the record must echo the requested storage ID, name a receipt
// and use a known state. Only a present file yields its receipt; an
// unknown or removed file yields "" so the route refuses it as a mismatch.
type CheckedReceiptLedger struct{ Source ReceiptRecordSource }

func (c CheckedReceiptLedger) FileReceipt(ctx context.Context, storageID string) (string, error) {
	if c.Source == nil || storageID == "" {
		return "", ErrReceiptLedgerContract
	}
	rec, err := c.Source.LookupReceipt(ctx, storageID)
	switch {
	case errors.Is(err, ErrReceiptUnknown):
		return "", nil
	case err != nil:
		return "", err
	case rec.StorageID != storageID || rec.Receipt == "":
		return "", ErrReceiptLedgerContract
	case rec.State == ReceiptRemoved:
		return "", nil
	case rec.State != ReceiptPresent:
		return "", ErrReceiptLedgerContract
	}
	return rec.Receipt, nil
}

// MaxReceiptExportBytes bounds an export file.
const MaxReceiptExportBytes = 8 << 20

const receiptExportFormat = "cineforgarr-storage-receipt-export"

// ReceiptLedgerExport is a read-only, digest-pinned snapshot of a storage
// ledger in a format this project defines. It is the offline adapter: an
// owner exports the storage provider's records once, retains the SHA-256
// independently, and the route verifies against that pinned snapshot.
type ReceiptLedgerExport struct {
	SHA256  string
	Source  string
	records map[string]ReceiptRecord
}

type receiptExportDocument struct {
	Format  string          `json:"format"`
	Version int             `json:"version"`
	Source  string          `json:"source"`
	Entries []ReceiptRecord `json:"entries"`
}

// LoadReceiptLedgerExport verifies data against the independently recorded
// digest before decoding anything, then decodes strictly: no duplicate or
// case-variant keys, unknown fields, trailing content or deep nesting, and
// every entry must have a unique storage ID, a receipt and a known state.
func LoadReceiptLedgerExport(data []byte, trustedSHA256 string) (*ReceiptLedgerExport, error) {
	if len(data) == 0 || len(data) > MaxReceiptExportBytes {
		return nil, fmt.Errorf("%w: size out of range", ErrReceiptExport)
	}
	sum := fmt.Sprintf("%x", sha256.Sum256(data))
	if trustedSHA256 == "" || sum != trustedSHA256 {
		return nil, fmt.Errorf("%w: digest does not match the independently recorded digest", ErrReceiptExport)
	}
	d := json.NewDecoder(bytes.NewReader(data))
	if err := checkStrictJSON(d, 0); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrReceiptExport, err)
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, fmt.Errorf("%w: unexpected trailing content", ErrReceiptExport)
	}
	var doc receiptExportDocument
	d = json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&doc); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrReceiptExport, err)
	}
	if doc.Format != receiptExportFormat || doc.Version != 1 || doc.Source == "" || len(doc.Entries) == 0 {
		return nil, fmt.Errorf("%w: unsupported format, version or empty export", ErrReceiptExport)
	}
	out := &ReceiptLedgerExport{SHA256: sum, Source: doc.Source, records: make(map[string]ReceiptRecord, len(doc.Entries))}
	for _, e := range doc.Entries {
		if e.StorageID == "" || e.Receipt == "" || (e.State != ReceiptPresent && e.State != ReceiptRemoved) {
			return nil, fmt.Errorf("%w: incomplete entry", ErrReceiptExport)
		}
		if _, dup := out.records[e.StorageID]; dup {
			return nil, fmt.Errorf("%w: duplicate storage ID", ErrReceiptExport)
		}
		out.records[e.StorageID] = e
	}
	return out, nil
}

// OpenReceiptLedgerExport reads a regular, non-symlink export file without
// following links and verifies it as LoadReceiptLedgerExport does.
func OpenReceiptLedgerExport(path, trustedSHA256 string) (*ReceiptLedgerExport, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > MaxReceiptExportBytes {
		return nil, fmt.Errorf("%w: not a regular file within the size limit", ErrReceiptExport)
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if after, err := f.Stat(); err != nil || !os.SameFile(info, after) {
		return nil, fmt.Errorf("%w: file changed while opening", ErrReceiptExport)
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxReceiptExportBytes+1))
	if err != nil {
		return nil, err
	}
	return LoadReceiptLedgerExport(data, trustedSHA256)
}

func (e *ReceiptLedgerExport) LookupReceipt(_ context.Context, storageID string) (ReceiptRecord, error) {
	rec, ok := e.records[storageID]
	if !ok {
		return ReceiptRecord{}, ErrReceiptUnknown
	}
	return rec, nil
}

// EncodeReceiptLedgerExport renders an export in the canonical format and
// returns its digest. It is used to build synthetic fixtures.
func EncodeReceiptLedgerExport(source string, entries []ReceiptRecord) ([]byte, string, error) {
	b, err := json.MarshalIndent(receiptExportDocument{Format: receiptExportFormat, Version: 1, Source: source, Entries: entries}, "", "  ")
	if err != nil {
		return nil, "", err
	}
	b = append(b, '\n')
	return b, fmt.Sprintf("%x", sha256.Sum256(b)), nil
}

// checkStrictJSON walks one JSON value, refusing duplicate or case-variant
// object keys and nesting deeper than 8 levels. Arrays are allowed.
func checkStrictJSON(d *json.Decoder, depth int) error {
	if depth > 8 {
		return errors.New("too deeply nested")
	}
	token, err := d.Token()
	if err != nil {
		return err
	}
	switch token {
	case json.Delim('['):
		for d.More() {
			if err := checkStrictJSON(d, depth+1); err != nil {
				return err
			}
		}
	case json.Delim('{'):
		seen := map[string]bool{}
		for d.More() {
			key, err := d.Token()
			name, valid := key.(string)
			name = strings.ToLower(name)
			if err != nil || !valid || seen[name] {
				return errors.New("invalid or duplicate key")
			}
			seen[name] = true
			if err := checkStrictJSON(d, depth+1); err != nil {
				return err
			}
		}
	default:
		return nil
	}
	_, err = d.Token()
	return err
}
