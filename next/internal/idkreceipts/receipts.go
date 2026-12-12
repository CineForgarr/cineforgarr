// Package idkreceipts re-derives which InfiniDysk receipt materialized a
// storage file, from InfiniDysk evidence only. It is separate from the
// infinidysk adapter so that virtualimport's tests can keep using the
// adapter without an import cycle.
package idkreceipts

import (
	"context"
	"errors"
	"path"
	"strings"

	"github.com/cineforgarr/cineforgarr/next/internal/infinidysk"
	"github.com/cineforgarr/cineforgarr/next/internal/virtualimport"
)

// JobHistory is the read-only part of the SAB-compatible API used here:
// one exact history row by receipt. *infinidysk.Client implements it.
type JobHistory interface {
	HistoryByID(ctx context.Context, id string) (infinidysk.HistorySlot, bool, error)
}

// StorageLister lists the files under one job's storage folder, as paths
// relative to that folder with forward slashes. It must not follow links
// out of the folder. No live implementation exists yet: listing a real
// mount is outside this checkpoint.
type StorageLister interface {
	List(ctx context.Context, storage string) ([]string, error)
}

// ErrBindingUnverifiable means the evidence cannot settle a binding, for
// example because InfiniDysk reports that the job's folder no longer
// exists. It is an outage for the route, never a mismatch.
var ErrBindingUnverifiable = errors.New("InfiniDysk evidence cannot settle this receipt binding")

// DerivedReceipts answers virtualimport.ReceiptRecordSource from InfiniDysk
// evidence only: for each candidate receipt it reads the job's history row,
// lists the job's storage folder and recomputes infinidysk.AssetID for every file. A
// storage ID that matches belongs to that receipt and is present.
//
// It only verifies candidates: a file that belongs to another job, or was
// never materialized, is unknown (a mismatch for the route). It cannot
// report "removed", because history does not list files that are gone.
// It applies only to storage IDs produced by infinidysk.AssetID ("idk-" form); IDs
// from any other scheme are unknown.
type DerivedReceipts struct {
	History    JobHistory
	Storage    StorageLister
	Candidates []string
}

func (d DerivedReceipts) LookupReceipt(ctx context.Context, storageID string) (virtualimport.ReceiptRecord, error) {
	if d.History == nil || d.Storage == nil || len(d.Candidates) == 0 {
		return virtualimport.ReceiptRecord{}, virtualimport.ErrReceiptLedgerContract
	}
	if !strings.HasPrefix(storageID, "idk-") {
		return virtualimport.ReceiptRecord{}, virtualimport.ErrReceiptUnknown
	}
	for _, receipt := range d.Candidates {
		if !infinidysk.ValidReceipt(receipt) {
			return virtualimport.ReceiptRecord{}, virtualimport.ErrReceiptLedgerContract
		}
		slot, found, err := d.History.HistoryByID(ctx, receipt)
		switch {
		case err != nil:
			return virtualimport.ReceiptRecord{}, err
		case !found:
			continue // not in history (pruned or never existed): no evidence
		case slot.ID != receipt:
			return virtualimport.ReceiptRecord{}, virtualimport.ErrReceiptLedgerContract
		case slot.Status == "Failed" && slot.FailMessage == infinidysk.FolderGone:
			return virtualimport.ReceiptRecord{}, ErrBindingUnverifiable
		case slot.Status != "Completed":
			continue
		}
		files, err := d.Storage.List(ctx, slot.Storage)
		if err != nil {
			return virtualimport.ReceiptRecord{}, err
		}
		for _, rel := range files {
			// Each entry must be a clean file path inside the job folder;
			// "." (the folder itself) is not a file.
			if rel == "" || rel == "." || path.IsAbs(rel) || path.Clean(rel) != rel || strings.HasPrefix(rel, "../") || rel == ".." {
				return virtualimport.ReceiptRecord{}, virtualimport.ErrReceiptLedgerContract
			}
			if infinidysk.AssetID(receipt, rel) == storageID {
				return virtualimport.ReceiptRecord{StorageID: storageID, Receipt: receipt, State: virtualimport.ReceiptPresent}, nil
			}
		}
	}
	return virtualimport.ReceiptRecord{}, virtualimport.ErrReceiptUnknown
}
