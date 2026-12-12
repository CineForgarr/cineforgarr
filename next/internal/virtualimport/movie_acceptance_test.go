package virtualimport

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/movies"
	"github.com/cineforgarr/cineforgarr/next/internal/release"
	"github.com/cineforgarr/cineforgarr/next/internal/silo"
)

type acceptanceMetadata struct{}

func (acceptanceMetadata) MovieDetails(_ context.Context, id int64) (movies.Metadata, error) {
	return movies.Metadata{TMDBID: id, Title: "Fixture Movie " + string(rune('A'+id%26)), ReleaseDate: "1999-03-31"}, nil
}

// queueBackend hands out the next queued asset for each accepted submission
// and can reject a named release definitively.
type queueBackend struct {
	mu       sync.Mutex
	queue    []string
	byKey    map[string]string
	rejected map[string]bool
	submits  int
}

func (b *queueBackend) Submit(_ context.Context, s acquire.Submission) (acquire.Receipt, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.submits++
	if b.rejected[s.Release] {
		return acquire.Receipt{}, &acquire.Fault{Class: acquire.Release, Definitive: true}
	}
	if len(b.queue) == 0 {
		return acquire.Receipt{}, &acquire.Fault{Class: acquire.Outage}
	}
	b.byKey[s.Key], b.queue = b.queue[0], b.queue[1:]
	return acquire.Receipt{Key: s.Key, ID: "receipt-" + s.Key}, nil
}

func (b *queueBackend) Find(_ context.Context, s acquire.Submission) ([]acquire.Receipt, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.byKey[s.Key]; ok {
		return []acquire.Receipt{{Key: s.Key, ID: "receipt-" + s.Key}}, nil
	}
	return nil, nil
}

func (b *queueBackend) Status(_ context.Context, r acquire.Receipt) (acquire.Progress, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return acquire.Progress{Ready: true, Asset: b.byKey[r.Key]}, nil
}

type rankedSearcher struct{ refs []string }

func (s rankedSearcher) Select(ctx context.Context, key string) (string, error) {
	return s.SelectAlternative(ctx, key, nil)
}

func (s rankedSearcher) SelectAlternative(_ context.Context, key string, excluded []string) (string, error) {
	if strings.Contains(key, "~") {
		return "", errors.New("searcher received a generation key instead of the movie identity")
	}
	for _, r := range s.refs {
		if !slices.Contains(excluded, r) {
			return r, nil
		}
	}
	return "", &acquire.Fault{Class: acquire.NoRelease}
}

type storageVerifier struct{ bad map[string]bool }

func (v storageVerifier) VerifyStorageFile(_ context.Context, _, storage string) (VerifyResult, error) {
	if v.bad[storage] {
		return VerifyResult{Verified: false, Detail: "segment missing"}, nil
	}
	return VerifyResult{Verified: true, SampledBytes: 65536}, nil
}

// TestMovieAcceptanceGate covers the offline Radarr-replacement gate.
func TestMovieAcceptanceGate(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	const folder = "Fixture Movie (1999)"
	addMovieSource := func(id, storage, file string) {
		t.Helper()
		addEpisodeSource(t, f, id, 1, storage, file, folder, "Fixture Movie (1999)")
	}
	addMovieSource("mv-a", "sa", "a.mkv")
	addMovieSource("mv-b", "sb", "b.mkv")
	addMovieSource("mv-c", "sc", "c.mkv")
	addMovieSource("mv-d", "sd", "d.mkv")
	addEpisodeSource(t, f, "mv-e", 1, "se", "e.mkv", "Fixture Movie E (1999)", "Fixture Movie E (1999)")
	path := filepath.Join(f.data, "movies.sqlite")
	db, err := acquire.Open(ctx, path)
	must(err)
	defer func() { db.Close() }()
	backend := &queueBackend{queue: []string{"mv-a@1", "mv-b@1", "mv-c@1", "mv-d@1"}, byKey: map[string]string{}, rejected: map[string]bool{"fixture:bad-604": true}}
	verifier := storageVerifier{bad: map[string]bool{"sc": true}}
	coordinator, err := NewCoordinator(f.manager, &silo.Fixture{Caps: silo.Capabilities{Autoscan: true}})
	must(err)
	coordinator.Verifier = verifier
	searcher := rankedSearcher{refs: []string{"fixture:bad-604", "fixture:good-1", "fixture:good-2", "fixture:good-3"}}
	service := func() *acquire.Service {
		svc, err := acquire.NewServiceWithSearcher(db, backend, coordinator, searcher, acquire.Policy{DailyLimit: 20, MaxChecks: 3,
			MaxAttempts: 1, Delay: time.Second, CallTimeout: time.Second, Now: func() time.Time { return now }})
		must(err)
		return svc
	}
	svc := service()
	drive := func(job int64, until ...acquire.State) acquire.Intent {
		t.Helper()
		for range 30 {
			j, err := db.Get(ctx, job)
			must(err)
			if slices.Contains(until, j.State) {
				return j
			}
			now = now.Add(2 * time.Second)
			if _, err := svc.Step(ctx); err != nil {
				t.Fatalf("step at %s: %v", j.State, err)
			}
		}
		j, _ := db.Get(ctx, job)
		t.Fatalf("job %d stuck at %+v", job, j)
		return j
	}
	must(db.SaveProfile(ctx, release.Profile{Key: "hd", Label: "HD", AllowUpgrades: true, UpgradeCutoff: "1080p",
		Selection: release.Preferences{QualityFallback: []string{"1080p", "720p"}}}))
	for _, id := range []int64{603, 604, 605} {
		must(db.RefreshMovie(ctx, acceptanceMetadata{}, id, now))
		_, err := db.AddMovie(ctx, id, "hd", "movies", true)
		must(err)
	}

	// 1. Complete acquisition lifecycle; 8. duplicate prevention.
	searcher.refs = []string{"fixture:good-1"}
	svc = service()
	job, created, err := db.RequestMonitoredMovie(ctx, 603, now)
	must(err)
	if again, dup, err := db.RequestMonitoredMovie(ctx, 603, now); err != nil || dup || again.ID != job.ID || !created {
		t.Fatalf("duplicate intent: %+v %v %v", again, dup, err)
	}
	drive(job.ID, acquire.Notified)
	if a, err := db.ActiveMovieAsset(ctx, 603); err != nil || a != "mv-a@1" {
		t.Fatalf("active asset: %q %v", a, err)
	}
	if _, err := db.RequestMovieReacquisition(ctx, 603, "", now); err == nil {
		t.Fatal("re-request allowed while an acceptable asset is active")
	}
	link := filepath.Join(f.library, folder, "Fixture Movie (1999).mkv")

	// 3. Successful upgrade, including a crash after the swap (7. restart during replacement).
	must(db.RecordMovieVerifiedQuality(ctx, "mv-a@1", "720p"))
	report, err := db.ReconcileMovieAvailability(ctx, coordinator, acquire.AvailabilityPolicy{}, now)
	if err != nil || report.Available != 1 {
		t.Fatalf("availability: %+v %v", report, err)
	}
	better := release.Parse("u1", "Fixture.Movie.1999.1080p.BluRay-GRP", 0)
	if d, err := db.PlanMovieUpgrade(ctx, 603, better, now); err != nil || !d.Eligible {
		t.Fatalf("upgrade plan: %+v %v", d, err)
	}
	up, err := db.RequestMovieUpgrade(ctx, 603, better, "fixture:upgrade-1", now)
	must(err)
	if _, err := db.RequestMovieUpgrade(ctx, 603, better, "fixture:upgrade-x", now); err == nil {
		t.Fatal("second concurrent upgrade generation allowed")
	}
	crashed := false
	f.manager.afterLink = func() error {
		if !crashed {
			crashed = true
			return errors.New("simulated crash after swap")
		}
		return nil
	}
	drive(up.ID, acquire.Ready)
	now = now.Add(2 * time.Second)
	_, _ = svc.Step(ctx) // swap happens, process "crashes" before recording
	if !crashed {
		t.Fatal("swap crash not exercised")
	}
	must(db.Close())
	db, err = acquire.Open(ctx, path)
	must(err)
	svc = service()
	drive(up.ID, acquire.Notified)
	if a, _ := db.ActiveMovieAsset(ctx, 603); a != "mv-b@1" {
		t.Fatalf("upgrade not active: %q", a)
	}
	if target, _ := os.Readlink(link); target != mustEval(t, filepath.Join(f.root, "b.mkv")) {
		t.Fatalf("link not switched: %q", target)
	}
	if _, err := os.Stat(filepath.Join(f.root, "a.mkv")); err != nil {
		t.Fatal("previous media removed")
	}
	if d, _ := db.PlanMovieUpgrade(ctx, 603, better, now); d.Eligible {
		t.Fatal("upgrade eligible without verified quality of the new asset")
	}

	// 4. Failed upgrade preserves the existing media and cools the release.
	must(db.RecordMovieVerifiedQuality(ctx, "mv-b@1", "720p"))
	_, err = db.ReconcileMovieAvailability(ctx, coordinator, acquire.AvailabilityPolicy{}, now)
	must(err)
	bad, err := db.RequestMovieUpgrade(ctx, 603, better, "fixture:upgrade-bad", now)
	must(err)
	if j := drive(bad.ID, acquire.Failed, acquire.Intervention); j.State != acquire.Failed {
		t.Fatalf("failed verification state: %+v", j)
	}
	if a, _ := db.ActiveMovieAsset(ctx, 603); a != "mv-b@1" {
		t.Fatalf("failed upgrade changed active asset: %q", a)
	}
	if target, _ := os.Readlink(link); target != mustEval(t, filepath.Join(f.root, "b.mkv")) {
		t.Fatalf("failed upgrade changed link: %q", target)
	}
	if _, err := db.RequestMovieUpgrade(ctx, 603, better, "fixture:upgrade-bad", now); !errors.Is(err, acquire.ErrReleaseCooldown) {
		t.Fatalf("failed release not cooled down: %v", err)
	}

	// 6. Temporary mount outage: one incident, no missing classification, no new work.
	moved := f.root + ".offline"
	must(os.Rename(f.root, moved))
	report, err = db.ReconcileMovieAvailability(ctx, coordinator, acquire.AvailabilityPolicy{}, now)
	if err != nil || !report.Systemic || len(report.Missing) != 0 {
		t.Fatalf("outage: %+v %v", report, err)
	}
	if a, _ := db.ActiveMovieAsset(ctx, 603); a != "mv-b@1" {
		t.Fatal("outage removed the active asset")
	}
	if _, err := db.RequestMovieUpgrade(ctx, 603, better, "fixture:upgrade-2", now); err == nil {
		t.Fatal("upgrade admitted during storage incident")
	}
	must(os.Rename(moved, f.root))
	report, err = db.ReconcileMovieAvailability(ctx, coordinator, acquire.AvailabilityPolicy{}, now)
	if err != nil || report.Systemic || !report.IncidentClosed || report.Available != 1 {
		t.Fatalf("recovery: %+v %v", report, err)
	}

	// 5. Re-request after a confirmed missing asset (storage healthy, broken link).
	must(os.Remove(filepath.Join(f.root, "b.mkv")))
	report, err = db.ReconcileMovieAvailability(ctx, coordinator, acquire.AvailabilityPolicy{}, now)
	if err != nil || report.Systemic || len(report.Missing) != 1 {
		t.Fatalf("confirmed missing: %+v %v", report, err)
	}
	searcher.refs = []string{"fixture:upgrade-bad", "fixture:good-2"}
	svc = service()
	re, err := db.RequestMovieReacquisition(ctx, 603, "", now)
	must(err)
	drive(re.ID, acquire.Notified)
	if a, _ := db.ActiveMovieAsset(ctx, 603); a != "mv-d@1" {
		t.Fatalf("re-request active asset: %q", a)
	}
	if target, _ := os.Readlink(link); target != mustEval(t, filepath.Join(f.root, "d.mkv")) {
		t.Fatalf("broken link not replaced: %q", target)
	}
	detail, _, attempts, err := db.DetailWithAttempts(ctx, re.ID)
	if err != nil || len(attempts) != 1 || attempts[0].Release != "fixture:good-2" || detail.Movie != "tmdb:603~4" {
		t.Fatalf("re-request selection: %+v %+v %v", detail, attempts, err)
	}

	// 5b. Re-request after a confirmed definitive release failure.
	searcher.refs = []string{"fixture:bad-604"}
	svc = service()
	failJob, _, err := db.RequestMonitoredMovie(ctx, 604, now)
	must(err)
	if j := drive(failJob.ID, acquire.Failed); j.Failure != acquire.Release {
		t.Fatalf("definitive failure: %+v", j)
	}
	backend.mu.Lock()
	backend.queue = append(backend.queue, "mv-e@1")
	backend.mu.Unlock()
	searcher.refs = []string{"fixture:bad-604", "fixture:good-3"}
	svc = service()
	re604, err := db.RequestMovieReacquisition(ctx, 604, "", now)
	must(err)
	drive(re604.ID, acquire.Notified, acquire.Published)
	if _, _, attempts, _ := db.DetailWithAttempts(ctx, re604.ID); len(attempts) != 1 || attempts[0].Release != "fixture:good-3" {
		t.Fatalf("failed release reused: %+v", attempts)
	}

	// 2. Existing library adoption without reacquisition.
	existing := filepath.Join(f.library, "Existing Movie.mkv")
	must(os.Symlink(mustEval(t, filepath.Join(f.root, "a.mkv")), existing))
	f.resolver.mu.Lock()
	f.resolver.sources["adopt-a"] = Source{AssetID: "adopt-a", Generation: 1, StorageFileID: "sa", MountID: "fixture-mount", Path: filepath.Join(f.root, "a.mkv")}
	f.resolver.mu.Unlock()
	must(db.AdoptExistingMovieAsset(ctx, 605, f.manager, "Existing Movie.mkv", "adopt-a@1", now))
	if a, _ := db.ActiveMovieAsset(ctx, 605); a != "adopt-a@1" {
		t.Fatalf("adopted asset not active: %q", a)
	}
	if _, _, err := db.RequestMonitoredMovie(ctx, 605, now); !errors.Is(err, acquire.ErrMovieNotEligible) {
		t.Fatalf("adopted movie reacquired: %v", err)
	}

	// 9. Safe record removal preserves media, links and history.
	submitsBefore := backend.submits
	must(db.RemoveMovie(ctx, 603, now))
	if _, err := os.Lstat(link); err != nil {
		t.Fatal("record removal touched the library link")
	}
	if h, err := db.MovieHistory(ctx, 603, 50); err != nil || len(h) < 6 {
		t.Fatalf("history after removal: %d %v", len(h), err)
	}
	created, err = db.AddMovie(ctx, 603, "hd", "movies", true)
	if err != nil || !created {
		t.Fatalf("re-add: %v %v", created, err)
	}
	if a, _ := db.ActiveMovieAsset(ctx, 603); a != "mv-d@1" {
		t.Fatalf("active asset lost across removal: %q", a)
	}
	if backend.submits != submitsBefore {
		t.Fatal("removal triggered acquisition")
	}
	if err := db.EditMovie(ctx, 603, "", "movies-archive"); !errors.Is(err, acquire.ErrDestinationBound) {
		t.Fatalf("root change after import: %v", err)
	}
	if r, _ := db.Movie(ctx, 603); r.RootKey != "movies" {
		t.Fatalf("existing title changed roots: %+v", r)
	}
	if err := db.EditMovie(ctx, 603, "missing-profile", ""); err == nil {
		t.Fatal("edit accepted unknown profile")
	}
}
