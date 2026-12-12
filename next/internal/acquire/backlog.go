package acquire

import (
	"context"
	"encoding/json"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/movies"
	"github.com/cineforgarr/cineforgarr/next/internal/release"
	"github.com/cineforgarr/cineforgarr/next/internal/television"
)

// WantedMovie is a monitored movie with no active asset and no acquisition
// in progress.
type WantedMovie struct {
	TMDBID      int64  `json:"tmdb_id"`
	ReleaseDate string `json:"release_date,omitempty"`
	Profile     string `json:"profile"`
	Root        string `json:"root"`
}

// WantedSeason groups monitored, aired, verified-missing episodes of one
// season that are neither active nor claimed.
type WantedSeason struct {
	Series      int64   `json:"series"`
	Season      int     `json:"season"`
	Episodes    []int64 `json:"episodes"`
	NewestAired string  `json:"newest_air_date"`
	Profile     string  `json:"profile"`
	Root        string  `json:"root"`
}

type WantedEpisodeUpgrade struct {
	Series          int64
	Season, Episode int
	Root, Profile   string
	Shared          bool
}

// Backlog is a read-only snapshot of acquisition work that monitoring allows.
// While a storage incident is open it is empty and Suspended is set: no
// absence evidence is trusted during an outage.
type Backlog struct {
	Suspended     bool                   `json:"suspended"`
	Movies        []WantedMovie          `json:"movies"`
	Seasons       []WantedSeason         `json:"seasons"`
	MovieUpgrades []WantedMovie          `json:"-"`
	TVUpgrades    []WantedEpisodeUpgrade `json:"-"`
	// Unobserved counts monitored aired episodes whose availability has not
	// been verified recently; they need an availability check, not a search.
	Unobserved []int64 `json:"unobserved_episodes"`
}

func (s *Store) Backlog(ctx context.Context, now time.Time) (Backlog, error) {
	var b Backlog
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return b, err
	}
	defer tx.Rollback()
	var open bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM storage_incidents WHERE closed_at IS NULL AND root_key='')").Scan(&open); err != nil {
		return b, err
	}
	if open {
		b.Suspended = true
		return b, nil
	}
	policy, err := catalogPolicy(ctx, tx)
	if err != nil {
		return b, err
	}
	eligibleDate := now.UTC().AddDate(0, 0, -policy.MovieDelayDays).Format(time.DateOnly)
	rows, err := tx.QueryContext(ctx, `SELECT r.tmdb_id, m.definition, r.profile_key, r.root_key FROM movie_records r
		JOIN movie_metadata m ON m.tmdb_id=r.tmdb_id
		WHERE r.monitored=1 AND r.removed_at IS NULL
		AND NOT EXISTS(SELECT 1 FROM storage_incidents i WHERE i.root_key=r.root_key AND i.closed_at IS NULL)
		AND NOT EXISTS(SELECT 1 FROM movie_active a WHERE a.tmdb_id=r.tmdb_id)
		AND NOT EXISTS(SELECT 1 FROM jobs j WHERE (j.movie='tmdb:'||r.tmdb_id OR j.movie LIKE 'tmdb:'||r.tmdb_id||'~%')
			AND j.state IN `+activeMovieStates+`)
		ORDER BY r.tmdb_id`)
	if err != nil {
		return b, err
	}
	for rows.Next() {
		var w WantedMovie
		var def string
		if err := rows.Scan(&w.TMDBID, &def, &w.Profile, &w.Root); err != nil {
			rows.Close()
			return b, err
		}
		var md movies.Metadata
		if json.Unmarshal([]byte(def), &md) == nil {
			w.ReleaseDate = md.ReleaseDate
		}
		if w.ReleaseDate == "" || w.ReleaseDate > eligibleDate {
			continue
		}
		b.Movies = append(b.Movies, w)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return b, err
	}
	rows, err = tx.QueryContext(ctx, `SELECT r.tmdb_id,r.profile_key,r.root_key,a.verified_resolution,p.definition
		FROM movie_records r JOIN movie_active x ON x.tmdb_id=r.tmdb_id JOIN movie_assets a ON a.asset_reference=x.asset_reference
		JOIN quality_profiles p ON p.profile_key=r.profile_key
		WHERE r.removed_at IS NULL AND r.monitored=1 AND a.availability='available'
		  AND a.availability_at BETWEEN ? AND ? AND a.verified_resolution<>''
		  AND NOT EXISTS(SELECT 1 FROM storage_incidents i WHERE i.root_key=r.root_key AND i.closed_at IS NULL)
		  AND NOT EXISTS(SELECT 1 FROM jobs j WHERE (j.movie='tmdb:'||r.tmdb_id OR j.movie LIKE 'tmdb:'||r.tmdb_id||'~%')
			AND j.state IN `+activeMovieStates+`)
		  AND NOT EXISTS(SELECT 1 FROM movie_generations g JOIN jobs j ON j.id=g.job
			WHERE g.replaces_asset=x.asset_reference AND j.state='requires_intervention')
		ORDER BY r.tmdb_id`, now.Add(-24*time.Hour).UnixMilli(), now.UnixMilli())
	if err != nil {
		return b, err
	}
	for rows.Next() {
		var w WantedMovie
		var verified, definition string
		if err := rows.Scan(&w.TMDBID, &w.Profile, &w.Root, &verified, &definition); err != nil {
			rows.Close()
			return b, err
		}
		var profile release.Profile
		if json.Unmarshal([]byte(definition), &profile) == nil && profile.Validate() == nil && profile.CutoffStatus(verified) == "below" {
			b.MovieUpgrades = append(b.MovieUpgrades, w)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return b, err
	}

	type seriesRow struct {
		id            int64
		m             television.Monitoring
		profile, root string
	}
	var series []seriesRow
	rows, err = tx.QueryContext(ctx, `SELECT tmdb_id, monitor, coalesce(profile_key,''), root_key FROM tv_series s
		WHERE NOT EXISTS(SELECT 1 FROM storage_incidents i WHERE i.root_key=s.root_key AND i.closed_at IS NULL) ORDER BY tmdb_id`)
	if err != nil {
		return b, err
	}
	for rows.Next() {
		var r seriesRow
		var raw string
		if err := rows.Scan(&r.id, &raw, &r.profile, &r.root); err != nil {
			rows.Close()
			return b, err
		}
		if json.Unmarshal([]byte(raw), &r.m) != nil || r.m.Validate() != nil || r.m.Mode == television.None {
			continue
		}
		series = append(series, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return b, err
	}
	fresh := now.Add(-24 * time.Hour).UnixMilli()
	for _, sr := range series {
		rows, err := tx.QueryContext(ctx, `SELECT e.episode_id, e.season, e.episode, e.air_date, coalesce(a.state,'unobserved'), coalesce(a.observed_at,0)
			FROM tv_episodes e LEFT JOIN tv_availability a ON a.episode_id=e.episode_id
			WHERE e.series=?
			AND NOT EXISTS(SELECT 1 FROM tv_episode_active x WHERE x.episode_id=e.episode_id)
			AND NOT EXISTS(SELECT 1 FROM tv_episode_claims c WHERE c.episode_id=e.episode_id)
			ORDER BY e.season, e.episode`, sr.id)
		if err != nil {
			return b, err
		}
		bySeason := map[int]*WantedSeason{}
		var order []int
		for rows.Next() {
			var e television.Episode
			var a television.Availability
			var observed int64
			if err := rows.Scan(&e.ID, &e.Season, &e.Episode, &e.AirDate, &a, &observed); err != nil {
				rows.Close()
				return b, err
			}
			if observed < fresh || observed > now.UnixMilli() {
				a = television.Unobserved
			}
			d := sr.m.Decide(e, a, now)
			switch {
			case d.Eligible:
				w := bySeason[e.Season]
				if w == nil {
					w = &WantedSeason{Series: sr.id, Season: e.Season, Profile: sr.profile, Root: sr.root}
					bySeason[e.Season] = w
					order = append(order, e.Season)
				}
				w.Episodes = append(w.Episodes, e.ID)
				w.NewestAired = max(w.NewestAired, e.AirDate)
			case d.Monitored && d.Reason == "availability_unobserved":
				b.Unobserved = append(b.Unobserved, e.ID)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return b, err
		}
		for _, season := range order {
			b.Seasons = append(b.Seasons, *bySeason[season])
		}
		if sr.profile == "" {
			continue
		}
		p, err := loadProfile(ctx, tx, sr.profile)
		if err != nil || !p.AllowUpgrades {
			continue
		}
		rows, err = tx.QueryContext(ctx, `SELECT e.episode_id,e.season,e.episode,e.air_date,f.verified_resolution,
			(SELECT count(*)>1 FROM tv_episode_active a2 WHERE a2.asset_ref=a.asset_ref)
			FROM tv_episodes e JOIN tv_episode_active a ON a.episode_id=e.episode_id
			JOIN tv_files f ON f.asset_ref=a.asset_ref JOIN tv_availability v ON v.episode_id=e.episode_id
			WHERE e.series=? AND v.state='available' AND v.observed_at BETWEEN ? AND ?
			  AND f.verified_resolution<>''
			  AND NOT EXISTS(SELECT 1 FROM tv_episode_claims c WHERE c.episode_id=e.episode_id)
			ORDER BY e.season,e.episode LIMIT 500`, sr.id, fresh, now.UnixMilli())
		if err != nil {
			return b, err
		}
		for rows.Next() {
			var ep television.Episode
			var verified string
			var shared bool
			if err := rows.Scan(&ep.ID, &ep.Season, &ep.Episode, &ep.AirDate, &verified, &shared); err != nil {
				rows.Close()
				return b, err
			}
			if ep.AirDate != "" && ep.AirDate <= now.UTC().Format(time.DateOnly) && sr.m.Decide(ep, television.Available, now).Monitored &&
				p.CutoffStatus(verified) == "below" {
				b.TVUpgrades = append(b.TVUpgrades, WantedEpisodeUpgrade{sr.id, ep.Season, ep.Episode, sr.root, sr.profile, shared})
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return b, err
		}
	}
	return b, nil
}
