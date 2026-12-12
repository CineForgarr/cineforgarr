package api

import (
	"errors"
	"net/http"

	"github.com/cineforgarr/cineforgarr/next/internal/infrastructure"
	"github.com/cineforgarr/cineforgarr/next/internal/operatorflow"
	"github.com/cineforgarr/cineforgarr/next/internal/physicalimport"
	"github.com/cineforgarr/cineforgarr/next/internal/scheduler"
)

type InfrastructureStatus struct {
	Resources        *infrastructure.Snapshot           `json:"resources"`
	Integrations     []infrastructure.Integration       `json:"integrations"`
	PhysicalFixtures []operatorflow.PhysicalFixtureView `json:"physical_fixtures,omitempty"`
}

func (s *Server) infrastructureRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/infrastructure", func(w http.ResponseWriter, r *http.Request) {
		out := InfrastructureStatus{Integrations: infrastructure.ReferenceIntegrations()}
		if s.Resources != nil {
			snapshot := s.Resources.Current()
			if !snapshot.ObservedAt.IsZero() {
				out.Resources = &snapshot
			}
		}
		if s.PhysicalFixtures != nil {
			out.PhysicalFixtures = s.PhysicalFixtures.Status(r.Context())
		}
		writeJSON(w, http.StatusOK, out)
	})
	m.HandleFunc("POST /api/v1/infrastructure/physical-fixtures/{key}", func(w http.ResponseWriter, r *http.Request) {
		if s.PhysicalFixtures == nil || s.FixtureIndex == nil {
			writeError(w, http.StatusConflict, "isolated physical fixtures are disabled")
			return
		}
		var body struct {
			Confirm bool `json:"confirm"`
		}
		if !decode(w, r, &body) {
			return
		}
		if !body.Confirm {
			s.fail(w, r, badRequest("confirm the synthetic import"))
			return
		}
		if c := s.conditions(); c.Playback || c.Pressure != scheduler.PressureNormal {
			writeError(w, http.StatusConflict, "resource pressure holds new physical imports")
			return
		}
		pauses, err := s.Scheduler.Pauses(r.Context())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if _, held := pauses["global"]; held {
			writeError(w, http.StatusConflict, "global pause holds new physical imports")
			return
		}
		result, err := s.PhysicalFixtures.Run(r.Context(), r.PathValue("key"))
		switch {
		case errors.Is(err, operatorflow.ErrPhysicalFixture):
			writeError(w, http.StatusNotFound, "unknown synthetic import")
		case errors.Is(err, physicalimport.ErrCapacity):
			writeError(w, http.StatusConflict, "insufficient space for the synthetic import")
		case errors.Is(err, physicalimport.ErrEvidence), errors.Is(err, physicalimport.ErrCollision), errors.Is(err, physicalimport.ErrPolicy):
			writeError(w, http.StatusConflict, "synthetic import could not verify its path or ownership; no replacement was attempted")
		case err != nil:
			s.fail(w, r, err)
		default:
			writeJSON(w, http.StatusOK, result)
		}
	})
}
