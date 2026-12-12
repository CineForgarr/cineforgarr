package physicalimport

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
)

var sample = bytes.Repeat([]byte("synthetic completed media\n"), 9000)

func fixturePlan(policy Policy) Plan {
	h := sha256.Sum256(sample)
	return Plan{ID: "import-1", Library: "tv-local", Backend: "fixture-sab", Receipt: "receipt-1", Asset: "episode-1",
		Source: "download.mkv", Destination: "Fixture TV/Season 01/Fixture TV - S01E01.mkv",
		Policy: policy, Complete: true, Bytes: int64(len(sample)), SHA256: hex.EncodeToString(h[:])}
}

func prepare(t *testing.T, policy Policy) (string, string, Plan) {
	t.Helper()
	base := t.TempDir()
	s, d := filepath.Join(base, "completed"), filepath.Join(base, "library")
	for _, path := range []string{s, d} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	mode := os.FileMode(0600)
	if policy == Hardlink {
		mode = 0400
	}
	p := fixturePlan(policy)
	if err := os.WriteFile(filepath.Join(s, p.Source), sample, mode); err != nil {
		t.Fatal(err)
	}
	return s, d, p
}

func verifyBytes(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("unexpected bytes at %s: %v", filepath.Base(path), err)
	}
}

func TestImportReopensAndPreservesSource(t *testing.T) {
	for _, mode := range []Policy{Copy, Hardlink} {
		t.Run(string(mode), func(t *testing.T) {
			s, d, p := prepare(t, mode)
			m, err := Open(s, d, 0)
			if err != nil {
				t.Fatal(err)
			}
			if duplicate, err := Open(s, d, 0); err == nil {
				duplicate.Close()
				t.Fatal("second manager accepted")
			}
			if err := m.Import(t.Context(), p); err != nil {
				t.Fatal(err)
			}
			m.Close()
			m, err = Open(s, d, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer m.Close()
			if err := m.Import(t.Context(), p); err != nil {
				t.Fatal(err)
			}
			verifyBytes(t, filepath.Join(s, p.Source), sample)
			verifyBytes(t, filepath.Join(d, p.Destination), sample)
			changed := p
			changed.Backend = "another"
			if err := m.Import(t.Context(), changed); !errors.Is(err, ErrEvidence) {
				t.Fatalf("rebind: %v", err)
			}
		})
	}
}

func TestImportRejectsUnsafeAndIncompleteFixtures(t *testing.T) {
	s, d, p := prepare(t, Copy)
	m, err := Open(s, d, ^uint64(0))
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Import(t.Context(), p); !errors.Is(err, ErrCapacity) {
		t.Fatalf("disk check: %v", err)
	}
	m.Close()
	m, err = Open(s, d, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	cases := []struct {
		name string
		edit func(*Plan)
		want error
	}{
		{"traversal", func(q *Plan) { q.Destination = "../outside.mkv" }, ErrPolicy},
		{"incomplete", func(q *Plan) { q.Complete = false }, ErrEvidence},
		{"partial-size", func(q *Plan) { q.Bytes++ }, ErrEvidence},
		{"move", func(q *Plan) { q.Policy = "move" }, ErrPolicy},
		{"missing", func(q *Plan) { q.Source = "missing.mkv" }, os.ErrNotExist},
	}
	for _, tt := range cases {
		q := p
		q.ID = tt.name
		tt.edit(&q)
		if err := m.Import(t.Context(), q); !errors.Is(err, tt.want) {
			t.Errorf("%s: %v", tt.name, err)
		}
	}
	parent := filepath.Dir(filepath.Join(d, p.Destination))
	if err := os.MkdirAll(parent, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, p.Destination), sample, 0600); err != nil {
		t.Fatal(err)
	}
	p.ID = "collision"
	if err := m.Import(t.Context(), p); !errors.Is(err, ErrCollision) {
		t.Fatalf("identical bytes are not ownership: %v", err)
	}
	verifyBytes(t, filepath.Join(d, p.Destination), sample)
	if err := os.Symlink(s, filepath.Join(d, "alias")); err != nil {
		t.Fatal(err)
	}
	p.ID = "alias"
	p.Destination = "alias/download.mkv"
	if err := m.Import(t.Context(), p); err == nil {
		t.Fatal("followed symlink")
	}
	verifyBytes(t, filepath.Join(s, p.Source), sample)
}

func TestPhysicalImportSIGKILLChild(t *testing.T) {
	stage := os.Getenv("CF_PHYSICAL_TEST_STAGE")
	if stage == "" {
		t.Skip("subprocess fixture only")
	}
	m, err := Open(os.Getenv("CF_PHYSICAL_TEST_SRC"), os.Getenv("CF_PHYSICAL_TEST_DST"), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	reads := 0
	m.stageHook = func(v string) {
		if v == "copying" {
			reads++
			if reads < 2 {
				return
			}
		}
		if v == stage {
			if err := syscall.Kill(os.Getpid(), syscall.SIGKILL); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := m.Import(context.Background(), fixturePlan(Policy(os.Getenv("CF_PHYSICAL_TEST_POLICY")))); err != nil {
		t.Fatal(err)
	}
	t.Fatal("did not interrupt")
}

func TestRealSIGKILLPhysicalPublication(t *testing.T) {
	for _, tt := range []struct {
		stage string
		mode  Policy
	}{{"copying", Copy}, {"hardlinked", Hardlink}, {"published_link", Copy}, {"published_link", Hardlink}} {
		t.Run(tt.stage+"/"+string(tt.mode), func(t *testing.T) {
			s, d, p := prepare(t, tt.mode)
			child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestPhysicalImportSIGKILLChild$")
			child.Env = append(os.Environ(), "CF_PHYSICAL_TEST_STAGE="+tt.stage, "CF_PHYSICAL_TEST_SRC="+s, "CF_PHYSICAL_TEST_DST="+d, "CF_PHYSICAL_TEST_POLICY="+string(tt.mode))
			out, err := child.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || !exit.ProcessState.Sys().(syscall.WaitStatus).Signaled() ||
				exit.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
				t.Fatalf("child: %v %s", err, out)
			}
			m, err := Open(s, d, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer m.Close()
			for range 2 {
				if err := m.Import(t.Context(), p); err != nil {
					t.Fatal(err)
				}
			}
			verifyBytes(t, filepath.Join(s, p.Source), sample)
			verifyBytes(t, filepath.Join(d, p.Destination), sample)
		})
	}
}
