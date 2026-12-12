package api

import (
	"errors"
	"net/http"
	"regexp"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/indexers"
	"github.com/cineforgarr/cineforgarr/next/internal/operatorflow"
)

var keyPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,55}$`)

// IndexerView is what the operator sees. It reports whether a credential is
// configured, never the credential.
type IndexerView struct {
	acquire.IndexerConfig
	HasCredential bool                         `json:"has_credential"`
	CooldownUntil int64                        `json:"cooldown_until_unix_ms,omitempty"`
	Capabilities  *acquire.IndexerCapabilities `json:"capabilities,omitempty"`
	Stats         acquire.IndexerStats         `json:"stats"`
}

// IndexerInput is accepted on create and update. Credential is write-only
// and optional on update.
type IndexerInput struct {
	Label              string   `json:"label"`
	Endpoint           string   `json:"endpoint"`
	DailyLimit         int      `json:"daily_request_limit"`
	MinIntervalMS      int      `json:"minimum_interval_ms"`
	Priority           int      `json:"priority"`
	MovieSearch        bool     `json:"movie_search"`
	TVSearch           bool     `json:"tv_search"`
	Categories         []string `json:"categories"`
	RateLimitCooldownS int      `json:"rate_limit_cooldown_seconds"`
	AuthCooldownS      int      `json:"authentication_cooldown_seconds"`
	HourlyLimit        int      `json:"hourly_request_limit"`
	DailyGrabLimit     int      `json:"daily_grab_limit"`
	Credential         string   `json:"credential,omitempty"`
}

func slotFor(key string) string { return "indexer-" + key }

func (in IndexerInput) config(key string) acquire.IndexerConfig {
	return acquire.IndexerConfig{Key: key, Label: in.Label, Endpoint: in.Endpoint, CredentialSlot: slotFor(key),
		DailyLimit: in.DailyLimit, MinIntervalMS: in.MinIntervalMS, Priority: in.Priority, MovieSearch: in.MovieSearch,
		TVSearch: in.TVSearch, Categories: in.Categories, RateLimitCooldownS: in.RateLimitCooldownS, AuthCooldownS: in.AuthCooldownS,
		HourlyLimit: in.HourlyLimit, DailyGrabLimit: in.DailyGrabLimit}
}

func (s *Server) indexerView(r *http.Request, c acquire.IndexerConfig) (IndexerView, error) {
	v := IndexerView{IndexerConfig: c, HasCredential: s.Vault != nil && s.Vault.Has(c.CredentialSlot)}
	ctx, now := r.Context(), s.now()
	until, err := s.Acquire.IndexerCooldown(ctx, c.Key, now)
	if err != nil {
		return v, err
	}
	if !until.IsZero() {
		v.CooldownUntil = until.UnixMilli()
	}
	if caps, err := s.Acquire.IndexerCapabilitiesFor(ctx, c.Key); err == nil {
		v.Capabilities = &caps
	}
	v.Stats, err = s.Acquire.IndexerStats(ctx, c.Key, 7, now)
	return v, err
}

func (s *Server) indexerKey(r *http.Request) (string, error) {
	key := r.PathValue("key")
	if !keyPattern.MatchString(key) {
		return "", badRequest("invalid indexer key")
	}
	if _, err := s.Acquire.Indexer(r.Context(), key); err != nil {
		return "", err
	}
	return key, nil
}

func (s *Server) indexerRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/indexers/{key}/usage", func(w http.ResponseWriter, r *http.Request) {
		key, err := s.indexerKey(r)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		u, err := s.Acquire.IndexerUsage(r.Context(), key)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, u)
	})
	m.HandleFunc("PUT /api/v1/indexers/{key}/usage", func(w http.ResponseWriter, r *http.Request) {
		key, err := s.indexerKey(r)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		var in struct {
			Automatic   *bool `json:"automatic"`
			Interactive *bool `json:"interactive"`
			Feed        *bool `json:"feed"`
		}
		if !decode(w, r, &in) {
			return
		}
		if in.Automatic == nil || in.Interactive == nil || in.Feed == nil {
			s.fail(w, r, badRequest("automatic, interactive and feed are required"))
			return
		}
		if _, err := s.Acquire.IndexerUsage(r.Context(), key); err != nil {
			s.fail(w, r, err)
			return
		}
		u := acquire.IndexerUsage{Automatic: *in.Automatic, Interactive: *in.Interactive, Feed: *in.Feed}
		if err := s.Acquire.SetIndexerUsage(r.Context(), key, u); err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, u)
	})
	m.HandleFunc("GET /api/v1/indexers", func(w http.ResponseWriter, r *http.Request) {
		all, err := s.Acquire.Indexers(r.Context())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		out := []IndexerView{}
		for _, c := range all {
			v, err := s.indexerView(r, c)
			if err != nil {
				s.fail(w, r, err)
				return
			}
			out = append(out, v)
		}
		writeJSON(w, http.StatusOK, out)
	})
	m.HandleFunc("POST /api/v1/indexers", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Key string `json:"key"`
			IndexerInput
		}
		if !decode(w, r, &body) {
			return
		}
		if !keyPattern.MatchString(body.Key) {
			s.fail(w, r, badRequest("key must be lowercase letters, digits, '-' or '_'"))
			return
		}
		if body.Credential == "" {
			s.fail(w, r, badRequest("credential is required"))
			return
		}
		cfg := body.config(body.Key)
		if _, err := s.Acquire.Indexer(r.Context(), body.Key); err == nil {
			s.fail(w, r, errors.Join(errConflict, errors.New("an indexer with this key exists")))
			return
		}
		if err := s.Vault.Put(cfg.CredentialSlot, body.Credential); err != nil {
			s.fail(w, r, badRequest("credential is not acceptable"))
			return
		}
		if err := s.Acquire.AddIndexer(r.Context(), cfg); err != nil {
			_ = s.Vault.Delete(cfg.CredentialSlot)
			s.fail(w, r, badRequest(err.Error()))
			return
		}
		c, err := s.Acquire.Indexer(r.Context(), body.Key)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		v, err := s.indexerView(r, c)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusCreated, v)
	})
	// The fixture runtime serves a synthetic Newznab index. First-time setup
	// can add it in one step so a test install can be activated without a
	// real provider. It is never offered outside the fixture runtime.
	m.HandleFunc("POST /api/v1/indexers/synthetic", func(w http.ResponseWriter, r *http.Request) {
		if s.FixtureIndex == nil || s.FixtureIndexURL == "" {
			writeError(w, http.StatusConflict, "the synthetic test indexer exists only in the fixture test runtime")
			return
		}
		const key = "synthetic-test"
		if _, err := s.Acquire.Indexer(r.Context(), key); err == nil {
			s.fail(w, r, errors.Join(errConflict, errors.New("the synthetic test indexer is already added")))
			return
		}
		// Loopback only, so the limits are generous: request budgets are kept
		// per key, and a re-added test indexer must not inherit a spent hour.
		cfg := IndexerInput{Label: "Synthetic test indexer", Endpoint: s.FixtureIndexURL, DailyLimit: 2000,
			MinIntervalMS: 100, MovieSearch: true, TVSearch: true, DailyGrabLimit: 200}.config(key)
		if err := s.Vault.Put(cfg.CredentialSlot, operatorflow.FixtureIndexKey); err != nil {
			s.fail(w, r, err)
			return
		}
		if err := s.Acquire.AddIndexer(r.Context(), cfg); err != nil {
			_ = s.Vault.Delete(cfg.CredentialSlot)
			s.fail(w, r, badRequest(err.Error()))
			return
		}
		c, err := s.Acquire.Indexer(r.Context(), key)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		v, err := s.indexerView(r, c)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusCreated, v)
	})
	m.HandleFunc("PUT /api/v1/indexers/{key}", func(w http.ResponseWriter, r *http.Request) {
		key, err := s.indexerKey(r)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		var in IndexerInput
		if !decode(w, r, &in) {
			return
		}
		if in.Credential != "" {
			if err := s.Vault.Put(slotFor(key), in.Credential); err != nil {
				s.fail(w, r, badRequest("credential is not acceptable"))
				return
			}
		}
		if err := s.Acquire.UpdateIndexer(r.Context(), in.config(key)); err != nil {
			s.fail(w, r, badRequest(err.Error()))
			return
		}
		c, err := s.Acquire.Indexer(r.Context(), key)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		v, err := s.indexerView(r, c)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, v)
	})
	m.HandleFunc("PUT /api/v1/indexers/{key}/credential", func(w http.ResponseWriter, r *http.Request) {
		key, err := s.indexerKey(r)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		var body struct {
			Credential string `json:"credential"`
		}
		if !decode(w, r, &body) {
			return
		}
		// The review never hashes or reads secret values. A rotation still
		// requires a new review; invalidate first so a store error fails closed.
		if s.Autopilot != nil {
			if err := s.Autopilot.Store.InvalidateKingdomReview(r.Context()); err != nil {
				s.fail(w, r, err)
				return
			}
		}
		if err := s.Vault.Put(slotFor(key), body.Credential); err != nil {
			s.fail(w, r, badRequest("credential is not acceptable"))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	m.HandleFunc("DELETE /api/v1/indexers/{key}", func(w http.ResponseWriter, r *http.Request) {
		key, err := s.indexerKey(r)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		slot, err := s.Acquire.RemoveIndexer(r.Context(), key)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if err := s.Vault.Delete(slot); err != nil {
			s.fail(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	m.HandleFunc("POST /api/v1/indexers/{key}/enabled", func(w http.ResponseWriter, r *http.Request) {
		key, err := s.indexerKey(r)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		var body struct {
			Enabled bool `json:"enabled"`
		}
		if !decode(w, r, &body) {
			return
		}
		if body.Enabled && !s.Vault.Has(slotFor(key)) {
			s.fail(w, r, errors.Join(errConflict, errors.New("configure a credential before enabling")))
			return
		}
		if err := s.Acquire.SetIndexerEnabled(r.Context(), key, body.Enabled); err != nil {
			s.fail(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	m.HandleFunc("POST /api/v1/indexers/{key}/test", func(w http.ResponseWriter, r *http.Request) {
		key, err := s.indexerKey(r)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		var red indexers.Redactor
		if s.Vault != nil {
			red = s.Vault
		}
		writeJSON(w, http.StatusOK, s.Indexers.DiagnoseIndexer(r.Context(), key, red))
	})
	m.HandleFunc("DELETE /api/v1/indexers/{key}/cooldown", func(w http.ResponseWriter, r *http.Request) {
		key, err := s.indexerKey(r)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if err := s.Acquire.ClearIndexerCooldown(r.Context(), key); err != nil {
			s.fail(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	m.HandleFunc("GET /api/v1/indexers/{key}/history", func(w http.ResponseWriter, r *http.Request) {
		key, err := s.indexerKey(r)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		h, err := s.Acquire.IndexerHistory(r.Context(), key, 100)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if h == nil {
			h = []acquire.IndexerRequestEvent{}
		}
		writeJSON(w, http.StatusOK, h)
	})
}
