package api

import (
	"database/sql"
	"errors"
	"net/http"
	"strconv"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/operatorflow"
	"github.com/cineforgarr/cineforgarr/next/internal/subtitles"
)

func mediaSelector(r *http.Request) (media string, id, episode int64, err error) {
	q := r.URL.Query()
	media = q.Get("media")
	id, err = strconv.ParseInt(q.Get("tmdb_id"), 10, 32)
	if err != nil || id <= 0 || (media != "movie" && media != "series") {
		return "", 0, 0, badRequest("expected media=movie|series and positive tmdb_id")
	}
	if media == "series" {
		episode, err = strconv.ParseInt(q.Get("episode_id"), 10, 64)
		if err != nil || episode <= 0 {
			return "", 0, 0, badRequest("series requires a positive episode_id")
		}
	} else if q.Has("episode_id") {
		return "", 0, 0, badRequest("episode_id is only valid for series")
	}
	return media, id, episode, nil
}

func (s *Server) mediaIntelligenceRoutes(mux *http.ServeMux) {
	check := func(w http.ResponseWriter, r *http.Request, inspect func(string, int64, int64) (any, error)) {
		media, id, ep, err := mediaSelector(r)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if s.VirtualRoutes == nil {
			writeError(w, http.StatusServiceUnavailable, "virtual storage diagnostics are not configured")
			return
		}
		data, err := inspect(media, id, ep)
		switch {
		case errors.Is(err, operatorflow.ErrNoActiveMedia), errors.Is(err, sql.ErrNoRows):
			writeError(w, http.StatusNotFound, "No published media was found for this title or episode.")
		case errors.Is(err, operatorflow.ErrReleaseSelection):
			s.fail(w, r, conflict("This title's virtual storage is temporarily unavailable."))
		case err != nil:
			s.fail(w, r, err)
		default:
			writeJSON(w, http.StatusOK, data)
		}
	}
	mux.HandleFunc("GET /api/v1/media/evidence", func(w http.ResponseWriter, r *http.Request) {
		check(w, r, func(media string, id, ep int64) (any, error) {
			return s.VirtualRoutes.MediaEvidence(r.Context(), media, id, ep)
		})
	})
	mux.HandleFunc("GET /api/v1/subtitles/needs", func(w http.ResponseWriter, r *http.Request) {
		check(w, r, func(media string, id, ep int64) (any, error) {
			return s.VirtualRoutes.SubtitleNeeds(r.Context(), media, id, ep)
		})
	})
	mux.HandleFunc("GET /api/v1/doctor/storage-roots", func(w http.ResponseWriter, r *http.Request) {
		if s.VirtualRoutes == nil {
			writeError(w, http.StatusServiceUnavailable, "virtual storage diagnostics are not configured")
			return
		}
		rows, err := s.VirtualRoutes.StorageHealth(r.Context())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, rows)
	})
	profile := func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		root, media := q.Get("root"), q.Get("media")
		var id int64
		var err error
		if q.Has("tmdb_id") {
			id, err = strconv.ParseInt(q.Get("tmdb_id"), 10, 32)
			if err != nil || id <= 0 {
				s.fail(w, r, badRequest("tmdb_id must be positive"))
				return
			}
		}
		var p subtitles.Profile
		if r.Method == http.MethodPut {
			if !decode(w, r, &p) {
				return
			}
			err = s.Acquire.SetSubtitleProfile(r.Context(), root, media, id, p)
		} else {
			p, err = s.Acquire.SubtitleProfile(r.Context(), root, media, id)
		}
		switch {
		case errors.Is(err, acquire.ErrSubtitleScope), errors.Is(err, acquire.ErrSubtitleProfile):
			s.fail(w, r, badRequest(err.Error()))
		case errors.Is(err, sql.ErrNoRows):
			writeError(w, http.StatusNotFound, "No subtitle profile is configured for this scope.")
		case err != nil:
			s.fail(w, r, err)
		default:
			writeJSON(w, http.StatusOK, p)
		}
	}
	mux.HandleFunc("GET /api/v1/subtitles/profile", profile)
	mux.HandleFunc("PUT /api/v1/subtitles/profile", profile)
}
