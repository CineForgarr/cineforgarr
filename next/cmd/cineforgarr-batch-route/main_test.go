package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/virtualimport"
)

var fixedNow = func() time.Time { return time.Unix(1_800_000_000, 0) }

func cli(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := run(context.Background(), args, &out, fixedNow)
	return out.String(), err
}

func mustCLI(t *testing.T, args ...string) string {
	t.Helper()
	out, err := cli(t, args...)
	if err != nil {
		t.Fatalf("%v: %v", args, err)
	}
	return out
}

func newWorkspace(t *testing.T) string {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ws := filepath.Join(base, "fixture")
	mustCLI(t, "--fixture", ws, "init")
	return ws
}

func planSHA(t *testing.T, ws, episodes string) virtualimport.RoutePlan {
	t.Helper()
	var plan virtualimport.RoutePlan
	if err := json.Unmarshal([]byte(mustCLI(t, "--fixture", ws, "plan", "--episodes", episodes)), &plan); err != nil {
		t.Fatal(err)
	}
	return plan
}

func editSpec(t *testing.T, ws string, fn func(*spec)) {
	t.Helper()
	var s spec
	if err := readJSON(filepath.Join(ws, "fixture.json"), &s); err != nil {
		t.Fatal(err)
	}
	fn(&s)
	if err := writeJSON(filepath.Join(ws, "fixture.json"), s); err != nil {
		t.Fatal(err)
	}
}

// rewriteExport replaces the synthetic storage ledger export and re-pins
// its digest, as an owner re-export with a new retained digest would.
func rewriteExport(t *testing.T, ws string, edit func([]virtualimport.ReceiptRecord)) {
	t.Helper()
	var s spec
	if err := readJSON(filepath.Join(ws, "fixture.json"), &s); err != nil {
		t.Fatal(err)
	}
	var entries []virtualimport.ReceiptRecord
	for e := 1; e <= s.Episodes; e++ {
		entries = append(entries, virtualimport.ReceiptRecord{StorageID: s.storage(e), Receipt: s.Receipt, State: virtualimport.ReceiptPresent})
	}
	edit(entries)
	data, sum, err := virtualimport.EncodeReceiptLedgerExport("synthetic-fixture", entries)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "state", "receipts-export.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	editSpec(t, ws, func(s *spec) { s.ReceiptExportSHA256 = sum })
}

func serverState(t *testing.T, ws string) fixtureServer {
	t.Helper()
	var s fixtureServer
	if err := readJSON(filepath.Join(ws, "state", "silo.json"), &s); err != nil {
		t.Fatal(err)
	}
	return s
}

// Live activation is refused before anything is read, created or
// contacted, whatever else the arguments say.
func TestLiveActivationAlwaysRefused(t *testing.T) {
	base := t.TempDir()
	ws := filepath.Join(base, "would-be-live")
	for _, args := range [][]string{
		{"--live"},
		{"--live", "execute"},
		{"-live", "approve", "--plan-sha", "x", "--approver", "owner"},
		{"--live=false", "plan", "--episodes", "19-39"},
		{"--fixture", ws, "--live", "execute"},
		{"--fixture", ws, "execute", "--live"},
		{"--fixture", ws, "init", "-live=true"},
	} {
		out, err := cli(t, args...)
		if !errors.Is(err, errLiveRefused) || out != "" {
			t.Fatalf("%v: %q %v", args, out, err)
		}
		for _, gate := range []string{"owner approval", "receipt ledger", "Silo review", "E18"} {
			if !strings.Contains(err.Error(), gate) {
				t.Fatalf("refusal omits gate %q: %v", gate, err)
			}
		}
	}
	if entries, _ := os.ReadDir(base); len(entries) != 0 {
		t.Fatal("a refused live request touched the filesystem")
	}
}

func TestUsageAndWorkspaceGuards(t *testing.T) {
	ws := newWorkspace(t)
	for _, args := range [][]string{
		{},
		{"plan", "--episodes", "19-39"},
		{"--fixture", ws},
		{"--fixture", ws, "plan"},
		{"--fixture", ws, "plan", "--episodes", "39-19"},
		{"--fixture", ws, "plan", "--episodes", "x"},
		{"--fixture", ws, "record", "--episodes", "19-39"},
		{"--fixture", ws, "approve", "--plan-sha", "abc"},
		{"--fixture", ws, "unknown"},
		{"--fixture", ws, "execute", "extra"},
	} {
		if _, err := cli(t, args...); !errors.Is(err, errUsage) {
			t.Fatalf("%v: %v", args, err)
		}
	}
	// init never reuses a directory; other commands need init's marker.
	if _, err := cli(t, "--fixture", ws, "init"); err == nil {
		t.Fatal("init reused an existing workspace")
	}
	plain := t.TempDir()
	if _, err := cli(t, "--fixture", plain, "status"); err == nil || !strings.Contains(err.Error(), "not a synthetic fixture") {
		t.Fatalf("unmarked directory accepted: %v", err)
	}
	if entries, _ := os.ReadDir(plain); len(entries) != 0 {
		t.Fatal("refused workspace was written")
	}
}

func TestFixtureRouteEndToEnd(t *testing.T) {
	ws := newWorkspace(t)
	legacyBefore, err := os.ReadFile(filepath.Join(ws, "state", "legacy.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	plan := planSHA(t, ws, "19-39")
	if len(plan.Items) != 21 || len(plan.Held) != 18 || plan.SHA256 == "" || plan.MediaLibrary != "fixture-tv" {
		t.Fatalf("plan: %d items %d held", len(plan.Items), len(plan.Held))
	}
	if again := planSHA(t, ws, "19,20-39"); again.SHA256 != plan.SHA256 {
		t.Fatal("plan digest depends on selection spelling")
	}
	if _, err := cli(t, "--fixture", ws, "record", "--episodes", "19-39", "--plan-sha", "0000"); !errors.Is(err, virtualimport.ErrRouteEvidenceChanged) {
		t.Fatalf("recorded an unreviewed digest: %v", err)
	}
	mustCLI(t, "--fixture", ws, "record", "--episodes", "19-39", "--plan-sha", plan.SHA256)
	if _, err := cli(t, "--fixture", ws, "execute"); !errors.Is(err, virtualimport.ErrRouteNotApproved) {
		t.Fatalf("executed before approval: %v", err)
	}
	if _, err := cli(t, "--fixture", ws, "reconcile"); !errors.Is(err, virtualimport.ErrRouteNotApproved) {
		t.Fatalf("reconciled before approval: %v", err)
	}
	if _, err := cli(t, "--fixture", ws, "approve", "--plan-sha", strings.Repeat("0", 64), "--approver", "reviewer"); !errors.Is(err, virtualimport.ErrRouteNotApproved) {
		t.Fatalf("approved a digest that was never recorded: %v", err)
	}
	if links, _ := filepath.Glob(filepath.Join(ws, "route", "*")); len(links) != 0 || serverState(t, ws).NotifyCalls != 0 {
		t.Fatal("published before approval")
	}
	out := mustCLI(t, "--fixture", ws, "approve", "--plan-sha", plan.SHA256, "--approver", "reviewer")
	if !strings.Contains(out, `"fixture:reviewer"`) {
		t.Fatalf("fixture approval not labelled: %s", out)
	}

	var exec struct {
		Items []virtualimport.RouteItemReport
	}
	if err := json.Unmarshal([]byte(mustCLI(t, "--fixture", ws, "execute")), &exec); err != nil {
		t.Fatal(err)
	}
	if len(exec.Items) != 21 || exec.Items[0].AssetRef != "s01e19@1" || exec.Items[20].AssetRef != "s01e39@1" {
		t.Fatalf("execute: %+v", exec.Items)
	}
	for _, it := range exec.Items {
		if it.State != "notified" || !strings.HasPrefix(it.LibraryPath, filepath.Join(ws, "route")+string(os.PathSeparator)) {
			t.Fatalf("item %+v", it)
		}
	}
	var rec struct {
		Items []virtualimport.RouteReconcileReport
	}
	if err := json.Unmarshal([]byte(mustCLI(t, "--fixture", ws, "reconcile")), &rec); err != nil {
		t.Fatal(err)
	}
	for _, it := range rec.Items {
		if it.State != "confirmed" || it.FileID == "" {
			t.Fatalf("reconcile %+v", it)
		}
	}
	var health virtualimport.PublicationHealth
	if err := json.Unmarshal([]byte(mustCLI(t, "--fixture", ws, "status")), &health); err != nil {
		t.Fatal(err)
	}
	if health.Published != 21 || health.Healthy != 21 || len(health.Findings) != 0 {
		t.Fatalf("status %+v", health)
	}
	// Repeats across separate invocations never notify again.
	state := serverState(t, ws)
	mustCLI(t, "--fixture", ws, "execute")
	mustCLI(t, "--fixture", ws, "reconcile")
	if after := serverState(t, ws); state.NotifyCalls != 21 || after.NotifyCalls != 21 || after.FindCalls != state.FindCalls {
		t.Fatalf("server calls before %+v after %+v", state, after)
	}
	legacyAfter, err := os.ReadFile(filepath.Join(ws, "state", "legacy.sqlite"))
	if err != nil || !bytes.Equal(legacyBefore, legacyAfter) {
		t.Fatal("legacy journal changed")
	}
}

func TestFixtureRouteRefusals(t *testing.T) {
	t.Run("e18_never_routed", func(t *testing.T) {
		ws := newWorkspace(t)
		for _, sel := range []string{"18", "18-39", "17-19"} {
			if _, err := cli(t, "--fixture", ws, "plan", "--episodes", sel); !errors.Is(err, virtualimport.ErrRouteProtected) {
				t.Fatalf("%s: %v", sel, err)
			}
		}
	})
	t.Run("storage_receipt_mismatch", func(t *testing.T) {
		ws := newWorkspace(t)
		rewriteExport(t, ws, func(e []virtualimport.ReceiptRecord) { e[29].Receipt = "fixture-receipt-other" })
		if _, err := cli(t, "--fixture", ws, "plan", "--episodes", "19-39"); !errors.Is(err, virtualimport.ErrRouteReceipt) {
			t.Fatal(err)
		}
	})
	// A held file's storage record changes in both ledgers: only the plan
	// digest differs from what was reviewed.
	setStorage := func(t *testing.T, ws string, ids map[int]string) {
		editSpec(t, ws, func(s *spec) { s.StorageIDs = ids })
		rewriteExport(t, ws, func([]virtualimport.ReceiptRecord) {})
	}
	stale := map[int]string{2: "file-s01e02-v2"}
	t.Run("stale_digest_at_record", func(t *testing.T) {
		ws := newWorkspace(t)
		plan := planSHA(t, ws, "19-39")
		setStorage(t, ws, stale)
		if _, err := cli(t, "--fixture", ws, "record", "--episodes", "19-39", "--plan-sha", plan.SHA256); !errors.Is(err, virtualimport.ErrRouteEvidenceChanged) {
			t.Fatal(err)
		}
	})
	t.Run("stale_digest_at_approval_and_execution", func(t *testing.T) {
		ws := newWorkspace(t)
		plan := planSHA(t, ws, "19-39")
		mustCLI(t, "--fixture", ws, "record", "--episodes", "19-39", "--plan-sha", plan.SHA256)
		setStorage(t, ws, stale)
		if _, err := cli(t, "--fixture", ws, "approve", "--plan-sha", plan.SHA256, "--approver", "reviewer"); !errors.Is(err, virtualimport.ErrRouteEvidenceChanged) {
			t.Fatal(err)
		}
		setStorage(t, ws, nil)
		mustCLI(t, "--fixture", ws, "approve", "--plan-sha", plan.SHA256, "--approver", "reviewer")
		setStorage(t, ws, stale)
		if _, err := cli(t, "--fixture", ws, "execute"); !errors.Is(err, virtualimport.ErrRouteEvidenceChanged) {
			t.Fatal(err)
		}
		if links, _ := filepath.Glob(filepath.Join(ws, "route", "*")); len(links) != 0 {
			t.Fatal("stale evidence published")
		}
	})
	t.Run("non_synthetic_spec", func(t *testing.T) {
		ws := newWorkspace(t)
		editSpec(t, ws, func(s *spec) { s.Synthetic = false })
		if _, err := cli(t, "--fixture", ws, "status"); err == nil {
			t.Fatal("non-synthetic spec accepted")
		}
	})
}

// snapshot maps every workspace path to its content or link target.
// Route-journal files are listed separately because opening a route may
// create its own empty journal; everything else must stay byte-identical.
func snapshot(t *testing.T, ws string, skipRouteJournal bool) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(ws, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(ws, p)
		if skipRouteJournal && strings.HasPrefix(rel, filepath.Join("state", "route.sqlite")) {
			return nil
		}
		switch {
		case d.Type()&os.ModeSymlink != 0:
			target, err := os.Readlink(p)
			out[rel] = "link:" + target
			return err
		case d.IsDir():
			out[rel] = "dir"
		default:
			b, err := os.ReadFile(p)
			out[rel] = "file:" + digestOf(b)
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func digestOf(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

func sameTree(t *testing.T, label string, before, after map[string]string) {
	t.Helper()
	if len(before) != len(after) {
		t.Fatalf("%s: workspace entries %d -> %d", label, len(before), len(after))
	}
	for k, v := range before {
		if after[k] != v {
			t.Fatalf("%s: %s changed", label, k)
		}
	}
}

// Malformed or tampered inputs are refused before any journal is opened,
// and the whole workspace stays byte-identical.
func TestMalformedInputsAreRefusedWithoutWrites(t *testing.T) {
	type tamper func(t *testing.T, ws string)
	writeFile := func(rel, content string) tamper {
		return func(t *testing.T, ws string) {
			if err := os.WriteFile(filepath.Join(ws, rel), []byte(content), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	appendTo := func(rel, content string) tamper {
		return func(t *testing.T, ws string) {
			f, err := os.OpenFile(filepath.Join(ws, rel), os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if _, err := f.WriteString(content); err != nil {
				t.Fatal(err)
			}
		}
	}
	symlinkCopy := func(rel string) tamper {
		return func(t *testing.T, ws string) {
			p := filepath.Join(ws, rel)
			b, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p+".copy", b, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(p+".copy", p); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, fn := range map[string]tamper{
		"spec_truncated":          writeFile("fixture.json", `{"synthetic":true,"batch":3`),
		"spec_unknown_field":      appendTo("fixture.json", ""), // replaced below
		"spec_trailing_content":   appendTo("fixture.json", "{}"),
		"spec_symlink":            symlinkCopy("fixture.json"),
		"spec_not_synthetic":      writeFile("fixture.json", `{"synthetic":false,"batch":3,"series":1,"season":1,"receipt":"r","episodes":39,"imported":17,"ambiguous":[18],"folder":"f","receipt_export_sha256":"x"}`),
		"silo_state_corrupt":      writeFile("state/silo.json", "{not json"),
		"export_edited":           appendTo("state/receipts-export.json", " "),
		"export_symlink":          symlinkCopy("state/receipts-export.json"),
		"export_missing_receipts": writeFile("state/receipts-export.json", `{"format":"cineforgarr-storage-receipt-export","version":1,"source":"x","entries":[]}`),
		"marker_is_directory": func(t *testing.T, ws string) {
			if err := os.Remove(filepath.Join(ws, marker)); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(ws, marker), 0700); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			ws := newWorkspace(t)
			if name == "spec_unknown_field" {
				editSpec(t, ws, func(*spec) {})
				b, err := os.ReadFile(filepath.Join(ws, "fixture.json"))
				if err != nil {
					t.Fatal(err)
				}
				fn = writeFile("fixture.json", strings.Replace(string(b), "{", `{"live":true,`, 1))
			}
			fn(t, ws)
			before := snapshot(t, ws, false)
			for _, args := range [][]string{
				{"plan", "--episodes", "19-39"},
				{"execute"},
				{"approve", "--plan-sha", strings.Repeat("a", 64), "--approver", "reviewer"},
			} {
				if _, err := cli(t, append([]string{"--fixture", ws}, args...)...); err == nil {
					t.Fatalf("%v accepted a tampered workspace", args)
				}
			}
			sameTree(t, name, before, snapshot(t, ws, false))
		})
	}
	t.Run("malformed_selections", func(t *testing.T) {
		ws := newWorkspace(t)
		before := snapshot(t, ws, false)
		for _, sel := range []string{"0", "19-", "-3", "a-b", "40-1000", "19,,20", "39-19"} {
			if _, err := cli(t, "--fixture", ws, "plan", "--episodes", sel); !errors.Is(err, errUsage) {
				t.Fatalf("%q: %v", sel, err)
			}
		}
		sameTree(t, "selections", before, snapshot(t, ws, false))
	})
}

// Refusals that happen after the route opens change nothing outside the
// route's own journal: not the route root, the legacy tree or journal, the
// receipt export or the media-server state.
func TestRefusedRouteCommandsChangeNothing(t *testing.T) {
	ws := newWorkspace(t)
	mustCLI(t, "--fixture", ws, "status") // creates the empty route journal
	before := snapshot(t, ws, true)
	for _, tc := range []struct {
		args []string
		want error
	}{
		{[]string{"plan", "--episodes", "18-39"}, virtualimport.ErrRouteProtected},
		{[]string{"plan", "--episodes", "19-40"}, virtualimport.ErrRouteEvidence},
		{[]string{"record", "--episodes", "19-39", "--plan-sha", strings.Repeat("b", 64)}, virtualimport.ErrRouteEvidenceChanged},
		{[]string{"approve", "--plan-sha", strings.Repeat("b", 64), "--approver", "reviewer"}, virtualimport.ErrRouteNotApproved},
		{[]string{"execute"}, virtualimport.ErrRouteNotApproved},
		{[]string{"reconcile"}, virtualimport.ErrRouteNotApproved},
	} {
		if _, err := cli(t, append([]string{"--fixture", ws}, tc.args...)...); !errors.Is(err, tc.want) {
			t.Fatalf("%v: %v", tc.args, err)
		}
	}
	sameTree(t, "refusals", before, snapshot(t, ws, true))

	t.Run("corrupt_route_journal", func(t *testing.T) {
		ws := newWorkspace(t)
		if err := os.WriteFile(filepath.Join(ws, "state", "route.sqlite"), []byte("not a database"), 0600); err != nil {
			t.Fatal(err)
		}
		before := snapshot(t, ws, true)
		if _, err := cli(t, "--fixture", ws, "execute"); err == nil {
			t.Fatal("ran on a corrupt route journal")
		}
		sameTree(t, "corrupt journal", before, snapshot(t, ws, true))
	})
}

func TestLegacyStatusIsReadOnly(t *testing.T) {
	ws := newWorkspace(t)
	before := snapshot(t, ws, false)
	var out struct {
		Assets []virtualimport.LegacyAssetEvidence
	}
	if err := json.Unmarshal([]byte(mustCLI(t, "--fixture", ws, "legacy-status", "--episodes", "17-19")), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Assets) != 3 {
		t.Fatalf("%+v", out)
	}
	e17, e18, e19 := out.Assets[0], out.Assets[1], out.Assets[2]
	if len(e18.Generations) != 1 || e18.Generations[0].Notification != "delivered" || e18.Generations[0].Confirmed || !e18.Pending {
		t.Fatalf("E18: %+v", e18)
	}
	if len(e17.Generations) != 1 || e17.Generations[0].State != "published" {
		t.Fatalf("E17: %+v", e17)
	}
	if len(e19.Generations) != 0 || e19.Pending {
		t.Fatalf("E19: %+v", e19)
	}
	if _, err := cli(t, "--fixture", ws, "legacy-status", "--episodes", "40"); !errors.Is(err, virtualimport.ErrRouteEvidence) {
		t.Fatalf("outside the manifest: %v", err)
	}
	if _, err := cli(t, "--fixture", ws, "legacy-status"); !errors.Is(err, errUsage) {
		t.Fatalf("no selection: %v", err)
	}
	// No route journal is created and nothing else changes.
	sameTree(t, "legacy-status", before, snapshot(t, ws, false))
}

// Every step is safe to repeat across separate invocations (restarts).
func TestCommandsAreIdempotentAcrossRestarts(t *testing.T) {
	ws := newWorkspace(t)
	plan := planSHA(t, ws, "19-39")
	for range 2 {
		mustCLI(t, "--fixture", ws, "record", "--episodes", "19-39", "--plan-sha", plan.SHA256)
	}
	other := planSHA(t, ws, "20-39")
	if _, err := cli(t, "--fixture", ws, "record", "--episodes", "20-39", "--plan-sha", other.SHA256); !errors.Is(err, virtualimport.ErrRouteConflict) {
		t.Fatalf("second plan: %v", err)
	}
	for range 2 {
		mustCLI(t, "--fixture", ws, "approve", "--plan-sha", plan.SHA256, "--approver", "reviewer")
	}
	for range 2 {
		mustCLI(t, "--fixture", ws, "execute")
		mustCLI(t, "--fixture", ws, "reconcile")
	}
	if s := serverState(t, ws); s.NotifyCalls != 21 {
		t.Fatalf("notifications: %d", s.NotifyCalls)
	}
	stable := snapshot(t, ws, true)
	mustCLI(t, "--fixture", ws, "execute")
	mustCLI(t, "--fixture", ws, "reconcile")
	mustCLI(t, "--fixture", ws, "status")
	sameTree(t, "completed route repeat", stable, snapshot(t, ws, true))
}
