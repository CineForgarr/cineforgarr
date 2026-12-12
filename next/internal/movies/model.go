// Package movies owns canonical movie metadata and monitored library intent,
// independently of backend receipts and library publication.
package movies

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

var (
	ErrInvalidMetadata  = errors.New("invalid movie metadata")
	ErrIdentityConflict = errors.New("movie external identity conflict")
	imdbID              = regexp.MustCompile(`^tt[0-9]{7,12}$`)
	posterRef           = regexp.MustCompile(`^/[A-Za-z0-9_-]{1,120}\.(?:jpg|jpeg|png|webp)$`)
)

type Metadata struct {
	TMDBID      int64    `json:"tmdb_id"`
	IMDbID      string   `json:"imdb_id,omitempty"`
	Title       string   `json:"title"`
	Aliases     []string `json:"aliases,omitempty"`
	ReleaseDate string   `json:"release_date,omitempty"`
	Poster      string   `json:"poster_reference,omitempty"`
}

type Record struct {
	Metadata
	Monitored   bool   `json:"monitored"`
	ProfileKey  string `json:"profile_key"`
	RootKey     string `json:"root_key"`
	RefreshedAt int64  `json:"metadata_refreshed_unix_ms"`
}

type MetadataProvider interface {
	MovieDetails(context.Context, int64) (Metadata, error)
}

// Searcher finds catalog movies by title. It is optional: a metadata
// provider without it cannot offer title search, and callers must say so
// rather than guess.
type Searcher interface {
	SearchMovies(ctx context.Context, query string, limit int) ([]Metadata, error)
}

func (m Metadata) CanonicalKey() string { return fmt.Sprintf("tmdb:%d", m.TMDBID) }

func (m Metadata) Year() int {
	date, err := time.Parse(time.DateOnly, m.ReleaseDate)
	if err != nil {
		return 0
	}
	return date.Year()
}

func ValidTMDBID(id int64) bool { return id > 0 && id <= 1<<31-1 }

func validTitle(title string) bool {
	return len(title) > 0 && len(title) <= 250 && strings.TrimSpace(title) == title &&
		strings.IndexFunc(title, unicode.IsControl) < 0 &&
		strings.IndexFunc(title, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }) >= 0
}

// Normalize bounds provider data, refuses invalid or ambiguous identifiers,
// and removes case-fold-equivalent duplicate aliases.
func (m Metadata) Normalize() (Metadata, error) {
	if !ValidTMDBID(m.TMDBID) || (m.IMDbID != "" && !imdbID.MatchString(m.IMDbID)) ||
		(m.Poster != "" && !posterRef.MatchString(m.Poster)) || len(m.Aliases) > 40 {
		return Metadata{}, ErrInvalidMetadata
	}
	m.Title = strings.TrimSpace(m.Title)
	if !validTitle(m.Title) || (m.ReleaseDate != "" && (m.Year() < 1880 || m.Year() > 2200)) {
		return Metadata{}, ErrInvalidMetadata
	}
	aliases := make([]string, 0, len(m.Aliases))
	for _, candidate := range m.Aliases {
		a := strings.TrimSpace(candidate)
		if !validTitle(a) {
			return Metadata{}, ErrInvalidMetadata
		}
		if !strings.EqualFold(a, m.Title) && !slices.ContainsFunc(aliases, func(v string) bool { return strings.EqualFold(v, a) }) {
			aliases = append(aliases, a)
		}
	}
	if len(aliases) > 20 {
		return Metadata{}, ErrInvalidMetadata
	}
	m.Aliases = aliases
	return m, nil
}

// SearchEligibility does not infer absence from an unobserved mount or
// materialized file. It checks only monitored intent and release timing.
func (r Record) SearchEligibility(now time.Time) string {
	if !r.Monitored {
		return "unmonitored"
	}
	d, err := time.Parse(time.DateOnly, r.ReleaseDate)
	if err != nil {
		return "unknown_release_date"
	}
	if now.Before(d) {
		return "future_release"
	}
	return "eligible_by_monitor_and_release_date"
}
