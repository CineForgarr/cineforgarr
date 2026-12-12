package acquire

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/movies"
	"github.com/cineforgarr/cineforgarr/next/internal/release"
)

// A TV batch whose submission outcome is unknown, that needs intervention,
// or that the operator parked is acquisition state the owner must review.
// Before this check the Doctor reported such movies but never such series.
func TestDoctorReportsTVBatchesNeedingReview(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	old := at.Add(-2 * time.Hour).UnixMilli()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "doctor.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := s.db.ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	exec(`INSERT INTO tv_series(tmdb_id,title,status,refreshed_at) VALUES
		(1,'Uncertain show','continuing',0),(2,'Intervention show','continuing',0),(3,'Parked show','continuing',0),
		(4,'Accepted show','continuing',0),(5,'Closed show','continuing',0)`)
	for id := 1; id <= 5; id++ {
		exec(`INSERT INTO tv_seasons(series,season) VALUES (?,1),(?,2)`, id, id)
	}
	exec(`INSERT INTO tv_batches(id,series,season,created_at) VALUES
		(10,1,1,?1),(11,1,2,?1),(20,2,1,?1),(30,3,1,?1),(40,4,1,?1),(50,5,1,?1)`, old)
	exec(`UPDATE tv_batches SET closed='failed_release' WHERE id=50`)
	exec(`INSERT INTO tv_submissions(batch,submission_key,day,release,state,receipt,due) VALUES
		(10,'k10','2026-06-01','r10','submission_uncertain',NULL,0),
		(11,'k11','2026-06-01','r11','submission_uncertain',NULL,0),
		(20,'k20','2026-06-01','r20','requires_intervention',NULL,0),
		(30,'k30','2026-06-01','r30','accepted','fixture-receipt-30',0),
		(40,'k40','2026-06-01','r40','accepted','fixture-receipt-40',0),
		(50,'k50','2026-06-01','r50','requires_intervention',NULL,0)`)
	exec(`INSERT INTO operator_tv_work(batch,release_ref,state,due) VALUES (30,'r30','intervention',0),(40,'r40','indexed',0)`)
	exec(`UPDATE tv_submissions SET failure='provider_outage' WHERE batch=10`)
	exec(`UPDATE tv_submissions SET failure='no_correlated_receipt' WHERE batch=11`)
	exec(`UPDATE operator_tv_work SET failure='import:provider_outage' WHERE batch=30`)
	// A movie whose search budget ran out is review, but for a different
	// reason than a credential or contract failure.
	if err := s.SaveProfile(ctx, release.Profile{Key: "hd", Label: "HD", Selection: release.Preferences{QualityFallback: []string{"1080p"}}}); err != nil {
		t.Fatal(err)
	}
	for _, m := range []movies.Metadata{{TMDBID: 81, Title: "Not out yet"}, {TMDBID: 82, Title: "Bad credential"}} {
		if err := s.StageMigratedMovie(ctx, m, "hd", "films", at); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO jobs(id,movie,state,failure,due) VALUES (81,'tmdb:81','requires_intervention','no_eligible_release',0),
		(82,'tmdb:82','requires_intervention','authentication',0)`)
	exec(`INSERT INTO movie_generations(job,tmdb_id,generation,purpose,created_at) VALUES (81,81,1,'initial',?1),(82,82,1,'initial',?1)`, old)
	reasons := map[string]string{
		"series/1": "submission_uncertain:no_correlated_receipt", // newest of the two batches
		"series/2": "requires_intervention",
		"series/3": "operator_intervention:import:provider_outage",
		"movie/81": "requires_intervention:no_eligible_release",
		"movie/82": "requires_intervention:authentication",
	}

	want := map[int64]int{1: 2, 2: 1, 3: 1}
	check := func(label string) {
		t.Helper()
		rep, err := s.DiagnoseLibrary(ctx, at)
		if err != nil {
			t.Fatal(err)
		}
		got := map[int64]int{}
		for _, f := range rep.Findings {
			key := fmt.Sprintf("%s/%d", f.Media, f.Subject)
			if f.Code == "acquisition_needs_review" {
				if f.Reason != reasons[key] {
					t.Fatalf("%s: %s reason %q want %q", label, key, f.Reason, reasons[key])
				}
				if f.Media == "series" {
					got[f.Subject] = f.Affected
				}
			} else if f.Reason != "" {
				t.Fatalf("%s: reason on %+v", label, f)
			}
		}
		if len(got) != len(want) {
			t.Fatalf("%s: %v", label, got)
		}
		for k, v := range want {
			if got[k] != v {
				t.Fatalf("%s: series %d got %d want %d (%v)", label, k, got[k], v, got)
			}
		}
	}
	check("baseline")
	// An open storage incident does not hide acquisition review.
	exec(`INSERT INTO storage_incidents(opened_at,reason,affected) VALUES (?,'mount_unavailable',10)`, old)
	check("during incident")
}
