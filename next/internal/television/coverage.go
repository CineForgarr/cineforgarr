package television

import (
	"errors"
	"slices"
	"strings"
	"unicode"
)

var ErrInvalidManifest = errors.New("invalid television materialization manifest")

type FileEvidence struct {
	StorageID  string  `json:"storage_id"`
	AssetRef   string  `json:"asset_reference"`
	SeriesID   int64   `json:"series_id"`
	EpisodeIDs []int64 `json:"episode_ids"`
	Exact      bool    `json:"exact_materialized_evidence"`
}

// Manifest contains observed materialized files, not an advertised pack
// title or a successful download-client receipt. Complete means the file
// listing is complete, never that all requested episodes were present.
type Manifest struct {
	MountAvailable bool           `json:"mount_available"`
	Complete       bool           `json:"listing_complete"`
	Files          []FileEvidence `json:"files"`
}

type FileRejection struct {
	AssetRef string `json:"asset_reference"`
	Reason   string `json:"reason"`
}

type CoveragePlan struct {
	Files     []FileEvidence  `json:"eligible_files"`
	Redundant []FileEvidence  `json:"redundant_existing_files,omitempty"`
	Confirmed []int64         `json:"confirmed_materialized,omitempty"`
	Missing   []int64         `json:"missing_from_complete_manifest,omitempty"`
	Rejected  []FileRejection `json:"rejected,omitempty"`
	Deferred  bool            `json:"deferred"`
	Complete  bool            `json:"coverage_complete"`
}

func validRef(ref string) bool {
	return len(ref) > 0 && len(ref) <= 128 && filepathFree(ref)
}

func filepathFree(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("@:._-", r)
	}) < 0
}

// PlanCoverage is scoped to explicit canonical episode IDs. Overlapping
// files are quarantined together, and wrong, unknown or untargeted coverage
// cannot contribute. There is no missing inference during a mount outage or
// from a partial manifest. Positive materialization is not import evidence.
func PlanCoverage(seriesID int64, requested []int64, m Manifest) (CoveragePlan, error) {
	return PlanCoverageWithin(seriesID, requested, nil, m)
}

// PlanCoverageWithin also tolerates files for explicitly listed episodes that
// were not requested (for example a season pack that includes episodes which
// already have acceptable assets). Files covering only tolerated episodes are
// reported as redundant and never replace existing assets; a file mixing
// requested and tolerated episodes covers only the requested ones.
func PlanCoverageWithin(seriesID int64, requested, tolerated []int64, m Manifest) (CoveragePlan, error) {
	if !ValidID(seriesID) || len(requested) == 0 || len(requested) > 200 || len(tolerated) > 2000 || len(m.Files) > 400 {
		return CoveragePlan{}, ErrInvalidManifest
	}
	want := make(map[int64]bool, len(requested))
	for _, id := range requested {
		if !ValidID(id) || want[id] {
			return CoveragePlan{}, ErrInvalidManifest
		}
		want[id] = true
	}
	extra := make(map[int64]bool, len(tolerated))
	for _, id := range tolerated {
		if !want[id] {
			extra[id] = true
		}
	}
	if !m.MountAvailable {
		return CoveragePlan{Deferred: true}, nil
	}
	claims := map[int64]int{}
	storage := map[string]int{}
	references := map[string]int{}
	var result CoveragePlan
	var checked []FileEvidence
	for _, file := range m.Files {
		if !file.Exact || file.SeriesID != seriesID || !validRef(file.StorageID) || !validRef(file.AssetRef) ||
			len(file.EpisodeIDs) == 0 || len(file.EpisodeIDs) > 20 {
			result.Rejected = append(result.Rejected, FileRejection{file.AssetRef, "unverified_or_wrong_series"})
			continue
		}
		unique := map[int64]bool{}
		valid, requestedCount := true, 0
		for _, id := range file.EpisodeIDs {
			if (!want[id] && !extra[id]) || unique[id] {
				valid = false
				break
			}
			unique[id] = true
			if want[id] {
				requestedCount++
			}
		}
		if !valid {
			result.Rejected = append(result.Rejected, FileRejection{file.AssetRef, "unrequested_or_ambiguous_episode"})
			continue
		}
		if requestedCount == 0 {
			result.Redundant = append(result.Redundant, file)
			continue
		}
		storage[file.StorageID]++
		references[file.AssetRef]++
		for _, id := range file.EpisodeIDs {
			if want[id] {
				claims[id]++
			}
		}
		checked = append(checked, file)
	}
	covered := map[int64]bool{}
	for _, file := range checked {
		overlap := storage[file.StorageID] > 1 || references[file.AssetRef] > 1
		for _, id := range file.EpisodeIDs {
			overlap = overlap || claims[id] > 1
		}
		if overlap {
			result.Rejected = append(result.Rejected, FileRejection{file.AssetRef, "duplicate_file_or_episode_evidence"})
			continue
		}
		for _, id := range file.EpisodeIDs {
			if want[id] {
				covered[id] = true
			}
		}
		result.Files = append(result.Files, file)
	}
	for _, id := range requested {
		if covered[id] {
			result.Confirmed = append(result.Confirmed, id)
		} else if m.Complete && len(result.Rejected) == 0 {
			result.Missing = append(result.Missing, id)
		}
	}
	slices.Sort(result.Confirmed)
	slices.Sort(result.Missing)
	result.Complete = m.Complete && len(result.Rejected) == 0 && len(result.Confirmed) == len(requested)
	result.Deferred = !result.Complete && (!m.Complete || len(result.Rejected) != 0)
	return result, nil
}
