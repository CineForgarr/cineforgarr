package indexers

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/newznab"
	"github.com/cineforgarr/cineforgarr/next/internal/secrets"
)

// Redactor removes stored credential values from text before it leaves the
// process. *secrets.Vault implements it.
type Redactor interface{ Redact(string) string }

// Diagnosis is safe to show an operator: it never contains credentials,
// download URLs or provider response bodies.
type Diagnosis struct {
	Key          string                `json:"key"`
	Reachable    bool                  `json:"reachable"`
	Outcome      string                `json:"outcome"`
	Message      string                `json:"message"`
	Capabilities *newznab.Capabilities `json:"capabilities,omitempty"`
}

// DiagnoseIndexer performs one capability probe and classifies the result.
func (f Fixtures) DiagnoseIndexer(ctx context.Context, key string, r Redactor) Diagnosis {
	d := Diagnosis{Key: key}
	caps, err := f.TestConnection(ctx, key)
	if err == nil {
		d.Reachable, d.Outcome, d.Capabilities = true, "ok", &caps
		switch {
		case !caps.MovieSearch && !caps.TVSearch:
			d.Message = "reachable, but advertises neither movie nor TV search"
		default:
			d.Message = "reachable; capabilities recorded"
		}
		return d
	}
	var fault *newznab.Fault
	switch {
	case errors.As(err, &fault):
		d.Outcome = string(fault.Kind)
		switch fault.Kind {
		case newznab.ErrAuth:
			d.Message = "the indexer rejected the credential; replace it and clear the cooldown"
		case newznab.ErrRate:
			d.Message = "the indexer is rate limiting requests or the daily quota is spent"
		case newznab.ErrOutage:
			d.Message = "the indexer did not respond successfully"
		case newznab.ErrMalformed:
			d.Message = "the response was not a valid Newznab document"
		case newznab.ErrUnsupported:
			d.Message = "the indexer does not offer this function, or its API is disabled"
		default:
			d.Message = "the indexer cannot be used: " + string(fault.Kind)
		}
	default:
		d.Outcome = "configuration"
		d.Message = err.Error()
	}
	if r != nil {
		d.Message = r.Redact(d.Message)
	}
	d.Message = secrets.RedactQuery(d.Message)
	return d
}

type MediaKind string
type Usage uint8

const (
	Automatic Usage = iota
	Interactive
	Feed
)

func (f Fixtures) permitted(ctx context.Context, key string, mode Usage) (bool, error) {
	r, ok := f.Registry.(interface {
		IndexerUsage(context.Context, string) (acquire.IndexerUsage, error)
	})
	if !ok {
		return true, nil
	}
	u, err := r.IndexerUsage(ctx, key)
	if err != nil {
		return false, err
	}
	switch mode {
	case Automatic:
		return u.Automatic, nil
	case Interactive:
		return u.Interactive, nil
	case Feed:
		return u.Feed, nil
	default:
		return false, errors.New("invalid indexer usage")
	}
}

const (
	Movies     MediaKind = "movie"
	Television MediaKind = "tv"
)

// Sourced is one result attributed to the indexer that produced it.
type Sourced struct {
	Indexer  string
	Priority int
	Result   newznab.Result
}

type Skipped struct {
	Indexer string `json:"indexer"`
	Reason  string `json:"reason"`
}

type MultiResult struct {
	Results    []Sourced
	Skipped    []Skipped
	Failed     []Skipped
	Duplicates int
	// Answered counts indexers that returned a valid page (even an empty
	// one); CoolingUntil is the earliest end of a skipped indexer's
	// cooldown, zero when none was cooling.
	Answered     int
	CoolingUntil time.Time
	rateRetry    time.Duration
}

// EmptyFault explains a search that produced no usable result, so an
// indexer problem is never recorded as "no eligible release":
//
//   - any authentication or rate-limit failure is surfaced as before;
//   - when no indexer answered and at least one was searched, the search
//     did not happen: every other failure (outage, malformed page,
//     unsupported function, transport error) is an outage, which keeps the
//     ordinary budgeted retry rather than escalating a possibly transient
//     malformed page to intervention;
//   - when nothing was searched because every eligible indexer was cooling
//     down, the indexers are temporarily unavailable: an outage. The
//     cooldown's cause is not recorded (it may follow an outage, a rate
//     limit or an auth failure, which was surfaced when it happened), so it
//     is not called a rate limit. No RetryAfter is attached: an operator
//     who fixes the indexer and clears its cooldown must see the next
//     retry at the ordinary policy delay, not at the stale cooldown end.
//
// It returns nil when an indexer answered (the release is genuinely not
// there) or when no indexer is enabled for the media kind at all.
func (m MultiResult) EmptyFault(now time.Time) error {
	for _, kind := range []newznab.ErrorKind{newznab.ErrAuth, newznab.ErrRate} {
		for _, row := range m.Failed {
			if row.Reason == string(kind) {
				f := &newznab.Fault{Kind: kind}
				if kind == newznab.ErrRate {
					f.RetryAfter = m.rateRetry
				}
				return f
			}
		}
	}
	switch {
	case m.Answered > 0:
		return nil
	case len(m.Failed) > 0:
		return &newznab.Fault{Kind: newznab.ErrOutage}
	case !m.CoolingUntil.IsZero() && m.CoolingUntil.After(now):
		return &newznab.Fault{Kind: newznab.ErrOutage}
	}
	return nil
}

// Search queries at most six eligible indexers, in priority order
// (lower number first, then key). Cooling indexers are skipped without a
// request; one indexer's failure never hides another's results. Duplicates
// (same normalized title and size) keep the higher-priority copy.
func (f Fixtures) Search(ctx context.Context, kind MediaKind, req newznab.SearchRequest, now time.Time) (MultiResult, error) {
	return f.SearchFor(ctx, kind, req, now, Automatic)
}

func (f Fixtures) SearchFor(ctx context.Context, kind MediaKind, req newznab.SearchRequest, now time.Time, mode Usage) (MultiResult, error) {
	var out MultiResult
	if kind != Movies && kind != Television {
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
	seen := map[string]bool{}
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
		}
		if allowed, err := f.permitted(ctx, cfg.Key, mode); err != nil {
			return out, err
		} else if !allowed {
			out.Skipped = append(out.Skipped, Skipped{cfg.Key, "excluded by search usage policy"})
			continue
		}
		if until, err := f.Registry.IndexerCooldown(ctx, cfg.Key, now); err != nil {
			return out, err
		} else if !until.IsZero() {
			out.Skipped = append(out.Skipped, Skipped{cfg.Key, "cooling down until " + until.UTC().Format(time.RFC3339)})
			if out.CoolingUntil.IsZero() || until.Before(out.CoolingUntil) {
				out.CoolingUntil = until
			}
			continue
		}
		if err := ctx.Err(); err != nil {
			return out, err
		}
		if attempts == maxFanout {
			out.Skipped = append(out.Skipped, Skipped{cfg.Key, "search fan-out limit reached"})
			continue
		}
		attempts++
		var page newznab.Page
		if kind == Movies {
			page, err = f.SearchMoviePage(ctx, cfg.Key, req)
		} else {
			page, err = f.SearchTVPage(ctx, cfg.Key, req)
		}
		if err != nil {
			if ctx.Err() != nil {
				return out, ctx.Err()
			}
			out.Failed = append(out.Failed, Skipped{cfg.Key, failureReason(err)})
			var fault *newznab.Fault
			if errors.As(err, &fault) && fault.Kind == newznab.ErrRate && fault.RetryAfter > 0 &&
				(out.rateRetry == 0 || fault.RetryAfter < out.rateRetry) {
				out.rateRetry = fault.RetryAfter
			}
			continue
		}
		out.Answered++
		for _, r := range page.Results {
			k := dedupKey(r)
			if seen[k] {
				out.Duplicates++
				continue
			}
			seen[k] = true
			out.Results = append(out.Results, Sourced{Indexer: cfg.Key, Priority: cfg.Priority, Result: r})
		}
	}
	return out, nil
}

func failureReason(err error) string {
	var fault *newznab.Fault
	if errors.As(err, &fault) {
		return string(fault.Kind)
	}
	return secrets.RedactQuery(err.Error())
}

func dedupKey(r newznab.Result) string {
	var b strings.Builder
	space := false
	for _, c := range strings.ToLower(r.Title) {
		if unicode.IsLetter(c) || unicode.IsDigit(c) {
			if space && b.Len() > 0 {
				b.WriteByte(' ')
			}
			b.WriteRune(c)
			space = false
		} else {
			space = true
		}
	}
	// A same-title result carrying different identity evidence must reach
	// the selector; deduplication must not hide a valid match behind it.
	for _, key := range []string{"tmdbid", "tmdb", "imdbid", "imdb", "tvdbid", "tvdb"} {
		if v := strings.TrimSpace(r.Attributes[key]); v != "" {
			b.WriteString("|" + key + "=" + v)
		}
	}
	return b.String() + "|" + strconv.FormatInt(r.SizeBytes, 10)
}
