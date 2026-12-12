package infinidysk

import "testing"

const (
	receiptA = "6f1c2b9e-1d4a-4c55-9a3e-0f2b7c1d8e01"
	receiptB = "0a9b8c7d-6e5f-4a3b-8c2d-1e0f9a8b7c6d"
	// Computed with the pre-refactor operatorflow formula, independently.
	pinnedE19 = "idk-a1e73ec38a7612b09f0defa661de4f9b"
)

// The derivation is persisted in every asset identity; it must never change.
func TestAssetIDIsPinned(t *testing.T) {
	if got := AssetID(receiptA, "Show.S01E19.mkv"); got != pinnedE19 {
		t.Fatalf("AssetID changed: %s", got)
	}
	if AssetID(receiptA, "a") == AssetID(receiptA+"a", "") || AssetID(receiptA, "x.mkv") == AssetID(receiptB, "x.mkv") {
		t.Fatal("derivation is ambiguous")
	}
}
