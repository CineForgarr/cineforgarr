package release

import (
	"regexp"
	"strconv"
	"strings"
)

// Coverage describes advertised numbering only. Even an inferred Pack
// says nothing about which episodes have been materialized.
type Coverage struct {
	Evidence Evidence `json:"evidence"`
	Season   *int     `json:"season,omitempty"`
	Episodes []int    `json:"episodes,omitempty"`
	Pack     bool     `json:"advertised_pack,omitempty"`
}

var tvTokens = regexp.MustCompile(`[^A-Z0-9-]+`)
var tvMarker = regexp.MustCompile(`^S([0-9]{1,3})((?:E[0-9]{1,4})*)(?:-E([0-9]{1,4}))?$`)
var tvish = regexp.MustCompile(`^S[0-9]{1,3}(?:$|E|[-]S)`)
var extraEpisode = regexp.MustCompile(`^E[0-9]{1,4}$`)
var groupSuffix = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,31}$`)

// ParseCoverage supports one Sxx marker, concatenated Eyy tokens and one
// explicit -Eyy range; it deliberately does not infer absolute or date-based
// numbering, cross-season ranges, x-style notation or anime numbering.
func ParseCoverage(title string) Coverage {
	if len(title) > 2048 {
		return Coverage{Evidence: Unknown}
	}
	out := Coverage{Evidence: Unknown}
	ambiguous := Coverage{Evidence: Ambiguous}
	for _, token := range tvTokens.Split(strings.ToUpper(title), -1) {
		m := tvMarker.FindStringSubmatch(token)
		if m == nil {
			// Permit a terminal group suffix, but never reinterpret another
			// episode, season or a bare numeric range as a group.
			i := strings.LastIndexByte(token, '-')
			if i > 0 {
				suffix := token[i+1:]
				if groupSuffix.MatchString(suffix) && !tvish.MatchString(suffix) && !extraEpisode.MatchString(suffix) {
					m = tvMarker.FindStringSubmatch(token[:i])
				}
			}
		}
		if m == nil {
			if tvish.MatchString(token) || (out.Season != nil && extraEpisode.MatchString(token)) {
				return ambiguous
			}
			continue
		}
		if out.Season != nil {
			return ambiguous
		}
		season, _ := strconv.Atoi(m[1])
		out.Season = &season
		out.Evidence = Inferred
		for _, raw := range strings.Split(strings.TrimPrefix(m[2], "E"), "E") {
			if raw == "" {
				continue
			}
			n, _ := strconv.Atoi(raw)
			if n == 0 || (len(out.Episodes) > 0 && n <= out.Episodes[len(out.Episodes)-1]) || len(out.Episodes) == 100 {
				return ambiguous
			}
			out.Episodes = append(out.Episodes, n)
		}
		if m[3] != "" {
			end, _ := strconv.Atoi(m[3])
			if len(out.Episodes) != 1 || end <= out.Episodes[0] || end-out.Episodes[0] >= 100 {
				return ambiguous
			}
			for n := out.Episodes[0] + 1; n <= end; n++ {
				out.Episodes = append(out.Episodes, n)
			}
		}
		out.Pack = len(out.Episodes) == 0
	}
	return out
}
