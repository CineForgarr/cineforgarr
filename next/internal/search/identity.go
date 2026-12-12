package search

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/movies"
	"github.com/cineforgarr/cineforgarr/next/internal/release"
)

// MovieIdentity comes from a trusted catalog, not an indexer result.
type MovieIdentity struct {
	Title   string
	Year    int
	Aliases []string
	IMDbID  string // optional; lets imdbid-only indexers be searched
}

type MovieIdentityProvider func(context.Context, string) (MovieIdentity, error)

type MovieCatalog interface {
	Movie(context.Context, int64) (movies.Record, error)
}

// FromMovieCatalog connects automatic selection to monitored intent and
// validated metadata. Manual interactive searches use a separate path.
func FromMovieCatalog(catalog MovieCatalog, now func() time.Time) MovieIdentityProvider {
	if now == nil {
		now = time.Now
	}
	return func(ctx context.Context, key string) (MovieIdentity, error) {
		idText, ok := strings.CutPrefix(key, "tmdb:")
		id, err := strconv.ParseInt(idText, 10, 32)
		if !ok || err != nil || !movies.ValidTMDBID(id) || catalog == nil {
			return MovieIdentity{}, &acquire.Fault{Class: acquire.Contract}
		}
		r, err := catalog.Movie(ctx, id)
		if err != nil || r.SearchEligibility(now()) != "eligible_by_monitor_and_release_date" {
			return MovieIdentity{}, &acquire.Fault{Class: acquire.Contract}
		}
		return MovieIdentity{Title: r.Title, Year: r.Year(), Aliases: r.Aliases, IMDbID: r.IMDbID}, nil
	}
}

func (m MovieIdentity) validate() error {
	if m.Year < 1880 || m.Year > 2200 || len(m.Aliases) > 20 || !validTitle(m.Title) {
		return errors.New("movie identity is incomplete or ambiguous")
	}
	for _, a := range m.Aliases {
		if !validTitle(a) {
			return errors.New("invalid movie identity alias")
		}
	}
	return nil
}

func validTitle(s string) bool {
	return len(s) <= 250 && len(titleTokens(s)) != 0
}

func titleTokens(v string) []string {
	return strings.FieldsFunc(strings.ToLower(v), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r) && !unicode.IsMark(r)
	})
}

// moviePrefix returns the number of tokens belonging to the title and year.
func (m MovieIdentity) moviePrefix(c release.Candidate) int {
	if len(c.Title) == 0 || len(c.Title) > 2048 || c.TV.Evidence != release.Unknown {
		return 0
	}
	tokens := titleTokens(c.Title)
	year := strconv.Itoa(m.Year)
	for _, title := range append([]string{m.Title}, m.Aliases...) {
		want := titleTokens(title)
		if len(tokens) > len(want) && tokens[len(want)] == year && slices.Equal(tokens[:len(want)], want) {
			return len(want) + 1
		}
	}
	return 0
}

var titleTokenPositions = regexp.MustCompile(`[\pL\pN\pM]+`)

// Parse format markers only after the catalog identity. Keep the full title
// for display and user-defined term policy and retain the original TV scope.
func releaseAfterIdentity(c release.Candidate, prefix int) release.Candidate {
	spans := titleTokenPositions.FindAllStringIndex(c.Title, prefix)
	if len(spans) != prefix || prefix == 0 {
		return c
	}
	formats := release.Parse(c.ID, c.Title[spans[prefix-1][1]:], c.Size)
	formats.Title, formats.TV = c.Title, c.TV
	return formats
}

// Provider IDs can veto a release, never prove title/year/episode scope.
// Some indexers omit IDs or send a zero placeholder. Nonzero numeric IDs
// must agree with the corresponding identity when the catalog knows it.
func providerIDConflict(attrs map[string]string, keys []string, expected string, imdb bool) bool {
	parseID := func(s string) int64 {
		s = strings.ToLower(strings.TrimSpace(s))
		if imdb {
			s = strings.TrimPrefix(s, "tt")
		}
		if s == "" || strings.IndexFunc(s, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
			return 0
		}
		id, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return 0
		}
		return id
	}
	want := parseID(expected)
	for key, value := range attrs {
		if slices.Contains(keys, strings.ToLower(key)) {
			if got := parseID(value); want > 0 && got > 0 && got != want {
				return true
			}
		}
	}
	return false
}

func movieIDsConflict(attrs map[string]string, req MovieRequest, identity MovieIdentity) bool {
	tmdb, imdb := "", identity.IMDbID
	if imdb == "" {
		imdb = req.IMDbID
	}
	switch req.IDType {
	case "tmdbid":
		tmdb = req.ID
	case "imdbid":
		if imdb == "" {
			imdb = req.ID
		}
	}
	return providerIDConflict(attrs, []string{"tmdbid", "tmdb"}, tmdb, false) ||
		providerIDConflict(attrs, []string{"imdbid", "imdb"}, imdb, true)
}
