package api

import (
	"errors"
	"net/http"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
)

func (s *Server) catalogLifecycleRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/catalog/maintenance", func(w http.ResponseWriter, r *http.Request) {
		p, err := s.Acquire.CatalogPolicy(r.Context())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		rows, err := s.Acquire.CatalogRefreshStatus(r.Context())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, struct {
			Policy         acquire.CatalogLifecyclePolicy `json:"policy"`
			RefreshEnabled bool                           `json:"refresh_enabled"`
			Recent         []acquire.CatalogRefreshStatus `json:"recent"`
		}{p, s.CatalogRefreshEnabled, rows})
	})
	mux.HandleFunc("PUT /api/v1/catalog/maintenance", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			MovieDelayDays *int `json:"movie_delay_days"`
		}
		if !decode(w, r, &in) {
			return
		}
		if in.MovieDelayDays == nil {
			s.fail(w, r, badRequest("movie_delay_days is required"))
			return
		}
		p := acquire.CatalogLifecyclePolicy{MovieDelayDays: *in.MovieDelayDays}
		err := s.Acquire.SetCatalogPolicy(r.Context(), p)
		if errors.Is(err, acquire.ErrCatalogPolicy) {
			s.fail(w, r, badRequest(err.Error()))
			return
		}
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, p)
	})
}
