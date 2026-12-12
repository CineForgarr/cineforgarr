package discovery

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"
)

// Source reports candidates. Implementations must be bounded: Fetch returns
// at most one page, and the engine stops after a configured page count.
type Source interface {
	Key() string
	Fetch(ctx context.Context, page int) (items []Candidate, more bool, err error)
}

// PageLimiter lets a source declare its own page bound (feeds bound their
// reads by MaxItems). The value is capped at MaxSourcePages.
type PageLimiter interface {
	PageLimit() int
}

// MaxSourcePages is the hard per-run page cap for any one source.
const MaxSourcePages = 10

// ListSource is an operator-curated list (for example, imported from a
// file). It needs no network access.
type ListSource struct {
	Name  string
	Items []Candidate
	// PageSize defaults to 50.
	PageSize int
}

func (l ListSource) Key() string { return l.Name }

func (l ListSource) Fetch(_ context.Context, page int) ([]Candidate, bool, error) {
	size := l.PageSize
	if size <= 0 {
		size = 50
	}
	start := page * size
	if start >= len(l.Items) || page < 0 {
		return nil, false, nil
	}
	end := min(start+size, len(l.Items))
	return l.Items[start:end], end < len(l.Items), nil
}

// maxListBytes bounds imported list documents.
const maxListBytes = 4 << 20

// ParseList reads a normalized list document strictly: a JSON array of
// candidates, or CSV-like lines "media,tmdb_id,title[,year]" (header
// optional). Any invalid entry rejects the document, so an operator import
// never half-applies.
func ParseList(r io.Reader) ([]Candidate, error) {
	out, err := decodeList(r)
	if err != nil {
		return nil, err
	}
	for i := range out {
		if err := out[i].Validate(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// decodeList parses without validating entries; the engine counts and
// skips invalid entries from provider exports.
func decodeList(r io.Reader) ([]Candidate, error) {
	raw, err := io.ReadAll(io.LimitReader(r, maxListBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxListBytes {
		return nil, errors.New("list document too large")
	}
	text := strings.TrimSpace(string(raw))
	var out []Candidate
	if strings.HasPrefix(text, "[") {
		if err := json.Unmarshal([]byte(text), &out); err != nil {
			return nil, errors.New("list JSON is not an array of candidates")
		}
	} else {
		for n, line := range strings.Split(text, "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") || (n == 0 && strings.HasPrefix(strings.ToLower(line), "media,")) {
				continue
			}
			f := strings.SplitN(line, ",", 4)
			if len(f) < 3 {
				return nil, errors.New("list line needs media,tmdb_id,title")
			}
			id, err := strconv.ParseInt(strings.TrimSpace(f[1]), 10, 64)
			if err != nil {
				return nil, errors.New("list line has an invalid TMDB ID")
			}
			c := Candidate{Media: Media(strings.TrimSpace(f[0])), TMDBID: id, Title: strings.TrimSpace(f[2])}
			if len(f) == 4 {
				c.Year, _ = strconv.Atoi(strings.TrimSpace(f[3]))
			}
			out = append(out, c)
		}
	}
	if len(out) > 20000 {
		return nil, errors.New("list has too many entries")
	}
	for i := range out {
		out[i].Sources = nil
	}
	return out, nil
}

// FileSource reads a provider export or fixture in the normalized format
// on every fetch. It is how offline provider fixtures (TMDB-, Trakt- or
// MDBList-shaped exports converted to the normalized format) are used;
// live provider adapters are not part of this build.
type FileSource struct {
	Name     string
	Path     string
	PageSize int
}

func (f FileSource) Key() string { return f.Name }

func (f FileSource) Fetch(ctx context.Context, page int) ([]Candidate, bool, error) {
	file, err := os.Open(f.Path)
	if err != nil {
		return nil, false, err
	}
	defer file.Close()
	items, err := decodeList(file)
	if err != nil {
		return nil, false, err
	}
	return ListSource{Name: f.Name, Items: items, PageSize: f.PageSize}.Fetch(ctx, page)
}
