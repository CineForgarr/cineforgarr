package physicalimport

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"math"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/cineforgarr/cineforgarr/next/internal/mediaprobe"
)

// TestRealMediaCopyHardlinkPackAndIntegrity publishes generated, playable
// MP4 files (see tools/media-fixtures) through both physical policies: a
// movie, and a season pack containing a multi-episode file. Every published
// file must keep its digest and still probe as H.264/AAC media of the known
// duration; a corrupted or truncated source is refused.
func TestRealMediaCopyHardlinkPackAndIntegrity(t *testing.T) {
	fixtures := filepath.Join("..", "mediaprobe", "testdata")
	feature, err := os.ReadFile(filepath.Join(fixtures, "feature.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	episode, err := os.ReadFile(filepath.Join(fixtures, "episode.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	digest := func(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
	type item struct {
		src, dst string
		data     []byte
		seconds  float64
	}
	items := []item{
		{"Fixture.Feature.2024.1080p/Fixture.Feature.2024.1080p.mp4", "Fixture Feature (2024)/Fixture Feature (2024).mp4", feature, 4},
		{"Fixture.Show.S01.1080p/Fixture.Show.S01E01-E02.mp4", "Fixture Show/Season 01/Fixture Show - S01E01-E02.mp4", episode, 2},
		{"Fixture.Show.S01.1080p/Fixture.Show.S01E03.mp4", "Fixture Show/Season 01/Fixture Show - S01E03.mp4", episode, 2},
	}
	for _, policy := range []Policy{Copy, Hardlink} {
		t.Run(string(policy), func(t *testing.T) {
			base := t.TempDir()
			s, d := filepath.Join(base, "completed"), filepath.Join(base, "library")
			for _, p := range []string{s, d} {
				if err := os.Mkdir(p, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			mode := os.FileMode(0o600)
			if policy == Hardlink {
				mode = 0o400
			}
			for _, it := range items {
				if err := os.MkdirAll(filepath.Join(s, filepath.Dir(it.src)), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(s, it.src), it.data, mode); err != nil {
					t.Fatal(err)
				}
			}
			m, err := Open(s, d, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer m.Close()
			for i, it := range items {
				p := Plan{ID: "real-" + string(rune('a'+i)), Library: "media", Backend: "fixture-sab", Receipt: "receipt-real", Asset: "asset-" + string(rune('a'+i)),
					Source: it.src, Destination: it.dst, Policy: policy, Complete: true, Bytes: int64(len(it.data)), SHA256: digest(it.data)}
				if err := m.Import(t.Context(), p); err != nil {
					t.Fatalf("%s: %v", it.dst, err)
				}
				if ok, err := m.Confirmed(t.Context(), p); err != nil || !ok {
					t.Fatalf("%s confirmation: %v %v", it.dst, ok, err)
				}
				out := filepath.Join(d, it.dst)
				got, err := os.ReadFile(out)
				if err != nil || digest(got) != p.SHA256 {
					t.Fatalf("%s digest changed: %v", it.dst, err)
				}
				info, err := mediaprobe.ProbeFile(out)
				v, hasVideo := info.Video()
				if err != nil || !hasVideo || v.Codec != "avc1" || math.Abs(info.Seconds-it.seconds) > 0.1 {
					t.Fatalf("%s probe: %+v %v", it.dst, info, err)
				}
				srcInfo, _ := os.Stat(filepath.Join(s, it.src))
				dstInfo, _ := os.Stat(out)
				sameInode := srcInfo.Sys().(*syscall.Stat_t).Ino == dstInfo.Sys().(*syscall.Stat_t).Ino
				if sameInode != (policy == Hardlink) {
					t.Fatalf("%s: policy %s produced sameInode=%v", it.dst, policy, sameInode)
				}
			}
			// The completed download is never removed or altered.
			for _, it := range items {
				got, err := os.ReadFile(filepath.Join(s, it.src))
				if err != nil || digest(got) != digest(it.data) {
					t.Fatalf("source %s changed: %v", it.src, err)
				}
			}
			// A corrupted (bit-flipped) or truncated source is refused and the
			// already-published file is untouched.
			bad := append([]byte(nil), episode...)
			bad[len(bad)/2] ^= 0xff
			if err := os.WriteFile(filepath.Join(s, "corrupt.mp4"), bad, mode); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(s, "truncated.mp4"), episode[:len(episode)/2], mode); err != nil {
				t.Fatal(err)
			}
			for _, src := range []string{"corrupt.mp4", "truncated.mp4"} {
				p := Plan{ID: "bad-" + src[:4], Library: "media", Backend: "fixture-sab", Receipt: "receipt-bad", Asset: "asset-" + src[:4],
					Source: src, Destination: "Fixture Show/Season 01/Fixture Show - S01E04.mp4", Policy: policy, Complete: true,
					Bytes: int64(len(episode)), SHA256: digest(episode)}
				if err := m.Import(t.Context(), p); !errors.Is(err, ErrEvidence) {
					t.Fatalf("%s accepted: %v", src, err)
				}
			}
			if _, err := os.Stat(filepath.Join(d, "Fixture Show/Season 01/Fixture Show - S01E04.mp4")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("an unverified file was published: %v", err)
			}
		})
	}
}
