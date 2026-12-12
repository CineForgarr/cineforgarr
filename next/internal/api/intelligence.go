package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/cineforgarr/cineforgarr/next/internal/insight"
	"github.com/cineforgarr/cineforgarr/next/internal/migrate"
)

// maxExport bounds an uploaded Radarr/Sonarr export.
const maxExport = 32 << 20

type migrationRequest struct {
	Kind         migrate.Kind    `json:"kind"`
	Export       json.RawMessage `json:"export"`
	Mapping      migrate.Mapping `json:"mapping"`
	Confirm      bool            `json:"confirm,omitempty"`
	ReviewDigest string          `json:"review_digest,omitempty"`
}

func migrationDigest(body migrationRequest, plan migrate.Plan) (string, error) {
	body.Confirm, body.ReviewDigest = false, ""
	b, err := json.Marshal(struct {
		Request migrationRequest
		Plan    migrate.Plan
	}{body, plan})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

func (s *Server) libraryIntelligenceRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/doctor", func(w http.ResponseWriter, r *http.Request) {
		report, err := s.Acquire.DiagnoseLibrary(r.Context(), s.now())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, report)
	})
	m.HandleFunc("GET /api/v1/doctor/publications", func(w http.ResponseWriter, r *http.Request) {
		if s.ReleaseFlow == nil {
			writeError(w, http.StatusConflict, "no publication journal is configured")
			return
		}
		report, err := s.ReleaseFlow.PublicationHealth(r.Context())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, report)
	})
	m.HandleFunc("GET /api/v1/insights", func(w http.ResponseWriter, r *http.Request) {
		rep, err := insight.Analyze(r.Context(), s.Acquire, s.now())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, rep)
	})
	for _, mode := range []string{"plan", "apply"} {
		m.HandleFunc("POST /api/v1/migration/"+mode, func(w http.ResponseWriter, r *http.Request) {
			var body migrationRequest
			if !decodeLimit(w, r, &body, maxExport) {
				return
			}
			if mode == "apply" && !body.Confirm {
				s.fail(w, r, badRequest("explicit confirmation is required to stage catalog records"))
				return
			}
			options := migrate.Options{Series: s.SeriesMetadata, Now: s.now()}
			plan, err := migrate.Build(r.Context(), body.Kind, body.Export, body.Mapping, s.Acquire, false, options)
			if errors.Is(err, migrate.ErrInvalidExport) {
				s.fail(w, r, badRequest(err.Error()))
				return
			} else if err != nil {
				s.fail(w, r, err)
				return
			}
			digest, err := migrationDigest(body, plan)
			if err != nil {
				s.fail(w, r, err)
				return
			}
			if mode == "plan" {
				writeJSON(w, http.StatusOK, struct {
					migrate.Plan
					ReviewDigest string `json:"review_digest"`
				}{plan, digest})
				return
			}
			if body.ReviewDigest != digest {
				writeError(w, http.StatusConflict, "the export, mappings or eligibility changed; preview again before staging")
				return
			}
			options.ReviewedRows = make(map[int]bool)
			for i, row := range plan.Rows {
				if row.Outcome == migrate.WouldAdd {
					options.ReviewedRows[i] = true
				}
			}
			plan, err = migrate.Build(r.Context(), body.Kind, body.Export, body.Mapping, s.Acquire, true, options)
			if err != nil {
				s.fail(w, r, err)
				return
			}
			writeJSON(w, http.StatusOK, plan)
		})
	}
}
