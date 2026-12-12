package prefs

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDefaultsAndPersistence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	s := Open(path)
	p, err := s.Get()
	if err != nil || p.Advanced {
		t.Fatalf("default = %+v, %v; want Advanced off", p, err)
	}
	if err := s.Set(Preferences{Advanced: true}); err != nil {
		t.Fatal(err)
	}
	if p, err := Open(path).Get(); err != nil || !p.Advanced {
		t.Fatalf("reopened = %+v, %v", p, err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, %v", info.Mode().Perm(), err)
	}
	if err := s.Set(Preferences{}); err != nil {
		t.Fatal(err)
	}
	if p, _ := s.Get(); p.Advanced {
		t.Fatal("Advanced still on after switching off")
	}
}

func TestSetupDraftIsBounded(t *testing.T) {
	s := Open(filepath.Join(t.TempDir(), "preferences.json"))
	good := Preferences{Setup: Setup{Step: 3, Skipped: []string{"sources"}, Plan: map[string]string{"storage": "virtual", "movie_profile": "balanced-1080p"}}}
	if err := s.Set(good); err != nil {
		t.Fatal(err)
	}
	if p, _ := s.Get(); p.Setup.Step != 3 || p.Setup.Plan["storage"] != "virtual" || p.Setup.Skipped[0] != "sources" {
		t.Fatalf("got %+v", p)
	}
	for _, bad := range []Preferences{
		{Setup: Setup{Step: 9}}, {Setup: Setup{Step: -1}},
		{Setup: Setup{Skipped: []string{"elsewhere"}}},
		{Setup: Setup{Plan: map[string]string{"secret": "x"}}},
	} {
		if err := s.Set(bad); err != ErrInvalid {
			t.Fatalf("accepted %+v: %v", bad, err)
		}
	}
}
