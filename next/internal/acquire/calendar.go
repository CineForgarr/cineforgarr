package acquire

import (
	"context"
	"errors"
	"sort"
	"time"
)

// CalendarEntry is one dated library event: a movie's release date or an
// episode's air date, with the state the library records for it.
type CalendarEntry struct {
	Date         string `json:"date"`
	Media        string `json:"media"` // movie | episode
	TMDBID       int64  `json:"tmdb_id"`
	Title        string `json:"title"`
	Season       int    `json:"season,omitempty"`
	Episode      int    `json:"episode,omitempty"`
	EpisodeTitle string `json:"episode_title,omitempty"`
	Monitored    bool   `json:"monitored"`
	// Status is available, acquiring, wanted, missing, unmonitored or
	// upcoming, derived only from recorded evidence.
	Status string `json:"status"`
}

// MaxCalendarDays bounds one calendar read.
const MaxCalendarDays = 62

var ErrCalendarRange = errors.New("calendar range must be 1-62 days with dates as YYYY-MM-DD")

// Calendar lists library movies released and episodes airing in [from, to],
// both inclusive, ordered by date. It reads stored metadata and state only;
// titles not in the library are never listed.
func (s *Store) Calendar(ctx context.Context, from, to string, now time.Time) ([]CalendarEntry, error) {
	f, err1 := time.Parse(time.DateOnly, from)
	t, err2 := time.Parse(time.DateOnly, to)
	if err1 != nil || err2 != nil || t.Before(f) || t.Sub(f) >= MaxCalendarDays*24*time.Hour {
		return nil, ErrCalendarRange
	}
	today := now.UTC().Format(time.DateOnly)
	out := []CalendarEntry{}
	movies, err := s.MovieSummaries(ctx, now)
	if err != nil {
		return nil, err
	}
	for _, m := range movies {
		if m.ReleaseDate < from || m.ReleaseDate > to || len(m.ReleaseDate) != len(time.DateOnly) {
			continue
		}
		status := m.Status
		if status == "unreleased" || (m.Monitored && m.ReleaseDate > today && status != "available" && status != "acquiring") {
			status = "upcoming"
		}
		out = append(out, CalendarEntry{Date: m.ReleaseDate, Media: "movie", TMDBID: m.TMDBID, Title: m.Title, Monitored: m.Monitored, Status: status})
	}
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT series FROM tv_episodes WHERE air_date>=? AND air_date<=?`, from, to)
	if err != nil {
		return nil, err
	}
	var series []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		series = append(series, id)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	for _, id := range series {
		d, err := s.SeriesDetail(ctx, id, now)
		if err != nil {
			return nil, err
		}
		for _, e := range d.Episodes {
			if e.AirDate < from || e.AirDate > to {
				continue
			}
			status := "unmonitored"
			switch {
			case e.Asset != "" && e.Availability == "missing":
				status = "missing"
			case e.Asset != "":
				status = "available"
			case e.Claimed:
				status = "acquiring"
			case e.AirDate > today:
				status = "upcoming"
			case e.Monitored:
				status = "wanted"
			}
			out = append(out, CalendarEntry{Date: e.AirDate, Media: "episode", TMDBID: id, Title: d.Title, Season: e.Season, Episode: e.Episode,
				EpisodeTitle: e.Title, Monitored: e.Monitored, Status: status})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Date != out[j].Date {
			return out[i].Date < out[j].Date
		}
		if out[i].Title != out[j].Title {
			return out[i].Title < out[j].Title
		}
		return out[i].Season*1000+out[i].Episode < out[j].Season*1000+out[j].Episode
	})
	return out, nil
}
