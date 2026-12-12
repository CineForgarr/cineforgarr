package operatorflow

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/indexers"
	"github.com/cineforgarr/cineforgarr/next/internal/infinidysk"
	"github.com/cineforgarr/cineforgarr/next/internal/movies"
	"github.com/cineforgarr/cineforgarr/next/internal/newznab"
	"github.com/cineforgarr/cineforgarr/next/internal/scheduler"
	"github.com/cineforgarr/cineforgarr/next/internal/search"
	"github.com/cineforgarr/cineforgarr/next/internal/silo"
	"github.com/cineforgarr/cineforgarr/next/internal/simulation"
	"github.com/cineforgarr/cineforgarr/next/internal/television"
	"github.com/cineforgarr/cineforgarr/next/internal/virtualimport"
)

// sourceProvider supplies virtual library evidence independently of the
// transport that submits acquisitions and reconciles receipts.
type sourceProvider interface {
	virtualimport.Resolver
	virtualimport.StorageVerifier
	TVManifest(context.Context, acquire.TVSubmission, acquire.OperatorTVWork) (television.Manifest, error)
	Healthy() bool
	Close() error
}

// releaseRefs turns a ranked search result into an opaque persisted release
// reference. References never contain URLs or credentials.
type releaseRefs interface {
	Ref(ctx context.Context, kind string, subject int64, episode int, resultID string) (string, error)
	// Peek returns the reference Ref would assign without recording it, or
	// false when the result cannot be referenced.
	Peek(kind string, subject int64, episode int, resultID string) (string, bool)
}

type Flow struct {
	store     *acquire.Store
	indexers  indexers.Fixtures
	service   *acquire.Service
	src       sourceProvider
	fixture   *fixtureProvider // nil in live mode
	refs      releaseRefs
	book      *resultBook
	root      string
	scoped    bool // set before serving by Routes
	importer  *virtualimport.Manager
	library   *virtualimport.Coordinator
	stageHook func(string)
	tvMu      sync.Mutex // serializes TV worker steps with confirmed operator resume
	// evidenceDue throttles post-import TV evidence checks per file and kind.
	policy      acquire.Policy
	quality     acquire.QualityProbe
	evidenceMu  sync.Mutex
	evidenceDue map[string]time.Time
	// evidenceCursor is where the next TV evidence pass resumes.
	evidenceCursor string
}

func (f *Flow) SetStageHook(fn func(string)) {
	f.stageHook = fn
	if f.fixture != nil {
		f.fixture.stageHook = fn
	}
	if f.service != nil {
		f.service.SetAfterUpgradeSwap(func() { f.hook("after_movie_upgrade_swap") })
	}
}

// PublicationHealth reports publication-journal symptoms read-only.
func (f *Flow) PublicationHealth(ctx context.Context) (virtualimport.PublicationHealth, error) {
	return f.importer.Health(ctx)
}

// Root is the single library root this flow acquires into.
func (f *Flow) Root() string { return f.root }

// Live reports whether the flow talks to real providers.
func (f *Flow) Live() bool { return f.fixture == nil }

func (f *Flow) hook(stage string) {
	if f.stageHook != nil {
		f.stageHook(stage)
	}
}

func privateDirectory(path string) error {
	if err := os.Mkdir(path, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !st.IsDir() || st.Mode().Perm()&0077 != 0 {
		return errors.New("fixture directories must be private, real directories")
	}
	return nil
}

func Open(ctx context.Context, data string, store *acquire.Store, index indexers.Fixtures, lost bool) (*Flow, error) {
	return OpenFixtureRoot(ctx, data, store, index, lost, RootKey)
}

func OpenFixtureRoot(ctx context.Context, data string, store *acquire.Store, index indexers.Fixtures, lost bool, key string) (*Flow, error) {
	base := filepath.Join(data, "acquisition-fixture")
	if !ValidRouteKey(key) {
		return nil, errors.New("invalid fixture root key")
	}
	if key != RootKey {
		base += "-" + key
	}
	source, dest := filepath.Join(base, "materialized"), filepath.Join(base, "library")
	for _, dir := range []string{base, source, dest} {
		if err := privateDirectory(dir); err != nil {
			return nil, err
		}
	}
	for _, name := range []string{"services.sqlite", "publications.sqlite", "publications.sqlite.lock"} {
		if info, err := os.Lstat(filepath.Join(base, name)); (err == nil && !info.Mode().IsRegular()) ||
			(err != nil && !errors.Is(err, os.ErrNotExist)) {
			return nil, errors.New("fixture persistence must use regular files")
		}
	}
	root, err := os.OpenRoot(source)
	if err != nil {
		return nil, err
	}
	provider := &fixtureProvider{root: root, lost: lost}
	f := &Flow{store: store, indexers: index, src: provider, fixture: provider, refs: fixtureRefs{}, book: newResultBook(), root: key}
	if err := f.open(ctx, base, source, dest); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func (f *Flow) open(ctx context.Context, base, source, dest string) (err error) {
	f.fixture.backend, err = simulation.Open(ctx, filepath.Join(base, "services.sqlite"), nil)
	if err != nil {
		return err
	}
	sab, err := infinidysk.New("http://127.0.0.1:1/fixture-sab", "synthetic-only", infinidysk.Options{
		Client: &http.Client{Transport: sabWire{f.fixture}}, MaxNZBBytes: 512})
	if err != nil {
		return err
	}
	backend, err := infinidysk.NewBackend(sab, f.fixture, f.fixture)
	if err != nil {
		return err
	}
	return f.assemble(ctx, backend, filepath.Join(base, "publications.sqlite"), dest, []string{source},
		fixtureSilo{backend: f.fixture.backend, stageHook: func(s string) { f.hook(s) }}, 0,
		acquire.Policy{DailyLimit: fixtureDailyLimit(), MaxChecks: 8, Delay: time.Second, CallTimeout: 6 * time.Second})
}

// assemble wires the shared acquisition, publication and indexing pipeline
// around separate receipt and virtual source contracts. Each constructor
// owns any provider-specific transport wiring.
func (f *Flow) assemble(ctx context.Context, backend acquire.Backend, publications, dest string, sources []string, server silo.Client, readSample int64, policy acquire.Policy) (err error) {
	f.importer, err = virtualimport.Open(ctx, publications, dest, sources, f.src)
	if err != nil {
		return err
	}
	f.library, err = virtualimport.NewCoordinator(f.importer, server)
	if err != nil {
		return err
	}
	f.library.Verifier = f.src
	f.library.ReadSample = readSample
	f.policy = policy
	f.service, err = acquire.NewServiceWithSearcher(f.store, backend, f.library, movieSelector{f}, policy)
	if err == nil {
		f.service.SetQualityProbe(f.quality)
	}
	return err
}

func (f *Flow) SetQualityProbe(probe acquire.QualityProbe) {
	f.quality = probe
	f.service.SetQualityProbe(probe)
}

func (f *Flow) SupportsUpgrades() bool { return f.quality != nil }

func (f *Flow) Close() {
	if f.importer != nil {
		_ = f.importer.Close()
	}
	if f.src != nil {
		_ = f.src.Close()
	}
}

func (f *Flow) Step(ctx context.Context, allowNew bool) (bool, error) {
	if f.scoped {
		return f.service.StepInRoot(ctx, allowNew, f.root)
	}
	return f.service.StepWithAdmission(ctx, allowNew)
}

func (f *Flow) scope() string {
	if f.scoped {
		return f.root
	}
	return ""
}

func (f *Flow) SetRejectVerify(reject bool) {
	if f.fixture != nil {
		f.fixture.rejectVerify.Store(reject)
	}
}

// knownMovie keeps the fixture runtime confined to its synthetic catalog.
// Live mode trusts the durable catalog record, which was resolved through the
// metadata provider when the title was added, and avoids a provider request
// on every search.
func (f *Flow) knownMovie(ctx context.Context, id int64) error {
	if f.fixture == nil {
		return nil
	}
	_, err := (Metadata{}).MovieDetails(ctx, id)
	return err
}

// seriesIdentity returns the title and TVDB ID used for release search from
// the catalog (live) or the fixture metadata.
func (f *Flow) seriesIdentity(ctx context.Context, id int64, title string) (string, int64, error) {
	if f.fixture != nil {
		md, err := (Metadata{}).SeriesDetails(ctx, id)
		return md.Title, md.TVDBID, err
	}
	tvdb, err := f.store.SeriesTVDB(ctx, id)
	return title, tvdb, err
}

func (f *Flow) ReconcileAvailability(ctx context.Context, now time.Time) error {
	policy := acquire.AvailabilityPolicy{Root: f.scope()}
	var probe acquire.AvailabilityProbe = f.library
	if f.scoped && !f.StorageHealthy() {
		probe = unavailableProbe{}
	}
	if _, err := f.store.ReconcileMovieAvailability(ctx, probe, policy, now); err != nil {
		return err
	}
	_, err := f.store.ReconcileTVAvailability(ctx, probe, policy, now)
	return err
}

type unavailableProbe struct{}

func (unavailableProbe) CheckAsset(context.Context, string, string) (acquire.AssetCheck, error) {
	return acquire.AssetMountUnavailable, nil
}

// Compare the currently mounted path to the startup file descriptor before
// starting fixture work. A moved or swapped directory is not a healthy root.
func (f *Flow) StorageHealthy() bool {
	return f.src.Healthy() && (f.importer == nil || f.importer.Ready())
}

// heldRootHealthy compares the currently mounted path with a directory handle
// opened at startup. A moved, swapped or unmounted directory is not healthy.
func heldRootHealthy(root *os.Root) bool {
	held, err := root.Stat(".")
	if err != nil {
		return false
	}
	current, err := os.Lstat(root.Name())
	return err == nil && current.IsDir() && os.SameFile(held, current)
}

type movieSelector struct{ f *Flow }

func (s movieSelector) Select(ctx context.Context, movie string) (string, error) {
	return s.SelectAlternative(ctx, movie, nil)
}

func (s movieSelector) SelectAlternative(ctx context.Context, key string, excluded []string) (string, error) {
	id, _, ok := acquire.ParseMovieKey(key)
	if !ok {
		return "", &acquire.Fault{Class: acquire.Contract}
	}
	record, err := s.f.store.Movie(ctx, id)
	if err != nil {
		return "", err
	}
	if record.RootKey != s.f.root {
		return "", &acquire.Fault{Class: acquire.Contract}
	}
	if err := s.f.knownMovie(ctx, id); err != nil {
		return "", &acquire.Fault{Class: acquire.Contract}
	}
	profile, err := s.f.store.Profile(ctx, record.ProfileKey)
	if err != nil {
		return "", err
	}
	sel := search.Selector{Indexer: searchIndex{s.f.indexers, s.f.book}, References: references{maker: s.f.refs, kind: "m", id: id},
		Identity: search.FromMovieCatalog(s.f.store, time.Now), Preferences: profile.Selection, Limit: 10}
	return sel.SelectAlternative(ctx, key, excluded)
}

type references struct {
	maker   releaseRefs
	kind    string
	id      int64
	episode int
}

func (r references) Store(ctx context.Context, result newznab.Result) (string, error) {
	return r.maker.Ref(ctx, r.kind, r.id, r.episode, result.ID)
}

type fixtureRefs struct{}

func (fixtureRefs) Ref(_ context.Context, kind string, subject int64, episode int, id string) (string, error) {
	return fmt.Sprintf("fixture-%s-%d-%d-%x", kind, subject, episode, sha256.Sum256([]byte(id))), nil
}

func (r fixtureRefs) Peek(kind string, subject int64, episode int, id string) (string, bool) {
	ref, err := r.Ref(context.Background(), kind, subject, episode, id)
	return ref, err == nil
}

// resultBook remembers which indexer produced each recently ranked result so
// the live reference store can persist (indexer, release identifier) when the
// selector commits to one. Entries are process-local and short-lived; a
// selection always searches again first.
type resultBook struct {
	mu   sync.Mutex
	rows map[string]bookEntry
	// requireFetch drops results without a credential-free release identifier
	// before ranking; live acquisition cannot download them safely.
	requireFetch bool
}

// usable filters results the live provider could not fetch.
func (b *resultBook) usable(rows []indexers.Sourced) []indexers.Sourced {
	if b == nil || !b.requireFetch {
		return rows
	}
	out := rows[:0:0]
	for _, row := range rows {
		if row.Result.FetchID != "" {
			out = append(out, row)
		}
	}
	return out
}

type bookEntry struct {
	source indexers.Sourced
	at     time.Time
}

func newResultBook() *resultBook { return &resultBook{rows: map[string]bookEntry{}} }

func (b *resultBook) record(rows []indexers.Sourced) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	for id, row := range b.rows {
		if now.Sub(row.at) > time.Hour || len(b.rows) > 4000 {
			delete(b.rows, id)
		}
	}
	for _, row := range rows {
		b.rows[row.Result.ID] = bookEntry{source: row, at: now}
	}
}

func (b *resultBook) lookup(id string) (indexers.Sourced, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	row, ok := b.rows[id]
	return row.source, ok && time.Since(row.at) <= time.Hour
}

type searchIndex struct {
	indexers.Fixtures
	book *resultBook
}

func (s searchIndex) SearchMovie(ctx context.Context, req newznab.SearchRequest) ([]newznab.Result, error) {
	page, err := s.search(ctx, indexers.Movies, req)
	return page.Results, err
}

func (s searchIndex) SearchTVPage(ctx context.Context, req newznab.SearchRequest) (newznab.Page, error) {
	return s.search(ctx, indexers.Television, req)
}

func (s searchIndex) search(ctx context.Context, kind indexers.MediaKind, req newznab.SearchRequest) (newznab.Page, error) {
	multi, err := s.Fixtures.Search(ctx, kind, req, time.Now())
	if err != nil {
		return newznab.Page{}, err
	}
	multi.Results = s.book.usable(multi.Results)
	s.book.record(multi.Results)
	out := newznab.Page{}
	for _, result := range multi.Results {
		out.Results = append(out.Results, result.Result)
	}
	if len(out.Results) == 0 {
		return out, multi.EmptyFault(time.Now())
	}
	return out, nil
}

func (f *Flow) MovieHandler(ctx context.Context, t scheduler.Task) scheduler.Outcome {
	if !f.StorageHealthy() {
		return scheduler.Outcome{Result: scheduler.Deferred, Until: time.Now().Add(3 * time.Second), Detail: "storage source unavailable"}
	}
	raw, ok := strings.CutPrefix(t.Subject, "movie:")
	id, err := strconv.ParseInt(raw, 10, 64)
	if !ok || err != nil || !movies.ValidTMDBID(id) {
		return scheduler.Outcome{Result: scheduler.PermanentFailure, Detail: "invalid movie subject"}
	}
	if t.Library != f.root {
		return scheduler.Outcome{Result: scheduler.PermanentFailure, Detail: "movie is not in this acquisition library root"}
	}
	if f.scoped {
		r, err := f.store.Movie(ctx, id)
		if err != nil || r.RootKey != f.root {
			return scheduler.Outcome{Result: scheduler.PermanentFailure, Detail: "movie is no longer in this acquisition library root"}
		}
	}
	f.hook("during_scheduler_exec")
	f.hook("before_reservation")
	_, created, err := f.store.RequestMonitoredMovie(ctx, id, time.Now())
	if t.Origin == "backlog" && (!created || errors.Is(err, acquire.ErrMovieNotEligible)) &&
		!errors.Is(err, acquire.ErrStorageIncident) && (err == nil || errors.Is(err, acquire.ErrMovieNotEligible)) {
		if _, recoverErr := f.store.RequestAutomaticMovieRecovery(ctx, id, time.Now()); recoverErr == nil {
			return scheduler.Outcome{Result: scheduler.Succeeded, Detail: "bounded recovery intent recorded"}
		} else if !errors.Is(recoverErr, acquire.ErrRerequestUnconfirmed) && !errors.Is(recoverErr, acquire.ErrMovieNotEligible) &&
			!errors.Is(recoverErr, acquire.ErrMovieJobActive) {
			return scheduler.Outcome{Result: scheduler.Retry, Detail: "could not record recovery intent"}
		}
	}
	if err != nil {
		if errors.Is(err, acquire.ErrStorageIncident) {
			return scheduler.Outcome{Result: scheduler.Deferred, Until: time.Now().Add(time.Minute), Detail: "storage incident open"}
		}
		if errors.Is(err, sql.ErrNoRows) || errors.Is(err, acquire.ErrMovieNotEligible) {
			return scheduler.Outcome{Result: scheduler.PermanentFailure, Detail: "movie no longer eligible"}
		}
		return scheduler.Outcome{Result: scheduler.Retry, Detail: "movie intent could not be recorded"}
	}
	f.hook("after_reservation")
	return scheduler.Outcome{Result: scheduler.Succeeded, Detail: "durable movie intent ready for acquisition worker"}
}
