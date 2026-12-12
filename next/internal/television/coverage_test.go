package television

import (
	"slices"
	"testing"
	"time"
)

func TestMaterializedCoverageIsNotAnAdvertisedPack(t *testing.T) {
	want := []int64{1, 2, 3}
	files := []FileEvidence{{StorageID: "file-1", AssetRef: "asset-1@1", SeriesID: 7, EpisodeIDs: []int64{1, 2}, Exact: true}}
	partial, err := PlanCoverage(7, want, Manifest{MountAvailable: true, Complete: true, Files: files})
	if err != nil || partial.Complete || partial.Deferred || !slices.Equal(partial.Confirmed, []int64{1, 2}) ||
		!slices.Equal(partial.Missing, []int64{3}) {
		t.Fatalf("incomplete pack: %+v %v", partial, err)
	}
	truncated, err := PlanCoverage(7, want, Manifest{MountAvailable: true, Complete: false, Files: files})
	if err != nil || !truncated.Deferred || len(truncated.Missing) != 0 {
		t.Fatalf("truncated manifest inferred missing episodes: %+v %v", truncated, err)
	}
	files = append(files, FileEvidence{StorageID: "file-2", AssetRef: "asset-2@1", SeriesID: 7, EpisodeIDs: []int64{3}, Exact: true})
	complete, err := PlanCoverage(7, want, Manifest{MountAvailable: true, Complete: true, Files: files})
	if err != nil || !complete.Complete || len(complete.Missing) != 0 || len(complete.Files) != 2 {
		t.Fatalf("complete pack: %+v %v", complete, err)
	}
	files[1].EpisodeIDs = []int64{2, 3}
	duplicate, err := PlanCoverage(7, want, Manifest{MountAvailable: true, Complete: true, Files: files})
	if err != nil || !duplicate.Deferred || len(duplicate.Confirmed) != 0 || len(duplicate.Missing) != 0 || len(duplicate.Rejected) != 2 {
		t.Fatalf("duplicate coverage accepted: %+v %v", duplicate, err)
	}
	outage, err := PlanCoverage(7, want, Manifest{Complete: true, Files: files})
	if err != nil || !outage.Deferred || len(outage.Missing) != 0 || len(outage.Confirmed) != 0 {
		t.Fatalf("unavailable mount inferred coverage: %+v %v", outage, err)
	}
}

func TestEpisodeMonitoringRefusesFutureSpecialAndUnavailableEpisodes(t *testing.T) {
	now := time.Date(2026, 12, 7, 1, 0, 0, 0, time.UTC)
	ep := Episode{ID: 11, Number: Number{Season: 1, Episode: 1}, AirDate: "2026-12-06"}
	m := Monitoring{Mode: All}
	if d := m.Decide(ep, Absent, now); !d.Monitored || !d.Eligible {
		t.Fatalf("aired missing episode: %+v", d)
	}
	if d := m.Decide(ep, Unavailable, now); d.Eligible || d.Reason != "storage_unavailable" {
		t.Fatalf("mount outage: %+v", d)
	}
	if d := m.Decide(ep, Available, now); d.Eligible || d.Reason != "already_available" {
		t.Fatalf("already available: %+v", d)
	}
	ep.AirDate = "2026-12-09"
	if d := m.Decide(ep, Absent, now); d.Eligible || d.Reason != "unaired" {
		t.Fatalf("unaired: %+v", d)
	}
	ep.Season = 0
	if d := m.Decide(ep, Absent, now); d.Monitored || d.Reason != "specials_excluded" {
		t.Fatalf("special: %+v", d)
	}
}
