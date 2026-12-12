package release

import (
	"slices"
	"testing"
)

func TestRankQualityFallbackPreferencesAndUnknowns(t *testing.T) {
	in := []Candidate{
		Parse("z", "Film.2024.2160p.WEB-DL.x265.HDR.DDP5.1-GROUPZ", 40),
		Parse("b", "Film.2024.1080p.BluRay.x264.English.DTS-GROUPB", 20),
		Parse("a", "Film.2024.1080p.WEB-DL.x265.English.DTS-GROUPA", 18),
		Parse("unknown", "Film.2024.1080p.WEB-DL", 12),
		Parse("large", "Film.2024.1080p.WEB-DL.x265", 200),
	}
	p := Preferences{QualityFallback: []string{"2160p", "1080p"}, Languages: []string{"en"}, Codecs: []string{"hevc"}, Groups: []string{"GROUPA"}, MaxSizeBytes: 100}
	r := Rank(in, p)
	if len(r) != 4 {
		t.Fatalf("ranked %d: %+v", len(r), r)
	}
	// The available preferred 2160p tier wins; within the tier its preferences
	// break ties. A language inferred from a release title remains inferred.
	if r[0].ID != "z" || r[0].Tier != 0 {
		t.Fatalf("first=%+v", r[0])
	}
	var unknown Candidate
	for _, c := range r {
		if c.ID == "unknown" {
			unknown = c
		}
	}
	if unknown.Language.Evidence != Unknown || unknown.Codec.Evidence != Unknown {
		t.Fatalf("missing attributes not unknown: %+v", unknown)
	}
	for _, c := range r {
		if c.Size > 100 {
			t.Fatalf("size limit ignored: %+v", c)
		}
	}
}

func TestFallbackOnlyWhenPreferredTierAbsent(t *testing.T) {
	p := Preferences{QualityFallback: []string{"2160p", "1080p"}}
	r := Rank([]Candidate{Parse("a", "A.1080p.WEB-DL", 1), Parse("b", "B.2160p.WEB-DL", 1)}, p)
	if r[0].ID != "b" {
		t.Fatalf("preferred tier lost: %+v", r)
	}
	r = Rank([]Candidate{Parse("a", "A.1080p.WEB-DL", 1)}, p)
	if len(r) != 1 || r[0].Tier != 1 {
		t.Fatalf("fallback not selected: %+v", r)
	}
}

func TestVerifiedProbeDoesNotPretendTitleIsVerified(t *testing.T) {
	c := Parse("x", "A.1080p.WEB-DL", 1)
	if c.Quality.Evidence != Inferred {
		t.Fatalf("title quality evidence=%s", c.Quality.Evidence)
	}
	if got := QualityFromPixels(1920, 1080); got.Value != "1080p" || got.Evidence != Verified {
		t.Fatalf("probe=%+v", got)
	}
}

func TestRankTieBreakIsStable(t *testing.T) {
	p := Preferences{QualityFallback: []string{"1080p"}}
	a := Parse("b", "B.1080p.WEB-DL", 10)
	b := Parse("a", "A.1080p.WEB-DL", 10)
	r := Rank([]Candidate{a, b}, p)
	if r[0].ID != "a" || r[1].ID != "b" {
		t.Fatalf("unstable rank: %+v", r)
	}
}

func TestReleaseMarkersAndAmbiguity(t *testing.T) {
	c := Parse("fixture", "Film.2024.Directors.Cut.2160p.BluRay.REMUX.HEVC.HDR10+.TrueHD.Atmos.PROPER-FORGE", 42)
	for field, pair := range map[string]struct {
		got  Attribute
		want string
	}{
		"source": {c.Source, "remux"}, "revision": {c.Revision, "proper"},
		"edition": {c.Edition, "directors-cut"}, "quality": {c.Quality, "2160p"},
		"codec": {c.Codec, "hevc"}, "hdr": {c.HDR, "hdr10+"},
		"audio": {c.Audio, "TRUEHD ATMOS"}, "group": {c.Group, "FORGE"},
	} {
		if pair.got.Value != pair.want || pair.got.Evidence != Inferred {
			t.Errorf("%s: got %+v want %q (inferred)", field, pair.got, pair.want)
		}
	}
	c = Parse("ambiguous", "Film.1080p.2160p.WEB-DL.HDTV.hevc.avc.English.German.Repack2", 1)
	for _, a := range []Attribute{c.Quality, c.Source, c.Codec, c.Language} {
		if a.Evidence != Ambiguous || a.Value != "" {
			t.Errorf("conflicting markers accepted: %+v", a)
		}
	}
	if c.Revision.Value != "repack" {
		t.Fatalf("repack not recognized: %+v", c.Revision)
	}
	c = Parse("unknown", "Manufactured.Hdri.1080Production.WEB-DL", 0)
	if c.Quality.Evidence != Unknown || c.HDR.Evidence != Unknown || c.Group.Evidence != Unknown {
		t.Fatalf("unsupported attributes inferred: %+v", c)
	}
}

func TestParseAdvertisedEpisodeCoverage(t *testing.T) {
	for _, tc := range []struct {
		name     string
		season   int
		episodes []int
		pack     bool
		evidence Evidence
	}{
		{"Show.S01E01", 1, []int{1}, false, Inferred},
		{"Show.S01E01E02-FORGE", 1, []int{1, 2}, false, Inferred},
		{"Show.S01E01-E03.1080p", 1, []int{1, 2, 3}, false, Inferred},
		{"Show.S00E02", 0, []int{2}, false, Inferred},
		{"Show.S03.Complete", 3, nil, true, Inferred},
		{"Show.S01E01.S02E02", 0, nil, false, Ambiguous},
		{"Show.S01E01.E02", 0, nil, false, Ambiguous},
		{"Show.S01E03-E01", 0, nil, false, Ambiguous},
		{"Show.S01E01-03", 0, nil, false, Ambiguous},
		{"Show.S01E01-E200", 0, nil, false, Ambiguous},
		{"Show.1x02.2026-12-07", 0, nil, false, Unknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := ParseCoverage(tc.name)
			if c.Evidence != tc.evidence || c.Pack != tc.pack || !slices.Equal(c.Episodes, tc.episodes) ||
				(tc.evidence == Inferred && (c.Season == nil || *c.Season != tc.season)) ||
				(tc.evidence != Inferred && c.Season != nil) {
				t.Fatalf("coverage: %+v", c)
			}
		})
	}
}

func TestEvaluateExplainsReleaseExclusions(t *testing.T) {
	ranked, rejected := Evaluate([]Candidate{
		Parse("ok", "Film.1080p.English.WEB-DL", 10),
		Parse("unknown", "Film.720p.1080p.English.WEB-DL", 10),
		Parse("size", "Film.1080p.English.WEB-DL", 30),
		Parse("lang", "Film.1080p.WEB-DL", 10),
		Parse("group", "Film.1080p.English.WEB-DL-BLOCKED", 10),
	}, Preferences{QualityFallback: []string{"1080p", "1080p"}, AllowedLanguages: []string{"en"},
		ExcludedGroups: []string{"blocked"}, Sources: []string{"web-dl"}, MaxSizeBytes: 20})
	want := []Rejection{{"unknown", "unresolved_resolution"}, {"size", "size_outside_policy"}, {"lang", "language_not_allowed_or_unknown"}, {"group", "release_group_excluded"}}
	if len(ranked) != 1 || ranked[0].ID != "ok" || ranked[0].Tier != 0 || ranked[0].Score != 32 || !slices.Equal(rejected, want) {
		t.Fatalf("ranking=%+v rejected=%+v", ranked, rejected)
	}
}
