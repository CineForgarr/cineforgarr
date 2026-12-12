package mediaprobe

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"math"
	"testing"
)

func elem(id uint32, parts ...[]byte) []byte {
	idBytes := binary.BigEndian.AppendUint32(nil, id)
	out := bytes.Clone(bytes.TrimLeft(idBytes, "\x00"))
	body := bytes.Join(parts, nil)
	if len(body) < 127 {
		out = append(out, 0x80|byte(len(body)))
	} else {
		out = binary.BigEndian.AppendUint16(out, 0x4000|uint16(len(body)))
	}
	return append(out, body...)
}
func num(id uint32, n uint64) []byte {
	return elem(id, bytes.TrimLeft(binary.BigEndian.AppendUint64(nil, n), "\x00"))
}

func TestMatroskaTrackMetadataAndReadLimits(t *testing.T) {
	info := elem(infoID, elem(0x4489, binary.BigEndian.AppendUint64(nil, math.Float64bits(120000))))
	video := elem(0xae, num(0xd7, 1), num(0x83, 1), elem(0x86, []byte("V_MPEGH/ISO/HEVC")),
		elem(0xe0, num(0xb0, 1920), num(0xba, 1080), elem(0x55b0, num(0x55b2, 10), num(0x55ba, 16), num(0x55bb, 9))))
	audio := elem(0xae, num(0xd7, 2), num(0x83, 2), elem(0x86, []byte("A_EAC3")), elem(0x22b59c, []byte("eng")), elem(0xe1, num(0x9f, 6)))
	sub := elem(0xae, num(0xd7, 3), num(0x83, 17), elem(0x86, []byte("S_TEXT/UTF8")), elem(0x22b59d, []byte("en-US")), num(0x55aa, 1), num(0x55ab, 0))
	head := elem(ebmlHeader, elem(0x4282, []byte("matroska")))
	file := append(bytes.Clone(head), elem(segmentID, info, elem(tracksID, video, audio, sub), elem(clusterID, []byte{0}))...)
	got, err := Probe(bytes.NewReader(file), int64(len(file)))
	if err != nil || got.Container != "mkv" || got.Seconds != 120 || got.Resolution() != "1080p" || len(got.Tracks) != 3 {
		t.Fatalf("probe %+v: %v", got, err)
	}
	if got.Tracks[0].HDR != "hdr10_signal" || got.Tracks[1].Channels != 6 || got.Tracks[1].Language != "eng" ||
		got.Tracks[2].Language != "en-us" || got.Tracks[2].Forced == nil || !*got.Tracks[2].Forced ||
		got.Tracks[2].HearingImpaired == nil || *got.Tracks[2].HearingImpaired {
		t.Fatalf("track evidence %+v", got.Tracks)
	}
	if _, err := ProbeWithLimits(t.Context(), bytes.NewReader(file), int64(len(file)), Limits{Reads: 4}); !errors.Is(err, ErrBudget) {
		t.Fatalf("budget: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := ProbeWithLimits(ctx, bytes.NewReader(file), int64(len(file)), Limits{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	if _, err := Probe(bytes.NewReader(file[:len(file)-1]), int64(len(file)-1)); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("truncation: %v", err)
	}
	dup := append(bytes.Clone(head), elem(segmentID, info, elem(tracksID, video, video), elem(clusterID, []byte{0}))...)
	if _, err := Probe(bytes.NewReader(dup), int64(len(dup))); !errors.Is(err, ErrContradictory) {
		t.Fatalf("duplicate track numbers: %v", err)
	}
}
