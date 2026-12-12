package infinidysk

import (
	"crypto/sha256"
	"encoding/hex"
)

// AssetID is the storage file ID Cineforgarr assigns to one file of an
// InfiniDysk job: a digest of the job receipt (nzo_id) and the file's path
// relative to the job's storage folder. Because the receipt is part of the
// digest, a storage ID can be re-derived from InfiniDysk's own history
// without trusting the acquisition ledger's receipt column.
//
// Changing this derivation changes every stored asset identity; the test
// vector in asset_id_test.go pins it.
func AssetID(receipt, rel string) string {
	h := sha256.Sum256([]byte(receipt + "\x00" + rel))
	return "idk-" + hex.EncodeToString(h[:16])
}

// ValidReceipt reports whether id has the nzo_id form InfiniDysk returns.
func ValidReceipt(id string) bool { return nzoUUID.MatchString(id) }
