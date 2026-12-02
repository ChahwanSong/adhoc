package flow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/ChahwanSong/adhoc/internal/store"
)

// This file holds the flow's cost and liveness ledger (flows.spend_json)
// and its budget. Every claude call of a flow (planner, workers,
// reviewers, resolvers, reporter) is accounted when it ends, from its
// result: the cost claude reports and the tokens of its usage. claude
// reports a session's total_cost_usd cumulatively (a --resume includes
// the earlier runs of the session) but its usage per invocation, so a
// session's cost counts only what it added since the last result seen
// for it. A run stopped before its result event (a stall, a timeout, a
// cancel) counts the tokens of the assistant messages it printed and an
// estimated cost (estimateUSD; Spend.EstimatedUSD): claude reports the
// session's cost only in a result. While workers run, the usage their
// assistant messages report counts toward both ceilings too (the cost
// estimated the same way), so a ceiling can be reached during a long
// worker (Options.BudgetHard then stops it). The usage of a message is
// reported as it starts streaming, so its output tokens are mostly
// counted only when the call ends.
//
// With a USD ceiling every claude call also gets --max-budget-usd, and
// that cap is reserved out of the ceiling while the call runs
// (reserveBudget): a call gets a share of what is neither spent nor
// reserved by the calls in flight, so the caps of the calls running at
// once never add up to more than the ceiling. claude checks its cap after
// each turn, so the flow as a whole overshoots its ceiling by at most one
// turn per call running at the time, even when nothing else stops it. A
// call that reached its share while the flow still has budget left goes
// on in its session with a new share (errShareSpent, runWithRetry); one
// that reached all that was left exhausts the budget.

// maxLiveEvents caps Spend.Events (the newest are kept).
const maxLiveEvents = 20

// Spend is what a flow's claude calls consumed over all its runs, and the
// liveness events of its workers (flows.spend_json).
type Spend struct {
	CostUSD float64 `json:"costUsd,omitempty"`
	Usage   Usage   `json:"usage,omitzero"`
	// Calls counts the claude calls accounted.
	Calls int `json:"calls,omitempty"`
	// Sessions is what each persistent claude session was charged so far:
	// the last total_cost_usd seen for it, plus the estimates of its runs
	// stopped since (a later result's total counts only beyond that).
	Sessions map[string]float64 `json:"sessions,omitempty"`
	// EstimatedUSD is the part of CostUSD estimated for runs that ended
	// without a result (estimateUSD).
	EstimatedUSD float64 `json:"estimatedUsd,omitempty"`
	// PricedTokens counts the tokens of the calls whose result reported a
	// cost, UnpricedCalls the results that reported none (a gateway
	// without prices): estimateUSD prices tokens from them.
	PricedTokens  int64 `json:"pricedTokens,omitempty"`
	UnpricedCalls int   `json:"unpricedCalls,omitempty"`
	// Stalls and Timeouts count the workers stopped for printing nothing
	// for StallTimeout or running past WorkerTimeout (each restart and
	// each final failure counts); Events are the latest of them.
	Stalls   int         `json:"stalls,omitempty"`
	Timeouts int         `json:"timeouts,omitempty"`
	Events   []LiveEvent `json:"events,omitempty"`
}

// LiveEvent is one worker stopped by the liveness watchdog.
type LiveEvent struct {
	At    time.Time `json:"at"`
	Task  string    `json:"task,omitempty"` // "" for the planner and the reporter
	Stage string    `json:"stage"`
	Kind  string    `json:"kind"` // EventStalled | EventTimeout
	// Restart is the restart that followed (1..StallRetries), 0 when the
	// task failed instead.
	Restart int    `json:"restart,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

// Tokens is every token the flow's calls used.
func (s Spend) Tokens() int64 { return s.Usage.Tokens() }

// Unpriced reports whether the flow's calls ran but none reported a cost:
// a gateway without prices for its models (e.g. glm-5.3). A USD budget
// then never fills (estimateUSD has no price to go by); only a token
// budget stops the flow.
func (s Spend) Unpriced() bool { return s.PricedTokens == 0 && s.UnpricedCalls > 0 }

// UnpricedNote is SpendText's remark on a USD budget a flow cannot reach
// (Spend.Unpriced).
const UnpricedNote = "no cost reported: USD budget not enforced, use a token budget"

// DecodeSpend parses flows.spend_json ("" or invalid = zero Spend).
func DecodeSpend(text string) Spend {
	var s Spend
	if strings.TrimSpace(text) != "" {
		_ = json.Unmarshal([]byte(text), &s)
	}
	return s
}

// JSON encodes s for flows.spend_json.
func (s Spend) JSON() string {
	b, err := json.Marshal(s)
	if err != nil {
		return ""
	}
	return string(b)
}

// Budgeted reports whether o sets a ceiling.
func (o Options) Budgeted() bool { return o.BudgetUSD > 0 || o.BudgetTokens > 0 }

// BudgetReached says which of o's ceilings spend s has reached ("" =
// none), counting extra tokens and extraUSD on top of s (the running
// workers' so far).
func BudgetReached(o Options, s Spend, extra int64, extraUSD float64) string {
	var hit []string
	if c := s.CostUSD + extraUSD; o.BudgetUSD > 0 && c >= o.BudgetUSD {
		hit = append(hit, fmt.Sprintf("spent %s of the %s budget", FormatUSD(c), FormatUSD(o.BudgetUSD)))
	}
	if t := s.Tokens() + extra; o.BudgetTokens > 0 && t >= o.BudgetTokens {
		hit = append(hit, fmt.Sprintf("used %s of the %s token budget", FormatTokens(t), FormatTokens(o.BudgetTokens)))
	}
	return strings.Join(hit, " and ")
}

// SpendText is a one-line account of s against o's budget, e.g. "$0.4120
// of $1.00, 182.4k of 500k tokens".
func SpendText(o Options, s Spend) string {
	cost := FormatUSD(s.CostUSD)
	if o.BudgetUSD > 0 {
		cost += " of " + FormatUSD(o.BudgetUSD)
	}
	if s.EstimatedUSD > 0 {
		cost += " (" + FormatUSD(s.EstimatedUSD) + " estimated)"
	}
	if o.BudgetUSD > 0 && s.Unpriced() {
		cost += " (" + UnpricedNote + ")"
	}
	tokens := FormatTokens(s.Tokens())
	if o.BudgetTokens > 0 {
		tokens += " of " + FormatTokens(o.BudgetTokens)
	}
	return cost + ", " + tokens + " tokens"
}

// ViewSpend rebuilds, for SpendText, the Spend a flow view summarizes:
// its cost, its tokens and whether no call reported a cost.
func ViewSpend(costUSD float64, tokens int64, unpriced bool) Spend {
	s := Spend{CostUSD: costUSD, Usage: Usage{Input: tokens}}
	if unpriced {
		s.UnpricedCalls = 1
	}
	return s
}

// FormatUSD formats a cost: "$1.25", "$0.0412".
func FormatUSD(v float64) string {
	if v >= 1 || v == 0 {
		return fmt.Sprintf("$%.2f", v)
	}
	return fmt.Sprintf("$%.4f", v)
}

// FormatTokens formats a token count: "950", "182.4k", "3.2M".
func FormatTokens(n int64) string {
	switch {
	case n < 1000:
		return strconv.FormatInt(n, 10)
	case n < 1_000_000:
		return trimZero(fmt.Sprintf("%.1f", float64(n)/1e3)) + "k"
	}
	return trimZero(fmt.Sprintf("%.1f", float64(n)/1e6)) + "M"
}

func trimZero(s string) string { return strings.TrimSuffix(s, ".0") }

// errBudgetStop is why a claude call did not start (or, under
// Options.BudgetHard, was stopped): the flow's budget is exhausted. Its
// task keeps its state for a resume with a higher budget.
var errBudgetStop = errors.New("the flow's budget is exhausted")

// Default prices (USD per million tokens) of estimateUSD before any call
// of the flow reported a cost: deliberately on the high side of current
// models, so an estimate rather overstates what a stopped run cost.
const (
	defaultInputPerM         = 5.0
	defaultOutputPerM        = 25.0
	defaultCacheCreationPerM = 6.25
	defaultCacheReadPerM     = 0.5
)

// estimateUSD estimates what usage u cost, from spend s: at the average
// price per token of the flow's calls that reported a cost; with none,
// at the default prices; nothing when the calls report no cost at all (a
// gateway without prices: the token budget is what counts there).
func estimateUSD(s Spend, u Usage) float64 {
	switch {
	case s.PricedTokens > 0:
		return (s.CostUSD - s.EstimatedUSD) / float64(s.PricedTokens) * float64(u.Tokens())
	case s.UnpricedCalls > 0:
		return 0
	}
	return (float64(u.Input)*defaultInputPerM + float64(u.Output)*defaultOutputPerM +
		float64(u.CacheCreation)*defaultCacheCreationPerM + float64(u.CacheRead)*defaultCacheReadPerM) / 1e6
}

// account adds one claude call's result to the flow's spend: its cost
// beyond what the session had been charged before (persistent: the call
// ran in a session a later --resume may continue) and its tokens; for a
// run without a result, its estimated cost. live is the usage the call's
// assistant messages had added to r.live, which the result now replaces;
// g is the call's budget grant, whose reservation is released as its
// cost is added.
func (r *run) account(res Result, persistent bool, live Usage, g budgetGrant) {
	r.mu.Lock()
	r.live = r.live.Sub(live)
	r.release(g)
	cost := res.CostUSD
	sid := ""
	if persistent {
		sid = res.SessionID
	}
	prev, seen := r.spend.Sessions[sid]
	switch {
	case res.Results == 0:
		cost = estimateUSD(r.spend, res.Usage)
		r.spend.EstimatedUSD += cost
		if sid != "" && cost > 0 {
			r.setSessionCharge(sid, prev+cost)
		}
	case sid != "":
		if seen {
			// Only what the session's total adds to what it was charged:
			// claude reports the total of all its runs.
			cost = max(0, cost-prev)
		}
		if res.CostUSD > prev {
			r.setSessionCharge(sid, res.CostUSD)
		}
	}
	if res.Results > 0 {
		if res.CostUSD > 0 {
			r.spend.PricedTokens += res.Usage.Tokens()
		} else if res.Usage.Tokens() > 0 {
			r.spend.UnpricedCalls++
		}
	}
	r.spend.CostUSD += cost
	r.spend.Usage = r.spend.Usage.Add(res.Usage)
	r.spend.Calls++
	r.flow.SpendJSON = r.spend.JSON()
	r.mu.Unlock()
	// Saved at once (the parent context: a cancelled run still records
	// what its last calls cost), and checked against the budget.
	_ = r.saveFlow(context.WithoutCancel(r.parent))
	r.checkBudget()
}

// setSessionCharge records what session sid was charged so far (r.mu
// held).
func (r *run) setSessionCharge(sid string, v float64) {
	if r.spend.Sessions == nil {
		r.spend.Sessions = map[string]float64{}
	}
	r.spend.Sessions[sid] = v
}

// addLive counts the usage a running worker's assistant messages reported.
func (r *run) addLive(u Usage) {
	if u == (Usage{}) {
		return
	}
	r.mu.Lock()
	r.live = r.live.Add(u)
	r.mu.Unlock()
	if r.opts.Budgeted() {
		r.checkBudget()
	}
}

// minShare is the smallest part of the flow's USD budget a call's share
// is (while that much is left): it bounds how often a call that reaches
// its share goes on with a new one.
const minShare = 0.05

// errShareSpent is why a worker ended at its share of the flow's USD
// budget while the flow still has budget left: runWithRetry continues
// its session with a new share.
var errShareSpent = errors.New("the worker reached its share of the flow's budget")

// budgetGrant is the --max-budget-usd of one claude call and what it
// reserved of the flow's USD budget.
type budgetGrant struct {
	// usd is the call's --max-budget-usd (0 = none).
	usd float64
	// flowCap: usd comes from the flow's budget (a share of what is left),
	// not from the per-worker cap (Engine.WorkerBudgetUSD). share: it may
	// be less than all that is left (less than what was unreserved, or
	// other calls held reservations).
	flowCap, share bool
	// held is what the call reserved of the flow's budget (account
	// releases it).
	held float64
}

// reserveBudget picks a claude call's --max-budget-usd and, with a USD
// budget, reserves it until the call is accounted. worker is the
// per-worker cap (0 = none). Without a USD budget the cap is worker.
// With one, the call gets its share of what is neither spent nor
// reserved by the calls in flight (budgetShares; at least minShare of
// the budget while that much is left), or worker when that is less,
// rounded up to the next 1/10000 of a dollar (a short, positive flag
// value). While the calls in flight hold all that is left it waits for
// one of them to end (what it did not spend comes back). It fails with
// errBudgetStop when the budget is exhausted, or with ctx's cause.
func (r *run) reserveBudget(ctx context.Context, worker float64) (budgetGrant, error) {
	if r.opts.BudgetUSD <= 0 {
		return budgetGrant{usd: worker}, nil
	}
	for {
		r.mu.Lock()
		if r.budget != "" {
			r.mu.Unlock()
			return budgetGrant{}, errBudgetStop
		}
		if g, ok := r.grant(worker); ok {
			r.mu.Unlock()
			return g, nil
		}
		if r.inflight == 0 {
			// Spent: checkBudget records it (account may not have yet).
			r.mu.Unlock()
			r.checkBudget()
			return budgetGrant{}, errBudgetStop
		}
		if r.freed == nil {
			r.freed = make(chan struct{})
		}
		freed := r.freed
		r.mu.Unlock()
		select {
		case <-freed:
		case <-ctx.Done():
			return budgetGrant{}, context.Cause(ctx)
		}
	}
}

// grant reserves the next call's cap (see reserveBudget; r.mu held). ok
// is false when nothing is left unreserved.
func (r *run) grant(worker float64) (g budgetGrant, ok bool) {
	avail := r.opts.BudgetUSD - r.spend.CostUSD - r.reserved
	if avail <= 0 {
		return budgetGrant{}, false
	}
	share := avail / float64(r.budgetShares())
	if floor := r.opts.BudgetUSD * minShare; share < floor {
		share = min(floor, avail)
	}
	// Less than all there is: less than what is unreserved, or what other
	// calls reserved may come back.
	g = budgetGrant{usd: share, flowCap: true, share: share < avail || r.inflight > 0}
	if worker > 0 && worker <= share {
		g = budgetGrant{usd: worker}
	}
	g.usd = math.Ceil(g.usd*1e4) / 1e4
	g.held = g.usd
	r.reserved += g.held
	r.inflight++
	return g, true
}

// budgetShares is how many shares what is left of the flow's USD budget
// is split into for the next call (r.mu held): one for each call that
// may run beside the ones in flight (the tasks not finished, at most the
// flow's worker slots), at least one.
func (r *run) budgetShares() int {
	n := 0
	for _, t := range r.tasks {
		if t.State == TaskPending || t.State == TaskRunning {
			n++
		}
	}
	return max(min(r.maxWorkers, max(n, r.inflight+1))-r.inflight, 1)
}

// release returns what grant g reserved of the flow's USD budget (r.mu
// held).
func (r *run) release(g budgetGrant) {
	if g.held <= 0 {
		return
	}
	r.reserved -= g.held
	if r.inflight--; r.inflight <= 0 {
		r.inflight, r.reserved = 0, 0
	}
	if r.freed != nil {
		close(r.freed)
		r.freed = nil
	}
}

// shareLeft reports whether, after a call that reached its share was
// accounted, the flow's USD budget may still have something for it:
// something no call in flight reserved, or calls in flight whose unspent
// reservations come back when they end (reserveBudget waits for them,
// and stops the call if nothing is left then).
func (r *run) shareLeft() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.budget == "" && (r.opts.BudgetUSD-r.spend.CostUSD-r.reserved > 0 || r.inflight > 0)
}

// exhaustBudget records that the flow's budget is exhausted for why, as
// checkBudget does when the spending reaches it.
func (r *run) exhaustBudget(why string) {
	r.mu.Lock()
	if r.budget != "" {
		r.mu.Unlock()
		return
	}
	r.budget = why
	stop := r.stopWork
	r.mu.Unlock()
	r.budgetStopped(why, stop)
}

// checkBudget stops the flow once its spending reached the budget: no
// new claude call starts (the scheduler halts), and under BudgetHard the
// running workers are stopped. It reports whether the budget is
// exhausted.
func (r *run) checkBudget() bool {
	r.mu.Lock()
	if r.budget != "" {
		r.mu.Unlock()
		return true
	}
	why := BudgetReached(r.opts, r.spend, r.live.Tokens(), estimateUSD(r.spend, r.live))
	if why == "" {
		r.mu.Unlock()
		return false
	}
	r.budget = why
	stop := r.stopWork
	r.mu.Unlock()
	r.budgetStopped(why, stop)
	return true
}

// budgetStopped announces the exhausted budget and, under BudgetHard,
// stops the running claude calls (stop cancels their context). The verify
// command is no claude call: it runs to its end.
func (r *run) budgetStopped(why string, stop context.CancelCauseFunc) {
	detail := "budget exhausted: " + why + "; no new claude call starts"
	if r.opts.BudgetHard && stop != nil {
		detail += ", the running ones are stopped"
		stop(errBudgetStop)
	} else {
		detail += ", the running ones finish"
	}
	r.send(Update{FlowID: r.flow.ID, State: FlowRunning, Detail: detail, At: r.e.now(), Event: EventBudget})
}

func (r *run) budgetReason() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.budget
}

func (r *run) spent() Spend {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.spend
}

// liveEvent records a worker the watchdog stopped and sends an update
// marked with the event.
func (r *run) liveEvent(task, stage, kind string, restart int, detail string) {
	now := r.e.now()
	r.mu.Lock()
	if kind == EventStalled {
		r.spend.Stalls++
	} else {
		r.spend.Timeouts++
	}
	r.spend.Events = append(r.spend.Events, LiveEvent{At: now, Task: task, Stage: stage, Kind: kind, Restart: restart, Detail: detail})
	if n := len(r.spend.Events); n > maxLiveEvents {
		r.spend.Events = append([]LiveEvent(nil), r.spend.Events[n-maxLiveEvents:]...)
	}
	r.flow.SpendJSON = r.spend.JSON()
	r.mu.Unlock()
	_ = r.saveFlow(context.WithoutCancel(r.parent))
	u := Update{FlowID: r.flow.ID, TaskID: task, State: FlowRunning, Detail: detail, At: now, Event: kind}
	if task != "" {
		u.State = r.task(task).State
	}
	r.send(u)
}

// skipForBudget marks the tasks that never started skipped (Outcome.Skip
// SkipBudget, keeping the rest of their outcome: an approval, a session):
// a resume with a higher budget runs them.
func (r *run) skipForBudget(ctx context.Context) {
	for _, id := range r.order {
		if r.task(id).State != TaskPending {
			continue
		}
		r.setTask(ctx, id, TaskSkipped, SkipBudget, func(t *store.FlowTask) {
			o, _ := DecodeOutcome(t.ResultJSON)
			o.Skip, o.Note = SkipBudget, "skipped: the flow's budget was exhausted before it started"
			t.ResultJSON = outcomeJSON(o)
		})
	}
}

// budgetSkipped reports whether task t was skipped for the budget.
func budgetSkipped(t *store.FlowTask) bool {
	if t.State != TaskSkipped {
		return false
	}
	o, _ := DecodeOutcome(t.ResultJSON)
	return o.Skip == SkipBudget
}
