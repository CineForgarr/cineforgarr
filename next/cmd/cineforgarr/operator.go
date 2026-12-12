package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	operatorapi "github.com/cineforgarr/cineforgarr/next/internal/api"
	"github.com/cineforgarr/cineforgarr/next/internal/auth"
	"github.com/cineforgarr/cineforgarr/next/internal/autopilot"
	"github.com/cineforgarr/cineforgarr/next/internal/backlog"
	"github.com/cineforgarr/cineforgarr/next/internal/discovery"
	"github.com/cineforgarr/cineforgarr/next/internal/feeds"
	"github.com/cineforgarr/cineforgarr/next/internal/health"
	"github.com/cineforgarr/cineforgarr/next/internal/indexers"
	"github.com/cineforgarr/cineforgarr/next/internal/infrastructure"
	"github.com/cineforgarr/cineforgarr/next/internal/operatorflow"
	"github.com/cineforgarr/cineforgarr/next/internal/prefs"
	"github.com/cineforgarr/cineforgarr/next/internal/release"
	"github.com/cineforgarr/cineforgarr/next/internal/rsssync"
	"github.com/cineforgarr/cineforgarr/next/internal/scheduler"
	"github.com/cineforgarr/cineforgarr/next/internal/secrets"
	"github.com/cineforgarr/cineforgarr/next/internal/storage"
	"github.com/cineforgarr/cineforgarr/next/internal/television"
	"github.com/cineforgarr/cineforgarr/next/internal/tmdb"
	"github.com/cineforgarr/cineforgarr/next/internal/webui"
)

// Version is set at link time.
var Version = "dev"

type operatorConfig struct {
	DataDir       string
	Listen        string
	SecretKeyFile string
	SecureCookies bool
	Automation    bool
	Reports       bool
	Interval      time.Duration
	// FeedEvery is the recent-feed interval; zero disables feed sync.
	FeedEvery          time.Duration
	FixtureAcquisition bool
	// FixtureShowcase adds the larger fictional showcase catalog to the
	// fixture runtime, for an isolated owner demo.
	FixtureShowcase     bool
	FixturePhysical     bool
	FixtureLoseResponse bool
	FixtureRoots        []string
	// LiveConfig is the owner's live provider file (CF_LIVE_CONFIG). It is
	// mutually exclusive with every fixture mode.
	LiveConfig         string
	LiveExtraRoots     []string
	MetadataReadConfig string
	// DiscoveryConfig is the owner's read-only discovery provider file
	// (CF_DISCOVERY_CONFIG): real catalogs for discovery, never acquisition.
	DiscoveryConfig string
	CatalogRefresh  bool
	// Tests can inject telemetry without weakening the real disk guard.
	resourceSample func(context.Context, *acquire.Store, string) infrastructure.Sample
	rejectVerify   *atomic.Bool
	stageHook      func(string)
	// liveTune lets tests shorten live polling below the owner-facing bounds.
	liveTune       func(*operatorflow.LiveConfig)
	fixtureQuality acquire.QualityProbe
}

func loadOperatorConfig() (operatorConfig, error) {
	c := operatorConfig{
		DataDir:       env("DATA_DIR", "./data"),
		Listen:        env("LISTEN", "127.0.0.1:8099"),
		SecretKeyFile: env("SECRET_KEY_FILE", ""),
		Interval:      time.Minute,
	}
	if c.DataDir == "" {
		return c, errors.New("CF_DATA_DIR must not be empty")
	}
	var err error
	if c.DataDir, err = filepath.Abs(c.DataDir); err != nil {
		return c, err
	}
	switch v := env("SECURE_COOKIES", "false"); v {
	case "true", "false":
		c.SecureCookies = v == "true"
	default:
		return c, errors.New("CF_SECURE_COOKIES must be true or false")
	}
	switch v := env("AUTOMATION", "off"); v {
	case "on", "off":
		c.Automation = v == "on"
	default:
		return c, errors.New("CF_AUTOMATION must be on or off")
	}
	switch v := env("REPORTS", "off"); v {
	case "on", "off":
		c.Reports = v == "on"
	default:
		return c, errors.New("CF_REPORTS must be on or off")
	}
	if c.Reports && !c.Automation {
		return c, errors.New("CF_REPORTS requires the local CF_AUTOMATION loop")
	}
	switch env("FIXTURE_ACQUISITION", "off") {
	case "off":
	case "on":
		c.FixtureAcquisition = true
	default:
		return c, errors.New("CF_FIXTURE_ACQUISITION must be on or off")
	}
	switch env("FIXTURE_SHOWCASE", "off") {
	case "off":
	case "on":
		if !c.FixtureAcquisition {
			return c, errors.New("CF_FIXTURE_SHOWCASE requires CF_FIXTURE_ACQUISITION=on")
		}
		c.FixtureShowcase = true
	default:
		return c, errors.New("CF_FIXTURE_SHOWCASE must be on or off")
	}
	switch env("FIXTURE_PHYSICAL", "off") {
	case "off":
	case "on":
		if !c.FixtureAcquisition {
			return c, errors.New("physical fixtures require the isolated acquisition fixture runtime")
		}
		c.FixturePhysical = true
	default:
		return c, errors.New("CF_FIXTURE_PHYSICAL must be on or off")
	}
	switch env("FIXTURE_SAB_RESPONSE", "normal") {
	case "normal":
	case "lost":
		if !c.FixtureAcquisition {
			return c, errors.New("fixture loss requires fixture acquisition")
		}
		c.FixtureLoseResponse = true
	default:
		return c, errors.New("CF_FIXTURE_SAB_RESPONSE must be normal or lost")
	}
	if p := env("LIVE_CONFIG", ""); p != "" {
		if c.FixtureAcquisition {
			return c, errors.New("CF_LIVE_CONFIG cannot be combined with fixture acquisition")
		}
		if !filepath.IsAbs(p) {
			return c, errors.New("CF_LIVE_CONFIG must be an absolute path")
		}
		if !c.Automation {
			return c, errors.New("live acquisition requires CF_AUTOMATION=on")
		}
		c.LiveConfig = p
	}
	if p := env("TMDB_READ_CONFIG", ""); p != "" {
		if c.LiveConfig != "" || !filepath.IsAbs(p) {
			return c, errors.New("CF_TMDB_READ_CONFIG must be absolute and cannot enable live acquisition")
		}
		c.MetadataReadConfig = p
	}
	if p := env("DISCOVERY_CONFIG", ""); p != "" {
		if c.LiveConfig != "" || !filepath.IsAbs(p) {
			return c, errors.New("CF_DISCOVERY_CONFIG must be absolute and cannot be combined with CF_LIVE_CONFIG (the live file has its own feeds block)")
		}
		if c.FixtureShowcase {
			return c, errors.New("CF_DISCOVERY_CONFIG cannot be combined with the fictional showcase catalog")
		}
		c.DiscoveryConfig = p
	}
	if p := env("LIVE_EXTRA_ROOTS", ""); p != "" {
		c.LiveExtraRoots = strings.Split(p, ",")
		if err := validateExtraRootFiles(c.LiveConfig, c.LiveExtraRoots); err != nil {
			return c, err
		}
	}
	if c.FixtureAcquisition {
		addr, err := netip.ParseAddrPort(c.Listen)
		if !c.Automation || err != nil || !addr.Addr().IsLoopback() {
			return c, errors.New("fixture acquisition requires CF_AUTOMATION=on and a literal loopback CF_LISTEN")
		}
	}
	if raw := env("FIXTURE_VIRTUAL_ROOTS", ""); raw != "" {
		c.FixtureRoots = strings.Split(raw, ",")
		if err := validateFixtureRoots(c.FixtureAcquisition, c.FixtureRoots); err != nil {
			return c, err
		}
	}
	if s := env("SCHEDULER_INTERVAL_SECONDS", ""); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 5 || n > 3600 {
			return c, errors.New("CF_SCHEDULER_INTERVAL_SECONDS must be 5..3600")
		}
		c.Interval = time.Duration(n) * time.Second
	}
	// Feed sync: on by default only in the fixture runtime. Live use needs
	// CF_FEED_SYNC=on, and each indexer is still read only while the feed
	// stays within a quarter of its configured daily request limit.
	every := autopilot.DefaultFeedEvery
	if s := env("FEED_SYNC_MINUTES", ""); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 5 || n > 1440 {
			return c, errors.New("CF_FEED_SYNC_MINUTES must be 5..1440")
		}
		every = time.Duration(n) * time.Minute
	}
	switch env("FEED_SYNC", "auto") {
	case "auto":
		if c.FixtureAcquisition {
			c.FeedEvery = every
		}
	case "on":
		if !c.FixtureAcquisition && c.LiveConfig == "" {
			return c, errors.New("CF_FEED_SYNC=on needs fixture or live acquisition")
		}
		c.FeedEvery = every
	case "off":
	default:
		return c, errors.New("CF_FEED_SYNC must be auto, on or off")
	}
	switch env("CATALOG_REFRESH", "off") {
	case "off":
	case "on":
		if !c.Automation || (!c.FixtureAcquisition && c.LiveConfig == "") {
			return c, errors.New("CF_CATALOG_REFRESH needs automation and an acquisition catalog provider")
		}
		c.CatalogRefresh = true
	default:
		return c, errors.New("CF_CATALOG_REFRESH must be on or off")
	}
	if c.SecretKeyFile != "" && !filepath.IsAbs(c.SecretKeyFile) {
		return c, errors.New("CF_SECRET_KEY_FILE must be an absolute path")
	}
	return c, nil
}

func validateFixtureRoots(enabled bool, keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	if !enabled || len(keys) > 3 {
		return errors.New("up to three additional virtual roots require fixture acquisition")
	}
	seen := map[string]bool{operatorflow.RootKey: true}
	for _, key := range keys {
		if !operatorflow.ValidRouteKey(key) || seen[key] {
			return errors.New("invalid or duplicate fixture virtual root")
		}
		seen[key] = true
	}
	return nil
}

func validateExtraRootFiles(primary string, extra []string) error {
	if len(extra) == 0 {
		return nil
	}
	if primary == "" || len(extra) > 3 {
		return errors.New("CF_LIVE_EXTRA_ROOTS requires CF_LIVE_CONFIG and at most three files")
	}
	seen := map[string]bool{primary: true}
	for _, p := range extra {
		if !filepath.IsAbs(p) || filepath.Clean(p) != p || seen[p] {
			return errors.New("additional live root configs must be distinct absolute paths")
		}
		seen[p] = true
	}
	return nil
}

// movieSearchHandler records an acquisition intent for a wanted movie. The
// acquisition worker that performs search and submission needs a configured
// download backend, which this build does not wire to live services.
func movieSearchHandler(store *acquire.Store) scheduler.Handler {
	return func(ctx context.Context, t scheduler.Task) scheduler.Outcome {
		raw, ok := strings.CutPrefix(t.Subject, "movie:")
		id, err := strconv.ParseInt(raw, 10, 64)
		if !ok || err != nil {
			return scheduler.Outcome{Result: scheduler.PermanentFailure, Detail: "invalid movie subject"}
		}
		j, created, err := store.RequestMonitoredMovie(ctx, id, time.Now())
		if err != nil {
			return scheduler.Outcome{Result: scheduler.Retry, Detail: "could not record acquisition intent"}
		}
		if !created {
			return scheduler.Outcome{Result: scheduler.Succeeded, Detail: fmt.Sprintf("acquisition already recorded (intent %d)", j.ID)}
		}
		return scheduler.Outcome{Result: scheduler.Succeeded, Detail: fmt.Sprintf("acquisition intent %d recorded", j.ID)}
	}
}

// discoveryEngine builds a discovery engine over the stored lists and the
// enabled feeds.
func discoveryEngine(ctx context.Context, store *acquire.Store, disc *discovery.Store, vault *secrets.Vault, series television.MetadataProvider, fixture bool, routes *operatorflow.Routes, rt *feeds.Runtime, reserved func(discovery.Candidate) bool) (*discovery.Engine, error) {
	sources, _, err := disc.Lists(ctx)
	if err != nil {
		return nil, err
	}
	fs, err := disc.Feeds(ctx)
	if err != nil {
		return nil, err
	}
	sources = append(sources, rt.Sources(fs)...)
	admitter := discovery.LibraryAdmitter{Store: store, Series: series, EmptySeriesFixture: fixture, Reserved: reserved}
	if routes != nil {
		admitter.RootReady = routes.Healthy
	}
	return &discovery.Engine{Store: disc, Sources: sources, Library: store, Admitter: admitter, Redact: vault.Redact}, nil
}

// discoveryHandler applies one discovery pass over the stored lists. Unless
// Autopilot is autonomous, eligible titles wait for operator approval.
func discoveryHandler(store *acquire.Store, disc *discovery.Store, vault *secrets.Vault, pilot *autopilot.Pilot, series television.MetadataProvider, fixture bool, routes *operatorflow.Routes, rt *feeds.Runtime, reserved func(discovery.Candidate) bool) scheduler.Handler {
	return func(ctx context.Context, _ scheduler.Task) scheduler.Outcome {
		e, err := discoveryEngine(ctx, store, disc, vault, series, fixture, routes, rt, reserved)
		if err != nil {
			return scheduler.Outcome{Result: scheduler.Retry, Detail: "could not load discovery lists"}
		}
		if e.RequireApproval, err = pilot.RequireApproval(ctx); err != nil {
			return scheduler.Outcome{Result: scheduler.Retry, Detail: "could not read the autopilot mode"}
		}
		rep, err := e.Run(ctx, false, time.Now())
		if err != nil {
			return scheduler.Outcome{Result: scheduler.Retry, Detail: "discovery run failed"}
		}
		return scheduler.Outcome{Result: scheduler.Succeeded,
			Detail: fmt.Sprintf("%d candidates, %d admitted, %d awaiting approval, %d deferred", rep.Unique,
				rep.Counts[discovery.Admitted], rep.Counts[discovery.Awaiting], rep.Counts[discovery.Deferred])}
	}
}

// feedSyncHandler reads the recent feeds once and brings forward the backlog
// searches whose titles appear in them. A feed failure is reported in the
// detail; it does not fail the pass, since the next slot reads again.
func feedSyncHandler(store *acquire.Store, feeds rsssync.Feeds, sched *scheduler.Store, every time.Duration) scheduler.Handler {
	return func(ctx context.Context, _ scheduler.Task) scheduler.Outcome {
		now := time.Now()
		w, err := rsssync.WantedFrom(ctx, store, now)
		if err != nil {
			return scheduler.Outcome{Result: scheduler.Retry, Detail: "could not read the backlog"}
		}
		rep, err := rsssync.Run(ctx, feeds, w, sched, int((24*time.Hour+every-1)/max(every, time.Minute)), now)
		if err != nil {
			return scheduler.Outcome{Result: scheduler.Retry, Detail: "feed pass failed"}
		}
		return scheduler.Outcome{Result: scheduler.Succeeded, Detail: rep.String()}
	}
}

func runOperator(ctx context.Context) error {
	cfg, err := loadOperatorConfig()
	if err != nil {
		return err
	}
	// Databases, WAL/SHM files and the account file are private to the
	// service user.
	syscall.Umask(0o077)
	listener, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}
	return runOperatorOn(ctx, cfg, listener, func(tok string) {
		log.Printf("first-run setup: open the web interface and enter setup token %s", tok)
	})
}

func runOperatorOn(ctx context.Context, cfg operatorConfig, listener net.Listener, setupToken func(string)) error {
	defer listener.Close()
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return err
	}
	store, err := acquire.Open(ctx, filepath.Join(cfg.DataDir, "library.sqlite"))
	if err != nil {
		return err
	}
	defer store.Close()
	sched, err := scheduler.Open(ctx, filepath.Join(cfg.DataDir, "scheduler.sqlite"))
	if err != nil {
		return err
	}
	defer sched.Close()
	disc, err := discovery.Open(ctx, filepath.Join(cfg.DataDir, "discovery.sqlite"))
	if err != nil {
		return err
	}
	defer disc.Close()
	ap, err := autopilot.Open(ctx, filepath.Join(cfg.DataDir, "autopilot.sqlite"))
	if err != nil {
		return err
	}
	defer ap.Close()
	healthStore, err := health.Open(ctx, filepath.Join(cfg.DataDir, "health.sqlite"))
	if err != nil {
		return err
	}
	defer healthStore.Close()
	vault, err := secrets.Open(filepath.Join(cfg.DataDir, "secrets.json"), cfg.SecretKeyFile)
	if err != nil {
		return fmt.Errorf("credential store: %w", err)
	}
	account, err := auth.Open(filepath.Join(cfg.DataDir, "operator.json"))
	if err != nil {
		return fmt.Errorf("operator account: %w", err)
	}
	if tok := account.SetupToken(); tok != "" && setupToken != nil {
		setupToken(tok)
	}
	if !vault.Encrypted() {
		log.Print("credentials are protected by file permissions only; set CF_SECRET_KEY_FILE to seal them with a separate key")
	}
	var live liveRuntime
	var liveRoots []liveRuntime
	var seriesMeta television.MetadataProvider
	switch {
	case cfg.LiveConfig != "":
		if live, err = loadLive(cfg.LiveConfig); err != nil {
			return err
		}
		seriesMeta = live.tmdb
		if cfg.liveTune != nil {
			cfg.liveTune(&live.cfg)
		}
		liveRoots = append(liveRoots, live)
		if err := validateExtraRootFiles(cfg.LiveConfig, cfg.LiveExtraRoots); err != nil {
			return err
		}
		for _, filename := range cfg.LiveExtraRoots {
			root, err := loadLive(filename)
			if err != nil {
				return err
			}
			root.cfg.AdditionalRoot = true
			liveRoots = append(liveRoots, root)
		}
		if err := validateLiveRoots(liveRoots); err != nil {
			return err
		}
	case cfg.FixtureAcquisition:
		seriesMeta = operatorflow.Metadata{}
	}
	var routes *operatorflow.Routes
	// Feed providers: the live TMDB client when live acquisition is
	// configured, the in-process simulator for the fixture showcase, else
	// none (feeds then say what they need). The metadata preview token is
	// never used for discovery.
	feedRuntime := &feeds.Runtime{}
	// Series admitted by discovery need series metadata from the same
	// catalog the candidates came from.
	admitSeries := seriesMeta
	var reserved func(discovery.Candidate) bool
	switch {
	case cfg.LiveConfig != "":
		feedRuntime.TMDB, feedRuntime.Trakt, feedRuntime.Simkl = live.tmdb, live.trakt, live.simkl
	case cfg.DiscoveryConfig != "":
		dp, err := loadDiscoveryConfig(cfg.DiscoveryConfig)
		if err != nil {
			return err
		}
		feedRuntime, admitSeries = dp.feeds, dp.catalog
		if cfg.FixtureAcquisition {
			reserved = func(c discovery.Candidate) bool {
				return operatorflow.FixtureCatalogID(c.Media == discovery.Series, c.TMDBID)
			}
		}
		log.Printf("discovery uses real read-only providers (%s); acquisition stays %s", strings.Join(dp.hosts, ", "),
			map[bool]string{true: "simulated (fixture, no downloads)", false: "unavailable"}[cfg.FixtureAcquisition])
	case cfg.FixtureAcquisition && cfg.FixtureShowcase:
		if feedRuntime.TMDB, err = operatorflow.SimulatedTMDBClient(); err != nil {
			return err
		}
		feedRuntime.TMDBSimulated = true
	}
	pilot := &autopilot.Pilot{Store: ap, Scheduler: sched, FeedEvery: cfg.FeedEvery, Backlog: backlog.Engine{Source: store, Scheduler: sched},
		Discovery: func(ctx context.Context, now time.Time) (discovery.Report, error) {
			e, err := discoveryEngine(ctx, store, disc, vault, admitSeries, cfg.FixtureAcquisition, routes, feedRuntime, reserved)
			if err != nil {
				return discovery.Report{}, err
			}
			return e.Run(ctx, true, now)
		}}
	resources := &infrastructure.Monitor{}
	sample := cfg.resourceSample
	if sample == nil {
		sample = operatorResources
	}
	resources.Observe(sample(ctx, store, cfg.DataDir), time.Now())
	srv := &operatorapi.Server{Acquire: store, Scheduler: sched, Discovery: disc, Feeds: feedRuntime, Autopilot: pilot, Automation: cfg.Automation, Vault: vault, Auth: account, Web: webui.FS(),
		Indexers: indexers.Fixtures{Registry: store, Credentials: vault}, SecureCookies: cfg.SecureCookies, Version: Version, Resources: resources, Health: healthStore,
		Prefs:                  prefs.Open(filepath.Join(cfg.DataDir, "preferences.json")),
		Storage:                storage.Open(filepath.Join(cfg.DataDir, "storage.json")),
		AcquisitionUnavailable: !cfg.FixtureAcquisition && cfg.LiveConfig == ""}
	srv.CatalogRefreshEnabled = cfg.CatalogRefresh
	if cfg.DiscoveryConfig != "" {
		srv.DiscoverySeries, srv.DiscoveryReserved = admitSeries, reserved
	}
	if cfg.MetadataReadConfig != "" {
		if cfg.LiveConfig != "" {
			return errors.New("TMDB preview cannot be combined with live acquisition")
		}
		srv.MetadataPreview, err = loadMetadataPreview(cfg.MetadataReadConfig)
		if err != nil {
			return err
		}
	}
	var flows []*operatorflow.Flow
	if err := validateFixtureRoots(cfg.FixtureAcquisition, cfg.FixtureRoots); err != nil {
		return err
	}
	if cfg.LiveConfig != "" {
		srv.Indexers.Egress = live.egress
		for _, configured := range liveRoots {
			flow, err := operatorflow.OpenLive(ctx, cfg.DataDir, store, srv.Indexers, configured.cfg)
			if err != nil {
				return fmt.Errorf("live acquisition: %w", err)
			}
			defer flow.Close()
			flows = append(flows, flow)
		}
		// Manual title search and adds go through a bounded cache; the
		// acquisition flow keeps reading fresh details directly.
		catalog := tmdb.NewCatalog(live.tmdb)
		srv.MovieMetadata, srv.SeriesMetadata = catalog, catalog
		srv.LiveAcquisition, srv.LibraryRoot = true, flows[0].Root()
		log.Printf("live acquisition enabled for %d configured roots; providers are contacted only by scheduled or operator work", len(flows))
	}
	if cfg.FixtureShowcase {
		operatorflow.EnableShowcase()
		log.Printf("showcase catalog enabled: fictional titles, simulated services, no network")
	}
	if cfg.FixtureAcquisition {
		for _, key := range append([]string{operatorflow.RootKey}, cfg.FixtureRoots...) {
			flow, err := operatorflow.OpenFixtureRoot(ctx, cfg.DataDir, store, srv.Indexers, cfg.FixtureLoseResponse, key)
			if err != nil {
				return err
			}
			if cfg.stageHook != nil {
				flow.SetStageHook(cfg.stageHook)
			}
			if cfg.fixtureQuality != nil {
				flow.SetQualityProbe(cfg.fixtureQuality)
			}
			defer flow.Close()
			flows = append(flows, flow)
		}
		srv.MovieMetadata = operatorflow.Metadata{}
		srv.SeriesMetadata = operatorflow.Metadata{}
		srv.FixtureIndex = http.HandlerFunc(operatorflow.Index)
		srv.FixtureIndexURL = loopbackURL(listener.Addr(), "/fixtures/newznab")
		if cfg.FixturePhysical {
			physical, err := operatorflow.OpenPhysicalFixtures(cfg.DataDir)
			if err != nil {
				return err
			}
			defer physical.Close()
			srv.PhysicalFixtures = physical
		}
		if _, err = store.Profile(ctx, "fixture-hd"); errors.Is(err, sql.ErrNoRows) {
			err = store.SaveProfile(ctx, release.Profile{Key: "fixture-hd", Label: "Synthetic HD",
				Selection: release.Preferences{QualityFallback: []string{"1080p"}}})
		}
		if err != nil {
			return err
		}
	}
	if len(flows) > 0 {
		routes, err = operatorflow.NewRoutes(store, flows...)
		if err != nil {
			return err
		}
		srv.ReleaseFlow, srv.VirtualRoutes = routes, routes
		upgradeRoots := map[string]bool{}
		for _, f := range flows {
			upgradeRoots[f.Root()] = f.SupportsUpgrades()
		}
		pilot.Backlog = backlog.Engine{Source: store, Scheduler: sched, UpgradeRoots: upgradeRoots}
	}
	httpServer := &http.Server{Addr: cfg.Listen, Handler: srv.Handler(), ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 15 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32 << 10}
	log.Printf("operator interface listening on %s (automation %s)", listener.Addr(), map[bool]string{true: "on", false: "off"}[cfg.Automation])
	errs := make(chan error, 2)
	go func() { errs <- httpServer.Serve(listener) }()
	loopCtx, stop := context.WithCancel(ctx)
	defer stop()
	loopDone := make(chan struct{})
	if !cfg.Automation {
		close(loopDone)
	} else {
		go func() {
			defer close(loopDone)
			handlers := map[string]scheduler.Handler{
				scheduler.KindMovieSearch: movieSearchHandler(store),
				scheduler.KindDiscovery:   discoveryHandler(store, disc, vault, pilot, admitSeries, cfg.FixtureAcquisition, routes, feedRuntime, reserved),
				scheduler.KindFeedSync:    feedSyncHandler(store, srv.Indexers, sched, cfg.FeedEvery),
			}
			if routes != nil {
				handlers[scheduler.KindMovieSearch] = routes.Handler(scheduler.KindMovieSearch)
				handlers[scheduler.KindEpisodeSearch] = routes.Handler(scheduler.KindEpisodeSearch)
				handlers[scheduler.KindUpgradeSearch] = routes.Handler(scheduler.KindUpgradeSearch)
			}
			tick := time.NewTicker(cfg.Interval)
			defer tick.Stop()
			var nextReport time.Time
			var nextCatalog time.Time
			for {
				now := time.Now()
				resources.Observe(sample(loopCtx, store, cfg.DataDir), now)
				if cfg.Reports && !now.Before(nextReport) {
					if err := store.GenerateRoyalDecrees(loopCtx, now); err != nil {
						nextReport = now.Add(5 * time.Minute)
						if loopCtx.Err() == nil {
							log.Printf("could not produce Royal Decrees: %v", err)
						}
					} else {
						nextReport = now.Add(time.Hour)
					}
				}
				// Autopilot decides what system work exists (backlog
				// searches, the daily discovery pass) according to its mode.
				if _, err := pilot.Run(loopCtx, now); err != nil && loopCtx.Err() == nil {
					log.Printf("autopilot: %v", err)
				}
				if _, err := sched.RunOnce(loopCtx, resources.Current().Conditions, now, handlers); err != nil && loopCtx.Err() == nil {
					log.Printf("scheduler: %v", err)
				}
				var workers sync.WaitGroup
				pauses, pauseErr := sched.Pauses(loopCtx)
				_, paused := pauses["global"]
				conditions := resources.Current().Conditions
				if cfg.CatalogRefresh && !now.Before(nextCatalog) && pauseErr == nil && !paused && !conditions.Playback && conditions.Pressure == scheduler.PressureNormal {
					nextCatalog = now.Add(2 * time.Minute)
					if settings, err := ap.Settings(loopCtx); err == nil && settings.Mode.Acts() {
						providers := acquire.CatalogProviders{Movies: srv.MovieMetadata, Series: srv.SeriesMetadata}
						if cfg.FixtureAcquisition && routes != nil {
							providers.FixtureEmptyRoot = routes.Healthy
						}
						refreshCtx, cancel := context.WithTimeout(loopCtx, 30*time.Second)
						_, err := store.RefreshCatalogOnce(refreshCtx, providers, now)
						cancel()
						if err != nil && loopCtx.Err() == nil {
							log.Printf("catalog refresh: %s", vault.Redact(err.Error()))
						}
					}
				}
				for _, flow := range flows {
					workers.Go(func() {
						if cfg.rejectVerify != nil {
							flow.SetRejectVerify(cfg.rejectVerify.Load())
						}
						if err := flow.ReconcileAvailability(loopCtx, now); err != nil && loopCtx.Err() == nil {
							log.Printf("availability: %s", vault.Redact(err.Error()))
						}
						allow := pauseErr == nil && !paused && conditions.Pressure == scheduler.PressureNormal && !conditions.Playback && flow.StorageHealthy()
						if _, err := flow.Step(loopCtx, allow); err != nil && loopCtx.Err() == nil {
							log.Printf("acquisition: %s", vault.Redact(err.Error()))
						}
						if err := flow.StepTV(loopCtx, allow); err != nil && loopCtx.Err() == nil {
							log.Printf("television: %s", vault.Redact(err.Error()))
						}
						if err := flow.ObserveTVEvidence(loopCtx, now); err != nil && loopCtx.Err() == nil {
							log.Printf("television evidence: %s", vault.Redact(err.Error()))
						}
					})
				}
				workers.Wait()
				select {
				case <-loopCtx.Done():
					return
				case <-tick.C:
				}
			}
		}()
	}
	var result error
	select {
	case <-ctx.Done():
	case result = <-errs:
	}
	stop()
	<-loopDone
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(shutdown); err != nil {
		result = errors.Join(result, err)
	}
	if errors.Is(result, http.ErrServerClosed) {
		result = nil
	}
	return result
}

// loopbackURL returns the plain-HTTP loopback address of this listener, or ""
// when it is not a TCP listener. Wildcard binds are reached through 127.0.0.1.
func loopbackURL(addr net.Addr, path string) string {
	tcp, ok := addr.(*net.TCPAddr)
	if !ok {
		return ""
	}
	host := "127.0.0.1"
	if tcp.IP != nil && tcp.IP.IsLoopback() {
		host = tcp.IP.String()
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(tcp.Port)) + path
}
