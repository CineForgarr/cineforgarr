package operatorflow

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/indexers"
	"github.com/cineforgarr/cineforgarr/next/internal/movies"
	"github.com/cineforgarr/cineforgarr/next/internal/scheduler"
	"github.com/cineforgarr/cineforgarr/next/internal/search"
	"github.com/cineforgarr/cineforgarr/next/internal/television"
)

// UpgradeHandler is a bounded read/transaction handoff. Submission remains
// with the normal acquisition worker, which also performs quality evidence
// and replacement verification before switching the publication.
func (f *Flow) UpgradeHandler(ctx context.Context, task scheduler.Task) scheduler.Outcome {
	if !f.SupportsUpgrades() || task.Library != f.root {
		return scheduler.Outcome{Result: scheduler.PermanentFailure, Detail: "upgrade capability is unavailable for this root"}
	}
	now := time.Now()
	if !f.StorageHealthy() {
		return scheduler.Outcome{Result: scheduler.Deferred, Until: now.Add(time.Minute), Detail: "storage source unavailable"}
	}
	if strings.HasPrefix(task.Subject, "tv:") {
		if subject, ok := strings.CutSuffix(task.Subject, ":pack"); ok {
			return f.seasonUpgrade(ctx, subject, now)
		}
		return f.episodeUpgrade(ctx, task, now)
	}
	raw, ok := strings.CutPrefix(task.Subject, "movie:")
	id, err := strconv.ParseInt(raw, 10, 64)
	if !ok || err != nil || !movies.ValidTMDBID(id) {
		return scheduler.Outcome{Result: scheduler.PermanentFailure, Detail: "invalid upgrade subject"}
	}
	offers, err := f.movieOffersFor(ctx, id, indexers.Automatic)
	if err != nil {
		var fault *acquire.Fault
		if errors.As(err, &fault) && fault.RetryAfter > 0 {
			return scheduler.Outcome{Result: scheduler.Deferred, Until: time.Now().Add(fault.RetryAfter), Detail: "waiting for indexer cooldown"}
		}
		return scheduler.Outcome{Result: scheduler.Retry, Detail: "upgrade candidates unavailable"}
	}
	for _, offered := range offers.Ranked {
		plan, err := f.store.PlanMovieUpgrade(ctx, id, offered.Candidate, now)
		if err != nil {
			return scheduler.Outcome{Result: scheduler.Retry, Detail: "could not check upgrade policy"}
		}
		if !plan.Eligible {
			continue
		}
		ref, err := f.refs.Ref(ctx, "m", id, 0, offered.ID)
		if err != nil {
			return scheduler.Outcome{Result: scheduler.Retry, Detail: "could not protect upgrade reference"}
		}
		_, err = f.store.RequestMovieUpgrade(ctx, id, offered.Candidate, ref, now)
		switch {
		case err == nil:
			return scheduler.Outcome{Result: scheduler.Succeeded, Detail: "verified-replacement intent recorded"}
		case errors.Is(err, acquire.ErrReleaseCooldown):
			continue
		case errors.Is(err, acquire.ErrMovieNotEligible), errors.Is(err, acquire.ErrMovieJobActive):
			return scheduler.Outcome{Result: scheduler.Succeeded, Detail: "upgrade is no longer eligible"}
		default:
			return scheduler.Outcome{Result: scheduler.Retry, Detail: "could not record upgrade intent"}
		}
	}
	return scheduler.Outcome{Result: scheduler.Succeeded, Detail: "no better release meets the upgrade policy"}
}

func (f *Flow) seasonUpgrade(ctx context.Context, subject string, now time.Time) scheduler.Outcome {
	done := scheduler.Outcome{Result: scheduler.Succeeded, Detail: "no eligible full-coverage season replacement"}
	retry := scheduler.Outcome{Result: scheduler.Retry, Detail: "could not plan season replacement"}
	match := tvSubject.FindStringSubmatch(subject)
	if len(match) != 3 {
		return scheduler.Outcome{Result: scheduler.PermanentFailure, Detail: "invalid season upgrade subject"}
	}
	id, _ := strconv.ParseInt(match[1], 10, 64)
	season, _ := strconv.Atoi(match[2])
	if season == 0 {
		return done
	}
	pending, intervention, err := f.store.OperatorTVSeasonState(ctx, id, season)
	if err != nil {
		return retry
	}
	if intervention {
		return scheduler.Outcome{Result: scheduler.NeedsIntervention, Detail: "an earlier season acquisition needs review"}
	}
	if pending {
		return scheduler.Outcome{Result: scheduler.Deferred, Until: now.Add(time.Minute), Detail: "season already has acquisition work"}
	}
	detail, err := f.store.SeriesDetail(ctx, id, now)
	if err != nil || detail.Root != f.root {
		return retry
	}
	states, err := f.store.SeasonStates(ctx, id, season, now)
	if err != nil {
		return retry
	}
	plan := television.PlanSeason(states, television.SeasonOptions{})
	if plan.Purpose != "upgrade" || plan.Strategy != television.StrategyPack {
		return done
	}
	wanted := map[int]int64{}
	targets := map[int64]bool{}
	for _, id := range plan.Targets {
		targets[id] = true
	}
	for _, ep := range detail.Episodes {
		if ep.Season == season && targets[ep.ID] {
			wanted[ep.Episode] = ep.ID
		}
	}
	title, tvdb, err := f.seriesIdentity(ctx, id, detail.Title)
	if err != nil {
		return retry
	}
	p, err := f.store.Profile(ctx, detail.Profile)
	if err != nil {
		return retry
	}
	out, err := search.PreviewTV(ctx, searchIndex{f.indexers, f.book}, search.TVRequest{
		SeriesTitle: title, TVDBID: tvdb, Season: season, Wanted: wanted, PreferPack: true, Limit: packSearchLimit, Year: seriesYear(detail.Episodes),
	}, p.Selection)
	if err != nil {
		var fault *acquire.Fault
		if errors.As(err, &fault) && fault.RetryAfter > 0 {
			return scheduler.Outcome{Result: scheduler.Deferred, Until: now.Add(fault.RetryAfter), Detail: "waiting for indexer cooldown"}
		}
		return retry
	}
	for _, candidate := range out.Ranked {
		if !candidate.TV.Pack {
			continue
		}
		ref, err := f.refs.Ref(ctx, "t", id, 0, candidate.ID)
		if err != nil {
			return retry
		}
		_, err = f.store.ReserveOperatorTVPackUpgrade(ctx, id, season, plan.Targets, candidate.Candidate, ref, now)
		switch {
		case err == nil:
			return scheduler.Outcome{Result: scheduler.Succeeded, Detail: "season replacement intent recorded"}
		case errors.Is(err, acquire.ErrReleaseCooldown), errors.Is(err, acquire.ErrEpisodeIneligible):
			continue
		case errors.Is(err, acquire.ErrBatchActive), errors.Is(err, acquire.ErrStorageIncident):
			return scheduler.Outcome{Result: scheduler.Deferred, Until: now.Add(time.Minute), Detail: "season unavailable for replacement"}
		default:
			return retry
		}
	}
	return done
}

var episodeUpgradeSubject = regexp.MustCompile(`^tv:([1-9][0-9]{0,9}):s([0-9]{2,3}):e([0-9]{2,4})$`)

func (f *Flow) episodeUpgrade(ctx context.Context, task scheduler.Task, now time.Time) scheduler.Outcome {
	notWanted := scheduler.Outcome{Result: scheduler.Succeeded, Detail: "no better eligible singleton episode release"}
	retry := scheduler.Outcome{Result: scheduler.Retry, Detail: "could not plan episode upgrade"}
	held := scheduler.Outcome{Result: scheduler.Deferred, Until: now.Add(time.Minute), Detail: "season already has acquisition work"}
	parts := episodeUpgradeSubject.FindStringSubmatch(task.Subject)
	if len(parts) != 4 {
		return scheduler.Outcome{Result: scheduler.PermanentFailure, Detail: "invalid episode upgrade subject"}
	}
	id, _ := strconv.ParseInt(parts[1], 10, 64)
	season, _ := strconv.Atoi(parts[2])
	number, _ := strconv.Atoi(parts[3])
	detail, err := f.store.SeriesDetail(ctx, id, now)
	if err != nil || detail.Root != f.root {
		return retry
	}
	pending, intervention, err := f.store.OperatorTVSeasonState(ctx, id, season)
	if err != nil {
		return retry
	}
	if pending || intervention {
		return held
	}
	var episode int64
	for _, ep := range detail.Episodes {
		if ep.Season == season && ep.Episode == number {
			episode = ep.ID
			break
		}
	}
	if episode == 0 {
		return notWanted
	}
	states, err := f.store.SeasonStates(ctx, id, season, now)
	if err != nil {
		return retry
	}
	eligible := false
	for _, state := range states {
		if state.ID == episode {
			eligible = state.UpgradeEligible && !state.Claimed
			break
		}
	}
	if !eligible {
		return notWanted
	}
	title, tvdb, err := f.seriesIdentity(ctx, id, detail.Title)
	if err != nil {
		return retry
	}
	p, err := f.store.Profile(ctx, detail.Profile)
	if err != nil {
		return retry
	}
	out, err := search.PreviewTV(ctx, searchIndex{f.indexers, f.book}, search.TVRequest{SeriesTitle: title, TVDBID: tvdb, Season: season,
		Episode: &number, Wanted: map[int]int64{number: episode}, Limit: 10, Year: seriesYear(detail.Episodes)}, p.Selection)
	if err != nil {
		var fault *acquire.Fault
		if errors.As(err, &fault) && fault.RetryAfter > 0 {
			return scheduler.Outcome{Result: scheduler.Deferred, Until: time.Now().Add(fault.RetryAfter), Detail: "waiting for indexer cooldown"}
		}
		return retry
	}
	for _, candidate := range out.Ranked {
		ref, err := f.refs.Ref(ctx, "t", id, number, candidate.ID)
		if err != nil {
			return retry
		}
		_, err = f.store.ReserveOperatorTVUpgrade(ctx, id, season, episode, candidate.Candidate, ref, now)
		switch {
		case err == nil:
			return scheduler.Outcome{Result: scheduler.Succeeded, Detail: "singleton episode replacement intent recorded"}
		case errors.Is(err, acquire.ErrReleaseCooldown), errors.Is(err, acquire.ErrEpisodeIneligible):
			continue
		case errors.Is(err, acquire.ErrBatchActive), errors.Is(err, acquire.ErrStorageIncident):
			return held
		default:
			return retry
		}
	}
	return notWanted
}
