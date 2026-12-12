package scheduler

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Handler performs one task. It must be idempotent for its subject and must
// report NeedsIntervention, not Retry, when an external write's outcome is
// unknown.
type Handler func(context.Context, Task) Outcome

type TickReport struct {
	Dispatched int            `json:"dispatched"`
	Results    map[Result]int `json:"results"`
}

// RunOnce leases what policy allows at now and runs the handlers in order.
// A task without a handler is deferred for an hour rather than failed, so
// deploying a kind before its handler does not burn attempts.
func (s *Store) RunOnce(ctx context.Context, cond Conditions, now time.Time, handlers map[string]Handler) (TickReport, error) {
	rep := TickReport{Results: map[Result]int{}}
	leases, err := s.Lease(ctx, cond, now)
	if err != nil {
		return rep, err
	}
	var errs []error
	for _, l := range leases {
		rep.Dispatched++
		o := Outcome{Result: Deferred, Until: now.Add(time.Hour), Detail: "no handler registered for kind"}
		if h, ok := handlers[l.Task.Kind]; ok {
			o = safely(ctx, h, l.Task)
		}
		if err := s.Complete(ctx, l, o, now); err != nil {
			errs = append(errs, fmt.Errorf("task %d: %w", l.Task.ID, err))
			continue
		}
		rep.Results[o.Result]++
	}
	return rep, errors.Join(errs...)
}

func safely(ctx context.Context, h Handler, t Task) (o Outcome) {
	defer func() {
		if r := recover(); r != nil {
			result := Retry
			if t.ExternalWrite {
				result = NeedsIntervention
			}
			o = Outcome{Result: result, Detail: "handler panicked"}
		}
	}()
	return h(ctx, t)
}
