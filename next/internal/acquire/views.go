package acquire

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/movies"
	"github.com/cineforgarr/cineforgarr/next/internal/release"
	"github.com/cineforgarr/cineforgarr/next/internal/television"
)

// Operator read models. They contain identities, states and quality labels
// only — never storage credentials, provider URLs or release download links.

type MovieSummary struct {
	TMDBID       int64  `json:"tmdb_id"`
	Title        string `json:"title"`
	Year         int    `json:"year"`
	ReleaseDate  string `json:"release_date,omitempty"`
	Monitored    bool   `json:"monitored"`
	Profile      string `json:"profile"`
	Root         string `json:"root"`
	Status       string `json:"status"` // available | acquiring | wanted | unmonitored | missing | unreleased
	Asset        string `json:"asset,omitempty"`
	Quality      string `json:"quality,omitempty"`
	QualityProof string `json:"quality_proof,omitempty"` // verified | advertised
	Availability string `json:"availability,omitempty"`
	JobState     string `json:"job_state,omitempty"`
}

func (s *Store) MovieSummaries(ctx context.Context, now time.Time) ([]MovieSummary, error) {
	policy, err := s.CatalogPolicy(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT r.tmdb_id, m.definition, r.monitored, r.profile_key, r.root_key,
		coalesce(a.asset_reference,''), coalesce(ma.verified_resolution,''), coalesce(ma.advertised_resolution,''), coalesce(ma.availability,''),
		coalesce((SELECT j.state FROM jobs j WHERE j.movie='tmdb:'||r.tmdb_id OR j.movie LIKE 'tmdb:'||r.tmdb_id||'~%' ORDER BY j.id DESC LIMIT 1),'')
		FROM movie_records r JOIN movie_metadata m ON m.tmdb_id=r.tmdb_id
		LEFT JOIN movie_active a ON a.tmdb_id=r.tmdb_id
		LEFT JOIN movie_assets ma ON ma.asset_reference=a.asset_reference
		WHERE r.removed_at IS NULL ORDER BY r.tmdb_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MovieSummary{}
	today := now.UTC().AddDate(0, 0, -policy.MovieDelayDays).Format(time.DateOnly)
	for rows.Next() {
		var v MovieSummary
		var def, verified, advertised string
		if err := rows.Scan(&v.TMDBID, &def, &v.Monitored, &v.Profile, &v.Root, &v.Asset, &verified, &advertised, &v.Availability, &v.JobState); err != nil {
			return nil, err
		}
		var md movies.Metadata
		if json.Unmarshal([]byte(def), &md) == nil {
			v.Title, v.Year, v.ReleaseDate = md.Title, md.Year(), md.ReleaseDate
		}
		switch {
		case verified != "":
			v.Quality, v.QualityProof = verified, "verified"
		case advertised != "":
			v.Quality, v.QualityProof = advertised, "advertised"
		}
		active := false
		switch v.JobState {
		case "requested", "admitted", "searching", "release_selected", "submitting", "submission_uncertain", "accepted", "acquiring", "backend_ready":
			active = true
		}
		switch {
		case v.Asset != "" && v.Availability == "missing":
			v.Status = "missing"
		case v.Asset != "":
			v.Status = "available"
		case active:
			v.Status = "acquiring"
		case !v.Monitored:
			v.Status = "unmonitored"
		case md.ReleaseDate != "" && md.ReleaseDate > today:
			v.Status = "unreleased"
		default:
			v.Status = "wanted"
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

type SeriesSummary struct {
	TMDBID         int64                 `json:"tmdb_id"`
	Title          string                `json:"title"`
	Status         string                `json:"status"`
	Monitoring     television.Monitoring `json:"monitoring"`
	Profile        string                `json:"profile"`
	Root           string                `json:"root"`
	Episodes       int                   `json:"episodes"`
	Available      int                   `json:"available"`
	Aired          int                   `json:"aired"`
	AiredAvailable int                   `json:"aired_available"`
}

func (s *Store) SeriesSummaries(ctx context.Context, now time.Time) ([]SeriesSummary, error) {
	today := now.UTC().Format(time.DateOnly)
	rows, err := s.db.QueryContext(ctx, `SELECT s.tmdb_id, s.title, s.status, s.monitor, coalesce(s.profile_key,''), s.root_key,
		(SELECT count(*) FROM tv_episodes e WHERE e.series=s.tmdb_id AND e.season>0),
		(SELECT count(*) FROM tv_episodes e JOIN tv_episode_active a ON a.episode_id=e.episode_id WHERE e.series=s.tmdb_id AND e.season>0),
		(SELECT count(*) FROM tv_episodes e WHERE e.series=s.tmdb_id AND e.season>0 AND e.air_date<>'' AND e.air_date<=?),
		(SELECT count(*) FROM tv_episodes e JOIN tv_episode_active a ON a.episode_id=e.episode_id
		 JOIN tv_availability v ON v.episode_id=e.episode_id AND v.state='available'
		 WHERE e.series=s.tmdb_id AND e.season>0 AND e.air_date<>'' AND e.air_date<=?)
		FROM tv_series s ORDER BY s.title, s.tmdb_id`, today, today)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SeriesSummary{}
	for rows.Next() {
		var v SeriesSummary
		var raw string
		if err := rows.Scan(&v.TMDBID, &v.Title, &v.Status, &raw, &v.Profile, &v.Root, &v.Episodes, &v.Available, &v.Aired, &v.AiredAvailable); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(raw), &v.Monitoring)
		out = append(out, v)
	}
	return out, rows.Err()
}

type EpisodeView struct {
	ID           int64  `json:"id"`
	Season       int    `json:"season"`
	Episode      int    `json:"episode"`
	Title        string `json:"title"`
	AirDate      string `json:"air_date"`
	Monitored    bool   `json:"monitored"`
	Decision     string `json:"decision"`
	Availability string `json:"availability"`
	Asset        string `json:"asset,omitempty"`
	Quality      string `json:"quality,omitempty"`
	QualityProof string `json:"quality_proof,omitempty"`
	Claimed      bool   `json:"claimed"`
}

type SeriesDetail struct {
	SeriesSummary
	Episodes []EpisodeView `json:"episode_list"`
}

func (s *Store) SeriesDetail(ctx context.Context, id int64, now time.Time) (SeriesDetail, error) {
	var d SeriesDetail
	all, err := s.SeriesSummaries(ctx, now)
	if err != nil {
		return d, err
	}
	found := false
	for _, v := range all {
		if v.TMDBID == id {
			d.SeriesSummary, found = v, true
		}
	}
	if !found {
		return d, sql.ErrNoRows
	}
	rows, err := s.db.QueryContext(ctx, `SELECT e.episode_id, e.season, e.episode, e.title, e.air_date,
		coalesce(av.state,'unobserved'), coalesce(av.observed_at,0), coalesce(a.asset_ref,''),
		coalesce(f.verified_resolution,''), coalesce(f.advertised_resolution,''),
		EXISTS(SELECT 1 FROM tv_episode_claims c WHERE c.episode_id=e.episode_id)
		FROM tv_episodes e LEFT JOIN tv_availability av ON av.episode_id=e.episode_id
		LEFT JOIN tv_episode_active a ON a.episode_id=e.episode_id
		LEFT JOIN tv_files f ON f.asset_ref=a.asset_ref
		WHERE e.series=? ORDER BY e.season, e.episode`, id)
	if err != nil {
		return d, err
	}
	defer rows.Close()
	d.Episodes = []EpisodeView{}
	fresh := now.Add(-24 * time.Hour).UnixMilli()
	for rows.Next() {
		var v EpisodeView
		var observed int64
		var verified, advertised string
		if err := rows.Scan(&v.ID, &v.Season, &v.Episode, &v.Title, &v.AirDate, &v.Availability, &observed, &v.Asset, &verified, &advertised, &v.Claimed); err != nil {
			return d, err
		}
		a := television.Availability(v.Availability)
		if observed < fresh {
			a = television.Unobserved
		}
		dec := d.Monitoring.Decide(television.Episode{ID: v.ID, Number: television.Number{Season: v.Season, Episode: v.Episode}, AirDate: v.AirDate}, a, now)
		v.Monitored, v.Decision = dec.Monitored, dec.Reason
		switch {
		case verified != "":
			v.Quality, v.QualityProof = verified, "verified"
		case advertised != "":
			v.Quality, v.QualityProof = advertised, "advertised"
		}
		d.Episodes = append(d.Episodes, v)
	}
	return d, rows.Err()
}

func (s *Store) Profiles(ctx context.Context) ([]release.Profile, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT definition FROM quality_profiles ORDER BY profile_key")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []release.Profile{}
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var p release.Profile
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			return nil, errors.New("invalid stored quality profile")
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// CatalogMembership reports whether a title is in the library and whether
// the operator removed it (removed titles must not be re-added automatically).
func (s *Store) CatalogMembership(ctx context.Context, media string, id int64) (present, removed bool, err error) {
	switch media {
	case "movie":
		var removedAt sql.NullInt64
		err = s.db.QueryRowContext(ctx, "SELECT removed_at FROM movie_records WHERE tmdb_id=?", id).Scan(&removedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return false, false, nil
		}
		return err == nil && !removedAt.Valid, removedAt.Valid, err
	case "series":
		err = s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM tv_series WHERE tmdb_id=?)", id).Scan(&present)
		return present, false, err
	}
	return false, false, errors.New("unknown media type")
}

// CatalogCounts returns active library sizes for library-goal limits.
func (s *Store) CatalogCounts(ctx context.Context) (movieCount, seriesCount int, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM movie_records WHERE removed_at IS NULL), (SELECT count(*) FROM tv_series)`).
		Scan(&movieCount, &seriesCount)
	return movieCount, seriesCount, err
}
