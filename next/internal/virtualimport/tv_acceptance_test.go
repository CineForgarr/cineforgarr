package virtualimport

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/release"
	"github.com/cineforgarr/cineforgarr/next/internal/television"
)

type seasonFixture struct{}

func (seasonFixture) SeriesDetails(_ context.Context, id int64) (television.Series, error) {
	return television.Series{TMDBID: id, Title: "Acceptance Series", Status: television.Ended, Seasons: []int{1, 2, 3},
		Episodes: []television.Episode{
			{ID: 101, Number: television.Number{Season: 1, Episode: 1}, Title: "One", AirDate: "2024-01-01"},
			{ID: 102, Number: television.Number{Season: 1, Episode: 2}, Title: "Two", AirDate: "2024-01-08"},
			{ID: 103, Number: television.Number{Season: 1, Episode: 3}, Title: "Three", AirDate: "2024-01-15"},
			{ID: 104, Number: television.Number{Season: 1, Episode: 4}, Title: "Four", AirDate: "2024-01-22"},
			{ID: 201, Number: television.Number{Season: 2, Episode: 1}, Title: "Next", AirDate: "2099-01-01"},
			{ID: 301, Number: television.Number{Season: 3, Episode: 1}, Title: "Third Season", AirDate: "2025-01-01"},
		}}, nil
}

type availabilityFixture map[string]acquire.AssetCheck

func (a availabilityFixture) CheckAsset(_ context.Context, ref, _ string) (acquire.AssetCheck, error) {
	if c, ok := a[ref]; ok {
		return c, nil
	}
	return acquire.AssetAvailable, nil
}

// TestTelevisionAcceptanceGate exercises the offline Sonarr-replacement gate:
// pack, incomplete pack fallback, shared season directory, multi-episode
// ownership, verified upgrade, failed upgrade, restart, monitoring changes
// and mount outage, using temporary filesystems and synthetic evidence only.
func TestTelevisionAcceptanceGate(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	now := time.Date(2025, 6, 1, 12, 0, 0, 0, time.UTC)
	const series int64 = 500
	const folder = "Acceptance Series (2024)/Season 01"
	path := filepath.Join(f.data, "tv.sqlite")
	db, err := acquire.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { db.Close() }()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(db.RefreshSeries(ctx, seasonFixture{}, series, now))
	must(db.SetSeriesMonitoring(ctx, series, television.Monitoring{Mode: television.All}))
	must(db.SaveProfile(ctx, release.Profile{Key: "hd", Label: "HD", AllowUpgrades: true, UpgradeCutoff: "1080p",
		Selection: release.Preferences{QualityFallback: []string{"1080p", "720p"}}}))
	must(db.SetSeriesProfile(ctx, series, "hd", "tv"))
	observe := func(state television.Availability, ids ...int64) {
		t.Helper()
		for _, id := range ids {
			must(db.ObserveEpisodeAvailability(ctx, id, state, now))
		}
	}
	observe(television.Absent, 101, 102, 103, 104)

	// Season planning: 4 of 4 aired episodes wanted prefers a pack.
	states, err := db.SeasonStates(ctx, series, 1, now)
	must(err)
	plan := television.PlanSeason(states, television.SeasonOptions{})
	if plan.Strategy != television.StrategyPack || len(plan.Targets) != 4 {
		t.Fatalf("season plan: %+v", plan)
	}
	if s, _ := television.CompareSeasonCandidates(plan, 1, map[int64]int{101: 0, 102: 0, 103: 0, 104: 0}); s != television.StrategyIndividual {
		t.Fatal("worse pack preferred over better individual releases")
	}

	// Gates 2, 3, 5: complete pack listing with a multi-episode file and a missing episode.
	pack, err := db.ReserveTVBatch(ctx, series, 1, []int64{101, 102, 103, 104}, now)
	must(err)
	must(db.RecordTVBatchCandidate(ctx, pack, release.Parse("p", "Acceptance.Series.S01.720p.WEB-DL-GRP", 0)))
	addEpisodeSource(t, f, "pk-e1e2", 1, "sf-12", "pk12.mkv", folder, "Acceptance Series - S01E01-E02")
	addEpisodeSource(t, f, "pk-e3", 1, "sf-3", "pk3.mkv", folder, "Acceptance Series - S01E03")
	manifest := television.Manifest{MountAvailable: true, Complete: true, Files: []television.FileEvidence{
		{StorageID: "sf-12", AssetRef: "pk-e1e2@1", SeriesID: series, EpisodeIDs: []int64{101, 102}, Exact: true},
		{StorageID: "sf-3", AssetRef: "pk-e3@1", SeriesID: series, EpisodeIDs: []int64{103}, Exact: true},
	}}
	cov, err := db.ApplyTVManifest(ctx, pack, manifest)
	if err != nil || len(cov.Missing) != 1 || cov.Missing[0] != 104 {
		t.Fatalf("pack coverage: %+v %v", cov, err)
	}
	// Gate 8: restart across a remount between the two file imports.
	first, err := f.manager.Publish(ctx, "pk-e1e2@1")
	must(err)
	must(db.ConfirmTVImport(ctx, pack, "pk-e1e2@1", f.manager, now))
	linkBefore, err := os.Lstat(first.LibraryPath)
	must(err)
	_, err = f.manager.db.ExecContext(ctx, "UPDATE directories SET dev=dev+1,ino=ino+1")
	must(err)
	must(f.manager.Close())
	f.manager, err = Open(ctx, filepath.Join(f.data, "imports.sqlite"), f.library, []string{f.root}, f.resolver)
	must(err)
	defer f.manager.Close()
	must(db.Close())
	db, err = acquire.Open(ctx, path)
	must(err)
	if _, err := db.ReserveTVBatch(ctx, series, 1, []int64{103}, now); err == nil {
		t.Fatal("materialized but unimported episode was reclaimed after restart")
	}
	_, err = f.manager.Publish(ctx, "pk-e3@1")
	must(err)
	must(db.ConfirmTVImport(ctx, pack, "pk-e3@1", f.manager, now))
	linkAfter, err := os.Lstat(first.LibraryPath)
	must(err)
	if !os.SameFile(linkBefore, linkAfter) {
		t.Fatal("remount replay replaced the existing multi-episode link")
	}
	assets, err := db.EpisodeAssets(ctx, 102)
	if err != nil || len(assets) != 1 || !assets[0].Active || len(assets[0].Episodes) != 2 || assets[0].AdvertisedResolution != "720p" {
		t.Fatalf("multi-episode ownership: %+v %v", assets, err)
	}

	// Gate 3 + 4: targeted fallback for only the missing episode, sharing the season directory.
	states, err = db.SeasonStates(ctx, series, 1, now)
	must(err)
	plan = television.PlanSeason(states, television.SeasonOptions{})
	if plan.Strategy != television.StrategyIndividual || len(plan.Targets) != 1 || plan.Targets[0] != 104 || len(plan.Protected) != 3 {
		t.Fatalf("fallback plan must target only the missing episode: %+v", plan)
	}
	fallback, err := db.ReserveTVBatch(ctx, series, 1, []int64{104}, now)
	must(err)
	addEpisodeSource(t, f, "ind-e4", 1, "sf-4", "e4.mkv", folder, "Acceptance Series - S01E04")
	_, err = db.ApplyTVManifest(ctx, fallback, television.Manifest{MountAvailable: true, Complete: true, Files: []television.FileEvidence{
		{StorageID: "sf-4", AssetRef: "ind-e4@1", SeriesID: series, EpisodeIDs: []int64{104}, Exact: true}}})
	must(err)
	_, err = f.manager.Publish(ctx, "ind-e4@1")
	must(err)
	must(db.ConfirmTVImport(ctx, fallback, "ind-e4@1", f.manager, now))
	entries, err := readPublicationEntries(filepath.Join(f.library, filepath.FromSlash(folder)))
	if err != nil || len(entries) != 3 {
		t.Fatalf("shared season directory: %v %v", entries, err)
	}
	// Duplicate coverage prevention: no episode is eligible again.
	for _, ep := range []int64{101, 102, 103, 104} {
		if _, err := db.ReserveTVBatch(ctx, series, 1, []int64{ep}, now); err == nil {
			t.Fatalf("episode %d reacquired despite active asset", ep)
		}
	}

	// Gate 6: safe upgrade of E3 requires verified current quality and verified replacement.
	observe(television.Available, 101, 102, 103, 104)
	better := release.Parse("u", "Acceptance.Series.S01E03.1080p.BluRay-GRP", 0)
	if _, err := db.ReserveTVUpgrade(ctx, series, 1, []int64{103}, better, now); err == nil {
		t.Fatal("upgrade reserved without verified current quality")
	}
	must(db.RecordTVVerifiedQuality(ctx, "pk-e3@1", "720p", now))
	must(db.RecordTVVerifiedQuality(ctx, "pk-e1e2@1", "1080p", now))
	if d, err := db.PlanTVUpgrade(ctx, series, 1, []int64{101, 103}, better, now); err != nil || d[0].Eligible || !d[1].Eligible {
		t.Fatalf("upgrade decisions: %+v %v", d, err)
	}
	upgrade, err := db.ReserveTVUpgrade(ctx, series, 1, []int64{103}, better, now)
	must(err)
	addEpisodeSource(t, f, "up-e3", 1, "sf-3b", "up3.mkv", folder, "Acceptance Series - S01E03")
	_, err = db.ApplyTVManifest(ctx, upgrade, television.Manifest{MountAvailable: true, Complete: true, Files: []television.FileEvidence{
		{StorageID: "sf-3b", AssetRef: "up-e3@1", SeriesID: series, EpisodeIDs: []int64{103}, Exact: true}}})
	must(err)
	if _, err := f.manager.Replace(ctx, "pk-e3@1", "up-e3@1"); !errors.Is(err, ErrEvidenceRequired) {
		t.Fatalf("unverified replacement: %v", err)
	}
	must(f.manager.VerifyCandidate(ctx, "up-e3@1", &verifierFixture{result: VerifyResult{Verified: true, SampledBytes: 8192}}))
	_, err = f.manager.Replace(ctx, "pk-e3@1", "up-e3@1")
	must(err)
	result, err := db.ConfirmTVImportDetailed(ctx, upgrade, "up-e3@1", f.manager, now)
	if err != nil || len(result.Activated) != 1 || len(result.Superseded) != 1 || result.Superseded[0] != "pk-e3@1" {
		t.Fatalf("upgrade activation: %+v %v", result, err)
	}
	assets, err = db.EpisodeAssets(ctx, 103)
	if err != nil || len(assets) != 2 || !assets[0].Active || assets[0].AssetRef != "up-e3@1" || assets[1].Lifecycle != "superseded" {
		t.Fatalf("replacement history: %+v %v", assets, err)
	}

	// Gate 7: a failed upgrade (verification fails) preserves the original.
	must(db.RecordTVVerifiedQuality(ctx, "ind-e4@1", "720p", now))
	bad := release.Parse("b", "Acceptance.Series.S01E04.1080p.WEB-DL-BAD", 0)
	failing, err := db.ReserveTVUpgrade(ctx, series, 1, []int64{104}, bad, now)
	must(err)
	addEpisodeSource(t, f, "bad-e4", 1, "sf-4b", "bad4.mkv", folder, "Acceptance Series - S01E04")
	_, err = db.ApplyTVManifest(ctx, failing, television.Manifest{MountAvailable: true, Complete: true, Files: []television.FileEvidence{
		{StorageID: "sf-4b", AssetRef: "bad-e4@1", SeriesID: series, EpisodeIDs: []int64{104}, Exact: true}}})
	must(err)
	if err := f.manager.VerifyCandidate(ctx, "bad-e4@1", &verifierFixture{result: VerifyResult{Verified: false}}); !errors.Is(err, ErrEvidenceRequired) {
		t.Fatal("corrupt replacement verified")
	}
	if _, err := db.ConfirmTVImportDetailed(ctx, failing, "bad-e4@1", f.manager, now); err == nil {
		t.Fatal("unpublished, unverified replacement activated")
	}
	must(db.FailTVBatch(ctx, failing, "replacement_verification_failed", 0, now))
	assets, err = db.EpisodeAssets(ctx, 104)
	if err != nil || assets[0].AssetRef != "bad-e4@1" || assets[0].Lifecycle != "failed" || !assets[1].Active || assets[1].AssetRef != "ind-e4@1" {
		t.Fatalf("failed upgrade must keep original active: %+v %v", assets, err)
	}
	link := filepath.Join(f.library, filepath.FromSlash(folder), "Acceptance Series - S01E04.mkv")
	if target, err := os.Readlink(link); err != nil || target != mustEval(t, filepath.Join(f.root, "e4.mkv")) {
		t.Fatalf("original link changed: %q %v", target, err)
	}

	// Gate 9: monitoring changes govern eligibility immediately.
	must(db.SetSeriesMonitoring(ctx, series, television.Monitoring{Mode: television.Seasons, Seasons: []int{2}}))
	if d, err := db.PlanTVUpgrade(ctx, series, 1, []int64{104}, better, now); err != nil || d[0].Eligible {
		t.Fatalf("unmonitored season upgrade eligible: %+v %v", d, err)
	}
	if _, err := db.ReserveTVBatch(ctx, series, 2, []int64{201}, now); err == nil {
		t.Fatal("unaired episode claimed")
	}
	must(db.SetSeriesMonitoring(ctx, series, television.Monitoring{Mode: television.All}))

	// Gate 10: a mount outage opens one incident and triggers no reacquisition.
	outage := availabilityFixture{"up-e3@1": acquire.AssetMountUnavailable, "pk-e1e2@1": acquire.AssetMountUnavailable, "ind-e4@1": acquire.AssetMountUnavailable}
	report, err := db.ReconcileTVAvailability(ctx, outage, acquire.AvailabilityPolicy{}, now)
	if err != nil || !report.Systemic || len(report.Missing) != 0 {
		t.Fatalf("outage report: %+v %v", report, err)
	}
	if _, err := db.ReconcileTVAvailability(ctx, outage, acquire.AvailabilityPolicy{}, now); err != nil {
		t.Fatal(err)
	}
	incidents, err := db.StorageIncidents(ctx, 10)
	if err != nil || len(incidents) != 1 || incidents[0].ClosedAt != 0 {
		t.Fatalf("one correlated incident expected: %+v %v", incidents, err)
	}
	for _, ep := range []int64{101, 102, 103, 104} {
		if assets, _ := db.EpisodeAssets(ctx, ep); !anyActive(assets) {
			t.Fatalf("outage removed active association for %d", ep)
		}
	}
	observe(television.Absent, 301)
	if _, err := db.ReserveTVBatch(ctx, series, 3, []int64{301}, now); !errors.Is(err, acquire.ErrStorageIncident) {
		t.Fatalf("otherwise eligible claim during outage: %v", err)
	}
	// Mass-missing without a mount error is also systemic.
	massMissing := availabilityFixture{"up-e3@1": acquire.AssetMissing, "pk-e1e2@1": acquire.AssetMissing, "ind-e4@1": acquire.AssetMissing}
	if r, err := db.ReconcileTVAvailability(ctx, massMissing, acquire.AvailabilityPolicy{}, now); err != nil || !r.Systemic {
		t.Fatalf("mass missing classified as individual: %+v %v", r, err)
	}
	// Recovery: storage healthy, one confirmed-missing asset becomes eligible individually.
	recovered := availabilityFixture{"up-e3@1": acquire.AssetMissing}
	report, err = db.ReconcileTVAvailability(ctx, recovered, acquire.AvailabilityPolicy{}, now)
	if err != nil || report.Systemic || !report.IncidentClosed || len(report.Missing) != 1 {
		t.Fatalf("recovery: %+v %v", report, err)
	}
	if _, err := db.ReserveTVBatch(ctx, series, 1, []int64{103}, now); err != nil {
		t.Fatalf("confirmed missing episode not eligible for replacement: %v", err)
	}
	if _, err := db.ReserveTVBatch(ctx, series, 1, []int64{101}, now); err == nil {
		t.Fatal("healthy episode reacquired after outage")
	}
	if _, err := db.ReserveTVBatch(ctx, series, 3, []int64{301}, now); err != nil {
		t.Fatalf("eligible episode still blocked after incident closed: %v", err)
	}
	history, err := db.EpisodeHistory(ctx, 103, 20)
	if err != nil || len(history) < 4 || history[0].Kind != "asset_missing" {
		t.Fatalf("episode history: %+v %v", history, err)
	}
}

func anyActive(a []acquire.TVEpisodeAsset) bool {
	for _, x := range a {
		if x.Active {
			return true
		}
	}
	return false
}

func mustEval(t *testing.T, p string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}
