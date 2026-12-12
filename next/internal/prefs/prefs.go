// Package prefs stores operator interface preferences that must survive
// restarts and apply on every device, such as Advanced mode. Preferences
// only change what the interface shows; they never change stored settings.
package prefs

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
)

// Preferences is the whole document. The zero value is the default:
// beginner view, Advanced mode off.
type Preferences struct {
	Advanced bool `json:"advanced"`
	// Setup records Getting Started progress so it can be resumed on any
	// device. It is a draft: nothing here changes how the server runs.
	Setup Setup `json:"setup"`
}

// SetupSteps are the Getting Started steps, in order.
var SetupSteps = []string{"welcome", "mediaserver", "storage", "sources", "quality", "preferences", "automation", "review", "activate"}

// PlanKeys are the draft choices Getting Started may remember. Some also act
// as defaults elsewhere (for example the quality profile preselected when
// adding a title); none changes how the server runs.
var PlanKeys = []string{"mode", "storage", "library", "discovery", "movie_profile", "series_profile", "language", "upgrades", "series_monitor", "destination"}

type Setup struct {
	Step    int               `json:"step"`
	Skipped []string          `json:"skipped"`
	Plan    map[string]string `json:"plan"`
}

// ErrInvalid reports preferences outside the allowed shape.
var ErrInvalid = errors.New("invalid preferences")

// Validate bounds the setup draft so a client cannot store arbitrary data.
func (p Preferences) Validate() error {
	if p.Setup.Step < 0 || p.Setup.Step >= len(SetupSteps) || len(p.Setup.Skipped) > len(SetupSteps) || len(p.Setup.Plan) > len(PlanKeys) {
		return ErrInvalid
	}
	for _, k := range p.Setup.Skipped {
		if !slices.Contains(SetupSteps, k) {
			return ErrInvalid
		}
	}
	for k, v := range p.Setup.Plan {
		if !slices.Contains(PlanKeys, k) || len(v) > 64 {
			return ErrInvalid
		}
	}
	return nil
}

type Store struct {
	mu   sync.Mutex
	path string
}

func Open(path string) *Store { return &Store{path: path} }

// Get returns the stored preferences, or the defaults when none were saved.
func (s *Store) Get() (Preferences, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var p Preferences
	raw, err := os.ReadFile(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return p.normalized(), nil
	}
	if err != nil {
		return p, err
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return p, err
	}
	return p.normalized(), nil
}

func (p Preferences) normalized() Preferences {
	if p.Setup.Skipped == nil {
		p.Setup.Skipped = []string{}
	}
	if p.Setup.Plan == nil {
		p.Setup.Plan = map[string]string{}
	}
	return p
}

// Set replaces the stored preferences atomically with an owner-only file.
func (s *Store) Set(p Preferences) error {
	if err := p.Validate(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".prefs-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), s.path)
}
