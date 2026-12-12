package release

import (
	"slices"
	"testing"
)

func TestVocabularyMatchesParser(t *testing.T) {
	v := Vocabulary()
	if !slices.Equal(v["quality"], []string{"2160p", "1080p", "1080i", "720p", "576p", "480p"}) {
		t.Fatalf("quality order = %v", v["quality"])
	}
	// Every advertised value must be one a custom format condition can hold.
	for field, values := range v {
		if !validField(field) || len(values) == 0 {
			t.Fatalf("field %q not usable: %v", field, values)
		}
	}
	c := Parse("x", "Movie.2024.1080p.WEB-DL.DDP5.1.Atmos.HEVC.PROPER-GRP", 0)
	for field, want := range map[string]string{"quality": c.Quality.Value, "source": c.Source.Value, "codec": c.Codec.Value, "revision": c.Revision.Value} {
		if !slices.Contains(v[field], want) {
			t.Fatalf("parsed %s %q missing from vocabulary %v", field, want, v[field])
		}
	}
}

func TestPresetsAreValidProfiles(t *testing.T) {
	keys := map[string]bool{}
	for _, p := range Presets() {
		if err := p.Validate(); err != nil {
			t.Fatalf("preset %s: %v", p.Key, err)
		}
		if keys[p.Key] {
			t.Fatalf("duplicate preset %s", p.Key)
		}
		keys[p.Key] = true
	}
	if len(keys) != 3 {
		t.Fatalf("presets = %d", len(keys))
	}
}
