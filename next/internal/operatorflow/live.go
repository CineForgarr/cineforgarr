package operatorflow

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/indexers"
	"github.com/cineforgarr/cineforgarr/next/internal/infinidysk"
	"github.com/cineforgarr/cineforgarr/next/internal/movies"
	"github.com/cineforgarr/cineforgarr/next/internal/silo"
	"github.com/cineforgarr/cineforgarr/next/internal/television"
	"github.com/cineforgarr/cineforgarr/next/internal/virtualimport"
)

// LiveConfig binds the shared pipeline to real providers. Every path comes
// from the owner's configuration file; none is accepted from the API.
type LiveConfig struct {
	// Root is the catalog root key new titles use (e.g. "alpha-virtual").
	Root string
	// AdditionalRoot keeps the legacy primary journal path unchanged.
	AdditionalRoot bool
	BackendOrigin  string
	// LibraryDir is the owner-private directory that receives library links.
	LibraryDir string
	// StorageRemote is the directory prefix InfiniDysk reports in history
	// "storage" fields; StorageLocal is the same directory as this process
	// sees it. SourceRoots must contain StorageLocal and the mounted content
	// directory its links point into.
	StorageRemote, StorageLocal string
	SourceRoots                 []string
	// MountProbe is a directory that exists only while the virtual mount is
	// present (usually the mounted content root).
	MountProbe string
	SAB        *infinidysk.Client
	Silo       silo.Client
	Policy     acquire.Policy
	// MaxNZBBytes bounds each NZB download (default 16 MiB).
	MaxNZBBytes int64
	// ReadSample bounds accessibility reads (default 64 KiB per sample).
	ReadSample   int64
	ProbeQuality bool
	// MoviesDir and TVDir are the top-level directories under LibraryDir that
	// typed media-server libraries scan (default "movies" and "tv").
	MoviesDir, TVDir string
}

var errNotFetchable = errors.New("release has no credential-free indexer identifier")

type liveProvider struct {
	db      *sql.DB
	store   *acquire.Store
	index   indexers.Fixtures
	sab     *infinidysk.Client
	remote  string
	local   string
	probe   *os.Root
	maxNZB  int64
	book    *resultBook
	library string
	movies  string
	tv      string
	mu      sync.Mutex
	nzbs    map[string]cachedNZB
}

// OpenLive opens the shared pipeline with live adapters. It performs no
// network I/O; the first provider request happens when work is scheduled.
func OpenLive(ctx context.Context, data string, store *acquire.Store, index indexers.Fixtures, cfg LiveConfig) (*Flow, error) {
	if cfg.SAB == nil || cfg.Silo == nil || index.Egress == nil {
		return nil, errors.New("live acquisition needs InfiniDysk, Silo and an egress-bound indexer registry")
	}
	if !acquire.ValidMigrationRoot(cfg.Root) || cfg.Root == RootKey {
		return nil, errors.New("live acquisition needs a distinct catalog root key")
	}
	for _, p := range append([]string{cfg.LibraryDir, cfg.StorageLocal, cfg.MountProbe, cfg.StorageRemote}, cfg.SourceRoots...) {
		if !filepath.IsAbs(p) || filepath.Clean(p) != p {
			return nil, fmt.Errorf("live path %q must be absolute and clean", p)
		}
	}
	if !path.IsAbs(cfg.StorageRemote) {
		return nil, errors.New("storage_remote must be an absolute path")
	}
	covered := false
	for _, r := range cfg.SourceRoots {
		covered = covered || r == cfg.StorageLocal || strings.HasPrefix(cfg.StorageLocal, r+string(filepath.Separator))
	}
	if !covered {
		return nil, errors.New("source roots must include the local storage directory")
	}
	for _, r := range cfg.SourceRoots {
		if r == cfg.LibraryDir || strings.HasPrefix(cfg.LibraryDir, r+string(filepath.Separator)) || strings.HasPrefix(r, cfg.LibraryDir+string(filepath.Separator)) {
			return nil, errors.New("the library directory must not overlap a source root")
		}
	}
	if info, err := os.Lstat(cfg.LibraryDir); err != nil || !info.IsDir() || info.Mode().Perm()&0o022 != 0 {
		return nil, errors.New("the library directory must exist and not be group or world writable")
	}
	if cfg.MaxNZBBytes <= 0 {
		cfg.MaxNZBBytes = 16 << 20
	}
	if cfg.ReadSample <= 0 {
		cfg.ReadSample = 64 << 10
	}
	if cfg.MoviesDir == "" {
		cfg.MoviesDir = "movies"
	}
	if cfg.TVDir == "" {
		cfg.TVDir = "tv"
	}
	if cfg.MoviesDir == cfg.TVDir {
		return nil, errors.New("movie and television directories must differ")
	}
	base := filepath.Join(data, "acquisition-live")
	if cfg.AdditionalRoot {
		if !ValidRouteKey(cfg.Root) {
			return nil, errors.New("invalid additional live root key")
		}
		base += "-" + cfg.Root
	}
	if err := privateDirectory(base); err != nil {
		return nil, err
	}
	probe, err := os.OpenRoot(cfg.MountProbe)
	if err != nil {
		return nil, fmt.Errorf("virtual mount probe unavailable: %w", err)
	}
	db, err := openLiveDB(ctx, filepath.Join(base, "live.sqlite"))
	if err != nil {
		probe.Close()
		return nil, err
	}
	if err := bindLiveRoot(ctx, db, cfg); err != nil {
		db.Close()
		probe.Close()
		return nil, err
	}
	book := newResultBook()
	book.requireFetch = true
	provider := &liveProvider{db: db, store: store, index: index, sab: cfg.SAB, remote: cfg.StorageRemote,
		local: cfg.StorageLocal, probe: probe, maxNZB: cfg.MaxNZBBytes, book: book, library: cfg.LibraryDir, movies: cfg.MoviesDir, tv: cfg.TVDir, nzbs: map[string]cachedNZB{}}
	f := &Flow{store: store, indexers: index, src: provider, refs: provider, book: book, root: cfg.Root}
	backend, err := infinidysk.NewBackend(cfg.SAB, provider, provider)
	if err != nil {
		f.Close()
		return nil, err
	}
	if err := f.assemble(ctx, backend, filepath.Join(base, "publications.sqlite"), cfg.LibraryDir, cfg.SourceRoots, cfg.Silo, cfg.ReadSample, cfg.Policy); err != nil {
		f.Close()
		return nil, err
	}
	if cfg.ProbeQuality {
		f.SetQualityProbe(f.importer.ProbeResolution)
	}
	// Capability documents change rarely; re-reading them for every notify
	// and observation exceeds the media server's request rate on packs.
	f.library.CapabilityTTL = 30 * time.Second
	for _, dir := range []string{cfg.MoviesDir, cfg.TVDir} {
		if err := f.importer.AdoptEmptyDirectory(ctx, dir); err != nil {
			f.Close()
			return nil, fmt.Errorf("library directory %q: %w", dir, err)
		}
	}
	// Imports recorded before advertised quality was captured get it from the
	// exact selected release title. Best effort: a failure only leaves "—".
	_, _ = store.BackfillMovieAdvertisedQuality(ctx, func(ref string) (string, bool) { return provider.releaseTitle(ctx, ref) })
	return f, nil
}

func openLiveDB(ctx context.Context, p string) (*sql.DB, error) {
	dsn := url.URL{Scheme: "file", Path: p, RawQuery: "_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.ExecContext(ctx, `
CREATE TABLE IF NOT EXISTS release_refs (
	ref TEXT PRIMARY KEY, indexer TEXT NOT NULL, fetch_id TEXT NOT NULL, kind TEXT NOT NULL,
	subject INTEGER NOT NULL, episode INTEGER NOT NULL, title TEXT NOT NULL, size INTEGER NOT NULL, created_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS assets (
	asset_id TEXT PRIMARY KEY, receipt TEXT NOT NULL, kind TEXT NOT NULL, subject INTEGER NOT NULL,
	season INTEGER NOT NULL, first_episode INTEGER NOT NULL, last_episode INTEGER NOT NULL,
	rel_path TEXT NOT NULL, size INTEGER NOT NULL, created_at INTEGER NOT NULL, UNIQUE(receipt, rel_path));
CREATE TABLE IF NOT EXISTS root_binding (singleton INTEGER PRIMARY KEY CHECK(singleton=1), fingerprint TEXT NOT NULL);`)
	if err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func bindLiveRoot(ctx context.Context, db *sql.DB, cfg LiveConfig) error {
	paths := append([]string(nil), cfg.SourceRoots...)
	sort.Strings(paths)
	data, err := json.Marshal([]any{cfg.Root, cfg.BackendOrigin, cfg.LibraryDir, cfg.MoviesDir, cfg.TVDir, cfg.StorageLocal, cfg.StorageRemote, cfg.MountProbe, paths})
	if err != nil {
		return err
	}
	h := sha256.Sum256(data)
	fingerprint := hex.EncodeToString(h[:])
	if _, err := db.ExecContext(ctx, "INSERT OR IGNORE INTO root_binding(singleton,fingerprint) VALUES(1,?)", fingerprint); err != nil {
		return err
	}
	var stored string
	if err := db.QueryRowContext(ctx, "SELECT fingerprint FROM root_binding WHERE singleton=1").Scan(&stored); err != nil {
		return err
	}
	if fingerprint != stored {
		return errors.New("virtual root differs from the journal binding; no automatic migration is allowed")
	}
	return nil
}
func (p *liveProvider) Close() error {
	return errors.Join(p.db.Close(), p.probe.Close())
}

// Healthy requires the mount probe directory to still be the directory that
// was opened at startup and the storage directory to be reachable.
func (p *liveProvider) Healthy() bool {
	if !heldRootHealthy(p.probe) {
		return false
	}
	info, err := os.Stat(p.local)
	return err == nil && info.IsDir()
}

// Ref persists (indexer, release identifier) for a result the selector just
// ranked. The reference is a hash: it carries no URL or credential.
func (p *liveProvider) Ref(ctx context.Context, kind string, subject int64, episode int, id string) (string, error) {
	row, ok := p.book.lookup(id)
	if !ok {
		return "", errors.New("ranked release is no longer in the recent search results")
	}
	if row.Result.FetchID == "" {
		return "", errNotFetchable
	}
	ref := liveRef(kind, subject, episode, row.Indexer, row.Result.FetchID)
	_, err := p.db.ExecContext(ctx, `INSERT OR IGNORE INTO release_refs(ref,indexer,fetch_id,kind,subject,episode,title,size,created_at)
		VALUES(?,?,?,?,?,?,?,?,?)`, ref, row.Indexer, row.Result.FetchID, kind, subject, episode, row.Result.Title, row.Result.SizeBytes, time.Now().UnixMilli())
	return ref, err
}

// Peek computes the reference Ref would record, without writing it, so a
// preview can mark releases that are cooling down.
func (p *liveProvider) Peek(kind string, subject int64, episode int, id string) (string, bool) {
	row, ok := p.book.lookup(id)
	if !ok || row.Result.FetchID == "" {
		return "", false
	}
	return liveRef(kind, subject, episode, row.Indexer, row.Result.FetchID), true
}

func liveRef(kind string, subject int64, episode int, indexer, fetchID string) string {
	h := sha256.Sum256([]byte(fmt.Sprintf("%s|%d|%d|%s|%s", kind, subject, episode, indexer, fetchID)))
	return "rel-" + hex.EncodeToString(h[:20])
}

type releaseRow struct {
	indexer, fetchID, kind string
	subject                int64
	episode                int
}

func (p *liveProvider) release(ctx context.Context, ref string) (releaseRow, error) {
	var r releaseRow
	err := p.db.QueryRowContext(ctx, "SELECT indexer,fetch_id,kind,subject,episode FROM release_refs WHERE ref=?", ref).
		Scan(&r.indexer, &r.fetchID, &r.kind, &r.subject, &r.episode)
	return r, err
}

// releaseTitle returns the listed title of a recorded movie release reference.
func (p *liveProvider) releaseTitle(ctx context.Context, ref string) (string, bool) {
	var title string
	err := p.db.QueryRowContext(ctx, "SELECT title FROM release_refs WHERE ref=? AND kind='m'", ref).Scan(&title)
	return title, err == nil && title != ""
}

// ResolveNZB downloads the NZB through the indexer that listed it, charged to
// that indexer's ledger. Errors never include URLs or credentials.
func (p *liveProvider) ResolveNZB(ctx context.Context, ref string) ([]byte, error) {
	r, err := p.release(ctx, ref)
	if err != nil {
		return nil, errors.New("unknown release reference")
	}
	p.mu.Lock()
	cached, ok := p.nzbs[ref]
	p.mu.Unlock()
	if ok && time.Since(cached.at) < 10*time.Minute {
		return cached.body, nil
	}
	return p.index.FetchNZB(ctx, r.indexer, r.fetchID, p.maxNZB)
}

// Prefetch downloads a release's NZB before a submission is reserved, so an
// indexer failure is retried as ordinary pending work instead of becoming an
// uncertain write. At most a few documents are held, for ten minutes.
func (p *liveProvider) Prefetch(ctx context.Context, ref string) error {
	r, err := p.release(ctx, ref)
	if err != nil {
		return errors.New("unknown release reference")
	}
	body, err := p.index.FetchNZB(ctx, r.indexer, r.fetchID, p.maxNZB)
	if err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for k, v := range p.nzbs {
		if time.Since(v.at) >= 10*time.Minute || len(p.nzbs) >= 8 {
			delete(p.nzbs, k)
		}
	}
	p.nzbs[ref] = cachedNZB{body: body, at: time.Now()}
	return nil
}

type cachedNZB struct {
	body []byte
	at   time.Time
}

// localStorage maps an InfiniDysk storage directory into this process's view
// and refuses anything outside the configured prefix.
func (p *liveProvider) localStorage(remote string) (string, error) {
	if !path.IsAbs(remote) || path.Clean(remote) != remote {
		return "", virtualimport.ErrUnsafePath
	}
	rel, ok := strings.CutPrefix(remote, p.remote+"/")
	if !ok || rel == "" {
		return "", virtualimport.ErrUnsafePath
	}
	return filepath.Join(p.local, filepath.FromSlash(rel)), nil
}

var videoExt = map[string]bool{".mkv": true, ".mp4": true, ".m4v": true, ".mov": true, ".avi": true, ".ts": true, ".webm": true}

type storedFile struct {
	rel  string
	size int64
}

// listVideos walks a completed job directory (depth ≤ 3, ≤ 2000 entries) and
// returns its video files, ignoring samples and extras. complete=false means
// the listing could not be trusted in full.
func (p *liveProvider) listVideos(dir string) (files []storedFile, complete bool, err error) {
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return nil, false, virtualimport.ErrAssetUnavailable
	}
	complete = true
	seen := 0
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			complete = false
			return fs.SkipDir
		}
		seen++
		if seen > 2000 {
			complete = false
			return fs.SkipAll
		}
		rel, _ := filepath.Rel(dir, p)
		if d.IsDir() {
			if strings.Count(rel, string(filepath.Separator)) >= 3 {
				complete = false
				return fs.SkipDir
			}
			return nil
		}
		if !videoExt[strings.ToLower(filepath.Ext(p))] {
			return nil
		}
		lower := strings.ToLower(rel)
		for _, skip := range []string{"sample", "trailer", "featurette", "extras"} {
			if strings.Contains(lower, skip) {
				return nil
			}
		}
		st, err := os.Stat(p) // follows InfiniDysk's links into the mount
		if err != nil || !st.Mode().IsRegular() || st.Size() <= 0 {
			complete = false
			return nil
		}
		files = append(files, storedFile{rel: filepath.ToSlash(rel), size: st.Size()})
		return nil
	})
	sort.Slice(files, func(i, j int) bool { return files[i].rel < files[j].rel })
	return files, complete, err
}

// assetID is the storage file ID of one file of an InfiniDysk job; the
// derivation lives in the adapter so an independent verifier can recompute it.
func assetID(receipt, rel string) string { return infinidysk.AssetID(receipt, rel) }

func (p *liveProvider) remember(ctx context.Context, id, receipt, kind string, subject int64, season, first, last int, f storedFile) error {
	res, err := p.db.ExecContext(ctx, `INSERT OR IGNORE INTO assets(asset_id,receipt,kind,subject,season,first_episode,last_episode,rel_path,size,created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?)`, id, receipt, kind, subject, season, first, last, f.rel, f.size, time.Now().UnixMilli())
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 1 {
		return nil
	}
	var gotKind, gotRel string
	var gotSubject int64
	if err := p.db.QueryRowContext(ctx, "SELECT kind,subject,rel_path FROM assets WHERE asset_id=?", id).Scan(&gotKind, &gotSubject, &gotRel); err != nil {
		return err
	}
	if gotKind != kind || gotSubject != subject || gotRel != f.rel {
		return virtualimport.ErrIdentity
	}
	return nil
}

// completed reads exact receipt history and returns the mapped local job
// directory, or ready=false while the job is not yet in history.
func (p *liveProvider) completed(ctx context.Context, receipt string) (string, bool, error) {
	slot, found, err := p.sab.HistoryByID(ctx, receipt)
	if err != nil || !found {
		return "", false, err
	}
	if slot.Status == "Failed" {
		if slot.FailMessage == infinidysk.FolderGone {
			// The release did not fail; the storage view changed.
			return "", false, &infinidysk.Fault{Kind: infinidysk.Outage}
		}
		return "", false, &infinidysk.Fault{Kind: infinidysk.Rejected}
	}
	dir, err := p.localStorage(slot.Storage)
	return dir, err == nil, err
}

// ReadProgress reports Ready only after the exact receipt completed in
// history and exactly one main video file is materialized and readable.
func (p *liveProvider) ReadProgress(ctx context.Context, receipt infinidysk.Receipt) (acquire.Progress, error) {
	ref, err := p.store.ReceiptRelease(ctx, receipt.ID)
	if err != nil {
		return acquire.Progress{}, &infinidysk.Fault{Kind: infinidysk.Contract}
	}
	rel, err := p.release(ctx, ref)
	if err != nil || rel.kind != "m" {
		return acquire.Progress{}, &infinidysk.Fault{Kind: infinidysk.Contract}
	}
	dir, ready, err := p.completed(ctx, receipt.ID)
	if err != nil || !ready {
		return acquire.Progress{}, err
	}
	files, complete, err := p.listVideos(dir)
	if err != nil || !complete {
		return acquire.Progress{}, &infinidysk.Fault{Kind: infinidysk.Outage}
	}
	if len(files) == 0 {
		// A receipt can arrive before the mount presents its files.
		// Poll within the acquisition budget, without resending the job.
		return acquire.Progress{}, nil
	}
	main, ok := mainFile(files)
	if !ok {
		return acquire.Progress{}, &infinidysk.Fault{Kind: infinidysk.Contract}
	}
	id := assetID(receipt.ID, main.rel)
	if err := p.remember(ctx, id, receipt.ID, "m", rel.subject, 0, 0, 0, main); err != nil {
		return acquire.Progress{}, &infinidysk.Fault{Kind: infinidysk.Contract}
	}
	return acquire.Progress{Ready: true, Asset: id + "@1"}, nil
}

// mainFile chooses the single feature file: the largest video, provided no
// other video is at least 40% of its size (an ambiguous multi-file movie
// requires review rather than a guess).
func mainFile(files []storedFile) (storedFile, bool) {
	if len(files) == 0 {
		return storedFile{}, false
	}
	best := files[0]
	for _, f := range files[1:] {
		if f.size > best.size {
			best = f
		}
	}
	for _, f := range files {
		if f.rel != best.rel && f.size*10 >= best.size*4 {
			return storedFile{}, false
		}
	}
	return best, true
}

var episodeName = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])s(\d{1,3})[ ._-]?e(\d{1,4})(?:(?:[ ._-]?e|-e?)(\d{1,4}))?(?:[^0-9]|$)`)

// parseEpisode reads SxxEyy or SxxEyy-Ezz from a file name.
func parseEpisode(name string) (season, first, last int, ok bool) {
	m := episodeName.FindStringSubmatch(filepath.Base(name))
	if m == nil {
		return 0, 0, 0, false
	}
	season, _ = strconv.Atoi(m[1])
	first, _ = strconv.Atoi(m[2])
	last = first
	if m[3] != "" {
		last, _ = strconv.Atoi(m[3])
	}
	if first < 1 || last < first || last-first > 10 {
		return 0, 0, 0, false
	}
	return season, first, last, true
}

// fileEpisodes maps one completed video file to its episodes. The file name
// is authoritative. Only when it carries no episode token (backends rename
// deobfuscated content to the job name) and the receipt holds exactly one
// video does the exact selected release title supply the mapping, and only
// for a single-episode title: a pack is never mapped from its title.
func fileEpisodes(file, releaseTitle string, videos int) (season, first, last int, ok bool) {
	if season, first, last, ok = parseEpisode(file); ok {
		return
	}
	if videos != 1 || releaseTitle == "" {
		return 0, 0, 0, false
	}
	season, first, last, ok = parseEpisode(releaseTitle)
	if !ok || first != last {
		return 0, 0, 0, false
	}
	return season, first, last, true
}

// TVManifest lists the exact files of a completed TV receipt. A file whose
// name does not parse, or names an episode outside the stored season, makes
// the listing incomplete so no broad fallback can be released.
func (p *liveProvider) TVManifest(ctx context.Context, sub acquire.TVSubmission, work acquire.OperatorTVWork) (television.Manifest, error) {
	out := television.Manifest{MountAvailable: p.Healthy()}
	if !out.MountAvailable {
		return out, nil
	}
	rel, err := p.release(ctx, sub.Release)
	if err != nil || rel.kind != "t" || rel.subject != work.Series || sub.Release != work.Ref {
		return television.Manifest{}, virtualimport.ErrIdentity
	}
	dir, ready, err := p.completed(ctx, sub.Receipt)
	if err != nil {
		return television.Manifest{}, err
	}
	if !ready {
		return out, nil
	}
	files, complete, err := p.listVideos(dir)
	if err != nil {
		return out, nil
	}
	detail, err := p.store.SeriesDetail(ctx, work.Series, time.Now())
	if err != nil {
		return television.Manifest{}, err
	}
	byNumber := map[[2]int]int64{}
	for _, ep := range detail.Episodes {
		byNumber[[2]int{ep.Season, ep.Episode}] = ep.ID
	}
	out.Complete = complete
	var title string
	_ = p.db.QueryRowContext(ctx, "SELECT title FROM release_refs WHERE ref=? AND kind='t'", sub.Release).Scan(&title)
	for _, f := range files {
		season, first, last, ok := fileEpisodes(f.rel, title, len(files))
		if !ok || season != work.Season {
			out.Complete = false
			continue
		}
		evidence := television.FileEvidence{SeriesID: work.Series, Exact: true}
		for n := first; n <= last; n++ {
			id, known := byNumber[[2]int{season, n}]
			if !known {
				evidence.EpisodeIDs = nil
				break
			}
			evidence.EpisodeIDs = append(evidence.EpisodeIDs, id)
		}
		if len(evidence.EpisodeIDs) == 0 {
			out.Complete = false
			continue
		}
		id := assetID(sub.Receipt, f.rel)
		if err := p.remember(ctx, id, sub.Receipt, "t", work.Series, season, first, last, f); err != nil {
			return television.Manifest{}, err
		}
		evidence.StorageID, evidence.AssetRef = id, id+"@1"
		out.Files = append(out.Files, evidence)
	}
	return out, nil
}

type assetRow struct {
	receipt, kind, rel  string
	subject, size       int64
	season, first, last int
}

func (p *liveProvider) asset(ctx context.Context, id string) (assetRow, error) {
	var a assetRow
	err := p.db.QueryRowContext(ctx, "SELECT receipt,kind,subject,season,first_episode,last_episode,rel_path,size FROM assets WHERE asset_id=?", id).
		Scan(&a.receipt, &a.kind, &a.subject, &a.season, &a.first, &a.last, &a.rel, &a.size)
	return a, err
}

func safeName(s string) string {
	s = strings.Map(func(r rune) rune {
		if strings.ContainsRune(`<>:"/\|?*`, r) || unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	s = strings.Trim(strings.Join(strings.Fields(s), " "), ". ")
	if len(s) > 120 {
		s = strings.TrimRight(s[:120], ". ")
	}
	return s
}

// Resolve maps a remembered asset to its current local source path and the
// canonical library name planned from the catalog.
func (p *liveProvider) Resolve(ctx context.Context, id string) (virtualimport.Source, error) {
	a, err := p.asset(ctx, id)
	if err != nil {
		return virtualimport.Source{}, virtualimport.ErrIdentity
	}
	slot, found, err := p.sab.HistoryByID(ctx, a.receipt)
	if err != nil {
		return virtualimport.Source{}, virtualimport.ErrMountUnavailable
	}
	if !found || slot.Status != "Completed" {
		return virtualimport.Source{}, virtualimport.ErrAssetUnavailable
	}
	dir, err := p.localStorage(slot.Storage)
	if err != nil {
		return virtualimport.Source{}, err
	}
	var name virtualimport.PublicationName
	switch a.kind {
	case "m":
		rec, err := p.store.Movie(ctx, a.subject)
		if err != nil {
			return virtualimport.Source{}, err
		}
		name.Folder, name.Stem, err = rec.Metadata.LibraryName(movies.TitleYearTMDB, "")
		if err != nil {
			return virtualimport.Source{}, virtualimport.ErrIdentity
		}
		name.Folder = p.movies + "/" + name.Folder
	case "t":
		detail, err := p.store.SeriesDetail(ctx, a.subject, time.Now())
		if err != nil {
			return virtualimport.Source{}, err
		}
		title := safeName(detail.Title)
		if title == "" {
			return virtualimport.Source{}, virtualimport.ErrIdentity
		}
		name.Folder = fmt.Sprintf("%s/%s [tmdb-%d]/Season %02d", p.tv, title, a.subject, a.season)
		name.Stem = fmt.Sprintf("%s - S%02dE%02d", title, a.season, a.first)
		if a.last != a.first {
			name.Stem += fmt.Sprintf("-E%02d", a.last)
		}
	default:
		return virtualimport.Source{}, virtualimport.ErrIdentity
	}
	return virtualimport.Source{AssetID: id, Generation: 1, StorageFileID: id, MountID: "infinidysk",
		Path: filepath.Join(dir, filepath.FromSlash(a.rel)), Name: &name}, nil
}

// VerifyStorageFile confirms a replacement candidate is materialized with
// its recorded size and readable at its start and middle. It does not claim
// whole-file integrity; InfiniDysk owns segment repair.
func (p *liveProvider) VerifyStorageFile(ctx context.Context, _ string, id string) (virtualimport.VerifyResult, error) {
	src, err := p.Resolve(ctx, id)
	if err != nil {
		return virtualimport.VerifyResult{}, err
	}
	a, err := p.asset(ctx, id)
	if err != nil {
		return virtualimport.VerifyResult{}, err
	}
	f, err := os.Open(src.Path)
	if err != nil {
		return virtualimport.VerifyResult{}, virtualimport.ErrMountUnavailable
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return virtualimport.VerifyResult{}, virtualimport.ErrMountUnavailable
	}
	if info.Size() != a.size || a.size <= 0 {
		return virtualimport.VerifyResult{Detail: "asset size differs from the recorded size"}, nil
	}
	buf := make([]byte, min(int64(64<<10), info.Size()))
	var sampled int64
	for _, off := range []int64{0, info.Size() / 2} {
		if err := ctx.Err(); err != nil {
			return virtualimport.VerifyResult{}, err
		}
		expected := int(min(int64(len(buf)), info.Size()-off))
		n, err := f.ReadAt(buf[:expected], off)
		if err != nil || n != expected || !p.Healthy() {
			return virtualimport.VerifyResult{}, virtualimport.ErrMountUnavailable
		}
		sampled += int64(n)
	}
	return virtualimport.VerifyResult{Verified: sampled > 0, SampledBytes: sampled, Detail: "size and bounded reads confirmed"}, nil
}
