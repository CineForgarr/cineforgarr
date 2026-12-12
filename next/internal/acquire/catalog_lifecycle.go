package acquire

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/movies"
	"github.com/cineforgarr/cineforgarr/next/internal/television"
)

type CatalogLifecyclePolicy struct {
	MovieDelayDays int `json:"movie_delay_days"`
}

var ErrCatalogPolicy = errors.New("movie_delay_days must be between 0 and 90")

type rowQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func catalogPolicy(ctx context.Context, q rowQueryer) (CatalogLifecyclePolicy, error) {
	var p CatalogLifecyclePolicy
	err := q.QueryRowContext(ctx, "SELECT movie_delay_days FROM catalog_policy WHERE id=1").Scan(&p.MovieDelayDays)
	return p, err
}

func (s *Store) CatalogPolicy(ctx context.Context) (CatalogLifecyclePolicy, error) {
	return catalogPolicy(ctx, s.db)
}
func (s *Store) SetCatalogPolicy(ctx context.Context, p CatalogLifecyclePolicy) error {
	if p.MovieDelayDays < 0 || p.MovieDelayDays > 90 {
		return ErrCatalogPolicy
	}
	_, err := s.db.ExecContext(ctx, "UPDATE catalog_policy SET movie_delay_days=? WHERE id=1", p.MovieDelayDays)
	return err
}

func movieReleaseEligibility(ctx context.Context, q rowQueryer, r movies.Record, now time.Time) (string, error) {
	p, err := catalogPolicy(ctx, q)
	if err != nil {
		return "", err
	}
	return r.SearchEligibility(now.UTC().AddDate(0, 0, -p.MovieDelayDays)), nil
}

type CatalogRefreshStatus struct {
	Media       string `json:"media"`
	TMDBID      int64  `json:"tmdb_id"`
	AttemptedAt int64  `json:"attempted_at"`
	NextAt      int64  `json:"next_at"`
	State       string `json:"state"`
	Failures    int    `json:"failures"`
}

func (s *Store) CatalogRefreshStatus(ctx context.Context) ([]CatalogRefreshStatus, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT media,tmdb_id,attempted_at,next_at,state,failures FROM catalog_refresh ORDER BY attempted_at DESC,media,tmdb_id LIMIT 100")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CatalogRefreshStatus{}
	for rows.Next() {
		var r CatalogRefreshStatus
		if err := rows.Scan(&r.Media, &r.TMDBID, &r.AttemptedAt, &r.NextAt, &r.State, &r.Failures); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

type CatalogProviders struct {
	Movies movies.MetadataProvider
	Series television.MetadataProvider
	// FixtureEmptyRoot authorizes new episode absence only for a
	// deliberately empty synthetic library, never for live storage.
	FixtureEmptyRoot func(string) bool
}

// RefreshCatalogOnce durably leases at most one due title. Provider calls
// are outside the SQLite transaction and failures cannot alter the catalog.
func (s *Store) RefreshCatalogOnce(ctx context.Context, p CatalogProviders, now time.Time) (bool, error) {
	var r CatalogRefreshStatus
	var root string
	var cadenceMS int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
		n := now.UnixMilli()
		// Credentials and rate limits may be shared across titles. Respect
		// a durable provider-wide hold before scheduling any other title.
		var held bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM catalog_refresh
			WHERE state IN ('refreshing','provider_rate_limited','provider_authentication') AND next_at>?)`, n).Scan(&held); err != nil {
			return err
		}
		if held {
			return sql.ErrNoRows
		}
		err := tx.QueryRowContext(ctx, `SELECT q.media,q.tmdb_id,q.root,q.cadence,coalesce(c.failures,0)
			FROM (
			 SELECT 'movie' media,r.tmdb_id,r.root_key root,m.refreshed_at,604800000 cadence
			 FROM movie_records r JOIN movie_metadata m ON m.tmdb_id=r.tmdb_id
			 WHERE ? AND r.monitored=1 AND r.removed_at IS NULL
			 UNION ALL
			 SELECT 'series',tmdb_id,root_key,refreshed_at,CASE status WHEN 'ended' THEN 2592000000 ELSE 86400000 END
			 FROM tv_series WHERE ? AND json_extract(monitor,'$.mode')<>'none' AND root_key<>''
			) q LEFT JOIN catalog_refresh c ON c.media=q.media AND c.tmdb_id=q.tmdb_id
			WHERE coalesce(c.next_at,q.refreshed_at+q.cadence)<=?
			ORDER BY coalesce(c.next_at,q.refreshed_at+q.cadence),q.media,q.tmdb_id LIMIT 1`, p.Movies != nil, p.Series != nil, n).
			Scan(&r.Media, &r.TMDBID, &root, &cadenceMS, &r.Failures)
		if err != nil {
			return err
		}
		r.AttemptedAt = n
		_, err = tx.ExecContext(ctx, `INSERT INTO catalog_refresh(media,tmdb_id,attempted_at,next_at,state) VALUES(?,?,?,?,'refreshing')
			ON CONFLICT(media,tmdb_id) DO UPDATE SET attempted_at=excluded.attempted_at,next_at=excluded.next_at,state=excluded.state`,
			r.Media, r.TMDBID, n, now.Add(15*time.Minute).UnixMilli())
		return err
	})
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if r.Media == "movie" {
		err = s.RefreshMovie(ctx, p.Movies, r.TMDBID, now)
	} else {
		empty := p.FixtureEmptyRoot != nil && p.FixtureEmptyRoot(root)
		err = s.refreshCatalogSeries(ctx, p.Series, r.TMDBID, empty, now)
	}
	if ctx.Err() != nil {
		return true, ctx.Err()
	}
	state, delay, failures := "updated", time.Duration(cadenceMS)*time.Millisecond, 0
	if err != nil {
		failures = min(r.Failures+1, 10)
		switch {
		case errors.Is(err, movies.ErrMetadataRateLimit):
			state, delay = "provider_rate_limited", time.Hour
		case errors.Is(err, movies.ErrMetadataAuth):
			state, delay = "provider_authentication", 24*time.Hour
		case errors.Is(err, movies.ErrIdentityConflict), errors.Is(err, television.ErrIdentityConflict), errors.Is(err, television.ErrInvalidMetadata), errors.Is(err, movies.ErrInvalidMetadata):
			state, delay = "metadata_needs_review", 24*time.Hour
		default:
			state, delay = "provider_unavailable", min(15*time.Minute*time.Duration(1<<min(failures-1, 7)), 24*time.Hour)
		}
	}
	_, writeErr := s.db.ExecContext(ctx, `UPDATE catalog_refresh SET state=?,failures=?,next_at=? WHERE media=? AND tmdb_id=? AND attempted_at=?`,
		state, failures, now.Add(delay).UnixMilli(), r.Media, r.TMDBID, r.AttemptedAt)
	return true, writeErr
}

func (s *Store) refreshCatalogSeries(ctx context.Context, p television.MetadataProvider, id int64, empty bool, now time.Time) error {
	md, err := p.SeriesDetails(ctx, id)
	if err != nil {
		return err
	}
	if md.TMDBID != id {
		return television.ErrIdentityConflict
	}
	if err := md.Validate(); err != nil {
		return err
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, "SELECT episode_id,air_date FROM tv_episodes WHERE series=?", id)
		if err != nil {
			return err
		}
		previous := map[int64]string{}
		for rows.Next() {
			var ep int64
			var date string
			if err := rows.Scan(&ep, &date); err != nil {
				rows.Close()
				return err
			}
			previous[ep] = date
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if err := rows.Err(); err != nil {
			return err
		}
		var newIDs, nowAired []int64
		today := now.UTC().Format(time.DateOnly)
		for _, ep := range md.Episodes {
			before, exists := previous[ep.ID]
			if !exists {
				newIDs = append(newIDs, ep.ID)
			} else if (before == "" || before > today) && ep.AirDate != "" && ep.AirDate <= today {
				nowAired = append(nowAired, ep.ID)
			}
		}
		if err := refreshSeries(ctx, tx, md, now); err != nil {
			return err
		}
		if len(newIDs)+len(nowAired) > 8 {
			// A large change does not revoke active imports or observed media.
			// Require fresh absence evidence before advancing the dated episodes.
			ids, err := json.Marshal(nowAired)
			if err != nil {
				return err
			}
			_, err = tx.ExecContext(ctx, `UPDATE tv_availability SET state='unobserved',observed_at=?
				WHERE state='verified_absent' AND episode_id IN (SELECT value FROM json_each(?))`, now.UnixMilli(), string(ids))
			return err
		}
		if !empty {
			return nil
		}
		// Only renew synthetic absence that the fixture already supplied.
		// Never infer absence merely because a real catalog gained an episode.
		if _, err := tx.ExecContext(ctx, `UPDATE tv_availability SET observed_at=? WHERE state='verified_absent'
			AND episode_id IN (SELECT episode_id FROM tv_episodes WHERE series=?)`, now.UnixMilli(), id); err != nil {
			return err
		}
		for _, ep := range newIDs {
			if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO tv_availability(episode_id,state,observed_at) VALUES(?,'verified_absent',?)", ep, now.UnixMilli()); err != nil {
				return err
			}
		}
		return nil
	})
}
