// Package storage keeps the operator's named storage destinations: where new
// movies and series are placed. A destination is a label over exactly one
// storage root served by a storage adapter (virtual first). The registry is
// configuration only: it never moves, copies or deletes media, and a
// destination's root can never be changed once saved, so reconfiguring can
// not silently re-home existing titles.
package storage

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode"
)

// Kinds a destination may use. Only virtual storage is served in this build;
// physical is listed so callers can explain that it is not available.
const (
	KindVirtual  = "virtual"
	KindPhysical = "physical"
)

// MediaKinds a destination can hold.
var MediaKinds = []string{"movie", "series"}

type Destination struct {
	Key         string   `json:"key"`
	Label       string   `json:"label"`
	Description string   `json:"description"`
	Kind        string   `json:"kind"`
	Root        string   `json:"root"`
	Media       []string `json:"media"`
	DefaultFor  []string `json:"default_for"`
}

var (
	ErrInvalid      = errors.New("invalid storage destination")
	ErrNotFound     = errors.New("storage destination not found")
	ErrRootChange   = errors.New("a destination's storage cannot be changed after it is saved; add a new destination instead")
	ErrRootTaken    = errors.New("another destination already uses that storage")
	ErrInUse        = errors.New("titles are stored in this destination, so it cannot be removed")
	ErrUnsupported  = errors.New("that kind of storage is not available in this version")
	keyPattern      = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,47}$`)
	rootPattern     = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	maxDestinations = 32
)

// Normalize trims text and orders the media lists; Validate checks the result.
func (d Destination) Normalize() Destination {
	d.Label, d.Description = strings.TrimSpace(d.Label), strings.TrimSpace(d.Description)
	order := func(in []string) []string {
		out := []string{}
		for _, m := range MediaKinds {
			if slices.Contains(in, m) {
				out = append(out, m)
			}
		}
		return out
	}
	d.Media, d.DefaultFor = order(d.Media), order(d.DefaultFor)
	return d
}

func (d Destination) Validate() error {
	printable := func(s string, max int) bool {
		return len(s) <= max && strings.IndexFunc(s, unicode.IsControl) == -1
	}
	switch {
	case !keyPattern.MatchString(d.Key), !rootPattern.MatchString(d.Root):
		return ErrInvalid
	case d.Label == "" || !printable(d.Label, 80) || !printable(d.Description, 240):
		return ErrInvalid
	case d.Kind == KindPhysical:
		return ErrUnsupported
	case d.Kind != KindVirtual:
		return ErrInvalid
	case len(d.Media) == 0:
		return ErrInvalid
	}
	for _, m := range d.DefaultFor {
		if !slices.Contains(d.Media, m) {
			return ErrInvalid
		}
	}
	return nil
}

// Holds reports whether the destination accepts the media kind.
func (d Destination) Holds(media string) bool { return slices.Contains(d.Media, media) }

type Store struct {
	mu   sync.Mutex
	path string
}

func Open(path string) *Store { return &Store{path: path} }

type document struct {
	Schema       int           `json:"schema"`
	Destinations []Destination `json:"destinations"`
}

func (s *Store) load() ([]Destination, error) {
	raw, err := os.ReadFile(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return []Destination{}, nil
	}
	if err != nil {
		return nil, err
	}
	var doc document
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	if doc.Schema != 1 {
		return nil, errors.New("unsupported storage destination registry schema")
	}
	if doc.Destinations == nil {
		doc.Destinations = []Destination{}
	}
	return doc.Destinations, nil
}

func (s *Store) save(list []Destination) error {
	raw, err := json.Marshal(document{Schema: 1, Destinations: list})
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".storage-*")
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

// List returns the saved destinations in a stable order.
func (s *Store) List() ([]Destination, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.load()
}

// Put creates or updates a destination. Becoming the default for a media
// kind takes that role from any other destination. The root of an existing
// destination is fixed.
func (s *Store) Put(d Destination) (Destination, error) {
	d = d.Normalize()
	s.mu.Lock()
	defer s.mu.Unlock()
	list, err := s.load()
	if err != nil {
		return d, err
	}
	list, err = put(list, d)
	if err != nil {
		return d, err
	}
	return d, s.save(list)
}

func put(list []Destination, d Destination) ([]Destination, error) {
	if err := d.Validate(); err != nil {
		return nil, err
	}
	i := slices.IndexFunc(list, func(x Destination) bool { return x.Key == d.Key })
	if i >= 0 && (list[i].Root != d.Root || list[i].Kind != d.Kind) {
		return nil, ErrRootChange
	}
	if slices.ContainsFunc(list, func(x Destination) bool { return x.Key != d.Key && x.Root == d.Root }) {
		return nil, ErrRootTaken
	}
	if i < 0 && len(list) >= maxDestinations {
		return nil, ErrInvalid
	}
	for j := range list {
		if j != i {
			list[j].DefaultFor = slices.DeleteFunc(list[j].DefaultFor, func(m string) bool { return slices.Contains(d.DefaultFor, m) })
		}
	}
	if i >= 0 {
		list[i] = d
	} else {
		list = append(list, d)
	}
	return list, nil
}

// Delete removes a destination unless titles still live in its root.
func (s *Store) Delete(key string, inUse func(root string) (bool, error)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	list, err := s.load()
	if err != nil {
		return err
	}
	i := slices.IndexFunc(list, func(x Destination) bool { return x.Key == key })
	if i < 0 {
		return ErrNotFound
	}
	used, err := inUse(list[i].Root)
	if err != nil {
		return err
	}
	if used {
		return ErrInUse
	}
	return s.save(slices.Delete(list, i, i+1))
}

// PlanMerge checks an entire restore without changing either input or the
// registry. Defaults may move, but an existing key never changes root.
func PlanMerge(current, in []Destination) ([]Destination, error) {
	list := slices.Clone(current)
	for i := range list {
		list[i].DefaultFor = slices.Clone(list[i].DefaultFor)
	}
	keys, defaults := map[string]bool{}, map[string]bool{}
	for _, d := range in {
		d = d.Normalize()
		if keys[d.Key] {
			return nil, fmt.Errorf("destination %q occurs more than once", d.Key)
		}
		keys[d.Key] = true
		for _, m := range d.DefaultFor {
			if defaults[m] {
				return nil, fmt.Errorf("more than one restored destination is the default for %s", m)
			}
			defaults[m] = true
		}
		var err error
		list, err = put(list, d)
		if err != nil {
			return nil, fmt.Errorf("destination %q: %w", d.Key, err)
		}
	}
	return list, nil
}

// Replace revalidates against current state under lock and commits the
// registry in one file replacement. It never deletes destinations.
func (s *Store) Replace(in []Destination) (int, error) {
	if len(in) == 0 {
		return 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	current, err := s.load()
	if err != nil {
		return 0, err
	}
	list, err := PlanMerge(current, in)
	if err != nil {
		return 0, err
	}
	if err := s.save(list); err != nil {
		return 0, err
	}
	return len(in), nil
}
