package acquire

import (
	"errors"
	"testing"

	"github.com/cineforgarr/cineforgarr/next/internal/television"
)

// The operator waits out a paused or over-budget television submission
// without spending attempts, so those two deferrals must be distinguishable
// from an ineligible or already reserved batch, which must keep counting.
func TestTVSubmissionDeferralsAreDistinguishable(t *testing.T) {
	r := setup(t, 1)
	f := tvFixture()
	if err := r.db.RefreshSeries(bg, f, f.TMDBID, r.now); err != nil {
		t.Fatal(err)
	}
	if err := r.db.SetSeriesMonitoring(bg, f.TMDBID, television.Monitoring{Mode: television.Episodes, EpisodeIDs: []int64{501}}); err != nil {
		t.Fatal(err)
	}
	if err := r.db.ObserveEpisodeAvailability(bg, 501, television.Absent, r.now); err != nil {
		t.Fatal(err)
	}
	batch, err := r.db.ReserveTVBatch(bg, f.TMDBID, 1, []int64{501}, r.now)
	if err != nil {
		t.Fatal(err)
	}
	// A movie uses the only daily reservation.
	job := r.add("tmdb:19")
	r.step(3)
	r.check(job.ID, Accepted, "")

	if err := r.s.SubmitTV(bg, batch, "fixture:episode"); !errors.Is(err, ErrTVSubmissionBudget) || !errors.Is(err, ErrTVSubmissionDeferred) {
		t.Fatalf("over budget: %v", err)
	}
	if err := r.db.Pause(bg, true); err != nil {
		t.Fatal(err)
	}
	if err := r.s.SubmitTV(bg, batch, "fixture:episode"); !errors.Is(err, ErrTVSubmissionPaused) || !errors.Is(err, ErrTVSubmissionDeferred) {
		t.Fatalf("paused: %v", err)
	}
	if err := r.db.Pause(bg, false); err != nil {
		t.Fatal(err)
	}
	r.now = r.now.AddDate(0, 0, 1)
	if err := r.s.SubmitTV(bg, batch, "fixture:episode"); err != nil {
		t.Fatalf("next day: %v", err)
	}
	err = r.s.SubmitTV(bg, batch, "fixture:episode")
	if !errors.Is(err, ErrTVSubmissionDeferred) || errors.Is(err, ErrTVSubmissionPaused) || errors.Is(err, ErrTVSubmissionBudget) {
		t.Fatalf("already reserved must not look like a wait: %v", err)
	}
	if r.b.submits != 2 {
		t.Fatalf("submits=%d", r.b.submits)
	}
}
