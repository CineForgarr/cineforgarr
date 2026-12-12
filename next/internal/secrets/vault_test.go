package secrets

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPlaintextVaultPermissionsReplacementAndRedaction(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "secrets.json")
	v, err := Open(path, "")
	if err != nil {
		t.Fatal(err)
	}
	if v.Encrypted() {
		t.Fatal("plaintext vault reported encryption")
	}
	if err := v.Put("indexer-a", "sekret-value-1"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("secret file mode: %v %v", info.Mode(), err)
	}
	if err := v.Put("indexer-a", "sekret-value-2"); err != nil {
		t.Fatal(err)
	}
	v, err = Open(path, "")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := v.Resolve("indexer-a"); got != "sekret-value-2" {
		t.Fatalf("replacement not persisted: %q", got)
	}
	if s := fmt.Sprintf("%v %#v", v, v); strings.Contains(s, "sekret") {
		t.Fatal("vault formatting leaked a value")
	}
	msg := v.Redact(`GET /api?t=search&apikey=sekret-value-2&q=x failed: sekret-value-2 token=abc`)
	if strings.Contains(msg, "sekret") || strings.Contains(msg, "abc") {
		t.Fatalf("redaction leaked: %s", msg)
	}
	for _, bad := range []string{"", "Upper", "../x", strings.Repeat("a", 65)} {
		if err := v.Put(bad, "x"); !errors.Is(err, ErrInvalidSlot) {
			t.Fatalf("slot %q accepted", bad)
		}
	}
	if err := v.Put("ok", "line\nbreak"); !errors.Is(err, ErrInvalidValue) {
		t.Fatal("control characters accepted")
	}
	if err := v.Delete("indexer-a"); err != nil || v.Has("indexer-a") {
		t.Fatal("delete failed")
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path, ""); !errors.Is(err, ErrPermissions) {
		t.Fatalf("world-readable secret file accepted: %v", err)
	}
}

func TestEncryptedVaultSealsValuesAndRefusesModeMismatch(t *testing.T) {
	dir := t.TempDir()
	keyDir := t.TempDir()
	keyFile := filepath.Join(keyDir, "secret.key")
	if err := GenerateKeyFile(keyFile); err != nil {
		t.Fatal(err)
	}
	if err := GenerateKeyFile(keyFile); err == nil {
		t.Fatal("key file overwritten")
	}
	path := filepath.Join(dir, "secrets.json")
	v, err := Open(path, keyFile)
	if err != nil {
		t.Fatal(err)
	}
	if !v.Encrypted() {
		t.Fatal("encryption not active")
	}
	if err := v.Put("indexer-a", "very-secret-api-key"); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), "very-secret") {
		t.Fatal("plaintext value found in encrypted store")
	}
	v2, err := Open(path, keyFile)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := v2.Resolve("indexer-a"); err != nil || got != "very-secret-api-key" {
		t.Fatalf("decrypt: %q %v", got, err)
	}
	if _, err := Open(path, ""); !errors.Is(err, ErrKeyMismatch) {
		t.Fatalf("encrypted store opened without key: %v", err)
	}
	other := filepath.Join(keyDir, "other.key")
	if err := GenerateKeyFile(other); err != nil {
		t.Fatal(err)
	}
	v3, err := Open(path, other)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v3.Resolve("indexer-a"); !errors.Is(err, ErrCorruptedSecret) {
		t.Fatalf("wrong key decrypted: %v", err)
	}
	if err := os.Chmod(keyFile, 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path, keyFile); !errors.Is(err, ErrPermissions) {
		t.Fatal("group-readable key accepted")
	}
}
