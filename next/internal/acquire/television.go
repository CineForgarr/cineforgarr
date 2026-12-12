package acquire

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/television"
)

// RefreshSeries merges a bounded metadata snapshot without removing older
// episodes or changing their established identity. Renumbering conflicts are
// rejected transactionally until explicitly resolved by a future operator flow.
func (s *Store) RefreshSeries(ctx context.Context, p television.MetadataProvider, id int64, now time.Time) error {
	if p == nil || !television.ValidID(id) {
		return television.ErrInvalidMetadata
	}
	series, err := p.SeriesDetails(ctx, id)
	if err != nil {
		return err
	}
	if series.TMDBID != id {
		return television.ErrIdentityConflict
	}
	if err := series.Validate(); err != nil {
		return err
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		return refreshSeries(ctx, tx, series, now)
	})
}

func refreshSeries(ctx context.Context, tx *sql.Tx, series television.Series, now time.Time) error {
	id := series.TMDBID
	var tvdb, refreshed int64
	err := tx.QueryRowContext(ctx, `SELECT coalesce(tvdb_id,0),refreshed_at FROM tv_series WHERE tmdb_id=?`, id).Scan(&tvdb, &refreshed)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil && refreshed > now.UnixMilli() {
		return nil
	}
	if tvdb != 0 && series.TVDBID != 0 && series.TVDBID != tvdb {
		return television.ErrIdentityConflict
	}
	if tvdb == 0 {
		tvdb = series.TVDBID
	}
	if tvdb != 0 {
		var owner int64
		err := tx.QueryRowContext(ctx, "SELECT tmdb_id FROM tv_series WHERE tvdb_id=? AND tmdb_id<>?", tvdb, id).Scan(&owner)
		if err == nil {
			return television.ErrIdentityConflict
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO tv_series(tmdb_id,tvdb_id,title,status,refreshed_at)
			VALUES(?,nullif(?,0),?,?,?) ON CONFLICT(tmdb_id) DO UPDATE
			SET tvdb_id=excluded.tvdb_id,title=excluded.title,status=excluded.status,refreshed_at=excluded.refreshed_at`,
		id, tvdb, series.Title, series.Status, now.UnixMilli()); err != nil {
		return err
	}
	for _, season := range series.Seasons {
		if _, err := tx.ExecContext(ctx, "INSERT INTO tv_seasons(series,season) VALUES(?,?) ON CONFLICT DO NOTHING", id, season); err != nil {
			return err
		}
	}
	for _, e := range series.Episodes {
		if err := upsertEpisode(ctx, tx, id, e); err != nil {
			return err
		}
	}
	return nil
}

func upsertEpisode(ctx context.Context, tx *sql.Tx, seriesID int64, e television.Episode) error {
	var episodeOwner int64
	err := tx.QueryRowContext(ctx, `SELECT episode_id FROM tv_episodes WHERE series=? AND season=? AND episode=?`,
		seriesID, e.Season, e.Episode).Scan(&episodeOwner)
	if err == nil && episodeOwner != e.ID {
		return television.ErrIdentityConflict
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO tv_episodes(episode_id,series,season,episode,title,air_date) VALUES(?,?,?,?,?,?)
		ON CONFLICT(episode_id) DO UPDATE SET title=excluded.title,air_date=coalesce(nullif(excluded.air_date,''),tv_episodes.air_date)
		WHERE series=excluded.series AND season=excluded.season AND episode=excluded.episode`,
		e.ID, seriesID, e.Season, e.Episode, e.Title, e.AirDate)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return errors.Join(television.ErrIdentityConflict, err)
	}
	for _, key := range append([]television.AlternateNumber{{Scheme: "aired", Number: e.Number}}, e.Alternates...) {
		res, err := tx.ExecContext(ctx, `INSERT INTO tv_episode_keys(series,scheme,season,episode,episode_id) VALUES(?,?,?,?,?)
			ON CONFLICT(series,scheme,season,episode) DO UPDATE SET episode_id=excluded.episode_id
			WHERE episode_id=excluded.episode_id`, seriesID, key.Scheme, key.Season, key.Episode, e.ID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return errors.Join(television.ErrIdentityConflict, err)
		}
	}
	return nil
}

func (s *Store) ResolveEpisode(ctx context.Context, seriesID int64, scheme string, number television.Number) (television.Episode, error) {
	if !television.ValidID(seriesID) || !television.ValidScheme(scheme) {
		return television.Episode{}, television.ErrInvalidMetadata
	}
	var e television.Episode
	err := s.db.QueryRowContext(ctx, `SELECT e.episode_id,e.season,e.episode,e.title,e.air_date
		FROM tv_episode_keys k JOIN tv_episodes e ON e.episode_id=k.episode_id
		WHERE k.series=? AND k.scheme=? AND k.season=? AND k.episode=?`,
		seriesID, scheme, number.Season, number.Episode).Scan(&e.ID, &e.Season, &e.Episode, &e.Title, &e.AirDate)
	return e, err
}

func (s *Store) SetSeriesMonitoring(ctx context.Context, id int64, m television.Monitoring) error {
	if !television.ValidID(id) {
		return television.ErrInvalidMonitoring
	}
	if err := m.Validate(); err != nil {
		return err
	}
	data, err := json.Marshal(m)
	if err != nil || len(data) > 8192 {
		return television.ErrInvalidMonitoring
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		for _, n := range m.Seasons {
			var exists bool
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM tv_seasons WHERE series=? AND season=?)", id, n).Scan(&exists); err != nil {
				return err
			}
			if !exists {
				return television.ErrInvalidMonitoring
			}
		}
		for _, ep := range m.EpisodeIDs {
			var exists bool
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM tv_episodes WHERE series=? AND episode_id=?)", id, ep).Scan(&exists); err != nil {
				return err
			}
			if !exists {
				return television.ErrInvalidMonitoring
			}
		}
		res, err := tx.ExecContext(ctx, "UPDATE tv_series SET monitor=? WHERE tmdb_id=?", string(data), id)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err == nil && n != 1 {
			return sql.ErrNoRows
		}
		return err
	})
}

func (s *Store) SeriesMonitoring(ctx context.Context, id int64) (television.Monitoring, error) {
	var raw string
	if err := s.db.QueryRowContext(ctx, "SELECT monitor FROM tv_series WHERE tmdb_id=?", id).Scan(&raw); err != nil {
		return television.Monitoring{}, err
	}
	var m television.Monitoring
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return television.Monitoring{}, television.ErrInvalidMonitoring
	}
	return m, m.Validate()
}

// SeriesTVDB returns the stored TVDB identifier for a series, or zero.
func (s *Store) SeriesTVDB(ctx context.Context, id int64) (int64, error) {
	var tvdb int64
	err := s.db.QueryRowContext(ctx, `SELECT coalesce(tvdb_id,0) FROM tv_series WHERE tmdb_id=?`, id).Scan(&tvdb)
	return tvdb, err
}

// ReceiptRelease returns the persisted release reference bound to one exact
// backend receipt across movie attempts and TV submissions. Zero or several
// bindings are reported as sql.ErrNoRows or an ambiguity error.
func (s *Store) ReceiptRelease(ctx context.Context, receipt string) (string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT release FROM acquisition_attempts WHERE receipt=?
		UNION ALL SELECT release FROM tv_submissions WHERE receipt=? LIMIT 2`, receipt, receipt)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			return "", err
		}
		out = append(out, ref)
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	switch len(out) {
	case 0:
		return "", sql.ErrNoRows
	case 1:
		return out[0], nil
	}
	return "", errors.New("receipt is bound to more than one release")
}
