package autopilot

import (
	"context"
	"fmt"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/discovery"
)

// Progress shows the library against its goals.
type Progress struct {
	Movies          int  `json:"movies"`
	MaxMovies       int  `json:"max_movies"`
	Series          int  `json:"series"`
	MaxSeries       int  `json:"max_series"`
	AdmittedToday   int  `json:"admitted_today"`
	MaxAdmitsPerDay int  `json:"max_admissions_per_day"`
	WantedMovies    int  `json:"wanted_movies"`
	WantedSeasons   int  `json:"wanted_seasons"`
	Unobserved      int  `json:"unobserved_episodes"`
	StorageIncident bool `json:"storage_incident"`
	Proposals       int  `json:"proposals"`
	DiscoveryRules  int  `json:"discovery_rules"`
}

type Status struct {
	Mode        Mode     `json:"mode"`
	Explanation string   `json:"explanation"`
	Automation  bool     `json:"automation"`
	Progress    Progress `json:"progress"`
	Last        *Tick    `json:"last,omitempty"`
	Advice      []string `json:"advice"`
}

type Library interface {
	CatalogCounts(context.Context) (movies, series int, err error)
	Backlog(context.Context, time.Time) (acquire.Backlog, error)
}

// Status gathers the operator's view. Automation reports whether this
// process runs the Autopilot loop at all (CF_AUTOMATION).
func (p *Pilot) Status(ctx context.Context, lib Library, disc *discovery.Store, automation bool, now time.Time) (Status, error) {
	set, err := p.Store.Settings(ctx)
	if err != nil {
		return Status{}, err
	}
	st := Status{Mode: set.Mode, Explanation: set.Mode.Explain(), Automation: automation, Advice: []string{}}
	pr := &st.Progress
	if pr.Movies, pr.Series, err = lib.CatalogCounts(ctx); err != nil {
		return st, err
	}
	b, err := lib.Backlog(ctx, now)
	if err != nil {
		return st, err
	}
	pr.WantedMovies, pr.WantedSeasons, pr.Unobserved, pr.StorageIncident = len(b.Movies), len(b.Seasons), len(b.Unobserved), b.Suspended
	g, err := disc.Goals(ctx)
	if err != nil {
		return st, err
	}
	pr.MaxMovies, pr.MaxSeries, pr.MaxAdmitsPerDay = g.MaxMovies, g.MaxSeries, g.MaxAdmitsPerDay
	if pr.AdmittedToday, err = disc.AdmittedToday(ctx, now); err != nil {
		return st, err
	}
	props, err := disc.Proposals(ctx)
	if err != nil {
		return st, err
	}
	pr.Proposals = len(props)
	rules, err := disc.Rules(ctx)
	if err != nil {
		return st, err
	}
	for _, r := range rules {
		if r.Enabled {
			pr.DiscoveryRules++
		}
	}
	if j, err := p.Store.Journal(ctx, 1); err != nil {
		return st, err
	} else if len(j) == 1 {
		st.Last = &j[0]
	}
	st.Advice = advise(st)
	return st, nil
}

func advise(st Status) []string {
	var out []string
	pr := st.Progress
	if !st.Automation {
		out = append(out, "Automation is turned off for this server (CF_AUTOMATION=off), so Autopilot settings are saved but nothing runs.")
	}
	if pr.StorageIncident {
		out = append(out, "Storage is unhealthy: searching is paused until it recovers. Check Incidents on the overview.")
	}
	switch st.Mode {
	case Off:
		out = append(out, "Try Shadow mode first: it shows what Autopilot would do without changing anything.")
	case Shadow:
		out = append(out, "When the journal shows what you expect, switch to Assisted.")
	case Assisted:
		if pr.Proposals > 0 {
			out = append(out, fmt.Sprintf("%d discovered titles are waiting for your approval.", pr.Proposals))
		}
	}
	if pr.DiscoveryRules == 0 && (st.Mode == Assisted || st.Mode == Autonomous) {
		out = append(out, "No discovery rules are enabled, so no new titles will be found. Add one under Discovery.")
	}
	if pr.MaxMovies > 0 && pr.Movies >= pr.MaxMovies {
		out = append(out, "The movie goal is reached; discovery will not add more movies.")
	}
	if pr.MaxSeries > 0 && pr.Series >= pr.MaxSeries {
		out = append(out, "The series goal is reached; discovery will not add more series.")
	}
	if out == nil {
		out = []string{}
	}
	return out
}
