package api

import (
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/cineforgarr/cineforgarr/next/internal/autopilot"
	"github.com/cineforgarr/cineforgarr/next/internal/discovery"
	"github.com/cineforgarr/cineforgarr/next/internal/secrets"
)

// discoveryEngine builds an engine over the stored custom lists and the
// enabled feeds. Feeds whose provider is not connected report why in the
// run's source results; they never fall back to another provider.
func (s *Server) discoveryEngine(r *http.Request) (*discovery.Engine, error) {
	if s.Discovery == nil {
		return nil, errors.Join(errConflict, errors.New("discovery is not configured"))
	}
	sources, _, err := s.Discovery.Lists(r.Context())
	if err != nil {
		return nil, err
	}
	fs, err := s.Discovery.Feeds(r.Context())
	if err != nil {
		return nil, err
	}
	sources = append(sources, s.Feeds.Sources(fs)...)
	redact := secrets.RedactQuery
	if s.Vault != nil {
		redact = s.Vault.Redact
	}
	series := s.SeriesMetadata
	if s.DiscoverySeries != nil {
		series = s.DiscoverySeries
	}
	admitter := discovery.LibraryAdmitter{Store: s.Acquire, Series: series, EmptySeriesFixture: s.FixtureIndex != nil, Reserved: s.DiscoveryReserved}
	if s.VirtualRoutes != nil {
		admitter.RootReady = s.VirtualRoutes.Healthy
	}
	return &discovery.Engine{Store: s.Discovery, Sources: sources, Library: s.Acquire, Admitter: admitter, Redact: redact}, nil
}

func (s *Server) discoveryRoutes(m *http.ServeMux) {
	guard := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if s.Discovery == nil {
				writeError(w, http.StatusConflict, "discovery is not configured")
				return
			}
			h(w, r)
		}
	}
	m.HandleFunc("GET /api/v1/discovery/rules", guard(func(w http.ResponseWriter, r *http.Request) {
		rules, err := s.Discovery.Rules(r.Context())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, rules)
	}))
	m.HandleFunc("PUT /api/v1/discovery/rules/{key}", guard(func(w http.ResponseWriter, r *http.Request) {
		var rule discovery.Rule
		if !decode(w, r, &rule) {
			return
		}
		if rule.Key != r.PathValue("key") {
			s.fail(w, r, badRequest("rule key must match the path"))
			return
		}
		if _, err := s.Acquire.Profile(r.Context(), rule.Profile); err != nil {
			s.fail(w, r, badRequest("unknown quality profile"))
			return
		}
		if err := s.Discovery.SaveRule(r.Context(), rule); err != nil {
			s.fail(w, r, badRequest(err.Error()))
			return
		}
		writeJSON(w, http.StatusOK, rule)
	}))
	m.HandleFunc("DELETE /api/v1/discovery/rules/{key}", guard(func(w http.ResponseWriter, r *http.Request) {
		if err := s.Discovery.DeleteRule(r.Context(), r.PathValue("key")); err != nil {
			s.fail(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	m.HandleFunc("GET /api/v1/discovery/goals", guard(func(w http.ResponseWriter, r *http.Request) {
		g, err := s.Discovery.Goals(r.Context())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, g)
	}))
	m.HandleFunc("PUT /api/v1/discovery/goals", guard(func(w http.ResponseWriter, r *http.Request) {
		var g discovery.Goals
		if !decode(w, r, &g) {
			return
		}
		if err := s.Discovery.SetGoals(r.Context(), g); err != nil {
			s.fail(w, r, badRequest(err.Error()))
			return
		}
		writeJSON(w, http.StatusOK, g)
	}))
	m.HandleFunc("GET /api/v1/discovery/lists", guard(func(w http.ResponseWriter, r *http.Request) {
		_, infos, err := s.Discovery.Lists(r.Context())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, infos)
	}))
	m.HandleFunc("PUT /api/v1/discovery/lists/{name}", guard(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Document string `json:"document"`
		}
		// Lists may be up to 4 MiB; JSON string escaping can add overhead.
		if !decodeLimit(w, r, &body, 6<<20) {
			return
		}
		items, err := discovery.ParseList(strings.NewReader(body.Document))
		if err != nil {
			s.fail(w, r, badRequest(err.Error()))
			return
		}
		if err := s.Discovery.SaveList(r.Context(), r.PathValue("name"), items, s.now()); err != nil {
			s.fail(w, r, badRequest(err.Error()))
			return
		}
		writeJSON(w, http.StatusOK, map[string]int{"items": len(items)})
	}))
	m.HandleFunc("DELETE /api/v1/discovery/lists/{name}", guard(func(w http.ResponseWriter, r *http.Request) {
		if err := s.Discovery.DeleteList(r.Context(), r.PathValue("name")); err != nil {
			s.fail(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	for _, mode := range []string{"preview", "run"} {
		preview := mode == "preview"
		m.HandleFunc("POST /api/v1/discovery/"+mode, guard(func(w http.ResponseWriter, r *http.Request) {
			e, err := s.discoveryEngine(r)
			if err != nil {
				s.fail(w, r, err)
				return
			}
			readOnly := preview
			if !preview && s.Autopilot != nil {
				settings, err := s.Autopilot.Store.Settings(r.Context())
				if err != nil {
					s.fail(w, r, err)
					return
				}
				readOnly = settings.Mode == autopilot.Shadow
				e.RequireApproval = settings.Mode == autopilot.Assisted
			}
			rep, err := e.Run(r.Context(), readOnly, s.now())
			if err != nil {
				s.fail(w, r, err)
				return
			}
			writeJSON(w, http.StatusOK, rep)
		}))
	}
	m.HandleFunc("GET /api/v1/discovery/last", guard(func(w http.ResponseWriter, r *http.Request) {
		rep, err := s.Discovery.LastRun(r.Context())
		if errors.Is(err, sql.ErrNoRows) {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, rep)
	}))
	m.HandleFunc("GET /api/v1/discovery/exclusions", guard(func(w http.ResponseWriter, r *http.Request) {
		ex, err := s.Discovery.Exclusions(r.Context())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, ex)
	}))
	m.HandleFunc("POST /api/v1/discovery/exclusions", guard(func(w http.ResponseWriter, r *http.Request) {
		var body discovery.Exclusion
		if !decode(w, r, &body) {
			return
		}
		if err := s.Discovery.Exclude(r.Context(), body.Media, body.TMDBID, body.Reason, s.now()); err != nil {
			s.fail(w, r, badRequest(err.Error()))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	m.HandleFunc("DELETE /api/v1/discovery/exclusions/{media}/{id}", guard(func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil {
			s.fail(w, r, badRequest("invalid identifier"))
			return
		}
		if err := s.Discovery.Unexclude(r.Context(), discovery.Media(r.PathValue("media")), id); err != nil {
			s.fail(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
}
