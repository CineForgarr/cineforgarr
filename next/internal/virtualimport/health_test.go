package virtualimport

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func healthKinds(h PublicationHealth) map[string]string {
	out := map[string]string{}
	for _, f := range h.Findings {
		out[f.Asset] = f.Kind
		if f.Action == "" {
			out[f.Asset] = "missing action for " + f.Kind
		}
	}
	return out
}

func TestDetailedHealthReportsDelayedSourceWithoutChangingJournal(t *testing.T) {
	f := setup(t)
	pub, err := f.manager.Publish(t.Context(), "movie-7")
	if err != nil {
		t.Fatal(err)
	}
	before := journalCounts(t, f.manager)
	delayed := pub.SourcePath + ".not-materialized"
	if err := os.Rename(pub.SourcePath, delayed); err != nil {
		t.Fatal(err)
	}
	h, err := f.manager.DetailedHealth(t.Context())
	if err != nil || h.Systemic != "" || healthKinds(h)["movie-7@1"] != "source_not_visible" {
		t.Fatalf("delayed source: %+v %v", h, err)
	}
	if err := os.Rename(delayed, pub.SourcePath); err != nil {
		t.Fatal(err)
	}
	h, err = f.manager.DetailedHealth(t.Context())
	if err != nil || h.Healthy != 1 || before != journalCounts(t, f.manager) {
		t.Fatalf("recovered source: %+v %v", h, err)
	}
}

func journalCounts(t *testing.T, m *Manager) string {
	t.Helper()
	var p, n int
	var states string
	if err := m.db.QueryRow("SELECT count(*),group_concat(state) FROM (SELECT state FROM publications ORDER BY asset_id,generation)").Scan(&p, &states); err != nil {
		t.Fatal(err)
	}
	if err := m.db.QueryRow("SELECT count(*) FROM notifications").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%d/%d/%s", p, n, states)
}

func TestPublicationHealthClassifiesWithoutWriting(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	for e := 1; e <= 7; e++ {
		addEpisodeSource(t, f, fmt.Sprintf("ep%d", e), 1, fmt.Sprintf("file-%d", e), fmt.Sprintf("e%d.mkv", e), seasonDir,
			fmt.Sprintf("Fixture Series - S01E%02d", e))
		if _, err := f.manager.Publish(ctx, fmt.Sprintf("ep%d@1", e)); err != nil {
			t.Fatal(err)
		}
	}
	h, err := f.manager.Health(ctx)
	if err != nil || h.Systemic != "" || h.Published != 7 || h.Healthy != 7 || len(h.Findings) != 0 {
		t.Fatalf("healthy baseline: %+v %v", h, err)
	}

	season := filepath.Join(f.library, filepath.FromSlash(seasonDir))
	if err := os.Remove(filepath.Join(season, "Fixture Series - S01E02.mkv")); err != nil {
		t.Fatal(err)
	}
	altered := filepath.Join(season, "Fixture Series - S01E03.mkv")
	if err := os.Remove(altered); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(f.root, "elsewhere.mkv"), altered); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		"INSERT INTO notifications(asset_id,generation,state) VALUES('ep4',1,'uncertain')",
		"INSERT INTO notifications(asset_id,generation,state,file_id) VALUES('ep5',1,'confirmed','silo-5')",
		"UPDATE publications SET media_file_id='silo-other' WHERE asset_id='ep5'",
		"UPDATE publications SET state='directory_ready' WHERE asset_id='ep6'",
		"UPDATE publications SET state='requires_intervention' WHERE asset_id='ep7'",
		// A second live generation of ep1 at another path.
		`INSERT INTO publications(asset_id,generation,source_identity,source_path,library_path,state)
			SELECT asset_id,2,source_identity,source_path,library_path||'.g2','published' FROM publications WHERE asset_id='ep1'`,
	} {
		if _, err := f.manager.db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	tree := snapshotTree(t, f.library)
	journal := journalCounts(t, f.manager)

	h, err = f.manager.Health(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := healthKinds(h)
	want := map[string]string{
		"ep1@2": "link_missing", // the duplicate's path holds no link
		"ep2@1": "link_missing", "ep3@1": "link_altered", "ep4@1": "notification_unreconciled",
		"ep5@1": "media_file_mismatch", "ep6@1": "interrupted_import", "ep7@1": "publication_intervention",
		"ep1": "duplicate_live_generations",
	}
	if len(got) != len(want) {
		t.Fatalf("findings %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("%s: got %q want %q (all %v)", k, got[k], v, got)
		}
	}
	// ep1@1 has no notification and ep1@2 none either; ep2 and ep3 none.
	if h.Published != 6 || h.Healthy != 1 || h.Systemic != "" || h.Unconfirmed != 4 {
		t.Fatalf("counts: %+v", h)
	}
	for _, f := range h.Findings {
		if filepath.IsAbs(f.Path) {
			t.Fatalf("finding exposes an absolute path: %+v", f)
		}
	}

	// Mount outage: per-link symptoms are suppressed, journal symptoms stay.
	moved := f.root + "-offline"
	if err := os.Rename(f.root, moved); err != nil {
		t.Fatal(err)
	}
	h, err = f.manager.Health(ctx)
	if err := os.Rename(moved, f.root); err != nil {
		t.Fatal(err)
	}
	if err != nil || h.Systemic != "mount_unavailable" || h.Healthy != 0 {
		t.Fatalf("outage report: %+v %v", h, err)
	}
	for _, f := range h.Findings {
		if f.Kind == "link_missing" || f.Kind == "link_altered" {
			t.Fatalf("outage reported as a link symptom: %+v", f)
		}
	}
	if k := healthKinds(h); k["ep6@1"] != "interrupted_import" || k["ep4@1"] != "notification_unreconciled" {
		t.Fatalf("journal symptoms lost during outage: %v", k)
	}

	if after := snapshotTree(t, f.library); len(after) != len(tree) {
		t.Fatal("health report changed the library")
	} else {
		for k, v := range tree {
			if after[k] != v {
				t.Fatalf("health report changed %s", k)
			}
		}
	}
	if journalCounts(t, f.manager) != journal {
		t.Fatal("health report changed the journal")
	}
}
