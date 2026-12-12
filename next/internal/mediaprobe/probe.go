package mediaprobe

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
)

// Limits control bytes actually read, operations (including small random
// reads), and seek distance. Zero selects the virtual-storage defaults.
type Limits struct {
	Bytes int
	Reads int
	// TailDistance permits locating a late MP4 moov with sparse box
	// reads, but bounds how far probing may travel from byte zero.
	TailDistance int64
}

type bounded struct {
	ctx          context.Context
	r            io.ReaderAt
	bytes, reads int
	distance     int64
}

func (b *bounded) ReadAt(p []byte, off int64) (int, error) {
	if err := b.ctx.Err(); err != nil {
		return 0, err
	}
	if len(p) > b.bytes || b.reads <= 0 || off < 0 || off > b.distance || int64(len(p)) > b.distance-off {
		return 0, ErrBudget
	}
	b.bytes -= len(p)
	b.reads--
	return b.r.ReadAt(p, off)
}

func Probe(r io.ReaderAt, size int64) (Info, error) {
	return ProbeWithLimits(context.Background(), r, size, Limits{})
}

func ProbeWithLimits(ctx context.Context, r io.ReaderAt, size int64, l Limits) (Info, error) {
	if r == nil || size < 4 {
		return Info{}, ErrCorrupt
	}
	if l.Bytes == 0 {
		l.Bytes = 2 << 20
	}
	if l.Reads == 0 {
		l.Reads = 1024
	}
	if l.TailDistance == 0 {
		l.TailDistance = 128 << 30
	}
	if l.Bytes < 4 || l.Bytes > 2<<20 || l.Reads < 1 || l.Reads > 1024 || l.TailDistance < 4 || l.TailDistance > 128<<30 {
		return Info{}, ErrBudget
	}
	br := &bounded{ctx: ctx, r: r, bytes: l.Bytes, reads: l.Reads, distance: min(size, l.TailDistance)}
	var sig [4]byte
	if _, err := br.ReadAt(sig[:], 0); err != nil {
		return Info{}, err
	}
	var info Info
	var err error
	if bytes.Equal(sig[:], []byte{0x1a, 0x45, 0xdf, 0xa3}) {
		info, err = probeMatroska(br, size)
	} else {
		if size < 8 {
			return Info{}, ErrUnsupported
		}
		if _, err := br.ReadAt(sig[:], 4); err != nil {
			return Info{}, err
		}
		switch string(sig[:]) {
		case "ftyp", "free", "wide", "skip", "moov", "mdat", "styp":
		default:
			return Info{}, ErrUnsupported
		}
		info, err = probeMP4(br, size)
	}
	if err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return Info{}, errors.Join(ErrCorrupt, err)
		}
		return Info{}, err
	}
	if math.IsNaN(info.Seconds) || math.IsInf(info.Seconds, 0) || info.Seconds < 0 || info.Seconds > 7*24*3600 {
		return Info{}, ErrCorrupt
	}
	return info, nil
}

func (t *Track) setHDRSignal() {
	if t.HDR != "" {
		return
	}
	switch {
	case t.Transfer == 16 && t.Primaries == 9 && t.BitDepth == 10:
		t.HDR = "hdr10_signal"
	case t.Transfer == 16:
		t.HDR = "pq"
	case t.Transfer == 18:
		t.HDR = "hlg"
	}
}

// Resolution returns an unambiguous conventional raster, not a claim about
// source quality, frame scan type, compression, or actual playback.
func (i Info) Resolution() string {
	var raster string
	found := false
	for _, v := range i.Tracks {
		if v.Kind != "video" {
			continue
		}
		if found {
			return ""
		}
		found = true
		switch {
		case (v.Width == 3840 || v.Width == 4096) && v.Height == 2160:
			raster = "2160p"
		case v.Width == 1920 && v.Height == 1080:
			raster = "1080p"
		case v.Width == 1280 && v.Height == 720:
			raster = "720p"
		}
	}
	return raster
}
