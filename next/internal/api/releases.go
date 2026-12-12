package api

import (
	"database/sql"
	"errors"
	"net/http"
	"strconv"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/operatorflow"
)

func scope(r *http.Request, media string) (season, episode int, err error) {
	if media == "movies" {
		return
	}
	if season, err = strconv.Atoi(r.URL.Query().Get("season")); err != nil || season < 0 || season > 999 {
		return 0, 0, badRequest("valid season required")
	}
	if e := r.URL.Query().Get("episode"); e != "" {
		if episode, err = strconv.Atoi(e); err != nil || episode < 1 || episode > 9999 {
			return 0, 0, badRequest("invalid episode")
		}
	}
	return
}

func (s *Server) releaseFailure(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, operatorflow.ErrSiloNotReady) {
		writeError(w, http.StatusServiceUnavailable, operatorflow.ErrSiloNotReady.Error())
		return
	}
	if errors.Is(err, sql.ErrNoRows) {
		s.fail(w, r, err)
		return
	}
	if errors.Is(err, acquire.ErrReleaseCooldown) {
		writeError(w, http.StatusConflict, "release is cooling down after a definitive failure and cannot be selected yet")
		return
	}
	if errors.Is(err, operatorflow.ErrReleaseSelection) || errors.Is(err, acquire.ErrEpisodeIneligible) ||
		errors.Is(err, acquire.ErrConflictingIntent) || errors.Is(err, acquire.ErrMovieNotEligible) ||
		errors.Is(err, acquire.ErrRerequestUnconfirmed) {
		writeError(w, http.StatusConflict, "release, title or scope is no longer eligible")
		return
	}
	var f *acquire.Fault
	if errors.As(err, &f) {
		writeError(w, http.StatusBadGateway, "fixture indexer request failed: "+string(f.Class))
		return
	}
	s.fail(w, r, err)
}

func (s *Server) releaseRoutes(m *http.ServeMux) {
	for _, media := range []string{"movies", "series"} {
		base := "/api/v1/" + media + "/{id}/releases"
		m.HandleFunc("GET "+base, func(w http.ResponseWriter, r *http.Request) {
			if s.ReleaseFlow == nil {
				writeError(w, http.StatusConflict, "fixture release search is not enabled")
				return
			}
			id, err := pathID(r)
			if err != nil {
				s.fail(w, r, err)
				return
			}
			season, episode, err := scope(r, media)
			if err != nil {
				s.fail(w, r, err)
				return
			}
			out, err := s.ReleaseFlow.Preview(r.Context(), media, id, season, episode)
			if err != nil {
				s.releaseFailure(w, r, err)
				return
			}
			writeJSON(w, http.StatusOK, out)
		})
		m.HandleFunc("POST "+base+"/select", func(w http.ResponseWriter, r *http.Request) {
			if s.ReleaseFlow == nil {
				writeError(w, http.StatusConflict, "fixture release selection is not enabled")
				return
			}
			id, err := pathID(r)
			if err != nil {
				s.fail(w, r, err)
				return
			}
			season, episode, err := scope(r, media)
			if err != nil {
				s.fail(w, r, err)
				return
			}
			var body struct {
				ID      string `json:"candidate_id"`
				Confirm bool   `json:"confirm"`
			}
			if !decode(w, r, &body) {
				return
			}
			if !body.Confirm || body.ID == "" || len(body.ID) > 128 {
				s.fail(w, r, badRequest("candidate and explicit confirmation required"))
				return
			}
			job, err := s.ReleaseFlow.Select(r.Context(), media, id, season, episode, body.ID)
			if err != nil {
				s.releaseFailure(w, r, err)
				return
			}
			writeJSON(w, http.StatusAccepted, map[string]int64{"acquisition": job})
		})
	}
	m.HandleFunc("POST /api/v1/movies/{id}/rerequest", func(w http.ResponseWriter, r *http.Request) {
		if s.ReleaseFlow == nil {
			writeError(w, http.StatusConflict, "fixture acquisition is not enabled")
			return
		}
		id, err := pathID(r)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		var body struct {
			Confirm bool `json:"confirm"`
		}
		if !decode(w, r, &body) {
			return
		}
		if !body.Confirm {
			s.fail(w, r, badRequest("explicit confirmation required"))
			return
		}
		job, err := s.ReleaseFlow.ReRequest(r.Context(), id)
		if err != nil {
			s.releaseFailure(w, r, err)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]int64{"acquisition": job})
	})
}
