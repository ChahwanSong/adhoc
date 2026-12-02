package flow

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/ChahwanSong/adhoc/internal/store"
)

// The ready-queue scheduler. A task becomes ready as soon as every
// dependency is complete — a read dependency once its worker succeeded, a
// write dependency once it was merged into the flow branch and its review
// passed (TaskDone either way) — and starts as soon as a worker slot is
// free: there is no barrier between dependency levels, so a slow task
// delays only its own dependents.
//
// One goroutine (schedule) owns every decision; the work runs in
// goroutines that report back with one event each:
//
//   - Ready tasks wait in plan order. One slot request at a time is open
//     (per-flow max workers, then the global FIFO pool); when it is granted,
//     the first ready task in plan order gets the slot. Ties are thus
//     broken by plan order, and the flow has at most one waiter in the
//     global queue for new tasks (reviewers and retries of tasks in
//     progress wait for their own slots).
//   - A write task whose work succeeded joins the merge queue with the
//     next merge sequence number (Outcome.MergeSeq, in the journal): the
//     queue is the order the work finished, ties by plan order. One merge
//     runs at a time. The flow's verify command runs, also exclusively in
//     the flow worktree, once the queue is empty: one run covers every
//     task merged since the last one. Each of those tasks' reviewers then
//     runs in a snapshot of the commit the command ran on, beside the
//     next merges (without a verify command a reviewer starts right after
//     its task's merge). A rejected task works again (once) and joins the
//     end of the queue.
//   - A failed task (or one waiting for approval) blocks its dependents;
//     unrelated tasks go on. When integrate stops the flow (an unresolved
//     conflict) or a fatal error does, nothing new starts and nothing more
//     is merged; the workers in flight finish (or are stopped by the
//     fatal error) before the run ends.
//   - In-place write tasks share the base checkout, so one of them runs
//     at a time, from its work to its verdict.
//
// A resumed run rebuilds this state from the journal: done and skipped
// tasks are skipped, tasks left running resume their sessions, write
// tasks whose work was done (workedBefore) go straight to the merge queue
// in their recorded MergeSeq order, and a merge left in progress is
// finished by the first integrate step (recoverMerge). Merging a branch
// that is already merged is a no-op, so a merge the earlier run finished
// is never repeated.

// schedEvent is what a scheduler goroutine reports when it ends.
type schedEvent struct {
	kind    schedKind
	id      string
	ok      bool
	verdict Verdict
	check   *checkResult
	head    string    // evMerged, evChecked: the flow branch's commit
	ids     []string  // evChecked: the tasks the verify command covered
	held    *heldSlot // evSlot: the granted slot
}

type schedKind int

const (
	evSlot     schedKind = iota // a worker slot was granted (held nil: the request ended)
	evWorked                    // a task's work ended (ok: it succeeded)
	evMerged                    // a write task's integrate step ended (ok: merged)
	evChecked                   // the verify command ended (ok: it ran)
	evReviewed                  // a write task's review ended (ok: the reviewer gave verdict)
)

// scheduler is the state of one schedule call (owned by its goroutine).
type scheduler struct {
	r      *run
	ctx    context.Context
	topo   []string       // the tasks in dependency order (Order's levels)
	pos    map[string]int // plan order
	events chan schedEvent
	// inflight counts the goroutines that still owe an event.
	inflight int

	settled map[string]bool // nothing more happens to it in this run
	active  map[string]bool // started, not settled yet
	ready   []string        // waiting for a worker slot, in plan order
	asking  bool            // a slot request is open
	// unask cancels the open slot request: a halted run does not wait
	// for a slot (other flows may hold the global ones for long).
	unask   context.CancelFunc
	mergeQ  []string // waiting to integrate, in MergeSeq order
	merging bool     // a merge or the verify command runs
	// unchecked are merged tasks waiting for the verify command.
	unchecked []string
	nextSeq   int
	// writer is the in-place write task in progress ("" = none).
	writer string
}

// schedule runs the flow's tasks until every one has settled or the run
// stops (ctx ended, a fatal error, integrate stopped) and the goroutines
// in flight are back. topo is the plan in dependency order.
func (r *run) schedule(ctx context.Context, topo []string) {
	s := &scheduler{
		r: r, ctx: ctx, topo: topo,
		pos:     make(map[string]int, len(r.order)),
		events:  make(chan schedEvent),
		settled: map[string]bool{},
		active:  map[string]bool{},
	}
	for i, id := range r.order {
		s.pos[id] = i
	}
	s.numberLeftovers()
	s.step()
	for s.inflight > 0 {
		ev := <-s.events
		s.inflight--
		s.handle(ev)
		s.step()
	}
}

// numberLeftovers sets nextSeq past every recorded merge sequence number
// and numbers the write tasks an earlier run left waiting to integrate
// without one (outcomes from before the merge queue, or a runner stopped
// between finishing the work and queueing it), after the numbered ones,
// in plan order.
func (s *scheduler) numberLeftovers() {
	var unnumbered []string
	for _, id := range s.r.order {
		t := s.r.task(id)
		o, _ := DecodeOutcome(t.ResultJSON)
		s.nextSeq = max(s.nextSeq, o.MergeSeq)
		if o.MergeSeq == 0 && workedBefore(t) && (t.State == TaskRunning || t.State == TaskPending) {
			unnumbered = append(unnumbered, id)
		}
	}
	s.nextSeq++
	for _, id := range unnumbered {
		s.number(id, "")
	}
}

// number gives task id the next merge sequence number, in the journal.
func (s *scheduler) number(id, detail string) {
	seq := s.nextSeq
	s.nextSeq++
	if detail != "" {
		detail = fmt.Sprintf("%s (merge #%d)", detail, seq)
	}
	s.r.setTask(s.ctx, id, s.r.task(id).State, detail, func(t *store.FlowTask) {
		o, _ := DecodeOutcome(t.ResultJSON)
		o.MergeSeq = seq
		t.ResultJSON = outcomeJSON(o)
	})
}

// halted reports whether the run starts nothing new.
func (s *scheduler) halted() bool { return s.ctx.Err() != nil || s.r.stopped() }

// spawn runs fn in a goroutine that reports its event.
func (s *scheduler) spawn(fn func() schedEvent) {
	s.inflight++
	go func() { s.events <- fn() }()
}

// step starts what can start: ready tasks, a slot request, a merge.
func (s *scheduler) step() {
	if s.halted() {
		if s.asking && s.unask != nil {
			s.unask()
		}
		s.haltUnchecked()
		return
	}
	s.release()
	if len(s.ready) > 0 && !s.asking {
		s.asking = true
		ctx, cancel := context.WithCancel(s.ctx)
		s.unask = cancel
		s.spawn(func() schedEvent {
			defer cancel()
			rel, err := s.r.acquire(ctx)
			if err != nil {
				return schedEvent{kind: evSlot}
			}
			return schedEvent{kind: evSlot, held: &heldSlot{release: rel}}
		})
	}
	switch {
	case s.merging:
	case len(s.mergeQ) > 0:
		id := s.mergeQ[0]
		s.mergeQ = s.mergeQ[1:]
		queued := slices.Clone(s.mergeQ)
		s.merging = true
		s.spawn(func() schedEvent {
			ok, head := s.r.integrate(s.ctx, id, queued)
			return schedEvent{kind: evMerged, id: id, ok: ok, head: head}
		})
	case len(s.unchecked) > 0:
		ids := s.unchecked
		s.unchecked = nil
		s.merging = true
		s.spawn(func() schedEvent {
			check, head, ok := s.r.verifyMerged(s.ctx)
			return schedEvent{kind: evChecked, ids: ids, ok: ok, check: check, head: head}
		})
	}
}

// haltUnchecked settles the merged tasks no verify command and reviewer
// start for any more (the run stopped): a resume reviews them (merging
// them again is a no-op).
func (s *scheduler) haltUnchecked() {
	for _, id := range s.unchecked {
		if s.ctx.Err() == nil {
			s.r.setTask(s.ctx, id, TaskRunning, s.r.haltNote(), nil)
		}
		s.settle(id)
	}
	s.unchecked = nil
}

// startReview runs task id's reviewer on the flow branch at head.
func (s *scheduler) startReview(id string, check *checkResult, head string) {
	s.spawn(func() schedEvent {
		v, ok := s.r.review(s.ctx, id, check, head)
		return schedEvent{kind: evReviewed, id: id, ok: ok, verdict: v}
	})
}

// release looks at every task not started yet, in dependency order: a
// task with a failed dependency is blocked, a remote-ops task without
// --allow-remote skipped, and a task whose dependencies are all complete
// becomes ready (or, with its work done by an earlier run, joins the
// merge queue).
func (s *scheduler) release() {
	r := s.r
	for _, id := range s.topo {
		if s.settled[id] || s.active[id] {
			continue
		}
		t := r.task(id)
		switch t.State {
		case TaskDone, TaskSkipped, TaskFailed, TaskNeedsApproval:
			s.settled[id] = true
			continue
		}
		dep, state, wait := s.deps(t)
		switch {
		case dep != "":
			r.setTask(s.ctx, id, TaskBlocked, fmt.Sprintf("dependency %s is %s", dep, state), func(t *store.FlowTask) {
				t.ResultJSON = outcomeJSON(Outcome{Note: fmt.Sprintf("blocked: dependency %s is %s", dep, state)})
			})
			s.settled[id] = true
			continue
		case wait:
			continue
		}
		if CanonicalRole(t.Role) == remoteRole && !r.opts.AllowRemote {
			r.setTask(s.ctx, id, TaskSkipped, "remote-ops tasks run only with --allow-remote", func(t *store.FlowTask) {
				t.ResultJSON = outcomeJSON(Outcome{Note: "skipped: remote-ops tasks run only with --allow-remote"})
			})
			s.settled[id] = true
			continue
		}
		if t.Kind == KindWrite && r.inPlace {
			if s.writer != "" {
				continue
			}
			s.writer = id
		}
		s.active[id] = true
		if gatedBefore(t) {
			// Its commit was refused for Claude config: commit it now if
			// the config is gone (or allowed), else it fails again.
			if r.commitGated(s.ctx, id) {
				s.enqueue(id)
			} else {
				s.settle(id)
			}
			continue
		}
		if workedBefore(t) {
			r.setTask(s.ctx, id, TaskRunning, StageWork+": done by an earlier run; integrating", nil)
			s.enqueue(id)
			continue
		}
		s.ready = append(s.ready, id)
		slices.SortFunc(s.ready, func(a, b string) int { return s.pos[a] - s.pos[b] })
	}
}

// deps returns t's first dependency that will not complete in this run
// (failed, waiting for approval, blocked) with its state, or wait when a
// dependency is still on its way.
func (s *scheduler) deps(t *store.FlowTask) (dep, state string, wait bool) {
	for _, d := range t.Deps {
		switch st := s.r.task(d).State; {
		case st == TaskDone || st == TaskSkipped:
		case s.settled[d]:
			return d, st, false
		default:
			wait = true
		}
	}
	return "", "", wait
}

// enqueue puts write task id into the merge queue by its MergeSeq (plan
// order for equal ones).
func (s *scheduler) enqueue(id string) {
	s.mergeQ = append(s.mergeQ, id)
	key := func(id string) int {
		o, _ := DecodeOutcome(s.r.task(id).ResultJSON)
		return o.MergeSeq
	}
	slices.SortStableFunc(s.mergeQ, func(a, b string) int {
		if ka, kb := key(a), key(b); ka != kb {
			return ka - kb
		}
		return s.pos[a] - s.pos[b]
	})
}

// settle records that nothing more happens to task id in this run.
func (s *scheduler) settle(id string) {
	delete(s.active, id)
	s.settled[id] = true
	if s.writer == id {
		s.writer = ""
	}
}

// startWork runs task id's worker (extra: the reviewer's issues of a
// retry) in a goroutine. A read task is recorded done as soon as its
// worker succeeds, so a runner stopped right after does not run it again.
func (s *scheduler) startWork(id, extra string, held *heldSlot) {
	s.spawn(func() schedEvent {
		defer held.drop()
		ok := s.r.work(s.ctx, id, extra, held)
		if ok && s.r.task(id).Kind != KindWrite {
			s.r.done(s.ctx, id, "")
		}
		return schedEvent{kind: evWorked, id: id, ok: ok}
	})
}

func (s *scheduler) handle(ev schedEvent) {
	r := s.r
	switch ev.kind {
	case evSlot:
		s.asking = false
		if ev.held == nil {
			return
		}
		if s.halted() || len(s.ready) == 0 {
			ev.held.drop()
			return
		}
		id := s.ready[0]
		s.ready = s.ready[1:]
		s.startWork(id, "", ev.held)

	case evWorked:
		switch {
		case !ev.ok || r.task(ev.id).Kind != KindWrite:
			s.settle(ev.id)
		case s.halted():
			// Committed but not integrated: a resume merges it.
			if r.stopped() && s.ctx.Err() == nil {
				r.setTask(s.ctx, ev.id, TaskRunning, r.haltNote(), nil)
			}
			s.settle(ev.id)
		default:
			s.number(ev.id, StageIntegrate+": queued")
			s.enqueue(ev.id)
		}

	case evMerged:
		s.merging = false
		if !ev.ok {
			if s.ctx.Err() == nil && r.stopped() {
				// Integrate stopped the flow (or the budget did): what
				// waits to merge stays running with its work done, for a
				// resume.
				for _, id := range append([]string{ev.id}, s.mergeQ...) {
					if r.task(id).State == TaskRunning {
						r.setTask(s.ctx, id, TaskRunning, r.haltNote(), nil)
					}
				}
			}
			for _, id := range append([]string{ev.id}, s.mergeQ...) {
				s.settle(id)
			}
			s.mergeQ = nil
			return
		}
		if s.halted() {
			// Merged, but no reviewer starts any more (the budget is
			// exhausted, or a fatal error): a resume reviews it (merging
			// it again is a no-op).
			if s.ctx.Err() == nil {
				r.setTask(s.ctx, ev.id, TaskRunning, r.haltNote(), nil)
			}
			s.settle(ev.id)
			return
		}
		if strings.TrimSpace(r.opts.Verify) == "" {
			s.startReview(ev.id, nil, ev.head)
			return
		}
		s.unchecked = append(s.unchecked, ev.id)

	case evChecked:
		s.merging = false
		if !ev.ok || s.halted() {
			s.unchecked = append(s.unchecked, ev.ids...)
			return // step settles them
		}
		for _, id := range ev.ids {
			s.startReview(id, ev.check, ev.head)
		}

	case evReviewed:
		v := ev.verdict
		switch {
		case !ev.ok:
			// The reviewer failed (review set the state) or the run stops.
			s.settle(ev.id)
		case v.Passed():
			r.done(s.ctx, ev.id, "verified")
			s.settle(ev.id)
		case r.task(ev.id).Attempt >= maxAttempts:
			r.setTask(s.ctx, ev.id, TaskFailed, "review failed twice: "+firstLine(strings.Join(v.Issues, "; ")), func(t *store.FlowTask) {
				// Failed for good: a resume works on it again.
				o, _ := DecodeOutcome(t.ResultJSON)
				o.Stage = ""
				t.ResultJSON = outcomeJSON(o)
			})
			s.settle(ev.id)
		case s.halted():
			// A resume reviews it again (its work is still done).
			s.settle(ev.id)
		default:
			s.startWork(ev.id, retryNote(v), nil)
		}
	}
}
