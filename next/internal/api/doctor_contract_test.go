package api

import (
	"os"
	"regexp"
	"slices"
	"testing"
)

// Library Health explains each finding with operator guidance. A Doctor
// finding code without an entry falls back to a humanized code and generic
// advice, so the operator would lose the "what not to do" note (for example,
// not to resubmit when the backend outcome may be uncertain). Every code the
// Doctor query can emit must have guidance, and the page must not keep
// guidance for codes that no longer exist.
func TestLibraryHealthGuidanceCoversEveryDoctorCode(t *testing.T) {
	query, err := os.ReadFile("../acquire/doctor.go")
	if err != nil {
		t.Fatal(err)
	}
	page, err := os.ReadFile("../../web/src/pages/doctor.tsx")
	if err != nil {
		t.Fatal(err)
	}
	var emitted []string
	for _, m := range regexp.MustCompile(`SELECT \d+, '([a-z_]+)', '(storage|movie|series)'`).FindAllSubmatch(query, -1) {
		if code := string(m[1]); !slices.Contains(emitted, code) {
			emitted = append(emitted, code)
		}
	}
	if len(emitted) < 7 {
		t.Fatalf("Doctor query codes not found (%d); update this test with the query's shape", len(emitted))
	}
	block := regexp.MustCompile(`(?s)const guidance[^=]*= \{(.*?)\n\};`).FindSubmatch(page)
	if block == nil {
		t.Fatal("doctor.tsx guidance table not found")
	}
	var guided []string
	for _, m := range regexp.MustCompile(`(?m)^  ([a-z_]+): "[^"]{20,}",$`).FindAllSubmatch(block[1], -1) {
		guided = append(guided, string(m[1]))
	}
	// Labels come from the Health API, next steps from the page.
	for _, code := range emitted {
		if !slices.Contains(guided, code) {
			t.Errorf("Doctor code %q has no Health next-step guidance", code)
		}
		if doctorTitle[code] == "" {
			t.Errorf("Doctor code %q has no Health label", code)
		}
	}
	for code := range doctorTitle {
		if !slices.Contains(emitted, code) {
			t.Errorf("Health has a label for %q, which the Doctor no longer emits", code)
		}
	}
	// The other Health sources need guidance too.
	for _, code := range []string{"requires_intervention", "indexer_cooldown", "resource_pressure"} {
		if !slices.Contains(guided, code) {
			t.Errorf("Health source code %q has no guidance", code)
		}
	}
	// Findings link by media: storage to infrastructure, movie and series
	// to their records. A new media kind needs a deliberate link.
	for _, m := range regexp.MustCompile(`SELECT \d+, '[a-z_]+', '([a-z]+)'`).FindAllSubmatch(query, -1) {
		if media := string(m[1]); media != "storage" && media != "movie" && media != "series" {
			t.Errorf("Doctor emits media %q, which Library Health cannot link", media)
		}
	}
	for media, want := range map[string]string{"movie": "/movies/7", "series": "/series/7", "storage": "/infrastructure"} {
		if got := doctorLink(media, 7); got != want {
			t.Errorf("Health links %s findings to %s, want %s", media, got, want)
		}
	}
}
