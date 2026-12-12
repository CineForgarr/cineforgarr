package acquire

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/movies"
	"github.com/cineforgarr/cineforgarr/next/internal/release"
)

func TestDoctorCorrelatesSystemicIncidentsAndNeverWrites(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	old := at.Add(-2 * time.Hour).UnixMilli()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "doctor.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.SaveProfile(ctx, release.Profile{Key: "hd", Label: "HD", Selection: release.Preferences{QualityFallback: []string{"1080p"}}}); err != nil {
		t.Fatal(err)
	}
	for _, title := range []movies.Metadata{
		{TMDBID: 1, Title: "Previously missing"},
		{TMDBID: 2, Title: "Indexed status unknown"},
		{TMDBID: 3, Title: "Pending import"},
		{TMDBID: 4, Title: "Repeated failures"},
	} {
		if err := s.StageMigratedMovie(ctx, title, "hd", "films", at); err != nil {
			t.Fatal(err)
		}
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := s.db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO jobs(id,movie,state,due) VALUES (10,'tmdb:3','backend_ready',0),
		(11,'tmdb:4','failed',0),(12,'tmdb:4~2','failed',0)`)
	exec(`INSERT INTO movie_generations(job,tmdb_id,generation,purpose,created_at) VALUES
		(10,3,1,'initial',?1),(11,4,1,'initial',?1),(12,4,2,'rerequest',?1)`, old)
	exec(`INSERT INTO movie_assets(asset_reference,tmdb_id,job,materialized_at,imported_at,lifecycle,availability,availability_at) VALUES
		('fixture-missing',1,NULL,?1,?1,'missing','missing',?1),
		('fixture-published',2,NULL,?1,?1,'imported','available',?1),
		('fixture-materialized',3,10,?1,NULL,'materialized','unobserved',0)`, old)
	exec(`INSERT INTO movie_active(tmdb_id,asset_reference,activated_at) VALUES
		(1,'fixture-missing',?1),(2,'fixture-published',?1)`, old)
	exec(`INSERT INTO tv_series(tmdb_id,title,status,refreshed_at) VALUES (7,'Fixture show','continuing',0)`)
	exec(`INSERT INTO tv_seasons(series,season) VALUES (7,1)`)
	exec(`INSERT INTO tv_episodes(episode_id,series,season,episode,title,air_date) VALUES
		(71,7,1,1,'One','2020-01-01'),(72,7,1,2,'Two','2020-01-02'),(73,7,1,3,'Never imported','2020-01-03')`)
	exec(`INSERT INTO tv_availability(episode_id,state,observed_at) VALUES
		(71,'verified_absent',?1),(72,'verified_absent',?1),(73,'verified_absent',?1)`, old)
	exec(`INSERT INTO tv_batches(id,series,season,created_at) VALUES (7,7,1,?1)`, old)
	exec(`INSERT INTO tv_files(asset_ref,storage_id,batch,imported_at,lifecycle) VALUES ('shared','fixture',7,?1,'missing')`, old)
	exec(`INSERT INTO tv_file_episodes(asset_ref,episode_id) VALUES ('shared',71),('shared',72)`)

	totalChanges := func() int {
		t.Helper()
		var n int
		if err := s.db.QueryRowContext(ctx, "SELECT total_changes()").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	diagnose := func() DoctorReport {
		t.Helper()
		before := totalChanges()
		out, err := s.DiagnoseLibrary(ctx, at)
		if err != nil || totalChanges() != before {
			t.Fatalf("diagnosis failed or wrote to the store: %+v %v", out, err)
		}
		return out
	}
	codes := func(rep DoctorReport) []string {
		items := []string{}
		for _, row := range rep.Findings {
			items = append(items, row.Code)
		}
		return items
	}
	individual := diagnose()
	if want := []string{"asset_missing", "previously_imported_episodes_absent", "incomplete_import", "indexing_unconfirmed", "repeated_acquisition_failure"}; !reflect.DeepEqual(codes(individual), want) {
		t.Fatalf("individual diagnostic coverage: %+v", individual)
	}
	if got := individual.Findings[1]; got.Affected != 2 || got.Subject != 7 {
		t.Fatalf("should group previous TV imports and omit the episode never held: %+v", got)
	}
	exec(`INSERT INTO storage_incidents(opened_at,reason,affected) VALUES (?,'mount_unavailable',4500)`, old)
	systemic := diagnose()
	if !reflect.DeepEqual(codes(systemic), []string{"storage_incident", "repeated_acquisition_failure"}) || systemic.Findings[0].Affected != 4500 {
		t.Fatalf("outage produced misleading per-asset findings: %+v", systemic)
	}
	exec(`UPDATE storage_incidents SET closed_at=? WHERE closed_at IS NULL`, at.UnixMilli())
	if got := diagnose(); !reflect.DeepEqual(got, individual) {
		t.Fatalf("closing an incident did not restore individual evidence: %+v", got)
	}
}
