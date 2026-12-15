package flow

// This file holds the journal side of the flow engine (plan v0.8 Task 3):
// creating flows, resuming and cancelling them, approving permission
// denials and promoting a worker to an interactive session. The journal
// itself is the flows/flow_tasks tables of the store; Engine.Run reads it
// and writes progress to it.
//
// One flow has at most one runner (`adhoc flow run <id>`, usually in a
// hidden tmux window the daemon starts): Engine.RunExclusive holds an
// exclusive flock on <Dir>/<id>/runner.lock for its whole life and writes
// its pid and start time into the file, so the CLI can tell whether a
// runner is active and signal exactly that process. The kernel drops the
// lock of a runner that dies, so a stale lock never blocks a resume.
//
// A second, short lock (<Dir>/<id>/journal.lock) orders the CLI's journal
// changes against a runner deciding to exit: an approval written while a
// runner is active is picked up by that runner (it runs again), one
// written after it released its lock starts a new runner.

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/gitx"
	"github.com/ChahwanSong/adhoc/internal/remote"
	"github.com/ChahwanSong/adhoc/internal/store"
)

// Errors of the journal operations.
var (
	// ErrRunning: the flow has an active runner.
	ErrRunning = errors.New("the flow is running")
	// ErrNotResumable: the flow is in a state the operation cannot act on.
	ErrNotResumable = errors.New("the flow cannot be resumed")
)

// Lock and process timing.
const (
	// runnerLockWait is how long a runner retries the runner lock: a
	// RunnerActive probe holds it for microseconds.
	runnerLockWait = 3 * time.Second
	lockPoll       = 25 * time.Millisecond
	// maxApprovalRounds bounds how often RunExclusive runs again for
	// approvals that arrived during a run.
	maxApprovalRounds = 10
	// DefaultCancelGrace is the time between SIGTERM and SIGKILL in Cancel.
	DefaultCancelGrace = 5 * time.Second
)

var flowIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$`)

// ValidID reports whether id can name a flow: it becomes a directory name
// and part of git branch and worktree names.
func ValidID(id string) bool { return flowIDRe.MatchString(id) }

// NewID returns a fresh flow id: 8 lower-case hex characters, short
// enough for the worktree names (gitx slugs are at most 64 characters).
func NewID() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(fmt.Sprintf("flow: random id: %v", err))
	}
	return hex.EncodeToString(b[:])
}

// TaskInterrupted is how a task shows that is stored running while no
// runner holds its flow (cancelled, out of budget, the runner gone): it
// is not running, and adhoc flow resume continues it. It is never stored.
const TaskInterrupted = "interrupted"

// ShownTaskState is a task's state as views show it: TaskRunning only
// while a runner holds its flow (runner), else TaskInterrupted (field
// demo flow I6, N4).
func ShownTaskState(state string, runner bool) string {
	if state == TaskRunning && !runner {
		return TaskInterrupted
	}
	return state
}

// Final reports whether a flow state needs a human (approve, resume) to
// go on: done, failed, needs_approval or cancelled.
func Final(state string) bool {
	switch state {
	case FlowDone, FlowFailed, FlowNeedsApproval, FlowCancelled, FlowBudgetExhausted:
		return true
	}
	return false
}

// Progress counts a flow's finished tasks (done or skipped) and all of
// them.
func Progress(tasks []*store.FlowTask) (finished, total int) {
	for _, t := range tasks {
		if t.State == TaskDone || t.State == TaskSkipped {
			finished++
		}
	}
	return finished, len(tasks)
}

// TaskDetail is the one-line explanation of a task's journal state: the
// denied calls of a needs_approval task, the note of a blocked, skipped
// or failed one, the reviewer's issues, else the worker's result text.
// It is model text: callers sanitize it before printing.
func TaskDetail(t *store.FlowTask) string {
	o, _ := DecodeOutcome(t.ResultJSON)
	switch {
	case t.State == TaskNeedsApproval && len(o.Result.Denials) > 0:
		var parts []string
		for _, d := range o.Result.Denials {
			parts = append(parts, d.Tool+": "+d.Input)
		}
		return "denied " + strings.Join(parts, "; ")
	case o.Note != "":
		if short, ok := claudeConfigShort(o.Note, t.FlowID); ok {
			return short
		}
		return o.Note
	case o.Review != nil && !o.Review.Passed():
		return "review: " + strings.Join(o.Review.Issues, "; ")
	}
	return o.Result.Text
}

// Journal changes flows from outside their runner. Dir is the flow data
// directory (Engine.Dir): <Dir>/<id> holds the flow's locks and logs.
type Journal struct {
	Store *store.Store
	Dir   string
}

// FlowDir is the data directory of flow id under dir.
func FlowDir(dir, id string) string { return filepath.Join(dir, id) }

// LogDir is where the worker logs of flow id are (Engine.Dir layout).
func LogDir(dir, id string) string { return filepath.Join(dir, id, "logs") }

// Create records a new pending flow for goal in cwd (an existing,
// absolute directory).
func (j *Journal) Create(ctx context.Context, goal, cwd string, o Options) (*store.Flow, error) {
	goal = strings.TrimSpace(goal)
	if goal == "" {
		return nil, errors.New("flow: empty goal")
	}
	if !filepath.IsAbs(cwd) {
		return nil, fmt.Errorf("flow: directory %q is not absolute", cwd)
	}
	cwd = filepath.Clean(cwd)
	if st, err := os.Stat(cwd); err != nil || !st.IsDir() {
		return nil, fmt.Errorf("flow: directory %q does not exist", cwd)
	}
	for range 5 {
		f := &store.Flow{ID: NewID(), Goal: goal, Cwd: cwd, State: FlowPending, OptionsJSON: o.JSON()}
		if _, err := j.Store.GetFlow(ctx, f.ID); err == nil {
			continue // a collision of 32 random bits
		}
		if err := j.Store.CreateFlow(ctx, f); err != nil {
			return nil, err
		}
		return f, nil
	}
	return nil, errors.New("flow: could not pick a free flow id")
}

// Resume prepares a stopped flow to run again: failed tasks start over
// (attempt 0, fresh session, note and review cleared), except a write
// task whose work is done and committed and that failed only at integrate
// or verify (Outcome.Stage worked): it is put back to running, so the
// next run integrates and verifies it again without re-running its
// worker. Blocked tasks are re-checked, tasks left running resume their
// own sessions (or, with their work done, go on to integrate), done and
// skipped tasks are kept, and tasks waiting for approval keep waiting.
// The flow becomes pending; the caller starts a runner. A done flow, or
// one with an active runner, is refused.
func (j *Journal) Resume(ctx context.Context, id string) (*store.Flow, error) {
	return j.ResumeWith(ctx, id, BudgetChange{})
}

// BudgetChange replaces a flow's budget ceilings on resume: a nil field
// keeps the ceiling, 0 removes it. AllowClaudeConfig turns
// Options.AllowClaudeConfig on (`flow resume --allow-claude-config`, after
// a refusal the user reviewed); it is stored with the flow's options.
type BudgetChange struct {
	USD               *float64
	Tokens            *int64
	AllowClaudeConfig bool
}

// ErrBudgetExhausted: the flow has spent its budget; it needs a higher
// one to go on.
var ErrBudgetExhausted = errors.New("the flow's budget is exhausted")

// ResumeWith is Resume that first applies budget changes. Tasks skipped
// for the budget become pending again. A flow whose spending (Spend)
// still reaches its budget is refused with ErrBudgetExhausted, changing
// nothing.
func (j *Journal) ResumeWith(ctx context.Context, id string, b BudgetChange) (*store.Flow, error) {
	if (b.USD != nil && *b.USD < 0) || (b.Tokens != nil && *b.Tokens < 0) {
		return nil, errors.New("flow: a budget cannot be negative")
	}
	var out *store.Flow
	err := j.withJournalLock(ctx, id, func() error {
		f, err := j.Store.GetFlow(ctx, id)
		if err != nil {
			return err
		}
		if j.RunnerActive(id) {
			return fmt.Errorf("%w (flow %s); cancel it first", ErrRunning, id)
		}
		if f.State == FlowDone {
			return fmt.Errorf("%w: flow %s is done", ErrNotResumable, id)
		}
		opts, err := ParseOptions(f.OptionsJSON)
		if err != nil {
			return err
		}
		if b.USD != nil {
			opts.BudgetUSD = *b.USD
		}
		if b.Tokens != nil {
			opts.BudgetTokens = *b.Tokens
		}
		if b.AllowClaudeConfig {
			opts.AllowClaudeConfig = true
		}
		spend := DecodeSpend(f.SpendJSON)
		if why := BudgetReached(opts, spend, 0, 0); why != "" {
			return fmt.Errorf("%w: flow %s %s; raise it, e.g. adhoc flow resume %s --budget-usd N or --budget-tokens N (0 removes a ceiling)",
				ErrBudgetExhausted, id, why, id)
		}
		if b.USD != nil || b.Tokens != nil || b.AllowClaudeConfig {
			if err := j.Store.SetFlowOptions(ctx, id, opts.JSON()); err != nil {
				return err
			}
		}
		tasks, err := j.Store.ListFlowTasks(ctx, id)
		if err != nil {
			return err
		}
		for _, t := range tasks {
			if budgetSkipped(t) {
				o, _ := DecodeOutcome(t.ResultJSON)
				o.Skip, o.Note = "", ""
				t.State, t.EndedAt, t.ResultJSON = TaskPending, time.Time{}, outcomeJSON(o)
				if err := j.Store.PutFlowTask(ctx, t); err != nil {
					return err
				}
				continue
			}
			switch t.State {
			case TaskFailed:
				o, _ := DecodeOutcome(t.ResultJSON)
				if t.Kind == KindWrite && (o.Stage == OutcomeWorked || o.Stage == OutcomeGated) && o.Result.OK {
					// Its work is done: integrate it again, or (gated)
					// commit it again, without a new worker run.
					t.State = TaskRunning
					o.Note = ""
				} else {
					t.State, t.Attempt = TaskPending, 0
					t.StartedAt, t.EndedAt = time.Time{}, time.Time{}
					o.Note, o.Review, o.Stage, o.Approved = "", nil, "", nil
				}
				t.ResultJSON = outcomeJSON(o)
			case TaskBlocked:
				t.State = TaskPending
			default:
				continue
			}
			if err := j.Store.PutFlowTask(ctx, t); err != nil {
				return err
			}
		}
		if err := j.Store.SetFlowState(ctx, id, FlowPending, ""); err != nil {
			return err
		}
		out, err = j.Store.GetFlow(ctx, id)
		return err
	})
	return out, err
}

// ApproveResult is what Approve did. Start tells the caller to start a
// runner; without it the active runner picks the approval up.
type ApproveResult struct {
	Rules []string
	Start bool
}

// Approve approves the permission denials of task taskID (state
// needs_approval): rules (default: ApprovalRules of the task's denials)
// are added to the flow's Options.RoleAllow for the task's role, so every
// later worker of that role in this flow gets them, and the task becomes
// pending. Its next run resumes its own session and is told the rules are
// allowed now; tasks blocked behind it are re-checked. Other tasks are
// not re-run. A read task stays read-only whatever the rules say (its
// editing tools are denied).
//
// A command the guard hook denies (destructive local commands, dangerous
// remote commands) stays denied whatever the rules say.
func (j *Journal) Approve(ctx context.Context, flowID, taskID string, rules []string) (ApproveResult, error) {
	var res ApproveResult
	err := j.withJournalLock(ctx, flowID, func() error {
		f, err := j.Store.GetFlow(ctx, flowID)
		if err != nil {
			return err
		}
		t, err := j.Store.GetFlowTask(ctx, flowID, taskID)
		if err != nil {
			return err
		}
		if t.State != TaskNeedsApproval {
			return fmt.Errorf("task %s is %s, not waiting for approval", taskID, t.State)
		}
		o, err := DecodeOutcome(t.ResultJSON)
		if err != nil {
			return fmt.Errorf("task %s result: %w", taskID, err)
		}
		if len(rules) == 0 {
			var skipped []Denial
			rules, skipped = ApprovalRules(o.Result.Denials)
			if len(skipped) > 0 {
				return fmt.Errorf("task %s has denials that make no safe rule (%s); approve with explicit --rule", taskID, denialText(skipped))
			}
			if len(rules) == 0 {
				return fmt.Errorf("task %s recorded no denied tool call; approve with explicit --rule", taskID)
			}
		}
		tasks, err := j.Store.ListFlowTasks(ctx, flowID)
		if err != nil {
			return err
		}
		// The guard judges paths against the directory the task's worker
		// runs in, as the hook does at run time.
		dir := TaskDir(f, tasks, t)
		for _, r := range rules {
			if err := checkRule(r); err != nil {
				return err
			}
			if err := guardDenies(r, dir); err != nil {
				return err
			}
		}
		opts, err := ParseOptions(f.OptionsJSON)
		if err != nil {
			return err
		}
		role := CanonicalRole(t.Role)
		if opts.RoleAllow == nil {
			opts.RoleAllow = map[string][]string{}
		}
		for _, r := range rules {
			if !slices.Contains(opts.RoleAllow[role], r) {
				opts.RoleAllow[role] = append(opts.RoleAllow[role], r)
			}
		}
		if err := j.Store.SetFlowOptions(ctx, flowID, opts.JSON()); err != nil {
			return err
		}
		o.Approved = slices.Clone(rules)
		o.Note = "approved: " + strings.Join(rules, ", ")
		t.State = TaskPending
		t.ResultJSON = outcomeJSON(o)
		if err := j.Store.PutFlowTask(ctx, t); err != nil {
			return err
		}
		for _, bt := range tasks {
			if bt.ID != t.ID && bt.State == TaskBlocked {
				bt.State = TaskPending
				if err := j.Store.PutFlowTask(ctx, bt); err != nil {
					return err
				}
			}
		}
		res.Rules = rules
		res.Start = !j.RunnerActive(flowID)
		if res.Start {
			return j.Store.SetFlowState(ctx, flowID, FlowPending, "")
		}
		return nil
	})
	return res, err
}

// toolNameRe matches a bare tool name (WebSearch, mcp__srv__tool).
var toolNameRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_:-]*$`)

// fileEditTools change files: a denial of one means an edit outside the
// worker's directory (or by a read-only worker), which no automatic rule
// may allow.
var fileEditTools = map[string]bool{"Edit": true, "Write": true, "NotebookEdit": true, "MultiEdit": true}

// fileReadTools read files by path: a denial of one means a read outside
// the worker's directory, which a bare tool rule would allow everywhere
// (~/.ssh, ~/.claude.json, .env files).
var fileReadTools = map[string]bool{"Read": true, "Grep": true, "Glob": true, "LS": true, "NotebookRead": true}

// ApprovalRules turns permission denials into --allowedTools rules that
// allow no more than the denied call: the exact command for Bash
// (`Bash(<command>)`), the host for WebFetch (`WebFetch(domain:<host>)`),
// the absolute path for a file reading tool (`Read(//<path>)` for Read,
// `Read(//<dir>/**)` for Grep, Glob and LS: Read rules cover them), the
// tool name for other tools. Denials no such rule covers are returned in
// skipped, and a rule must then be given by hand: a command with a '*' (a
// wildcard in a rule), a multi-line command, a file edit (Edit, Write,
// NotebookEdit: always outside the worker's directory or by a read-only
// worker), a read of a relative path or a pattern, an odd tool name.
func ApprovalRules(ds []Denial) (rules []string, skipped []Denial) {
	for _, d := range ds {
		var r string
		in := strings.TrimSpace(d.Input)
		switch {
		case d.Tool == "Bash" && in != "" && !strings.Contains(in, "*"):
			r = "Bash(" + in + ")"
		case fileReadTools[d.Tool]:
			r = readRule(d.Tool, in)
		case d.Tool == "Bash" || fileEditTools[d.Tool]:
		case d.Tool == "WebFetch":
			if u, err := url.Parse(in); err == nil && u.Hostname() != "" && toolNameRe.MatchString(strings.ReplaceAll(u.Hostname(), ".", "-")) {
				r = "WebFetch(domain:" + u.Hostname() + ")"
			}
		case toolNameRe.MatchString(d.Tool):
			r = d.Tool
		}
		if r == "" || checkRule(r) != nil {
			skipped = append(skipped, d)
			continue
		}
		if !slices.Contains(rules, r) {
			rules = append(rules, r)
		}
	}
	return rules, skipped
}

// readRule is the path-scoped Read rule for a denied read of path p by
// tool, "" when p is no plain absolute path (relative, a glob or regex
// pattern, characters a rule cannot hold).
func readRule(tool, p string) string {
	if !filepath.IsAbs(p) || strings.ContainsAny(p, "*?[]{}()") {
		return ""
	}
	p = filepath.Clean(p)
	if tool != "Read" && tool != "NotebookRead" {
		p = strings.TrimSuffix(p, "/") + "/**"
	}
	// "//" starts an absolute filesystem path in a permission rule.
	return "Read(/" + p + ")"
}

// guardDenies refuses a Bash rule whose command adhoc's guard hook
// denies in a flow worker whatever the permission rules say (a
// destructive local command, a dangerous remote one): approving it would
// only send the task back to needs_approval. dir is the worker's
// directory, against which the hook judges paths.
//
// A rule with wildcards ("Bash(git push *)") is checked with every '*'
// read as a plain word and as nothing: it is refused only when the guard
// denies both, i.e. when its fixed words already are what the guard
// denies (field demo flow I5: "Bash(git push *)" was accepted, the task
// re-ran and was denied again).
func guardDenies(rule, dir string) error {
	cmd, ok := strings.CutPrefix(rule, "Bash(")
	if !ok || !strings.HasSuffix(cmd, ")") {
		return nil
	}
	cmd = strings.TrimSuffix(cmd, ")")
	opts := remote.CheckOptions{Unattended: true, Flow: true, Cwd: dir}
	samples := []string{cmd}
	if strings.Contains(cmd, "*") {
		samples = []string{strings.ReplaceAll(cmd, "*", "x"), strings.TrimSpace(strings.ReplaceAll(cmd, "*", ""))}
	}
	var d remote.Decision
	for _, c := range samples {
		if d = remote.CheckWith(c, nil, opts); d.Action != remote.ActionDeny {
			return nil
		}
	}
	if d.Pattern == remote.PatternSlowFS {
		return fmt.Errorf("the adhoc guard could not finish checking `%s` (%s: the worker's file system answered too slowly), "+
			"so flow workers are denied it while that lasts; approving it cannot help: "+
			"leave that step to an interactive session, or resume after doing it yourself", cmd, d.Pattern)
	}
	return fmt.Errorf("the adhoc guard denies `%s` in flow workers whatever the rules say (%s); approving it cannot help: "+
		"leave that step to an interactive session, or resume after doing it yourself", cmd, d.Pattern)
}

// checkRule rejects rules that cannot be passed to --allowedTools as one
// argument (config.CheckRule): empty, with control characters (a newline
// would also make the rule unreadable in the journal and the UI), or
// starting with '-'.
func checkRule(r string) error { return config.CheckRule(r) }

// CancelResult is what Cancel did.
type CancelResult struct {
	// RunnerStopped: an active runner was signalled and has exited.
	RunnerStopped bool
	// Groups is the number of worker process groups Cancel itself had to
	// signal (left behind by a runner that died, or that the runner did
	// not stop in time).
	Groups int
	// State is the flow's state afterwards: cancelled, or the final state
	// the runner reached before the cancel arrived.
	State string
}

// Cancel stops flow id: it records the flow as cancelled, sends SIGTERM
// to its runner (which stops its workers: SIGTERM to each worker's
// process group, SIGKILL after the engine's KillGrace) and waits for it to
// exit, SIGKILLing it when it does not; then any worker process group of
// the flow still alive gets SIGTERM and, after grace, SIGKILL. Tasks left
// running keep their sessions, so `adhoc flow resume` continues them.
// A done flow is refused.
func (j *Journal) Cancel(ctx context.Context, id string, grace time.Duration) (CancelResult, error) {
	var res CancelResult
	if grace <= 0 {
		grace = DefaultCancelGrace
	}
	f, err := j.Store.GetFlow(ctx, id)
	if err != nil {
		return res, err
	}
	if f.State == FlowDone {
		return res, fmt.Errorf("flow %s is already done", id)
	}
	if err := j.withJournalLock(ctx, id, func() error {
		return j.Store.SetFlowState(ctx, id, FlowCancelled, "cancelled by the user")
	}); err != nil {
		return res, err
	}
	if pid, ok := j.runnerPID(id); ok && j.RunnerActive(id) {
		_ = syscall.Kill(pid, syscall.SIGTERM)
		if !waitUntil(ctx, 3*grace+5*time.Second, func() bool { return !j.RunnerActive(id) }) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			waitUntil(ctx, 5*time.Second, func() bool { return !j.RunnerActive(id) })
		}
		res.RunnerStopped = !j.RunnerActive(id)
	}
	groups := workerGroups(j.Dir, id)
	res.Groups = len(groups)
	killGroups(ctx, groups, grace)

	// A runner may have saved its state over ours between the two writes;
	// unless it reached a final state first, the flow is cancelled.
	err = j.withJournalLock(ctx, id, func() error {
		f, err := j.Store.GetFlow(ctx, id)
		if err != nil {
			return err
		}
		res.State = f.State
		if !Final(f.State) {
			res.State = FlowCancelled
			return j.Store.SetFlowState(ctx, id, FlowCancelled, "cancelled by the user")
		}
		return nil
	})
	return res, err
}

// Promotion is where an interactive session continues a worker's
// conversation: claude --resume SessionUUID in Cwd (claude keeps a
// session under the directory it ran in).
type Promotion struct {
	Name        string
	Cwd         string
	SessionUUID string
	// ClaudeConfig is the Claude configuration (.claude/…, .mcp.json) in
	// Cwd that the flow's own checkout does not have: the worker may have
	// written it, and a trusted folder would load it (hooks, MCP servers).
	// Cwd must then not be trusted without the user looking first.
	ClaudeConfig []string
}

// PromoteTarget returns the session to promote task taskID's worker to.
// A task whose worker runs right now is refused: two claude processes on
// one session would corrupt it.
func (j *Journal) PromoteTarget(ctx context.Context, flowID, taskID string) (Promotion, error) {
	f, err := j.Store.GetFlow(ctx, flowID)
	if err != nil {
		return Promotion{}, err
	}
	tasks, err := j.Store.ListFlowTasks(ctx, flowID)
	if err != nil {
		return Promotion{}, err
	}
	var t *store.FlowTask
	for _, x := range tasks {
		if x.ID == taskID {
			t = x
		}
	}
	if t == nil {
		return Promotion{}, fmt.Errorf("flow %s has no task %q", flowID, taskID)
	}
	if t.SessionUUID == "" {
		return Promotion{}, fmt.Errorf("task %s has not run yet (no worker session)", taskID)
	}
	if t.State == TaskRunning && j.RunnerActive(flowID) {
		return Promotion{}, fmt.Errorf("the worker of task %s is running; wait for it or cancel the flow first", taskID)
	}
	dir := TaskDir(f, tasks, t)
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) && t.Kind != KindWrite && dir == SnapshotDir(f, t.ID) {
		// A read task's snapshot goes when the flow is done: made again
		// (same path, so the session resumes) at the flow branch's tip.
		// Same layout as the flow worktree, which SnapshotDir is next to.
		l, _ := gitx.LayoutOf(f.Worktree)
		if _, _, err := gitx.AddSnapshot(ctx, l, f.Worktree, snapshotSlug(f.ID, t.ID), f.Branch, false); err != nil {
			return Promotion{}, fmt.Errorf("the snapshot task %s's worker ran in (%s) is gone and cannot be made again: %w", taskID, dir, err)
		}
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return Promotion{}, fmt.Errorf("the directory task %s's worker ran in (%s) no longer exists (a done flow removes its merged task worktrees)", taskID, dir)
	}
	o, _ := DecodeOutcome(t.ResultJSON)
	return Promotion{
		Name:         "flow-" + flowID + "-" + taskID,
		Cwd:          dir,
		SessionUUID:  t.SessionUUID,
		ClaudeConfig: promoteClaudeConfig(ctx, f.Cwd, dir, o.Base),
	}, nil
}

// TaskDir is the directory task t's worker runs in (see Engine.Run): its
// worktree for a write task (the base checkout in place), its snapshot of
// the flow branch (SnapshotDir) for a read task that depends on a write
// task, the base checkout otherwise.
func TaskDir(f *store.Flow, tasks []*store.FlowTask, t *store.FlowTask) string {
	opts, _ := ParseOptions(f.OptionsJSON)
	if t.Kind == KindWrite {
		if t.Worktree != "" {
			return t.Worktree
		}
		return f.Cwd
	}
	if opts.InPlace || f.Worktree == "" {
		return f.Cwd
	}
	byID := map[string]*store.FlowTask{}
	for _, x := range tasks {
		byID[x.ID] = x
	}
	seen := map[string]bool{}
	var walk func(x *store.FlowTask) bool
	walk = func(x *store.FlowTask) bool {
		for _, d := range x.Deps {
			if seen[d] {
				continue
			}
			seen[d] = true
			if dt, ok := byID[d]; ok && (dt.Kind == KindWrite || walk(dt)) {
				return true
			}
		}
		return false
	}
	if walk(t) {
		return SnapshotDir(f, t.ID)
	}
	return f.Cwd
}

// ---- runner ----

// RunExclusive runs flow id as its only runner (`adhoc flow run`): it
// takes the runner lock (ErrRunning when another runner holds it), runs
// the flow, and runs it again while approvals arrived during the run.
// Only a pending, planning or running flow is run: a stopped one needs
// Journal.Resume or Journal.Approve first.
func (e *Engine) RunExclusive(ctx context.Context, id string, events chan<- Update) error {
	if e.Store == nil {
		return errors.New("flow: engine has no store")
	}
	if e.Dir == "" {
		return errors.New("flow: engine has no data directory")
	}
	j := &Journal{Store: e.Store, Dir: e.Dir}
	lock, err := j.acquireRunner(ctx, id)
	if err != nil {
		return err
	}
	// Worker processes of this flow that outlived an earlier runner (one
	// killed with SIGKILL leaves the tool processes of its workers, and a
	// detached grandchild may outlive any runner) are stopped before the
	// flow resumes: they would edit a task's worktree after its commit or
	// run beside the resumed worker on the same session. They are swept
	// again before the lock is released, while no other runner can have
	// started workers.
	reap := func() { killGroups(context.Background(), workerGroups(e.Dir, id), e.killGrace()) }
	reap()
	release := func() {
		lock.once.Do(func() {
			reap()
			lock.close()
		})
	}
	defer release()
	f, err := e.Store.GetFlow(ctx, id)
	if err != nil {
		return err
	}
	if Final(f.State) {
		return fmt.Errorf("%w: flow %s is %s (adhoc flow resume or approve first)", ErrNotResumable, id, f.State)
	}
	for round := 0; ; round++ {
		if err := e.Run(ctx, id, events); err != nil {
			return err
		}
		again := false
		err := j.withJournalLock(ctx, id, func() error {
			f, err := e.Store.GetFlow(ctx, id)
			if err != nil {
				return err
			}
			tasks, err := e.Store.ListFlowTasks(ctx, id)
			if err != nil {
				return err
			}
			if f.State != FlowCancelled && round < maxApprovalRounds && approvedPending(tasks) {
				again = true
				return nil
			}
			// Released under the journal lock: an approval after this
			// point sees no runner and starts one.
			release()
			return nil
		})
		if err != nil || !again {
			return err
		}
	}
}

// approvedPending reports whether a task was approved while the flow ran.
func approvedPending(tasks []*store.FlowTask) bool {
	for _, t := range tasks {
		if t.State != TaskPending {
			continue
		}
		if o, err := DecodeOutcome(t.ResultJSON); err == nil && len(o.Approved) > 0 {
			return true
		}
	}
	return false
}

// RunnerActive reports whether a runner holds flow id's runner lock.
func (j *Journal) RunnerActive(id string) bool {
	if !ValidID(id) {
		return false
	}
	f, err := os.OpenFile(j.lockPath(id, "runner"), os.O_RDONLY, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		return errors.Is(err, syscall.EWOULDBLOCK)
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false
}

func (j *Journal) lockPath(id, name string) string {
	return filepath.Join(FlowDir(j.Dir, id), name+".lock")
}

// runnerLock is a held runner lock.
type runnerLock struct {
	f    *os.File
	once sync.Once
}

func (l *runnerLock) release() { l.once.Do(l.close) }

func (l *runnerLock) close() {
	_ = l.f.Truncate(0)
	_ = l.f.Close()
}

func (j *Journal) acquireRunner(ctx context.Context, id string) (*runnerLock, error) {
	if !ValidID(id) {
		return nil, fmt.Errorf("flow: invalid flow id %q", id)
	}
	if err := os.MkdirAll(FlowDir(j.Dir, id), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(j.lockPath(id, "runner"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	ok := waitUntil(ctx, runnerLockWait, func() bool {
		return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil
	})
	if !ok {
		f.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: another runner holds flow %s", ErrRunning, id)
	}
	start, _ := procStartTime(os.Getpid())
	if err := f.Truncate(0); err == nil {
		_, _ = f.WriteAt([]byte(fmt.Sprintf("%d %d\n", os.Getpid(), start)), 0)
	}
	return &runnerLock{f: f}, nil
}

// runnerPID returns the pid recorded in the runner lock file when that
// process still is the one that wrote it (same start time).
func (j *Journal) runnerPID(id string) (int, bool) {
	if !ValidID(id) {
		return 0, false
	}
	b, err := os.ReadFile(j.lockPath(id, "runner"))
	if err != nil {
		return 0, false
	}
	f := strings.Fields(string(b))
	if len(f) != 2 {
		return 0, false
	}
	pid, err1 := strconv.Atoi(f[0])
	start, err2 := strconv.ParseUint(f[1], 10, 64)
	if err1 != nil || err2 != nil || pid <= 1 || pid == os.Getpid() {
		return 0, false
	}
	if now, ok := procStartTime(pid); !ok || now != start {
		return 0, false
	}
	return pid, true
}

// withJournalLock runs fn holding flow id's journal lock.
func (j *Journal) withJournalLock(ctx context.Context, id string, fn func() error) error {
	if !ValidID(id) {
		return fmt.Errorf("flow: invalid flow id %q", id)
	}
	if err := os.MkdirAll(FlowDir(j.Dir, id), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(j.lockPath(id, "journal"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	ok := waitUntil(ctx, 30*time.Second, func() bool {
		return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil
	})
	if !ok {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("flow %s: journal lock busy", id)
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN) //nolint:errcheck // closed right after
	return fn()
}

// waitUntil polls cond until it holds (true) or d passes or ctx ends
// (false).
func waitUntil(ctx context.Context, d time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(d)
	for {
		if cond() {
			return true
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return false
		}
		select {
		case <-ctx.Done():
		case <-time.After(lockPoll):
		}
	}
}

// ---- processes ----

// procStat returns the fields of /proc/<pid>/stat after the command name
// (field 3, the state, comes first).
func procStat(pid int) ([]string, bool) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return nil, false
	}
	i := bytes.LastIndexByte(b, ')')
	if i < 0 {
		return nil, false
	}
	return strings.Fields(string(b[i+1:])), true
}

// procStartTime is a process's start time in clock ticks since boot
// (field 22): with the pid it identifies a process even after pid reuse.
func procStartTime(pid int) (uint64, bool) {
	f, ok := procStat(pid)
	if !ok || len(f) < 20 {
		return 0, false
	}
	n, err := strconv.ParseUint(f[19], 10, 64)
	return n, err == nil
}

func procGroup(pid int) (int, bool) {
	f, ok := procStat(pid)
	if !ok || len(f) < 3 || f[0] == "Z" {
		return 0, false
	}
	n, err := strconv.Atoi(f[2])
	return n, err == nil
}

// hasFlowEnv reports whether process pid runs with $ADHOC_FLOW=id (every
// worker of the flow and whatever it started).
func hasFlowEnv(pid int, id string) bool { return hasEnv(pid, EnvFlow+"="+id) }

// hasEnv reports whether process pid's environment holds every one of
// kvs (KEY=VALUE).
func hasEnv(pid int, kvs ...string) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/environ")
	if err != nil {
		return false
	}
	b = append([]byte{0}, b...)
	for _, kv := range kvs {
		if !bytes.Contains(b, []byte("\x00"+kv+"\x00")) {
			return false
		}
	}
	return true
}

// orphanGits lists the live git processes working in one of dirs (run as
// `git -C <dir> ...`, the way gitx runs git). Git runs in its own
// session, so a runner killed with SIGKILL leaves a merge or a commit it
// started running; a resumed runner waits for them before it touches
// those directories (a merge it concluded beside the orphan's would be
// made twice).
func orphanGits(dirs []string) []int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	var out []int
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		b, err := os.ReadFile("/proc/" + e.Name() + "/cmdline")
		if err != nil {
			continue
		}
		argv := strings.Split(strings.TrimSuffix(string(b), "\x00"), "\x00")
		if len(argv) < 3 || filepath.Base(argv[0]) != "git" || argv[1] != "-C" || !slices.Contains(dirs, filepath.Clean(argv[2])) {
			continue
		}
		if st, ok := procStat(pid); ok && len(st) > 0 && st[0] != "Z" {
			out = append(out, pid)
		}
	}
	return out
}

// workerGroups finds the process groups of flow id's workers started by
// the adhoc instance whose flow data directory is dir: the groups of live
// processes with $ADHOC_FLOW=id (and $ADHOC_FLOW_SCOPE=flowScope(dir))
// whose group leader is such a process too (or gone). The caller's own
// group is never included.
func workerGroups(dir, id string) []int {
	return groupsWithEnv(scopedEnv(dir, EnvFlow+"="+id)...)
}

// taskGroups lists the process groups of flow id's task task in stage
// (the worker's and those of the commands it started in groups of their
// own), like workerGroups.
func taskGroups(dir, id, task, stage string) []int {
	return groupsWithEnv(scopedEnv(dir, EnvFlow+"="+id, EnvFlowTask+"="+task, EnvFlowStage+"="+stage)...)
}

// flowScope identifies the adhoc instance owning flow data directory dir
// (EnvFlowScope): the first 12 hex digits of the SHA-256 of its absolute
// path ("" without a directory: discovery then matches by flow id only).
func flowScope(dir string) string {
	if dir == "" {
		return ""
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	sum := sha256.Sum256([]byte(filepath.Clean(dir)))
	return hex.EncodeToString(sum[:6])
}

// scopedEnv adds the instance scope of dir to kvs.
func scopedEnv(dir string, kvs ...string) []string {
	if s := flowScope(dir); s != "" {
		kvs = append(kvs, EnvFlowScope+"="+s)
	}
	return kvs
}

// groupsWithEnv lists the process groups (other than ours) of the
// processes whose environment holds every one of kvs (KEY=VALUE).
func groupsWithEnv(kvs ...string) []int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	self, _ := procGroup(os.Getpid())
	seen := map[int]bool{}
	var out []int
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == os.Getpid() || !hasEnv(pid, kvs...) {
			continue
		}
		g, ok := procGroup(pid)
		if !ok || g <= 1 || g == self || seen[g] {
			continue
		}
		seen[g] = true
		// A zombie leader (a SIGKILLed runner's Pdeathsig'd claude, not
		// reaped yet) has an empty environ: it counts as gone.
		if st, ok := procStat(g); ok && len(st) > 0 && st[0] != "Z" && !hasEnv(g, kvs...) {
			continue // the group is not a worker's
		}
		out = append(out, g)
	}
	slices.Sort(out)
	return out
}

// killGroups sends SIGTERM to every group, waits up to grace for them to
// end and SIGKILLs what is left.
func killGroups(ctx context.Context, groups []int, grace time.Duration) {
	if len(groups) == 0 {
		return
	}
	for _, g := range groups {
		_ = syscall.Kill(-g, syscall.SIGTERM)
	}
	alive := func() []int {
		var out []int
		for _, g := range groups {
			if groupAlive(g) {
				out = append(out, g)
			}
		}
		return out
	}
	waitUntil(ctx, grace, func() bool { return len(alive()) == 0 })
	for _, g := range alive() {
		_ = syscall.Kill(-g, syscall.SIGKILL)
	}
}

// groupAlive reports whether group g has a member that is not a zombie.
func groupAlive(g int) bool {
	if syscall.Kill(-g, 0) != nil {
		return false
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return true
	}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		if pg, ok := procGroup(pid); ok && pg == g {
			return true
		}
	}
	return false
}
