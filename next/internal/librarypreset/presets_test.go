package librarypreset

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/cineforgarr/cineforgarr/next/internal/discovery"
	"github.com/cineforgarr/cineforgarr/next/internal/release"
)

var roots = Choices{Roots: map[discovery.Media]string{discovery.Movie: "virtual-movies", discovery.Series: "virtual-tv"}}

func TestEveryPresetIsCompleteBoundedAndValid(t *testing.T) {
	want := []string{"founder", "family", "cinema-4k", "storage-saver", "streaming"}
	var keys []string
	for _, p := range All() {
		keys = append(keys, p.Key)
		if p.Version < 1 || p.Label == "" || p.Description == "" || len(p.Highlights) == 0 {
			t.Fatalf("%s is incomplete", p.Key)
		}
		if err := p.Profile.Validate(); err != nil {
			t.Fatalf("%s profile: %v", p.Key, err)
		}
		if err := p.Goals.Validate(); err != nil || p.Goals.MaxAdmitsPerDay == 0 || p.Goals.MaxAdmitsPerDay > 10 || p.Goals.MaxMovies == 0 {
			t.Fatalf("%s goals unbounded: %+v %v", p.Key, p.Goals, err)
		}
		if p.Storage[0] != "virtual" {
			t.Fatalf("%s is not virtual-first", p.Key)
		}
		for _, src := range []string{"cam", "telesync", "dvd"} {
			if !slices.Contains(p.Profile.Selection.RejectedSources, src) {
				t.Fatalf("%s accepts %s", p.Key, src)
			}
		}
		if !slices.Contains(p.Profile.Selection.RejectedTerms, "3d") {
			t.Fatalf("%s accepts 3D", p.Key)
		}
		ch := roots
		if p.UsesServices {
			ch.Region, ch.Services = "US", []string{"netflix", "max"}
		}
		plan, err := p.Plan(nil, nil, ch, 1)
		if err != nil {
			t.Fatalf("%s plan: %v", p.Key, err)
		}
		if len(plan.Feeds) == 0 || len(plan.Feeds) != len(plan.Rules) {
			t.Fatalf("%s plan has %d feeds, %d rules", p.Key, len(plan.Feeds), len(plan.Rules))
		}
		perDay := 0
		for i, f := range plan.Feeds {
			if err := f.Validate(); err != nil {
				t.Fatalf("%s feed %s: %v", p.Key, f.Key, err)
			}
			r := plan.Rules[i]
			if err := r.Validate(); err != nil || r.Profile != p.Profile.Key || r.Root != ch.Roots[f.Media] {
				t.Fatalf("%s rule %+v err=%v", p.Key, r, err)
			}
			if f.Origin != p.Origin() {
				t.Fatalf("%s feed origin %q", p.Key, f.Origin)
			}
			perDay += f.MaxPerDay
		}
		if perDay > 3*p.Goals.MaxAdmitsPerDay {
			t.Fatalf("%s per-source budgets (%d/day) are far above its global goal", p.Key, perDay)
		}
	}
	if !slices.Equal(keys, want) {
		t.Fatalf("presets %v", keys)
	}
}

func TestPresetsNeverCarrySecrets(t *testing.T) {
	raw, err := json.Marshal(All())
	if err != nil {
		t.Fatal(err)
	}
	s := strings.ToLower(string(raw))
	for _, bad := range []string{"token", "api_key", "apikey", "password", "secret", "http://", "https://", "/users/", "/mnt/", "/home/"} {
		if strings.Contains(s, bad) {
			t.Fatalf("preset JSON contains %q", bad)
		}
	}
	if regexp.MustCompile(`[0-9a-f]{32}`).MatchString(s) {
		t.Fatal("preset JSON contains a key-like value")
	}
}

func TestFounderPolicy(t *testing.T) {
	p, ok := ByKey("founder")
	if !ok || !p.Recommended {
		t.Fatal("founder preset missing or not recommended")
	}
	sel := p.Profile.Selection
	if !slices.Equal(sel.QualityFallback, []string{"1080p", "2160p", "720p"}) || !slices.Equal(sel.Languages, []string{"en"}) {
		t.Fatalf("founder tiers %v languages %v", sel.QualityFallback, sel.Languages)
	}
	if len(sel.AllowedLanguages) != 0 {
		t.Fatal("founder must not restrict languages: dual-audio and multi releases stay allowed")
	}
	titles := map[string]string{
		"a": "Film.2024.1080p.BluRay.x264-GRP", "b": "Film.2024.2160p.WEB-DL.DV.HEVC-GRP", "c": "Film.2024.720p.WEB-DL.x264-GRP",
		"d": "Film.2024.1080p.HDCAM.x264-GRP", "e": "Film.2024.1080p.HDTS.x264-GRP", "f": "Film.2024.1080p.DVDRip.x264-GRP",
		"g": "Film.2024.1080p.3D.HSBS.BluRay.x264-GRP", "h": "Film.2024.1080p.DUAL.BluRay.x264-GRP",
	}
	var cands []release.Candidate
	for id, title := range titles {
		cands = append(cands, release.Parse(id, title, 9<<30))
	}
	selected, rejected := release.Evaluate(cands, sel)
	if len(rejected) != 4 {
		t.Fatalf("rejected %+v", rejected)
	}
	byID := map[string]int{}
	for _, s := range selected {
		byID[s.ID] = s.Tier
	}
	if byID["a"] != 0 || byID["h"] != 0 || byID["b"] != 1 || byID["c"] != 2 || selected[0].Tier != 0 {
		t.Fatalf("tiers %+v", byID)
	}
	if p.Profile.CutoffStatus("720p") != "below" || p.Profile.CutoffStatus("1080p") != "met" || p.Profile.CutoffStatus("2160p") != "met" {
		t.Fatal("founder upgrades are not 720p-only")
	}
}

func TestPresetSwapDisablesOtherPresetFeedsAndKeepsOperatorFeeds(t *testing.T) {
	founder, _ := ByKey("founder")
	family, _ := ByKey("family")
	first, err := founder.Plan(nil, nil, roots, 1)
	if err != nil {
		t.Fatal(err)
	}
	operator := discovery.Feed{Key: "mine", Kind: discovery.FeedTMDBTrending, Label: "Mine", Media: discovery.Movie, Enabled: true,
		Params: discovery.FeedParams{Window: "day"}, MaxItems: 40, MaxPerDay: 1, MaxPerWeek: 2, Origin: "feed"}
	existing := append(slices.Clone(first.Feeds), operator)
	rules := append(slices.Clone(first.Rules), operator.Rule("x", "y", 1))
	next, err := family.Plan(existing, rules, roots, 2)
	if err != nil {
		t.Fatal(err)
	}
	disabled := map[string]bool{}
	for _, f := range next.Feeds {
		if !f.Enabled {
			disabled[f.Key] = true
		}
		if f.Key == "mine" {
			t.Fatal("operator feed touched by a preset")
		}
	}
	for _, f := range first.Feeds {
		if !disabled[f.Key] {
			t.Fatalf("founder feed %s still enabled after switching to family", f.Key)
		}
	}
	for _, r := range next.Rules {
		if disabled[strings.TrimPrefix(r.Key, "src-")] && r.Enabled {
			t.Fatalf("rule %s left enabled for a disabled feed", r.Key)
		}
	}
}

func TestStreamingPresetValidatesChoices(t *testing.T) {
	p, _ := ByKey("streaming")
	ch := roots
	ch.Services = []string{"netflix"}
	if _, err := p.Plan(nil, nil, ch, 1); err == nil {
		t.Fatal("services without a region accepted")
	}
	ch.Region, ch.Services = "US", []string{"not-a-service"}
	if _, err := p.Plan(nil, nil, ch, 1); err == nil {
		t.Fatal("unknown service accepted")
	}
	ch.Services = []string{"netflix"}
	plan, err := p.Plan(nil, nil, ch, 1)
	if err != nil || len(plan.Feeds) != 2 || plan.Feeds[0].Key != "svc-netflix-us-movies" || plan.Feeds[1].Media != discovery.Series {
		t.Fatalf("plan %+v err=%v", plan.Feeds, err)
	}
	if _, err := p.Plan(nil, nil, Choices{Region: "US", Services: []string{"netflix"}}, 1); err == nil {
		t.Fatal("plan without storage accepted")
	}
}
