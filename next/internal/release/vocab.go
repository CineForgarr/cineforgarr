package release

// Vocabulary lists the values the release parser can recognise for each
// attribute, in the parser's order (resolutions best first). Forms offer
// these instead of free text so a profile cannot name a value that never
// matches. Groups and title terms are open sets and are not listed.
func Vocabulary() map[string][]string {
	names := func(ms []marker) []string {
		out := make([]string, len(ms))
		for i, m := range ms {
			out[i] = m.value
		}
		return out
	}
	quality := make([]string, len(patterns))
	for i, p := range patterns {
		quality[i] = p.name
	}
	return map[string][]string{
		"quality":  quality,
		"source":   names(sources),
		"language": append(names(languages), "multi", "dual"),
		"codec":    names(codecs),
		"hdr":      names(hdrs),
		"audio":    names(audios),
		"edition":  names(editions),
		"revision": names(revisions),
	}
}

// Preset is a built-in starting point for a quality profile, with a plain
// description of who it suits. Applying one only fills the profile form; the
// result is saved like any other profile.
type Preset struct {
	Profile
	Description string `json:"description"`
	Recommended bool   `json:"recommended"`
}

// Presets are the built-in quality profile starting points.
func Presets() []Preset {
	unwanted := []string{"cam", "telesync", "hdcam", "screener"}
	return []Preset{
		{Recommended: true, Description: "Full HD from good web and Blu-ray sources. Takes 720p when 1080p cannot be found, then upgrades automatically to 1080p when it appears. Suits most TVs and phones.",
			Profile: Profile{Key: "balanced-1080p", Label: "Balanced 1080p", AllowUpgrades: true, UpgradeCutoff: "1080p",
				Selection: Preferences{QualityFallback: []string{"1080p", "720p"}, Sources: []string{"web-dl", "bluray", "webrip"},
					Revisions: []string{"proper", "repack"}, RejectedTerms: unwanted}}},
		{Description: "The best picture available: 4K with HDR or Dolby Vision when it exists, 1080p otherwise, upgrading to 4K later. Needs a 4K screen and much more storage (often 20-60 GB per movie).",
			Profile: Profile{Key: "best-4k", Label: "Best quality 4K", AllowUpgrades: true, UpgradeCutoff: "2160p",
				Selection: Preferences{QualityFallback: []string{"2160p", "1080p"}, Sources: []string{"remux", "bluray", "web-dl"},
					HDR: []string{"dolby-vision", "hdr10+", "hdr10"}, Revisions: []string{"proper", "repack"}, RejectedTerms: unwanted}}},
		{Description: "Small files for limited storage, slow connections or phone viewing: 720p, preferring efficient HEVC, never larger than 4 GB. Does not upgrade, to save downloads.",
			Profile: Profile{Key: "space-saver-720p", Label: "Space saver 720p",
				Selection: Preferences{QualityFallback: []string{"720p", "1080p"}, Codecs: []string{"hevc"}, Sources: []string{"web-dl", "webrip"},
					MaxSizeBytes: 4 << 30, RejectedTerms: unwanted}}},
	}
}
