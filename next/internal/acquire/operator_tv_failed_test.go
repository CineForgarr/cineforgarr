package acquire

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/release"
	"github.com/cineforgarr/cineforgarr/next/internal/television"
)

// A receipt the backend definitively failed (articles missing on every
// provider) must close the operator batch as failed: the release is cooled
// down, the episode claim is freed, the season is not left in intervention,
// and a different release can be reserved. Live defect: the batch was
// re-polled 8 times and parked in intervention, blocking the episode.
func TestDefinitivelyFailedOperatorTVBatchFreesEpisodeForAnotherRelease(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 8, 4, 25, 0, 0, time.UTC)
	db, _ := tvAssetStore(t, now)
	if err := db.ObserveEpisodeAvailability(ctx, 502, television.Absent, now); err != nil {
		t.Fatal(err)
	}
	dead := release.Candidate{ID: "sha256:dead", Title: "Fixture.S01E02.720p.x264-GRP"}
	b, err := db.ReserveOperatorTV(ctx, 91, 1, []int64{502}, "fixture:dead", dead, now)
	if err != nil {
		t.Fatal(err)
	}
	x, err := db.claimTVSubmission(ctx, b, "fixture:dead", now, 10)
	if err != nil {
		t.Fatal(err)
	}
	out := x
	out.State, out.Receipt = Accepted, "receipt-dead"
	if err := db.finishTVSubmission(ctx, x, out); err != nil {
		t.Fatal(err)
	}
	work, err := db.NextOperatorTV(ctx, now, true)
	if err != nil || work.Batch != b {
		t.Fatalf("work %+v %v", work, err)
	}

	// What the operator worker does on infinidysk.Rejected.
	if err := db.FailTVBatch(ctx, b, "individual_release", 0, now); err != nil {
		t.Fatal(err)
	}

	pending, intervention, err := db.OperatorTVSeasonState(ctx, 91, 1)
	if err != nil || pending || intervention {
		t.Fatalf("season still blocked: pending=%v intervention=%v %v", pending, intervention, err)
	}
	if _, err := db.NextOperatorTV(ctx, now.Add(time.Hour), true); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("failed batch is still worked: %v", err)
	}
	rows, err := db.OperatorAcquisitions(ctx)
	if err != nil || len(rows) != 1 || rows[0].State != "failed" {
		t.Fatalf("ledger %+v %v", rows, err)
	}
	if _, err := db.ReserveOperatorTV(ctx, 91, 1, []int64{502}, "fixture:dead", dead, now); !errors.Is(err, ErrReleaseCooldown) {
		t.Fatalf("dead release was not cooled down: %v", err)
	}
	alt := release.Candidate{ID: "sha256:alt", Title: "Fixture.S01E02.REDUX.720p.x264-GRP"}
	if _, err := db.ReserveOperatorTV(ctx, 91, 1, []int64{502}, "fixture:alt", alt, now); err != nil {
		t.Fatalf("episode not freed for another release: %v", err)
	}
}

// Resuming an operator TV batch from intervention requires a receipt (no
// re-send is possible) and puts exactly that batch back to pending.
func TestResumeOperatorTVRequiresReceipt(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 8, 4, 25, 0, 0, time.UTC)
	db, _ := tvAssetStore(t, now)
	if err := db.ObserveEpisodeAvailability(ctx, 502, television.Absent, now); err != nil {
		t.Fatal(err)
	}
	c := release.Candidate{ID: "sha256:a", Title: "Fixture.S01E02.720p.x264-GRP"}
	b, err := db.ReserveOperatorTV(ctx, 91, 1, []int64{502}, "fixture:a", c, now)
	if err != nil {
		t.Fatal(err)
	}
	work, err := db.NextOperatorTV(ctx, now, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetOperatorTVProgress(ctx, work, "intervention", 8, now, "notify:invalid_provider_evidence"); err != nil {
		t.Fatal(err)
	}
	if err := db.ResumeOperatorTV(ctx, b, now); !errors.Is(err, ErrResumeUnsafe) {
		t.Fatalf("pre-receipt resume: %v", err)
	}
	if _, err := db.TVResumeAssets(ctx, b); !errors.Is(err, ErrResumeUnsafe) {
		t.Fatalf("pre-receipt publication eligibility: %v", err)
	}
	x, err := db.claimTVSubmission(ctx, b, "fixture:a", now, 10)
	if err != nil {
		t.Fatal(err)
	}
	out := x
	out.State, out.Receipt = Accepted, "receipt-a"
	if err := db.finishTVSubmission(ctx, x, out); err != nil {
		t.Fatal(err)
	}
	if rows, err := db.OperatorAcquisitions(ctx); err != nil || len(rows) != 1 || rows[0].Failure != "notify:invalid_provider_evidence" {
		t.Fatalf("intervention reason not reported: %+v %v", rows, err)
	}
	if err := db.ResumeOperatorTV(ctx, b, now); err != nil {
		t.Fatalf("resume with receipt: %v", err)
	}
	if rows, err := db.OperatorAcquisitions(ctx); err != nil || len(rows) != 1 || rows[0].Failure != "" {
		t.Fatalf("resume kept a stale reason: %+v %v", rows, err)
	}
	again, err := db.NextOperatorTV(ctx, now, true)
	if err != nil || again.Batch != b || again.Retries != 0 {
		t.Fatalf("resumed work %+v %v", again, err)
	}
	if err := db.ResumeOperatorTV(ctx, b, now); !errors.Is(err, ErrResumeUnsafe) {
		t.Fatalf("double resume: %v", err)
	}
	if _, err := db.TVResumeAssets(ctx, b); !errors.Is(err, ErrResumeUnsafe) {
		t.Fatalf("pending batch must not recover publications: %v", err)
	}
}

// A release the indexer no longer has (found while prefetching, before any
// submission) closes the batch, cools that release down and frees the
// episode for a different release. Once a submission exists, the
// pre-submission path is refused and nothing changes.
func TestUnsubmittedTVBatchFailureCoolsDownTheGoneRelease(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	db, _ := tvAssetStore(t, now)
	if err := db.ObserveEpisodeAvailability(ctx, 502, television.Absent, now); err != nil {
		t.Fatal(err)
	}
	gone := release.Candidate{ID: "sha256:gone", Title: "Fixture.S01E02.720p.x264-GRP"}
	b, err := db.ReserveOperatorTV(ctx, 91, 1, []int64{502}, "fixture:gone", gone, now)
	if err != nil {
		t.Fatal(err)
	}
	work, err := db.NextOperatorTV(ctx, now, true)
	if err != nil || work.Batch != b {
		t.Fatalf("work %+v %v", work, err)
	}
	if err := db.FailTVBatchUnsubmitted(ctx, b, "not a reference", "indexer_release_unavailable", 0, now); err == nil {
		t.Fatal("accepted an invalid release reference")
	}
	// What the operator worker does on newznab.ErrReleaseGone at prefetch.
	if err := db.FailTVBatchUnsubmitted(ctx, b, "fixture:wrong", "prefetch:release_unavailable", 0, now); !errors.Is(err, television.ErrIdentityConflict) {
		t.Fatalf("unsubmitted failure accepted another release's identity: %v", err)
	}
	if err := db.FailTVBatchUnsubmitted(ctx, b, "fixture:gone", "prefetch:release_unavailable", 0, now); err != nil {
		t.Fatal(err)
	}
	if pending, intervention, err := db.OperatorTVSeasonState(ctx, 91, 1); err != nil || pending || intervention {
		t.Fatalf("season still blocked: pending=%v intervention=%v %v", pending, intervention, err)
	}
	if _, err := db.ReserveOperatorTV(ctx, 91, 1, []int64{502}, "fixture:gone", gone, now); !errors.Is(err, ErrReleaseCooldown) {
		t.Fatalf("gone release was not cooled down: %v", err)
	}
	alt := release.Candidate{ID: "sha256:alt", Title: "Fixture.S01E02.REDUX.720p.x264-GRP"}
	b2, err := db.ReserveOperatorTV(ctx, 91, 1, []int64{502}, "fixture:alt", alt, now)
	if err != nil {
		t.Fatalf("episode not freed for another release: %v", err)
	}

	// After a submission exists, only the post-submission path applies.
	x, err := db.claimTVSubmission(ctx, b2, "fixture:alt", now, 10)
	if err != nil {
		t.Fatal(err)
	}
	out := x
	out.State, out.Receipt = Accepted, "receipt-alt"
	if err := db.finishTVSubmission(ctx, x, out); err != nil {
		t.Fatal(err)
	}
	if err := db.FailTVBatchUnsubmitted(ctx, b2, "fixture:alt", "indexer_release_unavailable", 0, now); !errors.Is(err, ErrBatchActive) {
		t.Fatalf("pre-submission failure applied to a submitted batch: %v", err)
	}
	if cooled, err := db.ReleaseCooldowns(ctx, []string{"fixture:alt"}, now); err != nil || len(cooled) != 0 {
		t.Fatalf("refused failure still cooled the release: %v %v", cooled, err)
	}
	if members, err := db.TVBatch(ctx, b2); err != nil || len(members) != 1 || members[0].State != "reserved" {
		t.Fatalf("refused failure changed the batch: %+v %v", members, err)
	}
}

// Recovery review reads a batch's receipt, files and episode numbers
// without writing; imported and still-materialized files are distinct.
func TestTVBatchEvidenceSnapshot(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 8, 9, 30, 0, 0, time.UTC)
	db, _ := tvAssetStore(t, now)
	for _, ep := range []int64{501, 502, 503} {
		if err := db.ObserveEpisodeAvailability(ctx, ep, television.Absent, now); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.TVBatchEvidence(ctx, 99); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("unknown batch: %v", err)
	}
	pack := release.Candidate{ID: "sha256:pack", Title: "Fixture.S01.1080p.WEB-DL-GRP"}
	b, err := db.ReserveOperatorTV(ctx, 91, 1, []int64{501, 502, 503}, "fixture:pack", pack, now)
	if err != nil {
		t.Fatal(err)
	}
	if ev, err := db.TVBatchEvidence(ctx, b); err != nil || ev.SubmissionState != "" || ev.Receipt != "" || len(ev.Files) != 0 {
		t.Fatalf("unsubmitted batch: %+v %v", ev, err)
	}
	x, err := db.claimTVSubmission(ctx, b, "fixture:pack", now, 10)
	if err != nil {
		t.Fatal(err)
	}
	out := x
	out.State, out.Receipt = Accepted, "receipt-pack"
	if err := db.finishTVSubmission(ctx, x, out); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ApplyTVReceiptManifest(ctx, b, "receipt-pack", television.Manifest{MountAvailable: true, Complete: true, Files: []television.FileEvidence{
		{StorageID: "s-b", AssetRef: "pack-b@1", SeriesID: 91, EpisodeIDs: []int64{503, 502}, Exact: true},
		{StorageID: "s-a", AssetRef: "pack-a@1", SeriesID: 91, EpisodeIDs: []int64{501}, Exact: true},
	}}); err != nil {
		t.Fatal(err)
	}
	if err := db.ConfirmTVImport(ctx, b, "pack-a@1", probeFixture{}, now); err != nil {
		t.Fatal(err)
	}
	ev, err := db.TVBatchEvidence(ctx, b)
	if err != nil {
		t.Fatal(err)
	}
	if ev.Batch != b || ev.Series != 91 || ev.Season != 1 || ev.SubmissionState != Accepted || ev.Receipt != "receipt-pack" || len(ev.Files) != 2 {
		t.Fatalf("evidence: %+v", ev)
	}
	a, p := ev.Files[0], ev.Files[1]
	if a.AssetRef != "pack-a@1" || a.StorageID != "s-a" || a.Lifecycle != "imported" || len(a.Episodes) != 1 || a.Episodes[0] != 1 ||
		p.AssetRef != "pack-b@1" || p.Lifecycle != "materialized" || len(p.Episodes) != 2 || p.Episodes[0] != 2 || p.Episodes[1] != 3 {
		t.Fatalf("files: %+v", ev.Files)
	}
	// A mapping outside the batch's season fails closed.
	if _, err := db.db.ExecContext(ctx, "INSERT INTO tv_file_episodes(asset_ref,episode_id) VALUES('pack-b@1',500)"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.TVBatchEvidence(ctx, b); !errors.Is(err, television.ErrInvalidManifest) {
		t.Fatalf("cross-season mapping accepted: %v", err)
	}
}
