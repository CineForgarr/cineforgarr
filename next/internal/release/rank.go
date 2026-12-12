// Package release parses and ranks release names using explicit, deterministic rules.
// It deliberately does not claim that title-derived attributes are verified media facts.
package release

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
)

type Evidence string

const (
	Unknown   Evidence = "unknown"
	Ambiguous Evidence = "ambiguous_title"
	Inferred  Evidence = "inferred_from_title"
	Verified  Evidence = "verified_metadata"
)

type Attribute struct {
	Value    string   `json:"value,omitempty"`
	Evidence Evidence `json:"evidence"`
}

type Candidate struct {
	ID       string    `json:"id"`
	Title    string    `json:"title"`
	Size     int64     `json:"size_bytes,omitempty"`
	Quality  Attribute `json:"quality"`
	Source   Attribute `json:"source"`
	Language Attribute `json:"language"`
	Codec    Attribute `json:"codec"`
	HDR      Attribute `json:"hdr"`
	Audio    Attribute `json:"audio"`
	Group    Attribute `json:"group"`
	Revision Attribute `json:"revision"`
	Edition  Attribute `json:"edition"`
	TV       Coverage  `json:"tv"`
	Score    int       `json:"score"`
	Tier     int       `json:"tier"`
	// Formats are the matched custom formats; FormatScore is their total,
	// already included in Score.
	Formats     []string `json:"formats,omitempty"`
	FormatScore int      `json:"format_score,omitempty"`
}

type Preferences struct {
	// QualityFallback is ordered best-to-acceptable. Tier 0 wins whenever it
	// has an eligible candidate; lower tiers are fallbacks, not score penalties.
	QualityFallback  []string `json:"quality_fallback"`
	Languages        []string `json:"preferred_languages,omitempty"`
	Codecs           []string `json:"preferred_codecs,omitempty"`
	HDR              []string `json:"preferred_hdr,omitempty"`
	Audio            []string `json:"preferred_audio,omitempty"`
	Groups           []string `json:"preferred_groups,omitempty"`
	Sources          []string `json:"preferred_sources,omitempty"`
	AllowedLanguages []string `json:"allowed_languages,omitempty"`
	// RejectedSources refuses releases whose title names one of these
	// sources (for example cam, telesync or dvd).
	RejectedSources []string    `json:"rejected_sources,omitempty"`
	ExcludedGroups  []string    `json:"excluded_groups,omitempty"`
	RequiredTerms   []string    `json:"required_terms,omitempty"`
	RejectedTerms   []string    `json:"rejected_terms,omitempty"`
	TermScores      []TermScore `json:"term_scores,omitempty"`
	Revisions       []string    `json:"preferred_revisions,omitempty"`
	MinSizeBytes    int64       `json:"min_size_bytes,omitempty"`
	MaxSizeBytes    int64       `json:"max_size_bytes,omitempty"`
	// CustomFormats add their score to every release that matches them.
	CustomFormats []CustomFormat `json:"custom_formats,omitempty"`
	// MinFormatScore, when set, rejects releases whose total custom format
	// score is lower.
	MinFormatScore *int `json:"min_format_score,omitempty"`
}

type TermScore struct {
	Term  string `json:"term"`
	Score int    `json:"score"`
}

var patterns = []struct {
	name string
	re   *regexp.Regexp
}{
	{"2160p", tokenRE(`2160p|4k|uhd`)},
	{"1080p", tokenRE(`1080p`)},
	{"1080i", tokenRE(`1080i`)},
	{"720p", tokenRE(`720p`)},
	{"576p", tokenRE(`576p`)},
	{"480p", tokenRE(`480p`)},
}

func tokenRE(expr string) *regexp.Regexp {
	return regexp.MustCompile(`(?i)(^|[^[:alnum:]])(?:` + expr + `)(?:$|[^[:alnum:]])`)
}

type marker struct {
	value string
	re    *regexp.Regexp
}

var sources = []marker{
	{"web-dl", tokenRE(`web[ ._-]?dl`)},
	{"webrip", tokenRE(`web[ ._-]?rip`)},
	{"bluray", tokenRE(`blu[ ._-]?ray`)},
	{"remux", tokenRE(`remux`)},
	{"hdtv", tokenRE(`hdtv`)},
	{"dvd", tokenRE(`dvd(?:rip|scr|r|5|9)?`)},
	{"cam", tokenRE(`cam|hdcam|camrip`)},
	{"telesync", tokenRE(`telesync|hdts|ts`)},
}
var languages = []marker{
	{"en", tokenRE(`eng|english`)}, {"fr", tokenRE(`fre|fra|french`)}, {"de", tokenRE(`ger|deu|german`)},
	{"es", tokenRE(`spa|spanish`)}, {"it", tokenRE(`ita|italian`)}, {"ja", tokenRE(`jpn|japanese`)},
}
var codecs = []marker{
	{"hevc", tokenRE(`x265|h[.]?265|hevc`)}, {"avc", tokenRE(`x264|h[.]?264|avc`)},
	{"av1", tokenRE(`av1`)}, {"xvid", tokenRE(`xvid`)},
}
var hdrs = []marker{
	{"dolby-vision", tokenRE(`dolby[ ._-]vision|dovi`)}, {"hdr10+", tokenRE(`hdr10\+`)},
	{"hdr10", tokenRE(`hdr10`)}, {"hdr", tokenRE(`hdr`)}, {"hlg", tokenRE(`hlg`)},
}
var audios = []marker{
	{"TRUEHD ATMOS", tokenRE(`truehd[ ._-]atmos`)}, {"ATMOS", tokenRE(`atmos`)},
	{"TRUEHD", tokenRE(`truehd`)}, {"DTS-HD MA", tokenRE(`dts[ ._-]hd[ ._-]ma`)},
	{"DTS-HD", tokenRE(`dts[ ._-]hd`)}, {"DDP", tokenRE(`ddp(?:[257](?:[.]1|[.]0)?)?|e[ ._-]?ac[ ._-]?3`)},
	{"DTS", tokenRE(`dts`)}, {"AAC", tokenRE(`aac`)},
}
var editions = []marker{
	{"directors-cut", tokenRE(`director(?:s|'s)[ ._-]cut`)},
	{"extended", tokenRE(`extended[ ._-](?:cut|edition)`)},
	{"theatrical", tokenRE(`theatrical[ ._-](?:cut|edition)`)},
	{"unrated", tokenRE(`unrated`)},
}
var revisions = []marker{{"proper", tokenRE(`proper`)}, {"repack", tokenRE(`repack(?:[2-9])?`)}}
var multiLanguage = tokenRE(`multi(?:lang)?`)

// dualLanguage marks a dual-audio release. The title does not say which two
// languages are present, so "dual" stays inferred and is never read as English.
var dualLanguage = tokenRE(`dual(?:[ ._-]?audio)?`)
var suffixGroup = regexp.MustCompile(`-([A-Za-z0-9][A-Za-z0-9._]{1,31})$`)

func Parse(id, title string, size int64) Candidate {
	c := Candidate{ID: id, Title: title, Size: size, TV: ParseCoverage(title)}
	c.Quality = Attribute{Evidence: Unknown}
	for _, p := range patterns {
		if !p.re.MatchString(title) {
			continue
		}
		if c.Quality.Evidence == Inferred {
			c.Quality = Attribute{Evidence: Ambiguous}
			break
		}
		c.Quality = Attribute{Value: p.name, Evidence: Inferred}
	}
	c.Source = exclusiveMarker(title, sources)
	// REMUX is a specific processing type often advertised alongside BluRay.
	if sources[2].re.MatchString(title) && sources[3].re.MatchString(title) {
		withoutBluRay := []marker{sources[0], sources[1], sources[3], sources[4], sources[5], sources[6], sources[7]}
		c.Source = exclusiveMarker(title, withoutBluRay)
	}
	c.Language = exclusiveMarker(title, languages)
	if multiLanguage.MatchString(title) {
		c.Language = Attribute{Value: "multi", Evidence: Inferred}
	} else if dualLanguage.MatchString(title) {
		c.Language = Attribute{Value: "dual", Evidence: Inferred}
	}
	c.Codec = exclusiveMarker(title, codecs)
	c.Edition = exclusiveMarker(title, editions)
	c.Revision = exclusiveMarker(title, revisions)
	c.HDR = firstMarker(title, hdrs)
	c.Audio = firstMarker(title, audios)
	c.Group = Attribute{Evidence: Unknown}
	if m := suffixGroup.FindStringSubmatch(strings.TrimSpace(title)); len(m) == 2 {
		// A final token that is itself a known format or is part of a source
		// suffix such as WEB-DL is not evidence of a release group.
		if !strings.Contains(m[1], ".") && !formatSuffix(m[1]) {
			c.Group = Attribute{Value: m[1], Evidence: Inferred}
		}
	}
	return c
}

func formatSuffix(s string) bool {
	switch strings.ToLower(s) {
	case "dl", "rip", "cut", "edition", "ray":
		return true
	}
	for _, set := range [][]marker{sources, languages, codecs, hdrs, audios, revisions, editions} {
		if firstMarker(s, set).Evidence == Inferred {
			return true
		}
	}
	for _, p := range patterns {
		if p.re.MatchString(s) {
			return true
		}
	}
	return false
}

func firstMarker(s string, markers []marker) Attribute {
	for _, m := range markers {
		if m.re.MatchString(s) {
			return Attribute{Value: m.value, Evidence: Inferred}
		}
	}
	return Attribute{Evidence: Unknown}
}

func exclusiveMarker(s string, markers []marker) Attribute {
	a := Attribute{Evidence: Unknown}
	for _, m := range markers {
		if m.re.MatchString(s) {
			if a.Evidence == Inferred {
				return Attribute{Evidence: Ambiguous}
			}
			a = Attribute{Value: m.value, Evidence: Inferred}
		}
	}
	return a
}

// Rank chooses the best available configured quality tier, then stable weighted
// preference matches and finally a lexical ID tie-break. Unknown never implies
// a preference match or a verified attribute.
func Rank(in []Candidate, p Preferences) []Candidate {
	ranked, _ := Evaluate(in, p)
	return ranked
}

type Rejection struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

// Evaluate describes ineligible inputs without promoting title evidence to
// verification. Every allowed tier stays visible for interactive selection.
func Evaluate(in []Candidate, p Preferences) ([]Candidate, []Rejection) {
	allowed := make(map[string]int, len(p.QualityFallback))
	for i, q := range p.QualityFallback {
		key := strings.ToLower(q)
		if _, exists := allowed[key]; !exists {
			allowed[key] = i
		}
	}
	out := make([]Candidate, 0, len(in))
	var rejects []Rejection
	for _, c := range in {
		q, ok := allowed[strings.ToLower(c.Quality.Value)]
		why := ""
		switch {
		case c.Size < 0 || (p.MinSizeBytes > 0 && c.Size < p.MinSizeBytes) || (p.MaxSizeBytes > 0 && (c.Size == 0 || c.Size > p.MaxSizeBytes)):
			why = "size_outside_policy"
		case matchScore(c.Source, p.RejectedSources, 1) != 0:
			why = "source_rejected"
		case c.Quality.Evidence != Inferred && c.Quality.Evidence != Verified:
			why = "unresolved_resolution"
		case !ok:
			why = "resolution_not_allowed"
		case len(p.AllowedLanguages) != 0 && matchScore(c.Language, p.AllowedLanguages, 1) == 0:
			why = "language_not_allowed_or_unknown"
		case matchScore(c.Group, p.ExcludedGroups, 1) != 0:
			why = "release_group_excluded"
		case hasTerm(c.Title, p.RejectedTerms, true):
			why = "release_term_rejected"
		case hasTerm(c.Title, p.RequiredTerms, false):
			why = "required_release_term_missing"
		}
		if why == "" {
			c.Formats, c.FormatScore = MatchFormats(c, p.CustomFormats)
			if p.MinFormatScore != nil && c.FormatScore < *p.MinFormatScore {
				why = "custom_format_score_below_minimum"
			}
		}
		if why != "" {
			rejects = append(rejects, Rejection{ID: c.ID, Reason: why})
			continue
		}
		c.Tier = q
		c.Score = matchScore(c.Source, p.Sources, 32) + matchScore(c.Language, p.Languages, 16) + matchScore(c.Codec, p.Codecs, 8) + matchScore(c.HDR, p.HDR, 4) + matchScore(c.Audio, p.Audio, 2) + matchScore(c.Group, p.Groups, 1)
		c.Score += matchScore(c.Revision, p.Revisions, 2) + c.FormatScore
		for _, term := range p.TermScores {
			if hasTerm(c.Title, []string{term.Term}, true) {
				c.Score += term.Score
			}
		}
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Tier != out[j].Tier {
			return out[i].Tier < out[j].Tier
		}
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		if out[i].Size != out[j].Size {
			return out[i].Size < out[j].Size
		}
		return out[i].ID < out[j].ID
	})
	return out, rejects
}

// Match literal, case-folded word sequences. Separator conventions in names
// are interchangeable; a substring inside another word is not a match.
func hasTerm(title string, terms []string, want bool) bool {
	normalize := func(s string) string {
		return " " + strings.Join(strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9')
		}), " ") + " "
	}
	normalized := normalize(title)
	for _, term := range terms {
		pattern := normalize(term)
		if pattern != "  " && strings.Contains(normalized, pattern) == want {
			return true
		}
	}
	return false
}

func matchScore(a Attribute, prefs []string, weight int) int {
	if (a.Evidence != Inferred && a.Evidence != Verified) || a.Value == "" {
		return 0
	}
	for i, p := range prefs {
		if strings.EqualFold(a.Value, p) {
			return weight * (len(prefs) - i)
		}
	}
	return 0
}

// QualityFromPixels is intentionally not used by Parse; it is a helper for
// adapters that receive a verified media probe with known dimensions.
func QualityFromPixels(width, height int) Attribute {
	if width <= 0 || height <= 0 {
		return Attribute{Evidence: Unknown}
	}
	if width >= 3800 && height >= 2000 {
		return Attribute{Value: "2160p", Evidence: Verified}
	}
	if width >= 1900 && height >= 1000 {
		return Attribute{Value: "1080p", Evidence: Verified}
	}
	if width >= 1200 && height >= 650 {
		return Attribute{Value: "720p", Evidence: Verified}
	}
	return Attribute{Value: strconv.Itoa(height) + "p", Evidence: Verified}
}

// QualityFromLabel accepts a known resolution tier reported by an explicit
// media probe and marks it verified. Unknown labels remain unknown.
func QualityFromLabel(label string) Attribute {
	for _, p := range patterns {
		if p.name == label {
			return Attribute{Value: label, Evidence: Verified}
		}
	}
	return Attribute{Evidence: Unknown}
}
