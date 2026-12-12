//go:build livesmoke

package main

// Live read-only smoke test of the discovery providers. It is excluded from
// every normal build and test run; run it only with owner approval:
//
//	CF_LIVE_SMOKE_DISCOVERY_CONFIG=/abs/discovery.json \
//	CF_LIVE_SMOKE_OUT=/abs/evidence.json \
//	go test -tags livesmoke -run TestLiveDiscoveryProviders ./cmd/cineforgarr/
//
// It only reads public catalog data (about 60 GET requests in total, one of
// them to MDBList), writes nothing anywhere except the evidence file, and
// records counts and a few public titles, never a credential.

import (
	"context"
	"encoding/json"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/discovery"
	"github.com/cineforgarr/cineforgarr/next/internal/feeds"
)

type smokeResult struct {
	Name    string   `json:"name"`
	State   string   `json:"state"`
	Items   int      `json:"items"`
	Posters int      `json:"with_poster"`
	Rated   int      `json:"with_rating"`
	Sample  []string `json:"sample,omitempty"`
	Error   string   `json:"error,omitempty"`
}

func TestLiveDiscoveryProviders(t *testing.T) {
	path := os.Getenv("CF_LIVE_SMOKE_DISCOVERY_CONFIG")
	if path == "" {
		t.Skip("CF_LIVE_SMOKE_DISCOVERY_CONFIG not set")
	}
	dp, err := loadDiscoveryConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	rt := dp.feeds
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	evidence := map[string]any{"run_at": time.Now().UTC().Format(time.RFC3339), "egress_hosts": dp.hosts}

	var providers []map[string]string
	for _, p := range rt.Providers() {
		providers = append(providers, map[string]string{"key": p.Key, "state": string(p.State)})
	}
	evidence["providers"] = providers

	regions := map[string][]string{}
	for _, region := range []string{"US", "GB", "DE", "JP"} {
		views, err := rt.ServiceAvailability(ctx, region)
		if err != nil {
			t.Fatalf("services in %s: %v", region, err)
		}
		for _, v := range views {
			if v.Movies || v.Series {
				regions[region] = append(regions[region], v.Key+"#"+strconv.FormatInt(v.ProviderID, 10))
			}
		}
	}
	evidence["services_by_region"] = regions
	if len(regions["US"]) < 6 {
		t.Fatalf("only %d services resolved in US: %v", len(regions["US"]), regions["US"])
	}

	var results []smokeResult
	failed := 0
	run := func(name string, f discovery.Feed) {
		f.Key, f.Label, f.Enabled, f.Origin = "smoke", name, true, "feed"
		if f.MaxItems == 0 {
			f.MaxItems = 20
		}
		r := smokeResult{Name: name}
		st, _ := rt.Status(f)
		r.State = string(st)
		if err := f.Validate(); err != nil {
			r.Error, failed = "invalid feed: "+err.Error(), failed+1
			results = append(results, r)
			return
		}
		items, err := rt.Preview(ctx, f, 20)
		if err != nil {
			r.Error, failed = err.Error(), failed+1
		}
		r.Items = len(items)
		for i, c := range items {
			if c.Poster != "" {
				r.Posters++
			}
			if c.Rating > 0 {
				r.Rated++
			}
			if i < 3 {
				r.Sample = append(r.Sample, c.Title+" ("+strconv.Itoa(c.Year)+") tmdb:"+strconv.FormatInt(c.TMDBID, 10))
			}
		}
		if err == nil && r.Items == 0 {
			r.Error, failed = "no titles", failed+1
		}
		results = append(results, r)
	}
	run("TMDB trending movies (week)", discovery.Feed{Kind: discovery.FeedTMDBTrending, Media: discovery.Movie, Params: discovery.FeedParams{Window: "week"}})
	run("TMDB trending series (day)", discovery.Feed{Kind: discovery.FeedTMDBTrending, Media: discovery.Series, Params: discovery.FeedParams{Window: "day"}})
	run("TMDB top rated movies (US)", discovery.Feed{Kind: discovery.FeedTMDBChart, Media: discovery.Movie, Params: discovery.FeedParams{Chart: "top_rated", Region: "US"}})
	run("TMDB popular series", discovery.Feed{Kind: discovery.FeedTMDBChart, Media: discovery.Series, Params: discovery.FeedParams{Chart: "popular"}})
	for _, s := range feeds.Services() {
		run("Service "+s.Key+" US movies", discovery.Feed{Kind: discovery.FeedService, Media: discovery.Movie, Params: discovery.FeedParams{Service: s.Key, Region: "US"}})
	}
	run("Service netflix GB series", discovery.Feed{Kind: discovery.FeedService, Media: discovery.Series, Params: discovery.FeedParams{Service: "netflix", Region: "GB"}})
	for _, c := range feeds.Collections("", "") {
		run("Curator "+c.Key, discovery.Feed{Kind: discovery.FeedCurator, Media: c.Media, Params: discovery.FeedParams{Collection: c.Key}})
	}
	if id := os.Getenv("CF_LIVE_SMOKE_TMDB_LIST"); id != "" {
		run("TMDB public list "+id, discovery.Feed{Kind: discovery.FeedTMDBList, Media: discovery.Movie, Params: discovery.FeedParams{ListID: id}})
	}
	if rt.Simkl != nil {
		run("Simkl trending movies (today)", discovery.Feed{Kind: discovery.FeedSimklTrending, Media: discovery.Movie, Params: discovery.FeedParams{Window: "today"}})
		run("Simkl trending series (week)", discovery.Feed{Kind: discovery.FeedSimklTrending, Media: discovery.Series, Params: discovery.FeedParams{Window: "week"}})
	}
	if rt.MDBList != nil {
		run("MDBList linaspurinis/top-watched-movies-of-the-week", discovery.Feed{Kind: discovery.FeedMDBList, Media: discovery.Movie,
			Params: discovery.FeedParams{User: "linaspurinis", ListID: "top-watched-movies-of-the-week"}})
	}
	evidence["feeds"] = results
	evidence["failed"] = failed
	if out := os.Getenv("CF_LIVE_SMOKE_OUT"); out != "" {
		b, _ := json.MarshalIndent(evidence, "", "  ")
		if err := os.WriteFile(out, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, r := range results {
		t.Logf("%-55s %-16s items=%2d posters=%2d rated=%2d %s", r.Name, r.State, r.Items, r.Posters, r.Rated, r.Error)
	}
	if failed > 0 {
		t.Errorf("%d live feeds failed", failed)
	}
}
