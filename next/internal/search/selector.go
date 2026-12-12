package search

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/newznab"
	"github.com/cineforgarr/cineforgarr/next/internal/release"
)

// ReferenceSink is the credential boundary for signed/enclosure URLs. A
// production implementation must place URLs in a secret-protected vault and
// return a stable, opaque reference for the same normalized result identity
// even if the signed URL rotates. Plaintext provider URLs never go to SQLite.
type ReferenceSink interface {
	Store(context.Context, newznab.Result) (string, error)
}

type Selector struct {
	Indexer     MovieIndexer
	References  ReferenceSink
	Identity    MovieIdentityProvider
	Preferences release.Preferences
	Category    string
	Limit       int
}

var _ acquire.AlternativeSearcher = (*Selector)(nil)

func (s *Selector) Select(ctx context.Context, movie string) (string, error) {
	return s.SelectAlternative(ctx, movie, nil)
}

func (s *Selector) SelectAlternative(ctx context.Context, movie string, excluded []string) (string, error) {
	if s == nil || s.Indexer == nil || s.References == nil || s.Identity == nil {
		return "", &acquire.Fault{Class: acquire.Contract}
	}
	tmdb, ok := strings.CutPrefix(movie, "tmdb:")
	if !ok || tmdb == "" {
		return "", fmt.Errorf("unsupported movie identity")
	}
	for _, r := range tmdb {
		if r < '0' || r > '9' {
			return "", fmt.Errorf("invalid movie identity")
		}
	}
	identity, err := s.Identity(ctx, movie)
	if err != nil {
		return "", err
	}
	if identity.validate() != nil {
		return "", &acquire.Fault{Class: acquire.Contract}
	}
	req := MovieRequest{IDType: "tmdbid", ID: tmdb, Category: s.Category, Limit: s.Limit, IMDbID: identity.IMDbID}
	rows, err := s.Indexer.SearchMovie(ctx, movieQuery(req))
	if err != nil {
		return "", mapIndexerFault(err)
	}
	ranked := previewRows(rows, req, identity, s.Preferences).Ranked
	byID := make(map[string]newznab.Result, len(rows))
	for _, row := range rows {
		if _, exists := byID[row.ID]; !exists {
			byID[row.ID] = row
		}
	}
	for _, chosen := range ranked {
		row, ok := byID[chosen.ID]
		if !ok {
			return "", &acquire.Fault{Class: acquire.Contract}
		}
		ref, err := s.References.Store(ctx, row)
		if err != nil {
			return "", &acquire.Fault{Class: acquire.Outage}
		}
		if !acquire.ValidReleaseReference(ref) {
			return "", &acquire.Fault{Class: acquire.Contract}
		}
		if !slices.Contains(excluded, ref) {
			return ref, nil
		}
	}
	return "", nil
}

func parse(rows []newznab.Result) []release.Candidate {
	out := make([]release.Candidate, 0, len(rows))
	for _, r := range rows {
		out = append(out, release.Parse(r.ID, r.Title, r.SizeBytes))
	}
	return out
}

func mapIndexerFault(err error) error {
	var f *newznab.Fault
	if !errors.As(err, &f) {
		return &acquire.Fault{Class: acquire.Outage}
	}
	switch f.Kind {
	case newznab.ErrAuth:
		return &acquire.Fault{Class: acquire.Auth}
	case newznab.ErrRate:
		return &acquire.Fault{Class: acquire.RateLimit, RetryAfter: f.RetryAfter}
	case newznab.ErrOutage:
		// A known unavailability window (every indexer cooling down) is
		// carried so the retry does not fire before it can search.
		return &acquire.Fault{Class: acquire.Outage, RetryAfter: f.RetryAfter}
	case newznab.ErrReleaseGone:
		return &acquire.Fault{Class: acquire.Release}
	case newznab.ErrMalformed, newznab.ErrUnsupported, newznab.ErrUnsafeURL:
		return &acquire.Fault{Class: acquire.Contract}
	default:
		return &acquire.Fault{Class: acquire.Outage}
	}
}
