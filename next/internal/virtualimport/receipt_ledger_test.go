package virtualimport

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func digest(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

// stubSource answers with a scripted record or error.
type stubSource struct {
	rec ReceiptRecord
	err error
}

func (s stubSource) LookupReceipt(context.Context, string) (ReceiptRecord, error) {
	return s.rec, s.err
}

func TestCheckedReceiptLedgerEnforcesContract(t *testing.T) {
	outage := errors.New("fixture storage ledger timeout")
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		src     ReceiptRecordSource
		want    string
		wantErr error
	}{
		{"present", stubSource{rec: ReceiptRecord{StorageID: "f1", Receipt: "r1", State: ReceiptPresent}}, "r1", nil},
		{"removed_is_a_mismatch", stubSource{rec: ReceiptRecord{StorageID: "f1", Receipt: "r1", State: ReceiptRemoved}}, "", nil},
		{"unknown_is_a_mismatch", stubSource{err: ErrReceiptUnknown}, "", nil},
		{"wrapped_unknown", stubSource{err: fmt.Errorf("lookup: %w", ErrReceiptUnknown)}, "", nil},
		{"outage_propagates", stubSource{err: outage}, "", outage},
		{"other_storage_id_echoed", stubSource{rec: ReceiptRecord{StorageID: "f2", Receipt: "r1", State: ReceiptPresent}}, "", ErrReceiptLedgerContract},
		{"empty_receipt", stubSource{rec: ReceiptRecord{StorageID: "f1", State: ReceiptPresent}}, "", ErrReceiptLedgerContract},
		{"unknown_state", stubSource{rec: ReceiptRecord{StorageID: "f1", Receipt: "r1", State: "pending"}}, "", ErrReceiptLedgerContract},
		{"no_source", nil, "", ErrReceiptLedgerContract},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := CheckedReceiptLedger{Source: tc.src}.FileReceipt(ctx, "f1")
			if got != tc.want || !errors.Is(err, tc.wantErr) || (tc.wantErr == nil && err != nil) {
				t.Fatalf("got %q %v, want %q %v", got, err, tc.want, tc.wantErr)
			}
		})
	}
	if _, err := (CheckedReceiptLedger{Source: stubSource{}}).FileReceipt(ctx, ""); !errors.Is(err, ErrReceiptLedgerContract) {
		t.Fatalf("empty storage ID: %v", err)
	}
}

func TestReceiptLedgerExportVerification(t *testing.T) {
	good, sum, err := EncodeReceiptLedgerExport("synthetic", []ReceiptRecord{
		{StorageID: "f1", Receipt: "r1", State: ReceiptPresent},
		{StorageID: "f2", Receipt: "r1", State: ReceiptRemoved},
	})
	if err != nil {
		t.Fatal(err)
	}
	export, err := LoadReceiptLedgerExport(good, sum)
	if err != nil || export.SHA256 != sum || export.Source != "synthetic" {
		t.Fatalf("valid export: %v", err)
	}
	ledger := CheckedReceiptLedger{Source: export}
	if r, err := ledger.FileReceipt(context.Background(), "f1"); r != "r1" || err != nil {
		t.Fatalf("present: %q %v", r, err)
	}
	if r, err := ledger.FileReceipt(context.Background(), "f2"); r != "" || err != nil {
		t.Fatalf("removed: %q %v", r, err)
	}
	if r, err := ledger.FileReceipt(context.Background(), "f3"); r != "" || err != nil {
		t.Fatalf("unknown: %q %v", r, err)
	}

	pinned := func(doc string) ([]byte, string) { return []byte(doc), digest([]byte(doc)) }
	const head = `{"format":"cineforgarr-storage-receipt-export","version":1,"source":"synthetic","entries":`
	for _, tc := range []struct {
		name string
		data []byte
		sum  string
	}{
		{"untrusted_digest", good, strings.Repeat("0", 64)},
		{"missing_digest", good, ""},
		{"edited_after_pinning", append([]byte(nil), good[:len(good)-2]...), sum},
		{"empty", nil, digest(nil)},
		{"oversized", make([]byte, MaxReceiptExportBytes+1), digest(make([]byte, MaxReceiptExportBytes+1))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := LoadReceiptLedgerExport(tc.data, tc.sum); !errors.Is(err, ErrReceiptExport) {
				t.Fatalf("accepted: %v", err)
			}
		})
	}
	for name, doc := range map[string]string{
		"duplicate_key":        head + `[{"storage_id":"f1","receipt":"r1","state":"present"}],"entries":[]}`,
		"case_variant_key":     head + `[{"storage_id":"f1","Storage_ID":"f9","receipt":"r1","state":"present"}]}`,
		"unknown_field":        head + `[{"storage_id":"f1","receipt":"r1","state":"present","bytes":5}]}`,
		"trailing_content":     head + `[{"storage_id":"f1","receipt":"r1","state":"present"}]} {}`,
		"duplicate_storage_id": head + `[{"storage_id":"f1","receipt":"r1","state":"present"},{"storage_id":"f1","receipt":"r2","state":"present"}]}`,
		"missing_receipt":      head + `[{"storage_id":"f1","receipt":"","state":"present"}]}`,
		"missing_storage_id":   head + `[{"receipt":"r1","state":"present"}]}`,
		"unknown_state":        head + `[{"storage_id":"f1","receipt":"r1","state":"materializing"}]}`,
		"no_entries":           head + `[]}`,
		"wrong_format":         `{"format":"other","version":1,"source":"synthetic","entries":[{"storage_id":"f1","receipt":"r1","state":"present"}]}`,
		"future_version":       `{"format":"cineforgarr-storage-receipt-export","version":2,"source":"synthetic","entries":[{"storage_id":"f1","receipt":"r1","state":"present"}]}`,
		"no_source":            `{"format":"cineforgarr-storage-receipt-export","version":1,"source":"","entries":[{"storage_id":"f1","receipt":"r1","state":"present"}]}`,
		"deep_nesting":         head + `[{"storage_id":"f1","receipt":"r1","state":"present","x":{"a":{"b":{"c":{"d":{"e":{"f":{"g":{"h":{}}}}}}}}}}]}`,
		"not_an_object":        `[1,2,3]`,
	} {
		t.Run(name, func(t *testing.T) {
			data, sum := pinned(doc)
			if _, err := LoadReceiptLedgerExport(data, sum); !errors.Is(err, ErrReceiptExport) {
				t.Fatalf("accepted malformed export: %v", err)
			}
		})
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "export.json")
	if err := os.WriteFile(path, good, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenReceiptLedgerExport(path, sum); err != nil {
		t.Fatalf("regular file: %v", err)
	}
	link := filepath.Join(dir, "link.json")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenReceiptLedgerExport(link, sum); !errors.Is(err, ErrReceiptExport) {
		t.Fatalf("followed a symlink: %v", err)
	}
	if _, err := OpenReceiptLedgerExport(dir, sum); !errors.Is(err, ErrReceiptExport) {
		t.Fatalf("read a directory: %v", err)
	}
}

// The export adapter drives the route exactly like any other ledger: a
// pinned snapshot that disagrees about any file refuses the whole plan.
func TestBatchRouteWithPinnedReceiptExport(t *testing.T) {
	build := func(t *testing.T, edit func([]ReceiptRecord) []ReceiptRecord) (*routeFixture, error) {
		t.Helper()
		f := newSplitFixture(t, legacyE18Delivered(t))
		var entries []ReceiptRecord
		for e := 1; e <= splitEpisodes; e++ {
			entries = append(entries, ReceiptRecord{StorageID: fmt.Sprintf("file-s01e%02d", e), Receipt: routeReceipt, State: ReceiptPresent})
		}
		if edit != nil {
			entries = edit(entries)
		}
		data, sum, err := EncodeReceiptLedgerExport("synthetic-storage", entries)
		if err != nil {
			t.Fatal(err)
		}
		export, err := LoadReceiptLedgerExport(data, sum)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.route.Close(); err != nil {
			t.Fatal(err)
		}
		r, err := OpenBatchRoute(context.Background(), RouteConfig{JournalPath: filepath.Join(f.data, "route.sqlite"),
			RouteRoot: f.routeRoot, LegacyRoot: f.legacy, SourceRoots: []string{f.source}, Resolver: f.resolver,
			Evidence: f.evidence, Legacy: f.legacyReader, Receipts: CheckedReceiptLedger{Source: export}, Libraries: f.libs, Server: f.server})
		if err != nil {
			t.Fatal(err)
		}
		f.route = r
		t.Cleanup(func() { _ = r.Close() })
		_, err = r.Plan(context.Background(), routeBatch, episodeRange(19, 39))
		return f, err
	}
	if _, err := build(t, nil); err != nil {
		t.Fatalf("agreeing export: %v", err)
	}
	for name, edit := range map[string]func([]ReceiptRecord) []ReceiptRecord{
		"selected_file_removed": func(e []ReceiptRecord) []ReceiptRecord { e[29].State = ReceiptRemoved; return e },
		"selected_file_absent":  func(e []ReceiptRecord) []ReceiptRecord { return e[:38] },
		"held_file_other":       func(e []ReceiptRecord) []ReceiptRecord { e[0].Receipt = "fixture-receipt-other"; return e },
		"e18_other_receipt":     func(e []ReceiptRecord) []ReceiptRecord { e[17].Receipt = "fixture-receipt-other"; return e },
	} {
		t.Run(name, func(t *testing.T) {
			f, err := build(t, edit)
			if !errors.Is(err, ErrRouteReceipt) {
				t.Fatalf("got %v", err)
			}
			if len(snapshotTree(t, f.routeRoot)) != 1 {
				t.Fatal("refused plan wrote the route root")
			}
			f.assertLegacyUntouched(t)
		})
	}
}
