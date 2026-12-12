package operatorflow

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/indexers"
	"github.com/cineforgarr/cineforgarr/next/internal/newznab"
	"github.com/cineforgarr/cineforgarr/next/internal/release"
	"github.com/cineforgarr/cineforgarr/next/internal/television"
)

type seriesMetadata television.Series

func (s seriesMetadata) SeriesDetails(context.Context, int64) (television.Series, error) {
	return television.Series(s), nil
}

// prefetchSource is the fixture source plus a scripted NZB prefetch, the
// optional capability the live provider implements.
type prefetchSource struct {
	sourceProvider
	err   error
	calls int
}

func (p *prefetchSource) Prefetch(context.Context, string) error {
	p.calls++
	return p.err
}

const prefetchSeries = 100091

func prefetchFlow(t *testing.T, prefetchErr error) (*Flow, *acquire.Store, *prefetchSource, int64, string) {
	t.Helper()
	return prefetchFlowIn(t, t.TempDir(), prefetchErr)
}

func prefetchFlowIn(t *testing.T, dir string, prefetchErr error) (*Flow, *acquire.Store, *prefetchSource, int64, string) {
	t.Helper()
	ctx := context.Background()
	now := time.Now()
	store, err := acquire.Open(ctx, filepath.Join(dir, "app.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	meta := seriesMetadata{TMDBID: prefetchSeries, TVDBID: 810, Title: "Fixture Series", Status: television.Continuing,
		Seasons: []int{1}, Episodes: []television.Episode{
			{ID: 7501, Number: television.Number{Season: 1, Episode: 1}, Title: "First", AirDate: "2024-05-10"},
			{ID: 7502, Number: television.Number{Season: 1, Episode: 2}, Title: "Second", AirDate: "2024-05-17"},
		}}
	for _, step := range []error{
		store.RefreshSeries(ctx, meta, prefetchSeries, now),
		store.SetSeriesMonitoring(ctx, prefetchSeries, television.Monitoring{Mode: television.All}),
		store.SaveProfile(ctx, release.Profile{Key: "hd", Label: "HD", Selection: release.Preferences{QualityFallback: []string{"1080p"}}}),
		store.SetSeriesProfile(ctx, prefetchSeries, "hd", "tv"),
		store.ObserveEpisodeAvailability(ctx, 7502, television.Absent, now),
	} {
		if step != nil {
			t.Fatal(step)
		}
	}
	f, err := Open(ctx, dir, store, indexers.Fixtures{}, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Close)
	src := &prefetchSource{sourceProvider: f.src, err: prefetchErr}
	f.src = src
	ref, err := fixtureRefs{}.Ref(ctx, "t", prefetchSeries, 2, "synthetic-release")
	if err != nil {
		t.Fatal(err)
	}
	batch, err := store.ReserveOperatorTV(ctx, prefetchSeries, 1, []int64{7502}, ref,
		release.Candidate{ID: "synthetic-release", Title: "Fixture.Series.S01E02.1080p.WEB-DL-GRP"}, now)
	if err != nil {
		t.Fatal(err)
	}
	return f, store, src, batch, ref
}

// The worker path for a release the indexer removed after it was listed:
// nothing is submitted, the batch fails, the release cools down and the
// episode is free for another release.
func TestStepTVFailsBatchWhenPrefetchFindsReleaseGone(t *testing.T) {
	ctx := context.Background()
	f, store, src, batch, ref := prefetchFlow(t, &newznab.Fault{Kind: newznab.ErrReleaseGone})
	if err := f.StepTV(ctx, true); err != nil {
		t.Fatal(err)
	}
	if src.calls != 1 {
		t.Fatalf("prefetch calls: %d", src.calls)
	}
	if _, err := store.TVSubmission(ctx, batch); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("a submission was created for a gone release: %v", err)
	}
	if _, err := store.NextOperatorTV(ctx, time.Now().Add(time.Hour), true); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("failed batch is still worked: %v", err)
	}
	rows, err := store.OperatorAcquisitions(ctx)
	if err != nil || len(rows) != 1 || rows[0].State != "failed" {
		t.Fatalf("ledger %+v %v", rows, err)
	}
	if cooled, err := store.ReleaseCooldowns(ctx, []string{ref}, time.Now()); err != nil || cooled[ref].IsZero() {
		t.Fatalf("gone release not cooled down: %v %v", cooled, err)
	}
	other, err := fixtureRefs{}.Ref(ctx, "t", prefetchSeries, 2, "synthetic-alternative")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ReserveOperatorTV(ctx, prefetchSeries, 1, []int64{7502}, other,
		release.Candidate{ID: "synthetic-alternative", Title: "Fixture.Series.S01E02.REPACK.1080p.WEB-DL-GRP"}, time.Now()); err != nil {
		t.Fatalf("episode not freed for another release: %v", err)
	}
}

// A quota or outage at prefetch is indexer-wide and temporary: the batch
// stays pending for retry and the release is not blamed.
func TestStepTVKeepsBatchPendingOnTransientPrefetchFailure(t *testing.T) {
	ctx := context.Background()
	for _, kind := range []newznab.ErrorKind{newznab.ErrRate, newznab.ErrOutage} {
		t.Run(string(kind), func(t *testing.T) {
			f, store, src, batch, ref := prefetchFlow(t, &newznab.Fault{Kind: kind})
			_ = f.StepTV(ctx, true)
			if src.calls != 1 {
				t.Fatalf("prefetch calls: %d", src.calls)
			}
			if _, err := store.TVSubmission(ctx, batch); !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("submitted despite a failed prefetch: %v", err)
			}
			rows, err := store.OperatorAcquisitions(ctx)
			if err != nil || len(rows) != 1 || rows[0].State == "failed" {
				t.Fatalf("transient prefetch failure failed the batch: %+v %v", rows, err)
			}
			if cooled, err := store.ReleaseCooldowns(ctx, []string{ref}, time.Now()); err != nil || len(cooled) != 0 {
				t.Fatalf("release blamed for an indexer-wide failure: %v %v", cooled, err)
			}
		})
	}
}
