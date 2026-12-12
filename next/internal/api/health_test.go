package api

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/cineforgarr/cineforgarr/next/internal/health"
	"github.com/cineforgarr/cineforgarr/next/internal/scheduler"
	"github.com/cineforgarr/cineforgarr/next/internal/television"
)

// Health consolidates warnings; acknowledging moves one out of the active
// list without changing the underlying work, a stale acknowledgement is
// refused, and the history is kept.
func TestHealthConsolidatesAndAcknowledges(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	hs, err := health.Open(ctx, filepath.Join(t.TempDir(), "health.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer hs.Close()
	h.srv.Health = hs
	h.h = h.srv.Handler()
	h.expect(h.do("GET", "/api/v1/health", nil), 401)
	h.signIn()

	// One scheduled search ended needing intervention.
	if _, _, err := h.srv.Scheduler.Enqueue(ctx, scheduler.Task{Kind: scheduler.KindMovieSearch, Subject: "movie:603", Origin: "manual", Priority: 50}, now); err != nil {
		t.Fatal(err)
	}
	ls, err := h.srv.Scheduler.Lease(ctx, scheduler.Conditions{}, now)
	if err != nil || len(ls) != 1 {
		t.Fatalf("lease %v %v", ls, err)
	}
	if err := h.srv.Scheduler.Complete(ctx, ls[0], scheduler.Outcome{Result: scheduler.NeedsIntervention, Detail: "uncertain submission"}, now); err != nil {
		t.Fatal(err)
	}
	view := func() health.View {
		var v health.View
		if err := json.Unmarshal(h.expectRaw(h.do("GET", "/api/v1/health", nil), 200), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	v := view()
	if len(v.Active) != 1 || v.Active[0].Key != "queue:movie_search:movie:603" || v.Active[0].Link != "/queue" {
		t.Fatalf("active: %+v", v.Active)
	}
	issue := v.Active[0]
	h.expect(h.do("POST", "/api/v1/health/acknowledgements", map[string]string{"key": issue.Key, "fingerprint": "0000"}), 409)
	h.expect(h.do("POST", "/api/v1/health/acknowledgements", map[string]string{"key": "queue:none", "fingerprint": issue.Fingerprint}), 409)
	h.expectRaw(h.do("POST", "/api/v1/health/acknowledgements", map[string]string{"key": issue.Key, "fingerprint": issue.Fingerprint}), 204)
	v = view()
	if len(v.Active) != 0 || len(v.Acknowledged) != 1 || v.Acknowledged[0].Ack.By != "warden" || len(v.History) != 1 {
		t.Fatalf("after acknowledgement: %+v", v)
	}
	// The work itself is untouched: still waiting for an operator.
	if ts, _ := h.srv.Scheduler.Tasks(ctx, []scheduler.State{scheduler.Intervention}, 10); len(ts) != 1 {
		t.Fatal("acknowledgement changed the task")
	}
	// Writes need the CSRF token like every other mutation.
	csrf := h.csrf
	h.csrf = ""
	h.expect(h.do("POST", "/api/v1/health/acknowledgements", map[string]string{"key": issue.Key, "fingerprint": issue.Fingerprint}), 403)
	h.csrf = csrf
}

// The calendar lists stored release and air dates for library titles in a
// bounded range, with recorded state; bad ranges are rejected.
func TestCalendarFromStoredDates(t *testing.T) {
	h := newHarness(t)
	h.signIn()
	type cal struct {
		Entries []struct {
			Date, Media, Title, Status string
			TMDBID                     int64 `json:"tmdb_id"`
			Season, Episode            int
			EpisodeTitle               string `json:"episode_title"`
			Monitored                  bool
		}
	}
	get := func(q string) cal {
		var c cal
		if err := json.Unmarshal(h.expectRaw(h.do("GET", "/api/v1/calendar?"+q, nil), 200), &c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	c := get("from=1999-03-01&to=1999-04-01")
	if len(c.Entries) != 1 || c.Entries[0].Media != "movie" || c.Entries[0].TMDBID != 603 || c.Entries[0].Date != "1999-03-31" || !c.Entries[0].Monitored || c.Entries[0].Status != "wanted" {
		t.Fatalf("movie: %+v", c.Entries)
	}
	c = get("from=2025-12-20&to=2026-01-10")
	if len(c.Entries) != 1 || c.Entries[0].Media != "episode" || c.Entries[0].TMDBID != 91 || c.Entries[0].Season != 1 || c.Entries[0].Episode != 1 || c.Entries[0].EpisodeTitle != "One" {
		t.Fatalf("episode: %+v", c.Entries)
	}
	// An episode airing after today is upcoming, whatever its monitoring.
	if err := h.srv.Acquire.RefreshSeries(context.Background(), seriesMeta{TMDBID: 92, TVDBID: 920, Title: "Fixture Later", Status: television.Continuing, Seasons: []int{1},
		Episodes: []television.Episode{{ID: 921, Number: television.Number{Season: 1, Episode: 1}, Title: "Soon", AirDate: "2026-06-20"}}}, 92, now); err != nil {
		t.Fatal(err)
	}
	if c := get("from=2026-06-15&to=2026-06-30"); len(c.Entries) != 1 || c.Entries[0].Status != "upcoming" || c.Entries[0].TMDBID != 92 {
		t.Fatalf("upcoming: %+v", c.Entries)
	}
	if c := get("from=2026-02-01&to=2026-03-01"); len(c.Entries) != 0 {
		t.Fatalf("empty range: %+v", c.Entries)
	}
	for _, bad := range []string{"from=2026-01-01&to=2025-12-01", "from=2026-01-01&to=2026-03-15", "from=x&to=2026-01-01", ""} {
		h.expect(h.do("GET", "/api/v1/calendar?"+bad, nil), 400)
	}
}
