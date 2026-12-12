package acquire

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/movies"
	"github.com/cineforgarr/cineforgarr/next/internal/release"
)

var (
	ErrDestinationBound     = errors.New("storage destination is already bound; this operation cannot move a title")
	ErrMovieJobActive       = errors.New("movie has an acquisition still in progress")
	ErrRerequestUnconfirmed = errors.New("re-request requires a confirmed failure or confirmed missing asset")
	// ErrReplacementRejected is returned by a replacing library when the
	// backend definitively failed verification of the replacement asset.
	ErrReplacementRejected = errors.New("replacement asset failed verification")
)

func rootBindingError(err error) error {
	if err != nil && strings.Contains(err.Error(), "destination_bound") {
		return ErrDestinationBound
	}
	return err
}

// ReplacingLibrary can swap an active asset for a verified replacement.
type ReplacingLibrary interface {
	Library
	Replace(ctx context.Context, oldAsset, newAsset string) error
}

// activeMovieStates are pre-import states that may still mutate the library.
// Post-import evidence gathering (published, notified) does not block a new
// generation.
const activeMovieStates = `('requested','admitted','searching','release_selected','submitting','submission_uncertain',
	'accepted','acquiring','backend_ready')`

// ParseMovieKey accepts tmdb:<id> (generation 1) and tmdb:<id>~<n> (n >= 2).
func ParseMovieKey(key string) (int64, int, bool) {
	rest, ok := strings.CutPrefix(key, "tmdb:")
	if !ok {
		return 0, 0, false
	}
	gen := 1
	if i := strings.IndexByte(rest, '~'); i >= 0 {
		g, err := strconv.Atoi(rest[i+1:])
		if err != nil || g < 2 || g > 1000 || strconv.Itoa(g) != rest[i+1:] {
			return 0, 0, false
		}
		gen, rest = g, rest[:i]
	}
	id, err := strconv.ParseInt(rest, 10, 32)
	if err != nil || !movies.ValidTMDBID(id) || strconv.FormatInt(id, 10) != rest {
		return 0, 0, false
	}
	return id, gen, true
}

// MovieBaseKey strips the generation suffix for identity-scoped lookups.
func MovieBaseKey(key string) string {
	id, _, ok := ParseMovieKey(key)
	if !ok {
		return key
	}
	return "tmdb:" + strconv.FormatInt(id, 10)
}

func movieKey(id int64, gen int) string {
	if gen <= 1 {
		return "tmdb:" + strconv.FormatInt(id, 10)
	}
	return fmt.Sprintf("tmdb:%d~%d", id, gen)
}

func movieHistory(ctx context.Context, tx *sql.Tx, id, job int64, kind, asset, detail string, at time.Time) error {
	var j any
	if job > 0 {
		j = job
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO movie_history(tmdb_id,at,kind,job,asset_reference,detail) VALUES(?,?,?,?,?,?)`,
		id, at.UnixMilli(), kind, j, asset, detail)
	return err
}

type movieGeneration struct {
	Generation int
	Purpose    string
	Replaces   string
	Advertised string
}

func generationOf(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, job int64) (movieGeneration, error) {
	g := movieGeneration{Generation: 1, Purpose: "initial"}
	err := q.QueryRowContext(ctx, `SELECT generation,purpose,replaces_asset,advertised_resolution FROM movie_generations WHERE job=?`, job).
		Scan(&g.Generation, &g.Purpose, &g.Replaces, &g.Advertised)
	if errors.Is(err, sql.ErrNoRows) {
		return g, nil
	}
	return g, err
}

func (s *Store) movieGenerationOf(ctx context.Context, job int64) (movieGeneration, error) {
	return generationOf(ctx, s.db, job)
}

func movieJobActive(ctx context.Context, tx *sql.Tx, id int64, except int64) (bool, error) {
	var active bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM jobs WHERE (movie=? OR movie LIKE ?) AND id<>?
		AND state IN `+activeMovieStates+`)`, movieKey(id, 1), movieKey(id, 1)+"~%", except).Scan(&active)
	return active, err
}

func nextMovieGeneration(ctx context.Context, tx *sql.Tx, id int64) (int, error) {
	var gen int
	err := tx.QueryRowContext(ctx, `SELECT coalesce(max(generation),0) FROM movie_generations WHERE tmdb_id=?`, id).Scan(&gen)
	if err != nil {
		return 0, err
	}
	var legacy bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM jobs WHERE movie=?)", movieKey(id, 1)).Scan(&legacy); err != nil {
		return 0, err
	}
	if legacy && gen < 1 {
		gen = 1
	}
	return gen + 1, nil
}

// eligibleGeneration rechecks the admission rule for the job's purpose
// immediately before a submission reservation.
func eligibleGeneration(ctx context.Context, tx *sql.Tx, job, id int64, now time.Time, manual bool) error {
	g, err := generationOf(ctx, tx, job)
	if err != nil {
		return err
	}
	switch g.Purpose {
	case "initial":
		_, err := eligibleMovie(ctx, tx, id, now, manual)
		return err
	case "rerequest":
		return eligibleRerequest(ctx, tx, id, job, now, manual)
	case "upgrade":
		return eligibleUpgrade(ctx, tx, id, job, g.Replaces, now)
	}
	return ErrMovieNotEligible
}

func eligibleRerequest(ctx context.Context, tx *sql.Tx, id, job int64, now time.Time, manual bool) error {
	r, err := readMovie(ctx, tx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrMovieNotEligible
	}
	if err != nil {
		return err
	}
	if err := storageIncidentGuard(ctx, tx, r.RootKey); err != nil {
		return fmt.Errorf("%w: %w", ErrMovieNotEligible, err)
	}
	if manual {
		r.Monitored = true
	}
	reason, err := movieReleaseEligibility(ctx, tx, r, now)
	if err != nil {
		return err
	}
	if reason != "eligible_by_monitor_and_release_date" {
		return fmt.Errorf("%w: %s", ErrMovieNotEligible, reason)
	}
	var active bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM movie_active WHERE tmdb_id=?)", id).Scan(&active); err != nil {
		return err
	}
	if active {
		return fmt.Errorf("%w: active_asset_present", ErrMovieNotEligible)
	}
	if busy, err := movieJobActive(ctx, tx, id, job); err != nil || busy {
		return errors.Join(ErrMovieJobActive, err)
	}
	return nil
}

func eligibleUpgrade(ctx context.Context, tx *sql.Tx, id, job int64, replaces string, now time.Time) error {
	r, err := readMovie(ctx, tx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrMovieNotEligible
	}
	if err != nil {
		return err
	}
	if err := storageIncidentGuard(ctx, tx, r.RootKey); err != nil {
		return fmt.Errorf("%w: %w", ErrMovieNotEligible, err)
	}
	if !r.Monitored {
		return fmt.Errorf("%w: unmonitored", ErrMovieNotEligible)
	}
	var active, availability string
	var observed int64
	err = tx.QueryRowContext(ctx, `SELECT a.asset_reference,m.availability,m.availability_at FROM movie_active a
		JOIN movie_assets m ON m.asset_reference=a.asset_reference WHERE a.tmdb_id=?`, id).Scan(&active, &availability, &observed)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: no_active_asset", ErrMovieNotEligible)
	}
	if err != nil {
		return err
	}
	if replaces != "" && active != replaces {
		return fmt.Errorf("%w: active_asset_changed", ErrMovieNotEligible)
	}
	if availability != "available" || observed < now.Add(-24*time.Hour).UnixMilli() {
		return fmt.Errorf("%w: active_asset_not_recently_available", ErrMovieNotEligible)
	}
	if busy, err := movieJobActive(ctx, tx, id, job); err != nil || busy {
		return errors.Join(ErrMovieJobActive, err)
	}
	var held bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM movie_generations g JOIN jobs j ON j.id=g.job
		WHERE g.replaces_asset=? AND g.tmdb_id=? AND j.state='requires_intervention' AND j.id<>?)`, active, id, job).Scan(&held); err != nil {
		return err
	}
	if held {
		return ErrMovieJobActive
	}
	return nil
}

func createGenerationJob(ctx context.Context, tx *sql.Tx, id int64, g movieGeneration, manual bool, ref string, now time.Time) (Intent, error) {
	key := movieKey(id, g.Generation)
	j, created, err := createIntent(ctx, tx, key, true, now)
	if err != nil {
		return Intent{}, err
	}
	if !created {
		return Intent{}, ErrMovieJobActive
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO movie_generations(job,tmdb_id,generation,purpose,replaces_asset,advertised_resolution,created_at)
		VALUES(?,?,?,?,?,?,?)`, j.ID, id, g.Generation, g.Purpose, g.Replaces, g.Advertised, now.UnixMilli()); err != nil {
		return Intent{}, err
	}
	if !manual {
		return j, nil
	}
	if _, err := tx.ExecContext(ctx, "UPDATE jobs SET catalog_manual=1 WHERE id=?", j.ID); err != nil {
		return Intent{}, err
	}
	admitted := j
	admitted.State = Admitted
	if err := advance(ctx, tx, j, admitted, now); err != nil {
		return Intent{}, err
	}
	j.State, j.Release = Selected, ref
	return j, advance(ctx, tx, admitted, j, now)
}

// RequestMovieReacquisition creates a new acquisition generation after a
// confirmed failure (the latest generation failed definitively) or a
// confirmed missing asset (detected while storage was healthy). It refuses
// during storage incidents, while any acquisition is in progress, or when an
// active asset exists. An empty protectedRef lets the searcher select a
// release; previously failed releases stay excluded while cooling down.
func (s *Store) RequestMovieReacquisition(ctx context.Context, id int64, protectedRef string, now time.Time) (Intent, error) {
	return s.requestMovieReacquisition(ctx, id, protectedRef, now, false)
}

// RequestAutomaticMovieRecovery retries only a definitive failed release,
// at most once per day per title. Lost or ambiguous writes never qualify.
func (s *Store) RequestAutomaticMovieRecovery(ctx context.Context, id int64, now time.Time) (Intent, error) {
	return s.requestMovieReacquisition(ctx, id, "", now, true)
}

func (s *Store) requestMovieReacquisition(ctx context.Context, id int64, protectedRef string, now time.Time, automatic bool) (Intent, error) {
	if !movies.ValidTMDBID(id) || (protectedRef != "" && !ValidReleaseReference(protectedRef)) {
		return Intent{}, movies.ErrInvalidMetadata
	}
	manual := protectedRef != ""
	var j Intent
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if protectedRef != "" {
			if err := releaseCooling(ctx, tx, protectedRef, now); err != nil {
				return err
			}
		}
		if err := eligibleRerequest(ctx, tx, id, 0, now, manual); err != nil {
			return err
		}
		var lastState, failure string
		err := tx.QueryRowContext(ctx, `SELECT state,failure FROM jobs WHERE movie=? OR movie LIKE ? ORDER BY id DESC LIMIT 1`,
			movieKey(id, 1), movieKey(id, 1)+"~%").Scan(&lastState, &failure)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if automatic {
			var recent bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM movie_generations WHERE tmdb_id=? AND
				purpose='rerequest' AND created_at>?)`, id, now.Add(-24*time.Hour).UnixMilli()).Scan(&recent); err != nil {
				return err
			}
			if recent || lastState != string(Failed) || failure != string(Release) {
				return ErrRerequestUnconfirmed
			}
		}
		var missing bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM movie_assets WHERE tmdb_id=? AND lifecycle='missing')", id).Scan(&missing); err != nil {
			return err
		}
		if lastState != string(Failed) && !missing {
			return ErrRerequestUnconfirmed
		}
		gen, err := nextMovieGeneration(ctx, tx, id)
		if err != nil {
			return err
		}
		// A confirmed missing asset may still hold its library path (as a
		// broken link); the new generation replaces it through the library.
		var replaces string
		if err := tx.QueryRowContext(ctx, `SELECT asset_reference FROM movie_assets WHERE tmdb_id=? AND lifecycle='missing'
			AND superseded_by='' ORDER BY materialized_at DESC LIMIT 1`, id).Scan(&replaces); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		j, err = createGenerationJob(ctx, tx, id, movieGeneration{Generation: gen, Purpose: "rerequest", Replaces: replaces}, manual, protectedRef, now)
		if err != nil {
			return err
		}
		return movieHistory(ctx, tx, id, j.ID, "rerequested", "", "previous="+lastState, now)
	})
	return j, err
}

// MovieUpgradeDecision explains upgrade eligibility for one candidate.
type MovieUpgradeDecision struct {
	Eligible bool   `json:"eligible"`
	Reason   string `json:"reason"`
	Active   string `json:"active_asset,omitempty"`
}

func planMovieUpgrade(ctx context.Context, tx *sql.Tx, id int64, c release.Candidate, now time.Time) (MovieUpgradeDecision, error) {
	var d MovieUpgradeDecision
	if err := eligibleUpgrade(ctx, tx, id, 0, "", now); err != nil {
		if errors.Is(err, ErrMovieNotEligible) || errors.Is(err, ErrMovieJobActive) {
			d.Reason = err.Error()
			return d, nil
		}
		return d, err
	}
	r, err := readMovie(ctx, tx, id)
	if err != nil {
		return d, err
	}
	p, err := loadProfile(ctx, tx, r.ProfileKey)
	if err != nil {
		return d, err
	}
	var verified string
	if err := tx.QueryRowContext(ctx, `SELECT a.asset_reference,m.verified_resolution FROM movie_active a
		JOIN movie_assets m ON m.asset_reference=a.asset_reference WHERE a.tmdb_id=?`, id).Scan(&d.Active, &verified); err != nil {
		return d, err
	}
	current := release.ExistingAsset{Available: true, Resolution: release.Attribute{Value: verified, Evidence: release.Unknown}}
	if verified != "" {
		current.Resolution.Evidence = release.Verified
	}
	plan, err := p.PlanUpgrade(current, c)
	if err != nil {
		return d, err
	}
	d.Eligible, d.Reason = plan.Eligible, plan.Reason
	return d, nil
}

// PlanMovieUpgrade is read-only.
func (s *Store) PlanMovieUpgrade(ctx context.Context, id int64, c release.Candidate, now time.Time) (MovieUpgradeDecision, error) {
	var d MovieUpgradeDecision
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var err error
		d, err = planMovieUpgrade(ctx, tx, id, c, now)
		return err
	})
	return d, err
}

// RequestMovieUpgrade creates an upgrade generation for an explicitly
// selected, revalidated release. The active asset is untouched until the
// replacement is verified and switched by the library.
func (s *Store) RequestMovieUpgrade(ctx context.Context, id int64, c release.Candidate, protectedRef string, now time.Time) (Intent, error) {
	if !movies.ValidTMDBID(id) || !ValidReleaseReference(protectedRef) {
		return Intent{}, movies.ErrInvalidMetadata
	}
	var j Intent
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if err := releaseCooling(ctx, tx, protectedRef, now); err != nil {
			return err
		}
		d, err := planMovieUpgrade(ctx, tx, id, c, now)
		if err != nil {
			return err
		}
		if !d.Eligible {
			return fmt.Errorf("%w: %s", ErrMovieNotEligible, d.Reason)
		}
		gen, err := nextMovieGeneration(ctx, tx, id)
		if err != nil {
			return err
		}
		j, err = createGenerationJob(ctx, tx, id, movieGeneration{Generation: gen, Purpose: "upgrade", Replaces: d.Active,
			Advertised: c.Quality.Value}, true, protectedRef, now)
		if err != nil {
			return err
		}
		return movieHistory(ctx, tx, id, j.ID, "upgrade_requested", d.Active, c.Title, now)
	})
	return j, err
}

// failMovieReplacement closes an upgrade generation whose replacement failed
// verification. The active asset and its link are untouched; the release is
// marked definitively failed and cooled down.
func (s *Store) failMovieReplacement(ctx context.Context, old Intent, now time.Time) error {
	if old.State != Ready {
		return ErrTransition
	}
	id, _, ok := ParseMovieKey(old.Movie)
	if !ok {
		return ErrTransition
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE acquisition_attempts SET definitive_failure=1 WHERE job=? AND submission_key=?`, old.ID, old.Key); err != nil {
			return err
		}
		if err := addReleaseCooldown(ctx, tx, old.Release, "replacement_verification_failed", now.Add(DefaultReleaseCooldown)); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE movie_assets SET lifecycle='failed' WHERE asset_reference=? AND job=? AND lifecycle='materialized'`, old.Asset, old.ID); err != nil {
			return err
		}
		if err := movieHistory(ctx, tx, id, old.ID, "replacement_failed", old.Asset, "verification_failed", now); err != nil {
			return err
		}
		j := old
		j.State, j.Failure, j.Due = Failed, Release, now.UnixMilli()
		return advance(ctx, tx, old, j, now)
	})
}

// movieExcludedReleases combines this job's definitive failures with
// failures of earlier generations of the same movie that are still cooling.
func (s *Store) movieExcludedReleases(ctx context.Context, j Intent, now time.Time) ([]string, error) {
	base := MovieBaseKey(j.Movie)
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT a.release FROM acquisition_attempts a JOIN jobs j ON j.id=a.job
		WHERE a.definitive_failure=1 AND (a.job=? OR ((j.movie=? OR j.movie LIKE ?)
			AND EXISTS(SELECT 1 FROM release_cooldowns c WHERE c.release=a.release AND c.until>?)))
		ORDER BY a.rowid LIMIT 10`, j.ID, base, base+"~%", now.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var refs []string
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			return nil, err
		}
		refs = append(refs, ref)
	}
	return refs, rows.Err()
}

// EditMovie changes the quality profile. An existing root can be echoed but
// not reassigned; moving a title requires a separate migration workflow.
func (s *Store) EditMovie(ctx context.Context, id int64, profile, root string) error {
	return s.UpdateMovies(ctx, []int64{id}, nil, profile, root)
}

// UpdateMovies updates only catalog intent in one transaction. It neither
// moves nor reassigns ownership of existing assets.
func (s *Store) UpdateMovies(ctx context.Context, ids []int64, monitored *bool, profile, root string) error {
	if len(ids) < 1 || len(ids) > 100 || (monitored == nil && profile == "" && root == "") ||
		(profile != "" && !indexerKey.MatchString(profile)) || (root != "" && !indexerKey.MatchString(root)) {
		return movies.ErrInvalidMetadata
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		if profile != "" {
			if _, err := loadProfile(ctx, tx, profile); err != nil {
				return err
			}
		}
		seen := make(map[int64]bool, len(ids))
		now := time.Now()
		for _, id := range ids {
			if !movies.ValidTMDBID(id) {
				return movies.ErrInvalidMetadata
			}
			if seen[id] {
				continue
			}
			seen[id] = true
			r, err := tx.ExecContext(ctx, `UPDATE movie_records SET profile_key=coalesce(nullif(?,''),profile_key),
				root_key=coalesce(nullif(?,''),root_key), monitored=coalesce(?,monitored)
				WHERE tmdb_id=? AND removed_at IS NULL`, profile, root, monitored, id)
			if err != nil {
				return rootBindingError(err)
			}
			if n, err := r.RowsAffected(); err != nil {
				return err
			} else if n != 1 {
				return sql.ErrNoRows
			}
			if profile != "" || root != "" {
				if err := movieHistory(ctx, tx, id, 0, "edited", "", "profile="+profile+" root="+root, now); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// EditMovies applies one profile change to a bounded set atomically.
func (s *Store) EditMovies(ctx context.Context, ids []int64, profile string) error {
	return s.UpdateMovies(ctx, ids, nil, profile, "")
}

// RecordMovieVerifiedQuality stores media-probe evidence for an exact asset.
func (s *Store) RecordMovieVerifiedQuality(ctx context.Context, asset, resolution string) error {
	if release.QualityFromLabel(resolution).Evidence != release.Verified {
		return movies.ErrInvalidMetadata
	}
	r, err := s.db.ExecContext(ctx, "UPDATE movie_assets SET verified_resolution=? WHERE asset_reference=?", resolution, asset)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n != 1 {
		return sql.ErrNoRows
	}
	return nil
}

type MovieHistoryEvent struct {
	At     int64  `json:"at"`
	Kind   string `json:"kind"`
	Job    int64  `json:"job,omitempty"`
	Asset  string `json:"asset_reference,omitempty"`
	Detail string `json:"detail,omitempty"`
}

func (s *Store) MovieHistory(ctx context.Context, id int64, limit int) ([]MovieHistoryEvent, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, `SELECT at,kind,coalesce(job,0),asset_reference,detail FROM movie_history
		WHERE tmdb_id=? ORDER BY id DESC LIMIT ?`, id, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MovieHistoryEvent
	for rows.Next() {
		var e MovieHistoryEvent
		if err := rows.Scan(&e.At, &e.Kind, &e.Job, &e.Asset, &e.Detail); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// ActiveMovieAsset returns the asset currently associated with a movie.
func (s *Store) ActiveMovieAsset(ctx context.Context, id int64) (string, error) {
	var ref string
	err := s.db.QueryRowContext(ctx, "SELECT asset_reference FROM movie_active WHERE tmdb_id=?", id).Scan(&ref)
	return ref, err
}

// BackfillMovieAdvertisedQuality fills the advertised resolution of imported
// movie assets that carry no quality evidence at all, using the exact release
// recorded on the job that produced them. titleOf resolves that opaque
// release reference to its listed title. Assets with any existing advertised
// or verified resolution are never changed. It returns the rows updated.
func (s *Store) BackfillMovieAdvertisedQuality(ctx context.Context, titleOf func(ref string) (string, bool)) (int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT a.asset_reference,j.release FROM movie_assets a JOIN jobs j ON j.id=a.job
		WHERE a.advertised_resolution='' AND a.verified_resolution='' AND j.release<>'' LIMIT 500`)
	if err != nil {
		return 0, err
	}
	type pending struct{ asset, label string }
	var todo []pending
	for rows.Next() {
		var asset, ref string
		if err := rows.Scan(&asset, &ref); err != nil {
			rows.Close()
			return 0, err
		}
		title, ok := titleOf(ref)
		if !ok {
			continue
		}
		if q := release.Parse("", title, 0).Quality; q.Evidence == release.Inferred && q.Value != "" {
			todo = append(todo, pending{asset, q.Value})
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return 0, err
	}
	n := 0
	for _, p := range todo {
		r, err := s.db.ExecContext(ctx, `UPDATE movie_assets SET advertised_resolution=?
			WHERE asset_reference=? AND advertised_resolution='' AND verified_resolution=''`, p.label, p.asset)
		if err != nil {
			return n, err
		}
		if c, _ := r.RowsAffected(); c == 1 {
			n++
		}
	}
	return n, nil
}

// movieAssetSuperseded reports whether a verified replacement retired this
// movie asset. Non-movie and unknown assets are never superseded.
func (s *Store) movieAssetSuperseded(ctx context.Context, asset string) (bool, error) {
	if asset == "" {
		return false, nil
	}
	var ok bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM movie_assets
		WHERE asset_reference=? AND lifecycle='superseded' AND superseded_by<>'')`, asset).Scan(&ok)
	return ok, err
}
