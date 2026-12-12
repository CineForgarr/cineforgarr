package subtitles

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
)

type ForcedPolicy string
type SDHPolicy string

const (
	ForcedOff  ForcedPolicy = "off"
	ForcedAlso ForcedPolicy = "also"
	ForcedOnly ForcedPolicy = "only"
	SDHAllow   SDHPolicy    = "allow"
	SDHPrefer  SDHPolicy    = "prefer"
	SDHAvoid   SDHPolicy    = "avoid"
)

type Profile struct {
	Languages       []string     `json:"languages"`
	Forced          ForcedPolicy `json:"forced"`
	SDH             SDHPolicy    `json:"sdh"`
	IncludeEmbedded bool         `json:"include_embedded"`
}

// Needs resolves language preferences against generation-scoped inventory.
// Forced subtitles cannot satisfy full subtitles (and vice versa). SDH may
// satisfy full only when allowed or preferred. A malformed or incomplete
// inventory cannot prove absence.
func (p Profile) Needs(in Inventory) ([]Need, error) {
	if len(p.Languages) > 12 ||
		(p.Forced != ForcedOff && p.Forced != ForcedAlso && p.Forced != ForcedOnly) ||
		(p.SDH != SDHAllow && p.SDH != SDHPrefer && p.SDH != SDHAvoid) {
		return nil, errors.New("invalid subtitle profile")
	}
	want := make([]Target, 0, 2*len(p.Languages))
	for _, lang := range p.Languages {
		if p.Forced != ForcedOnly {
			want = append(want, Target{lang, Full})
		}
		if p.Forced != ForcedOff {
			want = append(want, Target{lang, Forced})
		}
	}
	if p.SDH != SDHAvoid {
		merge := func(tracks []Target) []Target {
			out := slices.Clone(tracks)
			for _, t := range tracks {
				if t.Kind == SDH {
					out = append(out, Target{t.Language, Full})
				}
			}
			return out
		}
		in.External, in.Embedded = merge(in.External), merge(in.Embedded)
	}
	return Assess(want, in, p.IncludeEmbedded)
}

// Identity uses canonical catalog numbers and, optionally, an exact
// provider-comparable fingerprint already recorded for the active file.
// The provider layer must not hash or probe a virtual mount just to search.
type Identity struct {
	Media                string
	TMDBID               int64
	Season, Episode      int
	Fingerprint, Release string
}

func (v Identity) valid() bool {
	return v.TMDBID > 0 && v.TMDBID <= 1<<31-1 &&
		(v.Media == "movie" && v.Season == 0 && v.Episode == 0 ||
			v.Media == "series" && v.Season >= 0 && v.Season <= 999 && v.Episode > 0 && v.Episode <= 9999)
}

type Candidate struct {
	ID       string
	Identity Identity
	Track    Target
}

// Provider is search-only. Download, quotas, credentials and live transport
// are intentionally not part of this contract yet.
type Provider interface {
	Search(context.Context, Identity, Target) ([]Candidate, error)
}

type Offer struct {
	ID       string
	Track    Target
	Evidence string
}

// Match accepts only exact catalog identity and the requested language/kind.
// Fingerprint conflicts veto a result; exact fingerprints outrank exact
// normalized release names, which outrank catalog-only suggestions.
// Catalog-only suggestions never imply synchronization or auto-approval.
func Match(ctx context.Context, provider Provider, asset Identity, wanted Target, sdh SDHPolicy) ([]Offer, error) {
	wanted, ok := normalized(wanted)
	if !ok || !asset.valid() || provider == nil || (sdh != SDHAllow && sdh != SDHPrefer && sdh != SDHAvoid) {
		return nil, errors.New("invalid subtitle match request")
	}
	rows, err := provider.Search(ctx, asset, wanted)
	if err != nil {
		return nil, err
	}
	if len(rows) > 200 {
		return nil, errors.New("subtitle response exceeds candidate bound")
	}
	count := map[string]int{}
	for _, row := range rows {
		count[row.ID]++
	}
	type scored struct {
		offer Offer
		score int
	}
	var ranked []scored
	tokenize := func(s string) string {
		return strings.Join(strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) }), " ")
	}
	release := tokenize(asset.Release)
	for _, row := range rows {
		track, valid := normalized(row.Track)
		if !valid || !idToken(row.ID) || count[row.ID] != 1 || track.Language != wanted.Language ||
			(track.Kind != wanted.Kind && !(wanted.Kind == Full && track.Kind == SDH && sdh != SDHAvoid)) {
			continue
		}
		c := row.Identity
		if c.Media != asset.Media || c.TMDBID != asset.TMDBID || c.Season != asset.Season || c.Episode != asset.Episode {
			continue
		}
		if c.Fingerprint != "" && asset.Fingerprint != "" && c.Fingerprint != asset.Fingerprint {
			continue
		}
		evidence, score := "catalog_only", 0
		if asset.Fingerprint != "" && asset.Fingerprint == c.Fingerprint {
			evidence, score = "exact_fingerprint", 20
		} else if release != "" && release == tokenize(c.Release) {
			evidence, score = "same_release_name", 10
		}
		if sdh == SDHPrefer && track.Kind == SDH {
			score++
		}
		ranked = append(ranked, scored{Offer{row.ID, track, evidence}, score})
	}
	slices.SortFunc(ranked, func(a, b scored) int {
		if a.score != b.score {
			return b.score - a.score
		}
		return strings.Compare(a.offer.ID, b.offer.ID)
	})
	out := make([]Offer, 0, len(ranked))
	for _, item := range ranked {
		out = append(out, item.offer)
	}
	return out, nil
}

func idToken(s string) bool {
	return len(s) > 0 && len(s) <= 128 && strings.IndexFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._-", r))
	}) < 0
}

type Publication struct {
	Asset, RelativeLink string
	// Caller must obtain these from the publication/ownership journal for
	// the active generation; paths from a subtitle provider are not inputs.
	Owned, Active, DirectoryVerified bool
}

type Placement struct {
	Asset, RelativeSidecar string
}

// PlanSidecar plans a local sibling of the published symlink, not a path
// beside its backing file. It performs no filesystem operations. A future
// writer must recheck ownership and use atomic no-clobber publication.
func PlanSidecar(p Publication, track Target) (Placement, error) {
	t, ok := normalized(track)
	rel := p.RelativeLink
	if !ok || !p.Owned || !p.Active || !p.DirectoryVerified || p.Asset == "" ||
		!filepath.IsLocal(rel) || filepath.Clean(rel) != rel || filepath.Dir(rel) == "." ||
		strings.IndexFunc(rel, func(r rune) bool { return unicode.IsControl(r) || r == '\\' || r == ':' }) >= 0 {
		return Placement{}, errors.New("sidecar requires an owned active publication")
	}
	ext := filepath.Ext(rel)
	switch strings.ToLower(ext) {
	case ".mkv", ".mp4", ".m4v", ".mov", ".avi", ".ts", ".webm":
	default:
		return Placement{}, errors.New("sidecar requires a video publication")
	}
	stem := strings.TrimSuffix(filepath.Base(rel), ext)
	if strings.Trim(stem, ". ") != stem || stem == "" {
		return Placement{}, errors.New("invalid video link basename")
	}
	suffix := "." + t.Language
	if t.Kind != Full {
		suffix += "." + string(t.Kind)
	}
	name := stem + suffix + ".srt"
	if len(name) > 255 {
		return Placement{}, errors.New("sidecar basename is too long")
	}
	return Placement{p.Asset, filepath.Join(filepath.Dir(rel), name)}, nil
}
