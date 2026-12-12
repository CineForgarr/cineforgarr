package api

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/cineforgarr/cineforgarr/next/internal/autopilot"
)

type KingdomStatus struct {
	Review         *kingdomReviewView `json:"review"`
	Mode           autopilot.Mode     `json:"mode"`
	Automation     bool               `json:"automation"`
	VirtualFixture bool               `json:"virtual_fixture"`
	// SyntheticIndexer reports that setup can add the fixture runtime's
	// synthetic test indexer.
	SyntheticIndexer bool `json:"synthetic_indexer"`
}

type kingdomReviewView struct {
	Plan       autopilot.KingdomPlan `json:"plan"`
	Revision   string                `json:"revision"`
	ReviewedAt int64                 `json:"reviewed_at"`
	// Current is false once profiles, indexers, limits or discovery changed
	// after the review was saved; activation then needs a new review.
	Current bool `json:"current"`
}

// The fingerprint records reviewed configuration, not mutable operation
// counters or secret material. It is never exported to the operator.
func (s *Server) kingdomConfigDigest(ctx context.Context) (string, error) {
	profiles, err := s.Acquire.Profiles(ctx)
	if err != nil {
		return "", err
	}
	indexers, err := s.Acquire.Indexers(ctx)
	if err != nil {
		return "", err
	}
	policy, err := s.Scheduler.Policy(ctx)
	if err != nil {
		return "", err
	}
	snapshot := []any{s.Automation, s.FixtureIndex != nil, s.LiveAcquisition, profiles, indexers, policy}
	if s.Discovery != nil {
		rules, err := s.Discovery.Rules(ctx)
		if err != nil {
			return "", err
		}
		goals, err := s.Discovery.Goals(ctx)
		if err != nil {
			return "", err
		}
		_, lists, err := s.Discovery.Lists(ctx)
		if err != nil {
			return "", err
		}
		snapshot = append(snapshot, rules, goals, lists)
	}
	b, err := json.Marshal(snapshot)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(b)
	return hex.EncodeToString(digest[:]), nil
}

func (s *Server) onboardingRoutes(m *http.ServeMux) {
	route := func(pattern string, handler http.HandlerFunc) {
		m.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if s.Autopilot == nil {
				s.fail(w, r, errConflict)
				return
			}
			handler(w, r)
		})
	}
	route("GET /api/v1/onboarding", func(w http.ResponseWriter, r *http.Request) {
		s.kingdomStatus(w, r)
	})
	route("PUT /api/v1/onboarding/review", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Plan    autopilot.KingdomPlan `json:"plan"`
			Confirm bool                  `json:"confirm"`
		}
		if !decode(w, r, &body) {
			return
		}
		if !body.Confirm {
			s.fail(w, r, badRequest("confirm the setup review before saving it"))
			return
		}
		if err := body.Plan.Validate(); err != nil {
			s.fail(w, r, badRequest(err.Error()))
			return
		}
		if body.Plan.Storage == "hybrid" && body.Plan.MoviesStorage == "" {
			s.fail(w, r, badRequest("choose storage for movies and television before reviewing hybrid setup"))
			return
		}
		s.kingdomMu.Lock()
		defer s.kingdomMu.Unlock()
		digest, err := s.kingdomConfigDigest(r.Context())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if _, err := s.Autopilot.Store.SaveBoundKingdomReview(r.Context(), body.Plan, digest, s.now()); err != nil {
			s.fail(w, r, err)
			return
		}
		s.kingdomStatus(w, r)
	})
	route("POST /api/v1/onboarding/activate", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Revision     string         `json:"revision"`
			ExpectedMode autopilot.Mode `json:"expected_mode"`
			Confirm      bool           `json:"confirm"`
		}
		if !decode(w, r, &body) {
			return
		}
		if !body.Confirm || body.Revision == "" || !body.ExpectedMode.Valid() {
			s.fail(w, r, badRequest("confirm activation of the reviewed setup"))
			return
		}
		s.kingdomMu.Lock()
		defer s.kingdomMu.Unlock()
		review, err := s.Autopilot.Store.KingdomReview(r.Context())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if review == nil || review.Revision != body.Revision {
			writeError(w, http.StatusConflict, "the review changed; load the current setup before activating")
			return
		}
		digest, err := s.kingdomConfigDigest(r.Context())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if review.ConfigDigest != digest {
			writeError(w, http.StatusConflict, "configuration changed after review; save a new review before activating")
			return
		}
		settings, err := s.Autopilot.Store.Settings(r.Context())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if settings.Mode != body.ExpectedMode {
			writeError(w, http.StatusConflict, "the local operating mode changed; review setup again")
			return
		}
		mode := review.Plan.TargetMode()
		switch review.Plan.Storage {
		case "physical", "hybrid":
			writeError(w, http.StatusConflict, "physical and hybrid storage are planning only; no runtime can activate this setup")
			return
		case "virtual":
			if !s.virtualRuntime() {
				writeError(w, http.StatusConflict, "virtual storage activation needs the fixture runtime or validated live provider configuration")
				return
			}
		case "later":
			if mode.Acts() {
				writeError(w, http.StatusConflict, "configure supported storage before enabling background automation")
				return
			}
		}
		if mode.Acts() && !s.Automation {
			writeError(w, http.StatusConflict, "the server automation loop is disabled")
			return
		}
		if mode.Acts() {
			indexers, err := s.Acquire.Indexers(r.Context())
			if err != nil {
				s.fail(w, r, err)
				return
			}
			ready := false
			for _, indexer := range indexers {
				if !indexer.Enabled || s.Vault == nil || !s.Vault.Has(indexer.CredentialSlot) {
					continue
				}
				caps, err := s.Acquire.IndexerCapabilitiesFor(r.Context(), indexer.Key)
				if errors.Is(err, sql.ErrNoRows) {
					continue
				}
				if err != nil {
					s.fail(w, r, err)
					return
				}
				ready = (indexer.MovieSearch && caps.MovieSearch) || (indexer.TVSearch && caps.TVSearch)
				if ready {
					break
				}
			}
			if !ready {
				writeError(w, http.StatusConflict, "test and enable a fixture indexer with a matching search capability before activation")
				return
			}
		}
		// Only the local operating mode is changed. This cannot configure
		// integrations, start the automation loop or turn on external writes.
		if err := s.Autopilot.SetMode(r.Context(), mode, s.now()); err != nil {
			s.fail(w, r, err)
			return
		}
		s.kingdomStatus(w, r)
	})
}

func (s *Server) kingdomStatus(w http.ResponseWriter, r *http.Request) {
	review, err := s.Autopilot.Store.KingdomReview(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	settings, err := s.Autopilot.Store.Settings(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var view *kingdomReviewView
	if review != nil {
		digest, err := s.kingdomConfigDigest(r.Context())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		view = &kingdomReviewView{Plan: review.Plan, Revision: review.Revision, ReviewedAt: review.ReviewedAt,
			Current: review.ConfigDigest == digest}
	}
	writeJSON(w, http.StatusOK, KingdomStatus{Review: view, Mode: settings.Mode, Automation: s.Automation, VirtualFixture: s.FixtureIndex != nil,
		SyntheticIndexer: s.FixtureIndex != nil && s.FixtureIndexURL != ""})
}
