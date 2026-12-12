package release

import "testing"

// founderLike mirrors the Founder library preset's release policy: 1080p
// first, then 2160p, then 720p; English preferred; dual-audio allowed;
// cam, telesync, DVD and 3D refused.
func founderLike() Preferences {
	return Preferences{
		QualityFallback: []string{"1080p", "2160p", "720p"},
		Sources:         []string{"bluray", "web-dl", "remux", "webrip"},
		Languages:       []string{"en"},
		RejectedSources: []string{"cam", "telesync", "dvd"},
		RejectedTerms:   []string{"3d", "hsbs", "half sbs", "hou"},
		Revisions:       []string{"proper", "repack"},
	}
}

func TestFounderPolicyRejectsCamTelesyncDVDAnd3D(t *testing.T) {
	cases := map[string]string{
		"Movie.2024.HDCAM.x264-GRP":            "source_rejected",
		"Movie.2024.1080p.CAMRip-GRP":          "source_rejected",
		"Movie.2024.1080p.HDTS.x264-GRP":       "source_rejected",
		"Movie.2024.1080p.TELESYNC-GRP":        "source_rejected",
		"Movie.2024.720p.TS.x264-GRP":          "source_rejected",
		"Movie.2024.1080p.DVDRip.x264-GRP":     "source_rejected",
		"Movie.2024.1080p.DVDScr.x264-GRP":     "source_rejected",
		"Movie.2024.1080p.BluRay.3D.HSBS-GRP":  "release_term_rejected",
		"Movie.2024.1080p.BluRay.Half.SBS-GRP": "release_term_rejected",
		"Movie.2024.480p.WEB-DL-GRP":           "resolution_not_allowed",
	}
	for title, want := range cases {
		_, rejected := Evaluate([]Candidate{Parse(title, title, 0)}, founderLike())
		if len(rejected) != 1 || rejected[0].Reason != want {
			t.Fatalf("%s: rejections %+v, want %s", title, rejected, want)
		}
	}
}

func TestFounderPolicyOrdersTiersAndPrefersEnglish(t *testing.T) {
	in := []Candidate{
		Parse("720", "Movie.2024.720p.BluRay.x264-GRP", 0),
		Parse("2160", "Movie.2024.2160p.WEB-DL.HEVC-GRP", 0),
		Parse("1080-plain", "Movie.2024.1080p.WEB-DL.x264-GRP", 0),
		Parse("1080-dual", "Movie.2024.1080p.WEB-DL.DUAL.x264-GRP", 0),
		Parse("1080-en", "Movie.2024.1080p.WEB-DL.ENGLISH.x264-GRP", 0),
	}
	ranked, rejected := Evaluate(in, founderLike())
	if len(rejected) != 0 {
		t.Fatalf("unexpected rejections %+v", rejected)
	}
	got := []string{}
	for _, c := range ranked {
		got = append(got, c.ID)
	}
	want := []string{"1080-en", "1080-dual", "1080-plain", "2160", "720"}
	// Untagged and dual-audio 1080p releases tie on score; ties break by ID.
	if got[0] != want[0] || got[3] != "2160" || got[4] != "720" {
		t.Fatalf("order = %v, want English 1080p first, then the rest of 1080p, then 2160p, then 720p", got)
	}
	dual := Parse("d", "Movie.2024.1080p.WEB-DL.Dual.Audio-GRP", 0)
	if dual.Language.Value != "dual" || dual.Language.Evidence != Inferred {
		t.Fatalf("dual audio parsed as %+v", dual.Language)
	}
	multi := Parse("m", "Movie.2024.1080p.MULTi.DUAL-GRP", 0)
	if multi.Language.Value != "multi" {
		t.Fatalf("multi should win over dual, got %+v", multi.Language)
	}
}

func TestRejectedSourcesMustBeKnown(t *testing.T) {
	p := Profile{Key: "x", Label: "X", Selection: Preferences{QualityFallback: []string{"1080p"}, RejectedSources: []string{"vhs"}}}
	if p.Validate() == nil {
		t.Fatal("unknown rejected source accepted")
	}
	p.Selection.RejectedSources = []string{"cam", "telesync", "dvd"}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestDTSAudioIsNotTelesync(t *testing.T) {
	c := Parse("x", "Movie.2024.1080p.BluRay.DTS-HD.MA.5.1-GRP", 0)
	if c.Source.Value != "bluray" {
		t.Fatalf("source = %+v", c.Source)
	}
}
