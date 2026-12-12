// Package operatorflow connects the acquisition engines to the operator.
// Its fixture adapters never use a download URL or access real media.
package operatorflow

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/infinidysk"
	"github.com/cineforgarr/cineforgarr/next/internal/movies"
	"github.com/cineforgarr/cineforgarr/next/internal/silo"
	"github.com/cineforgarr/cineforgarr/next/internal/simulation"
	"github.com/cineforgarr/cineforgarr/next/internal/television"
	"github.com/cineforgarr/cineforgarr/next/internal/virtualimport"
)

const RootKey = "fixture"
const FixtureIndexKey = "synthetic-only"

type Metadata struct{}

func (Metadata) MovieDetails(_ context.Context, id int64) (movies.Metadata, error) {
	switch id {
	case 900001:
		return movies.Metadata{TMDBID: id, Title: "Fixture Forge Movie", ReleaseDate: "2024-02-01"}, nil
	case 900004:
		return movies.Metadata{TMDBID: id, Title: "Fixture Citadel Movie", ReleaseDate: "2024-03-01"}, nil
	case 900006:
		// A dated, not-yet-released title for the calendar.
		return movies.Metadata{TMDBID: id, Title: "Fixture Ember Movie", ReleaseDate: "2026-12-18"}, nil
	case 900007:
		// Catalog-only until added through Add Media.
		return movies.Metadata{TMDBID: id, Title: "Fixture Lantern Movie", ReleaseDate: "2025-05-01"}, nil
	default:
		if md, ok := showcaseMovieMetadata(id); ok {
			return md, nil
		}
		return movies.Metadata{}, sql.ErrNoRows
	}
}

func (Metadata) SeriesDetails(_ context.Context, id int64) (television.Series, error) {
	switch id {
	case 900002, 900003, 900008:
	case 900005:
		// A continuing series airing weekly around December 2026, so the
		// calendar has aired and upcoming episodes from fixed dates.
		out := television.Series{TMDBID: id, TVDBID: id, Title: "Fixture Signal Series", Status: television.Continuing, Seasons: []int{1}}
		first := time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC)
		for n := 1; n <= 6; n++ {
			out.Episodes = append(out.Episodes, television.Episode{ID: id*10 + int64(n), Number: television.Number{Season: 1, Episode: n},
				Title: fmt.Sprintf("Signal %d", n), AirDate: first.AddDate(0, 0, 7*(n-1)).Format(time.DateOnly)})
		}
		return out, nil
	default:
		if s, ok := showcaseSeriesMetadata(id); ok {
			return s, nil
		}
		return television.Series{}, sql.ErrNoRows
	}
	title := "Fixture Forge Series"
	switch id {
	case 900003:
		title = "Fixture Citadel Series"
	case 900008:
		title = "Fixture Harbor Series"
	}
	out := television.Series{TMDBID: id, TVDBID: id, Title: title, Status: television.Ended, Seasons: []int{1}}
	for n := 1; n <= 3; n++ {
		out.Episodes = append(out.Episodes, television.Episode{ID: id*10 + int64(n),
			Number: television.Number{Season: 1, Episode: n}, Title: fmt.Sprintf("Episode %d", n), AirDate: "2024-01-01"})
	}
	return out, nil
}

// fixtureMovies and fixtureSeries are the whole synthetic catalog.
var fixtureMovies = []int64{900001, 900004, 900006, 900007}
var fixtureSeries = []int64{900002, 900003, 900005, 900008}

// FixtureCatalogID reports whether a TMDB ID is taken by the synthetic (or
// enabled showcase) catalog. These IDs are also real TMDB IDs of other
// titles, so a real title with one of them must never reach the fixture
// acquisition flow, which would pair it with a synthetic release.
func FixtureCatalogID(series bool, id int64) bool {
	if series {
		return slices.Contains(fixtureSeries, id) || slices.Contains(showcaseSeriesIDs(), id)
	}
	return slices.Contains(fixtureMovies, id) || slices.Contains(showcaseMovieIDs(), id)
}

// SearchMovies searches the synthetic catalog by title words or TMDB ID.
func (m Metadata) SearchMovies(ctx context.Context, query string, limit int) ([]movies.Metadata, error) {
	var out []movies.Metadata
	for _, id := range append(append([]int64{}, fixtureMovies...), showcaseMovieIDs()...) {
		md, err := m.MovieDetails(ctx, id)
		if err == nil && catalogMatch(query, id, md.Title) && len(out) < limit {
			out = append(out, md)
		}
	}
	return out, nil
}

// SearchSeries searches the synthetic catalog by title words or TMDB ID.
func (m Metadata) SearchSeries(ctx context.Context, query string, limit int) ([]television.Series, error) {
	var out []television.Series
	for _, id := range append(append([]int64{}, fixtureSeries...), showcaseSeriesIDs()...) {
		s, err := m.SeriesDetails(ctx, id)
		if err == nil && catalogMatch(query, id, s.Title) && len(out) < limit {
			s.Episodes = nil
			out = append(out, s)
		}
	}
	return out, nil
}

// catalogMatch matches an exact ID or every query word in the title.
func catalogMatch(query string, id int64, title string) bool {
	words := strings.Fields(strings.ToLower(query))
	if len(words) == 0 {
		return false
	}
	if len(words) == 1 && words[0] == strconv.FormatInt(id, 10) {
		return true
	}
	t := strings.ToLower(title)
	for _, w := range words {
		if !strings.Contains(t, w) {
			return false
		}
	}
	return true
}

// Index is served only by an explicitly enabled loopback operator. The
// enclosure is an unreachable placeholder; no consumer fetches it.
func Index(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	w.Header().Set("Content-Type", "application/xml")
	w.Header().Set("Cache-Control", "no-store")
	if q.Get("apikey") != FixtureIndexKey {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if q.Get("t") == "caps" {
		fmt.Fprint(w, `<caps><searching><movie-search available="yes" supportedParams="tmdbid"/><tv-search available="yes" supportedParams="q,tvdbid,season,ep"/></searching></caps>`)
		return
	}
	var title string
	switch q.Get("t") {
	case "movie":
		id, _ := strconv.ParseInt(q.Get("tmdbid"), 10, 64)
		if release, offered, ok := showcaseMovieRelease(id); ok {
			if offered {
				title = release
			}
		} else if m, err := (Metadata{}).MovieDetails(r.Context(), id); err == nil {
			title = strings.ReplaceAll(m.Title, " ", ".") + ".2024.1080p.WEB-DL.H264"
		}
	case "tvsearch":
		id, _ := strconv.ParseInt(q.Get("tvdbid"), 10, 64)
		maxEpisode, offered := 3, true
		if count, ok, showcase := showcaseSeasonOne(id); showcase {
			maxEpisode, offered = min(count, 9), ok
		}
		if s, err := (Metadata{}).SeriesDetails(r.Context(), id); err == nil && offered && q.Get("season") == "1" {
			scope := "S01"
			if q.Get("ep") != "" {
				n, _ := strconv.Atoi(q.Get("ep"))
				if n < 1 || n > maxEpisode {
					break
				}
				scope += fmt.Sprintf("E%02d", n)
			}
			title = strings.ReplaceAll(s.Title, " ", ".") + "." + scope + ".1080p.WEB-DL.H264"
		}
	}
	fmt.Fprint(w, "<rss><channel>")
	if title != "" {
		fmt.Fprintf(w, `<item><title>%s</title><guid>%x</guid><enclosure url="https://fixture.invalid/no-download" length="1048576"/></item>`, title, sha256.Sum256([]byte(title)))
		if q.Get("t") == "movie" {
			wrong := strings.ReplaceAll(title, "1080p", "720p")
			fmt.Fprintf(w, `<item><title>%s</title><guid>%x</guid><enclosure url="https://fixture.invalid/no-download-low" length="524288"/></item>`, wrong, sha256.Sum256([]byte(wrong)))
			if q.Get("tmdbid") == "900001" {
				alt := strings.ReplaceAll(title, "H264", "PROPER.H264")
				fmt.Fprintf(w, `<item><title>%s</title><guid>%x</guid><enclosure url="https://fixture.invalid/no-download-alt" length="1048576"/></item>`, alt, sha256.Sum256([]byte(alt)))
			}
		} else if q.Get("tvdbid") == "900008" {
			low := strings.ReplaceAll(title, "1080p", "720p")
			fmt.Fprintf(w, `<item><title>%s</title><guid>%x</guid><enclosure url="https://fixture.invalid/no-download-low" length="524288"/></item>`, low, sha256.Sum256([]byte(low)))
		}
	}
	fmt.Fprint(w, "</channel></rss>")
}

var fixtureRef = regexp.MustCompile(`^fixture-(m|t)-([0-9]{6})-([0-9])-([a-f0-9]{64})$`)
var fixtureKey = regexp.MustCompile(`^[a-f0-9]{32}$`)

// Episodes 4-9 occur only in the opt-in showcase catalog.
var assetPattern = regexp.MustCompile(`^(m|t)-([0-9]{6})-([1-9]|0)-([1-9]|0)-([a-f0-9]{32})$`)

type fixtureProvider struct {
	backend      *simulation.Backend
	root         *os.Root
	lost         bool // worker serialized: every committed submit loses its response when enabled
	rejectVerify atomic.Bool
	stageHook    func(string)
}

func (p *fixtureProvider) hook(stage string) {
	if p.stageHook != nil {
		p.stageHook(stage)
	}
}

type sabWire struct{ provider *fixtureProvider }

func (w sabWire) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host != "127.0.0.1:1" || r.URL.Path != "/fixture-sab" {
		return nil, errors.New("unexpected in-process SAB destination")
	}
	q := r.URL.Query()
	rr := httptest.NewRecorder()
	emit := func(v any) (*http.Response, error) {
		rr.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(rr).Encode(v); err != nil {
			return nil, err
		}
		return rr.Result(), nil
	}
	switch q.Get("mode") {
	case "addfile":
		part, file, err := r.FormFile("name")
		if err != nil {
			return nil, err
		}
		defer part.Close()
		body, err := io.ReadAll(io.LimitReader(part, 513))
		key := strings.TrimSuffix(strings.TrimPrefix(file.Filename, "cf-"), ".nzb")
		ref := strings.TrimSuffix(strings.TrimPrefix(string(body), "<nzb>"), "</nzb>")
		if err != nil || !fixtureKey.MatchString(key) || !fixtureRef.MatchString(ref) {
			return nil, errors.New("invalid synthetic SAB request")
		}
		receipt, err := w.provider.backend.Submit(r.Context(), acquire.Submission{Key: key, Release: ref})
		if err != nil {
			return nil, err
		}
		w.provider.hook("after_accept_before_ack")
		if w.provider.lost {
			return nil, io.ErrUnexpectedEOF
		}
		return emit(map[string]any{"status": true, "nzo_ids": []string{receipt.ID}})
	case "queue":
		return emit(map[string]any{"queue": map[string]any{"slots": []any{}, "noofslots": 0}})
	case "history":
		// SAB's search term is canonical and exact in this fixture. Filtering
		// before pagination avoids treating unrelated receipts as ambiguity.
		key := strings.TrimPrefix(q.Get("search"), "cf-")
		id := "mock-" + key
		items := []map[string]string{}
		if fixtureKey.MatchString(key) {
			if _, err := w.provider.backend.SyntheticRelease(r.Context(), id); err == nil {
				items = append(items, map[string]string{"nzo_id": id, "nzb_name": "cf-" + key + ".nzb"})
			} else if !errors.Is(err, sql.ErrNoRows) {
				return nil, err
			}
		}
		return emit(map[string]any{"history": map[string]any{"slots": items, "noofslots": len(items)}})
	default:
		return nil, errors.New("unexpected synthetic SAB operation")
	}
}

func (p *fixtureProvider) ResolveNZB(_ context.Context, ref string) ([]byte, error) {
	p.hook("during_submission")
	if !fixtureRef.MatchString(ref) {
		return nil, errors.New("unknown synthetic release")
	}
	return []byte("<nzb>" + ref + "</nzb>"), nil
}

func (p *fixtureProvider) materialize(id string) error {
	if !assetPattern.MatchString(id) {
		return virtualimport.ErrIdentity
	}
	name := id + ".mkv"
	f, err := p.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if errors.Is(err, os.ErrExist) {
		info, statErr := p.root.Lstat(name)
		if statErr == nil && info.Mode().IsRegular() && info.Size() == int64(len("synthetic fixture\n")) {
			return nil
		}
		return virtualimport.ErrIdentity
	}
	if err != nil {
		return err
	}
	_, err = io.WriteString(f, "synthetic fixture\n")
	return errors.Join(err, f.Sync(), f.Close())
}

func (p *fixtureProvider) VerifyStorageFile(_ context.Context, _ string, storageFileID string) (virtualimport.VerifyResult, error) {
	p.hook("during_replacement")
	if p.rejectVerify.Load() {
		return virtualimport.VerifyResult{Verified: false, Detail: "synthetic verification rejected"}, nil
	}
	if !assetPattern.MatchString(storageFileID) {
		return virtualimport.VerifyResult{Verified: false, Detail: "invalid synthetic storage file id"}, nil
	}
	info, err := p.root.Lstat(storageFileID + ".mkv")
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 {
		return virtualimport.VerifyResult{Verified: false, Detail: "synthetic file missing or empty"}, nil
	}
	return virtualimport.VerifyResult{Verified: true, SampledBytes: info.Size(), Detail: "synthetic fixture verified"}, nil
}

func (p *fixtureProvider) ReadProgress(ctx context.Context, receipt infinidysk.Receipt) (acquire.Progress, error) {
	ref, err := p.backend.SyntheticRelease(ctx, receipt.ID)
	if err != nil {
		return acquire.Progress{}, err
	}
	parts := fixtureRef.FindStringSubmatch(ref)
	if len(parts) != 5 || parts[1] != "m" {
		return acquire.Progress{}, virtualimport.ErrIdentity
	}
	if id, _ := strconv.ParseInt(parts[2], 10, 64); showcaseHeld(id, receipt.ID, time.Now()) {
		return acquire.Progress{}, nil
	}
	asset := "m-" + parts[2] + "-0-0-" + strings.TrimPrefix(receipt.ID, "mock-")
	if err := p.materialize(asset); err != nil {
		return acquire.Progress{}, err
	}
	p.hook("during_materialization")
	return acquire.Progress{Ready: true, Asset: asset + "@1"}, nil
}

func (p *fixtureProvider) Resolve(ctx context.Context, id string) (virtualimport.Source, error) {
	p.hook("during_virtual_import")
	m := assetPattern.FindStringSubmatch(id)
	if len(m) != 6 {
		return virtualimport.Source{}, virtualimport.ErrIdentity
	}
	tmdb, _ := strconv.ParseInt(m[2], 10, 64)
	var name virtualimport.PublicationName
	if m[1] == "m" && m[3] == "0" && m[4] == "0" {
		md, err := (Metadata{}).MovieDetails(ctx, tmdb)
		if err != nil {
			return virtualimport.Source{}, err
		}
		year := "2024"
		if _, showcase := showcaseMovieAt(tmdb); showcase {
			year = md.ReleaseDate[:4]
		}
		name.Folder = fmt.Sprintf("%s (%s) [tmdb-%d]", md.Title, year, tmdb)
		name.Stem = md.Title + " (" + year + ")"
	} else if m[1] == "t" && m[3] != "0" && m[4] >= m[3] {
		s, err := (Metadata{}).SeriesDetails(ctx, tmdb)
		if err != nil {
			return virtualimport.Source{}, err
		}
		name.Folder = fmt.Sprintf("%s [tmdb-%d]/Season 01", s.Title, tmdb)
		start, _ := strconv.Atoi(m[3])
		last, _ := strconv.Atoi(m[4])
		name.Stem = fmt.Sprintf("%s - S01E%02d", s.Title, start)
		if last != start {
			name.Stem += fmt.Sprintf("-E%02d", last)
		}
	} else {
		return virtualimport.Source{}, virtualimport.ErrIdentity
	}
	return virtualimport.Source{AssetID: id, Generation: 1, StorageFileID: id, MountID: "synthetic",
		Path: filepath.Join(p.root.Name(), id+".mkv"), Name: &name}, nil
}

func (p *fixtureProvider) Healthy() bool { return heldRootHealthy(p.root) }

func (p *fixtureProvider) Close() error {
	var err error
	if p.backend != nil {
		err = p.backend.Close()
	}
	return errors.Join(err, p.root.Close())
}

func (p *fixtureProvider) TVManifest(ctx context.Context, submission acquire.TVSubmission, work acquire.OperatorTVWork) (television.Manifest, error) {
	ref, err := p.backend.SyntheticRelease(ctx, submission.Receipt)
	if err != nil {
		return television.Manifest{}, err
	}
	m := fixtureRef.FindStringSubmatch(ref)
	if ref != work.Ref || len(m) != 5 || m[1] != "t" || m[2] != strconv.FormatInt(work.Series, 10) ||
		work.Season != 1 || submission.Receipt != "mock-"+submission.Key {
		return television.Manifest{}, virtualimport.ErrIdentity
	}
	n, _ := strconv.Atoi(m[3])
	covers := [][2]int{{n, n}}
	if n == 0 {
		// The synthetic backend has a complete listing for both packs,
		// but Citadel's pack materializes only the multiepisode file.
		covers = [][2]int{{1, 2}}
		if work.Series == 900002 {
			covers = append(covers, [2]int{3, 3})
		}
		if count, _, showcase := showcaseSeasonOne(work.Series); showcase {
			covers = [][2]int{{1, min(count, 9)}}
		}
	}
	out := television.Manifest{MountAvailable: true, Complete: true}
	for _, pair := range covers {
		asset := fmt.Sprintf("t-%d-%d-%d-%s", work.Series, pair[0], pair[1], submission.Key)
		if err := p.materialize(asset); err != nil {
			return television.Manifest{}, err
		}
		file := television.FileEvidence{StorageID: asset, AssetRef: asset + "@1", SeriesID: work.Series, Exact: true}
		for i := pair[0]; i <= pair[1]; i++ {
			file.EpisodeIDs = append(file.EpisodeIDs, fixtureEpisodeID(work.Series, 1, i))
		}
		out.Files = append(out.Files, file)
	}
	return out, nil
}

type fixtureSilo struct {
	backend   *simulation.Backend
	stageHook func(string)
}

func (f fixtureSilo) Capabilities(context.Context) (silo.Capabilities, error) {
	return silo.Capabilities{Autoscan: true, Catalog: true}, nil
}
func (f fixtureSilo) Notify(ctx context.Context, path string) error {
	if err := f.backend.RecordSyntheticCatalog(ctx, path); err != nil {
		return err
	}
	if f.stageHook != nil {
		f.stageHook("during_indexing_notify")
	}
	return nil
}
func (f fixtureSilo) Find(ctx context.Context, path string) ([]silo.File, error) {
	ok, err := f.backend.SyntheticCatalog(ctx, path)
	if err != nil || !ok {
		return nil, err
	}
	return []silo.File{{ID: fmt.Sprintf("synthetic-%x", sha256.Sum256([]byte(path))), Path: path}}, nil
}
func (fixtureSilo) Observe(context.Context, string, acquire.EvidenceKind) (acquire.Evidence, error) {
	return acquire.Evidence{}, nil
}
