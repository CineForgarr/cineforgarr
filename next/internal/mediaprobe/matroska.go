package mediaprobe

import (
	"encoding/binary"
	"io"
	"math"
	"strings"
)

// Matroska element IDs are from RFC 9559 and IANA's Matroska registry.
// This parser intentionally stops at the first Cluster; it does not chase
// SeekHead, sample payloads, Cues, attachments or codec private data.
const (
	ebmlHeader = 0x1a45dfa3
	segmentID  = 0x18538067
	infoID     = 0x1549a966
	tracksID   = 0x1654ae6b
	clusterID  = 0x1f43b675
)

type element struct {
	id         uint64
	start, end int64
	unknown    bool
}
type ebml struct{ r io.ReaderAt }

func (e ebml) vint(off, end int64, id bool) (uint64, int, bool, error) {
	if off >= end {
		return 0, 0, false, ErrCorrupt
	}
	var b [8]byte
	if _, err := e.r.ReadAt(b[:1], off); err != nil {
		return 0, 0, false, err
	}
	mask := byte(0x80)
	n := 1
	for mask != 0 && b[0]&mask == 0 {
		mask >>= 1
		n++
	}
	if n > 8 || id && n > 4 || int64(n) > end-off {
		return 0, 0, false, ErrCorrupt
	}
	if n > 1 {
		if _, err := e.r.ReadAt(b[1:n], off+1); err != nil {
			return 0, 0, false, err
		}
	}
	if !id {
		b[0] &= mask - 1
	}
	var v uint64
	for _, c := range b[:n] {
		v = v<<8 | uint64(c)
	}
	return v, n, !id && v == (uint64(1)<<(7*n))-1, nil
}

func (e ebml) entry(off, end int64) (element, error) {
	id, a, _, err := e.vint(off, end, true)
	if err != nil {
		return element{}, err
	}
	n, b, unknown, err := e.vint(off+int64(a), end, false)
	if err != nil {
		return element{}, err
	}
	start := off + int64(a+b)
	if unknown {
		return element{id, start, end, true}, nil
	}
	if n > uint64(end-start) {
		return element{}, ErrCorrupt
	}
	return element{id, start, start + int64(n), false}, nil
}

func (e ebml) fields(parent element, fn func(element) error) error {
	for off := parent.start; off < parent.end; {
		child, err := e.entry(off, parent.end)
		if err != nil {
			return err
		}
		if child.unknown {
			return ErrCorrupt
		}
		if err := fn(child); err != nil {
			return err
		}
		off = child.end
	}
	return nil
}

func (e ebml) data(c element, max int64) ([]byte, error) {
	n := c.end - c.start
	if n < 1 || n > max {
		return nil, ErrCorrupt
	}
	b := make([]byte, n)
	_, err := e.r.ReadAt(b, c.start)
	return b, err
}

func (e ebml) number(c element) (uint64, error) {
	if c.start == c.end {
		return 0, nil
	} // EBML empty integer defaults to zero
	b, err := e.data(c, 8)
	if err != nil {
		return 0, err
	}
	var out uint64
	for _, v := range b {
		out = out<<8 | uint64(v)
	}
	return out, nil
}

func (e ebml) duration(c element) (float64, error) {
	b, err := e.data(c, 8)
	if err != nil {
		return 0, err
	}
	switch len(b) {
	case 4:
		return float64(math.Float32frombits(binary.BigEndian.Uint32(b))), nil
	case 8:
		return math.Float64frombits(binary.BigEndian.Uint64(b)), nil
	}
	return 0, ErrCorrupt
}

func probeMatroska(r io.ReaderAt, size int64) (Info, error) {
	e := ebml{r}
	head, err := e.entry(0, size)
	if err != nil {
		return Info{}, err
	}
	if head.id != ebmlHeader || head.unknown {
		return Info{}, ErrCorrupt
	}
	var doc string
	if err = e.fields(head, func(c element) error {
		if c.id != 0x4282 {
			return nil
		}
		if doc != "" {
			return ErrContradictory
		}
		b, err := e.data(c, 16)
		doc = string(b)
		return err
	}); err != nil {
		return Info{}, err
	}
	if doc != "matroska" && doc != "webm" {
		return Info{}, ErrUnsupported
	}
	seg, err := e.entry(head.end, size)
	if err != nil {
		return Info{}, err
	}
	for seg.id == 0xec && !seg.unknown {
		seg, err = e.entry(seg.end, size)
		if err != nil {
			return Info{}, err
		}
	}
	if seg.id != segmentID {
		return Info{}, ErrCorrupt
	}
	out := Info{Brand: doc, Container: "mkv"}
	if doc == "webm" {
		out.Container = "webm"
	}
	var seenInfo, seenTracks, seenCluster bool
	for off := seg.start; off < seg.end; {
		c, err := e.entry(off, seg.end)
		if err != nil {
			return Info{}, err
		}
		if c.id == clusterID {
			if !seenInfo || !seenTracks {
				return Info{}, ErrBudget
			}
			if c.start == c.end {
				return Info{}, ErrCorrupt
			}
			seenCluster = true
			break
		}
		if c.unknown {
			return Info{}, ErrCorrupt
		}
		switch c.id {
		case infoID:
			if seenInfo {
				return Info{}, ErrContradictory
			}
			seenInfo = true
			scale := uint64(1000000)
			var dur float64
			var haveScale, haveDuration bool
			err = e.fields(c, func(a element) error {
				var err error
				switch a.id {
				case 0x2ad7b1:
					if haveScale {
						return ErrContradictory
					}
					haveScale = true
					scale, err = e.number(a)
					if err == nil && scale == 0 {
						return ErrCorrupt
					}
				case 0x4489:
					if haveDuration {
						return ErrContradictory
					}
					haveDuration = true
					dur, err = e.duration(a)
				}
				return err
			})
			out.Seconds = dur * float64(scale) / 1e9
		case tracksID:
			if seenTracks {
				return Info{}, ErrContradictory
			}
			seenTracks = true
			numbers := map[uint64]bool{}
			err = e.fields(c, func(a element) error {
				if a.id != 0xae {
					return nil
				}
				if len(out.Tracks) >= 128 {
					return ErrBudget
				}
				t, id, err := e.track(a)
				if err != nil {
					return err
				}
				if numbers[id] {
					return ErrContradictory
				}
				numbers[id] = true
				out.Tracks = append(out.Tracks, t)
				return nil
			})
		}
		if err != nil {
			return Info{}, err
		}
		off = c.end
	}
	if !seenCluster || len(out.Tracks) == 0 {
		return Info{}, ErrCorrupt
	}
	return out, nil
}

func (e ebml) track(a element) (Track, uint64, error) {
	var t Track
	var id, typ uint64
	var lang, ietf string
	seen := map[uint64]bool{}
	readInt := func(c element, limit uint64) (int, error) {
		n, err := e.number(c)
		if err == nil && n > limit {
			return 0, ErrCorrupt
		}
		return int(n), err
	}
	unique := func(c element) error {
		if seen[c.id] {
			return ErrContradictory
		}
		seen[c.id] = true
		return nil
	}
	err := e.fields(a, func(c element) error {
		switch c.id {
		case 0xd7, 0x83, 0x86, 0x22b59c, 0x22b59d, 0x55aa, 0x55ab, 0xe0, 0xe1:
			if err := unique(c); err != nil {
				return err
			}
		}
		switch c.id {
		case 0xd7:
			var err error
			id, err = e.number(c)
			return err
		case 0x83:
			var err error
			typ, err = e.number(c)
			return err
		case 0x86, 0x22b59c, 0x22b59d:
			b, err := e.data(c, 80)
			if err != nil {
				return err
			}
			for _, x := range b {
				if x < 33 || x > 126 {
					return ErrCorrupt
				}
			}
			switch c.id {
			case 0x86:
				t.Codec = string(b)
			case 0x22b59c:
				lang = string(b)
			case 0x22b59d:
				ietf = string(b)
			}
		case 0x55aa, 0x55ab:
			v, err := readInt(c, 1)
			if err != nil {
				return err
			}
			flag := v == 1
			if c.id == 0x55aa {
				t.Forced = &flag
			} else {
				t.HearingImpaired = &flag
			}
		case 0xe0:
			return e.fields(c, func(v element) error {
				var err error
				switch v.id {
				case 0xb0, 0xba, 0x55b0:
					if err := unique(v); err != nil {
						return err
					}
				}
				switch v.id {
				case 0xb0:
					t.Width, err = readInt(v, 32768)
				case 0xba:
					t.Height, err = readInt(v, 32768)
				case 0x55b0:
					return e.fields(v, func(col element) error {
						var err error
						switch col.id {
						case 0x55b2, 0x55ba, 0x55bb:
							if err := unique(col); err != nil {
								return err
							}
						}
						switch col.id {
						case 0x55b2:
							t.BitDepth, err = readInt(col, 64)
						case 0x55ba:
							t.Transfer, err = readInt(col, 255)
						case 0x55bb:
							t.Primaries, err = readInt(col, 255)
						}
						return err
					})
				}
				return err
			})
		case 0xe1:
			return e.fields(c, func(v element) error {
				if v.id != 0x9f {
					return nil
				}
				if err := unique(v); err != nil {
					return err
				}
				var err error
				t.Channels, err = readInt(v, 64)
				return err
			})
		case 0x41e4: // registered BlockAdditionMapping
			return e.fields(c, func(v element) error {
				if v.id != 0x41e7 {
					return nil
				}
				id, err := e.number(v)
				if err != nil {
					return err
				}
				if id == 0x64766343 || id == 0x64767643 {
					t.HDR = "dolby_vision"
				}
				return nil
			})
		}
		return nil
	})
	if err != nil {
		return Track{}, 0, err
	}
	if id == 0 || typ == 0 || t.Codec == "" {
		return Track{}, 0, ErrCorrupt
	}
	switch typ {
	case 1:
		t.Kind = "video"
		if t.Width == 0 || t.Height == 0 || !strings.HasPrefix(t.Codec, "V_") {
			return Track{}, 0, ErrCorrupt
		}
		t.setHDRSignal()
	case 2:
		t.Kind = "audio"
		if !strings.HasPrefix(t.Codec, "A_") {
			return Track{}, 0, ErrCorrupt
		}
	case 17:
		t.Kind = "subtitle"
		if !strings.HasPrefix(t.Codec, "S_") {
			return Track{}, 0, ErrCorrupt
		}
		if t.Forced == nil {
			value := false
			t.Forced = &value
		}
	default:
		t.Kind = "other"
	}
	if ietf != "" {
		lang = ietf
	}
	if lang != "und" {
		t.Language = strings.ToLower(lang)
	}
	return t, id, nil
}
