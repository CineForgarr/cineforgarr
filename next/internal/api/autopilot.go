package api

import (
	"database/sql"
	"errors"
	"net/http"
	"slices"
	"strconv"

	"github.com/cineforgarr/cineforgarr/next/internal/autopilot"
	"github.com/cineforgarr/cineforgarr/next/internal/discovery"
)

func (s *Server) autopilotRoutes(m *http.ServeMux) {
	guard := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if s.Autopilot == nil || s.Discovery == nil {
				writeError(w, http.StatusConflict, "autopilot is not configured")
				return
			}
			h(w, r)
		}
	}
	m.HandleFunc("GET /api/v1/autopilot", guard(func(w http.ResponseWriter, r *http.Request) {
		st, err := s.Autopilot.Status(r.Context(), s.Acquire, s.Discovery, s.Automation, s.now())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, st)
	}))
	m.HandleFunc("GET /api/v1/autopilot/mode/check", guard(func(w http.ResponseWriter, r *http.Request) {
		out := []ModeCheck{}
		for _, mode := range []autopilot.Mode{autopilot.Off, autopilot.Shadow, autopilot.Assisted, autopilot.Autonomous} {
			blockers := s.modeBlockers(mode)
			out = append(out, ModeCheck{Mode: mode, Allowed: len(blockers) == 0, Blockers: blockers})
		}
		writeJSON(w, http.StatusOK, out)
	}))
	m.HandleFunc("PUT /api/v1/autopilot/mode", guard(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Mode    autopilot.Mode `json:"mode"`
			Confirm bool           `json:"confirm"`
		}
		if !decode(w, r, &body) {
			return
		}
		if !body.Mode.Valid() {
			s.fail(w, r, badRequest("mode must be off, shadow, assisted or autonomous"))
			return
		}
		if body.Mode.Acts() && !body.Confirm {
			s.fail(w, r, badRequest("confirm switching on background automation"))
			return
		}
		if blockers := s.modeBlockers(body.Mode); len(blockers) > 0 {
			writeError(w, http.StatusConflict, blockers[0])
			return
		}
		s.kingdomMu.Lock()
		defer s.kingdomMu.Unlock()
		if err := s.Autopilot.SetMode(r.Context(), body.Mode, s.now()); err != nil {
			s.fail(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	m.HandleFunc("GET /api/v1/autopilot/journal", guard(func(w http.ResponseWriter, r *http.Request) {
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		j, err := s.Autopilot.Store.Journal(r.Context(), limit)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, j)
	}))
	m.HandleFunc("GET /api/v1/autopilot/presets", guard(func(w http.ResponseWriter, r *http.Request) {
		v, err := s.Autopilot.Presets(r.Context(), s.Discovery)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, v)
	}))
	m.HandleFunc("POST /api/v1/autopilot/presets/{key}", guard(func(w http.ResponseWriter, r *http.Request) {
		changes, err := s.Autopilot.ApplyPreset(r.Context(), r.PathValue("key"), s.Discovery, s.now())
		if errors.Is(err, autopilot.ErrUnknownPreset) {
			writeError(w, http.StatusNotFound, "unknown preset")
			return
		}
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, changes)
	}))
	m.HandleFunc("POST /api/v1/autopilot/run", guard(func(w http.ResponseWriter, r *http.Request) {
		set, err := s.Autopilot.Store.Settings(r.Context())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if !s.Automation && set.Mode.Acts() {
			writeError(w, http.StatusConflict, "automation is turned off for this server (CF_AUTOMATION=off)")
			return
		}
		tick, err := s.Autopilot.Run(r.Context(), s.now())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, tick)
	}))
	m.HandleFunc("GET /api/v1/autopilot/proposals", guard(func(w http.ResponseWriter, r *http.Request) {
		p, err := s.Discovery.Proposals(r.Context())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, p)
	}))
	for _, verb := range []string{"approve", "reject"} {
		m.HandleFunc("POST /api/v1/autopilot/proposals/{media}/{id}/"+verb, guard(func(w http.ResponseWriter, r *http.Request) {
			media := discovery.Media(r.PathValue("media"))
			id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
			if err != nil {
				s.fail(w, r, badRequest("invalid id"))
				return
			}
			props, err := s.Discovery.Proposals(r.Context())
			if err != nil {
				s.fail(w, r, err)
				return
			}
			if !slices.ContainsFunc(props, func(p discovery.Proposal) bool { return p.Media == media && p.TMDBID == id }) {
				s.fail(w, r, sql.ErrNoRows)
				return
			}
			if verb == "approve" {
				err = s.Discovery.Approve(r.Context(), media, id, s.now())
			} else {
				err = s.Discovery.Exclude(r.Context(), media, id, "rejected in Autopilot review", s.now())
			}
			if err != nil {
				s.fail(w, r, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		}))
	}
}

// ModeCheck says whether a mode can be selected now, and why not.
type ModeCheck struct {
	Mode     autopilot.Mode `json:"mode"`
	Allowed  bool           `json:"allowed"`
	Blockers []string       `json:"blockers"`
}

// modeBlockers lists, in plain language, what prevents switching to mode.
// Modes that only stop or preview work are always allowed. The same checks
// guard the mode switch itself, so no client can skip them.
func (s *Server) modeBlockers(mode autopilot.Mode) []string {
	out := []string{}
	if !mode.Acts() {
		return out
	}
	if !s.Automation {
		out = append(out, "The server's automation loop is turned off, so background work cannot run.")
	}
	if !s.virtualRuntime() {
		out = append(out, "No supported storage is set up. Finish Getting Started to configure storage first.")
	}
	return out
}
