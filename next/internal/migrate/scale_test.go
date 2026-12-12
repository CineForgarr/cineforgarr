package migrate

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/movies"
	"github.com/cineforgarr/cineforgarr/next/internal/release"
)

// linkProbe stands in for the virtual import manager's InspectExisting: it
// confirms the operator-selected link without touching any file.
type linkProbe struct{}

func (linkProbe) InspectExisting(_ context.Context, _ string, ref string) (string, error) {
	return ref, nil
}

func dbBytes(path string) int64 {
	var n int64
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if st, err := os.Stat(path + suffix); err == nil {
			n += st.Size()
		}
	}
	return n
}

// TestSyntheticCatalogMigrationScale measures a large Radarr migration and
// adoption of existing virtual links without reacquisition, entirely on
// synthetic data. It never reads a real library. Opt-in: CF_PERF=1
// (CF_PERF_MOVIES sets the size, CF_PERF_OUT writes JSON results).
func TestSyntheticCatalogMigrationScale(t *testing.T) {
	if os.Getenv("CF_PERF") != "1" {
		t.Skip("set CF_PERF=1 to run the synthetic migration scale test")
	}
	n := 20_000
	if v, err := strconv.Atoi(os.Getenv("CF_PERF_MOVIES")); err == nil && v > 0 && v <= MaxItems {
		n = v
	}
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "scale.sqlite")
	s, err := acquire.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.SaveProfile(ctx, release.Profile{Key: "hd", Label: "HD", Selection: release.Preferences{QualityFallback: []string{"1080p"}}}); err != nil {
		t.Fatal(err)
	}
	baseline := dbBytes(path)

	var export bytes.Buffer
	export.WriteByte('[')
	for i := 0; i < n; i++ {
		if i > 0 {
			export.WriteByte(',')
		}
		id := 100_000 + i
		fmt.Fprintf(&export, `{"title":"Synthetic Feature %d","year":%d,"tmdbId":%d,"imdbId":"tt%07d","monitored":%t,"qualityProfileId":4,`+
			`"rootFolderPath":"/data/movies","path":"/data/movies/Synthetic Feature %d","hasFile":true,"inCinemas":"2015-03-01",`+
			`"movieFile":{"relativePath":"Synthetic.Feature.%d.1080p.mkv","quality":{"quality":{"name":"WEBDL-1080p","resolution":1080}}}}`,
			i, 1950+i%75, id, id, i%3 != 0, i, i)
	}
	// Duplicated rows in the export must not create duplicate titles.
	fmt.Fprintf(&export, `,{"title":"Synthetic Feature 0","year":1950,"tmdbId":100000,"qualityProfileId":4,"rootFolderPath":"/data/movies"}]`)
	m := Mapping{Profiles: map[string]string{"4": "hd"}, Roots: map[string]string{"/data/movies": "films"}}

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	start := time.Now()
	plan, err := Build(ctx, Radarr, export.Bytes(), m, s, false, Options{})
	planTime := time.Since(start)
	if err != nil || plan.Counts[WouldAdd] != n {
		t.Fatalf("plan counts %+v err=%v", plan.Counts, err)
	}
	runtime.ReadMemStats(&after)
	planAlloc := after.TotalAlloc - before.TotalAlloc

	start = time.Now()
	applied, err := Build(ctx, Radarr, export.Bytes(), m, s, true, Options{Now: t0})
	applyTime := time.Since(start)
	if err != nil || applied.Counts[Added] != n {
		t.Fatalf("apply counts %+v err=%v", applied.Counts, err)
	}
	afterApply := dbBytes(path)

	start = time.Now()
	again, err := Build(ctx, Radarr, export.Bytes(), m, s, true, Options{Now: t0})
	reapplyTime := time.Since(start)
	if err != nil || again.Counts[Added] != 0 || again.Counts[AlreadyPresent] != n {
		t.Fatalf("re-apply must be idempotent: %+v err=%v", again.Counts, err)
	}

	// Adopt every existing virtual link: no job, no submission, no reacquisition.
	start = time.Now()
	for i := 0; i < n; i++ {
		id := int64(100_000 + i)
		ref := fmt.Sprintf("adopt-%d@1", id)
		if err := s.AdoptExistingMovieAsset(ctx, id, linkProbe{}, fmt.Sprintf("Synthetic Feature %d/Synthetic.Feature.%d.1080p.mkv", i, i), ref, t0); err != nil {
			t.Fatalf("adopt %d: %v", id, err)
		}
	}
	adoptTime := time.Since(start)
	afterAdopt := dbBytes(path)
	dupStart := time.Now()
	for i := 0; i < 500; i++ {
		id := int64(100_000 + i)
		if err := s.AdoptExistingMovieAsset(ctx, id, linkProbe{}, "same", fmt.Sprintf("adopt-%d@1", id), t0); err != nil {
			t.Fatalf("re-adoption must be a no-op: %v", err)
		}
		if err := s.AdoptExistingMovieAsset(ctx, id+1, linkProbe{}, "other", fmt.Sprintf("adopt-%d@1", id), t0); !errors.Is(err, movies.ErrIdentityConflict) {
			t.Fatalf("one link adopted by two movies: %v", err)
		}
	}
	dupTime := time.Since(dupStart)
	var jobs int
	ro, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if err := ro.QueryRowContext(ctx, "SELECT count(*) FROM jobs").Scan(&jobs); err != nil {
		t.Fatal(err)
	}
	if jobs != 0 {
		t.Fatalf("migration or adoption created %d acquisition jobs", jobs)
	}
	runtime.ReadMemStats(&after)
	result := map[string]any{
		"movies": n, "plan_ms": planTime.Milliseconds(), "plan_alloc_mib": float64(planAlloc) / (1 << 20),
		"apply_ms": applyTime.Milliseconds(), "apply_per_movie_us": applyTime.Microseconds() / int64(n),
		"reapply_ms": reapplyTime.Milliseconds(), "adopt_ms": adoptTime.Milliseconds(),
		"adopt_per_movie_us": adoptTime.Microseconds() / int64(n), "duplicate_checks": 1000, "duplicate_checks_ms": dupTime.Milliseconds(),
		"db_baseline_kib": baseline >> 10, "db_after_apply_kib": afterApply >> 10, "db_after_adopt_kib": afterAdopt >> 10,
		"db_bytes_per_movie": (afterAdopt - baseline) / int64(n), "heap_inuse_mib": float64(after.HeapInuse) / (1 << 20),
		"sys_mib": float64(after.Sys) / (1 << 20), "acquisition_jobs_created": jobs, "export_bytes": export.Len(),
		"goos": runtime.GOOS, "goarch": runtime.GOARCH, "gomaxprocs": runtime.GOMAXPROCS(0),
	}
	out, _ := json.MarshalIndent(result, "", "  ")
	t.Logf("%s", out)
	if p := os.Getenv("CF_PERF_OUT"); p != "" {
		if err := os.WriteFile(p, append(out, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
