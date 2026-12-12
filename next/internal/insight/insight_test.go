package insight

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/release"
)

type fake struct {
	movies []acquire.MovieSummary
	series []acquire.SeriesSummary
}

func (f fake) MovieSummaries(context.Context, time.Time) ([]acquire.MovieSummary, error) {
	return f.movies, nil
}
func (f fake) SeriesSummaries(context.Context, time.Time) ([]acquire.SeriesSummary, error) {
	return f.series, nil
}
func (fake) Profiles(context.Context) ([]release.Profile, error) {
	return []release.Profile{
		{Key: "hd", Label: "HD", AllowUpgrades: true, UpgradeCutoff: "1080p", Selection: release.Preferences{QualityFallback: []string{"2160p", "1080p", "720p"}}},
		{Key: "any", Label: "Any", Selection: release.Preferences{QualityFallback: []string{"1080p", "720p"}}},
	}, nil
}

func TestCutoffStatus(t *testing.T) {
	p := release.Profile{AllowUpgrades: true, UpgradeCutoff: "1080p", Selection: release.Preferences{QualityFallback: []string{"2160p", "1080p", "720p"}}}
	for q, want := range map[string]string{"2160p": "met", "1080p": "met", "720p": "below", "480p": "unknown"} {
		if got := p.CutoffStatus(q); got != want {
			t.Errorf("%s: %s, want %s", q, got, want)
		}
	}
	p.AllowUpgrades = false
	if p.CutoffStatus("720p") != "disabled" {
		t.Error("upgrades off not reported")
	}
}

func TestAnalyzeFindings(t *testing.T) {
	lib := fake{
		movies: []acquire.MovieSummary{
			{TMDBID: 1, Title: "Low", Profile: "hd", Root: "films", Status: "available", Availability: "available", Asset: "a1", Quality: "720p", QualityProof: "verified"},
			{TMDBID: 2, Title: "Good", Profile: "hd", Root: "films", Status: "available", Asset: "a2", Quality: "1080p", QualityProof: "verified"},
			{TMDBID: 3, Title: "Guess", Profile: "hd", Root: "films", Status: "available", Asset: "a3", Quality: "720p", QualityProof: "advertised"},
			{TMDBID: 4, Title: "NoUpgrades", Profile: "any", Root: "films", Status: "available", Asset: "a4", Quality: "720p", QualityProof: "verified"},
			{TMDBID: 5, Title: "Orphan", Profile: "deleted", Root: "kids", Status: "wanted"},
			{TMDBID: 6, Title: "Gone", Profile: "hd", Root: "films", Status: "missing", Asset: "a6"},
			{TMDBID: 7, Title: "Idle", Profile: "hd", Root: "films", Status: "unmonitored"},
		},
		series: []acquire.SeriesSummary{
			{TMDBID: 90, Title: "Behind", Profile: "hd", Root: "tv", Aired: 10, Available: 10, AiredAvailable: 7, Episodes: 12},
			{TMDBID: 91, Title: "Caught up", Profile: "hd", Root: "tv", Aired: 5, Available: 5, AiredAvailable: 5, Episodes: 5},
		},
	}
	rep, err := Analyze(context.Background(), lib, time.Unix(0, 0))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Finding{}
	for _, f := range rep.Findings {
		got[f.Key] = f
	}
	ids := func(key string) string {
		s := ""
		for _, it := range got[key].Items {
			s += fmt.Sprintf("%d,", it.TMDBID)
		}
		return s
	}
	want := map[string]string{"below_cutoff": "1,", "unverified_quality": "3,", "missing_profile": "5,", "missing_files": "6,",
		"unmonitored_without_file": "7,", "series_gaps": "90,"}
	for k, v := range want {
		if ids(k) != v || got[k].Count != len(got[k].Items) {
			t.Errorf("%s: %q (count %d), want %q", k, ids(k), got[k].Count, v)
		}
	}
	if len(rep.Findings) != len(want) || rep.Findings[0].Severity != Problem || rep.Findings[len(rep.Findings)-1].Severity != Info {
		t.Fatalf("findings order: %+v", rep.Findings)
	}
	if rep.Movies != 7 || rep.Series != 2 || rep.EpisodesAired != 15 || rep.EpisodesHeld != 12 {
		t.Fatalf("totals %+v", rep)
	}
	if rep.Quality[0] != (Bucket{Key: "720p", Count: 3}) || rep.Roots[0] != (Bucket{Key: "films", Count: 6}) {
		t.Fatalf("buckets %+v %+v", rep.Quality, rep.Roots)
	}
}

func TestFindingItemsBounded(t *testing.T) {
	var ms []acquire.MovieSummary
	for i := range 120 {
		ms = append(ms, acquire.MovieSummary{TMDBID: int64(i + 1), Title: "x", Profile: "gone", Status: "wanted"})
	}
	rep, err := Analyze(context.Background(), fake{movies: ms}, time.Unix(0, 0))
	if err != nil || len(rep.Findings) != 1 || rep.Findings[0].Count != 120 || len(rep.Findings[0].Items) != maxItems {
		t.Fatalf("%+v %v", rep.Findings, err)
	}
}
