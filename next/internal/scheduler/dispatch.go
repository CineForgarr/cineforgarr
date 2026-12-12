package scheduler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"
)

// Pressure describes host conditions supplied by infrastructure monitoring.
type Pressure int

const (
	PressureNormal Pressure = iota
	// PressureElevated halves concurrency and admits only high-priority work.
	PressureElevated
	// PressureCritical admits only essential kinds, one at a time.
	PressureCritical
)

type Conditions struct {
	Pressure Pressure `json:"pressure"`
	// Playback is true while a stream is active; it is treated as at least
	// elevated pressure so background work yields.
	Playback bool `json:"playback"`
}

func (c Conditions) level() Pressure {
	if c.Playback && c.Pressure < PressureElevated {
		return PressureElevated
	}
	return c.Pressure
}

// Lease is permission to run one task until Until. Token must be presented
// on completion.
type Lease struct {
	Task  Task      `json:"task"`
	Token string    `json:"-"`
	Until time.Time `json:"until"`
}

// Explanation states why a queued task would or would not dispatch now.
type Explanation struct {
	TaskID            int64     `json:"task_id"`
	Kind              string    `json:"kind"`
	Subject           string    `json:"subject"`
	EffectivePriority int       `json:"effective_priority"`
	Position          int       `json:"position"`
	Eligible          bool      `json:"eligible"`
	Reason            string    `json:"reason"`
	NotBefore         time.Time `json:"not_before,omitzero"`
}

type plan struct {
	policy      Policy
	pauses      map[string]string
	cond        Conditions
	now         time.Time
	running     int
	kindRunning map[string]int
	budgetUsed  []int
	libraryLoad map[string]int
	essentialOn int
}

func (p *plan) capacity() int {
	switch p.cond.level() {
	case PressureCritical:
		return 1
	case PressureElevated:
		return max(1, p.policy.MaxConcurrent/2)
	}
	return p.policy.MaxConcurrent
}

func matches(b Budget, t Task) bool {
	switch b.Scope {
	case ScopeGlobal:
		return true
	case ScopeKind:
		return t.Kind == b.Key
	case ScopeLibrary:
		return t.Library == b.Key
	case ScopeRule:
		return t.Rule == b.Key
	case ScopeIndexer:
		return t.Indexer == b.Key
	}
	return false
}

// block returns "" when t may dispatch now, otherwise a reason code and,
// when known, the earliest time the reason clears.
func (p *plan) block(t Task) (string, time.Time) {
	if r, ok := p.pauses["global"]; ok {
		return "paused: " + r, time.Time{}
	}
	if r, ok := p.pauses["kind:"+t.Kind]; ok {
		return "kind paused: " + r, time.Time{}
	}
	if r, ok := p.pauses["origin:"+t.Origin]; ok {
		return "origin paused: " + r, time.Time{}
	}
	if t.Library != "" {
		if r, ok := p.pauses["library:"+t.Library]; ok {
			return "library paused: " + r, time.Time{}
		}
	}
	if t.DueAt > p.now.UnixMilli() {
		reason := "not_due"
		if t.Attempts > 0 {
			reason = "retry_backoff"
		}
		return reason, time.UnixMilli(t.DueAt).UTC()
	}
	if open, next := p.policy.windowOpen(t.Kind, p.now); !open {
		return "outside_window", next
	}
	level := p.cond.level()
	essential := slices.Contains(p.policy.Essential, t.Kind)
	if level == PressureCritical && !essential {
		return "pressure_critical", time.Time{}
	}
	if level == PressureElevated && !essential && p.policy.effectivePriority(t.Priority, time.UnixMilli(t.CreatedAt), p.now) < p.policy.ElevatedMinPriority {
		return "pressure_elevated_low_priority", time.Time{}
	}
	if p.running >= p.capacity() {
		return "concurrency_global", time.Time{}
	}
	if n, ok := p.policy.KindConcurrent[t.Kind]; ok && p.kindRunning[t.Kind] >= n {
		return "concurrency_kind", time.Time{}
	}
	for i, b := range p.policy.Budgets {
		if matches(b, t) && p.budgetUsed[i] >= b.Limit {
			key := string(b.Scope)
			if b.Key != "" {
				key += ":" + b.Key
			}
			return "budget_exhausted " + key, time.Time{}
		}
	}
	return "", time.Time{}
}

func (p *plan) take(t Task) {
	p.running++
	p.kindRunning[t.Kind]++
	for i, b := range p.policy.Budgets {
		if matches(b, t) {
			p.budgetUsed[i]++
		}
	}
	p.libraryLoad[t.Library]++
}

func (p *plan) less(a, b Task) int {
	ea := p.policy.effectivePriority(a.Priority, time.UnixMilli(a.CreatedAt), p.now)
	eb := p.policy.effectivePriority(b.Priority, time.UnixMilli(b.CreatedAt), p.now)
	switch {
	case ea != eb:
		return eb - ea
	case p.libraryLoad[a.Library] != p.libraryLoad[b.Library]:
		return p.libraryLoad[a.Library] - p.libraryLoad[b.Library]
	case a.CreatedAt != b.CreatedAt:
		if a.CreatedAt < b.CreatedAt {
			return -1
		}
		return 1
	}
	return int(a.ID - b.ID)
}

type querier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func buildPlan(ctx context.Context, q querier, cond Conditions, now time.Time) (*plan, []Task, error) {
	pol, err := loadPolicy(ctx, q)
	if err != nil {
		return nil, nil, err
	}
	ps, err := pauses(ctx, q)
	if err != nil {
		return nil, nil, err
	}
	p := &plan{policy: pol, pauses: ps, cond: cond, now: now, kindRunning: map[string]int{}, libraryLoad: map[string]int{},
		budgetUsed: make([]int, len(pol.Budgets))}
	rows, err := q.QueryContext(ctx, "SELECT "+taskFields+" FROM tasks WHERE state IN ('queued','leased') ORDER BY id LIMIT 20000")
	if err != nil {
		return nil, nil, err
	}
	var queued []Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			rows.Close()
			return nil, nil, err
		}
		if t.State == Leased {
			p.running++
			p.kindRunning[t.Kind]++
		} else {
			queued = append(queued, t)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	var longest time.Duration = pol.FairnessWindow
	for _, b := range pol.Budgets {
		longest = max(longest, b.Window)
	}
	rows, err = q.QueryContext(ctx, "SELECT kind,library,rule,indexer,at FROM dispatches WHERE at>? AND at<=?",
		now.Add(-longest).UnixMilli(), now.UnixMilli())
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var t Task
		var at int64
		if err := rows.Scan(&t.Kind, &t.Library, &t.Rule, &t.Indexer, &at); err != nil {
			return nil, nil, err
		}
		for i, b := range pol.Budgets {
			if at > now.Add(-b.Window).UnixMilli() && matches(b, t) {
				p.budgetUsed[i]++
			}
		}
		if at > now.Add(-pol.FairnessWindow).UnixMilli() {
			p.libraryLoad[t.Library]++
		}
	}
	return p, queued, rows.Err()
}

// recoverLeases returns expired leases to the queue. Work that may have
// performed an external write is never replayed: it requires intervention.
func recoverLeases(ctx context.Context, tx *sql.Tx, now time.Time) error {
	if _, err := tx.ExecContext(ctx, `UPDATE tasks SET state='requires_intervention', last_outcome='lease_expired',
		detail='lease expired while an external write may have been in progress; outcome unknown', lease_token=NULL, lease_until=NULL, updated_at=?
		WHERE state='leased' AND lease_until<=? AND external_write=1`, now.UnixMilli(), now.UnixMilli()); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE tasks SET state='queued', last_outcome='lease_expired', due_at=?, lease_token=NULL, lease_until=NULL, updated_at=?
		WHERE state='leased' AND lease_until<=? AND external_write=0`, now.UnixMilli(), now.UnixMilli(), now.UnixMilli())
	return err
}

// Lease dispatches as many tasks as policy and conditions allow, best first.
func (s *Store) Lease(ctx context.Context, cond Conditions, now time.Time) ([]Lease, error) {
	var out []Lease
	err := s.tx(ctx, func(tx *sql.Tx) error {
		out = nil
		if err := recoverLeases(ctx, tx, now); err != nil {
			return err
		}
		p, queued, err := buildPlan(ctx, tx, cond, now)
		if err != nil {
			return err
		}
		for {
			best := p.pick(queued)
			if best < 0 {
				return nil
			}
			t := queued[best]
			queued = slices.Delete(queued, best, best+1)
			tok := token()
			until := now.Add(p.policy.LeaseTTL)
			if _, err := tx.ExecContext(ctx, `UPDATE tasks SET state='leased', attempts=attempts+1, lease_token=?, lease_until=?, updated_at=? WHERE id=? AND state='queued'`,
				tok, until.UnixMilli(), now.UnixMilli(), t.ID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "INSERT INTO dispatches(task,kind,library,rule,indexer,at) VALUES(?,?,?,?,?,?)",
				t.ID, t.Kind, t.Library, t.Rule, t.Indexer, now.UnixMilli()); err != nil {
				return err
			}
			p.take(t)
			t.State, t.Attempts = Leased, t.Attempts+1
			out = append(out, Lease{Task: t, Token: tok, Until: until})
		}
	})
	return out, err
}

type Result string

const (
	// Succeeded finishes the task.
	Succeeded Result = "succeeded"
	// Retry backs off exponentially; after MaxAttempts the task fails.
	Retry Result = "retry"
	// Deferred reschedules without consuming an attempt (for example an
	// indexer cooldown or an open storage incident).
	Deferred Result = "deferred"
	// PermanentFailure stops the task.
	PermanentFailure Result = "failed"
	// NeedsIntervention stops the task and blocks the subject until an
	// operator resolves it.
	NeedsIntervention Result = "requires_intervention"
)

type Outcome struct {
	Result Result
	// Until is the earliest retry time for Deferred, and a lower bound for Retry.
	Until  time.Time
	Detail string
}

func (s *Store) Complete(ctx context.Context, l Lease, o Outcome, now time.Time) error {
	if len(o.Detail) > 500 {
		o.Detail = o.Detail[:500]
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		var attempts int
		err := tx.QueryRowContext(ctx, "SELECT attempts FROM tasks WHERE id=? AND state='leased' AND lease_token=?", l.Task.ID, l.Token).Scan(&attempts)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrStaleLease
		}
		if err != nil {
			return err
		}
		pol, err := loadPolicy(ctx, tx)
		if err != nil {
			return err
		}
		state, due := Done, now
		switch o.Result {
		case Succeeded:
		case Retry:
			if attempts >= pol.MaxAttempts {
				state = Failed
				o.Detail = fmt.Sprintf("gave up after %d attempts: %s", attempts, o.Detail)
				break
			}
			state, due = Queued, now.Add(pol.backoff(attempts))
			if o.Until.After(due) {
				due = o.Until
			}
		case Deferred:
			if !o.Until.After(now) {
				return errors.New("deferred outcome needs a future time")
			}
			state, due = Queued, o.Until
			attempts--
		case PermanentFailure:
			state = Failed
		case NeedsIntervention:
			state = Intervention
		default:
			return errors.New("unknown outcome")
		}
		_, err = tx.ExecContext(ctx, `UPDATE tasks SET state=?, due_at=?, attempts=?, last_outcome=?, detail=?, lease_token=NULL, lease_until=NULL, updated_at=? WHERE id=?`,
			state, due.UnixMilli(), attempts, string(o.Result), o.Detail, now.UnixMilli(), l.Task.ID)
		return err
	})
}

// Explain evaluates every queued task without leasing. Tasks that would
// dispatch now come first in the exact order Lease would choose them; the
// rest follow in priority order with the reason they are held.
func (s *Store) Explain(ctx context.Context, cond Conditions, now time.Time) ([]Explanation, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	p, queued, err := buildPlan(ctx, tx, cond, now)
	if err != nil {
		return nil, err
	}
	explain := func(t Task) Explanation {
		return Explanation{TaskID: t.ID, Kind: t.Kind, Subject: t.Subject,
			EffectivePriority: p.policy.effectivePriority(t.Priority, time.UnixMilli(t.CreatedAt), now)}
	}
	var out []Explanation
	for {
		best := p.pick(queued)
		if best < 0 {
			break
		}
		e := explain(queued[best])
		e.Eligible, e.Reason = true, "dispatches now"
		p.take(queued[best])
		queued = slices.Delete(queued, best, best+1)
		out = append(out, e)
	}
	slices.SortStableFunc(queued, p.less)
	for _, t := range queued {
		e := explain(t)
		e.Reason, e.NotBefore = p.block(t)
		out = append(out, e)
	}
	for i := range out {
		out[i].Position = i + 1
	}
	return out, nil
}

// pick returns the index of the best dispatchable task, or -1.
func (p *plan) pick(queued []Task) int {
	best := -1
	for i, t := range queued {
		if reason, _ := p.block(t); reason != "" {
			continue
		}
		if best < 0 || p.less(t, queued[best]) < 0 {
			best = i
		}
	}
	return best
}
