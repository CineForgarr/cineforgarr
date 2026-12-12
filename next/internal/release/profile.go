package release

import (
	"errors"
	"strings"
	"unicode"
)

// Profile is a named, explicit policy. It does not supply personal/default
// language, quality or source preferences.
type Profile struct {
	Key           string      `json:"key"`
	Label         string      `json:"label"`
	Selection     Preferences `json:"selection"`
	AllowUpgrades bool        `json:"allow_upgrades"`
	UpgradeCutoff string      `json:"upgrade_cutoff,omitempty"`
}

func (p Profile) Validate() error {
	if len(p.Key) < 1 || len(p.Key) > 64 || p.Key[0] == '_' || p.Key[0] == '-' ||
		strings.IndexFunc(p.Key, func(r rune) bool { return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_') }) >= 0 {
		return errors.New("invalid quality profile key")
	}
	if len(p.Label) < 1 || len(p.Label) > 120 || strings.TrimSpace(p.Label) != p.Label || strings.IndexFunc(p.Label, unicode.IsControl) >= 0 {
		return errors.New("invalid quality profile label")
	}
	if len(p.Selection.QualityFallback) == 0 || len(p.Selection.QualityFallback) > len(patterns) || p.Selection.MinSizeBytes < 0 ||
		p.Selection.MaxSizeBytes < 0 || (p.Selection.MaxSizeBytes > 0 && p.Selection.MinSizeBytes > p.Selection.MaxSizeBytes) {
		return errors.New("quality profile requires bounded resolution tiers and size")
	}
	seen := map[string]bool{}
	for _, q := range p.Selection.QualityFallback {
		match := false
		for _, r := range patterns {
			match = match || q == r.name
		}
		if !match || seen[q] {
			return errors.New("invalid or duplicate resolution tier")
		}
		seen[q] = true
	}
	if p.AllowUpgrades && !seen[p.UpgradeCutoff] {
		return errors.New("choose which resolution to upgrade up to (one of the profile's resolutions)")
	}
	if !p.AllowUpgrades && p.UpgradeCutoff != "" {
		return errors.New("upgrades are off, so the profile cannot have an upgrade target")
	}
	for _, values := range [][]string{p.Selection.Sources, p.Selection.Languages, p.Selection.Codecs, p.Selection.HDR,
		p.Selection.Audio, p.Selection.Groups, p.Selection.AllowedLanguages, p.Selection.ExcludedGroups, p.Selection.Revisions, p.Selection.RejectedSources} {
		if len(values) > 12 {
			return errors.New("too many profile preferences")
		}
		for _, v := range values {
			if len(v) == 0 || len(v) > 32 || strings.TrimSpace(v) != v || strings.IndexFunc(v, unicode.IsControl) >= 0 {
				return errors.New("invalid profile preference")
			}
		}
	}
	for _, r := range p.Selection.RejectedSources {
		if firstMarker(r, sources).Value != r {
			return errors.New("rejected sources must be recognised release sources")
		}
	}
	for _, r := range p.Selection.Revisions {
		if r != "proper" && r != "repack" {
			return errors.New("revision preference must be proper or repack")
		}
	}
	for _, terms := range [][]string{p.Selection.RequiredTerms, p.Selection.RejectedTerms} {
		if len(terms) > 12 {
			return errors.New("too many release terms")
		}
		for _, term := range terms {
			if !validTerm(term) {
				return errors.New("invalid release term")
			}
		}
	}
	if err := validateFormats(p.Selection.CustomFormats, p.Selection.MinFormatScore); err != nil {
		return err
	}
	if len(p.Selection.TermScores) > 12 {
		return errors.New("too many release scores")
	}
	for _, score := range p.Selection.TermScores {
		if !validTerm(score.Term) || score.Score < -1000 || score.Score > 1000 {
			return errors.New("invalid release term score")
		}
	}
	return nil
}

func validTerm(s string) bool {
	return len(s) <= 64 && strings.TrimSpace(s) == s && strings.IndexFunc(s, unicode.IsControl) == -1 &&
		hasTerm(s, []string{s}, true)
}

type ExistingAsset struct {
	Resolution Attribute
	Available  bool
}

type UpgradePlan struct {
	Eligible bool   `json:"eligible"`
	Reason   string `json:"reason"`
}

// PlanUpgrade is advisory only. An advertised better release is a candidate
// to verify, never authorization to remove/replace the current asset.
func (p Profile) PlanUpgrade(current ExistingAsset, candidate Candidate) (UpgradePlan, error) {
	if err := p.Validate(); err != nil {
		return UpgradePlan{}, err
	}
	if !p.AllowUpgrades {
		return UpgradePlan{Reason: "upgrades_disabled"}, nil
	}
	if !current.Available || current.Resolution.Evidence != Verified {
		return UpgradePlan{Reason: "existing_asset_not_verified_available"}, nil
	}
	indices := make(map[string]int, len(p.Selection.QualityFallback))
	for i, v := range p.Selection.QualityFallback {
		indices[v] = i
	}
	currentTier, ok := indices[current.Resolution.Value]
	if !ok {
		return UpgradePlan{Reason: "existing_quality_not_comparable"}, nil
	}
	if currentTier <= indices[p.UpgradeCutoff] {
		return UpgradePlan{Reason: "upgrade_cutoff_already_met"}, nil
	}
	selected, rejected := Evaluate([]Candidate{candidate}, p.Selection)
	if len(rejected) != 0 {
		return UpgradePlan{Reason: rejected[0].Reason}, nil
	}
	if selected[0].Tier >= currentTier {
		return UpgradePlan{Reason: "not_a_better_tier"}, nil
	}
	return UpgradePlan{Eligible: true, Reason: "better_tier_requires_asset_verification"}, nil
}

// CutoffStatus classifies a held resolution against the profile:
// "met", "below" (an upgrade is wanted), "disabled" (upgrades off) or
// "unknown" (the resolution is not one of the profile's tiers).
func (p Profile) CutoffStatus(resolution string) string {
	if !p.AllowUpgrades {
		return "disabled"
	}
	cut, cur := -1, -1
	for i, v := range p.Selection.QualityFallback {
		if v == p.UpgradeCutoff {
			cut = i
		}
		if v == resolution {
			cur = i
		}
	}
	switch {
	case cur < 0 || cut < 0:
		return "unknown"
	case cur <= cut:
		return "met"
	}
	return "below"
}
