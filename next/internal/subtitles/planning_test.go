package subtitles

import (
	"context"
	"slices"
	"testing"
)

type fixtureProvider func(context.Context, Identity, Target) ([]Candidate, error)

func (f fixtureProvider) Search(ctx context.Context, asset Identity, target Target) ([]Candidate, error) {
	return f(ctx, asset, target)
}

func TestPreferencesKeepForcedAndSDHDistinct(t *testing.T) {
	p := Profile{Languages: []string{" EN ", "en", "fr"}, Forced: ForcedAlso, SDH: SDHAllow, IncludeEmbedded: true}
	in := Inventory{ExternalComplete: true, External: []Target{{"en", SDH}}, Embedded: []Target{{"fr", Forced}}}
	out, err := p.Needs(in)
	want := []Need{{Target{"en", Full}, Present}, {Target{"en", Forced}, Unobserved}, {Target{"fr", Full}, Unobserved}, {Target{"fr", Forced}, Present}}
	if err != nil || !slices.Equal(out, want) {
		t.Fatalf("needs=%+v %v", out, err)
	}
	in.EmbeddedComplete = true
	p.SDH = SDHAvoid
	out, err = p.Needs(in)
	if err != nil || out[0].State != Missing || out[1].State != Missing {
		t.Fatalf("not allowed or missing: %+v %v", out, err)
	}
}

func TestSubtitleMatchingRequiresIdentityAndRanksEvidenceBeforePreference(t *testing.T) {
	v := Identity{Media: "series", TMDBID: 99, Season: 1, Episode: 2, Fingerprint: "known", Release: "Fixture.S01E02"}
	f := fixtureProvider(func(_ context.Context, _ Identity, _ Target) ([]Candidate, error) {
		wrong, hash, release, related := v, v, v, v
		wrong.Episode, hash.Fingerprint, release.Fingerprint, related.Fingerprint, related.Release = 1, "wrong", "", "", "other"
		return []Candidate{
			{"other-episode", wrong, Target{"en", Full}}, {"wrong-hash", hash, Target{"en", Full}},
			{"exact", v, Target{"en", Full}}, {"sdh", release, Target{"en", SDH}}, {"full", release, Target{"en", Full}},
			{"hint", related, Target{"en", Full}}, {"forced", v, Target{"en", Forced}},
			{"dup", v, Target{"en", SDH}}, {"dup", wrong, Target{"en", SDH}}, {"https://invalid/key", v, Target{"en", Full}},
		}, nil
	})
	got, err := Match(t.Context(), f, v, Target{"en", Full}, SDHPrefer)
	want := []Offer{{"exact", Target{"en", Full}, "exact_fingerprint"}, {"sdh", Target{"en", SDH}, "same_release_name"},
		{"full", Target{"en", Full}, "same_release_name"}, {"hint", Target{"en", Full}, "catalog_only"}}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("got %+v %v", got, err)
	}
}

func TestSidecarPlansOnlyPublicationSibling(t *testing.T) {
	p := Publication{Asset: "file@1", RelativeLink: "Title/Season 01/Title - S01E01.mkv", Owned: true, Active: true, DirectoryVerified: true}
	got, err := PlanSidecar(p, Target{" en ", Forced})
	if err != nil || got.RelativeSidecar != "Title/Season 01/Title - S01E01.en.forced.srt" || got.Asset != p.Asset {
		t.Fatalf("plan=%+v %v", got, err)
	}
	for _, bad := range []string{"/mount/backing.mkv", "Title/../elsewhere/asset.mkv", "C:\\mount\\asset.mkv", "Title/.ids/extensionless", "Title/.hidden.mkv"} {
		wrong := p
		wrong.RelativeLink = bad
		if _, err := PlanSidecar(wrong, Target{"en", Full}); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	p.Active = false
	if _, err := PlanSidecar(p, Target{"en", Full}); err == nil {
		t.Fatal("inactive publication accepted")
	}
}
