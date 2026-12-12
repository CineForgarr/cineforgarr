package acquire

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/release"
	"github.com/cineforgarr/cineforgarr/next/internal/television"
)

// Television batches report the same post-import lifecycle as movies
// (indexed -> accessible -> sampled_playable), driven only by per-file
// evidence. Indexing never reports playback as verified; partial evidence is
// reported as partial; playback evidence cannot precede read evidence.
func TestTVPlaybackReportingRequiresPerFileEvidence(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 8, 6, 0, 0, 0, time.UTC)
	db, _ := tvAssetStore(t, now)
	for _, ep := range []int64{501, 502} {
		if err := db.ObserveEpisodeAvailability(ctx, ep, television.Absent, now); err != nil {
			t.Fatal(err)
		}
	}
	pack := release.Candidate{ID: "sha256:pack", Title: "Fixture.S01.720p.x264-GRP"}
	b, err := db.ReserveOperatorTV(ctx, 91, 1, []int64{501, 502}, "fixture:pack", pack, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ApplyTVManifest(ctx, b, television.Manifest{MountAvailable: true, Complete: true, Files: []television.FileEvidence{
		{StorageID: "s1", AssetRef: "e1@1", SeriesID: 91, EpisodeIDs: []int64{501}, Exact: true},
		{StorageID: "s2", AssetRef: "e2@1", SeriesID: 91, EpisodeIDs: []int64{502}, Exact: true}}}); err != nil {
		t.Fatal(err)
	}
	for _, asset := range []string{"e1@1", "e2@1"} {
		if err := db.ConfirmTVImport(ctx, b, asset, probeFixture{}, now); err != nil {
			t.Fatal(err)
		}
	}
	work, err := db.NextOperatorTV(ctx, now, true)
	if err != nil || work.Batch != b {
		t.Fatalf("work %+v %v", work, err)
	}
	if err := db.SetOperatorTVProgress(ctx, work, "indexed", 0, now, ""); err != nil {
		t.Fatal(err)
	}
	ledger := func() OperatorAcquisition {
		t.Helper()
		rows, err := db.OperatorAcquisitions(ctx)
		if err != nil || len(rows) != 1 {
			t.Fatalf("ledger %+v %v", rows, err)
		}
		return rows[0]
	}
	expect := func(state, playback string, accessible, verified int) {
		t.Helper()
		row := ledger()
		if row.State != state || row.Playback != playback || row.Accessible != accessible || row.PlaybackVerified != verified || row.Covered != 2 {
			t.Fatalf("want %s/%s %d/%d, got %+v", state, playback, accessible, verified, row)
		}
	}
	expect("indexed", PlaybackNotVerified, 0, 0)
	if got, err := db.TVFilesAwaitingEvidence(ctx, 10); err != nil || len(got) != 2 || got[0].Need != AssetRead {
		t.Fatalf("awaiting %+v %v", got, err)
	}
	// Paging resumes strictly after the cursor and ends with an empty page.
	if got, err := db.TVFilesAwaitingEvidenceAfter(ctx, "e1@1", 10); err != nil || len(got) != 1 || got[0].Asset != "e2@1" {
		t.Fatalf("page after e1@1: %+v %v", got, err)
	}
	if got, err := db.TVFilesAwaitingEvidenceAfter(ctx, "e2@1", 10); err != nil || len(got) != 0 {
		t.Fatalf("page after the last file: %+v %v", got, err)
	}

	read := func(asset string) Evidence { return Evidence{Kind: AssetRead, Asset: asset, Bytes: 131072} }
	played := func(asset string, ms int) Evidence { return Evidence{Kind: Decoded, Asset: asset, DecodedMS: ms} }
	if err := db.RecordTVFileEvidence(ctx, played("e1@1", 45000), now); !errors.Is(err, ErrTVEvidenceRejected) {
		t.Fatalf("playback accepted before read evidence: %v", err)
	}
	for _, bad := range []Evidence{read("unknown@1"), {Kind: AssetRead, Asset: "e1@1"}, {Kind: Catalog, Asset: "e1@1"}} {
		if err := db.RecordTVFileEvidence(ctx, bad, now); !errors.Is(err, ErrTVEvidenceRejected) {
			t.Fatalf("invalid evidence %+v accepted: %v", bad, err)
		}
	}
	if err := db.RecordTVFileEvidence(ctx, read("e1@1"), now); err != nil {
		t.Fatal(err)
	}
	expect("indexed", PlaybackNotVerified, 1, 0)
	if err := db.RecordTVFileEvidence(ctx, read("e2@1"), now); err != nil {
		t.Fatal(err)
	}
	expect("accessible", PlaybackNotVerified, 2, 0)
	if err := db.RecordTVFileEvidence(ctx, played("e1@1", 500), now); !errors.Is(err, ErrTVEvidenceRejected) {
		t.Fatalf("sub-second progress accepted as playback: %v", err)
	}
	if err := db.RecordTVFileEvidence(ctx, played("e1@1", 45000), now); err != nil {
		t.Fatal(err)
	}
	expect("accessible", PlaybackPartial, 2, 1)
	if got, err := db.TVFilesAwaitingEvidence(ctx, 10); err != nil || len(got) != 1 || got[0].Asset != "e2@1" || got[0].Need != Decoded {
		t.Fatalf("awaiting %+v %v", got, err)
	}
	if err := db.RecordTVFileEvidence(ctx, played("e2@1", 12000), now); err != nil {
		t.Fatal(err)
	}
	if err := db.RecordTVFileEvidence(ctx, played("e2@1", 12000), now); err != nil {
		t.Fatalf("repeated evidence is not idempotent: %v", err)
	}
	expect("sampled_playable", PlaybackVerified, 2, 2)
	if got, err := db.TVFilesAwaitingEvidence(ctx, 10); err != nil || len(got) != 0 {
		t.Fatalf("verified files still awaiting evidence: %+v %v", got, err)
	}
}
