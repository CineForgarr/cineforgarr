// Command cineforgarr-batch-route is the operator surface for the reviewed
// fallback route of a held season pack. In this build it runs only against
// a synthetic fixture workspace that it creates itself. Live activation is
// refused unconditionally: no flag, environment variable or approval in
// this build can route a real batch.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/silo"
	"github.com/cineforgarr/cineforgarr/next/internal/virtualimport"
)

// errLiveRefused is returned for any live request, before any file,
// journal, network or provider access.
var errLiveRefused = errors.New("live batch-route activation is not available in this build")

// liveGates lists what must exist, each with separate owner approval,
// before a live route could be wired. None is satisfied here.
var liveGates = []string{
	"owner approval to activate the fallback for the held batch (not given)",
	"independent storage-adapter receipt ledger adapter for the live provider (fixture only)",
	"live Silo review that one library with two root folders merges E19-E39 without duplicates (not done)",
	"separate read-only evidence for E18, which stays on its legacy path (not done)",
	"live wiring of the acquisition ledger, resolver and stopped legacy journal (not implemented)",
}

const (
	exitUsage   = 2
	exitRefused = 3
	marker      = ".cineforgarr-synthetic-fixture"
)

func main() {
	err := run(context.Background(), os.Args[1:], os.Stdout, time.Now)
	switch {
	case err == nil:
	case errors.Is(err, errLiveRefused):
		fmt.Fprintln(os.Stderr, err)
		os.Exit(exitRefused)
	case errors.Is(err, flag.ErrHelp), errors.Is(err, errUsage):
		fmt.Fprintln(os.Stderr, err)
		os.Exit(exitUsage)
	default:
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

var errUsage = errors.New("usage: cineforgarr-batch-route (--fixture DIR | --live) init|plan|record|approve|execute|reconcile|status|legacy-status [flags]")

func run(ctx context.Context, args []string, stdout io.Writer, now func() time.Time) error {
	// Live is checked first and on the raw arguments, so no parse error,
	// flag order or command can reach any other code path with it set.
	for _, a := range args {
		if a == "--live" || a == "-live" || strings.HasPrefix(a, "--live=") || strings.HasPrefix(a, "-live=") {
			return fmt.Errorf("%w; unmet gates:\n  - %s", errLiveRefused, strings.Join(liveGates, "\n  - "))
		}
	}
	fs := flag.NewFlagSet("cineforgarr-batch-route", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dir := fs.String("fixture", "", "synthetic fixture workspace directory")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("%w: %v", errUsage, err)
	}
	if *dir == "" || fs.NArg() == 0 {
		return errUsage
	}
	cmd, rest := fs.Arg(0), fs.Args()[1:]
	ws, err := filepath.Abs(*dir)
	if err != nil {
		return err
	}
	if cmd == "init" {
		if len(rest) != 0 {
			return errUsage
		}
		return initFixture(ctx, ws, stdout)
	}
	sub := flag.NewFlagSet(cmd, flag.ContinueOnError)
	sub.SetOutput(io.Discard)
	episodes := sub.String("episodes", "", "episode selection, e.g. 19-39 or 19,20")
	planSHA := sub.String("plan-sha", "", "plan digest the owner reviewed")
	approver := sub.String("approver", "", "name of the approving reviewer")
	if err := sub.Parse(rest); err != nil || sub.NArg() != 0 {
		return errUsage
	}
	out := json.NewEncoder(stdout)
	out.SetIndent("", "  ")
	// Every argument is validated before anything is opened, so a usage
	// error never creates or touches a journal.
	var sel []int
	switch cmd {
	case "plan", "record", "legacy-status":
		if sel, err = parseEpisodes(*episodes); err != nil {
			return err
		}
	case "approve", "execute", "reconcile", "status":
	default:
		return errUsage
	}
	if cmd == "record" && *planSHA == "" {
		return fmt.Errorf("%w: record needs --plan-sha from a reviewed plan", errUsage)
	}
	if cmd == "approve" && (*planSHA == "" || *approver == "") {
		return fmt.Errorf("%w: approve needs --plan-sha and --approver", errUsage)
	}
	if cmd == "legacy-status" {
		// Reads only the stopped legacy journal: no route journal is
		// opened or created and no media-server state is touched.
		return legacyStatus(ctx, ws, sel, out)
	}
	env, err := openFixture(ctx, ws)
	if err != nil {
		return err
	}
	defer env.close()
	switch cmd {
	case "plan":
		plan, err := env.route.Plan(ctx, env.spec.Batch, sel)
		if err != nil {
			return err
		}
		return out.Encode(plan)
	case "record":
		if err := env.route.Record(ctx, env.spec.Batch, sel, *planSHA); err != nil {
			return err
		}
		return out.Encode(map[string]any{"recorded": *planSHA, "approved": false})
	case "approve":
		// Fixture approvals are labelled so they can never be mistaken
		// for an owner approval.
		by := "fixture:" + *approver
		if err := env.route.Approve(ctx, env.spec.Batch, *planSHA, by, now()); err != nil {
			return err
		}
		return out.Encode(map[string]any{"approved": *planSHA, "by": by})
	case "execute":
		reports, err := env.route.Execute(ctx, env.spec.Batch)
		if encErr := out.Encode(map[string]any{"items": reports}); err == nil {
			err = encErr
		}
		return err
	case "reconcile":
		reports, err := env.route.Reconcile(ctx, env.spec.Batch)
		if encErr := out.Encode(map[string]any{"items": reports}); err == nil {
			err = encErr
		}
		return err
	case "status":
		h, err := env.route.Health(ctx)
		if err != nil {
			return err
		}
		return out.Encode(h)
	}
	return errUsage
}

func parseEpisodes(v string) ([]int, error) {
	if v == "" {
		return nil, fmt.Errorf("%w: --episodes is required", errUsage)
	}
	var out []int
	for part := range strings.SplitSeq(v, ",") {
		lo, hi, isRange := strings.Cut(part, "-")
		a, err := strconv.Atoi(lo)
		if err != nil || a < 1 || a > 999 {
			return nil, fmt.Errorf("%w: bad episode %q", errUsage, part)
		}
		b := a
		if isRange {
			if b, err = strconv.Atoi(hi); err != nil || b < a || b > 999 {
				return nil, fmt.Errorf("%w: bad episode range %q", errUsage, part)
			}
		}
		for e := a; e <= b; e++ {
			out = append(out, e)
		}
	}
	return out, nil
}

// spec describes the synthetic workspace. It is created by init and may be
// edited by tests to change evidence between commands.
type spec struct {
	Synthetic bool   `json:"synthetic"`
	Batch     int64  `json:"batch"`
	Series    int64  `json:"series"`
	Season    int    `json:"season"`
	Receipt   string `json:"receipt"`
	Episodes  int    `json:"episodes"`
	Imported  int    `json:"imported"`
	Ambiguous []int  `json:"ambiguous"`
	Folder    string `json:"folder"`
	// ReceiptExportSHA256 pins state/receipts-export.json, the synthetic
	// storage ledger export. For a real export this digest would come from
	// an independently retained record; here init records it.
	ReceiptExportSHA256 string `json:"receipt_export_sha256"`
	// StorageIDs overrides a manifest storage ID (tests use it to change
	// evidence between commands).
	StorageIDs map[int]string `json:"storage_ids,omitempty"`
}

func (s spec) asset(e int) string { return fmt.Sprintf("s%02de%02d", s.Season, e) }
func (s spec) storage(e int) string {
	if id := s.StorageIDs[e]; id != "" {
		return id
	}
	return "file-" + s.asset(e)
}

type paths struct{ ws, source, legacy, route, state string }

func layout(ws string) paths {
	return paths{ws: ws, source: filepath.Join(ws, "virtual"), legacy: filepath.Join(ws, "library"),
		route: filepath.Join(ws, "route"), state: filepath.Join(ws, "state")}
}

func (s spec) resolver(p paths) fixtureResolver {
	out := fixtureResolver{}
	for e := 1; e <= s.Episodes; e++ {
		id := s.asset(e)
		out[id] = virtualimport.Source{AssetID: id, Generation: 1, StorageFileID: "file-" + id, MountID: "fixture-mount",
			Path: filepath.Join(p.source, id+".mkv"),
			Name: &virtualimport.PublicationName{Folder: s.Folder, Stem: fmt.Sprintf("Fixture Series - S%02dE%02d", s.Season, e)}}
	}
	return out
}

type fixtureResolver map[string]virtualimport.Source

func (r fixtureResolver) Resolve(_ context.Context, id string) (virtualimport.Source, error) {
	s, ok := r[id]
	if !ok {
		return virtualimport.Source{}, virtualimport.ErrAssetUnavailable
	}
	return s, nil
}

func (s spec) RouteEvidence(_ context.Context, batch int64) (virtualimport.RouteEvidence, error) {
	if batch != s.Batch {
		return virtualimport.RouteEvidence{}, virtualimport.ErrRouteEvidence
	}
	ev := virtualimport.RouteEvidence{Batch: s.Batch, Series: s.Series, Season: s.Season, SubmissionState: "accepted", Receipt: s.Receipt}
	for e := 1; e <= s.Episodes; e++ {
		ev.Manifest = append(ev.Manifest, virtualimport.RouteManifestEntry{AssetRef: s.asset(e) + "@1", StorageID: s.storage(e),
			Receipt: s.Receipt, Episodes: []int{e}, Imported: e <= s.Imported})
	}
	return ev, nil
}

// receiptExport renders the synthetic storage ledger: every file of the
// pack, present, bound to the accepted receipt.
func (s spec) receiptExport() ([]byte, string, error) {
	var entries []virtualimport.ReceiptRecord
	for e := 1; e <= s.Episodes; e++ {
		entries = append(entries, virtualimport.ReceiptRecord{StorageID: s.storage(e), Receipt: s.Receipt, State: virtualimport.ReceiptPresent})
	}
	return virtualimport.EncodeReceiptLedgerExport("synthetic-fixture", entries)
}

type libraries map[string]string

func (l libraries) LibraryID(local string) (string, bool) {
	for root, id := range l {
		if rel, err := filepath.Rel(root, local); err == nil && rel != "." && filepath.IsLocal(rel) {
			return id, true
		}
	}
	return "", false
}

// fixtureServer persists the synthetic media server between invocations.
type fixtureServer struct {
	Caps        silo.Capabilities
	Files       []silo.File
	NotifyCalls int
	FindCalls   int
}

func initFixture(ctx context.Context, ws string, stdout io.Writer) error {
	if err := os.Mkdir(ws, 0700); err != nil {
		return fmt.Errorf("fixture workspace must be a new directory: %w", err)
	}
	s := spec{Synthetic: true, Batch: 3, Series: 6560, Season: 1, Receipt: "fixture-receipt-batch-3",
		Episodes: 39, Imported: 17, Ambiguous: []int{18}, Folder: "Fixture Series (2024)/Season 01"}
	p := layout(ws)
	for _, d := range []string{p.source, p.legacy, p.route, p.state} {
		if err := os.Mkdir(d, 0700); err != nil {
			return err
		}
	}
	for e := 1; e <= s.Episodes; e++ {
		if err := os.WriteFile(filepath.Join(p.source, s.asset(e)+".mkv"), []byte("synthetic-"+s.asset(e)), 0600); err != nil {
			return err
		}
	}
	legacy, err := virtualimport.Open(ctx, filepath.Join(p.state, "legacy.sqlite"), p.legacy, []string{p.source}, s.resolver(p))
	if err != nil {
		return err
	}
	srv := &silo.Fixture{Caps: silo.Capabilities{Autoscan: true, Catalog: true}, UniqueIDs: true}
	c, err := virtualimport.NewCoordinator(legacy, srv)
	if err == nil {
		for e := 1; e <= s.Imported && err == nil; e++ {
			err = c.Publish(ctx, s.asset(e)+"@1")
		}
		// The ambiguous episodes are published and notified in the legacy
		// tree but never confirmed, while the ledger says not imported.
		for _, e := range s.Ambiguous {
			if err == nil {
				err = c.Publish(ctx, s.asset(e)+"@1")
			}
			if err == nil {
				err = c.Notify(ctx, s.asset(e)+"@1")
			}
		}
	}
	if closeErr := legacy.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	export, sum, err := s.receiptExport()
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(p.state, "receipts-export.json"), export, 0600); err != nil {
		return err
	}
	s.ReceiptExportSHA256 = sum
	if err := writeJSON(filepath.Join(ws, "fixture.json"), s); err != nil {
		return err
	}
	// The route's media server starts empty: legacy catalog rows belong
	// to the legacy library view only.
	if err := writeJSON(filepath.Join(p.state, "silo.json"), fixtureServer{Caps: srv.Caps}); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(ws, marker), []byte("synthetic fixture only; never live data\n"), 0600); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "synthetic fixture workspace ready: %d episodes, E01-E%02d imported, E%v ambiguous\n",
		s.Episodes, s.Imported, s.Ambiguous)
	return err
}

type fixtureEnv struct {
	loaded fixtureServer
	spec   spec
	route  *virtualimport.BatchRoute
	legacy *virtualimport.LegacyJournalReader
	server *silo.Fixture
	silo   string
}

// loadWorkspace validates a workspace without writing anything: the init
// marker, a strictly decoded synthetic spec, and the canonical path.
func loadWorkspace(ws string) (string, spec, error) {
	var s spec
	// Canonicalize once so the library map and the route's own canonical
	// roots agree on every path.
	ws, err := filepath.EvalSymlinks(ws)
	if err != nil {
		return "", s, err
	}
	// Only a workspace this command created is accepted.
	if info, err := os.Lstat(filepath.Join(ws, marker)); err != nil || !info.Mode().IsRegular() {
		return "", s, fmt.Errorf("%s is not a synthetic fixture workspace created by init", ws)
	}
	if err := readJSON(filepath.Join(ws, "fixture.json"), &s); err != nil {
		return "", s, fmt.Errorf("fixture.json: %w", err)
	}
	if !s.Synthetic || s.Episodes < 1 || s.Episodes > 999 || s.Season < 1 || s.Receipt == "" || s.Folder == "" {
		return "", s, errors.New("fixture.json does not describe a synthetic fixture")
	}
	return ws, s, nil
}

func legacyStatus(ctx context.Context, ws string, episodes []int, out *json.Encoder) error {
	ws, s, err := loadWorkspace(ws)
	if err != nil {
		return err
	}
	p := layout(ws)
	reader, err := virtualimport.OpenLegacyJournalReader(filepath.Join(p.state, "legacy.sqlite"), p.legacy)
	if err != nil {
		return err
	}
	defer reader.Close()
	var report []virtualimport.LegacyAssetEvidence
	for _, e := range episodes {
		if e > s.Episodes {
			return virtualimport.ErrRouteEvidence
		}
		ev, err := reader.Describe(ctx, s.asset(e))
		if err != nil {
			return err
		}
		report = append(report, ev)
	}
	return out.Encode(map[string]any{"assets": report})
}

func openFixture(ctx context.Context, ws string) (*fixtureEnv, error) {
	ws, s, err := loadWorkspace(ws)
	if err != nil {
		return nil, err
	}
	p := layout(ws)
	var state fixtureServer
	if err := readJSON(filepath.Join(p.state, "silo.json"), &state); err != nil {
		return nil, fmt.Errorf("silo.json: %w", err)
	}
	export, err := virtualimport.OpenReceiptLedgerExport(filepath.Join(p.state, "receipts-export.json"), s.ReceiptExportSHA256)
	if err != nil {
		return nil, err
	}
	env := &fixtureEnv{spec: s, loaded: state, silo: filepath.Join(p.state, "silo.json"),
		server: &silo.Fixture{Caps: state.Caps, Files: slices.Clone(state.Files), NotifyCalls: state.NotifyCalls, FindCalls: state.FindCalls, UniqueIDs: true}}
	if env.legacy, err = virtualimport.OpenLegacyJournalReader(filepath.Join(p.state, "legacy.sqlite"), p.legacy); err != nil {
		return nil, err
	}
	env.route, err = virtualimport.OpenBatchRoute(ctx, virtualimport.RouteConfig{
		JournalPath: filepath.Join(p.state, "route.sqlite"), RouteRoot: p.route, LegacyRoot: p.legacy,
		SourceRoots: []string{p.source}, Resolver: s.resolver(p), Evidence: s, Legacy: env.legacy,
		Receipts:  virtualimport.CheckedReceiptLedger{Source: export},
		Libraries: libraries{p.legacy: "fixture-tv", p.route: "fixture-tv"}, Server: env.server})
	if err != nil {
		env.legacy.Close()
		return nil, err
	}
	return env, nil
}

func (e *fixtureEnv) close() {
	_ = e.route.Close()
	e.legacy.Close()
	now := fixtureServer{Caps: e.server.Caps, Files: e.server.Files, NotifyCalls: e.server.NotifyCalls, FindCalls: e.server.FindCalls}
	// Persist the synthetic server only when a command changed it, so a
	// refused command leaves the workspace byte-identical.
	if !reflect.DeepEqual(now, e.loaded) {
		_ = writeJSON(e.silo, now)
	}
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// readJSON decodes a bounded regular file strictly: no symlink, no unknown
// field and no trailing content.
func readJSON(path string, v any) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > 4<<20 {
		return errors.New("not a regular file within the size limit")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return errors.New("unexpected trailing content")
	}
	return nil
}
