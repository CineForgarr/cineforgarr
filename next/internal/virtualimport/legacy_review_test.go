//go:build darwin

package virtualimport

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestLegacyReviewRequiresIndependentContinuity(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		change                 func(t *testing.T, p Publication)
		journalSQL             string
		withEvidence, verified bool
		dirStatus, linkStatus  string
	}{
		{"attested", nil, "", true, true, "attested_identity_matches", "exact_recorded_link"},
		{"confirmed_file_identity", nil, `INSERT INTO notifications SELECT asset_id,generation,'confirmed','silo-1' FROM publications;
			UPDATE publications SET media_file_id='silo-1'`, true, true, "attested_identity_matches", "exact_recorded_link"},
		{"confirmed_file_mismatch", nil, `INSERT INTO notifications SELECT asset_id,generation,'confirmed','silo-1' FROM publications;
			UPDATE publications SET media_file_id='silo-2'`, true, false, "attested_identity_matches", "exact_recorded_link"},
		{"confirmed_without_file", nil, `INSERT INTO notifications SELECT asset_id,generation,'confirmed','' FROM publications`,
			true, false, "attested_identity_matches", "exact_recorded_link"},
		{"interrupted_replacement", nil, `UPDATE publications SET state='replacing'`, true, false, "attested_identity_matches", "exact_recorded_link"},
		{"links_alone", nil, "", false, false, "no_independent_attestation", "exact_recorded_link"},
		{"substitution_with_exact_link", func(t *testing.T, p Publication) {
			dir := filepath.Dir(p.LibraryPath)
			if err := os.Rename(dir, dir+"-original"); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(dir, 0750); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(p.SourcePath, p.LibraryPath); err != nil {
				t.Fatal(err)
			}
		}, "", true, false, "identity_discrepancy", "exact_recorded_link"},
		{"altered_link", func(t *testing.T, p Publication) {
			if err := os.Remove(p.LibraryPath); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(p.SourcePath+"-altered", p.LibraryPath); err != nil {
				t.Fatal(err)
			}
		}, "", true, false, "attested_identity_matches", "link_discrepancy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			ctx := t.Context()
			p, err := f.manager.Publish(ctx, "movie-7")
			if err != nil {
				t.Fatal(err)
			}
			// Model a historical guest/host identity mapping before a
			// remount. The guest journal retains its old numbers.
			if _, err := f.manager.db.ExecContext(ctx, "DELETE FROM directory_seals; UPDATE directories SET dev=37,ino=42"); err != nil {
				t.Fatal(err)
			}
			library := f.manager.root
			root, err := os.OpenRoot(library)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			rel, err := filepath.Rel(library, filepath.Dir(p.LibraryPath))
			if err != nil {
				t.Fatal(err)
			}
			if err := root.Remove(filepath.Join(rel, sealName)); err != nil {
				t.Fatal(err)
			}
			rootID, err := legacyIdentity(root, ".")
			if err != nil {
				t.Fatal(err)
			}
			hostID, err := legacyIdentity(root, rel)
			if err != nil {
				t.Fatal(err)
			}
			a := LegacyAttestation{1, library, library, rootID, map[string]LegacyAttestedDirectory{rel: {37, 42, hostID}}}
			path := filepath.Join(f.data, "imports.sqlite")
			if _, err := ReviewLegacyPublication(ctx, path, library, library, nil, ""); err == nil {
				t.Fatal("preview accepted an active manager")
			}
			if err := f.manager.Close(); err != nil {
				t.Fatal(err)
			}
			if tc.change != nil {
				tc.change(t, p)
			}
			if tc.journalSQL != "" {
				raw, err := sql.Open("sqlite", path)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := raw.ExecContext(ctx, tc.journalSQL); err != nil {
					t.Fatal(err)
				}
				if err := raw.Close(); err != nil {
					t.Fatal(err)
				}
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var evidence []byte
			var digest string
			if tc.withEvidence {
				evidence, err = json.Marshal(a)
				if err != nil {
					t.Fatal(err)
				}
				digest = fmt.Sprintf("%x", sha256.Sum256(evidence))
				if _, err := ReviewLegacyPublication(ctx, path, library, library, evidence, "wrong-digest"); err == nil {
					t.Fatal("accepted evidence with a different pin")
				}
			}
			report, err := ReviewLegacyPublication(ctx, path, library, library, evidence, digest)
			if err != nil {
				t.Fatal(err)
			}
			if report.IndependentContinuityEstablished != tc.verified || len(report.Directories) != 1 || len(report.Publications) != 1 ||
				report.Directories[0].Status != tc.dirStatus || report.Publications[0].LinkStatus != tc.linkStatus {
				t.Fatalf("unexpected preview: %+v", report)
			}
			again, err := ReviewLegacyPublication(ctx, path, library, library, evidence, digest)
			if err != nil || report.SHA256 == "" || again.SHA256 != report.SHA256 {
				t.Fatalf("preview was not idempotent: %v", err)
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("preview changed the journal")
			}
			if _, err := root.Lstat(filepath.Join(rel, sealName)); !os.IsNotExist(err) {
				t.Fatal("preview created an ownership witness")
			}
		})
	}
}

func TestLegacyAttestationDecodingIsUnambiguous(t *testing.T) {
	valid := `{"Version":1,"HostRoot":"/h","JournalRoot":"/j","Root":{},"Directories":{"a":{"JournalDevice":1,"JournalInode":2,"Host":{}}}}`
	var a LegacyAttestation
	if err := decodeLegacyAttestation([]byte(valid), &a); err != nil || a.Version != 1 || len(a.Directories) != 1 {
		t.Fatalf("rejected a canonical attestation: %v", err)
	}
	for name, doc := range map[string]string{
		"duplicate_key":      `{"Version":1,"Version":1,"Directories":{}}`,
		"case_variant_key":   `{"Version":1,"version":2,"Directories":{}}`,
		"nested_duplicate":   `{"Version":1,"Directories":{"a":{"JournalDevice":1,"journaldevice":9}}}`,
		"unknown_field":      `{"Version":1,"Directories":{},"Trusted":true}`,
		"trailing_value":     valid + `{}`,
		"array_substitution": `{"Version":1,"Directories":[]}`,
		"truncated":          `{"Version":1,`,
	} {
		t.Run(name, func(t *testing.T) {
			var out LegacyAttestation
			if err := decodeLegacyAttestation([]byte(doc), &out); err == nil {
				t.Fatalf("accepted ambiguous attestation %s", doc)
			}
		})
	}
	deep := `{"a":` + string(bytes.Repeat([]byte(`{"a":`), 20)) + `1` + string(bytes.Repeat([]byte(`}`), 21))
	if err := decodeLegacyAttestation([]byte(deep), &a); err == nil {
		t.Fatal("accepted an excessively nested attestation")
	}
}

func TestLegacyReviewBoundsAttestationSize(t *testing.T) {
	library := t.TempDir()
	oversized := bytes.Repeat([]byte(" "), MaxLegacyAttestationBytes+1)
	digest := fmt.Sprintf("%x", sha256.Sum256(oversized))
	if _, err := ReviewLegacyPublication(t.Context(), filepath.Join(library, "missing.sqlite"), library, library, oversized, digest); err == nil {
		t.Fatal("accepted an oversized attestation")
	}
	if _, err := ReviewLegacyPublication(t.Context(), filepath.Join(library, "missing.sqlite"), library, library, nil, "pinned-without-evidence"); err == nil {
		t.Fatal("accepted a pin without evidence")
	}
}
