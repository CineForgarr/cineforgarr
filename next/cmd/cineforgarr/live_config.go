package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/egress"
	"github.com/cineforgarr/cineforgarr/next/internal/feeds"
	"github.com/cineforgarr/cineforgarr/next/internal/infinidysk"
	"github.com/cineforgarr/cineforgarr/next/internal/operatorflow"
	"github.com/cineforgarr/cineforgarr/next/internal/silo"
	"github.com/cineforgarr/cineforgarr/next/internal/tmdb"
)

// liveFile is the owner's live provider configuration. It is read once at
// startup from CF_LIVE_CONFIG; nothing in it can be changed through the API.
// Secrets are never in this file: each *_file names a separate 0600 file.
type liveFile struct {
	Root   string        `json:"root"`
	Egress []egress.Host `json:"egress"`
	TMDB   struct {
		Endpoint  string `json:"endpoint"`
		TokenFile string `json:"token_file"`
	} `json:"tmdb"`
	InfiniDysk struct {
		Endpoint string `json:"endpoint"`
		KeyFile  string `json:"api_key_file"`
	} `json:"infinidysk"`
	Silo struct {
		Endpoint  string            `json:"endpoint"`
		KeyFile   string            `json:"api_key_file"`
		Libraries []silo.LibraryMap `json:"libraries"`
	} `json:"silo"`
	Storage struct {
		LibraryDir   string   `json:"library_dir"`
		MoviesDir    string   `json:"movies_dir"`
		TVDir        string   `json:"tv_dir"`
		Remote       string   `json:"storage_remote"`
		Local        string   `json:"storage_local"`
		SourceRoots  []string `json:"source_roots"`
		MountProbe   string   `json:"mount_probe"`
		ProbeQuality bool     `json:"probe_quality"`
	} `json:"storage"`
	// Feeds optionally connects discovery feed providers. Each is off
	// unless configured here and allowed in egress.
	Feeds struct {
		TraktClientIDFile string `json:"trakt_client_id_file"`
		SimklTrending     bool   `json:"simkl_trending"`
	} `json:"feeds"`
	Limits struct {
		DailySubmissions int `json:"daily_submissions"`
		MaxChecks        int `json:"max_checks"`
		PollSeconds      int `json:"poll_seconds"`
		MaxNZBMiB        int `json:"max_nzb_mib"`
		// ReleaseAttempts is how many distinct releases one movie may try
		// after definitive release failures (default 2).
		ReleaseAttempts int `json:"release_attempts"`
	} `json:"limits"`
}

// readPrivateFile accepts only a regular, owner-only file of bounded size.
func readPrivateFile(p string, limit int64) ([]byte, error) {
	if !filepath.IsAbs(p) {
		return nil, fmt.Errorf("%s must be an absolute path", p)
	}
	info, err := os.Lstat(p)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s must be a regular file readable only by its owner (0600 or 0400)", p)
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return nil, fmt.Errorf("%s must be owned by the service user", p)
	}
	if info.Size() > limit {
		return nil, fmt.Errorf("%s exceeds %d bytes", p, limit)
	}
	return os.ReadFile(p)
}

func readSecret(p string) (string, error) {
	b, err := readPrivateFile(p, 4096)
	if err != nil {
		return "", err
	}
	s := strings.TrimSpace(string(b))
	if s == "" || strings.ContainsAny(s, "\r\n") {
		return "", fmt.Errorf("%s must contain one non-empty line", p)
	}
	return s, nil
}

type liveRuntime struct {
	egress    *egress.Policy
	tmdb      *tmdb.Client
	trakt     *feeds.Trakt
	simkl     *feeds.Simkl
	cfg       operatorflow.LiveConfig
	sabOrigin string
}

// loadLive validates the whole file before any client exists: every endpoint
// must be on the egress allowlist and limits must stay within alpha bounds.
func loadLive(path string) (liveRuntime, error) {
	raw, err := readPrivateFile(path, 64<<10)
	if err != nil {
		return liveRuntime{}, fmt.Errorf("live configuration: %w", err)
	}
	var f liveFile
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return liveRuntime{}, fmt.Errorf("live configuration: %w", err)
	}
	policy, err := egress.New(f.Egress)
	if err != nil {
		return liveRuntime{}, err
	}
	if f.TMDB.Endpoint == "" {
		f.TMDB.Endpoint = tmdb.DefaultEndpoint
	}
	for name, ep := range map[string]string{"tmdb": f.TMDB.Endpoint, "infinidysk": f.InfiniDysk.Endpoint, "silo": f.Silo.Endpoint} {
		if err := policy.Check(ep); err != nil {
			return liveRuntime{}, fmt.Errorf("%s endpoint: %w", name, err)
		}
	}
	l := f.Limits
	if l.DailySubmissions == 0 {
		l.DailySubmissions = 3
	}
	if l.MaxChecks == 0 {
		l.MaxChecks = 240
	}
	if l.PollSeconds == 0 {
		l.PollSeconds = 30
	}
	if l.MaxNZBMiB == 0 {
		l.MaxNZBMiB = 16
	}
	if l.ReleaseAttempts == 0 {
		l.ReleaseAttempts = 2
	}
	if l.DailySubmissions < 1 || l.DailySubmissions > 50 || l.MaxChecks < 10 || l.MaxChecks > 2000 ||
		l.PollSeconds < 10 || l.PollSeconds > 600 || l.MaxNZBMiB < 1 || l.MaxNZBMiB > 32 ||
		l.ReleaseAttempts < 1 || l.ReleaseAttempts > 5 {
		return liveRuntime{}, errors.New("live limits are outside the private-alpha bounds")
	}
	token, err := readSecret(f.TMDB.TokenFile)
	if err != nil {
		return liveRuntime{}, fmt.Errorf("tmdb token: %w", err)
	}
	idkKey, err := readSecret(f.InfiniDysk.KeyFile)
	if err != nil {
		return liveRuntime{}, fmt.Errorf("infinidysk key: %w", err)
	}
	siloKey, err := readSecret(f.Silo.KeyFile)
	if err != nil {
		return liveRuntime{}, fmt.Errorf("silo key: %w", err)
	}
	var trakt *feeds.Trakt
	if f.Feeds.TraktClientIDFile != "" {
		if err := policy.Check(feeds.TraktEndpoint); err != nil {
			return liveRuntime{}, fmt.Errorf("trakt endpoint: %w", err)
		}
		id, err := readSecret(f.Feeds.TraktClientIDFile)
		if err != nil {
			return liveRuntime{}, fmt.Errorf("trakt client id: %w", err)
		}
		if trakt, err = feeds.NewTrakt(feeds.TraktEndpoint, id, policy.Client(15*time.Second)); err != nil {
			return liveRuntime{}, fmt.Errorf("trakt: %w", err)
		}
	}
	var simkl *feeds.Simkl
	if f.Feeds.SimklTrending {
		if err := policy.Check(feeds.SimklEndpoint); err != nil {
			return liveRuntime{}, fmt.Errorf("simkl endpoint: %w", err)
		}
		if simkl, err = feeds.NewSimkl(feeds.SimklEndpoint, policy.Client(15*time.Second)); err != nil {
			return liveRuntime{}, fmt.Errorf("simkl: %w", err)
		}
	}
	meta, err := tmdb.New(f.TMDB.Endpoint, token, tmdb.Options{Client: policy.Client(15 * time.Second)})
	if err != nil {
		return liveRuntime{}, err
	}
	sab, err := infinidysk.New(f.InfiniDysk.Endpoint, idkKey, infinidysk.Options{Client: policy.Client(20 * time.Second),
		Timeout: 20 * time.Second, MaxNZBBytes: l.MaxNZBMiB << 20, AllowPlainHTTP: policy.AllowsPlainHTTP(f.InfiniDysk.Endpoint)})
	if err != nil {
		return liveRuntime{}, fmt.Errorf("infinidysk: %w", err)
	}
	server, err := silo.NewHTTP(f.Silo.Endpoint, siloKey, silo.HTTPOptions{Client: policy.Client(15 * time.Second), Libraries: f.Silo.Libraries})
	if err != nil {
		return liveRuntime{}, fmt.Errorf("silo: %w", err)
	}
	s := f.Storage
	if s.MoviesDir == "" {
		s.MoviesDir = "movies"
	}
	if s.TVDir == "" {
		s.TVDir = "tv"
	}
	for _, lib := range f.Silo.Libraries {
		local := filepath.Clean(lib.LocalRoot)
		if local != filepath.Join(s.LibraryDir, s.MoviesDir) && local != filepath.Join(s.LibraryDir, s.TVDir) {
			return liveRuntime{}, fmt.Errorf("silo library %s must map the movies or tv directory under library_dir", lib.LibraryID)
		}
	}
	origin, _ := url.Parse(f.InfiniDysk.Endpoint)
	originKey := strings.ToLower(origin.Hostname()) + ":" + origin.Port()
	if origin.Port() == "" {
		if origin.Scheme == "https" {
			originKey += "443"
		} else {
			originKey += "80"
		}
	}
	return liveRuntime{egress: policy, tmdb: meta, trakt: trakt, simkl: simkl, sabOrigin: originKey, cfg: operatorflow.LiveConfig{
		Root: f.Root, BackendOrigin: originKey, LibraryDir: s.LibraryDir, MoviesDir: s.MoviesDir, TVDir: s.TVDir,
		StorageRemote: s.Remote, StorageLocal: s.Local, SourceRoots: s.SourceRoots, MountProbe: s.MountProbe,
		ProbeQuality: s.ProbeQuality,
		SAB:          sab, Silo: server, MaxNZBBytes: int64(l.MaxNZBMiB) << 20,
		Policy: acquire.Policy{DailyLimit: l.DailySubmissions, MaxChecks: l.MaxChecks, MaxAttempts: l.ReleaseAttempts,
			Delay: time.Duration(l.PollSeconds) * time.Second, CallTimeout: 30 * time.Second},
	}}, nil
}

// validateLiveRoots refuses shared receipt origins and filesystem overlap.
// It only inspects explicitly configured directory witnesses, never walks
// a mount. Independent partitions on a shared provider are not supported.
func validateLiveRoots(runtimes []liveRuntime) error {
	if len(runtimes) < 2 {
		return nil
	}
	type directory struct {
		path string
		info os.FileInfo
	}
	roots, origins := map[string]bool{}, map[string]bool{}
	var owned []directory
	for _, r := range runtimes {
		if roots[r.cfg.Root] || origins[r.sabOrigin] || r.sabOrigin == "" {
			return errors.New("live virtual roots need distinct catalog keys and SAB origins")
		}
		roots[r.cfg.Root], origins[r.sabOrigin] = true, true
		var local []directory
		for _, p := range append([]string{r.cfg.LibraryDir, r.cfg.StorageLocal, r.cfg.MountProbe}, r.cfg.SourceRoots...) {
			resolved, err := filepath.EvalSymlinks(p)
			if err != nil {
				return errors.New("configured virtual root cannot be verified")
			}
			info, err := os.Stat(resolved)
			if err != nil || !info.IsDir() {
				return errors.New("live virtual root needs an existing directory")
			}
			for _, d := range owned {
				if os.SameFile(info, d.info) || strings.HasPrefix(resolved, d.path+string(filepath.Separator)) ||
					strings.HasPrefix(d.path, resolved+string(filepath.Separator)) {
					return errors.New("configured virtual roots overlap")
				}
			}
			local = append(local, directory{resolved, info})
		}
		owned = append(owned, local...)
	}
	return nil
}
