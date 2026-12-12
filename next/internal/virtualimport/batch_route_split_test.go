package virtualimport

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/silo"
)

// The split-season fixtures model the shape of the held batch at full
// scale with synthetic data only: 39 single-episode files of one accepted
// receipt, E01–E17 imported and published in the legacy tree, E18 left
// ambiguous by the legacy journal, E19–E39 materialized and never published.

const splitEpisodes, splitImported = 39, 17

func episodeRange(from, to int) []int {
	var out []int
	for e := from; e <= to; e++ {
		out = append(out, e)
	}
	return out
}

// legacyE18Delivered publishes E18 in the legacy tree and delivers its
// media-server notification without a confirmation, while the acquisition
// ledger still says E18 was never imported.
func legacyE18Delivered(t *testing.T) func(context.Context, *Manager) {
	return func(ctx context.Context, legacy *Manager) {
		c, err := NewCoordinator(legacy, &silo.Fixture{Caps: silo.Capabilities{Autoscan: true}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := legacy.Publish(ctx, episodeRef(18)); err != nil {
			t.Fatal(err)
		}
		if err := c.Notify(ctx, episodeRef(18)); err != nil {
			t.Fatal(err)
		}
	}
}

func newSplitFixture(t *testing.T, legacyExtra func(context.Context, *Manager)) *routeFixture {
	t.Helper()
	f := newRouteFixtureN(t, splitEpisodes, splitImported, legacyExtra)
	f.server.UniqueIDs = true
	return f
}

func (f *routeFixture) approve(t *testing.T, episodes []int) RoutePlan {
	t.Helper()
	ctx := context.Background()
	plan, err := f.route.Plan(ctx, routeBatch, episodes)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.route.Record(ctx, routeBatch, episodes, plan.SHA256); err != nil {
		t.Fatal(err)
	}
	if err := f.route.Approve(ctx, routeBatch, plan.SHA256, "fixture-owner", time.Unix(1_800_000_000, 0)); err != nil {
		t.Fatal(err)
	}
	return plan
}

func (f *routeFixture) assertSplitComplete(t *testing.T, reports []RouteItemReport) {
	t.Helper()
	if len(reports) != 21 {
		t.Fatalf("want 21 route items, got %d", len(reports))
	}
	paths := map[string]bool{}
	for i, r := range reports {
		e := 19 + i
		want := filepath.Join(f.routeRoot, routeSeason, fmt.Sprintf("Fixture Series - S01E%02d.mkv", e))
		if r.AssetRef != episodeRef(e) || r.State != "notified" || r.LibraryPath != want || paths[r.LibraryPath] {
			t.Fatalf("item %d: %+v", i, r)
		}
		paths[r.LibraryPath] = true
	}
	if links := f.routeLinks(t); len(links) != 21 {
		t.Fatalf("route links: %d", len(links))
	}
	var claims, notes int
	if err := f.route.manager.db.QueryRow("SELECT (SELECT count(*) FROM publications),(SELECT count(*) FROM notifications)").Scan(&claims, &notes); err != nil {
		t.Fatal(err)
	}
	if claims != 21 || notes != 21 || f.server.NotifyCalls != 21 {
		t.Fatalf("claims %d notifications %d server notifies %d", claims, notes, f.server.NotifyCalls)
	}
	f.assertLegacyUntouched(t)
}

func TestBatchRouteSplitSeasonRoutesExactlyE19ThroughE39(t *testing.T) {
	f := newSplitFixture(t, legacyE18Delivered(t))
	ctx := context.Background()
	plan := f.approve(t, episodeRange(19, 39))
	if len(plan.Items) != 21 || len(plan.Held) != 18 || plan.MediaLibrary != "tv-library" {
		t.Fatalf("plan items %d held %d library %q", len(plan.Items), len(plan.Held), plan.MediaLibrary)
	}
	for i, h := range plan.Held {
		if h != episodeRef(i+1) {
			t.Fatalf("held %d: %s", i, h)
		}
	}
	reports, err := f.route.Execute(ctx, routeBatch)
	if err != nil {
		t.Fatal(err)
	}
	f.assertSplitComplete(t, reports)
	// Delivered but not yet confirmed: healthy, yet visible as unconfirmed.
	if h, err := f.route.Health(ctx); err != nil || h.Healthy != 21 || h.Unconfirmed != 21 {
		t.Fatalf("pre-reconcile health: %+v %v", h, err)
	}

	rec, err := f.route.Reconcile(ctx, routeBatch)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, r := range rec {
		if r.State != "confirmed" || r.FileID == "" || ids[r.FileID] {
			t.Fatalf("reconcile: %+v", r)
		}
		ids[r.FileID] = true
	}
	if len(ids) != 21 {
		t.Fatalf("confirmed %d", len(ids))
	}
	h, err := f.route.manager.Health(ctx)
	if err != nil || h.Published != 21 || h.Healthy != 21 || h.Unconfirmed != 0 || len(h.Findings) != 0 {
		t.Fatalf("route health: %+v %v", h, err)
	}
	// Confirmed items are never looked up or notified again.
	finds, notifies := f.server.FindCalls, f.server.NotifyCalls
	if _, err := f.route.Reconcile(ctx, routeBatch); err != nil {
		t.Fatal(err)
	}
	if _, err := f.route.Execute(ctx, routeBatch); err != nil {
		t.Fatal(err)
	}
	if f.server.FindCalls != finds || f.server.NotifyCalls != notifies {
		t.Fatal("confirmed items were contacted again")
	}
	f.assertLegacyUntouched(t)
}

// E18 is the boundary the legacy journal cannot settle: a legacy row exists
// whatever its state, so no selection containing E18 is ever routed, even
// though the acquisition ledger says it was never imported.
func TestBatchRouteRefusesAmbiguousE18(t *testing.T) {
	for _, tc := range []struct {
		name  string
		extra func(t *testing.T) func(context.Context, *Manager)
	}{
		{"delivered_not_confirmed", legacyE18Delivered},
		{"claim_only", func(t *testing.T) func(context.Context, *Manager) {
			return func(ctx context.Context, legacy *Manager) {
				if _, err := legacy.db.ExecContext(ctx, `INSERT INTO publications(asset_id,generation,source_identity,source_path,library_path,state)
					VALUES('s01e18',1,'fixture','fixture','fixture','claim')`); err != nil {
					t.Fatal(err)
				}
			}
		}},
		{"requires_intervention", func(t *testing.T) func(context.Context, *Manager) {
			return func(ctx context.Context, legacy *Manager) {
				if _, err := legacy.db.ExecContext(ctx, `INSERT INTO publications(asset_id,generation,source_identity,source_path,library_path,state)
					VALUES('s01e18',1,'fixture','fixture','fixture','requires_intervention')`); err != nil {
					t.Fatal(err)
				}
			}
		}},
		{"other_generation_only", func(t *testing.T) func(context.Context, *Manager) {
			return func(ctx context.Context, legacy *Manager) {
				if _, err := legacy.db.ExecContext(ctx, `INSERT INTO publications(asset_id,generation,source_identity,source_path,library_path,state)
					VALUES('s01e18',7,'fixture','fixture','fixture','retired')`); err != nil {
					t.Fatal(err)
				}
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSplitFixture(t, tc.extra(t))
			ctx := context.Background()
			for _, sel := range [][]int{{18}, episodeRange(18, 39), {18, 19}} {
				if _, err := f.route.Plan(ctx, routeBatch, sel); !errors.Is(err, ErrRouteProtected) {
					t.Fatalf("selection %v: %v", sel, err)
				}
				if err := f.route.Record(ctx, routeBatch, sel, "any"); !errors.Is(err, ErrRouteProtected) {
					t.Fatalf("record %v: %v", sel, err)
				}
			}
			if _, err := f.route.Plan(ctx, routeBatch, episodeRange(19, 39)); err != nil {
				t.Fatalf("E19–E39 must stay routable: %v", err)
			}
			if len(snapshotTree(t, f.routeRoot)) != 1 || f.server.NotifyCalls+f.server.FindCalls != 0 {
				t.Fatal("refused plans wrote something")
			}
			f.assertLegacyUntouched(t)
		})
	}
}

func TestBatchRouteIndependentReceiptVerifier(t *testing.T) {
	outage := errors.New("fixture storage ledger unavailable")
	for _, tc := range []struct {
		name   string
		change func(f *routeFixture)
		want   error
	}{
		{"selected_file_other_receipt", func(f *routeFixture) { f.receipts.set("file-s01e25", "fixture-receipt-other") }, ErrRouteReceipt},
		{"selected_file_unknown_to_storage", func(f *routeFixture) { f.receipts.set("file-s01e39", "") }, ErrRouteReceipt},
		{"held_file_other_receipt", func(f *routeFixture) { f.receipts.set("file-s01e02", "fixture-receipt-other") }, ErrRouteReceipt},
		{"both_ledgers_agree_on_wrong_receipt", func(f *routeFixture) {
			f.evidence.edit(func(ev *RouteEvidence) { ev.Manifest[30].Receipt = "fixture-receipt-other" })
			f.receipts.set("file-s01e31", "fixture-receipt-other")
		}, ErrRouteReceipt},
		{"ledger_outage_is_not_a_mismatch", func(f *routeFixture) { f.receipts.fail = outage }, outage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSplitFixture(t, legacyE18Delivered(t))
			tc.change(f)
			_, err := f.route.Plan(context.Background(), routeBatch, episodeRange(19, 39))
			if !errors.Is(err, tc.want) || (tc.want == outage && errors.Is(err, ErrRouteReceipt)) {
				t.Fatalf("got %v want %v", err, tc.want)
			}
		})
	}
	t.Run("storage_receipt_changes_after_approval", func(t *testing.T) {
		f := newSplitFixture(t, legacyE18Delivered(t))
		f.approve(t, episodeRange(19, 39))
		f.receipts.set("file-s01e30", "fixture-receipt-other")
		if _, err := f.route.Execute(context.Background(), routeBatch); !errors.Is(err, ErrRouteReceipt) {
			t.Fatalf("executed with a disagreeing storage ledger: %v", err)
		}
		if len(f.routeLinks(t)) != 0 || f.server.NotifyCalls != 0 {
			t.Fatal("published despite a receipt mismatch")
		}
		f.receipts.set("file-s01e30", routeReceipt)
		reports, err := f.route.Execute(context.Background(), routeBatch)
		if err != nil {
			t.Fatal(err)
		}
		f.assertSplitComplete(t, reports)
	})
}

func TestBatchRouteRejectsStaleDigests(t *testing.T) {
	ctx := context.Background()
	change := func(f *routeFixture) {
		// A held file's storage record changes: the selected items still
		// resolve, only the manifest digest differs.
		f.evidence.edit(func(ev *RouteEvidence) { ev.Manifest[1].StorageID = "file-s01e02-v2" })
		f.receipts.set("file-s01e02-v2", routeReceipt)
	}
	t.Run("at_record", func(t *testing.T) {
		f := newSplitFixture(t, legacyE18Delivered(t))
		plan, err := f.route.Plan(ctx, routeBatch, episodeRange(19, 39))
		if err != nil {
			t.Fatal(err)
		}
		change(f)
		if err := f.route.Record(ctx, routeBatch, episodeRange(19, 39), plan.SHA256); !errors.Is(err, ErrRouteEvidenceChanged) {
			t.Fatalf("recorded a stale digest: %v", err)
		}
	})
	t.Run("at_approval", func(t *testing.T) {
		f := newSplitFixture(t, legacyE18Delivered(t))
		plan, err := f.route.Plan(ctx, routeBatch, episodeRange(19, 39))
		if err != nil {
			t.Fatal(err)
		}
		if err := f.route.Record(ctx, routeBatch, episodeRange(19, 39), plan.SHA256); err != nil {
			t.Fatal(err)
		}
		change(f)
		if err := f.route.Approve(ctx, routeBatch, plan.SHA256, "fixture-owner", time.Now()); !errors.Is(err, ErrRouteEvidenceChanged) {
			t.Fatalf("approved a stale digest: %v", err)
		}
		var by string
		if err := f.route.manager.db.QueryRow("SELECT approved_by FROM batch_routes").Scan(&by); err != nil || by != "" {
			t.Fatalf("stale approval stored: %q %v", by, err)
		}
		if _, err := f.route.Execute(ctx, routeBatch); !errors.Is(err, ErrRouteNotApproved) {
			t.Fatalf("executed without approval: %v", err)
		}
		// The current plan has another digest, and a recorded route never
		// accepts a second plan for the batch.
		current, err := f.route.Plan(ctx, routeBatch, episodeRange(19, 39))
		if err != nil || current.SHA256 == plan.SHA256 {
			t.Fatalf("current plan: %v", err)
		}
		if err := f.route.Record(ctx, routeBatch, episodeRange(19, 39), current.SHA256); !errors.Is(err, ErrRouteConflict) {
			t.Fatalf("second plan recorded: %v", err)
		}
	})
	t.Run("at_execution_after_partial_publication", func(t *testing.T) {
		f := newSplitFixture(t, legacyE18Delivered(t))
		f.approve(t, episodeRange(19, 39))
		f.route.manager.afterLink = func() error { panic("simulated crash after link") }
		func() {
			defer func() { _ = recover() }()
			_, _ = f.route.Execute(ctx, routeBatch)
		}()
		f.route.manager.afterLink = nil
		f.open(t)
		change(f)
		if _, err := f.route.Execute(ctx, routeBatch); !errors.Is(err, ErrRouteEvidenceChanged) {
			t.Fatalf("resumed on stale evidence: %v", err)
		}
		if len(f.routeLinks(t)) != 1 || f.server.NotifyCalls != 0 {
			t.Fatal("stale evidence published more")
		}
		f.assertLegacyUntouched(t)
	})
}

func TestBatchRouteCrashRestartThroughReconciliation(t *testing.T) {
	ctx := context.Background()
	f := newSplitFixture(t, legacyE18Delivered(t))
	f.approve(t, episodeRange(19, 39))

	// Crash after the fifth link, restart.
	links := 0
	f.route.manager.afterLink = func() error {
		if links++; links == 5 {
			panic("simulated crash after link")
		}
		return nil
	}
	func() {
		defer func() { _ = recover() }()
		_, _ = f.route.Execute(ctx, routeBatch)
	}()
	f.route.manager.afterLink = nil
	if n := len(f.routeLinks(t)); n != 5 {
		t.Fatalf("links before restart: %d", n)
	}
	f.open(t)
	// Lose one media-server response, then restart again.
	f.server.LoseNextNotifyResponse = true
	if _, err := f.route.Execute(ctx, routeBatch); err == nil {
		t.Fatal("lost response reported as success")
	}
	f.open(t)
	// Reconcile before execution completes: unexecuted items stay so.
	rec, err := f.route.Reconcile(ctx, routeBatch)
	if err != nil {
		t.Fatal(err)
	}
	states := map[string]int{}
	for _, r := range rec {
		states[r.State]++
	}
	if states["unexecuted"] == 0 || states["confirmed"] == 0 || states["ambiguous"] != 0 {
		t.Fatalf("partial reconcile: %v", states)
	}
	reports, err := f.route.Execute(ctx, routeBatch)
	if err != nil {
		t.Fatal(err)
	}
	f.assertSplitComplete(t, reports)
	f.open(t)
	rec, err = f.route.Reconcile(ctx, routeBatch)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rec {
		if r.State != "confirmed" {
			t.Fatalf("after restart: %+v", r)
		}
	}
}

func TestBatchRouteReconcileFailsClosed(t *testing.T) {
	ctx := context.Background()
	setupRoute := func(t *testing.T) *routeFixture {
		f := newRouteFixture(t)
		f.server.UniqueIDs = true
		f.approved(t)
		if _, err := f.route.Execute(ctx, routeBatch); err != nil {
			t.Fatal(err)
		}
		return f
	}
	pathOf := func(f *routeFixture, e int) string {
		return filepath.Join(f.routeRoot, routeSeason, fmt.Sprintf("Fixture Series - S01E%02d.mkv", e))
	}
	confirmed := func(t *testing.T, f *routeFixture) int {
		var n int
		if err := f.route.manager.db.QueryRow("SELECT count(*) FROM notifications WHERE state='confirmed'").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	t.Run("not_approved", func(t *testing.T) {
		f := newRouteFixture(t)
		if _, err := f.route.Reconcile(ctx, routeBatch); !errors.Is(err, ErrRouteNotApproved) {
			t.Fatal(err)
		}
	})
	t.Run("catalog_unsupported", func(t *testing.T) {
		f := setupRoute(t)
		f.server.Caps.Catalog = false
		f.open(t) // capabilities are cached per coordinator
		if _, err := f.route.Reconcile(ctx, routeBatch); !errors.Is(err, ErrRouteCatalog) {
			t.Fatal(err)
		}
	})
	t.Run("outage_changes_nothing", func(t *testing.T) {
		f := setupRoute(t)
		f.open(t)
		f.server.Fail = errors.New("down")
		_, err := f.route.Reconcile(ctx, routeBatch)
		var fault *acquire.Fault
		if !errors.As(err, &fault) || fault.Class != acquire.Outage || confirmed(t, f) != 0 {
			t.Fatalf("outage: %v", err)
		}
	})
	t.Run("not_yet_indexed", func(t *testing.T) {
		f := setupRoute(t)
		f.server.Files = nil
		rec, err := f.route.Reconcile(ctx, routeBatch)
		if err != nil || rec[0].State != "pending" || confirmed(t, f) != 0 {
			t.Fatalf("%+v %v", rec, err)
		}
	})
	t.Run("legacy_equivalent_path_is_not_confirmation", func(t *testing.T) {
		f := setupRoute(t)
		// The server lists the file under the legacy library path only:
		// split-library drift, not evidence for the route path.
		f.server.Files = []silo.File{{ID: "legacy-view-4", Path: filepath.Join(f.legacy, routeSeason, "Fixture Series - S01E04.mkv")}}
		rec, err := f.route.Reconcile(ctx, routeBatch)
		if err != nil || rec[0].State != "pending" || confirmed(t, f) != 0 {
			t.Fatalf("%+v %v", rec, err)
		}
	})
	t.Run("near_miss_paths_are_not_confirmation", func(t *testing.T) {
		f := setupRoute(t)
		// A server whose path lookup is fuzzy (prefix, case or legacy
		// equivalent) must never confirm a route item.
		f.client = laxFind{f.server}
		f.open(t)
		f.server.Files = []silo.File{
			{ID: "near-1", Path: pathOf(f, 4) + ".part"},
			{ID: "near-2", Path: filepath.Join(f.legacy, routeSeason, "Fixture Series - S01E05.mkv")},
		}
		rec, err := f.route.Reconcile(ctx, routeBatch)
		if err != nil || confirmed(t, f) != 0 {
			t.Fatalf("%+v %v", rec, err)
		}
		for _, r := range rec {
			if r.State != "pending" {
				t.Fatalf("%+v", r)
			}
		}
	})
	t.Run("duplicate_rows_are_ambiguous", func(t *testing.T) {
		f := setupRoute(t)
		f.server.Files = append(f.server.Files, silo.File{ID: "fixture-dup", Path: pathOf(f, 5)})
		rec, err := f.route.Reconcile(ctx, routeBatch)
		if err != nil || rec[0].State != "confirmed" || rec[1].State != "ambiguous" || rec[1].FileID != "" || rec[2].State != "confirmed" {
			t.Fatalf("%+v %v", rec, err)
		}
		// Resolving the duplicate on the server lets a later run confirm.
		f.server.Files = f.server.Files[:len(f.server.Files)-1]
		rec, err = f.route.Reconcile(ctx, routeBatch)
		if err != nil || rec[1].State != "confirmed" {
			t.Fatalf("after cleanup: %+v %v", rec, err)
		}
	})
	t.Run("file_id_owned_by_another_publication", func(t *testing.T) {
		f := setupRoute(t)
		if _, err := f.route.Reconcile(ctx, routeBatch); err != nil {
			t.Fatal(err)
		}
		if _, err := f.route.manager.db.Exec("UPDATE notifications SET state='delivered',file_id='' WHERE asset_id='s01e05'"); err != nil {
			t.Fatal(err)
		}
		if _, err := f.route.manager.db.Exec("UPDATE publications SET media_file_id='' WHERE asset_id='s01e05'"); err != nil {
			t.Fatal(err)
		}
		var e4 string
		if err := f.route.manager.db.QueryRow("SELECT media_file_id FROM publications WHERE asset_id='s01e04'").Scan(&e4); err != nil {
			t.Fatal(err)
		}
		f.server.Files = []silo.File{{ID: e4, Path: pathOf(f, 4)}, {ID: e4, Path: pathOf(f, 5)}}
		rec, err := f.route.Reconcile(ctx, routeBatch)
		if err != nil || rec[0].State != "confirmed" || rec[1].State != "ambiguous" {
			t.Fatalf("%+v %v", rec, err)
		}
	})
}

// laxFind is a media server whose lookup ignores the requested path.
type laxFind struct{ *silo.Fixture }

func (l laxFind) Find(_ context.Context, _ string) ([]silo.File, error) {
	l.FindCalls++
	return append([]silo.File(nil), l.Files...), nil
}

// E18's legacy evidence is reported read-only and marked pending; a
// confirmed publication is not, and the legacy journal stays byte-identical.
func TestLegacyEvidenceMarksAmbiguousAssetsPending(t *testing.T) {
	ctx := context.Background()
	f := newSplitFixture(t, func(ctx context.Context, legacy *Manager) {
		legacyE18Delivered(t)(ctx, legacy)
		c, err := NewCoordinator(legacy, &silo.Fixture{Caps: silo.Capabilities{Autoscan: true, Catalog: true}, UniqueIDs: true})
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Notify(ctx, episodeRef(17)); err != nil {
			t.Fatal(err)
		}
		if ev, err := c.Observe(ctx, episodeRef(17), acquire.Catalog); err != nil || ev.Kind != acquire.Catalog {
			t.Fatalf("confirm E17: %+v %v", ev, err)
		}
		if _, err := legacy.db.ExecContext(ctx, `INSERT INTO publications(asset_id,generation,source_identity,source_path,library_path,state)
			VALUES('s01e25',3,'fixture','fixture','fixture-retired','retired')`); err != nil {
			t.Fatal(err)
		}
	})
	for _, tc := range []struct {
		asset        string
		generations  int
		notification string
		confirmed    bool
		pending      bool
	}{
		{"s01e18", 1, "delivered", false, true},
		{"s01e17", 1, "confirmed", true, false},
		{"s01e01", 1, "", false, true},  // published, never notified
		{"s01e25", 1, "", false, false}, // only a retired generation
		{"s01e30", 0, "", false, false}, // never in the legacy journal
	} {
		ev, err := f.legacyReader.Describe(ctx, tc.asset)
		if err != nil || len(ev.Generations) != tc.generations || ev.Pending != tc.pending {
			t.Fatalf("%s: %+v %v", tc.asset, ev, err)
		}
		if tc.generations == 1 && (ev.Generations[0].Notification != tc.notification || ev.Generations[0].Confirmed != tc.confirmed) {
			t.Fatalf("%s: %+v", tc.asset, ev.Generations[0])
		}
	}
	f.assertLegacyUntouched(t)
}

func TestBatchRouteReconcileRefusesConflictingIdentities(t *testing.T) {
	ctx := context.Background()
	setup := func(t *testing.T) *routeFixture {
		f := newRouteFixture(t)
		f.approved(t)
		if _, err := f.route.Execute(ctx, routeBatch); err != nil {
			t.Fatal(err)
		}
		return f
	}
	pathOf := func(f *routeFixture, e int) string {
		return filepath.Join(f.routeRoot, routeSeason, fmt.Sprintf("Fixture Series - S01E%02d.mkv", e))
	}
	t.Run("one_file_id_at_two_route_paths", func(t *testing.T) {
		f := setup(t)
		f.server.Files = []silo.File{{ID: "shared", Path: pathOf(f, 4)}, {ID: "shared", Path: pathOf(f, 5)}, {ID: "own-6", Path: pathOf(f, 6)}}
		rec, err := f.route.Reconcile(ctx, routeBatch)
		if err != nil || rec[0].State != "confirmed" || rec[1].State != "ambiguous" || rec[2].State != "confirmed" {
			t.Fatalf("%+v %v", rec, err)
		}
	})
	t.Run("row_names_another_asset", func(t *testing.T) {
		f := setup(t)
		f.server.Files = []silo.File{
			{ID: "a4", Path: pathOf(f, 4), Asset: episodeRef(4)},
			{ID: "a5", Path: pathOf(f, 5), Asset: "s01e18@1"}, // the legacy E18 identity
			{ID: "a6", Path: pathOf(f, 6), Asset: "s01e06@2"}, // another generation
		}
		rec, err := f.route.Reconcile(ctx, routeBatch)
		if err != nil || rec[0].State != "confirmed" || rec[1].State != "ambiguous" || rec[2].State != "ambiguous" {
			t.Fatalf("%+v %v", rec, err)
		}
		var confirmed int
		if err := f.route.manager.db.QueryRow("SELECT count(*) FROM publications WHERE media_file_id<>''").Scan(&confirmed); err != nil || confirmed != 1 {
			t.Fatalf("adopted conflicting identities: %d %v", confirmed, err)
		}
	})
}
