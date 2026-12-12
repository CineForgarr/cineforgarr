// Package subtitles evaluates subtitle needs from already observed tracks.
// It never probes media, contacts providers, or assumes that an unobserved
// virtual file has no subtitles.
package subtitles

import (
	"errors"
	"regexp"
	"strings"
)

type Kind string

const (
	Full   Kind = "full"
	Forced Kind = "forced"
	SDH    Kind = "sdh"
)

type Target struct {
	Language string `json:"language"`
	Kind     Kind   `json:"kind"`
}

type Inventory struct {
	// These flags certify completeness only for this exact asset generation.
	// Use false when probing is disabled, unavailable, or inconclusive.
	ExternalComplete, EmbeddedComplete bool
	External, Embedded                 []Target
}

type State string

const (
	Present    State = "present"
	Missing    State = "missing"
	Unobserved State = "unobserved"
)

type Need struct {
	Target Target
	State  State
}

// ProbeLanguage converts a container language to the two/three-letter
// profile vocabulary. Unknown does not inherit a default language.
func ProbeLanguage(v string) string {
	v, _, _ = strings.Cut(strings.ToLower(strings.TrimSpace(v)), "-")
	mapping := map[string]string{"eng": "en", "fra": "fr", "fre": "fr", "deu": "de", "ger": "de", "spa": "es", "ita": "it",
		"jpn": "ja", "kor": "ko", "por": "pt", "zho": "zh", "chi": "zh", "nld": "nl", "dut": "nl", "rus": "ru", "pol": "pl", "ara": "ar", "hin": "hi"}
	if to, ok := mapping[v]; ok {
		return to
	}
	if v != "und" && language.MatchString(v) {
		return v
	}
	return ""
}

var language = regexp.MustCompile(`^[a-z]{2,3}$`)

func normalized(t Target) (Target, bool) {
	t.Language = strings.ToLower(strings.TrimSpace(t.Language))
	return t, language.MatchString(t.Language) && (t.Kind == Full || t.Kind == Forced || t.Kind == SDH)
}

// Assess compares explicit language/kind pairs in preference order. Embedded
// evidence is used only by policy; a forced track never satisfies full text.
// Missing means the requested evidence sources were completely inventoried.
func Assess(wanted []Target, evidence Inventory, includeEmbedded bool) ([]Need, error) {
	if len(wanted) > 24 {
		return nil, errors.New("too many subtitle targets")
	}
	observed := map[Target]bool{}
	record := func(list []Target) bool {
		valid := true
		for _, t := range list {
			if t, ok := normalized(t); ok {
				observed[t] = true
			} else {
				valid = false
			}
		}
		return valid
	}
	complete := record(evidence.External) && evidence.ExternalComplete
	if includeEmbedded {
		complete = record(evidence.Embedded) && evidence.EmbeddedComplete && complete
	}
	out := make([]Need, 0, len(wanted))
	seen := map[Target]bool{}
	for _, t := range wanted {
		t, ok := normalized(t)
		if !ok {
			return nil, errors.New("invalid subtitle language or kind")
		}
		if seen[t] {
			continue
		}
		seen[t] = true
		state := Unobserved
		if observed[t] {
			state = Present
		} else if complete {
			state = Missing
		}
		out = append(out, Need{Target: t, State: state})
	}
	return out, nil
}
