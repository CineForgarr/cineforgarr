package indexers

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/newznab"
)

// FeedPage is one indexer's recent-feed answer.
type FeedPage struct {
	Indexer string
	Results []newznab.Result
}

// RecentResult is a bounded recent-feed pass over the enabled indexers.
type RecentResult struct {
	Pages   []FeedPage
	Skipped []Skipped
	Failed  []Skipped
}

// Recent reads the newest items of the movie or TV feed from at most six
// eligible indexers, in priority order, with the same gates as Search:
// disabled indexers, indexers not enabled for the media kind and cooling
// indexers are skipped without a request, every request is charged to the
// indexer's daily ledger, and one indexer's failure never hides another's
// answer. It never fetches an NZB.
//
// passesPerDay is how many feed passes run per day. An indexer is read only
// when the feed's worst-case use (one request per enabled media kind per
// pass) stays within a quarter of its configured daily request limit, so
// feed reading can never crowd out searches. Setting that limit to the
// provider's verified allowance is what makes live feed sync safe.
func (f Fixtures) Recent(ctx context.Context, kind MediaKind, limit, passesPerDay int, now time.Time) (RecentResult, error) {
	var out RecentResult
	mode := map[MediaKind]string{Movies: "movie", Television: "tvsearch"}[kind]
	if mode == "" {
		return out, errors.New("unknown media kind")
	}
	if f.Registry == nil {
		return out, errors.New("fixture registry is required")
	}
	all, err := f.Registry.Indexers(ctx)
	if err != nil {
		return out, err
	}
	slices.SortStableFunc(all, func(a, b acquire.IndexerConfig) int {
		if a.Priority != b.Priority {
			return a.Priority - b.Priority
		}
		return strings.Compare(a.Key, b.Key)
	})
	const maxFanout = 6
	attempts := 0
	for _, cfg := range all {
		switch {
		case !cfg.Enabled:
			out.Skipped = append(out.Skipped, Skipped{cfg.Key, "disabled"})
			continue
		case kind == Movies && !cfg.MovieSearch, kind == Television && !cfg.TVSearch:
			out.Skipped = append(out.Skipped, Skipped{cfg.Key, "not enabled for " + string(kind)})
			continue
		case FeedRequestsPerDay(cfg, passesPerDay)*4 > cfg.DailyLimit:
			out.Skipped = append(out.Skipped, Skipped{cfg.Key, "feed would use more than a quarter of the daily request limit"})
			continue
		}
		if allowed, err := f.permitted(ctx, cfg.Key, Feed); err != nil {
			return out, err
		} else if !allowed {
			out.Skipped = append(out.Skipped, Skipped{cfg.Key, "excluded by feed usage policy"})
			continue
		}
		if until, err := f.Registry.IndexerCooldown(ctx, cfg.Key, now); err != nil {
			return out, err
		} else if !until.IsZero() {
			out.Skipped = append(out.Skipped, Skipped{cfg.Key, "cooling down until " + until.UTC().Format(time.RFC3339)})
			continue
		}
		if err := ctx.Err(); err != nil {
			return out, err
		}
		if attempts == maxFanout {
			out.Skipped = append(out.Skipped, Skipped{cfg.Key, "feed fan-out limit reached"})
			continue
		}
		attempts++
		c, closeClient, err := f.client(ctx, cfg.Key, false)
		if err != nil {
			out.Failed = append(out.Failed, Skipped{cfg.Key, failureReason(err)})
			continue
		}
		page, err := c.RecentPage(ctx, mode, strings.Join(cfg.Categories, ","), limit)
		closeClient()
		if err != nil {
			if ctx.Err() != nil {
				return out, ctx.Err()
			}
			out.Failed = append(out.Failed, Skipped{cfg.Key, failureReason(err)})
			continue
		}
		out.Pages = append(out.Pages, FeedPage{Indexer: cfg.Key, Results: page.Results})
	}
	return out, nil
}

// FeedRequestsPerDay is the worst-case number of feed requests one indexer
// receives per day at passesPerDay.
func FeedRequestsPerDay(cfg acquire.IndexerConfig, passesPerDay int) int {
	kinds := 0
	if cfg.MovieSearch {
		kinds++
	}
	if cfg.TVSearch {
		kinds++
	}
	return kinds * max(passesPerDay, 0)
}
