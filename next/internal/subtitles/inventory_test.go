package subtitles

import (
	"slices"
	"testing"
)

func TestAssessKeepsUnknownVirtualEvidenceSeparateFromMissing(t *testing.T) {
	full := Target{"en", Full}
	forced := Target{"en", Forced}
	sdh := Target{"en", SDH}
	wanted := []Target{{" EN ", Full}, forced, sdh, full}
	in := Inventory{ExternalComplete: true, External: []Target{forced}, Embedded: []Target{sdh}}
	got, err := Assess(wanted, in, true)
	if want := []Need{{full, Unobserved}, {forced, Present}, {sdh, Present}}; err != nil || !slices.Equal(got, want) {
		t.Fatalf("partial evidence: %+v %v", got, err)
	}
	in.EmbeddedComplete = true
	if got, err := Assess(wanted, in, true); err != nil || got[0].State != Missing || got[2].State != Present {
		t.Fatalf("complete evidence: %+v %v", got, err)
	}
	if got, err := Assess(wanted, in, false); err != nil || got[2].State != Missing {
		t.Fatalf("embedded track counted despite preference: %+v %v", got, err)
	}
	if _, err := Assess([]Target{{"../en", Full}}, in, false); err == nil {
		t.Fatal("invalid target accepted")
	}
	in.Embedded = append(in.Embedded, Target{"", Full})
	if got, err := Assess(wanted, in, true); err != nil || got[0].State != Unobserved {
		t.Fatalf("malformed evidence must not prove absence: %+v %v", got, err)
	}
}
