package acquire

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"slices"
	"sync"
	"time"
)

type Policy struct {
	DailyLimit, MaxChecks int
	// Default 1. Multiple attempts require explicit opt-in and a stable
	// reference selector. A lost write never qualifies for an alternative.
	MaxAttempts        int
	Delay, CallTimeout time.Duration
	// PlaybackPoll paces checks for decoded-playback evidence, which appears
	// only when someone watches. Zero means DefaultPlaybackPoll.
	PlaybackPoll time.Duration
	Now          func() time.Time
}

// DefaultPlaybackPoll matches the television evidence interval.
const DefaultPlaybackPoll = 2 * time.Minute

type Service struct {
	store            *Store
	backend          Backend
	library          Library
	searcher         Searcher
	policy           Policy
	now              func() time.Time
	worker           sync.Mutex
	quality          QualityProbe
	verifyUpgrades   bool
	afterUpgradeSwap func()
}

// QualityProbe must obtain resolution from the exact asset, not its release
// title or the backend's job status.
type QualityProbe func(context.Context, string) (string, error)

var ErrQualityUnverified = errors.New("asset resolution could not be verified")

// SetQualityProbe is startup wiring; never change it while workers are running.
func (s *Service) SetQualityProbe(probe QualityProbe) { s.quality, s.verifyUpgrades = probe, true }

// SetAfterUpgradeSwap is an interruption-test hook before catalog commit.
func (s *Service) SetAfterUpgradeSwap(fn func()) { s.afterUpgradeSwap = fn }

func NewService(s *Store, b Backend, l Library, p Policy) (*Service, error) {
	return NewServiceWithSearcher(s, b, l, nil, p)
}

func NewServiceWithSearcher(s *Store, b Backend, l Library, searcher Searcher, p Policy) (*Service, error) {
	if p.DailyLimit < 1 || p.MaxChecks < 1 || p.Delay < time.Millisecond || p.CallTimeout < time.Millisecond {
		return nil, errors.New("acquisition policy requires positive budget, retry limit, delay and deadline")
	}
	now := p.Now
	if now == nil {
		now = time.Now
	}
	if p.MaxAttempts == 0 {
		p.MaxAttempts = 1
	}
	if p.MaxAttempts < 1 || p.MaxAttempts > 5 {
		return nil, errors.New("acquisition attempt limit must be between 1 and 5")
	}
	if _, ok := searcher.(AlternativeSearcher); p.MaxAttempts > 1 && !ok {
		return nil, errors.New("multiple attempts require an alternative release selector")
	}
	return &Service{store: s, backend: b, library: l, searcher: searcher, policy: p, now: now}, nil
}

func (s *Service) Pause(ctx context.Context, paused bool) error {
	s.worker.Lock()
	defer s.worker.Unlock()
	return s.store.Pause(ctx, paused)
}

// Cancel prevents future local work only. There is never a backend delete,
// queue mutation, or cancellation of an outstanding submission receipt.
func (s *Service) Cancel(ctx context.Context, id int64) error {
	s.worker.Lock()
	defer s.worker.Unlock()
	return s.store.tx(ctx, func(tx *sql.Tx) error {
		j, err := scan(tx.QueryRowContext(ctx, "SELECT "+fields+" FROM jobs WHERE id=?", id))
		if err != nil {
			return err
		}
		switch j.State {
		case Canceled:
			return nil
		case Requested, Admitted, Searching, Selected:
		default:
			return ErrCancelUnsafe
		}
		if j.Key != "" || j.Receipt != "" {
			return ErrCancelUnsafe
		}
		var active bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM acquisition_attempts WHERE job=? AND definitive_failure=0)`, id).Scan(&active); err != nil {
			return err
		}
		if active {
			return ErrCancelUnsafe
		}
		now := s.now()
		out := j
		out.State, out.Failure, out.Due = Canceled, "", now.UnixMilli()
		return advance(ctx, tx, j, out, now)
	})
}

// Step handles at most one due job and at most one adapter call. The durable
// submitting state is never sent by the recovery branch, even after a clean stop.
func (s *Service) Step(ctx context.Context) (bool, error) {
	return s.StepWithAdmission(ctx, true)
}

// StepWithAdmission holds new work when the operator's scheduler is paused,
// while preserving receipt and evidence reconciliation.
func (s *Service) StepWithAdmission(ctx context.Context, allowNew bool) (bool, error) {
	return s.StepInRoot(ctx, allowNew, "")
}

// StepInRoot admits and reconciles only intents bound to this catalog root.
func (s *Service) StepInRoot(ctx context.Context, allowNew bool, root string) (bool, error) {
	s.worker.Lock()
	defer s.worker.Unlock()
	j, err := s.store.nextEligibleInRoot(ctx, s.now(), allowNew, root)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, s.step(ctx, j)
}

func (s *Service) step(ctx context.Context, j Intent) error {
	io, cancel := context.WithTimeout(ctx, s.policy.CallTimeout)
	defer cancel()
	sub := Submission{Key: j.Key, Release: j.Release}
	switch j.State {
	case Requested:
		return s.move(ctx, j, Admitted, "", nil)
	case Admitted:
		if s.searcher == nil {
			return s.move(ctx, j, Selected, "", func(out *Intent) { out.Release = "synthetic/" + j.Movie })
		}
		return s.move(ctx, j, Searching, "", nil)
	case Searching:
		if s.searcher == nil {
			return s.move(ctx, j, Intervention, Contract, nil)
		}
		excluded, err := s.store.movieExcludedReleases(ctx, j, s.now())
		if err != nil {
			return err
		}
		own, err := s.store.failedReleaseRefs(ctx, j.ID)
		if err != nil {
			return err
		}
		base := MovieBaseKey(j.Movie)
		var release string
		if len(excluded) == 0 {
			release, err = s.searcher.Select(io, base)
		} else if alternate, ok := s.searcher.(AlternativeSearcher); ok && len(own) < s.policy.MaxAttempts {
			release, err = alternate.SelectAlternative(io, base, excluded)
		} else {
			return s.move(ctx, j, Intervention, Contract, nil)
		}
		if err != nil {
			f := classify(err)
			if f.Class == Release && f.Definitive {
				return s.move(ctx, j, Failed, Release, nil)
			}
			return s.retry(ctx, j, f)
		}
		if release == "" {
			return s.retry(ctx, j, Fault{Class: NoRelease})
		}
		if !ValidReleaseReference(release) || slices.Contains(excluded, release) {
			return s.move(ctx, j, Intervention, Contract, nil)
		}
		return s.move(ctx, j, Selected, "", func(out *Intent) { out.Release = release })
	case Selected:
		claimed, granted, err := s.store.claim(ctx, j, s.now(), s.policy.DailyLimit)
		if err != nil || !granted {
			return err
		}
		// Start the adapter deadline after the committed reservation.
		callCtx, done := context.WithTimeout(ctx, s.policy.CallTimeout)
		defer done()
		receipt, err := s.backend.Submit(callCtx, Submission{Key: claimed.Key, Release: claimed.Release})
		if err != nil {
			f := classify(err)
			if f.Class == Release && f.Definitive {
				return s.store.failRelease(ctx, claimed, s.now(), s.policy.Delay, s.policy.MaxAttempts)
			}
			if f.Class == NotSent {
				// Nothing reached the backend: withdraw the reservation and
				// search again later.
				return s.store.unsent(ctx, claimed, s.now(), max(s.policy.Delay, f.RetryAfter))
			}
			return s.move(ctx, claimed, Uncertain, f.Class, func(out *Intent) {
				if f.RetryAfter > 0 {
					out.Due = s.now().Add(max(s.policy.Delay, f.RetryAfter)).UnixMilli()
				}
			})
		}
		if receipt.Key != claimed.Key || receipt.ID == "" {
			return s.move(ctx, claimed, Uncertain, Contract, nil)
		}
		return s.accept(ctx, claimed, receipt)
	case Submitting:
		return s.move(ctx, j, Uncertain, Unknown, nil)
	case Uncertain:
		matches, err := s.backend.Find(io, sub)
		if err != nil {
			return s.retry(ctx, j, classify(err))
		}
		if len(matches) == 0 {
			return s.retry(ctx, j, Fault{Class: Missing})
		}
		if len(matches) != 1 || matches[0].Key != j.Key || matches[0].ID == "" {
			return s.move(ctx, j, Intervention, Contract, nil)
		}
		return s.accept(ctx, j, matches[0])
	case Accepted:
		return s.move(ctx, j, Acquiring, "", nil)
	case Acquiring:
		p, err := s.backend.Status(io, Receipt{Key: j.Key, ID: j.Receipt})
		if err != nil {
			f := classify(err)
			if f.Class == Release && f.Definitive {
				return s.store.failRelease(ctx, j, s.now(), s.policy.Delay, s.policy.MaxAttempts)
			}
			return s.retry(ctx, j, f)
		}
		if !p.Ready {
			return s.retry(ctx, j, Fault{Class: EvidencePending})
		}
		if p.Asset == "" {
			return s.move(ctx, j, Intervention, Contract, nil)
		}
		return s.move(ctx, j, Ready, "", func(out *Intent) { out.Asset = p.Asset })
	case Ready:
		g, err := s.store.movieGenerationOf(ctx, j.ID)
		if err != nil {
			return err
		}
		if g.Purpose == "upgrade" && g.Replaces == "" {
			return s.move(ctx, j, Intervention, Contract, nil)
		}
		if g.Replaces != "" {
			replacer, ok := s.library.(ReplacingLibrary)
			if !ok {
				return s.move(ctx, j, Intervention, Contract, nil)
			}
			if g.Purpose == "upgrade" && s.verifyUpgrades {
				if err := s.confirmUpgradeQuality(ctx, io, j, g); err != nil {
					if errors.Is(err, ErrQualityUnverified) {
						return s.store.failMovieReplacement(ctx, j, s.now())
					}
					return s.retry(ctx, j, classify(err))
				}
			}
			if err := replacer.Replace(io, g.Replaces, j.Asset); err != nil {
				if errors.Is(err, ErrReplacementRejected) {
					return s.store.failMovieReplacement(ctx, j, s.now())
				}
				return s.retry(ctx, j, classify(err))
			}
			if g.Purpose == "upgrade" && s.afterUpgradeSwap != nil {
				s.afterUpgradeSwap()
			}
			return s.move(ctx, j, Published, "", nil)
		}
		if err := s.library.Publish(io, j.Asset); err != nil {
			return s.retry(ctx, j, classify(err))
		}
		if s.quality != nil {
			if res, err := s.quality(io, j.Asset); err == nil && res != "" {
				if err := s.store.RecordMovieVerifiedQuality(ctx, j.Asset, res); err != nil {
					return err
				}
			}
		}
		return s.move(ctx, j, Published, "", nil)
	case Published:
		if err := s.library.Notify(io, j.Asset); err != nil {
			return s.retry(ctx, j, classify(err))
		}
		return s.move(ctx, j, Notified, "", nil)
	case Notified, Indexed, Accessible:
		// A verified upgrade may replace this asset while its evidence is
		// still being collected. Stop observing the retired asset instead of
		// retrying until intervention; the upgrade's own job owns evidence
		// for the new asset.
		superseded, err := s.store.movieAssetSuperseded(ctx, j.Asset)
		if err != nil {
			return err
		}
		if superseded {
			return s.move(ctx, j, Canceled, Superseded, nil)
		}
	}
	switch j.State {
	case Notified:
		return s.observe(ctx, io, j, Catalog, Indexed, AssetRead)
	case Indexed:
		return s.observe(ctx, io, j, AssetRead, Accessible, Decoded)
	case Accessible:
		return s.observe(ctx, io, j, Decoded, Sampled, "")
	}
	return ErrTransition
}

func (s *Service) confirmUpgradeQuality(ctx, io context.Context, j Intent, g movieGeneration) error {
	var recorded string
	if err := s.store.db.QueryRowContext(ctx, "SELECT verified_resolution FROM movie_assets WHERE job=? AND asset_reference=?", j.ID, j.Asset).Scan(&recorded); err != nil {
		return err
	}
	if recorded != "" {
		// This exact candidate was already approved before a possible
		// interrupted filesystem swap. Continue reconciling that intent.
		if recorded != g.Advertised {
			return ErrQualityUnverified
		}
		return nil
	}
	if s.quality == nil {
		return &Fault{Class: Contract}
	}
	actual, err := s.quality(io, j.Asset)
	if err != nil {
		return err
	}
	if actual == "" || actual != g.Advertised {
		return ErrQualityUnverified
	}
	return s.store.RecordMovieVerifiedQuality(ctx, j.Asset, actual)
}

func (s *Service) accept(ctx context.Context, j Intent, r Receipt) error {
	now := s.now()
	return s.store.tx(ctx, func(tx *sql.Tx) error {
		out := j
		out.State, out.Failure, out.Due = Accepted, "", now.UnixMilli()
		var key string
		switch err := tx.QueryRowContext(ctx, `SELECT submission_key FROM acquisition_attempts WHERE receipt=? AND submission_key<>?
			UNION ALL SELECT submission_key FROM tv_submissions WHERE receipt=? LIMIT 1`, r.ID, j.Key, r.ID).Scan(&key); {
		case err == nil:
			out.State, out.Failure = Intervention, Contract
		case errors.Is(err, sql.ErrNoRows):
			out.Receipt = r.ID
			row, err := tx.ExecContext(ctx, "UPDATE acquisition_attempts SET receipt=? WHERE submission_key=? AND job=? AND receipt IS NULL", r.ID, j.Key, j.ID)
			if err != nil {
				return err
			}
			if n, err := row.RowsAffected(); err != nil || n != 1 {
				return errors.Join(ErrTransition, err)
			}
		default:
			return err
		}
		return advance(ctx, tx, j, out, now)
	})
}

func (s *Service) observe(ctx, io context.Context, j Intent, kind EvidenceKind, next State, following EvidenceKind) error {
	e, err := s.library.Observe(io, j.Asset, kind)
	if err != nil {
		return s.retry(ctx, j, classify(err))
	}
	if !supports(e, kind, j.Asset) {
		if kind == Decoded {
			// Waiting for someone to watch is normal, not a fault: poll
			// slowly, spend no check budget and never escalate.
			poll := s.policy.PlaybackPoll
			if poll <= 0 {
				poll = DefaultPlaybackPoll
			}
			now := s.now()
			out := j
			out.Failure, out.Due = EvidencePending, now.Add(max(s.policy.Delay, poll)).UnixMilli()
			return s.store.wait(ctx, j, out, now)
		}
		return s.retry(ctx, j, Fault{Class: EvidencePending})
	}
	return s.move(ctx, j, next, "", func(out *Intent) {
		if following != "" && !s.library.Supports(following) {
			out.Due = math.MaxInt64
		}
	})
}

func (s *Service) move(ctx context.Context, old Intent, state State, reason Class, set func(*Intent)) error {
	now := s.now()
	j := old
	j.State, j.Failure, j.Due = state, reason, now.UnixMilli()
	if set != nil {
		set(&j)
	}
	return s.store.change(ctx, old, j, now)
}

// Read/poll health is separate from the immutable submission reservation.
// Never mark a release bad merely because a bounded observation window expired.
func (s *Service) retry(ctx context.Context, old Intent, f Fault) error {
	if old.Checks+1 >= s.policy.MaxChecks || f.Class == Auth || f.Class == Contract {
		return s.move(ctx, old, Intervention, f.Class, nil)
	}
	now := s.now()
	j := old
	j.Checks++
	j.Failure, j.Due = f.Class, now.Add(max(s.policy.Delay, f.RetryAfter)).UnixMilli()
	return s.store.wait(ctx, old, j, now)
}
