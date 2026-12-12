package release

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

// CustomFormat is a named, scored set of conditions on a release's parsed
// attributes, title terms and size. A release matches a format when every
// condition holds. Conditions read only advertised evidence: an attribute
// whose value is unknown or ambiguous satisfies no condition, negated or
// not, so missing evidence can neither earn nor avoid a score.
type CustomFormat struct {
	Name       string            `json:"name"`
	Score      int               `json:"score"`
	Conditions []FormatCondition `json:"conditions"`
}

// FormatCondition tests one field. Field is one of FormatFields.
type FormatCondition struct {
	Field  string `json:"field"`
	Value  string `json:"value"`
	Negate bool   `json:"negate,omitempty"`
}

// FormatFields are the condition fields a custom format may test.
var FormatFields = []string{"quality", "source", "codec", "hdr", "audio", "language", "group", "edition", "revision", "term", "min_size_gib", "max_size_gib"}

const (
	maxFormats          = 32
	maxFormatConditions = 8
	maxFormatScore      = 10_000
)

func validateFormats(fs []CustomFormat, minScore *int) error {
	if len(fs) > maxFormats {
		return fmt.Errorf("at most %d custom formats", maxFormats)
	}
	if minScore != nil && (*minScore < -maxFormatScore*maxFormats || *minScore > maxFormatScore*maxFormats) {
		return errors.New("minimum format score out of range")
	}
	names := map[string]bool{}
	for _, f := range fs {
		key := strings.ToLower(f.Name)
		if len(f.Name) < 1 || len(f.Name) > 60 || strings.TrimSpace(f.Name) != f.Name || strings.IndexFunc(f.Name, unicode.IsControl) >= 0 || names[key] {
			return fmt.Errorf("custom format names must be unique, 1-60 characters: %q", f.Name)
		}
		names[key] = true
		if f.Score < -maxFormatScore || f.Score > maxFormatScore {
			return fmt.Errorf("custom format %q score must be within ±%d", f.Name, maxFormatScore)
		}
		if len(f.Conditions) < 1 || len(f.Conditions) > maxFormatConditions {
			return fmt.Errorf("custom format %q needs 1-%d conditions", f.Name, maxFormatConditions)
		}
		for _, c := range f.Conditions {
			if !validField(c.Field) {
				return fmt.Errorf("custom format %q: unknown field %q", f.Name, c.Field)
			}
			if c.Value == "" || len(c.Value) > 64 || strings.IndexFunc(c.Value, unicode.IsControl) >= 0 {
				return fmt.Errorf("custom format %q: condition value must be 1-64 characters", f.Name)
			}
			if strings.HasSuffix(c.Field, "_size_gib") {
				if v, err := strconv.ParseFloat(c.Value, 64); err != nil || v < 0 || v > 1024 {
					return fmt.Errorf("custom format %q: size must be 0-1024 GiB", f.Name)
				}
			}
		}
	}
	return nil
}

func validField(f string) bool {
	for _, x := range FormatFields {
		if x == f {
			return true
		}
	}
	return false
}

func (c Candidate) attribute(field string) (Attribute, bool) {
	switch field {
	case "quality":
		return c.Quality, true
	case "source":
		return c.Source, true
	case "codec":
		return c.Codec, true
	case "hdr":
		return c.HDR, true
	case "audio":
		return c.Audio, true
	case "language":
		return c.Language, true
	case "group":
		return c.Group, true
	case "edition":
		return c.Edition, true
	case "revision":
		return c.Revision, true
	}
	return Attribute{}, false
}

// holds reports whether the condition holds. Without evidence it never
// holds, whether negated or not.
func (cond FormatCondition) holds(c Candidate) bool {
	switch cond.Field {
	case "term":
		return hasTerm(c.Title, []string{cond.Value}, true) != cond.Negate
	case "min_size_gib", "max_size_gib":
		if c.Size <= 0 {
			return false
		}
		limit, _ := strconv.ParseFloat(cond.Value, 64)
		gib := float64(c.Size) / (1 << 30)
		ok := gib >= limit
		if cond.Field == "max_size_gib" {
			ok = gib <= limit
		}
		return ok != cond.Negate
	}
	a, _ := c.attribute(cond.Field)
	if (a.Evidence != Inferred && a.Evidence != Verified) || a.Value == "" {
		return false
	}
	return strings.EqualFold(a.Value, cond.Value) != cond.Negate
}

// MatchFormats returns the names of the formats the candidate matches and
// their total score.
func MatchFormats(c Candidate, fs []CustomFormat) ([]string, int) {
	var names []string
	total := 0
formats:
	for _, f := range fs {
		for _, cond := range f.Conditions {
			if !cond.holds(c) {
				continue formats
			}
		}
		names = append(names, f.Name)
		total += f.Score
	}
	return names, total
}
