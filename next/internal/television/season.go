package television

import (
	"math"
	"slices"
)

// EpisodeState is the per-episode input to season planning. It is derived
// from monitoring decisions and the asset ledger, never from release titles.
type EpisodeState struct {
	ID              int64 `json:"episode_id"`
	Aired           bool  `json:"aired"`
	Missing         bool  `json:"search_eligible_missing"`
	HasActiveAsset  bool  `json:"has_active_asset"`
	UpgradeEligible bool  `json:"upgrade_eligible"`
	Claimed         bool  `json:"claimed"`
}

type SeasonOptions struct {
	// PackRatio is the minimum fraction of aired episodes that must be
	// wanted before a season pack is preferred (default 0.5). A pack is never
	// preferred for a single wanted episode or for a season still airing.
	PackRatio float64 `json:"pack_ratio"`
}

type Strategy string

const (
	StrategyNone       Strategy = "none"
	StrategyIndividual Strategy = "individual"
	StrategyPack       Strategy = "pack_with_individual_fallback"
)

type SeasonPlan struct {
	Strategy  Strategy `json:"strategy"`
	Purpose   string   `json:"purpose"`
	Targets   []int64  `json:"targets"`
	Protected []int64  `json:"protected_existing,omitempty"`
	Reason    string   `json:"reason"`
}

// PlanSeason decides whether a season should be searched as a pack or as
// individual episodes. Missing content takes precedence over upgrades;
// episodes with acceptable active assets are protected (tolerated in a pack,
// never re-targeted). Claimed episodes are skipped to prevent duplicate work.
func PlanSeason(states []EpisodeState, opts SeasonOptions) SeasonPlan {
	ratio := opts.PackRatio
	if ratio <= 0 || ratio > 1 || math.IsNaN(ratio) {
		ratio = 0.5
	}
	var missing, upgrades, protected []int64
	aired, allAired := 0, len(states) > 0
	for _, e := range states {
		if e.Aired {
			aired++
		} else {
			allAired = false
		}
		switch {
		case e.Claimed:
		case e.Missing:
			missing = append(missing, e.ID)
		case e.HasActiveAsset && e.UpgradeEligible:
			upgrades = append(upgrades, e.ID)
		}
		if e.HasActiveAsset && !e.UpgradeEligible {
			protected = append(protected, e.ID)
		}
	}
	slices.Sort(missing)
	slices.Sort(upgrades)
	slices.Sort(protected)
	targets, purpose := missing, "acquire"
	if len(targets) == 0 {
		targets, purpose = upgrades, "upgrade"
	}
	plan := SeasonPlan{Strategy: StrategyNone, Purpose: purpose, Targets: targets, Protected: protected}
	switch {
	case len(targets) == 0:
		plan.Reason = "nothing_wanted"
	case !allAired:
		plan.Strategy, plan.Reason = StrategyIndividual, "season_still_airing"
	case len(targets) < 2:
		plan.Strategy, plan.Reason = StrategyIndividual, "single_episode_wanted"
	case float64(len(targets)) < math.Ceil(ratio*float64(aired)):
		plan.Strategy, plan.Reason = StrategyIndividual, "few_episodes_wanted"
	default:
		plan.Strategy, plan.Reason = StrategyPack, "most_of_completed_season_wanted"
	}
	return plan
}

// CompareSeasonCandidates resolves a pack plan against actual ranked
// candidates. packTier is the fallback tier of the best eligible pack (-1 if
// none); episodeTiers gives the best eligible individual tier per target.
// A pack is kept only when it exists and is not worse than every target's
// best individual release.
func CompareSeasonCandidates(plan SeasonPlan, packTier int, episodeTiers map[int64]int) (Strategy, string) {
	if plan.Strategy != StrategyPack {
		return plan.Strategy, plan.Reason
	}
	if packTier < 0 {
		return StrategyIndividual, "no_eligible_pack"
	}
	worst, complete := -1, true
	for _, id := range plan.Targets {
		tier, ok := episodeTiers[id]
		if !ok {
			complete = false
			continue
		}
		worst = max(worst, tier)
	}
	if complete && worst >= 0 && packTier > worst {
		return StrategyIndividual, "individual_releases_better_quality"
	}
	return StrategyPack, "pack_quality_acceptable"
}
