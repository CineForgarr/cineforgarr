package virtualimport

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/silo"
)

// All fixtures are synthetic: temporary roots, placeholder media bytes, a
// fake receipt and an in-memory Silo-shaped server. Nothing here can submit
// an acquisition: the batch route has no submitter dependency at all.

const (
	routeBatch   = 3
	routeReceipt = "fixture-receipt-batch-3"
	routeSeason  = "Fixture Series (2024)/Season 01"
)

type evidenceFixture struct {
	mu    sync.Mutex
	ev    RouteEvidence
	calls int
}

func (e *evidenceFixture) RouteEvidence(_ context.Context, batch int64) (RouteEvidence, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls++
	if batch != e.ev.Batch {
		return RouteEvidence{}, errors.New("unknown batch")
	}
	out := e.ev
	out.Manifest = nil
	for _, m := range e.ev.Manifest {
		m.Episodes = append([]int(nil), m.Episodes...)
		out.Manifest = append(out.Manifest, m)
	}
	return out, nil
}

func (e *evidenceFixture) edit(fn func(*RouteEvidence)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	fn(&e.ev)
}

// receiptFixture stands in for the storage adapter's own ledger: an
// independent record of which receipt materialized each storage file.
type receiptFixture struct {
	mu       sync.Mutex
	receipts map[string]string
	fail     error
}

func (r *receiptFixture) FileReceipt(_ context.Context, storageID string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fail != nil {
		return "", r.fail
	}
	return r.receipts[storageID], nil
}

func (r *receiptFixture) set(storageID, receipt string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.receipts[storageID] = receipt
}

type libraryMapFixture map[string]string

func (m libraryMapFixture) LibraryID(local string) (string, bool) {
	for root, id := range m {
		if contained(root, local) && local != root {
			return id, true
		}
	}
	return "", false
}

type routeFixture struct {
	source, legacy, routeRoot, data string
	resolver                        *fixtureResolver
	evidence                        *evidenceFixture
	receipts                        *receiptFixture
	server                          *silo.Fixture
	client                          silo.Client // overrides server when set
	libs                            libraryMapFixture
	legacyReader                    *LegacyJournalReader
	legacySnapshot                  map[string]string
	legacyJournal                   []byte
	route                           *BatchRoute
}

func episodeRef(e int) string { return fmt.Sprintf("s01e%02d@1", e) }

// newRouteFixture models batch 3 at small scale: six episodes of one
// accepted receipt, E01–E03 imported and published in the legacy tree,
// E04–E06 materialized but never published.
func newRouteFixture(t *testing.T) *routeFixture { return newRouteFixtureN(t, 6, 3, nil) }

// newRouteFixtureN builds n single-episode files of one receipt; E01 to
// E<imported> are imported and published in the legacy tree. legacyExtra
// may add further legacy journal rows before the journal is stopped.
func newRouteFixtureN(t *testing.T, n, imported int, legacyExtra func(ctx context.Context, legacy *Manager)) *routeFixture {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &routeFixture{source: filepath.Join(base, "virtual"), legacy: filepath.Join(base, "library"),
		routeRoot: filepath.Join(base, "route-batch-3"), data: filepath.Join(base, "state"),
		resolver: &fixtureResolver{sources: map[string]Source{}, errors: map[string]error{}},
		receipts: &receiptFixture{receipts: map[string]string{}},
		server:   &silo.Fixture{Caps: silo.Capabilities{Autoscan: true, Catalog: true}}}
	for _, p := range []string{f.source, f.legacy, f.routeRoot, f.data} {
		if err := os.Mkdir(p, 0700); err != nil {
			t.Fatal(err)
		}
	}
	f.libs = libraryMapFixture{f.legacy: "tv-library", f.routeRoot: "tv-library"}
	ev := RouteEvidence{Batch: routeBatch, Series: 6560, Season: 1, SubmissionState: "accepted", Receipt: routeReceipt}
	for e := 1; e <= n; e++ {
		id := fmt.Sprintf("s01e%02d", e)
		f.receipts.receipts["file-"+id] = routeReceipt
		path := filepath.Join(f.source, id+".mkv")
		if err := os.WriteFile(path, []byte("synthetic-"+id), 0600); err != nil {
			t.Fatal(err)
		}
		f.resolver.sources[id] = Source{AssetID: id, Generation: 1, StorageFileID: "file-" + id, MountID: "fixture-mount", Path: path,
			Name: &PublicationName{Folder: routeSeason, Stem: fmt.Sprintf("Fixture Series - S01E%02d", e)}}
		ev.Manifest = append(ev.Manifest, RouteManifestEntry{AssetRef: episodeRef(e), StorageID: "file-" + id,
			Receipt: routeReceipt, Episodes: []int{e}, Imported: e <= imported})
	}
	f.evidence = &evidenceFixture{ev: ev}

	ctx := context.Background()
	legacyJournal := filepath.Join(f.data, "legacy.sqlite")
	legacy, err := Open(ctx, legacyJournal, f.legacy, []string{f.source}, f.resolver)
	if err != nil {
		t.Fatal(err)
	}
	for e := 1; e <= imported; e++ {
		if _, err := legacy.Publish(ctx, episodeRef(e)); err != nil {
			t.Fatal(err)
		}
	}
	if legacyExtra != nil {
		legacyExtra(ctx, legacy)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}
	f.legacySnapshot = snapshotTree(t, f.legacy)
	if f.legacyJournal, err = os.ReadFile(legacyJournal); err != nil {
		t.Fatal(err)
	}
	if f.legacyReader, err = OpenLegacyJournalReader(legacyJournal, f.legacy); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.legacyReader.Close)
	f.open(t)
	return f
}

func (f *routeFixture) open(t *testing.T) {
	t.Helper()
	if f.route != nil {
		if err := f.route.Close(); err != nil {
			t.Fatal(err)
		}
	}
	var client silo.Client = f.server
	if f.client != nil {
		client = f.client
	}
	r, err := OpenBatchRoute(context.Background(), RouteConfig{JournalPath: filepath.Join(f.data, "route.sqlite"),
		RouteRoot: f.routeRoot, LegacyRoot: f.legacy, SourceRoots: []string{f.source}, Resolver: f.resolver,
		Evidence: f.evidence, Legacy: f.legacyReader, Receipts: f.receipts, Libraries: f.libs, Server: client})
	if err != nil {
		t.Fatal(err)
	}
	f.route = r
	t.Cleanup(func() { _ = r.Close() })
}

func (f *routeFixture) approved(t *testing.T) RoutePlan {
	t.Helper()
	ctx := context.Background()
	plan, err := f.route.Plan(ctx, routeBatch, []int{4, 5, 6})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.route.Record(ctx, routeBatch, []int{4, 5, 6}, plan.SHA256); err != nil {
		t.Fatal(err)
	}
	if err := f.route.Approve(ctx, routeBatch, plan.SHA256, "owner", time.Now()); err != nil {
		t.Fatal(err)
	}
	return plan
}

// snapshotTree records every path with its symlink target or file bytes.
func snapshotTree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			target, err := os.Readlink(p)
			out[rel] = "link:" + target
			return err
		case d.IsDir():
			out[rel] = "dir"
		default:
			b, err := os.ReadFile(p)
			out[rel] = "file:" + string(b)
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func (f *routeFixture) routeLinks(t *testing.T) map[string]string {
	t.Helper()
	links := map[string]string{}
	for rel, v := range snapshotTree(t, f.routeRoot) {
		if len(v) > 5 && v[:5] == "link:" {
			links[rel] = v[5:]
		}
	}
	return links
}

func (f *routeFixture) assertLegacyUntouched(t *testing.T) {
	t.Helper()
	now := snapshotTree(t, f.legacy)
	if len(now) != len(f.legacySnapshot) {
		t.Fatalf("legacy tree changed: %v", now)
	}
	for k, v := range f.legacySnapshot {
		if now[k] != v {
			t.Fatalf("legacy path %s changed: %q -> %q", k, v, now[k])
		}
	}
	journal, err := os.ReadFile(filepath.Join(f.data, "legacy.sqlite"))
	if err != nil || !bytes.Equal(journal, f.legacyJournal) {
		t.Fatal("legacy journal changed")
	}
}

func (f *routeFixture) assertComplete(t *testing.T, reports []RouteItemReport) {
	t.Helper()
	if len(reports) != 3 {
		t.Fatalf("reports: %+v", reports)
	}
	for i, r := range reports {
		e := i + 4
		want := filepath.Join(f.routeRoot, routeSeason, fmt.Sprintf("Fixture Series - S01E%02d.mkv", e))
		if r.AssetRef != episodeRef(e) || r.State != "notified" || r.LibraryPath != want {
			t.Fatalf("report %d: %+v", i, r)
		}
	}
	links := f.routeLinks(t)
	if len(links) != 3 {
		t.Fatalf("route links: %v", links)
	}
	for e := 4; e <= 6; e++ {
		rel := filepath.Join(routeSeason, fmt.Sprintf("Fixture Series - S01E%02d.mkv", e))
		if links[rel] != filepath.Join(f.source, fmt.Sprintf("s01e%02d.mkv", e)) {
			t.Fatalf("link %s -> %q", rel, links[rel])
		}
	}
	var claims int
	if err := f.route.manager.db.QueryRow("SELECT count(*) FROM publications").Scan(&claims); err != nil || claims != 3 {
		t.Fatalf("publication claims: %d %v", claims, err)
	}
	if f.server.NotifyCalls != 3 {
		t.Fatalf("media-server notifications: %d", f.server.NotifyCalls)
	}
	f.assertLegacyUntouched(t)
}

func TestBatchRoutePublishesOnlyAfterOwnerApproval(t *testing.T) {
	f := newRouteFixture(t)
	ctx := context.Background()
	plan, err := f.route.Plan(ctx, routeBatch, []int{6, 4, 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Items) != 3 || len(plan.Held) != 3 || plan.MediaLibrary != "tv-library" || plan.Receipt != routeReceipt || plan.SHA256 == "" {
		t.Fatalf("plan: %+v", plan)
	}
	again, err := f.route.Plan(ctx, routeBatch, []int{4, 5, 6})
	if err != nil || again.SHA256 != plan.SHA256 {
		t.Fatalf("preview is not deterministic: %v", err)
	}
	if len(snapshotTree(t, f.routeRoot)) != 1 || f.server.NotifyCalls+f.server.FindCalls != 0 {
		t.Fatal("preview wrote to the route root or contacted the media server")
	}
	if _, err := f.route.Execute(ctx, routeBatch); !errors.Is(err, ErrRouteNotApproved) {
		t.Fatalf("unrecorded route executed: %v", err)
	}
	if err := f.route.Record(ctx, routeBatch, []int{4, 5, 6}, "not-the-reviewed-plan"); !errors.Is(err, ErrRouteEvidenceChanged) {
		t.Fatalf("recorded an unreviewed digest: %v", err)
	}
	for range 2 {
		if err := f.route.Record(ctx, routeBatch, []int{4, 5, 6}, plan.SHA256); err != nil {
			t.Fatalf("record is not idempotent: %v", err)
		}
	}
	other, err := f.route.Plan(ctx, routeBatch, []int{4, 5})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.route.Record(ctx, routeBatch, []int{4, 5}, other.SHA256); !errors.Is(err, ErrRouteConflict) {
		t.Fatalf("second plan for the batch: %v", err)
	}
	if _, err := f.route.Execute(ctx, routeBatch); !errors.Is(err, ErrRouteNotApproved) {
		t.Fatalf("executed without approval: %v", err)
	}
	if err := f.route.Approve(ctx, routeBatch, other.SHA256, "owner", time.Now()); !errors.Is(err, ErrRouteNotApproved) {
		t.Fatalf("approved a different plan: %v", err)
	}
	if err := f.route.Approve(ctx, routeBatch, plan.SHA256, "", time.Now()); !errors.Is(err, ErrRouteNotApproved) {
		t.Fatalf("anonymous approval: %v", err)
	}
	if len(snapshotTree(t, f.routeRoot)) != 1 || f.server.NotifyCalls != 0 {
		t.Fatal("something was published before approval")
	}
	if err := f.route.Approve(ctx, routeBatch, plan.SHA256, "owner", time.Now()); err != nil {
		t.Fatal(err)
	}
	reports, err := f.route.Execute(ctx, routeBatch)
	if err != nil {
		t.Fatal(err)
	}
	f.assertComplete(t, reports)
	// Repeating is a no-op: no new claim, link or notification.
	reports, err = f.route.Execute(ctx, routeBatch)
	if err != nil {
		t.Fatal(err)
	}
	f.assertComplete(t, reports)
}

func TestBatchRouteRefusesUnsafePlans(t *testing.T) {
	for _, tc := range []struct {
		name     string
		episodes []int
		change   func(f *routeFixture)
		want     error
	}{
		{"imported_episode", []int{3, 4}, nil, ErrRouteProtected},
		{"legacy_publication_without_import_record", []int{3}, func(f *routeFixture) {
			f.evidence.edit(func(ev *RouteEvidence) { ev.Manifest[2].Imported = false })
		}, ErrRouteProtected},
		{"ledger_import_without_legacy_publication", []int{4}, func(f *routeFixture) {
			f.evidence.edit(func(ev *RouteEvidence) { ev.Manifest[3].Imported = true })
		}, ErrRouteProtected},
		{"split_multi_episode_file", []int{4}, func(f *routeFixture) {
			f.evidence.edit(func(ev *RouteEvidence) {
				ev.Manifest[3].Episodes = []int{4, 5}
				ev.Manifest = append(ev.Manifest[:4], ev.Manifest[5:]...)
			})
		}, ErrRouteSplitFile},
		{"receipt_mismatch", []int{4, 5, 6}, func(f *routeFixture) {
			f.evidence.edit(func(ev *RouteEvidence) { ev.Manifest[4].Receipt = "fixture-receipt-other" })
		}, ErrRouteReceipt},
		{"submission_not_accepted", []int{4}, func(f *routeFixture) {
			f.evidence.edit(func(ev *RouteEvidence) { ev.SubmissionState = "submission_uncertain" })
		}, ErrRouteEvidence},
		{"duplicate_episode_mapping", []int{4}, func(f *routeFixture) {
			f.evidence.edit(func(ev *RouteEvidence) { ev.Manifest[5].Episodes = []int{5} })
		}, ErrRouteEvidence},
		{"two_generations_of_one_asset", []int{4}, func(f *routeFixture) {
			f.evidence.edit(func(ev *RouteEvidence) { ev.Manifest[5].AssetRef = "s01e05@2" })
		}, ErrRouteEvidence},
		{"episode_outside_manifest", []int{4, 7}, nil, ErrRouteEvidence},
		{"duplicate_destination_path", []int{4, 5}, func(f *routeFixture) {
			s := f.resolver.sources["s01e05"]
			s.Name = &PublicationName{Folder: routeSeason, Stem: "Fixture Series - S01E04"}
			f.resolver.sources["s01e05"] = s
		}, ErrCollision},
		{"generation_mismatch", []int{4}, func(f *routeFixture) {
			s := f.resolver.sources["s01e04"]
			s.Generation = 2
			f.resolver.sources["s01e04"] = s
		}, ErrIdentity},
		{"storage_file_mismatch", []int{4}, func(f *routeFixture) {
			s := f.resolver.sources["s01e04"]
			s.StorageFileID = "file-substituted"
			f.resolver.sources["s01e04"] = s
		}, ErrIdentity},
		{"route_in_another_server_library", []int{4}, func(f *routeFixture) { f.libs[f.routeRoot] = "tv-library-2" }, ErrRouteSplitLibrary},
		{"route_not_in_any_server_library", []int{4}, func(f *routeFixture) { delete(f.libs, f.routeRoot) }, ErrRouteSplitLibrary},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRouteFixture(t)
			if tc.change != nil {
				tc.change(f)
			}
			if _, err := f.route.Plan(context.Background(), routeBatch, tc.episodes); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			if len(snapshotTree(t, f.routeRoot)) != 1 || f.server.NotifyCalls != 0 {
				t.Fatal("a refused plan wrote something")
			}
			f.assertLegacyUntouched(t)
		})
	}
}

func TestBatchRouteRequiresNewDisjointRoot(t *testing.T) {
	f := newRouteFixture(t)
	ctx := context.Background()
	if err := os.WriteFile(filepath.Join(f.routeRoot, "operator.txt"), []byte("unrelated"), 0600); err != nil {
		t.Fatal(err)
	}
	plan, err := f.route.Plan(ctx, routeBatch, []int{4, 5, 6})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.route.Record(ctx, routeBatch, []int{4, 5, 6}, plan.SHA256); !errors.Is(err, ErrRouteRootNotEmpty) {
		t.Fatalf("recorded a route into an occupied directory: %v", err)
	}
	nested := filepath.Join(f.legacy, "recovery")
	if err := os.Mkdir(nested, 0700); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(nested)
	if _, err := OpenBatchRoute(ctx, RouteConfig{JournalPath: filepath.Join(f.data, "nested.sqlite"), RouteRoot: nested,
		LegacyRoot: f.legacy, SourceRoots: []string{f.source}, Resolver: f.resolver, Evidence: f.evidence,
		Legacy: f.legacyReader, Receipts: f.receipts, Libraries: f.libs, Server: f.server}); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("route nested in the legacy tree: %v", err)
	}
	// The stopped legacy journal stays locked while the reader is open, so
	// the legacy operator cannot start during a route.
	if _, err := Open(ctx, filepath.Join(f.data, "legacy.sqlite"), f.legacy, []string{f.source}, f.resolver); err == nil {
		t.Fatal("legacy operator started while the route held its journal")
	}
}

func TestBatchRouteRefusesChangedEvidenceAfterApproval(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(ev *RouteEvidence)
	}{
		{"different_receipt", func(ev *RouteEvidence) {
			ev.Receipt = "fixture-receipt-replacement"
			for i := range ev.Manifest {
				ev.Manifest[i].Receipt = ev.Receipt
			}
		}},
		{"reordered_manifest", func(ev *RouteEvidence) {
			ev.Manifest[4], ev.Manifest[5] = ev.Manifest[5], ev.Manifest[4]
		}},
		{"changed_storage_file", func(ev *RouteEvidence) { ev.Manifest[0].StorageID = "file-s01e01-v2" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRouteFixture(t)
			f.approved(t)
			f.evidence.edit(tc.change)
			// The independent ledger agrees with the new evidence, so only
			// the digest differs from what the owner approved.
			f.evidence.edit(func(ev *RouteEvidence) {
				for _, m := range ev.Manifest {
					f.receipts.set(m.StorageID, m.Receipt)
				}
			})
			if _, err := f.route.Execute(context.Background(), routeBatch); !errors.Is(err, ErrRouteEvidenceChanged) {
				t.Fatalf("executed on changed evidence: %v", err)
			}
			if len(f.routeLinks(t)) != 0 || f.server.NotifyCalls != 0 {
				t.Fatal("changed evidence still published")
			}
		})
	}
}

func TestBatchRouteRecoversInterruptionsWithoutSecondClaim(t *testing.T) {
	crashOnce := func(f *routeFixture, run func()) {
		defer func() {
			if recover() == nil {
				panic("expected simulated crash")
			}
			f.route.manager.beforeLink, f.route.manager.afterLink = nil, nil
		}()
		run()
	}
	t.Run("after_claim", func(t *testing.T) {
		f := newRouteFixture(t)
		f.approved(t)
		f.route.manager.beforeLink = func(string) { panic("simulated crash after claim") }
		crashOnce(f, func() { _, _ = f.route.Execute(context.Background(), routeBatch) })
		f.open(t)
		reports, err := f.route.Execute(context.Background(), routeBatch)
		if err != nil {
			t.Fatal(err)
		}
		f.assertComplete(t, reports)
	})
	t.Run("after_link", func(t *testing.T) {
		f := newRouteFixture(t)
		f.approved(t)
		f.route.manager.afterLink = func() error { panic("simulated crash after link") }
		crashOnce(f, func() { _, _ = f.route.Execute(context.Background(), routeBatch) })
		if len(f.routeLinks(t)) != 1 {
			t.Fatal("expected exactly the interrupted link")
		}
		f.open(t)
		reports, err := f.route.Execute(context.Background(), routeBatch)
		if err != nil {
			t.Fatal(err)
		}
		f.assertComplete(t, reports)
	})
	t.Run("lost_media_server_response", func(t *testing.T) {
		f := newRouteFixture(t)
		f.approved(t)
		f.server.LoseNextNotifyResponse = true
		if _, err := f.route.Execute(context.Background(), routeBatch); err == nil {
			t.Fatal("a lost response was reported as success")
		}
		f.open(t)
		reports, err := f.route.Execute(context.Background(), routeBatch)
		if err != nil {
			t.Fatal(err)
		}
		if f.server.FindCalls == 0 {
			t.Fatal("uncertain notification was not reconciled by lookup")
		}
		f.assertComplete(t, reports) // exactly three notifications: no resend
	})
	t.Run("concurrent_execution", func(t *testing.T) {
		f := newRouteFixture(t)
		f.approved(t)
		var wg sync.WaitGroup
		errs := make([]error, 3)
		for i := range errs {
			wg.Go(func() { _, errs[i] = f.route.Execute(context.Background(), routeBatch) })
		}
		wg.Wait()
		for _, err := range errs {
			if err != nil {
				t.Fatal(err)
			}
		}
		reports, err := f.route.Execute(context.Background(), routeBatch)
		if err != nil {
			t.Fatal(err)
		}
		f.assertComplete(t, reports)
	})
	t.Run("mount_outage_is_not_evidence_change", func(t *testing.T) {
		f := newRouteFixture(t)
		f.approved(t)
		f.resolver.errors["s01e05"] = ErrMountUnavailable
		_, err := f.route.Execute(context.Background(), routeBatch)
		if !errors.Is(err, ErrMountUnavailable) || errors.Is(err, ErrRouteEvidenceChanged) {
			t.Fatalf("outage classification: %v", err)
		}
		delete(f.resolver.errors, "s01e05")
		reports, err := f.route.Execute(context.Background(), routeBatch)
		if err != nil {
			t.Fatal(err)
		}
		f.assertComplete(t, reports)
	})
}

func TestBatchRouteRefusesSubstitutedDestination(t *testing.T) {
	f := newRouteFixture(t)
	f.approved(t)
	f.route.manager.beforeLink = func(string) { panic("simulated crash after claim") }
	func() {
		defer func() { _ = recover() }()
		_, _ = f.route.Execute(context.Background(), routeBatch)
	}()
	f.route.manager.beforeLink = nil
	// Replace the route's season directory with a look-alike that holds
	// an exactly matching link. It lacks the route's ownership witness.
	season := filepath.Join(f.routeRoot, routeSeason)
	if err := os.Rename(season, season+" (moved)"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(season, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(f.source, "s01e04.mkv"), filepath.Join(season, "Fixture Series - S01E04.mkv")); err != nil {
		t.Fatal(err)
	}
	f.open(t)
	if _, err := f.route.Execute(context.Background(), routeBatch); !errors.Is(err, ErrIntervention) && !errors.Is(err, ErrCollision) {
		t.Fatalf("adopted a substituted destination: %v", err)
	}
	var state string
	if err := f.route.manager.db.QueryRow("SELECT state FROM batch_route_items WHERE asset_id='s01e04'").Scan(&state); err != nil || state != "planned" {
		t.Fatalf("substituted item state: %q %v", state, err)
	}
	if f.server.NotifyCalls != 0 {
		t.Fatal("notified a substituted destination")
	}
	f.assertLegacyUntouched(t)
}

type ledgerFixture struct{ ev acquire.TVBatchEvidence }

func (l ledgerFixture) TVBatchEvidence(_ context.Context, batch int64) (acquire.TVBatchEvidence, error) {
	if batch != l.ev.Batch {
		return acquire.TVBatchEvidence{}, errors.New("unknown batch")
	}
	return l.ev, nil
}

// The ledger adapter feeds the same plan: imported files and anything not
// still materialized (failed, retired, superseded) are protected.
func TestLedgerRouteEvidenceProtectsNonMaterializedFiles(t *testing.T) {
	f := newRouteFixture(t)
	ledger := ledgerFixture{acquire.TVBatchEvidence{Batch: routeBatch, Series: 6560, Season: 1,
		SubmissionState: acquire.Accepted, Receipt: routeReceipt}}
	for e := 1; e <= 6; e++ {
		lifecycle := "materialized"
		switch e {
		case 1, 2, 3:
			lifecycle = "imported"
		case 6:
			lifecycle = "failed"
		}
		id := fmt.Sprintf("s01e%02d", e)
		ledger.ev.Files = append(ledger.ev.Files, acquire.TVBatchEvidenceFile{AssetRef: episodeRef(e), StorageID: "file-" + id,
			Lifecycle: lifecycle, Episodes: []int{e}})
	}
	f.route.cfg.Evidence = LedgerRouteEvidence{Ledger: ledger}
	ctx := context.Background()
	plan, err := f.route.Plan(ctx, routeBatch, []int{4, 5})
	if err != nil || len(plan.Items) != 2 || plan.Receipt != routeReceipt {
		t.Fatalf("ledger plan: %+v %v", plan, err)
	}
	for _, episodes := range [][]int{{3}, {6}} {
		if _, err := f.route.Plan(ctx, routeBatch, episodes); !errors.Is(err, ErrRouteProtected) {
			t.Fatalf("episodes %v: %v", episodes, err)
		}
	}
	ledger.ev.SubmissionState = acquire.Uncertain
	f.route.cfg.Evidence = LedgerRouteEvidence{Ledger: ledger}
	if _, err := f.route.Plan(ctx, routeBatch, []int{4, 5}); !errors.Is(err, ErrRouteEvidence) {
		t.Fatalf("uncertain submission planned: %v", err)
	}
}
