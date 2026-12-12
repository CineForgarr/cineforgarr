// Package mediaprobe reads container-level facts from MP4 and Matroska
// without external tools.
// It reads only box headers and small metadata boxes, never media samples,
// so it is safe to run over a virtual mount. It is structural evidence, not
// decoding: a probe cannot prove every frame is playable.
package mediaprobe

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
)

var (
	ErrUnsupported   = errors.New("unsupported media container")
	ErrCorrupt       = errors.New("incomplete or invalid media structure")
	ErrContradictory = errors.New("contradictory media metadata")
	ErrBudget        = errors.New("media metadata read budget exhausted")
)

type Track struct {
	Kind            string  `json:"kind"` // "video", "audio" or the raw handler type
	Codec           string  `json:"codec"`
	Width           int     `json:"width,omitempty"`
	Height          int     `json:"height,omitempty"`
	Language        string  `json:"language,omitempty"`
	Seconds         float64 `json:"seconds"`
	Channels        int     `json:"channels,omitempty"`
	BitDepth        int     `json:"bit_depth,omitempty"`
	Transfer        int     `json:"transfer_characteristics,omitempty"`
	Primaries       int     `json:"colour_primaries,omitempty"`
	HDR             string  `json:"hdr_signal,omitempty"`
	Forced          *bool   `json:"forced,omitempty"`
	HearingImpaired *bool   `json:"hearing_impaired,omitempty"`
}

type Info struct {
	Brand     string  `json:"brand"`
	Seconds   float64 `json:"seconds"`
	Tracks    []Track `json:"tracks"`
	Container string  `json:"container"`
}

// Video returns the first video track, if any.
func (i Info) Video() (Track, bool) {
	for _, t := range i.Tracks {
		if t.Kind == "video" {
			return t, true
		}
	}
	return Track{}, false
}

const (
	maxBoxes   = 4096
	maxMetaBox = 1 << 20
)

type reader struct {
	r     io.ReaderAt
	boxes int
}

type box struct {
	kind        string
	start, body int64
	end         int64
}

// children walks the boxes in [from, to).
func (p *reader) children(from, to int64, fn func(box) error) error {
	for off := from; off < to; {
		if to-off < 8 {
			return ErrCorrupt
		}
		p.boxes++
		if p.boxes > maxBoxes {
			return ErrBudget
		}
		var h [16]byte
		if _, err := p.r.ReadAt(h[:8], off); err != nil {
			return err
		}
		size := int64(binary.BigEndian.Uint32(h[:4]))
		b := box{kind: string(h[4:8]), start: off, body: off + 8}
		switch size {
		case 1:
			if _, err := p.r.ReadAt(h[8:16], off+8); err != nil {
				return err
			}
			size = int64(binary.BigEndian.Uint64(h[8:16]))
			b.body = off + 16
		case 0:
			size = to - off
		}
		if size < b.body-off || size > to-off {
			return ErrCorrupt
		}
		b.end = off + size
		if err := fn(b); err != nil {
			return err
		}
		off = b.end
	}
	return nil
}

func (p *reader) read(b box) ([]byte, error) {
	n := b.end - b.body
	if n < 0 || n > maxMetaBox {
		return nil, ErrBudget
	}
	buf := make([]byte, n)
	_, err := p.r.ReadAt(buf, b.body)
	return buf, err
}

func (p *reader) find(parent box, kind string) (box, bool, error) {
	var out box
	found := false
	err := p.children(parent.body, parent.end, func(b box) error {
		if !found && b.kind == kind {
			out, found = b, true
		}
		return nil
	})
	return out, found, err
}

// duration parses mvhd/mdhd: version 0 uses 32-bit fields, version 1 64-bit.
func duration(buf []byte) (float64, []byte, error) {
	if len(buf) < 4 {
		return 0, nil, errors.New("short header")
	}
	var scale uint32
	var dur uint64
	rest := buf
	if buf[0] == 1 {
		if len(buf) < 32 {
			return 0, nil, errors.New("short header")
		}
		scale, dur, rest = binary.BigEndian.Uint32(buf[20:24]), binary.BigEndian.Uint64(buf[24:32]), buf[32:]
	} else if buf[0] == 0 {
		if len(buf) < 20 {
			return 0, nil, errors.New("short header")
		}
		scale, dur, rest = binary.BigEndian.Uint32(buf[12:16]), uint64(binary.BigEndian.Uint32(buf[16:20])), buf[20:]
	} else {
		return 0, nil, ErrCorrupt
	}
	if scale == 0 {
		return 0, nil, errors.New("zero timescale")
	}
	return float64(dur) / float64(scale), rest, nil
}

func language(packed uint16) string {
	if packed == 0 || packed == 0x7fff {
		return ""
	}
	s := []byte{byte(packed>>10&31) + 0x60, byte(packed>>5&31) + 0x60, byte(packed&31) + 0x60}
	for _, b := range s {
		if b < 'a' || b > 'z' {
			return ""
		}
	}
	return string(s)
}

func probeMP4(r io.ReaderAt, size int64) (Info, error) {
	p := &reader{r: r}
	info := Info{Container: "mp4"}
	var moov box
	haveMoov := false
	err := p.children(0, size, func(b box) error {
		switch b.kind {
		case "ftyp":
			buf, err := p.read(b)
			if err != nil {
				return err
			}
			if len(buf) < 8 {
				return ErrUnsupported
			}
			info.Brand = string(buf[:4])
		case "moov":
			if haveMoov {
				return ErrContradictory
			}
			moov, haveMoov = b, true
		}
		return nil
	})
	if err != nil || info.Brand == "" || !haveMoov {
		if err != nil {
			return Info{}, err
		}
		if info.Brand != "" || haveMoov {
			return Info{}, ErrCorrupt
		}
		return Info{}, ErrUnsupported
	}
	mvhd, ok, err := p.find(moov, "mvhd")
	if err != nil || !ok {
		return Info{}, fmt.Errorf("movie header missing: %w", errors.Join(ErrUnsupported, err))
	}
	buf, err := p.read(mvhd)
	if err != nil {
		return Info{}, err
	}
	if info.Seconds, _, err = duration(buf); err != nil {
		return Info{}, err
	}
	err = p.children(moov.body, moov.end, func(trak box) error {
		if trak.kind != "trak" {
			return nil
		}
		t, err := p.track(trak)
		if err == nil {
			info.Tracks = append(info.Tracks, t)
		}
		return err
	})
	if err != nil {
		return Info{}, err
	}
	if len(info.Tracks) == 0 {
		return Info{}, errors.New("no tracks")
	}
	return info, nil
}

func (p *reader) track(trak box) (Track, error) {
	var t Track
	if tkhd, ok, err := p.find(trak, "tkhd"); err != nil {
		return t, err
	} else if ok {
		buf, err := p.read(tkhd)
		if err != nil {
			return t, err
		}
		// width/height are the last 8 bytes, 16.16 fixed point.
		if n := len(buf); n >= 84 {
			t.Width, t.Height = int(binary.BigEndian.Uint32(buf[n-8:n-4])>>16), int(binary.BigEndian.Uint32(buf[n-4:])>>16)
		}
	}
	mdia, ok, err := p.find(trak, "mdia")
	if err != nil || !ok {
		return t, errors.Join(errors.New("media box missing"), err)
	}
	if mdhd, ok, err := p.find(mdia, "mdhd"); err != nil {
		return t, err
	} else if ok {
		buf, err := p.read(mdhd)
		if err != nil {
			return t, err
		}
		secs, rest, err := duration(buf)
		if err != nil {
			return t, err
		}
		t.Seconds = secs
		if len(rest) >= 2 {
			t.Language = language(binary.BigEndian.Uint16(rest[:2]))
		}
	}
	if hdlr, ok, err := p.find(mdia, "hdlr"); err != nil {
		return t, err
	} else if ok {
		buf, err := p.read(hdlr)
		if err != nil || len(buf) < 12 {
			return t, errors.Join(errors.New("short handler"), err)
		}
		switch h := string(buf[8:12]); h {
		case "vide":
			t.Kind = "video"
		case "soun":
			t.Kind = "audio"
		case "subt", "text", "sbtl", "clcp":
			t.Kind = "subtitle"
		default:
			t.Kind = h
		}
	}
	minf, ok, err := p.find(mdia, "minf")
	if err != nil || !ok {
		return t, err
	}
	stbl, ok, err := p.find(minf, "stbl")
	if err != nil || !ok {
		return t, err
	}
	stsd, ok, err := p.find(stbl, "stsd")
	if err != nil || !ok {
		return t, err
	}
	// stsd: version/flags(4) entry_count(4), then sample entry boxes.
	if stsd.end-stsd.body < 8 {
		return t, ErrCorrupt
	}
	var header [8]byte
	if _, err := p.r.ReadAt(header[:], stsd.body); err != nil {
		return t, err
	}
	expected := binary.BigEndian.Uint32(header[4:])
	var count uint32
	err = p.children(stsd.body+8, stsd.end, func(entry box) error {
		count++
		if count > 1 {
			return ErrContradictory
		}
		t.Codec = entry.kind
		return p.sampleEntry(entry, &t)
	})
	if err == nil && count != expected {
		err = ErrCorrupt
	}
	if t.Kind != "video" {
		t.Width, t.Height = 0, 0
	}
	return t, err
}

func (p *reader) sampleEntry(entry box, t *Track) error {
	n := entry.end - entry.body
	switch t.Kind {
	case "video":
		// VisualSampleEntry fixed header; the pixel dimensions are coded
		// dimensions, unlike tkhd's presentation transform.
		if n < 78 {
			return ErrCorrupt
		}
		var vis [28]byte
		if _, err := p.r.ReadAt(vis[:], entry.body); err != nil {
			return err
		}
		t.Width = int(binary.BigEndian.Uint16(vis[24:26]))
		t.Height = int(binary.BigEndian.Uint16(vis[26:28]))
		if t.Width == 0 || t.Height == 0 {
			return ErrCorrupt
		}
		err := p.children(entry.body+78, entry.end, func(b box) error {
			switch b.kind {
			case "colr":
				buf, err := p.read(b)
				if err != nil {
					return err
				}
				if len(buf) < 4 {
					return ErrCorrupt
				}
				if string(buf[:4]) == "nclx" {
					if len(buf) < 11 {
						return ErrCorrupt
					}
					t.Primaries = int(binary.BigEndian.Uint16(buf[4:6]))
					t.Transfer = int(binary.BigEndian.Uint16(buf[6:8]))
				}
			case "hvcC":
				var h [19]byte
				if b.end-b.body < int64(len(h)) {
					return ErrCorrupt
				}
				if _, err := p.r.ReadAt(h[:], b.body); err != nil {
					return err
				}
				if h[0] != 1 {
					return ErrCorrupt
				}
				t.BitDepth = 8 + int(h[17]&7)
			case "av1C":
				var h [4]byte
				if b.end-b.body < 4 {
					return ErrCorrupt
				}
				if _, err := p.r.ReadAt(h[:], b.body); err != nil {
					return err
				}
				if h[0] != 0x81 {
					return ErrCorrupt
				}
				t.BitDepth = 8
				if h[2]&0x40 != 0 {
					t.BitDepth = 10
				}
				if h[2]&0x20 != 0 {
					t.BitDepth = 12
				}
			case "dvcC", "dvvC", "dvwC":
				if b.end-b.body < 4 {
					return ErrCorrupt
				}
				t.HDR = "dolby_vision"
			}
			return nil
		})
		t.setHDRSignal()
		return err
	case "audio":
		if n < 28 {
			return ErrCorrupt
		}
		var aud [18]byte
		if _, err := p.r.ReadAt(aud[:], entry.body); err != nil {
			return err
		}
		if binary.BigEndian.Uint16(aud[8:10]) <= 1 {
			t.Channels = int(binary.BigEndian.Uint16(aud[16:18]))
			if t.Channels > 64 {
				return ErrCorrupt
			}
		}
	}
	return nil
}

// ProbeFile opens and probes one file, following symlinks.
func ProbeFile(path string) (Info, error) {
	f, err := os.Open(path)
	if err != nil {
		return Info{}, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return Info{}, err
	}
	if !st.Mode().IsRegular() {
		return Info{}, ErrUnsupported
	}
	return Probe(f, st.Size())
}
