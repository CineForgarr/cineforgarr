package search

import (
	"context"
	"testing"

	"github.com/cineforgarr/cineforgarr/next/internal/newznab"
	"github.com/cineforgarr/cineforgarr/next/internal/release"
)

type fixtureIndexer struct {
	rows   []newznab.Result
	err    error
	called bool
}

func (f *fixtureIndexer) SearchMovie(context.Context, newznab.SearchRequest) ([]newznab.Result, error) {
	f.called = true
	return f.rows, f.err
}
func TestMovieConnectsProviderResultsToDeterministicPolicy(t *testing.T) {
	i := &fixtureIndexer{rows: []newznab.Result{{ID: "b", Title: "Movie.2024.1080p.WEB-DL.x264.English", SizeBytes: 10}, {ID: "a", Title: "Movie.2024.1080p.BluRay.x265.English", SizeBytes: 9}, {ID: "unknown", Title: "Movie.2024.1080p.WEB-DL", SizeBytes: 8}}}
	r, err := Movie(context.Background(), i, MovieRequest{IDType: "tmdbid", ID: "603", Limit: 10}, release.Preferences{QualityFallback: []string{"2160p", "1080p"}, Languages: []string{"en"}, Codecs: []string{"hevc"}})
	if err != nil || !i.called || len(r) != 3 {
		t.Fatalf("results=%+v called=%v err=%v", r, i.called, err)
	}
	if r[0].ID != "a" || r[0].Codec.Evidence != release.Inferred || r[2].Language.Evidence != release.Unknown {
		t.Fatalf("unexpected ranked evidence: %+v", r)
	}
}
func TestMovieRequiresIndexer(t *testing.T) {
	if _, err := Movie(context.Background(), nil, MovieRequest{}, release.Preferences{}); err == nil {
		t.Fatal("missing indexer accepted")
	}
}

func TestPreviewAndManualChoiceRevalidateIdentityAndQuality(t *testing.T) {
	ctx := context.Background()
	source := &fixtureIndexer{rows: []newznab.Result{
		{ID: "false-positive", Title: "Other.2024.1080p.WEB-DL"},
		{ID: "below-profile", Title: "Example.2024.720p.WEB-DL"},
		{ID: "correct", Title: "Example.2024.1080p.WEB-DL"},
	}}
	id := MovieIdentity{Title: "Example", Year: 2024}
	p := release.Preferences{QualityFallback: []string{"1080p"}}
	req := MovieRequest{Title: "Example"}
	preview, err := PreviewMovie(ctx, source, req, id, p)
	if err != nil || len(preview.Ranked) != 1 || preview.Ranked[0].ID != "correct" || len(preview.Rejected) != 2 ||
		preview.Rejected[0].Reason != "movie_identity_mismatch" || preview.Rejected[1].Reason != "resolution_not_allowed" {
		t.Fatalf("preview: %+v %v", preview, err)
	}
	sink := sinkFunc(func(_ context.Context, r newznab.Result) (string, error) { return "fixture:" + r.ID, nil })
	if got, err := ChooseMovieRelease(ctx, source, req, id, p, sink, "correct"); err != nil || got != "fixture:correct" {
		t.Fatalf("manual choice: %q %v", got, err)
	}
	source.rows = append(source.rows, newznab.Result{ID: "correct", Title: "Other.2024.1080p"})
	if _, err := ChooseMovieRelease(ctx, source, req, id, p, sink, "correct"); err == nil {
		t.Fatal("stale preview bypassed revalidation of ambiguous ID")
	}
}

func TestMovieIdentityVetoAndFormatScoringSharedWithAutomaticSelection(t *testing.T) {
	source := &fixtureIndexer{rows: []newznab.Result{
		{ID: "wrong-tmdb", Title: "English.Cam.2024.2160p", Attributes: map[string]string{"tmdbid": "4"}},
		{ID: "wrong-imdb", Title: "English.Cam.2024.2160p", Attributes: map[string]string{"imdb": "0000004"}},
		{ID: "title-only", Title: "English.Cam.2024.1080p.WEB-DL", Attributes: map[string]string{"tmdbid": "0"}},
		{ID: "matching", Title: "English.Cam.2024.1080p.WEB-DL.English", Attributes: map[string]string{"tmdbid": "3", "imdb": "0000003"}},
	}}
	identity := MovieIdentity{Title: "English Cam", Year: 2024, IMDbID: "tt0000003"}
	prefs := release.Preferences{QualityFallback: []string{"2160p", "1080p"}, Languages: []string{"en"}}
	req := MovieRequest{IDType: "tmdbid", ID: "3"}
	got, err := PreviewMovie(t.Context(), source, req, identity, prefs)
	if err != nil || len(got.Ranked) != 2 || got.Ranked[0].ID != "matching" ||
		got.Ranked[1].Language.Evidence != release.Unknown || got.Ranked[1].Source.Value != "web-dl" ||
		len(got.Rejected) != 2 || got.Rejected[0].Reason != "movie_provider_id_conflict" || got.Rejected[1].Reason != "movie_provider_id_conflict" {
		t.Fatalf("identity and scoring: %+v %v", got, err)
	}
	sink := sinkFunc(func(_ context.Context, row newznab.Result) (string, error) { return "fixture:" + row.ID, nil })
	sel := Selector{Indexer: source, Preferences: prefs, References: sink, Identity: func(context.Context, string) (MovieIdentity, error) { return identity, nil }}
	if ref, err := sel.Select(t.Context(), "tmdb:3"); err != nil || ref != "fixture:matching" {
		t.Fatalf("automatic selection chose %q: %v", ref, err)
	}
	if _, err := ChooseMovieRelease(t.Context(), source, req, identity, prefs, sink, "wrong-tmdb"); err == nil {
		t.Fatal("manual selection accepted a conflicting ID")
	}
}

func TestUpgradeNeedsABetterTierIndependentOfCatalogTitle(t *testing.T) {
	source := &fixtureIndexer{rows: []newznab.Result{
		{ID: "same", Title: "Fixture.4K.2024.1080p.PROPER"},
		{ID: "better", Title: "Fixture.4K.2024.2160p"},
	}}
	p := release.Profile{Key: "uhd", Label: "UHD", AllowUpgrades: true, UpgradeCutoff: "2160p",
		Selection: release.Preferences{QualityFallback: []string{"2160p", "1080p"}, Revisions: []string{"proper"}}}
	got, err := PreviewMovie(t.Context(), source, MovieRequest{Title: "Fixture 4K"}, MovieIdentity{Title: "Fixture 4K", Year: 2024}, p.Selection)
	if err != nil || len(got.Ranked) != 2 || got.Ranked[0].ID != "better" {
		t.Fatalf("quality fallback: %+v, %v", got, err)
	}
	current := release.ExistingAsset{Available: true, Resolution: release.Attribute{Value: "1080p", Evidence: release.Verified}}
	if plan, err := p.PlanUpgrade(current, got.Ranked[1]); err != nil || plan.Eligible || plan.Reason != "not_a_better_tier" {
		t.Fatalf("same-tier proper should not authorize an upgrade: %+v %v", plan, err)
	}
	if plan, err := p.PlanUpgrade(current, got.Ranked[0]); err != nil || !plan.Eligible || plan.Reason != "better_tier_requires_asset_verification" {
		t.Fatalf("promising candidate remains subject to verification: %+v %v", plan, err)
	}
}
