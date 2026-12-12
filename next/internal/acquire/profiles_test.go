package acquire

import (
	"path/filepath"
	"reflect"
	"testing"

	"github.com/cineforgarr/cineforgarr/next/internal/release"
)

func TestQualityProfilePersistsExplicitPolicy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "profiles.sqlite")
	s, err := Open(bg, path)
	if err != nil {
		t.Fatal(err)
	}
	p := release.Profile{Key: "fixture-a", Label: "Fixture", AllowUpgrades: true, UpgradeCutoff: "1080p",
		Selection: release.Preferences{QualityFallback: []string{"1080p", "720p"}, AllowedLanguages: []string{"fr"}}}
	err = s.SaveProfile(bg, p)
	closeErr := s.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("save %v close %v", err, closeErr)
	}
	s, err = Open(bg, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, err := s.Profile(bg, p.Key)
	if err != nil || !reflect.DeepEqual(got, p) {
		t.Fatalf("reopened profile %+v (%v)", got, err)
	}
	p.Selection.QualityFallback = []string{"720p", "720p"}
	if err := s.SaveProfile(bg, p); err == nil {
		t.Fatal("invalid profile displaced the saved one")
	}
}
