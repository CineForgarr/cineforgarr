package release

import (
	"reflect"
	"strings"
	"testing"
)

func formatsProfile(min *int) Preferences {
	return Preferences{QualityFallback: []string{"2160p", "1080p"}, MinFormatScore: min, CustomFormats: []CustomFormat{
		{Name: "HDR remux", Score: 500, Conditions: []FormatCondition{{Field: "source", Value: "remux"}, {Field: "hdr", Value: "hdr10"}}},
		{Name: "Efficient", Score: 100, Conditions: []FormatCondition{{Field: "codec", Value: "hevc"}, {Field: "max_size_gib", Value: "8"}}},
		{Name: "Not x264", Score: 50, Conditions: []FormatCondition{{Field: "codec", Value: "avc", Negate: true}}},
		{Name: "No 3D", Score: -1000, Conditions: []FormatCondition{{Field: "term", Value: "3d"}}},
	}}
}

// Formats score matching releases, change the ranking within a tier, can
// reject below a minimum, and never treat missing evidence as a match.
func TestCustomFormatsScoreAndRank(t *testing.T) {
	const gib = 1 << 30
	in := []Candidate{
		Parse("remux", "Film.2050.2160p.BluRay.REMUX.HDR10.HEVC.TrueHD-GRP", 60*gib),
		Parse("small", "Film.2050.2160p.WEB-DL.x265.DDP5.1-GRP", 6*gib),
		Parse("avc", "Film.2050.2160p.WEB-DL.x264-GRP", 6*gib),
		Parse("plain", "Film.2050.2160p.WEB-DL-GRP", 7*gib),
		Parse("3d", "Film.2050.2160p.3D.BluRay.x265-GRP", 7*gib),
	}
	ranked, rejected := Evaluate(in, formatsProfile(nil))
	got := map[string][]string{}
	scores := map[string]int{}
	var order []string
	for _, c := range ranked {
		got[c.ID], scores[c.ID] = c.Formats, c.FormatScore
		order = append(order, c.ID)
	}
	if len(rejected) != 0 {
		t.Fatalf("rejected %v", rejected)
	}
	want := map[string][]string{"remux": {"HDR remux", "Not x264"}, "small": {"Efficient", "Not x264"}, "avc": nil, "plain": nil, "3d": {"Efficient", "Not x264", "No 3D"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("formats %v", got)
	}
	// "plain" has no codec evidence, so even the negated codec format does
	// not apply to it.
	if scores["remux"] != 550 || scores["small"] != 150 || scores["plain"] != 0 || scores["3d"] != -850 {
		t.Fatalf("scores %v", scores)
	}
	if strings.Join(order, ",") != "remux,small,avc,plain,3d" {
		t.Fatalf("order %v", order)
	}
	// A minimum format score rejects with a reason.
	zero := 0
	ranked, rejected = Evaluate(in, formatsProfile(&zero))
	if len(ranked) != 4 || len(rejected) != 1 || rejected[0] != (Rejection{"3d", "custom_format_score_below_minimum"}) {
		t.Fatalf("minimum: %v %v", ranked, rejected)
	}
	// Unknown size never satisfies a size condition.
	if names, _ := MatchFormats(Parse("u", "Film.2050.2160p.WEB-DL.x265-GRP", 0), formatsProfile(nil).CustomFormats); !reflect.DeepEqual(names, []string{"Not x264"}) {
		t.Fatalf("unknown size matched: %v", names)
	}
}

func TestCustomFormatValidation(t *testing.T) {
	base := Profile{Key: "hd", Label: "HD", Selection: formatsProfile(nil)}
	if err := base.Validate(); err != nil {
		t.Fatal(err)
	}
	huge := 1 << 30
	for name, mutate := range map[string]func(*Preferences){
		"duplicate name": func(p *Preferences) { p.CustomFormats[1].Name = "hdr REMUX" },
		"bad field":      func(p *Preferences) { p.CustomFormats[0].Conditions[0].Field = "title_regex" },
		"no conditions":  func(p *Preferences) { p.CustomFormats[0].Conditions = nil },
		"score range":    func(p *Preferences) { p.CustomFormats[0].Score = 10_001 },
		"bad size":       func(p *Preferences) { p.CustomFormats[1].Conditions[1].Value = "lots" },
		"empty value":    func(p *Preferences) { p.CustomFormats[2].Conditions[0].Value = "" },
		"min range":      func(p *Preferences) { p.MinFormatScore = &huge },
	} {
		p := base
		p.Selection = formatsProfile(nil)
		mutate(&p.Selection)
		if err := p.Validate(); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
