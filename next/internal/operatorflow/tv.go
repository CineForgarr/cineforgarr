package operatorflow

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/infinidysk"
	"github.com/cineforgarr/cineforgarr/next/internal/newznab"
	"github.com/cineforgarr/cineforgarr/next/internal/scheduler"
	"github.com/cineforgarr/cineforgarr/next/internal/search"
	"github.com/cineforgarr/cineforgarr/next/internal/silo"
	"github.com/cineforgarr/cineforgarr/next/internal/television"
	"github.com/cineforgarr/cineforgarr/next/internal/virtualimport"
)

// Subjects come from backlog/API as fmt "tv:%d:s%02d"; TMDB IDs are unpadded.
var tvSubject = regexp.MustCompile(`^tv:([1-9][0-9]{0,9}):s([0-9]{2,3})$`)

func (f *Flow) TVHandler(ctx context.Context, task scheduler.Task) scheduler.Outcome {
	at := time.Now()
	wait := scheduler.Outcome{Result: scheduler.Deferred, Until: at.Add(time.Second), Detail: "waiting for durable TV batch progress"}
	if !f.StorageHealthy() {
		wait.Detail = "storage source unavailable"
		return wait
	}
	retry := scheduler.Outcome{Result: scheduler.Retry, Detail: "unable to plan eligible television release"}
	match := tvSubject.FindStringSubmatch(task.Subject)
	if len(match) != 3 || task.Library != f.root {
		return scheduler.Outcome{Result: scheduler.PermanentFailure, Detail: "television scope is not in this acquisition library root"}
	}
	id, _ := strconv.ParseInt(match[1], 10, 64)
	season, _ := strconv.Atoi(match[2])
	if f.fixture != nil && season != 1 {
		return scheduler.Outcome{Result: scheduler.PermanentFailure, Detail: "fixture season unavailable"}
	}
	pending, intervention, err := f.store.OperatorTVSeasonState(ctx, id, season)
	if err != nil {
		return retry
	}
	if intervention {
		return scheduler.Outcome{Result: scheduler.NeedsIntervention, Detail: "television batch requires review; not resubmitted"}
	}
	if pending {
		return wait
	}
	detail, err := f.store.SeriesDetail(ctx, id, at)
	if err != nil || detail.Root != f.root {
		return retry
	}
	title, tvdb, err := f.seriesIdentity(ctx, id, detail.Title)
	if err != nil {
		return scheduler.Outcome{Result: scheduler.PermanentFailure, Detail: "series identity unavailable"}
	}
	states, err := f.store.SeasonStates(ctx, id, season, at)
	if err != nil {
		return retry
	}
	plan := television.PlanSeason(states, television.SeasonOptions{})
	if len(plan.Targets) == 0 || plan.Purpose != "acquire" {
		return scheduler.Outcome{Result: scheduler.Succeeded, Detail: "no verified-missing episodes remain"}
	}
	profile, err := f.store.Profile(ctx, detail.Profile)
	if err != nil {
		return retry
	}
	// In very large seasons the indexer contract cannot represent every
	// wanted episode. Prefer bounded rotating singles over a partial pack
	// request that would make its coverage look complete.
	packFirst := plan.Strategy == television.StrategyPack && len(plan.Targets) <= 200
	singles := min(2, len(plan.Targets))
	rotation := (max(task.Attempts-1, 0) * singles) % len(plan.Targets)
	var coolingRefs []string
	for pass := 0; pass < singles+1; pass++ {
		preferPack := pass == 0 && packFirst
		if pass == 0 && !packFirst {
			continue
		}
		targets := plan.Targets
		episode := 0
		wanted := map[int]int64{}
		if !preferPack {
			pos := (rotation + pass - 1) % len(plan.Targets)
			targets = targets[pos : pos+1]
		}
		for _, id := range targets {
			for _, ep := range detail.Episodes {
				if ep.ID == id && ep.Season == season {
					wanted[ep.Episode] = id
					if !preferPack {
						episode = ep.Episode
					}
				}
			}
		}
		req := search.TVRequest{SeriesTitle: title, TVDBID: tvdb, Season: season, Wanted: wanted, PreferPack: preferPack, Limit: tvSearchLimit(preferPack, 10), Year: seriesYear(detail.Episodes)}
		if !preferPack {
			req.Episode = &episode
		}
		preview, err := search.PreviewTV(ctx, searchIndex{f.indexers, f.book}, req, profile.Selection)
		if err != nil {
			var fault *acquire.Fault
			if errors.As(err, &fault) && fault.RetryAfter > 0 &&
				(fault.Class == acquire.RateLimit || fault.Class == acquire.Outage) {
				return scheduler.Outcome{Result: scheduler.Deferred, Until: time.Now().Add(fault.RetryAfter), Detail: "waiting for indexer cooldown"}
			}
			return retry
		}
		for _, result := range preview.Ranked {
			claims := targets
			if preferPack && !result.TV.Pack {
				claims = result.AdvertisedEpisodeIDs
				if len(claims) < 2 {
					continue
				}
			} else if !preferPack && result.TV.Pack {
				continue
			}
			ref, err := f.refs.Ref(ctx, "t", id, episode, result.ID)
			if err != nil {
				return retry
			}
			if _, err := f.store.ReserveOperatorTV(ctx, id, season, claims, ref, result.Candidate, at); errors.Is(err, acquire.ErrReleaseCooldown) {
				coolingRefs = append(coolingRefs, ref)
				continue
			} else if err != nil {
				return retry
			}
			return wait
		}
	}
	if len(coolingRefs) > 0 {
		cooldowns, err := f.store.ReleaseCooldowns(ctx, coolingRefs, time.Now())
		if err != nil {
			return retry
		}
		var first time.Time
		for _, due := range cooldowns {
			if first.IsZero() || due.Before(first) {
				first = due
			}
		}
		if !first.IsZero() {
			return scheduler.Outcome{Result: scheduler.Deferred, Until: first, Detail: "waiting for release cooldown"}
		}
		return wait
	}
	return retry
}

func (f *Flow) StepTV(ctx context.Context, allowNew bool) error {
	f.tvMu.Lock()
	defer f.tvMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	now := time.Now()
	work, err := f.store.NextOperatorTVInRoot(ctx, now, allowNew, f.scope())
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	importedBefore, err := f.store.TVBatchImported(ctx, work.Batch)
	if err != nil {
		return err
	}
	attemptError := func(err error) error {
		if ctx.Err() != nil {
			return ctx.Err() // preserve original row on process shutdown
		}
		// Waiting for evidence (materialization still completing, or the
		// media server not yet listing a file it was just notified about)
		// is paced and budgeted like movie evidence checks. Other errors
		// keep the small attempt budget. Retries count consecutive steps
		// without progress: a newly imported episode resets them, so a
		// long season pack is not failed for the cumulative scan latency
		// of its files.
		after, countErr := f.store.TVBatchImported(ctx, work.Batch)
		state, retries, delay := tvRetry(err, work.Retries, countErr == nil && after > importedBefore, f.policy)
		return errors.Join(err, f.store.SetOperatorTVProgress(ctx, work, state, retries, now.Add(delay), tvFailure(err)))
	}
	sub, err := f.store.TVSubmission(ctx, work.Batch)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if work.Purpose == "upgrade" && f.quality == nil {
			return f.store.SetOperatorTVProgress(ctx, work, "intervention", work.Retries, now, "upgrade:quality_probe_unavailable")
		}
		if p, ok := f.src.(interface {
			Prefetch(context.Context, string) error
		}); ok {
			if err := p.Prefetch(ctx, work.Ref); err != nil {
				// The indexer no longer has this release. Nothing was
				// submitted, so close the batch, cool the release down and
				// free the episodes for a different release.
				var gone *newznab.Fault
				if errors.As(err, &gone) && gone.Kind == newznab.ErrReleaseGone {
					if err := f.store.FailTVBatchUnsubmitted(ctx, work.Batch, work.Ref, "prefetch:"+string(gone.Kind), 0, now); err != nil {
						return attemptError(staged("prefetch", err))
					}
					return nil
				}
				return attemptError(staged("prefetch", err))
			}
		}
		err := f.service.SubmitTV(ctx, work.Batch, work.Ref)
		switch {
		case errors.Is(err, acquire.ErrTVSubmissionBudget):
			// Nothing was sent. Waiting for tomorrow's budget is not a
			// failed attempt; resume at the next UTC day, as movies do.
			y, m, d := now.UTC().Date()
			return f.store.SetOperatorTVProgress(ctx, work, "pending", work.Retries, time.Date(y, m, d+1, 0, 0, 0, 0, time.UTC), "submit:"+string(acquire.Budget))
		case errors.Is(err, acquire.ErrTVSubmissionPaused):
			return f.store.SetOperatorTVProgress(ctx, work, "pending", work.Retries, now.Add(max(f.policy.Delay, tvAttemptDelay)), "submit:paused")
		case err != nil:
			return attemptError(staged("submit", err))
		}
		return nil
	case err != nil:
		return attemptError(staged("submission", err))
	}
	switch sub.State {
	case acquire.Submitting, acquire.Uncertain:
		err := f.service.ReconcileTV(ctx, work.Batch)
		if errors.Is(err, acquire.ErrTVSubmissionDeferred) {
			// The submission is not due (for example after a provider
			// Retry-After). Step aside until it is: one TV batch runs per
			// tick in due order, so a past due here would starve every
			// other batch. Waiting is not an attempt.
			reason := "reconcile:waiting"
			if sub.Failure != "" {
				reason = "reconcile:" + string(sub.Failure)
			}
			return f.store.SetOperatorTVProgress(ctx, work, "pending", work.Retries, time.UnixMilli(max(sub.Due, now.UnixMilli()+1)), reason)
		}
		if err != nil {
			return attemptError(staged("reconcile", err))
		}
		return nil
	case acquire.Failed, acquire.Intervention:
		return f.store.SetOperatorTVProgress(ctx, work, "intervention", work.Retries, now, "submission:"+string(sub.State))
	case acquire.Accepted:
	default:
		return attemptError(staged("submission", errors.New("unexpected television receipt state")))
	}
	manifest, err := f.src.TVManifest(ctx, sub, work)
	var fault *infinidysk.Fault
	if errors.As(err, &fault) && fault.Kind == infinidysk.Rejected {
		// The backend definitively failed this exact receipt (for example,
		// articles missing on every provider). Re-polling cannot help and
		// resubmitting the same NZB would fail again: close the batch, cool
		// the release down and free the episodes for a different release.
		if err := f.failTVBatchSafely(ctx, work, "manifest:infinidysk_"+string(infinidysk.Rejected), now); err != nil {
			return attemptError(staged("manifest", err))
		}
		return nil
	}
	if err != nil {
		return attemptError(staged("manifest", err))
	}
	if work.Purpose == "upgrade" {
		if !manifest.Complete || !manifest.MountAvailable {
			return attemptError(staged("upgrade_manifest", virtualimport.ErrEvidenceRequired))
		}
	}
	cov, err := f.store.ApplyTVReceiptManifest(ctx, work.Batch, sub.Receipt, manifest)
	if errors.Is(err, acquire.ErrUpgradePartition) {
		if err := f.failTVBatchSafely(ctx, work, "upgrade:ambiguous_replacement_manifest", now); err != nil {
			return attemptError(staged("upgrade_manifest", err))
		}
		return nil
	}
	if err != nil {
		return attemptError(staged("manifest", err))
	}
	if cov.Deferred || len(cov.Files) == 0 {
		return attemptError(staged("manifest", virtualimport.ErrEvidenceRequired))
	}
	if work.Purpose == "upgrade" {
		// One incompatible member invalidates the whole pack before the
		// first swap. Once publication begins, failures require recovery
		// rather than releasing claims or publishing a different release.
		for _, file := range cov.Files {
			if err := f.prepareTVReplacement(ctx, work, file.AssetRef, now); err != nil {
				if errors.Is(err, acquire.ErrQualityUnverified) || errors.Is(err, virtualimport.ErrVerificationFailed) || errors.Is(err, acquire.ErrUpgradePartition) {
					if err := f.failTVBatchSafely(ctx, work, "upgrade:replacement_verification_failed", now); err != nil {
						return attemptError(staged("upgrade", err))
					}
					return nil
				}
				return attemptError(staged("upgrade", err))
			}
		}
	}
	for i, file := range cov.Files {
		// A file already imported and associated by the media server needs
		// no further notify or catalog request on later steps.
		if done, err := f.tvFileDone(ctx, file.AssetRef); err != nil {
			return attemptError(staged("catalog", err))
		} else if done {
			continue
		}
		if err := f.importTVFile(ctx, work, file.AssetRef, now); err != nil {
			return attemptError(err)
		}
		if i == 0 && len(cov.Files) > 1 {
			f.hook("during_season_pack_import")
		}
	}
	return f.store.SetOperatorTVProgress(ctx, work, "indexed", work.Retries, now, "")
}

func (f *Flow) failTVBatchSafely(ctx context.Context, work acquire.OperatorTVWork, reason string, now time.Time) error {
	if work.Purpose == "upgrade" {
		refs, err := f.store.TVBatchFileRefs(ctx, work.Batch)
		if err != nil {
			return err
		}
		for _, ref := range refs {
			started, err := f.importer.PublicationStarted(ctx, ref)
			if err != nil {
				return err
			}
			if started {
				return virtualimport.ErrIntervention
			}
		}
	}
	return f.store.FailTVBatch(ctx, work.Batch, reason, 0, now)
}

func (f *Flow) prepareTVReplacement(ctx context.Context, work acquire.OperatorTVWork, asset string, at time.Time) error {
	imported, err := f.store.TVFileImported(ctx, asset)
	if err != nil || imported {
		return err
	}
	_, want, got, err := f.store.TVUpgradeTarget(ctx, work.Batch, asset)
	if err != nil {
		return err
	}
	if got == "" {
		if f.quality == nil {
			return virtualimport.ErrEvidenceRequired
		}
		got, err = f.quality(ctx, asset)
		if err != nil {
			return err
		}
		if got == "" || got != want {
			return acquire.ErrQualityUnverified
		}
		if err := f.store.RecordTVVerifiedQuality(ctx, asset, got, at); err != nil {
			return err
		}
	}
	if got != want {
		return acquire.ErrQualityUnverified
	}
	if f.importer.ReplacementVerified(ctx, asset) == nil {
		return nil
	}
	return f.importer.VerifyCandidate(ctx, asset, f.library.Verifier)
}

func (f *Flow) tvFileDone(ctx context.Context, asset string) (bool, error) {
	imported, err := f.store.TVFileImported(ctx, asset)
	if err != nil || !imported {
		return false, err
	}
	return f.library.CatalogConfirmed(ctx, asset)
}

func (f *Flow) importTVFile(ctx context.Context, work acquire.OperatorTVWork, asset string, at time.Time) error {
	if work.Purpose == "upgrade" {
		imported, err := f.store.TVFileImported(ctx, asset)
		if err != nil {
			return staged("upgrade", err)
		}
		if !imported {
			old, _, _, err := f.store.TVUpgradeTarget(ctx, work.Batch, asset)
			if err != nil {
				return staged("upgrade", err)
			}
			if err := f.library.Replace(ctx, old, asset); err != nil {
				return staged("upgrade", err)
			}
			f.hook("after_tv_upgrade_swap")
			if err := f.store.ConfirmTVImport(ctx, work.Batch, asset, f.importer, at); err != nil {
				return staged("import", err)
			}
		}
	} else {
		if err := f.library.Publish(ctx, asset); err != nil {
			return staged("publish", err)
		}
		if f.quality != nil {
			if res, err := f.quality(ctx, asset); err == nil && res != "" {
				if err := f.store.RecordTVVerifiedQuality(ctx, asset, res, at); err != nil {
					return staged("quality", err)
				}
			}
		}
		if err := f.store.ConfirmTVImport(ctx, work.Batch, asset, f.importer, at); err != nil {
			return staged("import", err)
		}
	}
	if err := f.library.Notify(ctx, asset); err != nil {
		return staged("notify", err)
	}
	evidence, err := f.library.Observe(ctx, asset, acquire.Catalog)
	if err == nil && (evidence.Kind != acquire.Catalog || evidence.Asset != asset) {
		return staged("catalog", fmt.Errorf("%w: exact catalog match required", virtualimport.ErrEvidenceRequired))
	}
	return staged("catalog", err)
}

// tvStageError records which step of the operator TV worker failed.
type tvStageError struct {
	stage string
	err   error
}

func (e tvStageError) Error() string { return e.stage + ": " + e.err.Error() }
func (e tvStageError) Unwrap() error { return e.err }

func staged(stage string, err error) error {
	if err == nil {
		return nil
	}
	return tvStageError{stage, err}
}

// tvFailure is the sanitized "stage:class" reason recorded for a failed
// step. It carries no paths, URLs, release names or credentials.
func tvFailure(err error) string {
	stage := "step"
	var st tvStageError
	if errors.As(err, &st) {
		stage = st.stage
	}
	return stage + ":" + tvFailureClass(err) + tvFailureDetail(err)
}

// tvFailureDetail names the specific import check behind a classified
// fault, for example "/publication_intervention".
func tvFailureDetail(err error) string {
	var af *acquire.Fault
	if !errors.As(err, &af) {
		return ""
	}
	for _, d := range []struct {
		err  error
		name string
	}{{virtualimport.ErrLibraryUnavailable, "library_unavailable"}, {virtualimport.ErrMountUnavailable, "mount_unavailable"},
		{virtualimport.ErrAssetUnavailable, "asset_unavailable"}, {virtualimport.ErrIdentity, "identity_mismatch"},
		{virtualimport.ErrUnsafePath, "unsafe_path"}, {virtualimport.ErrCollision, "publication_collision"},
		{virtualimport.ErrIntervention, "publication_intervention"}} {
		if errors.Is(err, d.err) {
			return "/" + d.name
		}
	}
	return ""
}

func tvFailureClass(err error) string {
	var af *acquire.Fault
	var inf *infinidysk.Fault
	var sf *silo.Fault
	class := "unclassified"
	switch {
	case errors.Is(err, virtualimport.ErrEvidenceRequired):
		class = "evidence_pending"
	case errors.Is(err, context.DeadlineExceeded):
		class = "timeout"
	case errors.As(err, &af):
		class = string(af.Class)
	case errors.As(err, &inf):
		class = "infinidysk_" + string(inf.Kind)
	case errors.As(err, &sf):
		class = fmt.Sprintf("silo_http_%d", sf.Status)
	case errors.Is(err, virtualimport.ErrMountUnavailable):
		class = "mount_unavailable"
	case errors.Is(err, virtualimport.ErrAssetUnavailable):
		class = "asset_unavailable"
	case errors.Is(err, virtualimport.ErrIdentity):
		class = "identity_mismatch"
	case errors.Is(err, virtualimport.ErrUnsafePath):
		class = "unsafe_path"
	case errors.Is(err, virtualimport.ErrCollision):
		class = "publication_collision"
	case errors.Is(err, virtualimport.ErrIntervention):
		class = "publication_intervention"
	}
	return class
}

// ResumeTV re-verifies a batch's publications that are in
// intervention and restores those whose every definitive check passes
// (source identity, unchanged destination, real directory, exact link
// target). It is part of the operator-confirmed resume and never creates,
// moves or removes a link.
func (f *Flow) ResumeTV(ctx context.Context, batch int64, now time.Time) (int, error) {
	f.tvMu.Lock()
	defer f.tvMu.Unlock()
	assets, err := f.store.TVResumeAssets(ctx, batch)
	if err != nil {
		return 0, err
	}
	recovered := 0
	for _, asset := range assets {
		if f.importer == nil {
			return recovered, acquire.ErrResumeUnsafe
		}
		ok, err := f.importer.RecoverPublication(ctx, asset)
		if err != nil {
			return recovered, err
		}
		if ok {
			recovered++
		}
	}
	return recovered, f.store.ResumeOperatorTV(ctx, batch, now)
}

// Operator TV attempt budget for errors other than pending evidence.
const (
	tvAttemptLimit = 8
	tvAttemptDelay = 3 * time.Second
)

// tvRetry decides the next operator TV work state after a failed step.
func tvRetry(err error, retries int, progressed bool, policy acquire.Policy) (state string, next int, delay time.Duration) {
	if tvAuth(err) {
		// Owner policy (2026-12-08): a rejected credential needs a person;
		// retrying it only repeats the failure and may lock the account.
		return "intervention", retries + 1, tvAttemptDelay
	}
	limit, delay := tvAttemptLimit, tvAttemptDelay
	switch wait, retryAfter := tvWait(err); {
	case errors.Is(err, virtualimport.ErrEvidenceRequired):
		limit, delay = max(policy.MaxChecks, tvAttemptLimit), max(policy.Delay, tvAttemptDelay)
	case wait:
		// Waiting out a rate limit or a provider outage is not a failed
		// attempt at the work: it uses the same check budget and pacing as
		// the movie path, which retries outages up to MaxChecks at Delay.
		limit, delay = max(policy.MaxChecks, tvAttemptLimit), max(retryAfter, policy.Delay, tvAttemptDelay)
	}
	next = retries + 1
	if progressed {
		next = 1
	}
	if next >= limit {
		return "intervention", next, delay
	}
	return "pending", next, delay
}

// tvAuth reports whether err is a credential rejected by InfiniDysk, the
// media server or an indexer, as classified by the adapters.
func tvAuth(err error) bool {
	var af *acquire.Fault
	if errors.As(err, &af) && af.Class == acquire.Auth {
		return true
	}
	var inf *infinidysk.Fault
	if errors.As(err, &inf) && inf.Kind == infinidysk.Auth {
		return true
	}
	var sf *silo.Fault
	if errors.As(err, &sf) && (sf.Status == 401 || sf.Status == 403) {
		return true
	}
	var nf *newznab.Fault
	return errors.As(err, &nf) && nf.Kind == newznab.ErrAuth
}

// tvWait reports whether err is a transient provider condition that the
// step should wait out: a rate limit or an outage of InfiniDysk, the media
// server, the indexer (at NZB prefetch) or the storage mount, as classified
// by the adapters. Anything that
// names a bad release, bad evidence, an unsafe path, an identity or
// publication conflict, an authentication failure or an uncertain write
// keeps the small attempt budget, as do unclassified errors.
//
// Gap found by audit (not observed live): a provider outage of about 24 s,
// or an InfiniDysk rate limit (which arrives as an infinidysk.Fault, not an
// acquire.Fault), sent a TV batch to intervention after 8 attempts 3 s
// apart, while a movie in the same outage waited up to MaxChecks x Delay.
func tvWait(err error) (bool, time.Duration) {
	for _, hard := range []error{virtualimport.ErrAssetUnavailable, virtualimport.ErrUnsafePath, virtualimport.ErrIdentity,
		virtualimport.ErrCollision, virtualimport.ErrIntervention} {
		if errors.Is(err, hard) {
			return false, 0
		}
	}
	var af *acquire.Fault
	if errors.As(err, &af) {
		return af.Class == acquire.RateLimit || af.Class == acquire.Outage, af.RetryAfter
	}
	var inf *infinidysk.Fault
	if errors.As(err, &inf) {
		return inf.Kind == infinidysk.RateLimit || inf.Kind == infinidysk.Outage, inf.RetryAfter
	}
	var sf *silo.Fault
	if errors.As(err, &sf) {
		return sf.Status == 429 || sf.Status >= 500, sf.RetryAfter
	}
	var nf *newznab.Fault
	if errors.As(err, &nf) {
		return nf.Kind == newznab.ErrRate || nf.Kind == newznab.ErrOutage, nf.RetryAfter
	}
	return errors.Is(err, virtualimport.ErrMountUnavailable) || errors.Is(err, virtualimport.ErrLibraryUnavailable), 0
}

// TV evidence pacing: each file is checked at most once per interval and only
// a few files per scheduler tick, so large season packs never burst reads
// through the virtual mount or requests to the media server.
const (
	tvEvidencePerTick      = 2
	tvEvidencePage         = 500
	tvReadEvidenceInterval = 30 * time.Second
	tvPlayEvidenceInterval = 2 * time.Minute
)

// ObserveTVEvidence advances imported television files through the same
// post-import evidence as movies: a bounded read through the library link,
// then measured, decoded playback progress the media server reports for the
// exact file. Playback is never inferred from indexing.
func (f *Flow) ObserveTVEvidence(ctx context.Context, now time.Time) error {
	if f.library == nil {
		return nil
	}
	f.evidenceMu.Lock()
	defer f.evidenceMu.Unlock()
	targets, err := f.store.TVFilesAwaitingEvidenceInRoot(ctx, f.scope(), f.evidenceCursor, tvEvidencePage)
	if err != nil {
		return err
	}
	if f.evidenceDue == nil {
		f.evidenceDue = map[string]time.Time{}
	}
	var errs []error
	checked, examined := 0, 0
	defer func() { f.evidenceCursor = nextEvidenceCursor(targets, examined, tvEvidencePage) }()
	for _, t := range targets {
		if checked >= tvEvidencePerTick || ctx.Err() != nil {
			break
		}
		examined++
		key := t.Asset + "|" + string(t.Need)
		if !f.library.Supports(t.Need) || now.Before(f.evidenceDue[key]) {
			continue
		}
		checked++
		interval := tvReadEvidenceInterval
		if t.Need == acquire.Decoded {
			interval = tvPlayEvidenceInterval
		}
		f.evidenceDue[key] = now.Add(interval)
		e, err := f.library.Observe(ctx, t.Asset, t.Need)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if e.Kind != t.Need || e.Asset != t.Asset {
			continue // not yet observed
		}
		if err := f.store.RecordTVFileEvidence(ctx, e, now); err != nil && !errors.Is(err, acquire.ErrTVEvidenceRejected) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// nextEvidenceCursor resumes after the last examined file. A page that was
// examined to its end and was short (the end of the awaiting set) wraps to
// the start, so every awaiting file is visited however large the library.
func nextEvidenceCursor(page []acquire.TVEvidenceTarget, examined, pageSize int) string {
	if examined == 0 || (examined == len(page) && len(page) < pageSize) {
		return ""
	}
	return page[examined-1].Asset
}

// packSearchLimit is the result count a pack-preferring season search asks
// for. A season search returns the season's single episodes as well as its
// packs; on a long season (39 episodes) a small page is filled by episodes
// and the pack is never seen. It is still one bounded indexer request and
// the Newznab client clamps it to the indexer's advertised maximum.
const packSearchLimit = 100

func tvSearchLimit(preferPack bool, episodeLimit int) int {
	if preferPack {
		return packSearchLimit
	}
	return episodeLimit
}

// seriesYear is the year of the earliest aired episode in the catalog, or 0.
func seriesYear(episodes []acquire.EpisodeView) int {
	year := 0
	for _, ep := range episodes {
		if len(ep.AirDate) < 4 {
			continue
		}
		if y, err := strconv.Atoi(ep.AirDate[:4]); err == nil && y > 1900 && (year == 0 || y < year) {
			year = y
		}
	}
	return year
}
