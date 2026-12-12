package storage

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestReplaceIsAllOrNothingAndNeverMovesExistingRoots(t *testing.T) {
	s := newStore(t)
	main := Destination{Key: "main", Label: "Main", Root: "main", Kind: KindVirtual, Media: []string{"movie"}, DefaultFor: []string{"movie"}}
	if _, err := s.Put(main); err != nil {
		t.Fatal(err)
	}
	before, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	other := main
	other.Key, other.Root = "other", "other"
	changed := main
	changed.Root, changed.DefaultFor = "different", nil
	if n, err := s.Replace([]Destination{other, changed}); n != 0 || !errors.Is(err, ErrRootChange) {
		t.Fatalf("invalid merge applied %d: %v", n, err)
	}
	after, err := Open(s.path).List()
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("invalid merge changed saved data: %+v %v", after, err)
	}
	for _, in := range [][]Destination{{other, other}, {other, main}} {
		if n, err := s.Replace(in); n != 0 || err == nil {
			t.Fatalf("ambiguous merge accepted (%d): %v", n, err)
		}
	}
	if n, err := s.Replace([]Destination{other}); err != nil || n != 1 {
		t.Fatalf("valid merge: %d %v", n, err)
	}
	after, err = Open(s.path).List()
	if err != nil || len(after) != 2 || after[0].Root != "main" || len(after[0].DefaultFor) != 0 || len(after[1].DefaultFor) != 1 {
		t.Fatalf("merged data: %+v %v", after, err)
	}
}

func newStore(t *testing.T) *Store { return Open(filepath.Join(t.TempDir(), "storage.json")) }

func TestPutValidatesAndKeepsOneDefaultPerMedia(t *testing.T) {
	s := newStore(t)
	a, err := s.Put(Destination{Key: "main", Label: " Main ", Kind: KindVirtual, Root: "fixture", Media: []string{"series", "movie"}, DefaultFor: []string{"movie", "series"}})
	if err != nil || a.Label != "Main" || a.Media[0] != "movie" {
		t.Fatalf("put: %+v %v", a, err)
	}
	if _, err := s.Put(Destination{Key: "kids", Label: "Kids", Kind: KindVirtual, Root: "kids", Media: []string{"movie"}, DefaultFor: []string{"movie"}}); err != nil {
		t.Fatal(err)
	}
	list, _ := s.List()
	if len(list) != 2 || len(list[0].DefaultFor) != 1 || list[0].DefaultFor[0] != "series" || list[1].DefaultFor[0] != "movie" {
		t.Fatalf("defaults not exclusive: %+v", list)
	}
	info, err := os.Stat(s.path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("file mode: %v %v", info, err)
	}
}

func TestRootIsFixedAndUnique(t *testing.T) {
	s := newStore(t)
	d := Destination{Key: "main", Label: "Main", Kind: KindVirtual, Root: "fixture", Media: []string{"movie"}}
	if _, err := s.Put(d); err != nil {
		t.Fatal(err)
	}
	d.Root = "other"
	if _, err := s.Put(d); !errors.Is(err, ErrRootChange) {
		t.Fatalf("root change: %v", err)
	}
	if _, err := s.Put(Destination{Key: "two", Label: "Two", Kind: KindVirtual, Root: "fixture", Media: []string{"movie"}}); !errors.Is(err, ErrRootTaken) {
		t.Fatalf("shared root: %v", err)
	}
	d.Root, d.Label = "fixture", "Renamed"
	if _, err := s.Put(d); err != nil {
		t.Fatalf("relabel: %v", err)
	}
}

func TestRejectsUnsupportedAndMalformed(t *testing.T) {
	s := newStore(t)
	for name, d := range map[string]Destination{
		"physical":     {Key: "disk", Label: "Disk", Kind: KindPhysical, Root: "disk", Media: []string{"movie"}},
		"no media":     {Key: "x", Label: "X", Kind: KindVirtual, Root: "x"},
		"bad key":      {Key: "Bad Key", Label: "X", Kind: KindVirtual, Root: "x", Media: []string{"movie"}},
		"path root":    {Key: "x", Label: "X", Kind: KindVirtual, Root: "/mnt/media", Media: []string{"movie"}},
		"default only": {Key: "x", Label: "X", Kind: KindVirtual, Root: "x", Media: []string{"movie"}, DefaultFor: []string{"series"}},
		"no label":     {Key: "x", Label: "  ", Kind: KindVirtual, Root: "x", Media: []string{"movie"}},
	} {
		if _, err := s.Put(d); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if _, err := s.Put(Destination{Key: "disk", Label: "Disk", Kind: KindPhysical, Root: "disk", Media: []string{"movie"}}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("physical: %v", err)
	}
}

func TestDeleteRefusedWhileTitlesUseIt(t *testing.T) {
	s := newStore(t)
	if _, err := s.Put(Destination{Key: "main", Label: "Main", Kind: KindVirtual, Root: "fixture", Media: []string{"movie"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete("main", func(string) (bool, error) { return true, nil }); !errors.Is(err, ErrInUse) {
		t.Fatalf("in use: %v", err)
	}
	if err := s.Delete("main", func(string) (bool, error) { return false, nil }); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete("main", func(string) (bool, error) { return false, nil }); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
}
