package api

import (
	"errors"
	"net/http"
	"strings"

	"github.com/cineforgarr/cineforgarr/next/internal/backlog"
	"github.com/cineforgarr/cineforgarr/next/internal/scheduler"
)

func (s *Server) schedulerRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/queue", func(w http.ResponseWriter, r *http.Request) {
		ex, err := s.Scheduler.Explain(r.Context(), s.conditions(), s.now())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if ex == nil {
			ex = []scheduler.Explanation{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"conditions": s.conditions(), "tasks": ex})
	})
	m.HandleFunc("GET /api/v1/tasks", func(w http.ResponseWriter, r *http.Request) {
		var states []scheduler.State
		if q := r.URL.Query().Get("state"); q != "" {
			for _, st := range strings.Split(q, ",") {
				switch scheduler.State(st) {
				case scheduler.Queued, scheduler.Leased, scheduler.Done, scheduler.Failed, scheduler.Obsolete, scheduler.Canceled, scheduler.Intervention:
					states = append(states, scheduler.State(st))
				default:
					s.fail(w, r, badRequest("unknown task state"))
					return
				}
			}
		}
		ts, err := s.Scheduler.Tasks(r.Context(), states, 200)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if ts == nil {
			ts = []scheduler.Task{}
		}
		writeJSON(w, http.StatusOK, ts)
	})
	m.HandleFunc("POST /api/v1/tasks/{id}/cancel", func(w http.ResponseWriter, r *http.Request) {
		id, err := pathID(r)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if err := s.Scheduler.Cancel(r.Context(), id, s.now()); err != nil {
			s.fail(w, r, errors.Join(errConflict, err))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	m.HandleFunc("POST /api/v1/tasks/{id}/resolve", func(w http.ResponseWriter, r *http.Request) {
		id, err := pathID(r)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		var body struct {
			Note string `json:"note"`
		}
		if !decode(w, r, &body) {
			return
		}
		if strings.TrimSpace(body.Note) == "" {
			s.fail(w, r, badRequest("describe what was checked before resolving"))
			return
		}
		if err := s.Scheduler.ResolveIntervention(r.Context(), id, body.Note, s.now()); err != nil {
			s.fail(w, r, errors.Join(errConflict, err))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	m.HandleFunc("GET /api/v1/scheduler/policy", func(w http.ResponseWriter, r *http.Request) {
		p, err := s.Scheduler.Policy(r.Context())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, p)
	})
	m.HandleFunc("PUT /api/v1/scheduler/policy", func(w http.ResponseWriter, r *http.Request) {
		var p scheduler.Policy
		if !decode(w, r, &p) {
			return
		}
		if err := s.Scheduler.SetPolicy(r.Context(), p); err != nil {
			s.fail(w, r, badRequest(err.Error()))
			return
		}
		writeJSON(w, http.StatusOK, p)
	})
	m.HandleFunc("GET /api/v1/pauses", func(w http.ResponseWriter, r *http.Request) {
		p, err := s.Scheduler.Pauses(r.Context())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, p)
	})
	m.HandleFunc("POST /api/v1/pauses", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Scope  string `json:"scope"`
			Reason string `json:"reason"`
		}
		if !decode(w, r, &body) {
			return
		}
		if strings.HasPrefix(body.Reason, "system:") || strings.TrimSpace(body.Reason) == "" {
			s.fail(w, r, badRequest("give a reason (not starting with 'system:')"))
			return
		}
		if err := s.Scheduler.OperatorPause(r.Context(), body.Scope, body.Reason, s.now()); err != nil {
			s.operatorPauseError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	m.HandleFunc("DELETE /api/v1/pauses/{scope}", func(w http.ResponseWriter, r *http.Request) {
		if err := s.Scheduler.OperatorResume(r.Context(), r.PathValue("scope")); err != nil {
			s.operatorPauseError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	m.HandleFunc("POST /api/v1/backlog/refresh", func(w http.ResponseWriter, r *http.Request) {
		rep, err := backlog.Engine{Source: s.Acquire, Scheduler: s.Scheduler}.Refresh(r.Context(), s.now())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, rep)
	})
	m.HandleFunc("POST /api/v1/account/password", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Current string `json:"current"`
			Next    string `json:"next"`
		}
		if !decode(w, r, &body) {
			return
		}
		if err := s.Auth.ChangePassword(body.Current, body.Next); err != nil {
			s.fail(w, r, badRequest(err.Error()))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

func (s *Server) operatorPauseError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, scheduler.ErrSystemPause):
		s.fail(w, r, errors.Join(errConflict, err))
	case errors.Is(err, scheduler.ErrPauseInput):
		s.fail(w, r, errors.Join(errBadRequest, err))
	default:
		s.fail(w, r, err)
	}
}
