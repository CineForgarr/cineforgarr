package operatorflow

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/infinidysk"
	"github.com/cineforgarr/cineforgarr/next/internal/newznab"
	"github.com/cineforgarr/cineforgarr/next/internal/silo"
	"github.com/cineforgarr/cineforgarr/next/internal/virtualimport"
)

// Live defect: InfiniDysk renamed an obfuscated single-episode release to
// "cf-<job>.mkv", so the manifest found no episode and the batch stalled.
func TestFileEpisodesFallsBackToSingleEpisodeReleaseTitleOnly(t *testing.T) {
	const ep = "Pioneer.One.S01E01.REDUX.720p.x264-VODO-Obfuscated"
	for _, tc := range []struct {
		name, file, title   string
		videos              int
		ok                  bool
		season, first, last int
	}{
		{"file name wins", "Show.S01E02.mkv", ep, 1, true, 1, 2, 2},
		{"renamed single file uses exact title", "cf-67f6cba952b1ebfef603760a2aad8b65.mkv", ep, 1, true, 1, 1, 1},
		{"several unnamed files never guess", "cf-67f6.mkv", ep, 2, false, 0, 0, 0},
		{"pack title never maps a file", "cf-67f6.mkv", "JourneyQuest.S01.720p.WEB-DL-GRP", 1, false, 0, 0, 0},
		{"multi-episode title never maps a file", "cf-67f6.mkv", "Show.S01E01-E02.720p-GRP", 1, false, 0, 0, 0},
		{"no title", "cf-67f6.mkv", "", 1, false, 0, 0, 0},
	} {
		s, f, l, ok := fileEpisodes(tc.file, tc.title, tc.videos)
		if ok != tc.ok || s != tc.season || f != tc.first || l != tc.last {
			t.Errorf("%s: got %d %d %d %v", tc.name, s, f, l, ok)
		}
	}
}

// Live defect: a pack search for a 39-episode season asked for 20 results,
// all single episodes, so the season pack was never offered. Pack-preferring
// searches must ask for a full page; single-episode searches stay small.
func TestPackSearchesRequestAFullPage(t *testing.T) {
	if got := tvSearchLimit(true, 20); got < 2*39 {
		t.Fatalf("pack search limit %d cannot reach a pack after a 39-episode season", got)
	}
	if got := tvSearchLimit(false, 20); got != 20 {
		t.Fatalf("episode search limit changed: %d", got)
	}
}

// Live defect: a 39-episode pack went to intervention after 4 imports. Each
// file waited ~20-60 s for the media server to list it; every wait counted
// as a failed attempt against one 8-attempt budget for the whole batch.
// Pending evidence now uses the evidence-check budget and pacing, and a newly
// imported episode resets the count. Real errors keep the small budget.
func TestTVRetryBudgetsPendingEvidenceAndResetsOnProgress(t *testing.T) {
	policy := acquire.Policy{MaxChecks: 240, Delay: 15 * time.Second}
	pending := fmt.Errorf("%w: exact catalog match required", virtualimport.ErrEvidenceRequired)
	if state, n, delay := tvRetry(pending, 7, false, policy); state != "pending" || n != 8 || delay != 15*time.Second {
		t.Fatalf("pending evidence exhausted the error budget: %s %d %s", state, n, delay)
	}
	if state, _, _ := tvRetry(pending, 239, false, policy); state != "intervention" {
		t.Fatalf("pending evidence is unbounded: %s", state)
	}
	if state, n, _ := tvRetry(pending, 239, true, policy); state != "pending" || n != 1 {
		t.Fatalf("progress did not reset the count: %s %d", state, n)
	}
	other := errors.New("backend unavailable")
	if state, n, delay := tvRetry(other, 7, false, policy); state != "intervention" || n != 8 || delay != 3*time.Second {
		t.Fatalf("real errors lost their small budget: %s %d %s", state, n, delay)
	}
}

// Provider outages and rate limits are waited out on the evidence budget,
// like the movie path; faults that name a real problem keep the small
// budget even when an outage class is also in the chain.
func TestTVRetryWaitsOutProviderOutagesOnly(t *testing.T) {
	policy := acquire.Policy{MaxChecks: 240, Delay: 15 * time.Second}
	waits := map[string]struct {
		err   error
		delay time.Duration
	}{
		"infinidysk_outage":     {staged("submission", &infinidysk.Fault{Kind: infinidysk.Outage}), 15 * time.Second},
		"infinidysk_rate_limit": {staged("submission", &infinidysk.Fault{Kind: infinidysk.RateLimit, RetryAfter: time.Minute}), time.Minute},
		"silo_outage":           {staged("notify", &acquire.Fault{Class: acquire.Outage}), 15 * time.Second},
		"mount_unavailable": {staged("publish", errors.Join(&acquire.Fault{Class: acquire.Outage},
			fmt.Errorf("stat: %w", virtualimport.ErrMountUnavailable))), 15 * time.Second},
		"raw_library_unavailable": {staged("publish", virtualimport.ErrLibraryUnavailable), 15 * time.Second},
		"raw_silo_503":            {staged("catalog", &silo.Fault{Status: 503}), 15 * time.Second},
		"raw_silo_429":            {staged("notify", &silo.Fault{Status: 429, RetryAfter: 2 * time.Minute}), 2 * time.Minute},
		"indexer_outage":          {staged("prefetch", &newznab.Fault{Kind: newznab.ErrOutage}), 15 * time.Second},
		"indexer_rate_limit":      {staged("prefetch", &newznab.Fault{Kind: newznab.ErrRate, RetryAfter: 5 * time.Minute}), 5 * time.Minute},
	}
	for name, c := range waits {
		if state, n, delay := tvRetry(c.err, 7, false, policy); state != "pending" || n != 8 || delay != c.delay {
			t.Errorf("%s: outage spent the error budget: %s %d %s", name, state, n, delay)
		}
		if state, _, _ := tvRetry(c.err, 239, false, policy); state != "intervention" {
			t.Errorf("%s: outage wait is unbounded", name)
		}
	}
	hard := map[string]error{
		"contract":         staged("manifest", &acquire.Fault{Class: acquire.Contract}),
		"uncertain_write":  staged("submit", &infinidysk.Fault{Kind: infinidysk.UncertainWrite}),
		"rejected_release": staged("submit", &infinidysk.Fault{Kind: infinidysk.Rejected}),
		"identity_with_outage": staged("publish", errors.Join(&acquire.Fault{Class: acquire.Outage},
			virtualimport.ErrIdentity)),
		"indexer_malformed": staged("prefetch", &newznab.Fault{Kind: newznab.ErrMalformed}),
		"timeout":           staged("catalog", context.DeadlineExceeded),
	}
	for name, err := range hard {
		if state, n, delay := tvRetry(err, 7, false, policy); state != "intervention" || n != 8 || delay != 3*time.Second {
			t.Errorf("%s: lost the small budget: %s %d %s", name, state, n, delay)
		}
	}
}

// Owner policy (2026-12-08): authentication failures go to intervention on
// the first failure, even after progress and even when an outage is also in
// the chain; outages keep the bounded wait (MaxChecks x Delay, about an hour
// with the live 240 x 15 s).
func TestTVAuthFailureNeedsInterventionImmediately(t *testing.T) {
	policy := acquire.Policy{MaxChecks: 240, Delay: 15 * time.Second}
	for name, err := range map[string]error{
		"infinidysk_auth":       staged("submission", &infinidysk.Fault{Kind: infinidysk.Auth}),
		"acquire_auth":          staged("notify", &acquire.Fault{Class: acquire.Auth}),
		"raw_silo_unauthorized": staged("catalog", &silo.Fault{Status: 401}),
		"raw_silo_forbidden":    staged("catalog", &silo.Fault{Status: 403}),
		"indexer_auth":          staged("prefetch", &newznab.Fault{Kind: newznab.ErrAuth}),
		"auth_with_outage":      staged("submission", errors.Join(&acquire.Fault{Class: acquire.Outage}, &infinidysk.Fault{Kind: infinidysk.Auth})),
	} {
		for _, progressed := range []bool{false, true} {
			if state, n, _ := tvRetry(err, 0, progressed, policy); state != "intervention" || n != 1 {
				t.Errorf("%s (progressed %v): %s after %d", name, progressed, state, n)
			}
		}
	}
	outage := staged("submission", &infinidysk.Fault{Kind: infinidysk.Outage})
	if state, _, _ := tvRetry(outage, 0, false, policy); state != "pending" {
		t.Fatal("outage no longer waited out")
	}
	if total := time.Duration(policy.MaxChecks) * policy.Delay; total != time.Hour {
		t.Fatalf("live outage bound %s, want 1h", total)
	}
}

// An operator TV intervention must say which step failed and why, without
// paths or release names. Live defect: a season pack stopped at episode 4
// with no recorded reason.
func TestTVFailureNamesStageAndClassOnly(t *testing.T) {
	cases := map[string]error{
		"notify:invalid_provider_evidence":    staged("notify", &acquire.Fault{Class: acquire.Contract}),
		"catalog:evidence_pending":            staged("catalog", fmt.Errorf("%w: exact catalog match required /media/tv/x.mkv", virtualimport.ErrEvidenceRequired)),
		"catalog:silo_http_503":               staged("catalog", &silo.Fault{Status: 503}),
		"manifest:infinidysk_provider_outage": staged("manifest", &infinidysk.Fault{Kind: infinidysk.Outage}),
		"publish:mount_unavailable":           staged("publish", fmt.Errorf("stat /cf-virtual/a: %w", virtualimport.ErrMountUnavailable)),
		"step:unclassified":                   errors.New("open /media/tv/secret.mkv: boom"),
	}
	for want, err := range cases {
		if got := tvFailure(err); got != want {
			t.Errorf("%v: got %q want %q", err, got, want)
		}
	}
}

// A media-server rate limit is a wait, not a failed attempt: it must not
// exhaust the small error budget, and it honours Retry-After.
func TestTVRetryWaitsOutRateLimits(t *testing.T) {
	policy := acquire.Policy{MaxChecks: 240, Delay: 15 * time.Second}
	limited := staged("notify", &acquire.Fault{Class: acquire.RateLimit, RetryAfter: 30 * time.Second})
	if state, n, delay := tvRetry(limited, 20, false, policy); state != "pending" || n != 21 || delay != 30*time.Second {
		t.Fatalf("rate limit treated as failure: %s %d %s", state, n, delay)
	}
	if got := tvFailure(limited); got != "notify:rate_limit" {
		t.Fatalf("reason %q", got)
	}
}
