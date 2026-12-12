// Package api is the authenticated operator HTTP API and static web UI host.
//
// Security model: one operator account (internal/auth); session cookie is
// HttpOnly, SameSite=Strict and Secure when configured; every state-changing
// request needs the session's CSRF token in X-CSRF-Token; responses carry a
// restrictive CSP. Credentials are write-only: no endpoint returns a stored
// secret, and error text is redacted before it is logged or returned.
package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/auth"
	"github.com/cineforgarr/cineforgarr/next/internal/autopilot"
	"github.com/cineforgarr/cineforgarr/next/internal/discovery"
	"github.com/cineforgarr/cineforgarr/next/internal/feeds"
	"github.com/cineforgarr/cineforgarr/next/internal/health"
	"github.com/cineforgarr/cineforgarr/next/internal/indexers"
	"github.com/cineforgarr/cineforgarr/next/internal/infrastructure"
	"github.com/cineforgarr/cineforgarr/next/internal/movies"
	"github.com/cineforgarr/cineforgarr/next/internal/operatorflow"
	"github.com/cineforgarr/cineforgarr/next/internal/prefs"
	"github.com/cineforgarr/cineforgarr/next/internal/scheduler"
	"github.com/cineforgarr/cineforgarr/next/internal/secrets"
	"github.com/cineforgarr/cineforgarr/next/internal/storage"
	"github.com/cineforgarr/cineforgarr/next/internal/television"
	"github.com/cineforgarr/cineforgarr/next/internal/virtualimport"
)

const (
	cookieName = "cf_session"
	csrfHeader = "X-CSRF-Token"
	maxBody    = 64 << 10
)

type Server struct {
	kingdomMu sync.Mutex
	Acquire   *acquire.Store
	Scheduler *scheduler.Store
	Discovery *discovery.Store
	// Feeds holds the catalog providers discovery feeds may use. Nil means
	// no provider is connected; feeds then report what they need.
	Feeds     *feeds.Runtime
	Autopilot *autopilot.Pilot
	// Automation reports whether this process runs the Autopilot loop.
	Automation bool
	// SeriesMetadata resolves series for discovery admission (optional).
	SeriesMetadata television.MetadataProvider
	// DiscoverySeries, when set, gives discovery admissions series metadata
	// from the catalog the candidates came from (real TMDB on a fixture
	// server with CF_DISCOVERY_CONFIG); otherwise SeriesMetadata is used.
	DiscoverySeries television.MetadataProvider
	// DiscoveryReserved refuses candidates whose IDs the fixture catalog owns.
	DiscoveryReserved     func(discovery.Candidate) bool
	MovieMetadata         movies.MetadataProvider
	MetadataPreview       TMDBPreview
	CatalogRefreshEnabled bool
	ReleaseFlow           ReleaseRuntime
	VirtualRoutes         *operatorflow.Routes
	FixtureIndex          http.Handler
	// FixtureIndexURL is the loopback address of FixtureIndex, offered to
	// first-time setup as a synthetic test indexer (fixture runtime only).
	FixtureIndexURL string
	// LiveAcquisition is set when the operator wired real providers from the
	// owner configuration file; LibraryRoot is the catalog root key they serve.
	LiveAcquisition        bool
	LibraryRoot            string
	PhysicalFixtures       *operatorflow.PhysicalFixtures
	AcquisitionUnavailable bool
	Vault                  *secrets.Vault
	Indexers               indexers.Fixtures
	Auth                   *auth.Service
	Web                    fs.FS
	SecureCookies          bool
	Clock                  func() time.Time
	Conditions             func() scheduler.Conditions
	Resources              *infrastructure.Monitor
	// Health records warning acknowledgements (optional).
	Health *health.Store
	// Prefs stores interface preferences such as Advanced mode (optional).
	Prefs *prefs.Store
	// Storage holds named storage destinations (optional).
	Storage *storage.Store
	Logger  *log.Logger
	// Version is reported by the status endpoint.
	Version string
}

type ReleaseRuntime interface {
	Preview(context.Context, string, int64, int, int) (operatorflow.Offers, error)
	Select(context.Context, string, int64, int, int, string) (int64, error)
	ReRequest(context.Context, int64) (int64, error)
	ResumeTV(context.Context, int64, time.Time) (int, error)
	PublicationHealth(context.Context) (virtualimport.PublicationHealth, error)
}

func (s *Server) now() time.Time {
	if s.Clock != nil {
		return s.Clock()
	}
	return time.Now()
}

func (s *Server) conditions() scheduler.Conditions {
	if s.Conditions != nil {
		return s.Conditions()
	}
	if s.Resources != nil {
		return s.Resources.Current().Conditions
	}
	return scheduler.Conditions{}
}

func (s *Server) logf(format string, args ...any) {
	msg := secrets.RedactQuery(strings.TrimSpace(fmt.Sprintf(format, args...)))
	if s.Vault != nil {
		msg = s.Vault.Redact(msg)
	}
	if s.Logger != nil {
		s.Logger.Print(msg)
	} else {
		log.Print(msg)
	}
}

type apiError struct {
	Error string `json:"error"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, apiError{Error: msg})
}

// fail maps known error classes to statuses; anything else is logged and
// reported generically so internal detail never reaches the client.
func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, errBadRequest):
		writeError(w, http.StatusBadRequest, publicMessage(err, errBadRequest))
	case errors.Is(err, errConflict):
		writeError(w, http.StatusConflict, publicMessage(err, errConflict))
	case errors.Is(err, acquire.ErrDestinationBound):
		writeError(w, http.StatusConflict, acquire.ErrDestinationBound.Error())
	case errors.Is(err, sql.ErrNoRows):
		writeError(w, http.StatusNotFound, "not found")
	default:
		s.logf("api %s %s: %v", r.Method, r.URL.Path, err)
		writeError(w, http.StatusInternalServerError, "internal error")
	}
}

// publicMessage strips the class marker joined by badRequest/errConflict.
func publicMessage(err, class error) string {
	msg := strings.TrimPrefix(err.Error(), class.Error()+"\n")
	if errors.Is(err, sql.ErrNoRows) {
		return "referenced item does not exist"
	}
	return secrets.RedactQuery(msg)
}

var (
	errBadRequest = errors.New("bad request")
	errConflict   = errors.New("conflict")
)

func badRequest(msg string) error { return errors.Join(errBadRequest, errors.New(msg)) }

// decode reads exactly one bounded JSON object, rejecting unknown fields.
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	return decodeLimit(w, r, v, maxBody)
}

// decodeLimit is decode with a route-specific body limit (imports).
func decodeLimit(w http.ResponseWriter, r *http.Request, v any, limit int64) bool {
	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		writeError(w, http.StatusUnsupportedMediaType, "expected application/json")
		return false
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil || !errors.Is(d.Decode(new(any)), io.EOF) {
		writeError(w, http.StatusBadRequest, "expected one valid JSON object")
		return false
	}
	return true
}

type ctxKey struct{}

func sessionFrom(ctx context.Context) *auth.Session {
	sess, _ := ctx.Value(ctxKey{}).(*auth.Session)
	return sess
}

func securityHeaders(next http.Handler, tmdbArtwork bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		images := "'self' data:"
		if tmdbArtwork {
			images += " https://image.tmdb.org"
		}
		h.Set("Content-Security-Policy", "default-src 'self'; img-src "+images+"; style-src 'self'; script-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		next.ServeHTTP(w, r)
	})
}

func unsafeMethod(m string) bool {
	return m != http.MethodGet && m != http.MethodHead && m != http.MethodOptions
}

// crossSite rejects browser requests that declare a foreign origin.
func crossSite(r *http.Request) bool {
	if site := r.Header.Get("Sec-Fetch-Site"); site == "cross-site" {
		return true
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		o := strings.TrimPrefix(strings.TrimPrefix(origin, "https://"), "http://")
		return o != r.Host
	}
	return false
}

func (s *Server) authenticated(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(cookieName)
		if err != nil {
			writeError(w, http.StatusUnauthorized, "sign in required")
			return
		}
		sess, ok := s.Auth.Authenticate(c.Value, s.now())
		if !ok {
			writeError(w, http.StatusUnauthorized, "sign in required")
			return
		}
		if unsafeMethod(r.Method) && (crossSite(r) || r.Header.Get(csrfHeader) != sess.CSRF) {
			writeError(w, http.StatusForbidden, "missing or invalid CSRF token")
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, sess)))
	})
}

func clientKey(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// Handler returns the complete HTTP handler.
func (s *Server) Handler() http.Handler {
	public := http.NewServeMux()
	private := http.NewServeMux()
	s.publicRoutes(public)
	if s.FixtureIndex != nil {
		public.Handle("GET /fixtures/newznab", s.FixtureIndex)
	}
	s.libraryRoutes(private)
	s.qualityRoutes(private)
	s.releaseRoutes(private)
	s.indexerRoutes(private)
	s.schedulerRoutes(private)
	s.discoveryRoutes(private)
	s.autopilotRoutes(private)
	s.autopilotSourceRoutes(private)
	s.libraryIntelligenceRoutes(private)
	s.onboardingRoutes(private)
	s.storageRoutes(private)
	s.backupRoutes(private)
	s.infrastructureRoutes(private)
	s.operationsRoutes(private)
	s.healthRoutes(private)
	s.calendarRoutes(private)
	s.optionRoutes(private)
	s.catalogLifecycleRoutes(private)
	s.mediaIntelligenceRoutes(private)
	s.tmdbPreviewRoutes(private)
	public.Handle("/api/v1/", s.authenticated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Match the registered route rather than a raw URL prefix. Serialize
		// settings writes that shape onboarding review and activation.
		_, pattern := private.Handler(r)
		switch pattern {
		case "PUT /api/v1/scheduler/policy",
			"PUT /api/v1/profiles/{key}",
			"POST /api/v1/autopilot/presets/{key}",
			"POST /api/v1/indexers", "POST /api/v1/indexers/synthetic", "PUT /api/v1/indexers/{key}", "PUT /api/v1/indexers/{key}/credential",
			"DELETE /api/v1/indexers/{key}", "POST /api/v1/indexers/{key}/enabled",
			"PUT /api/v1/discovery/rules/{key}", "DELETE /api/v1/discovery/rules/{key}",
			"PUT /api/v1/storage/destinations/{key}", "DELETE /api/v1/storage/destinations/{key}",
			"POST /api/v1/config/restore",
			"PUT /api/v1/discovery/goals", "PUT /api/v1/discovery/lists/{name}", "DELETE /api/v1/discovery/lists/{name}":
			s.kingdomMu.Lock()
			defer s.kingdomMu.Unlock()
		}
		private.ServeHTTP(w, r)
	})))
	public.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "unknown endpoint")
	})
	public.Handle("/", s.static())
	return securityHeaders(public, s.MetadataPreview != nil || s.Feeds.RealTMDB())
}

func (s *Server) static() http.Handler {
	if s.Web == nil {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "web interface not bundled in this build", http.StatusNotFound)
		})
	}
	files := http.FileServerFS(s.Web)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if name == "" {
			name = "index.html"
		}
		if _, err := fs.Stat(s.Web, name); err != nil {
			if strings.HasPrefix(name, "assets/") || name == "manifest.webmanifest" || name == "worker.js" {
				http.NotFound(w, r)
				return
			}
			// Client-side routes fall back to the application shell.
			r2 := r.Clone(r.Context())
			r2.URL.Path = "/"
			w.Header().Set("Cache-Control", "no-cache")
			files.ServeHTTP(w, r2)
			return
		}
		if strings.HasPrefix(name, "assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		switch name {
		case "manifest.webmanifest":
			w.Header().Set("Content-Type", "application/manifest+json")
		case "worker.js":
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		}
		files.ServeHTTP(w, r)
	})
}

func (s *Server) publicRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, struct {
			Status string `json:"status"`
		}{"ok"})
	})
	m.HandleFunc("GET /api/v1/status", func(w http.ResponseWriter, r *http.Request) {
		out := map[string]any{"configured": s.Auth.Configured(), "authenticated": false, "version": s.Version,
			"fixture_acquisition": s.FixtureIndex != nil, "live_acquisition": s.LiveAcquisition}
		if c, err := r.Cookie(cookieName); err == nil {
			if sess, ok := s.Auth.Authenticate(c.Value, s.now()); ok {
				out["authenticated"], out["username"], out["csrf"] = true, sess.Username, sess.CSRF
			}
		}
		writeJSON(w, http.StatusOK, out)
	})
	m.HandleFunc("POST /api/v1/setup", func(w http.ResponseWriter, r *http.Request) {
		if crossSite(r) {
			writeError(w, http.StatusForbidden, "cross-site request refused")
			return
		}
		var body struct{ Token, Username, Password string }
		if !decode(w, r, &body) {
			return
		}
		switch err := s.Auth.Setup(body.Token, body.Username, body.Password, s.now()); {
		case errors.Is(err, auth.ErrAlreadySetUp):
			writeError(w, http.StatusConflict, err.Error())
		case errors.Is(err, auth.ErrBadSetupToken):
			writeError(w, http.StatusForbidden, err.Error())
		case errors.Is(err, auth.ErrWeakPassword), errors.Is(err, auth.ErrInvalidUsername):
			writeError(w, http.StatusBadRequest, err.Error())
		case err != nil:
			s.fail(w, r, err)
		default:
			writeJSON(w, http.StatusCreated, map[string]bool{"configured": true})
		}
	})
	m.HandleFunc("POST /api/v1/session", func(w http.ResponseWriter, r *http.Request) {
		if crossSite(r) {
			writeError(w, http.StatusForbidden, "cross-site request refused")
			return
		}
		var body struct{ Username, Password string }
		if !decode(w, r, &body) {
			return
		}
		token, sess, err := s.Auth.Login(clientKey(r), body.Username, body.Password, s.now())
		switch {
		case errors.Is(err, auth.ErrThrottled):
			writeError(w, http.StatusTooManyRequests, err.Error())
			return
		case errors.Is(err, auth.ErrNotSetUp):
			writeError(w, http.StatusConflict, err.Error())
			return
		case err != nil:
			writeError(w, http.StatusUnauthorized, auth.ErrBadCredentials.Error())
			return
		}
		http.SetCookie(w, &http.Cookie{Name: cookieName, Value: token, Path: "/", HttpOnly: true, Secure: s.SecureCookies,
			SameSite: http.SameSiteStrictMode, MaxAge: int(s.Auth.Absolute / time.Second)})
		writeJSON(w, http.StatusOK, map[string]string{"username": sess.Username, "csrf": sess.CSRF})
	})
	m.HandleFunc("DELETE /api/v1/session", func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(cookieName)
		if err == nil {
			sess, ok := s.Auth.Authenticate(c.Value, s.now())
			if ok && r.Header.Get(csrfHeader) != sess.CSRF {
				writeError(w, http.StatusForbidden, "missing or invalid CSRF token")
				return
			}
			s.Auth.Logout(c.Value)
		}
		http.SetCookie(w, &http.Cookie{Name: cookieName, Value: "", Path: "/", HttpOnly: true, Secure: s.SecureCookies,
			SameSite: http.SameSiteStrictMode, MaxAge: -1})
		w.WriteHeader(http.StatusNoContent)
	})
}

// virtualRuntime reports whether a virtual acquisition pipeline (isolated
// fixture or owner-configured live providers) is wired into this process.
func (s *Server) virtualRuntime() bool { return s.FixtureIndex != nil || s.LiveAcquisition }

// acquisitionRoot is the catalog root key new titles are assigned to.
func (s *Server) acquisitionRoot() string {
	if s.LibraryRoot != "" {
		return s.LibraryRoot
	}
	return "fixture"
}
