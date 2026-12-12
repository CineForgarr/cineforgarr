// Package collections evaluates bounded local smart-collection predicates.
// It has no provider or acquisition side effects.
package collections

import (
	"errors"
	"math"
	"strings"
)

type Movie struct {
	TMDBID     int64
	Year       int
	Genres     []string
	Popularity float64
}

type Rule struct {
	YearFrom, YearTo int
	GenresAll        []string
	GenresAny        []string
	GenresNone       []string
	MinPopularity    *float64
}

func (r Rule) Validate() error {
	if r.YearFrom < 0 || r.YearTo < 0 || (r.YearFrom > 0 && r.YearTo > 0 && r.YearFrom > r.YearTo) {
		return errors.New("invalid year range")
	}
	if r.MinPopularity != nil && (math.IsNaN(*r.MinPopularity) || math.IsInf(*r.MinPopularity, 0) || *r.MinPopularity < 0) {
		return errors.New("invalid popularity threshold")
	}
	if r.YearFrom == 0 && r.YearTo == 0 && len(r.GenresAll) == 0 && len(r.GenresAny) == 0 && len(r.GenresNone) == 0 && r.MinPopularity == nil {
		return errors.New("empty smart collection rule")
	}
	for _, list := range [][]string{r.GenresAll, r.GenresAny, r.GenresNone} {
		for _, g := range list {
			if strings.TrimSpace(g) == "" {
				return errors.New("genre cannot be empty")
			}
		}
	}
	return nil
}

func Match(r Rule, m Movie) bool {
	if r.Validate() != nil || m.TMDBID < 1 {
		return false
	}
	if m.Year > 0 && r.YearFrom > 0 && m.Year < r.YearFrom {
		return false
	}
	if m.Year > 0 && r.YearTo > 0 && m.Year > r.YearTo {
		return false
	}
	if r.MinPopularity != nil && m.Popularity < *r.MinPopularity {
		return false
	}
	genres := map[string]bool{}
	for _, g := range m.Genres {
		genres[strings.ToLower(strings.TrimSpace(g))] = true
	}
	for _, g := range r.GenresAll {
		if !genres[strings.ToLower(strings.TrimSpace(g))] {
			return false
		}
	}
	if len(r.GenresAny) > 0 {
		found := false
		for _, g := range r.GenresAny {
			if genres[strings.ToLower(strings.TrimSpace(g))] {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	for _, g := range r.GenresNone {
		if genres[strings.ToLower(strings.TrimSpace(g))] {
			return false
		}
	}
	return true
}
