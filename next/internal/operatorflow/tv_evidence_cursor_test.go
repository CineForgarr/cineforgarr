package operatorflow

import (
	"fmt"
	"sort"
	"testing"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
)

// More files await evidence than fit in one page. Rotating the cursor the
// way ObserveTVEvidence does visits every file within a bounded number of
// ticks instead of re-reading the first page forever.
func TestEvidenceCursorVisitsEveryAwaitingFile(t *testing.T) {
	const files, page, perTick = 1203, 500, tvEvidencePerTick
	var all []string
	for i := range files {
		all = append(all, fmt.Sprintf("tv-%05d@1", i))
	}
	sort.Strings(all)
	pageAfter := func(cursor string) []acquire.TVEvidenceTarget {
		i := sort.SearchStrings(all, cursor)
		if i < len(all) && all[i] == cursor {
			i++
		}
		var out []acquire.TVEvidenceTarget
		for _, a := range all[i:min(i+page, len(all))] {
			out = append(out, acquire.TVEvidenceTarget{Asset: a, Need: acquire.AssetRead})
		}
		return out
	}
	visited := map[string]int{}
	cursor := ""
	ticks := 0
	for ; len(visited) < files && ticks < files; ticks++ {
		targets := pageAfter(cursor)
		examined := 0
		for _, tg := range targets {
			if examined >= perTick {
				break
			}
			examined++
			visited[tg.Asset]++
		}
		cursor = nextEvidenceCursor(targets, examined, page)
	}
	if len(visited) != files || ticks > files/perTick+1 {
		t.Fatalf("visited %d of %d files in %d ticks", len(visited), files, ticks)
	}
	// One more full rotation wraps to the start and visits each file again.
	for range files/perTick + 1 {
		targets := pageAfter(cursor)
		examined := min(perTick, len(targets))
		for _, tg := range targets[:examined] {
			visited[tg.Asset]++
		}
		cursor = nextEvidenceCursor(targets, examined, page)
	}
	for a, n := range visited {
		if n < 2 {
			t.Fatalf("%s was not revisited after wrapping (%d)", a, n)
		}
	}
	if nextEvidenceCursor(nil, 0, page) != "" {
		t.Fatal("an empty page must restart from the beginning")
	}
}
