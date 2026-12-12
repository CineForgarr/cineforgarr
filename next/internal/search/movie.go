// Package search connects provider results to deterministic release policy.
package search

import (
	"context"
	"errors"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/newznab"
	"github.com/cineforgarr/cineforgarr/next/internal/release"
)

type MovieRequest struct {
	IDType, ID, Category string
	IMDbID               string // fallback identity for indexers without tmdbid
	Title                string
	Limit                int
}
type MovieIndexer interface {
	SearchMovie(context.Context, newznab.SearchRequest) ([]newznab.Result, error)
}

// Movie asks the indexer only after its Newznab capabilities have been checked,
// converts results with title-inferred (not verified) attributes, then applies
// deterministic quality fallback and preference ranking.
func Movie(ctx context.Context, indexer MovieIndexer, req MovieRequest, prefs release.Preferences) ([]release.Candidate, error) {
	if indexer == nil {
		return nil, errors.New("movie indexer is required")
	}
	rs, err := indexer.SearchMovie(ctx, movieQuery(req))
	if err != nil {
		return nil, err
	}
	candidates := make([]release.Candidate, 0, len(rs))
	for _, r := range rs {
		candidates = append(candidates, release.Parse(r.ID, r.Title, r.SizeBytes))
	}
	return release.Rank(candidates, prefs), nil
}

type MoviePreview struct {
	Ranked   []release.Candidate `json:"ranked"`
	Rejected []release.Rejection `json:"rejected"`
}

func movieQuery(req MovieRequest) newznab.SearchRequest {
	return newznab.SearchRequest{IDType: req.IDType, ID: req.ID, Title: req.Title, Category: req.Category, Limit: req.Limit, FallbackIMDb: req.IMDbID}
}

// PreviewMovie is read-only with respect to acquisitions. It reports
// rejected identity and quality candidates without exposing enclosure URLs.
func PreviewMovie(ctx context.Context, indexer MovieIndexer, req MovieRequest, identity MovieIdentity, prefs release.Preferences) (MoviePreview, error) {
	if indexer == nil || identity.validate() != nil {
		return MoviePreview{}, errors.New("movie preview requires verified catalog identity and indexer")
	}
	rows, err := indexer.SearchMovie(ctx, movieQuery(req))
	if err != nil {
		return MoviePreview{}, mapIndexerFault(err)
	}
	return previewRows(rows, req, identity, prefs), nil
}

func previewRows(rows []newznab.Result, req MovieRequest, identity MovieIdentity, prefs release.Preferences) MoviePreview {
	counts := map[string]int{}
	for _, r := range rows {
		counts[r.ID]++
	}
	var allowed []release.Candidate
	out := MoviePreview{}
	for i, c := range parse(rows) {
		prefix := identity.moviePrefix(c)
		switch {
		case c.ID == "" || counts[c.ID] != 1:
			out.Rejected = append(out.Rejected, release.Rejection{ID: c.ID, Reason: "ambiguous_release_identity"})
		case movieIDsConflict(rows[i].Attributes, req, identity):
			out.Rejected = append(out.Rejected, release.Rejection{ID: c.ID, Reason: "movie_provider_id_conflict"})
		case prefix == 0:
			out.Rejected = append(out.Rejected, release.Rejection{ID: c.ID, Reason: "movie_identity_mismatch"})
		default:
			allowed = append(allowed, releaseAfterIdentity(c, prefix))
		}
	}
	ranked, rejected := release.Evaluate(allowed, prefs)
	out.Ranked, out.Rejected = ranked, append(out.Rejected, rejected...)
	return out
}

// ChooseMovieRelease resolves a human-selected opaque candidate ID only after
// a fresh read confirms the same release meets identity and quality policy.
func ChooseMovieRelease(ctx context.Context, indexer MovieIndexer, req MovieRequest, identity MovieIdentity,
	prefs release.Preferences, sink ReferenceSink, candidateID string) (string, error) {
	if sink == nil || indexer == nil || identity.validate() != nil || candidateID == "" || len(candidateID) > 128 {
		return "", errors.New("invalid manual release selection")
	}
	rows, err := indexer.SearchMovie(ctx, movieQuery(req))
	if err != nil {
		return "", mapIndexerFault(err)
	}
	for _, allowed := range previewRows(rows, req, identity, prefs).Ranked {
		if allowed.ID != candidateID {
			continue
		}
		for _, r := range rows {
			if r.ID != candidateID {
				continue
			}
			ref, err := sink.Store(ctx, r)
			if err != nil {
				return "", err
			}
			if !acquire.ValidReleaseReference(ref) {
				return "", errors.New("invalid protected release reference")
			}
			return ref, nil
		}
	}
	return "", errors.New("selected release is no longer eligible")
}
