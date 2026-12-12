package auth

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAccountPersistenceSessionsAndThrottle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "operator.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	tok := s.SetupToken()
	if len(tok) != 32 || s.Configured() {
		t.Fatal("fresh service must offer a setup token")
	}
	if err := s.Setup(tok, "warden", "long enough password", t0); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), "long enough password") {
		t.Fatal("plaintext password stored")
	}
	info, _ := os.Stat(path)
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("account file mode %v", info.Mode())
	}
	s, err = Open(path)
	if err != nil || !s.Configured() || s.SetupToken() != "" {
		t.Fatalf("reopen: %v", err)
	}
	if err := s.Setup(tok, "x", "another long password", t0); !errors.Is(err, ErrAlreadySetUp) {
		t.Fatalf("second setup: %v", err)
	}
	if _, _, err := s.Login("c", "Warden", "long enough password", t0); !errors.Is(err, ErrBadCredentials) {
		t.Fatal("username must match exactly")
	}
	token, _, err := s.Login("c", "warden", "long enough password", t0)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Authenticate(token, t0.Add(11*time.Hour)); !ok {
		t.Fatal("session expired early")
	}
	if _, ok := s.Authenticate(token, t0.Add(24*time.Hour)); ok {
		t.Fatal("idle timeout not enforced")
	}
	// Absolute lifetime even with continuous activity.
	token, _, _ = s.Login("c", "warden", "long enough password", t0)
	at := t0
	for at.Before(t0.Add(7 * 24 * time.Hour)) {
		at = at.Add(6 * time.Hour)
		if _, ok := s.Authenticate(token, at); !ok && at.Sub(t0) <= 7*24*time.Hour {
			t.Fatalf("active session ended at %v", at.Sub(t0))
		}
	}
	if _, ok := s.Authenticate(token, at.Add(6*time.Hour)); ok {
		t.Fatal("absolute lifetime not enforced")
	}
	for i := range 5 {
		if _, _, err := s.Login("attacker", "warden", "wrong", t0); !errors.Is(err, ErrBadCredentials) {
			t.Fatalf("failure %d: %v", i, err)
		}
	}
	if _, _, err := s.Login("attacker", "warden", "long enough password", t0.Add(30*time.Second)); !errors.Is(err, ErrThrottled) {
		t.Fatal("lockout not applied")
	}
	if _, _, err := s.Login("attacker", "warden", "long enough password", t0.Add(61*time.Second)); err != nil {
		t.Fatalf("lockout did not expire: %v", err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path); !errors.Is(err, ErrPermissions) {
		t.Fatal("world-readable account accepted")
	}
}
