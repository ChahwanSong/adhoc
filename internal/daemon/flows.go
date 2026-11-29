package daemon

// This file holds the daemon side of the flow engine (plan v0.8 Task 3):
// flow.start runs `adhoc flow run <id>` in a hidden window (named
// flow-<id>, pane role "flow") so a flow survives the terminal that
// started it; flow.update collects the runners' progress updates; at
// startup flows the journal still has running are started again (the
// runner resumes them: done tasks are skipped, running tasks continue
// their sessions). tmux is the record of the flow windows, like for SSH
// windows: a restarted daemon finds them by role and name. Dead flow
// panes (the runner finished) are reaped by the status loop.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/ChahwanSong/adhoc/internal/claude"
	"github.com/ChahwanSong/adhoc/internal/flow"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/store"
	"github.com/ChahwanSong/adhoc/internal/tmux"
)

// flowWindowPrefix names a flow window ("flow-<id>"); flow ids are
// flow.ValidID names, safe in window names.
const flowWindowPrefix = "flow-"

// Limits of the in-memory flow progress (flowLive).
const (
	maxLiveFlows  = 64
	maxLiveTasks  = 64
	maxLiveDetail = 512
)

// flowLive is the latest progress of the flows, from flow.update. It is
// guarded by its own mutex (never d.mu): runners send updates at a high
// rate and must not wait for a tmux operation.
type flowLive struct {
	mu    sync.Mutex
	flows map[string]*liveFlow
}

// liveFlow is one flow's latest update and its tasks' latest updates.
type liveFlow struct {
	State  string
	Detail string
	At     time.Time
	Tasks  map[string]liveTask
}

type liveTask struct {
	State  string
	Detail string
	At     time.Time
}

// update records u. Updates older than the recorded one are ignored, so a
// late live event cannot undo a state change. It reports whether the
// recorded state or detail changed (stateChanged: the state).
func (l *flowLive) update(u rpc.FlowUpdateParams) (changed, stateChanged bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.flows == nil {
		l.flows = map[string]*liveFlow{}
	}
	f := l.flows[u.FlowID]
	if f == nil {
		if len(l.flows) >= maxLiveFlows {
			l.evictOldest()
		}
		f = &liveFlow{Tasks: map[string]liveTask{}}
		l.flows[u.FlowID] = f
	}
	detail := clipDetail(u.Detail)
	if u.TaskID == "" {
		if u.At.Before(f.At) {
			return false, false
		}
		changed, stateChanged = f.State != u.State || f.Detail != detail, f.State != u.State
		f.State, f.Detail, f.At = u.State, detail, u.At
		return changed, stateChanged
	}
	old, ok := f.Tasks[u.TaskID]
	if ok && u.At.Before(old.At) {
		return false, false
	}
	if !ok && len(f.Tasks) >= maxLiveTasks {
		return false, false
	}
	f.Tasks[u.TaskID] = liveTask{State: u.State, Detail: detail, At: u.At}
	if u.At.After(f.At) {
		f.At = u.At
	}
	return !ok || old.State != u.State || old.Detail != detail, !ok || old.State != u.State
}

func (l *flowLive) evictOldest() {
	var oldest string
	var at time.Time
	for id, f := range l.flows {
		if oldest == "" || f.At.Before(at) {
			oldest, at = id, f.At
		}
	}
	delete(l.flows, oldest)
}

// get returns a copy of flow id's progress.
func (l *flowLive) get(id string) (liveFlow, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	f, ok := l.flows[id]
	if !ok {
		return liveFlow{}, false
	}
	cp := *f
	cp.Tasks = make(map[string]liveTask, len(f.Tasks))
	for k, v := range f.Tasks {
		cp.Tasks[k] = v
	}
	return cp, true
}

func clipDetail(s string) string {
	if len(s) <= maxLiveDetail {
		return s
	}
	n := maxLiveDetail
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n] + "…"
}

// flowUpdate handles flow.update.
func (d *Daemon) flowUpdate(p rpc.FlowUpdateParams) error {
	if !flow.ValidID(p.FlowID) {
		return fmt.Errorf("invalid flow id %q", p.FlowID)
	}
	if p.At.IsZero() {
		p.At = time.Now()
	}
	changed, stateChanged := d.flowsLive.update(p)
	if p.TaskID == "" && flow.Final(p.State) {
		d.log.Printf("flow %s: %s", p.FlowID, p.State)
	}
	if p.TaskID == "" && d.flows.observe(p.FlowID, p.State) {
		d.queueFlowNote(p.FlowID, p.State, d.flowGoal(p.FlowID), liveFlowNoteBody(p.State, p.Detail))
	}
	if p.Event == flow.EventStalled || p.Event == flow.EventTimeout {
		// A worker the liveness watchdog stopped (restarted, or its task
		// failed): debounced per flow like every notification kind.
		who := "the planner"
		if p.TaskID != "" {
			who = "task " + p.TaskID
		}
		d.queueFlowNote(p.FlowID, p.Event, d.flowGoal(p.FlowID), clipBytes(oneLine(who+" "+p.Event+": "+p.Detail), maxNoteBody))
	}
	if stateChanged {
		// The runner wrote the journal before it sent this: read it now
		// for the counts and states.
		d.flows.poke()
	}
	if changed {
		d.kickTick() // publish the new activity
	}
	return nil
}

// journal is the flow journal on the daemon's store.
func (d *Daemon) journal() *flow.Journal {
	return &flow.Journal{Store: d.st, Dir: d.p.FlowsDir}
}

// flowPanes maps each flow with a window to its pane (a live pane wins
// over a dead duplicate).
func (d *Daemon) flowPanes() map[string]tmux.Pane {
	out := map[string]tmux.Pane{}
	for _, p := range d.panes {
		if p.Role != tmux.RoleFlow {
			continue
		}
		id, ok := strings.CutPrefix(p.WindowName, flowWindowPrefix)
		if !ok || !flow.ValidID(id) {
			continue
		}
		if old, dup := out[id]; !dup || (old.Dead && !p.Dead) {
			out[id] = p
		}
	}
	return out
}

// flowCommand is the pane command of flow id's window.
func (d *Daemon) flowCommand(id string) string {
	return claude.ShellQuote([]string{d.adhocBin, "flow", "run", id})
}

// startFlow handles flow.start: it opens flow id's runner window unless
// a runner is active (in its window, or outside tmux). Callers hold d.mu.
func (d *Daemon) startFlow(ctx context.Context, id string) (rpc.FlowStartResult, error) {
	id = strings.TrimSpace(id)
	if !flow.ValidID(id) {
		return rpc.FlowStartResult{}, fmt.Errorf("invalid flow id %q", id)
	}
	f, err := d.st.GetFlow(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return rpc.FlowStartResult{}, fmt.Errorf("no flow %q", id)
	}
	if err != nil {
		return rpc.FlowStartResult{}, err
	}
	p, hasPane := d.flowPanes()[id]
	if hasPane && !p.Dead {
		return rpc.FlowStartResult{Window: p.WindowID}, nil
	}
	if d.journal().RunnerActive(id) {
		return rpc.FlowStartResult{}, nil // `adhoc flow run` outside tmux
	}
	if hasPane {
		if _, err := d.tm.Run(ctx, "kill-pane", "-t", p.ID); err != nil {
			d.logOnce("remove dead flow window %s: %v", id, err)
		}
	}
	cwd := f.Cwd
	if statDir(cwd) != dirOK {
		cwd = d.p.Home
	}
	pane, win, err := d.tm.NewWindow(ctx, tmux.WindowOpts{
		Session:  d.lay.session,
		Name:     flowWindowPrefix + id,
		Cwd:      cwd,
		Command:  d.flowCommand(id),
		Detached: true,
	})
	if err != nil {
		return rpc.FlowStartResult{}, fmt.Errorf("create flow window %s: %w", id, err)
	}
	if _, err := d.tm.Batch(ctx, setPaneCmd(pane, tmux.OptRole, tmux.RoleFlow)); err != nil {
		// Without the role nothing would find (or reap) the window.
		_, _ = d.tm.Run(ctx, "kill-window", "-t", win)
		return rpc.FlowStartResult{}, fmt.Errorf("prepare flow window %s: %w", id, err)
	}
	d.listPanes(ctx)
	d.flows.poke() // publish the new flow soon
	d.log.Printf("flow %s started (window %s, pane %s)", id, win, pane)
	return rpc.FlowStartResult{Window: win, Started: true}, nil
}

// reapFlows closes the windows of runners that exited. A runner that
// failed is noted in the log and flashed; its flow's journal says why.
func (d *Daemon) reapFlows(ctx context.Context) {
	for id, p := range d.flowPanes() {
		if !p.Dead {
			continue
		}
		if p.DeadStatus != 0 || p.DeadSignal != 0 {
			d.log.Printf("flow %s runner ended (status %d, signal %d)", id, p.DeadStatus, p.DeadSignal)
			d.flash(ctx, fmt.Sprintf("flow %s runner ended (status %d); adhoc flow show %s", id, p.DeadStatus, id))
		}
		if _, err := d.tm.Run(ctx, "kill-pane", "-t", p.ID); err != nil {
			d.logOnce("reap flow window %s: %v", id, err)
			continue
		}
		d.flows.poke() // the runner is gone: Running changed
		d.listPanes(ctx)
	}
}

// restoreFlows starts the runners of flows the journal has running (or
// planning) that have none: after a reboot or a tmux server restart the
// runner resumes them.
func (d *Daemon) restoreFlows(ctx context.Context) {
	flows, err := d.st.ListFlows(ctx)
	if err != nil {
		d.log.Printf("restore flows: %v", err)
		return
	}
	for _, f := range flows {
		if f.State != flow.FlowRunning && f.State != flow.FlowPlanning {
			continue
		}
		if ctx.Err() != nil {
			return
		}
		d.mu.Lock()
		if !d.ready || d.closed {
			d.mu.Unlock()
			return
		}
		if err := d.refresh(ctx); err != nil {
			d.logOnce("restore flows refresh: %v", err)
		}
		res, err := d.startFlow(ctx, f.ID)
		d.mu.Unlock()
		switch {
		case err != nil:
			d.log.Printf("restore flow %s: %v", f.ID, err)
		case res.Started:
			d.log.Printf("restore: flow %s resumed", f.ID)
		}
	}
}
