package daemon

// This file publishes the flows to the UIs (plan v0.8 Task 4): flowsLoop
// reads the journal (the store's flows/flow_tasks tables, written by the
// runners) outside d.mu, at most every flowPollGap and at least every
// flowPollActive while a flow is unfinished (flowPollIdle otherwise), and
// keeps the result in flowViews. buildSnapshot overlays the live activity
// of the runners (flowLive, from flow.update) on it: the journal is the
// truth for states and counts, the live updates add what a running task
// is doing right now and which stage the flow is in. A flow.update that
// changes a state pokes the loop, so the journal is read again at once.
//
// A flow that reaches done, failed or needs_approval is notified (like a
// session's done or needs_input), once per transition: flows the daemon
// finds already finished at startup are not.

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ChahwanSong/adhoc/internal/flow"
	"github.com/ChahwanSong/adhoc/internal/notify"
	"github.com/ChahwanSong/adhoc/internal/rpc"
)

const (
	// maxFinishedFlowViews caps the finished flows in a snapshot (the
	// newest); unfinished ones are always in it.
	maxFinishedFlowViews = 20
	// maxFlowViewTasks caps the tasks of one flow view (plans have at most
	// flow.MaxTasks).
	maxFlowViewTasks = 64
	// maxFlowViewText caps the goal, error and detail texts of a view.
	maxFlowViewText = 400
	// Journal read pacing (flowsLoop).
	flowPollActive = time.Second
	flowPollIdle   = 5 * time.Second
	flowPollGap    = 250 * time.Millisecond
)

// flowViews is the journal side of the published flows, guarded by its
// own mutex (never d.mu): flowsLoop writes it, buildSnapshot reads it.
type flowViews struct {
	mu    sync.Mutex
	views []rpc.FlowView // newest first
	// seen is the last state observed per flow (journal or live), so a
	// transition is notified once; loaded: the first journal read is done.
	seen   map[string]string
	loaded bool
	kick   chan struct{} // cap 1: read the journal now
	// started is when the daemon started: a flow created after it that
	// is found already finished is still notified.
	started time.Time
}

func newFlowViews(now time.Time) *flowViews {
	return &flowViews{seen: map[string]string{}, kick: make(chan struct{}, 1), started: now}
}

// poke asks flowsLoop to read the journal now.
func (fv *flowViews) poke() {
	select {
	case fv.kick <- struct{}{}:
	default:
	}
}

// get returns the current views; callers must not modify them.
func (fv *flowViews) get() []rpc.FlowView {
	fv.mu.Lock()
	defer fv.mu.Unlock()
	return fv.views
}

// set installs views read from the journal and returns whether they
// changed and the flows whose transition is to be notified.
func (fv *flowViews) set(views []rpc.FlowView) (changed bool, notes []rpc.FlowView) {
	fv.mu.Lock()
	defer fv.mu.Unlock()
	first := !fv.loaded
	for _, v := range views {
		fresh := !first && v.Created.After(fv.started)
		if fv.observeLocked(v.ID, v.State, fresh) {
			notes = append(notes, v)
		}
	}
	fv.loaded = true
	// Forget flows that left the journal (deleted).
	if len(fv.seen) > len(views)+maxFinishedFlowViews {
		keep := make(map[string]bool, len(views))
		for _, v := range views {
			keep[v.ID] = true
		}
		for id := range fv.seen {
			if !keep[id] {
				delete(fv.seen, id)
			}
		}
	}
	changed = !flowViewsEqual(fv.views, views)
	fv.views = views
	return changed, notes
}

// observe records a flow state reported live by its runner and reports
// whether the transition is notified.
func (fv *flowViews) observe(id, state string) bool {
	fv.mu.Lock()
	defer fv.mu.Unlock()
	return fv.observeLocked(id, state, true)
}

// observeLocked records state for flow id. It notifies entering done,
// failed or needs_approval from another observed state; a flow seen for
// the first time notifies only when fresh (a live report, or a flow
// created while this daemon runs).
func (fv *flowViews) observeLocked(id, state string, fresh bool) bool {
	prev, known := fv.seen[id]
	fv.seen[id] = state
	if !flowNotable(state) || prev == state {
		return false
	}
	return known || fresh
}

// flowNotable reports the flow states that notify.
func flowNotable(state string) bool {
	switch state {
	case flow.FlowDone, flow.FlowFailed, flow.FlowNeedsApproval, flow.FlowBudgetExhausted:
		return true
	}
	return false
}

func flowViewsEqual(a, b []rpc.FlowView) bool {
	return slices.EqualFunc(a, b, func(x, y rpc.FlowView) bool {
		return x.ID == y.ID && x.Goal == y.Goal && x.Cwd == y.Cwd && x.State == y.State && x.Detail == y.Detail &&
			x.Error == y.Error && x.Done == y.Done && x.Total == y.Total && x.Running == y.Running &&
			x.Created.Equal(y.Created) && x.Updated.Equal(y.Updated) &&
			x.CostUSD == y.CostUSD && x.Tokens == y.Tokens && x.BudgetUSD == y.BudgetUSD && x.BudgetTokens == y.BudgetTokens &&
			x.Unpriced == y.Unpriced &&
			x.Stalls == y.Stalls && x.Timeouts == y.Timeouts &&
			slices.EqualFunc(x.Tasks, y.Tasks, func(s, t rpc.FlowTaskView) bool {
				return s.ID == t.ID && s.Title == t.Title && s.Role == t.Role && s.Kind == t.Kind && s.State == t.State &&
					s.Attempt == t.Attempt && s.Detail == t.Detail && s.Started.Equal(t.Started) && s.Ended.Equal(t.Ended) &&
					s.Session == t.Session && s.NeedsRule == t.NeedsRule && slices.Equal(s.Approve, t.Approve)
			})
	})
}

// flowsLoop reads the journal into d.flows until ctx is done, queueing
// the notifications of finished flows and kicking the status loop (which
// publishes) when a view changed.
func (d *Daemon) flowsLoop(ctx context.Context) {
	var last time.Time
	lastErr := "" // logged once until it changes (kept apart from d.logOnce's tick errors)
	for {
		if gap := time.Since(last); gap < flowPollGap {
			select {
			case <-ctx.Done():
				return
			case <-time.After(flowPollGap - gap):
			}
		}
		last = time.Now()
		active, err := d.pollFlows(ctx)
		switch msg := fmt.Sprint(err); {
		case err == nil || ctx.Err() != nil:
			lastErr = ""
		case msg != lastErr:
			lastErr = msg
			d.log.Printf("read flows: %v", err)
		}
		wait := d.flowPollIdle
		if active {
			wait = d.flowPollActive
		}
		select {
		case <-ctx.Done():
			return
		case <-d.flows.kick:
		case <-time.After(wait):
		}
	}
}

// pollFlows is one journal read. It reports whether a flow is unfinished
// (the next read comes sooner).
func (d *Daemon) pollFlows(ctx context.Context) (active bool, err error) {
	views, err := d.readFlowViews(ctx)
	if err != nil {
		return false, err
	}
	changed, notes := d.flows.set(views)
	for _, v := range notes {
		d.queueFlowNote(v.ID, v.State, v.Goal, flowNoteBody(v))
	}
	if changed {
		d.kickTick()
	}
	for _, v := range views {
		if !flow.Final(v.State) || v.Running {
			return true, nil
		}
	}
	return false, nil
}

// readFlowViews builds the views of the flows to publish from the
// journal: every unfinished flow and the newest finished ones.
func (d *Daemon) readFlowViews(ctx context.Context) ([]rpc.FlowView, error) {
	flows, err := d.st.ListFlows(ctx)
	if err != nil {
		return nil, err
	}
	j := d.journal()
	prev := map[string]rpc.FlowView{}
	for _, v := range d.flows.get() {
		prev[v.ID] = v
	}
	var out []rpc.FlowView
	finished := 0
	for _, f := range flows {
		if flow.Final(f.State) {
			if finished == maxFinishedFlowViews {
				continue
			}
			finished++
			// A finished flow whose row did not change keeps its tasks
			// (every journal change bumps updated_at).
			if p, ok := prev[f.ID]; ok && p.State == f.State && p.Updated.Equal(f.UpdatedAt) {
				p.Running = j.RunnerActive(f.ID)
				out = append(out, p)
				continue
			}
		}
		tasks, err := d.st.ListFlowTasks(ctx, f.ID)
		if err != nil {
			return nil, err
		}
		done, total := flow.Progress(tasks)
		v := rpc.FlowView{
			ID: f.ID, Goal: clipDetailTo(f.Goal, maxFlowViewText), Cwd: f.Cwd, State: f.State,
			Error: clipDetailTo(f.Error, maxFlowViewText), Done: done, Total: total,
			Running: j.RunnerActive(f.ID), Created: f.CreatedAt, Updated: f.UpdatedAt,
		}
		opts, _ := flow.ParseOptions(f.OptionsJSON)
		s := flow.DecodeSpend(f.SpendJSON)
		v.CostUSD, v.Tokens, v.BudgetUSD, v.BudgetTokens = s.CostUSD, s.Tokens(), opts.BudgetUSD, opts.BudgetTokens
		v.Unpriced = s.Unpriced()
		v.Stalls, v.Timeouts = s.Stalls, s.Timeouts
		for i, t := range tasks {
			if i == maxFlowViewTasks {
				break
			}
			tv := rpc.FlowTaskView{
				ID: t.ID, Title: clipDetailTo(t.Title, maxFlowViewText), Role: t.Role, Kind: t.Kind, State: t.State,
				Attempt: t.Attempt, Detail: clipDetailTo(flow.TaskDetail(t), maxFlowViewText),
				Started: t.StartedAt, Ended: t.EndedAt, Session: t.SessionUUID != "",
			}
			if t.State == flow.TaskNeedsApproval {
				if o, err := flow.DecodeOutcome(t.ResultJSON); err == nil {
					rules, skipped := flow.ApprovalRules(o.Result.Denials)
					tv.Approve, tv.NeedsRule = rules, len(skipped) > 0
				}
			}
			v.Tasks = append(v.Tasks, tv)
		}
		out = append(out, v)
	}
	return out, nil
}

// flowSnapshot is the snapshot's flows: the journal views with the live
// activity of the runners on top. The cached views are not modified.
func (d *Daemon) flowSnapshot() []rpc.FlowView {
	views := d.flows.get()
	if len(views) == 0 {
		return nil
	}
	out := make([]rpc.FlowView, len(views))
	for i, v := range views {
		lf, ok := d.flowsLive.get(v.ID)
		if ok && !flow.Final(v.State) && lf.Detail != "" && !lf.At.Before(v.Created) {
			v.Detail = lf.Detail
		}
		if len(v.Tasks) > 0 {
			tasks := slices.Clone(v.Tasks)
			if ok {
				for k, t := range tasks {
					lt, have := lf.Tasks[t.ID]
					// A running task's latest activity; the journal keeps
					// the state (a live state may be stale after a
					// resume or an approval).
					if have && t.State == flow.TaskRunning && lt.State == flow.TaskRunning && lt.Detail != "" &&
						!lt.At.Before(t.Started) {
						tasks[k].Detail = lt.Detail
					}
				}
			}
			v.Tasks = tasks
		}
		out[i] = v
	}
	return out
}

// queueFlowNote hands a flow notification to notifyLoop (dropped when its
// queue is full).
func (d *Daemon) queueFlowNote(id, state, goal, body string) {
	kind := notify.KindFlowDone
	switch state {
	case flow.FlowFailed:
		kind = notify.KindFlowFailed
	case flow.FlowNeedsApproval:
		kind = notify.KindFlowApproval
	case flow.FlowBudgetExhausted:
		kind = notify.KindFlowBudget
	case flow.EventStalled, flow.EventTimeout:
		kind = notify.KindFlowStalled
	}
	title := "adhoc flow " + id
	if g := oneLine(goal); g != "" {
		title += ": " + clipBytes(g, 60)
	}
	select {
	case d.notes <- note{session: "flow:" + id, kind: kind, title: title, body: body}:
	default:
	}
}

// flowNoteBody describes a finished flow for its notification.
func flowNoteBody(v rpc.FlowView) string {
	switch v.State {
	case flow.FlowDone:
		return fmt.Sprintf("done: %d/%d tasks", v.Done, v.Total)
	case flow.FlowNeedsApproval:
		for _, t := range v.Tasks {
			if t.State == flow.TaskNeedsApproval {
				return clipBytes(oneLine("approve task "+t.ID+": "+t.Detail), maxNoteBody)
			}
		}
		return "a task waits for approval"
	case flow.FlowBudgetExhausted:
		return clipBytes(fmt.Sprintf("budget exhausted (%s): %d/%d tasks done; resume with a higher budget",
			flowSpendText(v), v.Done, v.Total), maxNoteBody)
	}
	if e := oneLine(v.Error); e != "" {
		return clipBytes("failed: "+e, maxNoteBody)
	}
	return "failed"
}

// flowSpendText is what flow v spent against its budget.
func flowSpendText(v rpc.FlowView) string {
	o := flow.Options{BudgetUSD: v.BudgetUSD, BudgetTokens: v.BudgetTokens}
	return flow.SpendText(o, flow.ViewSpend(v.CostUSD, v.Tokens, v.Unpriced))
}

// liveFlowNoteBody is the body of a notification for a flow state its
// runner reported (detail is the runner's note).
func liveFlowNoteBody(state, detail string) string {
	d := oneLine(detail)
	if d == "" {
		return strings.ReplaceAll(state, "_", " ")
	}
	return clipBytes(strings.ReplaceAll(state, "_", " ")+": "+d, maxNoteBody)
}

// flowGoal is the goal of a published flow ("" when unknown).
func (d *Daemon) flowGoal(id string) string {
	for _, v := range d.flows.get() {
		if v.ID == id {
			return v.Goal
		}
	}
	return ""
}

// clipDetailTo cuts s to at most n bytes on a rune boundary.
func clipDetailTo(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n] + "…"
}
