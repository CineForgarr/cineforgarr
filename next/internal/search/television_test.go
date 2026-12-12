package search

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cineforgarr/cineforgarr/next/internal/newznab"
	"github.com/cineforgarr/cineforgarr/next/internal/release"
)

func TestTVPreviewUsesDocumentedNewznabEpisodeEndpoint(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch q.Get("t") {
		case "caps":
			fmt.Fprint(w, `<caps><searching><tv-search available="yes" supportedParams="q,season,ep"/></searching></caps>`)
		case "tvsearch":
			if q.Get("season") != "0" || q.Get("ep") != "1" || q.Get("q") != "Fixture" {
				t.Errorf("wrong episode request: %v", q)
			}
			fmt.Fprint(w, `<rss><channel><item><title>Fixture.S00E01.1080p.WEB-DL</title><guid>fixture-special</guid><enclosure url="https://fixture.invalid/test"/></item></channel></rss>`)
		default:
			t.Errorf("unexpected request mode")
		}
	}))
	defer server.Close()
	c, err := newznab.New(server.URL, "fixture-key", newznab.Options{})
	if err != nil {
		t.Fatal(err)
	}
	episode := 1
	preview, err := PreviewTV(context.Background(), c, TVRequest{SeriesTitle: "Fixture", Season: 0, Episode: &episode,
		Wanted: map[int]int64{1: 101}}, release.Preferences{QualityFallback: []string{"1080p"}})
	if err != nil || len(preview.Ranked) != 1 || len(preview.Ranked[0].AdvertisedEpisodeIDs) != 1 ||
		preview.Ranked[0].AdvertisedEpisodeIDs[0] != 101 {
		t.Fatalf("special preview: %+v %v", preview, err)
	}
}

type tvFixtureIndex func(context.Context, newznab.SearchRequest) (newznab.Page, error)

func (f tvFixtureIndex) SearchTVPage(ctx context.Context, req newznab.SearchRequest) (newznab.Page, error) {
	return f(ctx, req)
}

func TestTVRankingDistinguishesPackHeuristicFromExactRequestedScope(t *testing.T) {
	f := tvFixtureIndex(func(_ context.Context, req newznab.SearchRequest) (newznab.Page, error) {
		if req.IDType != "tvdbid" || req.ID != "7" || req.Season == nil || *req.Season != 1 {
			t.Errorf("unexpected TV query: %+v", req)
		}
		return newznab.Page{NextOffset: -1, Results: []newznab.Result{
			{ID: "pack", Title: "Fixture.Show.S01.COMPLETE.1080p.WEB-DL"},
			{ID: "episode", Title: "Fixture.Show.S01E01.1080p.WEB-DL"},
			{ID: "multi", Title: "Fixture.Show.S01E01-E02.1080p.WEB-DL"},
			{ID: "wrong", Title: "Different.Show.S01E01.1080p.WEB-DL"},
			{ID: "unexpected", Title: "Fixture.Show.S01E03.1080p.WEB-DL"},
		}}, nil
	})
	req := TVRequest{SeriesTitle: "Fixture Show", TVDBID: 7, Season: 1, Wanted: map[int]int64{1: 101, 2: 102}, PreferPack: true}
	p := release.Preferences{QualityFallback: []string{"1080p"}}
	out, err := PreviewTV(context.Background(), f, req, p)
	if err != nil || len(out.Ranked) != 3 || out.Ranked[0].ID != "pack" || len(out.Ranked[0].AdvertisedEpisodeIDs) != 0 ||
		out.Ranked[1].ID != "multi" || len(out.Rejected) != 2 {
		t.Fatalf("pack preview: %+v %v", out, err)
	}
	episode := 1
	req.Episode, req.Wanted = &episode, map[int]int64{1: 101}
	out, err = PreviewTV(context.Background(), f, req, p)
	if err != nil || len(out.Ranked) != 1 || out.Ranked[0].ID != "episode" {
		t.Fatalf("episode preview: %+v %v", out, err)
	}
}

// Live defect: "Sherlock.Holmes.1954.S01..." was rejected as a title
// mismatch for the 1954 series. Exactly the series' own first-air year may
// sit between the title and the season token; any other year still fails.
func TestTVTitleAcceptsOnlyTheSeriesOwnYear(t *testing.T) {
	f := tvFixtureIndex(func(context.Context, newznab.SearchRequest) (newznab.Page, error) {
		return newznab.Page{NextOffset: -1, Results: []newznab.Result{
			{ID: "own-year", Title: "Fixture.Show.1954.S01.480p.DVDRip.x265-GRP"},
			{ID: "other-year", Title: "Fixture.Show.2010.S01.480p.DVDRip.x265-GRP"},
			{ID: "plain", Title: "Fixture.Show.S01.480p.DVDRip.x265-GRP"},
		}}, nil
	})
	req := TVRequest{SeriesTitle: "Fixture Show", TVDBID: 7, Season: 1, Wanted: map[int]int64{1: 101, 2: 102}, PreferPack: true, Year: 1954}
	p := release.Preferences{QualityFallback: []string{"480p"}}
	out, err := PreviewTV(context.Background(), f, req, p)
	ranked := map[string]bool{}
	for _, r := range out.Ranked {
		ranked[r.ID] = true
	}
	if err != nil || !ranked["own-year"] || !ranked["plain"] || ranked["other-year"] || len(out.Rejected) != 1 ||
		out.Rejected[0].ID != "other-year" || out.Rejected[0].Reason != "series_title_mismatch" {
		t.Fatalf("year disambiguation: %+v %v", out, err)
	}
	req.Year = 0
	if out, err = PreviewTV(context.Background(), f, req, p); err != nil || len(out.Ranked) != 1 || out.Ranked[0].ID != "plain" {
		t.Fatalf("unknown series year must not accept a year token: %+v %v", out, err)
	}
}

func TestTVIdentityConflictAndTitleResolutionAreNotReleaseEvidence(t *testing.T) {
	f := tvFixtureIndex(func(context.Context, newznab.SearchRequest) (newznab.Page, error) {
		return newznab.Page{Results: []newznab.Result{
			{ID: "other-show", Title: "The.4K.Show.S01E01.2160p", Attributes: map[string]string{"tvdbid": "77"}},
			{ID: "title-only", Title: "The.4K.Show.S01E01.WEB-DL"},
			{ID: "match", Title: "The.4K.Show.S01E01.1080p", Attributes: map[string]string{"tvdb": "7"}},
		}}, nil
	})
	got, err := PreviewTV(t.Context(), f, TVRequest{SeriesTitle: "The 4K Show", TVDBID: 7, Season: 1, Wanted: map[int]int64{1: 101}},
		release.Preferences{QualityFallback: []string{"2160p", "1080p"}})
	if err != nil || len(got.Ranked) != 1 || got.Ranked[0].ID != "match" || got.Ranked[0].Tier != 1 ||
		len(got.Rejected) != 2 || got.Rejected[0].Reason != "series_provider_id_conflict" || got.Rejected[1].Reason != "unresolved_resolution" {
		t.Fatalf("preview: %+v %v", got, err)
	}
}
