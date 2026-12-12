// Package television owns series, seasons, episode numbers and monitoring,
// separately from release-title heuristics or the movie catalog.
package television

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"
)

var (
	ErrInvalidMetadata   = errors.New("invalid television metadata")
	ErrIdentityConflict  = errors.New("ambiguous television identity")
	ErrInvalidMonitoring = errors.New("invalid television monitoring rule")
)

type Status string

const (
	Continuing Status = "continuing"
	Ended      Status = "ended"
	Unknown    Status = "unknown"
)

type Number struct {
	Season  int `json:"season"`
	Episode int `json:"episode"`
}

func (n Number) valid() bool {
	return n.Season >= 0 && n.Season <= 999 && n.Episode >= 1 && n.Episode <= 9999
}

type AlternateNumber struct {
	Scheme string `json:"scheme"`
	Number
}

type Episode struct {
	ID int64 `json:"id"`
	Number
	Title      string            `json:"title"`
	AirDate    string            `json:"air_date,omitempty"`
	Alternates []AlternateNumber `json:"alternate_numbers,omitempty"`
}

type Series struct {
	TMDBID   int64     `json:"tmdb_id"`
	TVDBID   int64     `json:"tvdb_id,omitempty"`
	Title    string    `json:"title"`
	Status   Status    `json:"status"`
	Seasons  []int     `json:"seasons"`
	Episodes []Episode `json:"episodes,omitempty"`
}

// MetadataProvider can map another vendor's canonical episode metadata into
// this structure without enabling that vendor or assuming its API rights.
type MetadataProvider interface {
	SeriesDetails(context.Context, int64) (Series, error)
}

// Searcher finds catalog series by title. Optional, like movies.Searcher;
// results need not carry episodes.
type Searcher interface {
	SearchSeries(ctx context.Context, query string, limit int) ([]Series, error)
}

func ValidID(id int64) bool { return id > 0 && id <= 1<<31-1 }

func ValidScheme(key string) bool {
	return len(key) > 0 && len(key) <= 24 && strings.IndexFunc(key, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-'
	}) == -1
}

func validTitle(v string) bool {
	return len(v) <= 250 && strings.TrimSpace(v) != "" && strings.IndexFunc(v, unicode.IsControl) == -1
}

func (s Series) Validate() error {
	if !ValidID(s.TMDBID) || (s.TVDBID != 0 && !ValidID(s.TVDBID)) || !validTitle(s.Title) ||
		(s.Status != Continuing && s.Status != Ended && s.Status != Unknown) ||
		len(s.Seasons) > 1000 || len(s.Episodes) > 2000 {
		return ErrInvalidMetadata
	}
	seasons, ids, numbers := map[int]bool{}, map[int64]bool{}, map[AlternateNumber]bool{}
	for _, n := range s.Seasons {
		if n < 0 || n > 999 || seasons[n] {
			return ErrInvalidMetadata
		}
		seasons[n] = true
	}
	for _, e := range s.Episodes {
		if !ValidID(e.ID) || !e.Number.valid() || !seasons[e.Season] || !validTitle(e.Title) || len(e.Alternates) > 5 {
			return ErrInvalidMetadata
		}
		if e.AirDate != "" {
			when, err := time.Parse(time.DateOnly, e.AirDate)
			if err != nil || when.Year() < 1900 || when.Year() > 2200 {
				return ErrInvalidMetadata
			}
		}
		allNumbers := append([]AlternateNumber{{Scheme: "aired", Number: e.Number}}, e.Alternates...)
		for i, key := range allNumbers {
			if !ValidScheme(key.Scheme) || (i > 0 && key.Scheme == "aired") || !key.Number.valid() {
				return ErrInvalidMetadata
			}
			if numbers[key] {
				return ErrIdentityConflict
			}
			numbers[key] = true
		}
		if ids[e.ID] {
			return ErrIdentityConflict
		}
		ids[e.ID] = true
	}
	return nil
}

type Mode string

const (
	None     Mode = "none"
	All      Mode = "all"
	Seasons  Mode = "seasons"
	Episodes Mode = "episodes"
	Future   Mode = "future"
	Missing  Mode = "missing"
	Existing Mode = "existing"
)

type Monitoring struct {
	Mode            Mode    `json:"mode"`
	Seasons         []int   `json:"seasons,omitempty"`
	EpisodeIDs      []int64 `json:"episode_ids,omitempty"`
	StartedOn       string  `json:"started_on,omitempty"`
	IncludeSpecials bool    `json:"include_specials"`
}

func (m Monitoring) Validate() error {
	switch m.Mode {
	case None, All, Seasons, Episodes, Future, Missing, Existing:
	default:
		return ErrInvalidMonitoring
	}
	if (m.Mode == Seasons) != (len(m.Seasons) > 0) || len(m.Seasons) > 100 ||
		(m.Mode == Episodes) != (len(m.EpisodeIDs) > 0) || len(m.EpisodeIDs) > 500 ||
		(m.Mode == Future) != (m.StartedOn != "") {
		return ErrInvalidMonitoring
	}
	if m.Mode == Future {
		if _, err := time.Parse(time.DateOnly, m.StartedOn); err != nil {
			return ErrInvalidMonitoring
		}
	}
	for _, n := range m.Seasons {
		if n < 0 || n > 999 {
			return ErrInvalidMonitoring
		}
	}
	for _, id := range m.EpisodeIDs {
		if !ValidID(id) {
			return ErrInvalidMonitoring
		}
	}
	return nil
}

type Availability string

const (
	Unobserved  Availability = "unobserved"
	Absent      Availability = "verified_absent"
	Available   Availability = "available"
	Unavailable Availability = "storage_unavailable"
)

// Decision explains monitoring independently from acquisition and upgrade
// policy. Unknown/outage evidence never becomes an eligible missing episode.
type Decision struct {
	Monitored bool   `json:"monitored"`
	Eligible  bool   `json:"search_eligible"`
	Reason    string `json:"reason"`
}

func (m Monitoring) Decide(e Episode, a Availability, now time.Time) Decision {
	if m.Validate() != nil {
		return Decision{Reason: "invalid_monitoring"}
	}
	if e.Season == 0 && !m.IncludeSpecials {
		return Decision{Reason: "specials_excluded"}
	}
	monitor := false
	switch m.Mode {
	case All:
		monitor = true
	case Seasons:
		monitor = slices.Contains(m.Seasons, e.Season)
	case Episodes:
		monitor = slices.Contains(m.EpisodeIDs, e.ID)
	case Future:
		monitor = e.AirDate != "" && e.AirDate >= m.StartedOn
	case Missing:
		monitor = a == Absent
	case Existing:
		monitor = a == Available
	}
	if !monitor {
		if a == Unavailable {
			return Decision{Reason: "storage_unavailable"}
		}
		return Decision{Reason: "not_in_monitoring_rule"}
	}
	d := Decision{Monitored: true}
	switch {
	case e.AirDate == "":
		d.Reason = "unknown_air_date"
	case e.AirDate > now.UTC().Format(time.DateOnly):
		d.Reason = "unaired"
	case a == Available:
		d.Reason = "already_available"
	case a == Unavailable:
		d.Reason = "storage_unavailable"
	case a != Absent:
		d.Reason = "availability_unobserved"
	default:
		d.Eligible, d.Reason = true, "verified_missing"
	}
	return d
}
