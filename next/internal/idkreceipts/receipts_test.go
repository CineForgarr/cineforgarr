package idkreceipts

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/cineforgarr/cineforgarr/next/internal/infinidysk"
	"github.com/cineforgarr/cineforgarr/next/internal/virtualimport"
)

const (
	receiptA = "6f1c2b9e-1d4a-4c55-9a3e-0f2b7c1d8e01"
	receiptB = "0a9b8c7d-6e5f-4a3b-8c2d-1e0f9a8b7c6d"
)

type historyFixture struct {
	slots map[string]infinidysk.HistorySlot
	err   error
	calls int
}

func (h *historyFixture) HistoryByID(_ context.Context, id string) (infinidysk.HistorySlot, bool, error) {
	h.calls++
	if h.err != nil {
		return infinidysk.HistorySlot{}, false, h.err
	}
	s, ok := h.slots[id]
	return s, ok, nil
}

type listerFixture struct {
	files map[string][]string
	err   error
}

func (l listerFixture) List(_ context.Context, storage string) ([]string, error) {
	return l.files[storage], l.err
}

func TestDerivedReceiptsBindsOnlyFromInfiniDyskEvidence(t *testing.T) {
	ctx := context.Background()
	history := &historyFixture{slots: map[string]infinidysk.HistorySlot{
		receiptA: {ID: receiptA, Status: "Completed", Storage: "/storage/job-a"},
		receiptB: {ID: receiptB, Status: "Completed", Storage: "/storage/job-b"},
	}}
	storage := listerFixture{files: map[string][]string{
		"/storage/job-a": {"Show.S01E19.mkv", "Season/Show.S01E20.mkv"},
		"/storage/job-b": {"Other.mkv"},
	}}
	d := DerivedReceipts{History: history, Storage: storage, Candidates: []string{receiptA}}
	ledger := virtualimport.CheckedReceiptLedger{Source: d}

	if got, err := ledger.FileReceipt(ctx, infinidysk.AssetID(receiptA, "Season/Show.S01E20.mkv")); got != receiptA || err != nil {
		t.Fatalf("own file: %q %v", got, err)
	}
	for name, id := range map[string]string{
		"file_of_another_job":   infinidysk.AssetID(receiptB, "Other.mkv"),
		"never_materialized":    infinidysk.AssetID(receiptA, "Show.S01E21.mkv"),
		"other_id_scheme":       "file-s01e19",
		"receipt_relabelled_id": infinidysk.AssetID(receiptB, "Show.S01E19.mkv"),
	} {
		if got, err := ledger.FileReceipt(ctx, id); got != "" || err != nil {
			t.Fatalf("%s: %q %v", name, got, err)
		}
	}
	// A foreign ID scheme is refused without asking InfiniDysk at all.
	before := history.calls
	if got, err := ledger.FileReceipt(ctx, "file-s01e20"); got != "" || err != nil || history.calls != before {
		t.Fatalf("foreign scheme: %q %v, %d history calls", got, err, history.calls-before)
	}

	outage := errors.New("fixture history timeout")
	for _, tc := range []struct {
		name string
		d    DerivedReceipts
		want error
	}{
		{"history_outage", DerivedReceipts{History: &historyFixture{err: outage}, Storage: storage, Candidates: []string{receiptA}}, outage},
		{"listing_outage", DerivedReceipts{History: history, Storage: listerFixture{err: outage}, Candidates: []string{receiptA}}, outage},
		{"folder_gone", DerivedReceipts{History: &historyFixture{slots: map[string]infinidysk.HistorySlot{
			receiptA: {ID: receiptA, Status: "Failed", FailMessage: infinidysk.FolderGone}}}, Storage: storage, Candidates: []string{receiptA}}, ErrBindingUnverifiable},
		{"history_echoes_other_job", DerivedReceipts{History: &historyFixture{slots: map[string]infinidysk.HistorySlot{
			receiptA: {ID: receiptB, Status: "Completed", Storage: "/storage/job-a"}}}, Storage: storage, Candidates: []string{receiptA}}, virtualimport.ErrReceiptLedgerContract},
		{"escaping_listing", DerivedReceipts{History: history, Storage: listerFixture{files: map[string][]string{
			"/storage/job-a": {"../job-b/Other.mkv"}}}, Candidates: []string{receiptA}}, virtualimport.ErrReceiptLedgerContract},
		{"absolute_listing", DerivedReceipts{History: history, Storage: listerFixture{files: map[string][]string{
			"/storage/job-a": {"/storage/job-b/Other.mkv"}}}, Candidates: []string{receiptA}}, virtualimport.ErrReceiptLedgerContract},
		{"candidate_not_a_receipt", DerivedReceipts{History: history, Storage: storage, Candidates: []string{"batch-3"}}, virtualimport.ErrReceiptLedgerContract},
		{"no_candidates", DerivedReceipts{History: history, Storage: storage}, virtualimport.ErrReceiptLedgerContract},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := virtualimport.CheckedReceiptLedger{Source: tc.d}.FileReceipt(ctx, infinidysk.AssetID(receiptA, "Show.S01E19.mkv"))
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v want %v", err, tc.want)
			}
		})
	}
	// Incomplete or pruned jobs give no evidence: unknown, not an error.
	for _, st := range []infinidysk.HistorySlot{{ID: receiptA, Status: "Downloading", Storage: "/storage/job-a"}} {
		d := DerivedReceipts{History: &historyFixture{slots: map[string]infinidysk.HistorySlot{receiptA: st}}, Storage: storage, Candidates: []string{receiptA}}
		if got, err := (virtualimport.CheckedReceiptLedger{Source: d}).FileReceipt(ctx, infinidysk.AssetID(receiptA, "Show.S01E19.mkv")); got != "" || err != nil {
			t.Fatalf("incomplete job: %q %v", got, err)
		}
	}
	pruned := DerivedReceipts{History: &historyFixture{slots: map[string]infinidysk.HistorySlot{}}, Storage: storage, Candidates: []string{receiptA}}
	if got, err := (virtualimport.CheckedReceiptLedger{Source: pruned}).FileReceipt(ctx, infinidysk.AssetID(receiptA, "Show.S01E19.mkv")); got != "" || err != nil {
		t.Fatalf("pruned history: %q %v", got, err)
	}
}

// Ambiguous job identities and unnormalized listing paths must fail closed:
// a listing that is not a set of clean, relative file paths inside the job
// folder is a contract error, never a match, and a receipt is only trusted
// when InfiniDysk echoes it byte for byte.
func TestDerivedReceiptsFailsClosedOnAmbiguousIdentityAndPaths(t *testing.T) {
	ctx := context.Background()
	completed := func(id string) *historyFixture {
		return &historyFixture{slots: map[string]infinidysk.HistorySlot{id: {ID: id, Status: "Completed", Storage: "/storage/job-a"}}}
	}
	for _, rel := range []string{".", "./Show.S01E19.mkv", "Season//Show.S01E20.mkv", "Season/", "Season/../Show.S01E19.mkv", "..", ""} {
		d := DerivedReceipts{History: completed(receiptA), Storage: listerFixture{files: map[string][]string{
			"/storage/job-a": {rel, "Show.S01E19.mkv"}}}, Candidates: []string{receiptA}}
		if _, err := d.LookupReceipt(ctx, infinidysk.AssetID(receiptA, "Show.S01E19.mkv")); !errors.Is(err, virtualimport.ErrReceiptLedgerContract) {
			t.Errorf("listing entry %q: %v", rel, err)
		}
	}

	// InfiniDysk echoing the receipt in another case is not the same
	// identity: the derived IDs differ, so trusting it could bind a file to
	// a receipt the ledger never recorded.
	upper := strings.ToUpper(receiptA)
	echo := &historyFixture{slots: map[string]infinidysk.HistorySlot{upper: {ID: receiptA, Status: "Completed", Storage: "/storage/job-a"}}}
	d := DerivedReceipts{History: echo, Storage: listerFixture{files: map[string][]string{"/storage/job-a": {"Show.S01E19.mkv"}}}, Candidates: []string{upper}}
	if _, err := d.LookupReceipt(ctx, infinidysk.AssetID(receiptA, "Show.S01E19.mkv")); !errors.Is(err, virtualimport.ErrReceiptLedgerContract) {
		t.Errorf("case-variant echo: %v", err)
	}

	// Two candidate jobs listing the same relative path still bind each ID
	// to exactly one receipt, because the receipt is part of the ID.
	both := &historyFixture{slots: map[string]infinidysk.HistorySlot{
		receiptA: {ID: receiptA, Status: "Completed", Storage: "/storage/job-a"},
		receiptB: {ID: receiptB, Status: "Completed", Storage: "/storage/job-b"},
	}}
	same := listerFixture{files: map[string][]string{"/storage/job-a": {"Show.S01E19.mkv"}, "/storage/job-b": {"Show.S01E19.mkv"}}}
	for _, want := range []string{receiptA, receiptB} {
		d := DerivedReceipts{History: both, Storage: same, Candidates: []string{receiptA, receiptB}}
		rec, err := d.LookupReceipt(ctx, infinidysk.AssetID(want, "Show.S01E19.mkv"))
		if err != nil || rec.Receipt != want {
			t.Errorf("shared path for %s: %+v %v", want, rec, err)
		}
	}

	// A Unicode-normalization variant of the name derives a different ID:
	// unknown, never a match for the other form.
	nfc, nfd := "Café.S01E19.mkv", "Café.S01E19.mkv"
	d = DerivedReceipts{History: completed(receiptA), Storage: listerFixture{files: map[string][]string{"/storage/job-a": {nfd}}}, Candidates: []string{receiptA}}
	if _, err := d.LookupReceipt(ctx, infinidysk.AssetID(receiptA, nfc)); !errors.Is(err, virtualimport.ErrReceiptUnknown) {
		t.Errorf("normalization variant matched: %v", err)
	}
}
