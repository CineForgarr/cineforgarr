package release

import "testing"

func TestUpgradePlanNeverReplacesUnverifiedOrUnavailableAsset(t *testing.T) {
	p := Profile{Key: "fixture", Label: "Fixture upgrade", AllowUpgrades: true, UpgradeCutoff: "1080p",
		Selection: Preferences{QualityFallback: []string{"2160p", "1080p", "720p"}}}
	best := Parse("candidate", "Fixture.2160p.WEB-DL", 100)
	for _, tc := range []struct {
		asset ExistingAsset
		want  UpgradePlan
	}{
		{ExistingAsset{Attribute{Value: "720p", Evidence: Inferred}, true}, UpgradePlan{Reason: "existing_asset_not_verified_available"}},
		{ExistingAsset{Attribute{Value: "720p", Evidence: Verified}, false}, UpgradePlan{Reason: "existing_asset_not_verified_available"}},
		{ExistingAsset{Attribute{Value: "1080p", Evidence: Verified}, true}, UpgradePlan{Reason: "upgrade_cutoff_already_met"}},
		{ExistingAsset{Attribute{Value: "720p", Evidence: Verified}, true}, UpgradePlan{true, "better_tier_requires_asset_verification"}},
	} {
		got, err := p.PlanUpgrade(tc.asset, best)
		if err != nil || got != tc.want {
			t.Errorf("existing %+v: got %+v (%v), want %+v", tc.asset, got, err, tc.want)
		}
	}
	p.UpgradeCutoff = "480p"
	if _, err := p.PlanUpgrade(ExistingAsset{}, best); err == nil {
		t.Fatal("accepted cutoff outside configured tiers")
	}
}
