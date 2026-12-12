package api

import (
	"net/http"

	"github.com/cineforgarr/cineforgarr/next/internal/autopilot"
	"github.com/cineforgarr/cineforgarr/next/internal/discovery"
	"github.com/cineforgarr/cineforgarr/next/internal/release"
	"github.com/cineforgarr/cineforgarr/next/internal/scheduler"
)

// ConfigExport is an allow-list for review, not a state backup. It never
// includes provider endpoints, vault keys/slots, credentials, paths, metadata
// exports, sessions, or acquisition evidence.
type ConfigExport struct {
	Schema   int               `json:"schema"`
	Mode     *autopilot.Mode   `json:"mode,omitempty"`
	Profiles []release.Profile `json:"quality_profiles"`
	Policy   scheduler.Policy  `json:"scheduler"`
	Goals    *discovery.Goals  `json:"discovery_goals,omitempty"`
}

func (s *Server) operationsRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/notifications", func(w http.ResponseWriter, r *http.Request) {
		out, err := s.Acquire.Notices(r.Context())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, out)
	})
	m.HandleFunc("PUT /api/v1/notifications/{id}/read", func(w http.ResponseWriter, r *http.Request) {
		if id := r.PathValue("id"); len(id) < 3 || len(id) > 64 {
			s.fail(w, r, badRequest("invalid notification ID"))
		} else if err := s.Acquire.MarkNoticeRead(r.Context(), id, s.now()); err != nil {
			s.fail(w, r, err)
		} else {
			w.WriteHeader(http.StatusNoContent)
		}
	})
	m.HandleFunc("GET /api/v1/config/export", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		out := ConfigExport{Schema: 1}
		var err error
		if out.Profiles, err = s.Acquire.Profiles(ctx); err != nil {
			s.fail(w, r, err)
			return
		}
		if out.Policy, err = s.Scheduler.Policy(ctx); err != nil {
			s.fail(w, r, err)
			return
		}
		if s.Autopilot != nil {
			settings, err := s.Autopilot.Store.Settings(ctx)
			if err != nil {
				s.fail(w, r, err)
				return
			}
			out.Mode = &settings.Mode
		}
		if s.Discovery != nil {
			goals, err := s.Discovery.Goals(ctx)
			if err != nil {
				s.fail(w, r, err)
				return
			}
			out.Goals = &goals
		}
		w.Header().Set("Content-Disposition", `attachment; filename="cineforgarr-config.json"`)
		writeJSON(w, http.StatusOK, out)
	})
}
