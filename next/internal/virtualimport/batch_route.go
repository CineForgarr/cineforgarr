package virtualimport

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/silo"
)

// A batch route is the reviewed fallback for a legacy season pack whose
// original library directories can no longer be proven. It publishes only
// the still-unpublished files of that one accepted receipt into a separate,
// new library root that this route owns from its first directory, with
// witnesses created on day one. It never writes the legacy journal or tree,
// never moves an existing publication and has no acquisition submitter, so
// it cannot submit, resubmit or grab anything.
var (
	ErrRouteEvidence        = errors.New("batch route evidence is incomplete or inconsistent")
	ErrRouteReceipt         = errors.New("batch route receipt does not match the accepted submission")
	ErrRouteProtected       = errors.New("batch route selection includes an imported or already-published asset")
	ErrRouteSplitFile       = errors.New("batch route selection splits a file covering several episodes")
	ErrRouteSplitLibrary    = errors.New("route root and legacy library do not map to the same media-server library")
	ErrRouteConflict        = errors.New("a different batch route is already recorded")
	ErrRouteNotApproved     = errors.New("batch route has no owner approval for this exact plan")
	ErrRouteEvidenceChanged = errors.New("batch route evidence changed since the plan was approved")
	ErrRouteRootNotEmpty    = errors.New("batch route root must be a new, empty directory")
	ErrRouteCatalog         = errors.New("media server cannot list catalog files by path; route reconciliation is unavailable")
)

// RouteManifestEntry is one file of the original receipt's manifest.
type RouteManifestEntry struct {
	AssetRef  string // "asset@generation", as materialized by the storage adapter
	StorageID string
	Receipt   string // receipt the storage adapter ledger binds to this file
	Episodes  []int
	Imported  bool // the acquisition ledger records an import of this file
}

// RouteEvidence is a read-only snapshot of the original acquisition.
type RouteEvidence struct {
	Batch           int64
	Series          int64
	Season          int
	SubmissionState string // must be "accepted"
	Receipt         string
	Manifest        []RouteManifestEntry
}

type RouteEvidenceSource interface {
	RouteEvidence(ctx context.Context, batch int64) (RouteEvidence, error)
}

// LegacyPublications reports whether the original publication journal has
// any row, in any state and generation, for an asset.
type LegacyPublications interface {
	HasPublication(ctx context.Context, assetID string) (bool, error)
}

// ReceiptLedger is the storage adapter's own ledger, independent of the
// acquisition ledger that produced RouteEvidence. It names the receipt that
// materialized one storage file. A route publishes a file only when both
// ledgers agree on that receipt.
type ReceiptLedger interface {
	FileReceipt(ctx context.Context, storageID string) (string, error)
}

// LibraryMapper says which media-server library a local path belongs to.
// *silo.HTTP satisfies it through SiloLibraries.
type LibraryMapper interface {
	LibraryID(local string) (string, bool)
}

// SiloLibraries adapts the Silo HTTP client's configured library map.
type SiloLibraries struct{ Client *silo.HTTP }

func (s SiloLibraries) LibraryID(local string) (string, bool) {
	l, _, ok := s.Client.Map(local)
	return l.LibraryID, ok && l.LibraryID != ""
}

type RouteConfig struct {
	JournalPath string // route journal, outside every root
	RouteRoot   string // the new library root for this route only
	LegacyRoot  string // the original library root; never written
	SourceRoots []string
	Resolver    Resolver
	Evidence    RouteEvidenceSource
	Legacy      LegacyPublications
	Receipts    ReceiptLedger
	Libraries   LibraryMapper
	Server      silo.Client
}

type RoutePlanItem struct {
	AssetRef    string
	StorageID   string
	Episodes    []int
	LibraryPath string
}

type RoutePlan struct {
	FormatVersion  int
	Batch          int64
	Series         int64
	Season         int
	Receipt        string
	ManifestSHA256 string
	RouteRoot      string
	LegacyRoot     string
	MediaLibrary   string
	Episodes       []int
	Items          []RoutePlanItem
	// Held lists manifest files this route will not touch (already
	// imported, or simply not selected).
	Held   []string
	SHA256 string
}

type RouteItemReport struct {
	AssetRef, State, LibraryPath string
}

type BatchRoute struct {
	cfg         RouteConfig
	manager     *Manager
	coordinator *Coordinator
	mu          sync.Mutex
}

const routeSchema = `CREATE TABLE IF NOT EXISTS batch_routes(
	batch INTEGER PRIMARY KEY, plan_sha TEXT NOT NULL, plan TEXT NOT NULL,
	approved_by TEXT NOT NULL DEFAULT '', approved_at INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS batch_route_items(
	batch INTEGER NOT NULL REFERENCES batch_routes(batch), asset_id TEXT NOT NULL UNIQUE,
	generation INTEGER NOT NULL, storage_id TEXT NOT NULL UNIQUE, library_path TEXT NOT NULL UNIQUE,
	state TEXT NOT NULL CHECK(state IN ('planned','published','notified')),
	PRIMARY KEY(batch,asset_id));`

// routeResolver lets the route's manager resolve only assets bound by a
// recorded plan, at their bound generation and storage file.
type routeResolver struct {
	inner Resolver
	route *BatchRoute
}

func (r *routeResolver) Resolve(ctx context.Context, id string) (Source, error) {
	var generation int
	var storage string
	err := r.route.manager.db.QueryRowContext(ctx, "SELECT generation,storage_id FROM batch_route_items WHERE asset_id=?", id).
		Scan(&generation, &storage)
	if errors.Is(err, sql.ErrNoRows) {
		return Source{}, ErrIdentity
	} else if err != nil {
		return Source{}, err
	}
	s, err := r.inner.Resolve(ctx, id)
	if err != nil {
		return Source{}, err
	}
	if s.AssetID != id || s.Generation != generation || s.StorageFileID != storage {
		return Source{}, ErrIdentity
	}
	return s, nil
}

func OpenBatchRoute(ctx context.Context, cfg RouteConfig) (*BatchRoute, error) {
	if cfg.Resolver == nil || cfg.Evidence == nil || cfg.Legacy == nil || cfg.Receipts == nil || cfg.Libraries == nil || cfg.Server == nil {
		return nil, errors.New("resolver, evidence, legacy journal, independent receipt ledger, library map and media server are required")
	}
	routeRoot, err := canonicalDir(cfg.RouteRoot)
	if err != nil {
		return nil, err
	}
	legacyRoot, err := canonicalDir(cfg.LegacyRoot)
	if err != nil {
		return nil, err
	}
	if contained(routeRoot, legacyRoot) || contained(legacyRoot, routeRoot) {
		return nil, fmt.Errorf("%w: route and legacy roots must be disjoint", ErrUnsafePath)
	}
	cfg.RouteRoot, cfg.LegacyRoot = routeRoot, legacyRoot
	r := &BatchRoute{cfg: cfg}
	m, err := Open(ctx, cfg.JournalPath, routeRoot, cfg.SourceRoots, &routeResolver{inner: cfg.Resolver, route: r})
	if err != nil {
		return nil, err
	}
	if _, err = m.db.ExecContext(ctx, routeSchema); err != nil {
		m.Close()
		return nil, err
	}
	r.manager = m
	if r.coordinator, err = NewCoordinator(m, cfg.Server); err != nil {
		m.Close()
		return nil, err
	}
	return r, nil
}

func (r *BatchRoute) Close() error { return r.manager.Close() }

// Health reports the route journal's publication symptoms read-only.
func (r *BatchRoute) Health(ctx context.Context) (PublicationHealth, error) {
	return r.manager.Health(ctx)
}

func manifestDigest(ev RouteEvidence) (string, error) {
	b, err := json.Marshal(ev)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(b)), nil
}

// Plan previews the route without any write: not to the route journal, the
// route root, the legacy journal or tree, the media server or the provider.
func (r *BatchRoute) Plan(ctx context.Context, batch int64, episodes []int) (RoutePlan, error) {
	plan := RoutePlan{FormatVersion: 1, Batch: batch, RouteRoot: r.cfg.RouteRoot, LegacyRoot: r.cfg.LegacyRoot}
	ev, err := r.cfg.Evidence.RouteEvidence(ctx, batch)
	if err != nil {
		return plan, err
	}
	if ev.Batch != batch || ev.SubmissionState != "accepted" || ev.Receipt == "" || len(ev.Manifest) == 0 || len(episodes) == 0 {
		return plan, ErrRouteEvidence
	}
	plan.Series, plan.Season, plan.Receipt = ev.Series, ev.Season, ev.Receipt
	if plan.ManifestSHA256, err = manifestDigest(ev); err != nil {
		return plan, err
	}
	selected := map[int]bool{}
	for _, e := range episodes {
		if e < 1 || selected[e] {
			return plan, ErrRouteEvidence
		}
		selected[e] = true
	}
	plan.Episodes = slices.Sorted(maps.Keys(selected))
	assets, storage, mapped, dests := map[string]bool{}, map[string]bool{}, map[int]bool{}, map[string]bool{}
	library := ""
	for _, entry := range ev.Manifest {
		id, gen, err := splitAssetReference(entry.AssetRef)
		if err != nil || entry.StorageID == "" || len(entry.Episodes) == 0 || assets[id] || storage[entry.StorageID] {
			return plan, ErrRouteEvidence
		}
		if entry.Receipt != ev.Receipt {
			return plan, ErrRouteReceipt
		}
		// Independent receipt check over the whole manifest, held files
		// included: the storage adapter's own ledger must bind every file
		// of this pack to the accepted receipt, or nothing is routed.
		bound, err := r.cfg.Receipts.FileReceipt(ctx, entry.StorageID)
		if err != nil {
			return plan, err
		}
		if bound != ev.Receipt {
			return plan, ErrRouteReceipt
		}
		assets[id], storage[entry.StorageID] = true, true
		inSelection := 0
		for _, e := range entry.Episodes {
			if e < 1 || mapped[e] {
				return plan, ErrRouteEvidence
			}
			mapped[e] = true
			if selected[e] {
				inSelection++
			}
		}
		if inSelection == 0 {
			plan.Held = append(plan.Held, entry.AssetRef)
			continue
		}
		if inSelection != len(entry.Episodes) {
			return plan, ErrRouteSplitFile
		}
		published, err := r.cfg.Legacy.HasPublication(ctx, id)
		if err != nil {
			return plan, err
		}
		if entry.Imported || published {
			return plan, ErrRouteProtected
		}
		s, err := r.cfg.Resolver.Resolve(ctx, id)
		if err != nil {
			return plan, err
		}
		if s.AssetID != id || s.Generation != gen || s.StorageFileID != entry.StorageID || s.Name == nil {
			return plan, ErrIdentity
		}
		if _, err := r.manager.allowed(s.Path); err != nil {
			return plan, err
		}
		dest, relative, err := r.manager.destination(s, "")
		if err != nil {
			return plan, err
		}
		if dests[dest] {
			return plan, ErrCollision
		}
		dests[dest] = true
		// Split-library semantics: both halves of the season must land in
		// the same media-server library, or the server shows two series.
		routeLib, ok1 := r.cfg.Libraries.LibraryID(dest)
		legacyLib, ok2 := r.cfg.Libraries.LibraryID(filepath.Join(r.cfg.LegacyRoot, relative))
		if !ok1 || !ok2 || routeLib != legacyLib || (library != "" && library != routeLib) {
			return plan, ErrRouteSplitLibrary
		}
		library = routeLib
		plan.Items = append(plan.Items, RoutePlanItem{AssetRef: entry.AssetRef, StorageID: entry.StorageID,
			Episodes: slices.Clone(entry.Episodes), LibraryPath: dest})
	}
	for e := range selected {
		if !mapped[e] {
			return plan, ErrRouteEvidence
		}
	}
	plan.MediaLibrary = library
	encoded, err := json.Marshal(plan)
	if err != nil {
		return plan, err
	}
	plan.SHA256 = fmt.Sprintf("%x", sha256.Sum256(encoded))
	return plan, nil
}

// Record durably stores a plan the caller reviewed, identified by its
// digest. It is recomputed from current evidence, never taken from the
// caller. Recording is not approval.
func (r *BatchRoute) Record(ctx context.Context, batch int64, episodes []int, planSHA string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	plan, err := r.Plan(ctx, batch, episodes)
	if err != nil {
		return err
	}
	if plan.SHA256 != planSHA {
		return ErrRouteEvidenceChanged
	}
	var existing string
	err = r.manager.db.QueryRowContext(ctx, "SELECT plan_sha FROM batch_routes WHERE batch=?", batch).Scan(&existing)
	switch {
	case err == nil && existing == planSHA:
		return nil
	case err == nil:
		return ErrRouteConflict
	case !errors.Is(err, sql.ErrNoRows):
		return err
	}
	var other int
	if err = r.manager.db.QueryRowContext(ctx, "SELECT count(*) FROM batch_routes").Scan(&other); err != nil {
		return err
	}
	if other > 0 {
		return ErrRouteConflict
	}
	entries, err := os.ReadDir(r.cfg.RouteRoot)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrLibraryUnavailable, err)
	}
	if len(entries) > 0 {
		return ErrRouteRootNotEmpty
	}
	encoded, err := json.Marshal(plan)
	if err != nil {
		return err
	}
	tx, err := r.manager.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "INSERT INTO batch_routes(batch,plan_sha,plan) VALUES(?,?,?)", batch, planSHA, string(encoded)); err != nil {
		return err
	}
	for _, it := range plan.Items {
		id, gen, _ := splitAssetReference(it.AssetRef)
		if _, err = tx.ExecContext(ctx, `INSERT INTO batch_route_items(batch,asset_id,generation,storage_id,library_path,state)
			VALUES(?,?,?,?,?,'planned')`, batch, id, gen, it.StorageID, it.LibraryPath); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Approve is the owner gate. It binds an approver to the exact recorded
// plan digest; nothing is published before it.
func (r *BatchRoute) Approve(ctx context.Context, batch int64, planSHA, approver string, at time.Time) error {
	if approver == "" {
		return ErrRouteNotApproved
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var stored string
	err := r.manager.db.QueryRowContext(ctx, "SELECT plan FROM batch_routes WHERE batch=? AND plan_sha=?", batch, planSHA).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrRouteNotApproved
	} else if err != nil {
		return err
	}
	var recorded RoutePlan
	if err = json.Unmarshal([]byte(stored), &recorded); err != nil {
		return err
	}
	// Approval binds the plan the owner reviewed to evidence that still
	// produces it; a stale digest is never approved.
	current, err := r.Plan(ctx, batch, recorded.Episodes)
	if err != nil {
		return err
	}
	if current.SHA256 != planSHA {
		return ErrRouteEvidenceChanged
	}
	res, err := r.manager.db.ExecContext(ctx, `UPDATE batch_routes SET approved_by=?,approved_at=?
		WHERE batch=? AND plan_sha=? AND approved_by=''`, approver, at.UnixMilli(), batch, planSHA)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 1 {
		return nil
	}
	var by string
	err = r.manager.db.QueryRowContext(ctx, "SELECT approved_by FROM batch_routes WHERE batch=? AND plan_sha=?", batch, planSHA).Scan(&by)
	if err == nil && by != "" {
		return nil
	}
	return ErrRouteNotApproved
}

// Execute publishes and notifies an approved route. It is safe to repeat
// after any interruption: every step reconciles the durable journal first
// and never allocates a second claim or a second notification.
func (r *BatchRoute) Execute(ctx context.Context, batch int64) ([]RouteItemReport, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var stored, by string
	err := r.manager.db.QueryRowContext(ctx, "SELECT plan,approved_by FROM batch_routes WHERE batch=?", batch).Scan(&stored, &by)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && by == "") {
		return nil, ErrRouteNotApproved
	} else if err != nil {
		return nil, err
	}
	var recorded RoutePlan
	if err = json.Unmarshal([]byte(stored), &recorded); err != nil {
		return nil, err
	}
	// Outages keep their own classification; only a different digest
	// means the evidence itself changed.
	current, err := r.Plan(ctx, batch, recorded.Episodes)
	if err != nil {
		return nil, err
	}
	if current.SHA256 != recorded.SHA256 {
		return nil, ErrRouteEvidenceChanged
	}
	var out []RouteItemReport
	for _, it := range recorded.Items {
		id, _, _ := splitAssetReference(it.AssetRef)
		var state string
		if err = r.manager.db.QueryRowContext(ctx, "SELECT state FROM batch_route_items WHERE batch=? AND asset_id=?", batch, id).Scan(&state); err != nil {
			return out, err
		}
		if state == "planned" {
			// Recheck the legacy journal immediately before each claim.
			if published, err := r.cfg.Legacy.HasPublication(ctx, id); err != nil {
				return out, err
			} else if published {
				return out, ErrRouteProtected
			}
			p, err := r.manager.Publish(ctx, it.AssetRef)
			if err != nil {
				return out, err
			}
			if p.LibraryPath != it.LibraryPath {
				return out, ErrIntervention
			}
			if _, err = r.manager.db.ExecContext(ctx, "UPDATE batch_route_items SET state='published' WHERE batch=? AND asset_id=? AND state='planned'", batch, id); err != nil {
				return out, err
			}
			state = "published"
		}
		if state == "published" {
			if err = r.coordinator.Notify(ctx, it.AssetRef); err != nil {
				return out, err
			}
			if _, err = r.manager.db.ExecContext(ctx, "UPDATE batch_route_items SET state='notified' WHERE batch=? AND asset_id=? AND state='published'", batch, id); err != nil {
				return out, err
			}
			state = "notified"
		}
		out = append(out, RouteItemReport{AssetRef: it.AssetRef, State: state, LibraryPath: it.LibraryPath})
	}
	return out, nil
}

// RouteReconcileReport is one route item's media-server state: "unexecuted"
// (not yet notified), "pending" (the server lists no file at the path yet),
// "ambiguous" (several files, or a file another publication already owns),
// or "confirmed" with the server's file ID.
type RouteReconcileReport struct {
	AssetRef, State, FileID string
}

// Reconcile confirms notified route items against the media server's own
// catalog, by exact route path. It never sends a notification, never
// publishes and never writes the legacy journal; an ambiguous lookup is
// reported and left unconfirmed, so a later run can still reconcile it.
func (r *BatchRoute) Reconcile(ctx context.Context, batch int64) ([]RouteReconcileReport, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var stored, by string
	err := r.manager.db.QueryRowContext(ctx, "SELECT plan,approved_by FROM batch_routes WHERE batch=?", batch).Scan(&stored, &by)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && by == "") {
		return nil, ErrRouteNotApproved
	} else if err != nil {
		return nil, err
	}
	var recorded RoutePlan
	if err = json.Unmarshal([]byte(stored), &recorded); err != nil {
		return nil, err
	}
	caps, err := r.coordinator.capabilities(ctx)
	if err != nil {
		return nil, err
	}
	if !caps.Catalog {
		return nil, ErrRouteCatalog
	}
	var out []RouteReconcileReport
	for _, it := range recorded.Items {
		id, gen, _ := splitAssetReference(it.AssetRef)
		var state, note, fileID string
		err := r.manager.db.QueryRowContext(ctx, `SELECT i.state,COALESCE(n.state,''),COALESCE(n.file_id,'')
			FROM batch_route_items i LEFT JOIN notifications n ON n.asset_id=i.asset_id AND n.generation=i.generation
			WHERE i.batch=? AND i.asset_id=?`, batch, id).Scan(&state, &note, &fileID)
		if err != nil {
			return out, err
		}
		report := RouteReconcileReport{AssetRef: it.AssetRef, State: "unexecuted"}
		switch {
		case state != "notified":
		case note == "confirmed" && fileID != "":
			report.State, report.FileID = "confirmed", fileID
		default:
			rows, e := r.cfg.Server.Find(ctx, it.LibraryPath)
			if e != nil {
				return out, serverFault(e)
			}
			var exact []silo.File
			for _, row := range rows {
				if row.Path == it.LibraryPath && row.ID != "" {
					exact = append(exact, row)
				}
			}
			report.State = "pending"
			if len(exact) > 1 {
				report.State = "ambiguous"
			} else if len(exact) == 1 {
				var owners int
				if e = r.manager.db.QueryRowContext(ctx, "SELECT count(*) FROM publications WHERE media_file_id=? AND NOT (asset_id=? AND generation=?)",
					exact[0].ID, id, gen).Scan(&owners); e != nil {
					return out, e
				}
				// A server row that names a different asset identity, or a
				// file another publication owns, is never adopted.
				if owners > 0 || (exact[0].Asset != "" && exact[0].Asset != it.AssetRef) {
					report.State = "ambiguous"
				} else {
					if e = r.coordinator.confirm(ctx, id, gen, exact[0].ID); e != nil {
						return out, e
					}
					report.State, report.FileID = "confirmed", exact[0].ID
				}
			}
		}
		out = append(out, report)
	}
	return out, nil
}

// LegacyJournalReader answers LegacyPublications from the original,
// stopped publication journal. It holds that journal's exclusive lock for
// its lifetime, so the legacy operator cannot start while a route runs,
// and it opens the database read-only.
type LegacyJournalReader struct {
	db    *sql.DB
	close func()
}

func OpenLegacyJournalReader(dbPath, legacyRoot string) (*LegacyJournalReader, error) {
	root, err := canonicalDir(legacyRoot)
	if err != nil {
		return nil, err
	}
	db, closeFn, err := openStoppedLegacyJournal(dbPath, root)
	if err != nil {
		return nil, err
	}
	return &LegacyJournalReader{db: db, close: closeFn}, nil
}

func (l *LegacyJournalReader) HasPublication(ctx context.Context, assetID string) (bool, error) {
	var ok bool
	err := l.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM publications WHERE asset_id=?)", assetID).Scan(&ok)
	return ok, err
}

func (l *LegacyJournalReader) Close() { l.close() }

// LegacyAssetEvidence is the stopped legacy journal's read-only record of
// one asset, every generation included. Pending is set when a live
// generation is anything but a published, media-server-confirmed link (an
// unconfirmed notification, a claim or an intervention): the legacy journal
// alone cannot settle such an asset, so it needs separate evidence before
// anything else happens to it.
type LegacyAssetEvidence struct {
	AssetID     string                   `json:"asset_id"`
	Generations []LegacyGenerationRecord `json:"generations"`
	Pending     bool                     `json:"pending_evidence"`
}

type LegacyGenerationRecord struct {
	Generation   int    `json:"generation"`
	State        string `json:"state"`
	Notification string `json:"notification"` // "" when never notified
	Confirmed    bool   `json:"confirmed"`
}

// Describe reports an asset's legacy rows without writing anything and
// without exposing paths, storage IDs or receipts.
func (l *LegacyJournalReader) Describe(ctx context.Context, assetID string) (LegacyAssetEvidence, error) {
	out := LegacyAssetEvidence{AssetID: assetID, Generations: []LegacyGenerationRecord{}}
	rows, err := l.db.QueryContext(ctx, `SELECT p.generation,p.state,COALESCE(n.state,''),COALESCE(n.file_id,''),p.media_file_id
		FROM publications p LEFT JOIN notifications n ON n.asset_id=p.asset_id AND n.generation=p.generation
		WHERE p.asset_id=? ORDER BY p.generation`, assetID)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var g LegacyGenerationRecord
		var fileID, mediaFileID string
		if err := rows.Scan(&g.Generation, &g.State, &g.Notification, &fileID, &mediaFileID); err != nil {
			return out, err
		}
		g.Confirmed = g.Notification == "confirmed" && fileID != "" && fileID == mediaFileID
		switch g.State {
		case "retired", "superseded", "replacement_abandoned":
		default:
			// Claims, interventions and unconfirmed publications all leave
			// the asset's real state unknown from this journal alone.
			if g.State != "published" || !g.Confirmed {
				out.Pending = true
			}
		}
		out.Generations = append(out.Generations, g)
	}
	return out, rows.Err()
}

// TVBatchLedger is the read-only acquisition-ledger view a route needs.
// *acquire.Store implements it.
type TVBatchLedger interface {
	TVBatchEvidence(ctx context.Context, batch int64) (acquire.TVBatchEvidence, error)
}

// LedgerRouteEvidence builds route evidence from the acquisition ledger.
// The ledger binds each file to its batch and the batch to one receipt, so
// every entry carries that receipt; an independent per-file receipt check
// against the storage adapter's own ledger is not part of this source.
// Anything but a still-unimported materialized file is protected.
type LedgerRouteEvidence struct{ Ledger TVBatchLedger }

func (l LedgerRouteEvidence) RouteEvidence(ctx context.Context, batch int64) (RouteEvidence, error) {
	ev, err := l.Ledger.TVBatchEvidence(ctx, batch)
	if err != nil {
		return RouteEvidence{}, err
	}
	out := RouteEvidence{Batch: ev.Batch, Series: ev.Series, Season: ev.Season,
		SubmissionState: string(ev.SubmissionState), Receipt: ev.Receipt}
	for _, f := range ev.Files {
		out.Manifest = append(out.Manifest, RouteManifestEntry{AssetRef: f.AssetRef, StorageID: f.StorageID,
			Receipt: ev.Receipt, Episodes: slices.Clone(f.Episodes), Imported: f.Lifecycle != "materialized"})
	}
	return out, nil
}
