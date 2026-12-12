package acquire

import (
	"testing"

	"github.com/cineforgarr/cineforgarr/next/internal/release"
)

// manualMovie walks an interactively selected movie through import.
func manualMovie(t *testing.T, r *rig, id int64, advertised string) Intent {
	t.Helper()
	p := release.Profile{Key: "fixture", Label: "Fixture", Selection: release.Preferences{QualityFallback: []string{"720p"}}}
	if err := r.db.SaveProfile(bg, p); err != nil {
		t.Fatal(err)
	}
	if err := r.db.RefreshMovie(bg, metadataFixture{TMDBID: id, Title: "Fixture", ReleaseDate: "2010-09-30"}, id, r.now); err != nil {
		t.Fatal(err)
	}
	if _, err := r.db.AddMovie(bg, id, p.Key, "root", false); err != nil {
		t.Fatal(err)
	}
	j, created, err := r.db.RequestManualMovieRelease(bg, id, "fixture:chosen", advertised, r.now)
	if err != nil || !created {
		t.Fatalf("manual request: %+v %v", j, err)
	}
	for range 12 {
		if got, _ := r.db.Get(bg, j.ID); got.State == Indexed {
			return got
		}
		r.step(1)
	}
	got, _ := r.db.Get(bg, j.ID)
	t.Fatalf("job did not reach indexed: %+v", got)
	return Intent{}
}

// The acquisition ledger must list interactively selected movie jobs; it
// previously joined only rerequest/upgrade generations and showed nothing.
func TestAcquisitionLedgerListsManualAndLegacyMovieJobs(t *testing.T) {
	r := setup(t, 3)
	j := manualMovie(t, r, 45745, "720p")
	rows, err := r.db.OperatorAcquisitions(bg)
	if err != nil || len(rows) != 1 || rows[0].ID != j.ID || rows[0].Media != "movie" || rows[0].Subject != 45745 || rows[0].State != string(Indexed) {
		t.Fatalf("ledger %+v %v", rows, err)
	}
	// A job recorded before initial generations existed has no row; it must
	// still be listed with its subject parsed from the job key.
	if _, err := r.db.db.ExecContext(bg, "DELETE FROM movie_generations WHERE job=?", j.ID); err != nil {
		t.Fatal(err)
	}
	rows, err = r.db.OperatorAcquisitions(bg)
	if err != nil || len(rows) != 1 || rows[0].Subject != 45745 {
		t.Fatalf("legacy ledger %+v %v", rows, err)
	}
}

// Imported media must show the advertised quality of the selected release
// instead of unknown, and legacy imports are backfilled from the exact
// recorded release title without overwriting existing evidence.
func TestImportedMovieQualityUsesSelectedReleaseEvidence(t *testing.T) {
	r := setup(t, 3)
	manualMovie(t, r, 45745, "720p")
	quality := func() (string, string) {
		all, err := r.db.MovieSummaries(bg, r.now)
		if err != nil || len(all) != 1 {
			t.Fatalf("summaries %+v %v", all, err)
		}
		return all[0].Quality, all[0].QualityProof
	}
	if q, proof := quality(); q != "720p" || proof != "advertised" {
		t.Fatalf("quality %q/%q", q, proof)
	}

	if _, err := r.db.db.ExecContext(bg, "UPDATE movie_assets SET advertised_resolution=''"); err != nil {
		t.Fatal(err)
	}
	if q, _ := quality(); q != "" {
		t.Fatalf("precondition: legacy asset shows %q", q)
	}
	titles := map[string]string{"fixture:chosen": "Sintel.2010.720p.BluRay-LAMA"}
	lookup := func(ref string) (string, bool) { s, ok := titles[ref]; return s, ok }
	if n, err := r.db.BackfillMovieAdvertisedQuality(bg, lookup); err != nil || n != 1 {
		t.Fatalf("backfill %d %v", n, err)
	}
	if q, proof := quality(); q != "720p" || proof != "advertised" {
		t.Fatalf("backfilled quality %q/%q", q, proof)
	}
	titles["fixture:chosen"] = "Sintel.2010.1080p.BluRay-OTHER"
	if n, err := r.db.BackfillMovieAdvertisedQuality(bg, lookup); err != nil || n != 0 {
		t.Fatalf("backfill overwrote evidence: %d %v", n, err)
	}
	if err := r.db.RecordMovieVerifiedQuality(bg, "asset-001", "1080p"); err != nil {
		t.Fatal(err)
	}
	if q, proof := quality(); q != "1080p" || proof != "verified" {
		t.Fatalf("verified evidence must win: %q/%q", q, proof)
	}
}
