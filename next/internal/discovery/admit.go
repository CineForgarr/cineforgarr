package discovery

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/movies"
	"github.com/cineforgarr/cineforgarr/next/internal/television"
)

// LibraryAdmitter adds admitted candidates to the acquisition catalog.
// Movies use the candidate's identity as metadata; series need a metadata
// provider for their episode list.
type LibraryAdmitter struct {
	Store  *acquire.Store
	Series television.MetadataProvider
	// EmptySeriesFixture is only set by the isolated loopback operator.
	EmptySeriesFixture bool
	RootReady          func(string) bool
	// Reserved refuses TMDB IDs that belong to the fixture acquisition
	// catalog when real providers feed discovery on a fixture server.
	Reserved func(Candidate) bool
}

// ErrReservedID is returned for a real title whose TMDB ID the fixture
// acquisition catalog already uses.
var ErrReservedID = errors.New("this TMDB ID is used by the simulated acquisition catalog on this server; the title was not added")

type candidateMetadata Candidate

func (c candidateMetadata) MovieDetails(_ context.Context, id int64) (movies.Metadata, error) {
	m := movies.Metadata{TMDBID: c.TMDBID, IMDbID: c.IMDbID, Title: c.Title, ReleaseDate: c.ReleaseDate}
	if id != c.TMDBID {
		return movies.Metadata{}, movies.ErrIdentityConflict
	}
	return m, nil
}

func (a LibraryAdmitter) Admit(ctx context.Context, c Candidate, r Rule, now time.Time) error {
	if a.Reserved != nil && a.Reserved(c) {
		return ErrReservedID
	}
	if a.RootReady != nil && !a.RootReady(r.Root) {
		return errors.New("discovery storage root is unavailable; title was not added")
	}
	switch c.Media {
	case Movie:
		if err := a.Store.RefreshMovie(ctx, candidateMetadata(c), c.TMDBID, now); err != nil {
			return fmt.Errorf("movie metadata: %w", err)
		}
		added, err := a.Store.AddMovie(ctx, c.TMDBID, r.Profile, r.Root, true)
		if err != nil {
			return fmt.Errorf("add movie: %w", err)
		}
		if !added {
			return errors.New("movie already present")
		}
		return nil
	case Series:
		if a.Series == nil {
			return errors.New("no series metadata provider is configured")
		}
		mode := television.Mode(r.SeriesMonitor)
		if mode == "" {
			mode = television.Future
		}
		m := television.Monitoring{Mode: mode}
		if mode == television.Future {
			m.StartedOn = now.UTC().Format(time.DateOnly)
		}
		md, err := a.Series.SeriesDetails(ctx, c.TMDBID)
		if err != nil {
			return fmt.Errorf("series metadata: %w", err)
		}
		if md.TMDBID != c.TMDBID {
			return television.ErrIdentityConflict
		}
		if a.EmptySeriesFixture {
			if a.RootReady == nil && r.Root != "fixture" {
				return errors.New("synthetic discovery requires a configured fixture root")
			}
			return a.Store.AddEmptyFixtureSeries(ctx, md, r.Profile, r.Root, m, now)
		}
		return a.Store.AddCatalogSeries(ctx, md, r.Profile, r.Root, m, now)
	}
	return errors.New("unknown media")
}
