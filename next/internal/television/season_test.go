package television

import "testing"

func TestPlanSeasonPrefersTargetedEpisodesOverRedundantPacks(t *testing.T) {
	aired := func(id int64, missing, active, upgrade, claimed bool) EpisodeState {
		return EpisodeState{ID: id, Aired: true, Missing: missing, HasActiveAsset: active, UpgradeEligible: upgrade, Claimed: claimed}
	}
	cases := []struct {
		name   string
		states []EpisodeState
		want   Strategy
		target []int64
		reason string
	}{
		{"full season missing", []EpisodeState{aired(1, true, false, false, false), aired(2, true, false, false, false), aired(3, true, false, false, false)}, StrategyPack, []int64{1, 2, 3}, "most_of_completed_season_wanted"},
		{"one missing", []EpisodeState{aired(1, false, true, false, false), aired(2, true, false, false, false), aired(3, false, true, false, false)}, StrategyIndividual, []int64{2}, "single_episode_wanted"},
		{"two of ten", append([]EpisodeState{aired(1, true, false, false, false), aired(2, true, false, false, false)},
			aired(3, false, true, false, false), aired(4, false, true, false, false), aired(5, false, true, false, false), aired(6, false, true, false, false),
			aired(7, false, true, false, false), aired(8, false, true, false, false), aired(9, false, true, false, false), aired(10, false, true, false, false)), StrategyIndividual, []int64{1, 2}, "few_episodes_wanted"},
		{"still airing", []EpisodeState{aired(1, true, false, false, false), aired(2, true, false, false, false), {ID: 3}}, StrategyIndividual, []int64{1, 2}, "season_still_airing"},
		{"claimed skipped", []EpisodeState{aired(1, true, false, false, true), aired(2, true, false, false, false)}, StrategyIndividual, []int64{2}, "single_episode_wanted"},
		{"mixed quality upgrades", []EpisodeState{aired(1, false, true, true, false), aired(2, false, true, true, false), aired(3, false, true, false, false)}, StrategyPack, []int64{1, 2}, "most_of_completed_season_wanted"},
		{"nothing", []EpisodeState{aired(1, false, true, false, false)}, StrategyNone, nil, "nothing_wanted"},
	}
	for _, c := range cases {
		p := PlanSeason(c.states, SeasonOptions{})
		if p.Strategy != c.want || p.Reason != c.reason || len(p.Targets) != len(c.target) {
			t.Fatalf("%s: %+v", c.name, p)
		}
		for i := range c.target {
			if p.Targets[i] != c.target[i] {
				t.Fatalf("%s: targets %v", c.name, p.Targets)
			}
		}
	}
	p := PlanSeason([]EpisodeState{aired(1, false, true, true, false), aired(2, true, false, false, false), aired(3, true, false, false, false)}, SeasonOptions{})
	if p.Purpose != "acquire" || len(p.Targets) != 2 {
		t.Fatalf("missing content must precede upgrades: %+v", p)
	}
}

func TestCompareSeasonCandidates(t *testing.T) {
	plan := SeasonPlan{Strategy: StrategyPack, Targets: []int64{1, 2}}
	if s, r := CompareSeasonCandidates(plan, -1, nil); s != StrategyIndividual || r != "no_eligible_pack" {
		t.Fatal(s, r)
	}
	if s, _ := CompareSeasonCandidates(plan, 0, map[int64]int{1: 1, 2: 0}); s != StrategyPack {
		t.Fatal(s)
	}
	if s, _ := CompareSeasonCandidates(plan, 1, map[int64]int{1: 0}); s != StrategyPack {
		t.Fatal("incomplete individual coverage should keep the pack", s)
	}
}

func TestCoverageWithinToleratesProtectedEpisodes(t *testing.T) {
	m := Manifest{MountAvailable: true, Complete: true, Files: []FileEvidence{
		{StorageID: "a", AssetRef: "a@1", SeriesID: 7, EpisodeIDs: []int64{1}, Exact: true},
		{StorageID: "b", AssetRef: "b@1", SeriesID: 7, EpisodeIDs: []int64{2, 3}, Exact: true},
		{StorageID: "c", AssetRef: "c@1", SeriesID: 7, EpisodeIDs: []int64{4}, Exact: true},
	}}
	p, err := PlanCoverageWithin(7, []int64{3, 4}, []int64{1, 2, 3, 4}, m)
	if err != nil || !p.Complete || len(p.Redundant) != 1 || p.Redundant[0].AssetRef != "a@1" || len(p.Files) != 2 {
		t.Fatalf("tolerated coverage: %+v %v", p, err)
	}
	p, err = PlanCoverage(7, []int64{3, 4}, m)
	if err != nil || p.Complete || !p.Deferred {
		t.Fatalf("strict coverage must defer on unrequested files: %+v %v", p, err)
	}
}
