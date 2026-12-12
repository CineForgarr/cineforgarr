// Package secrets stores provider credentials outside the application
// database in a private file. Values are never returned by listing APIs and
// are never written to logs by this package.
//
// Storage protection: the file is created with mode 0600 in a directory the
// operator controls and is refused when group/world permissions are present.
// When a key file is configured, each value is sealed with AES-256-GCM using
// the slot name as additional data. Without a key file, values are stored as
// plaintext protected only by file permissions; Encrypted reports which mode
// is active. Encryption only helps when the key file is kept separately from
// the data directory and its backups.
package secrets

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode"
)

var (
	ErrNotFound        = errors.New("credential slot not configured")
	ErrInvalidSlot     = errors.New("invalid credential slot name")
	ErrInvalidValue    = errors.New("invalid credential value")
	ErrPermissions     = errors.New("secret file or key file permissions are too broad")
	ErrKeyMismatch     = errors.New("secret store encryption mode does not match configuration")
	ErrCorruptedSecret = errors.New("secret store entry cannot be opened")
)

var slotName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

type fileFormat struct {
	Version   int               `json:"version"`
	Encrypted bool              `json:"encrypted"`
	Entries   map[string]string `json:"entries"`
}

type Vault struct {
	mu   sync.Mutex
	path string
	aead cipher.AEAD
	data fileFormat
}

func private(info os.FileInfo) bool {
	return info.Mode().IsRegular() && info.Mode().Perm()&0o077 == 0
}

func loadKey(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !private(info) {
		return nil, ErrPermissions
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	text := strings.TrimSpace(string(raw))
	if len(text) == 64 {
		if k, err := hex.DecodeString(text); err == nil {
			return k, nil
		}
	}
	if len(raw) == 32 {
		return raw, nil
	}
	return nil, errors.New("secret key file must contain 32 raw bytes or 64 hex characters")
}

// GenerateKeyFile writes a new random 256-bit key as hex with mode 0600. It
// refuses to overwrite an existing file.
func GenerateKeyFile(path string) error {
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.WriteString(hex.EncodeToString(k) + "\n")
	return errors.Join(werr, f.Sync(), f.Close())
}

// Open loads or initializes the store at path. keyFile may be empty.
func Open(path, keyFile string) (*Vault, error) {
	if !filepath.IsAbs(path) {
		return nil, errors.New("secret store path must be absolute")
	}
	v := &Vault{path: path, data: fileFormat{Version: 1, Entries: map[string]string{}}}
	if keyFile != "" {
		k, err := loadKey(keyFile)
		if err != nil {
			return nil, err
		}
		block, err := aes.NewCipher(k)
		if err != nil {
			return nil, err
		}
		if v.aead, err = cipher.NewGCM(block); err != nil {
			return nil, err
		}
	}
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		v.data.Encrypted = v.aead != nil
		return v, nil
	case err != nil:
		return nil, err
	case !private(info):
		return nil, ErrPermissions
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &v.data); err != nil || v.data.Version != 1 {
		return nil, ErrCorruptedSecret
	}
	if v.data.Entries == nil {
		v.data.Entries = map[string]string{}
	}
	if v.data.Encrypted != (v.aead != nil) {
		if len(v.data.Entries) != 0 {
			return nil, ErrKeyMismatch
		}
		v.data.Encrypted = v.aead != nil
	}
	return v, nil
}

func (v *Vault) Encrypted() bool { return v.aead != nil }

func validValue(s string) bool {
	return len(s) > 0 && len(s) <= 4096 && strings.IndexFunc(s, unicode.IsControl) < 0
}

func (v *Vault) seal(slot, value string) (string, error) {
	if v.aead == nil {
		return value, nil
	}
	nonce := make([]byte, v.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(v.aead.Seal(nonce, nonce, []byte(value), []byte(slot))), nil
}

func (v *Vault) open(slot, stored string) (string, error) {
	if v.aead == nil {
		return stored, nil
	}
	raw, err := base64.StdEncoding.DecodeString(stored)
	if err != nil || len(raw) < v.aead.NonceSize() {
		return "", ErrCorruptedSecret
	}
	plain, err := v.aead.Open(nil, raw[:v.aead.NonceSize()], raw[v.aead.NonceSize():], []byte(slot))
	if err != nil {
		return "", ErrCorruptedSecret
	}
	return string(plain), nil
}

// persist writes atomically: temp file (0600) in the same directory, fsync,
// rename, directory fsync.
func (v *Vault) persist() error {
	encoded, err := json.Marshal(v.data)
	if err != nil {
		return err
	}
	dir := filepath.Dir(v.path)
	tmp, err := os.CreateTemp(dir, ".secrets-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(encoded); err != nil {
		tmp.Close()
		return err
	}
	if err := errors.Join(tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	if err := os.Rename(name, v.path); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

// Put creates or replaces a credential.
func (v *Vault) Put(slot, value string) error {
	if !slotName.MatchString(slot) {
		return ErrInvalidSlot
	}
	if !validValue(value) {
		return ErrInvalidValue
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	sealed, err := v.seal(slot, value)
	if err != nil {
		return err
	}
	prior, had := v.data.Entries[slot]
	v.data.Entries[slot] = sealed
	if err := v.persist(); err != nil {
		if had {
			v.data.Entries[slot] = prior
		} else {
			delete(v.data.Entries, slot)
		}
		return err
	}
	return nil
}

func (v *Vault) Delete(slot string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	prior, ok := v.data.Entries[slot]
	if !ok {
		return nil
	}
	delete(v.data.Entries, slot)
	if err := v.persist(); err != nil {
		v.data.Entries[slot] = prior
		return err
	}
	return nil
}

func (v *Vault) Has(slot string) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	_, ok := v.data.Entries[slot]
	return ok
}

// Slots lists configured slot names only.
func (v *Vault) Slots() []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	out := make([]string, 0, len(v.data.Entries))
	for k := range v.data.Entries {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func (v *Vault) Resolve(slot string) (string, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	stored, ok := v.data.Entries[slot]
	if !ok {
		return "", ErrNotFound
	}
	return v.open(slot, stored)
}

// ResolveIndexerKey satisfies the indexer credential resolver.
func (v *Vault) ResolveIndexerKey(_ context.Context, slot string) (string, error) {
	return v.Resolve(slot)
}

// Redact replaces every stored credential value (and common query forms of
// API keys) in s. Use it before logging or returning diagnostics.
func (v *Vault) Redact(s string) string {
	v.mu.Lock()
	values := make([]string, 0, len(v.data.Entries))
	for slot, stored := range v.data.Entries {
		if plain, err := v.open(slot, stored); err == nil && len(plain) >= 4 {
			values = append(values, plain)
		}
	}
	v.mu.Unlock()
	for _, val := range values {
		s = strings.ReplaceAll(s, val, "[redacted]")
	}
	return RedactQuery(s)
}

var queryKey = regexp.MustCompile(`(?i)((?:api_?key|apikey|token|password|secret)=)[^&\s"']+`)

// RedactQuery removes credential-looking query parameter values.
func RedactQuery(s string) string { return queryKey.ReplaceAllString(s, "${1}[redacted]") }

func (v *Vault) String() string   { return "secret store (values redacted)" }
func (v *Vault) GoString() string { return v.String() }
