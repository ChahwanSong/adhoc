package flow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/gitx"
	"github.com/ChahwanSong/adhoc/internal/orchestrate"
	"github.com/ChahwanSong/adhoc/internal/store"
)

// Flow states (flows.state).
const (
	FlowPending       = "pending"        // created, not started
	FlowPlanning      = "planning"       // the planner call is running
	FlowRunning       = "running"        // tasks are running
	FlowDone          = "done"           // every task done (or skipped)
	FlowFailed        = "failed"         // a task failed, integrate stopped, or a fatal error
	FlowNeedsApproval = "needs_approval" // nothing failed, but a task waits for approval
	FlowCancelled     = "cancelled"      // stopped by the user (set by the CLI)
	// FlowBudgetExhausted: the flow's spending reached its budget
	// (Options.BudgetUSD or BudgetTokens) before every task ran; resume
	// it with a higher budget (Journal.ResumeWith).
	FlowBudgetExhausted = "budget_exhausted"
)

// Task states (flow_tasks.state).
const (
	TaskPending       = "pending"
	TaskRunning       = "running"
	TaskDone          = "done"
	TaskFailed        = "failed"
	TaskBlocked       = "blocked"        // a dependency is not done
	TaskNeedsApproval = "needs_approval" // the worker hit permission denials
	TaskSkipped       = "skipped"        // remote-ops task without --allow-remote, or the budget ran out (Outcome.Skip)
)

// Stages of a flow. A worker gets its stage as $ADHOC_FLOW_STAGE.
const (
	StagePlan       = "plan"
	StageWork       = "work"
	StageIntegrate  = "integrate"
	StageResolve    = "resolve"
	StageVerify     = "verify"
	StageSynthesize = "synthesize"
)

// Environment of every worker (plan v0.8 Global Constraints).
const (
	EnvFlow      = "ADHOC_FLOW"      // the flow id; the guard hook denies instead of asking
	EnvFlowTask  = "ADHOC_FLOW_TASK" // the task id ("" for the planner and the reporter)
	EnvFlowStage = "ADHOC_FLOW_STAGE"
	// EnvFlowScope ties a worker to the adhoc instance that started it (a
	// hash of the flow data directory, flowScope): process discovery
	// (workerGroups, taskGroups) only matches workers of the same
	// instance, so two adhoc homes (or test runs) whose flows share an id
	// never stop each other's workers.
	EnvFlowScope       = "ADHOC_FLOW_SCOPE"
	EnvDisableBGTasks  = "CLAUDE_CODE_DISABLE_BACKGROUND_TASKS"
	defaultClaude      = "claude"
	maxRateRetries     = 3
	maxAttempts        = 2 // the original run plus one retry after a failed review
	remoteRole         = "remote-ops"
	flowBranchSlugPref = "flow-"
)

// Options are a flow's settings (flows.options_json).
type Options struct {
	// MaxWorkers caps the claude processes the flow runs at once:
	// planner, task workers, reviewers, resolver and reporter (0 =
	// Engine.MaxWorkers). Its JSON name is still "maxPar" (the option was
	// called max-par before v0.10.4), so the journals of older flows keep
	// their value.
	MaxWorkers int `json:"maxPar,omitempty"`
	// InPlace runs write tasks one at a time in the base checkout instead
	// of in per-task worktrees.
	InPlace bool `json:"inPlace,omitempty"`
	// AllowRemote runs remote-ops tasks (skipped otherwise).
	AllowRemote bool `json:"allowRemote,omitempty"`
	// Yolo runs every worker with bypassPermissions. The role's and the
	// task kind's deny rules still hold (a read-only worker stays
	// read-only), and so does the guard hook, which in a flow denies
	// destructive local commands and dangerous remote commands.
	Yolo bool `json:"yolo,omitempty"`
	// Model is the planner's and the workers' --model ("" = Engine.Model).
	Model string `json:"model,omitempty"`
	// Report asks the synthesize stage for an HTML report by the reporter
	// role (needs Engine.Dir).
	Report bool `json:"report,omitempty"`
	// Allow are permission rules every worker of this flow gets as extra
	// --allowedTools.
	Allow []string `json:"allow,omitempty"`
	// RoleAllow are permission rules approved for this flow
	// (Journal.Approve), by canonical role: only the workers of that role
	// get them.
	RoleAllow map[string][]string `json:"roleAllow,omitempty"`
	// Verify is the flow's verify command (config flow.verify when "").
	Verify string `json:"verify,omitempty"`
	// BudgetUSD and BudgetTokens are the flow's spending ceilings over
	// all its runs (0 = none; `flow new` fills in config flow.budget_usd
	// and flow.budget_tokens): the cost claude reports, and every token
	// (input, output, cache reads and writes; through a gateway that
	// reports no cost, the tokens are what counts). Once one is reached no
	// new claude call starts, the tasks that did not start are skipped and
	// the flow ends budget_exhausted.
	BudgetUSD    float64 `json:"budgetUsd,omitempty"`
	BudgetTokens int64   `json:"budgetTokens,omitempty"`
	// BudgetHard also stops the workers running when the ceiling is
	// reached (they resume their sessions after the budget is raised)
	// instead of letting them finish.
	BudgetHard bool `json:"budgetHard,omitempty"`
	// AllowClaudeConfig lets workers create, change or delete Claude
	// configuration (any .claude/ path, .mcp.json files) and the flow
	// commit and merge it (`flow new --allow-claude-config`). Without it
	// workers are denied editing those files (configDeny) and a commit or
	// merge that would change one is refused (protect.go).
	AllowClaudeConfig bool `json:"allowClaudeConfig,omitempty"`
}

// ParseOptions decodes flows.options_json ("" = zero Options).
func ParseOptions(s string) (Options, error) {
	var o Options
	if strings.TrimSpace(s) == "" {
		return o, nil
	}
	if err := json.Unmarshal([]byte(s), &o); err != nil {
		return o, fmt.Errorf("flow options: %w", err)
	}
	return o, nil
}

// JSON encodes the options for flows.options_json.
func (o Options) JSON() string {
	b, err := json.Marshal(o)
	if err != nil {
		return "{}"
	}
	return string(b)
}

// Update is one progress event of a running flow: a task's state change
// (TaskID set) or the flow's (TaskID ""). Detail is a short
// human-readable line (stage, tool in use, error); it may hold model
// text, so a UI must sanitize it before drawing.
type Update struct {
	FlowID string    `json:"flowId"`
	TaskID string    `json:"taskId,omitempty"`
	State  string    `json:"state"`
	Detail string    `json:"detail,omitempty"`
	At     time.Time `json:"at"`
	// Event marks an update worth a notification on its own: EventStalled
	// or EventTimeout (a worker was stopped and restarted or failed),
	// EventBudget (the flow's budget was reached).
	Event string `json:"event,omitempty"`
}

// Update.Event values (also LiveEvent.Kind for the first two).
const (
	EventStalled = "stalled"
	EventTimeout = "timeout"
	EventBudget  = "budget"
)

// Verdict is the reviewer's structured answer.
type Verdict struct {
	Verdict string   `json:"verdict"` // "pass" | "fail"
	Issues  []string `json:"issues"`
}

// Passed reports whether the reviewer accepted the task.
func (v Verdict) Passed() bool { return v.Verdict == "pass" }

// Outcome is what flow_tasks.result_json holds: the last worker result
// of the task and, for write tasks, the last review.
type Outcome struct {
	Result Result   `json:"result"`
	Review *Verdict `json:"review,omitempty"`
	// Note explains the state when no worker result does (blocked,
	// skipped, integrate errors, reviewer failures).
	Note string `json:"note,omitempty"`
	// Approved are the permission rules a human approved for the denials
	// of Result (Journal.Approve): the next run resumes the task's session
	// and tells the worker they are allowed now. The run's own outcome
	// replaces it.
	Approved []string `json:"approved,omitempty"`
	// Stage is OutcomeWorked once a write task's work succeeded (and, in
	// a worktree, was committed on its task branch) until it is verified
	// or its review fails for good: a later run (a resume after a
	// restart, or after the flow stopped at integrate) integrates and
	// verifies it without running its worker again.
	Stage string `json:"stage,omitempty"`
	// Base is the flow branch commit a write task's worktree started
	// from: the reviewer sees the task branch's diff against it.
	Base string `json:"base,omitempty"`
	// MergeSeq is a write task's place in the flow's merge queue: the
	// scheduler numbers the write tasks in the order their work finishes
	// (ties by plan order; outcomes recorded without one are numbered
	// after the others when a run finds them), and integrate merges them
	// one at a time in that order. A resumed run merges the ones still
	// waiting in the same order. 0 = never queued.
	MergeSeq int `json:"mergeSeq,omitempty"`
	// Skip is why a skipped task did not run when that is something a
	// resume undoes: SkipBudget (the flow's budget ran out first).
	Skip string `json:"skip,omitempty"`
}

// SkipBudget is Outcome.Skip of a task skipped because the flow's budget
// was exhausted before it started.
const SkipBudget = "budget"

// OutcomeWorked is Outcome.Stage of a write task whose work is done but
// not yet verified.
const OutcomeWorked = "worked"

// OutcomeGated is Outcome.Stage of a write task whose work is done but
// whose commit was refused because it changes Claude configuration: a
// resume commits it (checking again) without running its worker again.
const OutcomeGated = "gated"

// DecodeOutcome parses flow_tasks.result_json ("" = zero Outcome).
func DecodeOutcome(s string) (Outcome, error) {
	var o Outcome
	if strings.TrimSpace(s) == "" {
		return o, nil
	}
	err := json.Unmarshal([]byte(s), &o)
	return o, err
}

// Engine runs flows. Store holds the journal; Claude is the claude binary
// ("claude" when empty); Roles are the per-role permission profiles
// (config [roles.<role>]; a missing role uses config.DefaultRoles());
// MaxWorkers caps the workers of one flow (config flow.max_workers when the
// flow's options do not say); Now stamps updates and the journal.
//
// The remaining fields are optional.
type Engine struct {
	Store      *store.Store
	Claude     string
	Roles      map[string]config.Role
	MaxWorkers int
	Now        func() time.Time

	// Model is the default --model when the flow's options name none.
	Model string
	// GlobalSlots caps the workers of every flow together (0 = the number
	// of CPUs / 2, at least 1). With SlotDir the cap holds across
	// processes (one `adhoc flow run` per flow) through flock'ed slot
	// files in that directory; without it, across the flows this Engine
	// runs.
	GlobalSlots int
	SlotDir     string
	// Dir is the flow data directory: Dir/<flow>/logs holds every
	// worker's stream-json output and Dir/<flow>/report the HTML report.
	// "" = no logs and no report.
	Dir string
	// Env is extra environment for every worker (KEY=VALUE).
	Env []string
	// Backoff is the delay before rate-limit retry n (1..3); nil = 5 s,
	// 15 s, 45 s.
	Backoff func(n int) time.Duration
	// KillGrace is how long a cancelled worker's process group has
	// between SIGTERM and SIGKILL (0 = 5 s).
	KillGrace time.Duration
	// MCP is the MCP servers of the planner and the workers: "none" (or
	// ""): --strict-mcp-config, no server; "inherit": the user's and the
	// project's configuration; else the path of an MCP JSON file.
	MCP string
	// Verify is the default verify command (config flow.verify): run with
	// sh -c in the flow worktree after each integrate. "" = none.
	Verify string
	// VerifyTimeout bounds one verify command run (0 = 10 minutes).
	VerifyTimeout time.Duration
	// RequirePlugin, when set, is the name of a plugin (adhoc's, which
	// holds the guard hook) every worker's init event must list: a worker
	// without it is stopped at once and the flow fails.
	RequirePlugin string
	// Layout is where a new flow's worktree, task worktrees and
	// snapshots go ([worktree] root; the zero value is the in-repository
	// layout). A flow whose flow worktree already exists keeps that
	// worktree's layout (run.layout), so a flow journaled before v0.10
	// stays inside the repository.
	Layout gitx.Layout

	// WorkerBudgetUSD, when > 0, is passed to every worker (task workers,
	// reviewers, resolvers, the reporter) as --max-budget-usd (config
	// flow.worker_budget_usd). claude checks it after each turn, so it is
	// a soft cap: a worker may overshoot by one turn.
	WorkerBudgetUSD float64
	// WorkerTimeout bounds one worker process's wall-clock time and
	// StallTimeout the time it may go without printing a stream-json line
	// (config flow.worker_timeout and flow.stall_timeout; 0 = no limit).
	// A worker past either is stopped (SIGTERM to its process group,
	// SIGKILL after KillGrace) and its session resumed, up to StallRetries
	// times (config flow.stall_retries); then its task fails as stalled or
	// timed out. These restarts are no review attempts.
	WorkerTimeout time.Duration
	StallTimeout  time.Duration
	StallRetries  int
	// PlannerTimeout bounds one planner call (config
	// flow.planner_timeout; 0 = no limit): a planner past it fails the
	// flow.
	PlannerTimeout time.Duration

	slotsOnce sync.Once
	slots     slotter
}

func (e *Engine) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

func (e *Engine) claude() string {
	if e.Claude != "" {
		return e.Claude
	}
	return defaultClaude
}

func (e *Engine) backoff(n int) time.Duration {
	if e.Backoff != nil {
		return e.Backoff(n)
	}
	d := 5 * time.Second
	for i := 1; i < n; i++ {
		d *= 3
	}
	return d
}

func (e *Engine) killGrace() time.Duration {
	if e.KillGrace > 0 {
		return e.KillGrace
	}
	return 5 * time.Second
}

func (e *Engine) globalSlots() slotter {
	e.slotsOnce.Do(func() {
		n := e.GlobalSlots
		if n <= 0 {
			n = max(1, runtime.NumCPU()/2)
		}
		if e.SlotDir != "" {
			e.slots = &fileSlots{dir: e.SlotDir, n: n}
		} else {
			e.slots = newChanSlots(n)
		}
	})
	return e.slots
}

// role returns the permission mode, allow and deny rules for a role.
func (e *Engine) role(name string, o Options) (mode string, allow, deny []string) {
	name = CanonicalRole(name)
	r, ok := e.Roles[name]
	if !ok {
		r = config.DefaultRoles()[name]
	}
	mode = r.Mode
	if mode == "" {
		mode = config.ModeDefault
	}
	if o.Yolo {
		mode = config.ModeBypass
	}
	add := func(list *[]string, rules []string) {
		for _, a := range rules {
			if a = strings.TrimSpace(a); a != "" && !slices.Contains(*list, a) {
				*list = append(*list, a)
			}
		}
	}
	add(&allow, r.Allow)
	add(&allow, o.Allow)
	add(&allow, o.RoleAllow[name])
	add(&deny, r.Deny)
	return mode, allow, deny
}

// readOnlyDeny are the tools a read task never gets, whatever its role.
var readOnlyDeny = []string{"Edit", "Write", "NotebookEdit"}

// configDeny keeps every worker away from the files that configure
// claude itself in its directory: a project .claude/settings*.json or
// .mcp.json a write task committed would be merged into the flow
// worktree, where later workers run (they read only the user's settings,
// --setting-sources user, but the user would merge it too).
var configDeny = []string{"Edit(.claude/**)", "Write(.claude/**)", "Edit(.mcp.json)", "Write(.mcp.json)"}

// profile is the permission profile of a worker of role for a task of
// kind: the role's plus configDeny (unless o.AllowClaudeConfig), made
// read-only for a read task (no editing tools, and acceptEdits or
// --yolo's bypassPermissions becomes default, so a shell command needs an
// allow rule). A read task runs in the user's checkout or the flow
// worktree, where no edit may happen outside integrate.
func (e *Engine) profile(role, kind string, o Options) (mode string, allow, deny []string) {
	mode, allow, deny = e.role(role, o)
	var extra []string
	if !o.AllowClaudeConfig {
		extra = configDeny
	}
	if kind == KindRead {
		if mode == config.ModeAcceptEdits || mode == config.ModeBypass {
			mode = config.ModeDefault
		}
		extra = append(slices.Clone(readOnlyDeny), extra...)
	}
	for _, d := range extra {
		if !slices.Contains(deny, d) {
			deny = append(deny, d)
		}
	}
	return mode, allow, deny
}

// mcpArgs are the MCP flags of the planner and the workers.
func (e *Engine) mcpArgs() []string {
	switch e.MCP {
	case "", config.FlowMCPNone:
		return []string{"--strict-mcp-config"}
	case config.FlowMCPInherit:
		return nil
	}
	return []string{"--mcp-config", e.MCP, "--strict-mcp-config"}
}

// ErrFatal is wrapped by Run's error when an auth or model error stopped
// the flow.
var ErrFatal = errors.New("flow stopped")

// Run executes the flow flowID from the journal until it is done, failed
// or waiting for approval, sending progress to events (nil = none; a send
// waits for the receiver but gives up when ctx ends). A flow without
// tasks is planned first. Tasks already done or skipped are not re-run; a
// task left running by an earlier run resumes its own claude session; a
// write task reuses its worktree.
//
// It returns nil when the flow reached a final state (FlowDone,
// FlowFailed or FlowNeedsApproval, see the journal for which), an error
// wrapping ErrFatal for auth/model errors, and ctx's error when ctx ended:
// running tasks then stay "running" in the journal so a later Run resumes
// them, and their worker process groups are killed.
func (e *Engine) Run(ctx context.Context, flowID string, events chan<- Update) error {
	if e.Store == nil {
		return errors.New("flow: engine has no store")
	}
	f, err := e.Store.GetFlow(ctx, flowID)
	if err != nil {
		return err
	}
	opts, err := ParseOptions(f.OptionsJSON)
	if err != nil {
		return err
	}
	if opts.Model == "" {
		opts.Model = e.Model
	}
	if strings.HasPrefix(opts.Model, "-") {
		return fmt.Errorf("flow %s: invalid model %q", flowID, opts.Model)
	}
	if opts.Verify == "" {
		opts.Verify = e.Verify
	}
	maxWorkers := opts.MaxWorkers
	if maxWorkers <= 0 {
		maxWorkers = e.MaxWorkers
	}
	if maxWorkers <= 0 {
		maxWorkers = config.DefaultFlowMaxWorkers
	}
	r := &run{
		e:          e,
		flow:       f,
		opts:       opts,
		events:     events,
		parent:     ctx,
		local:      newChanSlots(maxWorkers),
		maxWorkers: maxWorkers,
		tasks:      map[string]*store.FlowTask{},
		spend:      DecodeSpend(f.SpendJSON),
	}
	if e.Dir != "" {
		// A resumed flow appends to the logs of its earlier runs.
		r.logSeq = lastLogSeq(LogDir(e.Dir, flowID))
	}
	return r.run(ctx)
}

// run is the state of one Run call.
type run struct {
	e      *Engine
	flow   *store.Flow
	opts   Options
	events chan<- Update
	parent context.Context // for updates after a fatal error cancelled the run
	local  slotter         // per-flow MaxWorkers

	mu    sync.Mutex // guards flow, tasks, fatal, logSeq
	tasks map[string]*store.FlowTask
	order []string // plan order
	fatal error
	// cancel stops every worker of the run (fatal errors).
	cancel context.CancelCauseFunc
	logSeq int
	// spend is what the flow's claude calls spent over all its runs
	// (flows.spend_json; account adds to it); live is the usage the
	// assistant messages of the workers still running reported so far,
	// which the budget counts until their results replace it.
	spend Spend
	live  Usage
	// reserved is the sum of the --max-budget-usd caps of the inflight
	// claude calls under a USD budget (reserveBudget); maxWorkers is the
	// flow's worker slots. freed (nil = nobody waits) is closed when a
	// reservation is released, for the calls waiting for one.
	reserved   float64
	inflight   int
	maxWorkers int
	freed      chan struct{}
	// budget is why the flow's budget stopped it ("" = it did not).
	// workers is the context of task workers and reviewers, which
	// stopWork cancels when the budget is reached under BudgetHard.
	budget   string
	workers  context.Context
	stopWork context.CancelCauseFunc
	// saveMu orders the flow row writes (saveFlow), so an older copy never
	// overwrites a newer one.
	saveMu sync.Mutex

	// Git layout. repo is the base checkout's top level ("" when it is no
	// git work tree); inPlace is the effective in-place mode.
	repo    string
	inPlace bool
	// check is the result of the latest verify command run (nil = none).
	check *checkResult
	// stop is why integrate stopped the flow ("" = it did not).
	stop string
}

// layout is where the flow's worktrees and snapshots go: once the flow
// worktree exists, the layout it was made in (a flow journaled before
// v0.10 keeps everything in <repo>/.adhoc/worktrees, where SnapshotDir
// expects its snapshots), else Engine.Layout. The flow worktree is
// recorded once, by prepareGit, before any task runs.
func (r *run) layout() gitx.Layout {
	if l, ok := gitx.LayoutOf(r.flow.Worktree); ok {
		return l
	}
	return r.e.Layout
}

func (r *run) run(ctx context.Context) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	r.cancel = cancel
	workers, stopWork := context.WithCancelCause(ctx)
	defer stopWork(nil)
	r.mu.Lock()
	r.workers, r.stopWork = workers, stopWork
	r.mu.Unlock()

	tasks, err := r.e.Store.ListFlowTasks(ctx, r.flow.ID)
	if err != nil {
		return err
	}
	// A flow whose budget is already spent starts nothing (Journal.Resume
	// refuses it until the budget is raised; an approval may still start
	// a runner).
	r.checkBudget()
	if len(tasks) == 0 {
		if err := r.plan(ctx); err != nil {
			return r.finish(ctx, err)
		}
		if tasks, err = r.e.Store.ListFlowTasks(ctx, r.flow.ID); err != nil {
			return err
		}
	}
	plan := Plan{Notes: r.flow.Notes}
	for _, t := range tasks {
		r.tasks[t.ID] = t
		r.order = append(r.order, t.ID)
		plan.Tasks = append(plan.Tasks, Task{ID: t.ID, Title: t.Title, Role: t.Role, Kind: t.Kind,
			Deps: t.Deps, Brief: t.Brief, Acceptance: t.Acceptance, Files: t.Files})
	}
	levels, err := Order(plan)
	if err != nil {
		return r.finish(ctx, fmt.Errorf("journal plan: %w", err))
	}
	r.setFlow(ctx, FlowRunning, "", "")
	if err := r.waitOrphanGits(ctx); err != nil {
		return r.finish(ctx, err)
	}
	if err := r.prepareGit(ctx); err != nil {
		return r.finish(ctx, err)
	}
	var topo []string
	for _, level := range levels {
		topo = append(topo, level...)
	}
	r.schedule(ctx, topo)
	return r.finish(ctx, nil)
}

// finish records the final flow state and returns Run's error.
func (r *run) finish(ctx context.Context, err error) error {
	if fatal := r.fatalErr(); fatal != nil {
		err = fatal
	} else if r.parent.Err() != nil {
		// Cancelled (or the runner is shutting down): leave the journal
		// as it is so a later Run resumes.
		return r.parent.Err()
	}
	budget := r.budgetReason()
	if errors.Is(err, errBudgetStop) && budget != "" {
		// The budget ran out while planning: no plan yet.
		reason := "budget exhausted while planning: " + budget + "; resume with a higher budget"
		r.setFlow(r.parent, FlowBudgetExhausted, reason, r.summary(FlowBudgetExhausted, reason))
		return nil
	}
	if err != nil {
		// Planning, git setup and fatal errors end the flow at once.
		r.flow.Summary = r.summary(FlowFailed, err.Error())
		r.setFlow(r.parent, FlowFailed, err.Error(), r.flow.Summary)
		if errors.Is(err, ErrFatal) {
			return err
		}
		return nil
	}
	if budget != "" {
		r.skipForBudget(ctx)
	}
	failed, approval, unfinished := false, false, false
	for _, id := range r.order {
		t := r.task(id)
		if budgetSkipped(t) || t.State == TaskRunning || t.State == TaskPending {
			unfinished = true
		}
		switch t.State {
		case TaskDone, TaskSkipped:
		case TaskNeedsApproval:
			approval = true
		case TaskBlocked:
			if r.blockedOnlyByApproval(id) {
				approval = true
			} else {
				failed = true
			}
		default: // failed, or pending/running after integrate stopped
			failed = true
		}
	}
	state := FlowDone
	switch {
	case budget != "" && unfinished && r.stop == "":
		// The budget stopped tasks that a resume with a higher budget
		// runs (failed tasks start over then too).
		state = FlowBudgetExhausted
	case failed:
		state = FlowFailed
	case approval:
		state = FlowNeedsApproval
	}
	reason := r.stop
	if state == FlowBudgetExhausted {
		// "when it stopped": calls still running then add to Spent afterwards
		// (field demo flow I8: two different figures on one screen).
		reason = "budget exhausted: " + budget + " when it stopped; resume with a higher budget (adhoc flow resume " + r.flow.ID + " --budget-usd N | --budget-tokens N)"
	}
	if state == FlowDone && r.lastCheck() == nil && r.hasWriteTasks() {
		// Every write task was integrated by an earlier run (a resume, an
		// approval re-run): its verify result died with that run, so the
		// result is checked again before the flow can be done.
		r.runCheck(ctx)
		if r.parent.Err() != nil {
			return r.parent.Err()
		}
	}
	if c := r.lastCheck(); c != nil && !c.passed() && state == FlowDone {
		state = FlowFailed
		reason = fmt.Sprintf("the verify command `%s` fails on the result (%s)", firstLine(c.cmd), c.status())
	}
	if state == FlowDone {
		r.cleanTaskWorktrees(ctx)
	}
	if reason == "" && state == FlowFailed {
		reason = "some tasks failed or were blocked; see the task states"
		if ids := r.configRefused(); len(ids) > 0 {
			reason = fmt.Sprintf("task %s changed Claude config, which flows may not commit; see adhoc flow show %s",
				strings.Join(ids, ", "), r.flow.ID)
		}
	}
	if reason == "" && state == FlowNeedsApproval {
		reason = "tasks wait for approval (adhoc flow approve)"
	}
	summary := r.synthesize(ctx, state, reason)
	r.setFlow(r.parent, state, reason, summary)
	return nil
}

// hasWriteTasks reports whether the plan has a write task.
func (r *run) hasWriteTasks() bool {
	for _, id := range r.order {
		if r.task(id).Kind == KindWrite {
			return true
		}
	}
	return false
}

// blockedOnlyByApproval reports whether task id is blocked and every
// unfinished dependency chain ends in a task waiting for approval.
func (r *run) blockedOnlyByApproval(id string) bool {
	t := r.task(id)
	if t.State != TaskBlocked {
		return false
	}
	for _, d := range t.Deps {
		switch r.task(d).State {
		case TaskDone, TaskSkipped, TaskNeedsApproval:
		case TaskBlocked:
			if !r.blockedOnlyByApproval(d) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// orphanGitWait bounds how long a run waits for the git processes an
// earlier runner left (orphanGits) before it goes on without them.
const orphanGitWait = 30 * time.Second

// waitOrphanGits waits until no git process an earlier runner started is
// still working in the flow worktree or a task worktree (a runner killed
// with SIGKILL mid-merge leaves its `git merge` running): integrate would
// otherwise find that merge half done and conclude it a second time. One
// still running after orphanGitWait is left to recoverMerge's checks.
func (r *run) waitOrphanGits(ctx context.Context) error {
	var dirs []string
	if r.flow.Worktree != "" {
		dirs = append(dirs, filepath.Clean(r.flow.Worktree))
	}
	for _, id := range r.order {
		if wt := r.task(id).Worktree; wt != "" {
			dirs = append(dirs, filepath.Clean(wt))
		}
	}
	if len(dirs) == 0 || len(orphanGits(dirs)) == 0 {
		return nil
	}
	r.flowUpdate(FlowRunning, "waiting for the git commands an earlier runner left running")
	waitUntil(ctx, orphanGitWait, func() bool { return len(orphanGits(dirs)) == 0 })
	return context.Cause(ctx)
}

// prepareGit decides where write tasks run: per-task worktrees on the
// flow branch, or (in-place mode only) the base checkout itself. A base
// checkout that is no git work tree with commits fails the flow unless it
// runs in place: write tasks never edit the user's checkout unasked.
func (r *run) prepareGit(ctx context.Context) error {
	r.inPlace = r.opts.InPlace
	hasWrite := false
	for _, id := range r.order {
		if r.task(id).Kind == KindWrite && r.task(id).State != TaskDone {
			hasWrite = true
		}
	}
	if root, err := gitx.Root(ctx, r.flow.Cwd); err == nil {
		r.repo = root
	}
	if r.inPlace || !hasWrite {
		return nil
	}
	if r.repo == "" {
		return fmt.Errorf("%s is not inside a git work tree, so the write tasks have no worktree to work in; "+
			"run `git init` and commit first, or create the flow with --in-place to let them edit the directory directly (no history to go back to)", r.flow.Cwd)
	}
	if r.flow.Worktree != "" {
		if st, err := os.Stat(r.flow.Worktree); err == nil && st.IsDir() {
			return nil // resume: reuse the flow worktree
		}
	}
	if r.flow.Branch != "" {
		// A new worktree would start a second flow branch from the base
		// commit and leave the integrated work behind.
		if ok, err := gitx.BranchExists(ctx, r.repo, r.flow.Branch); err != nil || ok {
			return fmt.Errorf("the flow worktree %s is missing; restore it with `git worktree add %s %s` and resume",
				r.flow.Worktree, r.flow.Worktree, r.flow.Branch)
		}
	}
	slug := flowBranchSlugPref + r.flow.ID
	// A runner that stopped between creating the flow worktree and
	// recording it left it behind (nothing merged into it yet): adopt it.
	path, branch, adopt, err := gitx.FindWorktree(ctx, r.layout(), r.repo, slug)
	if err != nil {
		return fmt.Errorf("look for the flow worktree: %w", err)
	}
	base := r.flow.BaseCommit
	if adopt {
		if base, err = gitx.Rev(ctx, path, "HEAD"); err != nil {
			return fmt.Errorf("the flow worktree %s: %w", path, err)
		}
	}
	if base == "" {
		head, err := gitx.Rev(ctx, r.flow.Cwd, "HEAD")
		if err != nil {
			return fmt.Errorf("the repository in %s has no commits yet, so the write tasks have no branch to start from; "+
				"commit first, or create the flow with --in-place to let them edit the directory directly", r.flow.Cwd)
		}
		base = head
	}
	if r.flow.BaseBranch == "" {
		if b, err := gitx.CurrentBranch(ctx, r.flow.Cwd); err == nil && b != "" {
			r.flow.BaseBranch = b
		} else {
			r.flow.BaseBranch = base
		}
	}
	if !adopt {
		if path, branch, err = gitx.AddWorktree(ctx, r.layout(), r.repo, slug, base); err != nil {
			return fmt.Errorf("create the flow worktree: %w", err)
		}
	}
	r.mu.Lock()
	r.flow.BaseCommit, r.flow.Branch, r.flow.Worktree = base, branch, path
	r.mu.Unlock()
	if err := r.saveFlow(ctx); err != nil {
		return err
	}
	r.flowUpdate(FlowRunning, "flow branch "+branch)
	return nil
}

// task returns a snapshot of the journal row of task id (change it with
// setTask): the scheduler and the task goroutines read rows while others
// change them.
func (r *run) task(id string) *store.FlowTask {
	r.mu.Lock()
	defer r.mu.Unlock()
	if t, ok := r.tasks[id]; ok {
		cp := *t
		return &cp
	}
	return &store.FlowTask{ID: id, State: TaskBlocked}
}

// setTask changes a task's state (and, through mut, other fields) in the
// journal and sends an update.
func (r *run) setTask(ctx context.Context, id, state, detail string, mut func(t *store.FlowTask)) {
	r.mu.Lock()
	t, ok := r.tasks[id]
	if !ok {
		r.mu.Unlock()
		return
	}
	now := r.e.now()
	if state == TaskRunning && t.State != TaskRunning {
		t.StartedAt, t.EndedAt = now, time.Time{}
	}
	if state != TaskRunning && state != TaskPending {
		t.EndedAt = now
	}
	t.State = state
	if mut != nil {
		mut(t)
	}
	cp := *t
	r.mu.Unlock()
	// The journal write uses the parent context: a fatal error cancels
	// ctx, but the final states must still be recorded.
	if err := r.e.Store.PutFlowTask(r.parent, &cp); err != nil {
		detail = strings.TrimSpace(detail + " (journal: " + err.Error() + ")")
	}
	r.send(Update{FlowID: r.flow.ID, TaskID: id, State: state, Detail: detail, At: now})
}

// progress sends a task update without changing the journal.
func (r *run) progress(id, detail string) {
	r.send(Update{FlowID: r.flow.ID, TaskID: id, State: r.task(id).State, Detail: detail, At: r.e.now()})
}

func (r *run) done(ctx context.Context, id, detail string) {
	r.setTask(ctx, id, TaskDone, detail, nil)
}

func (r *run) flowUpdate(state, detail string) {
	r.send(Update{FlowID: r.flow.ID, State: state, Detail: detail, At: r.e.now()})
}

// setFlow records the flow's state, error and summary.
func (r *run) setFlow(ctx context.Context, state, errText, summary string) {
	r.mu.Lock()
	r.flow.State, r.flow.Error = state, errText
	if summary != "" {
		r.flow.Summary = summary
	}
	r.mu.Unlock()
	detail := errText
	if err := r.saveFlow(ctx); err != nil {
		detail = strings.TrimSpace(detail + " (journal: " + err.Error() + ")")
	}
	r.flowUpdate(state, detail)
}

func (r *run) saveFlow(ctx context.Context) error {
	r.saveMu.Lock()
	defer r.saveMu.Unlock()
	r.mu.Lock()
	cp := *r.flow
	r.mu.Unlock()
	if err := r.e.Store.UpdateFlowProgress(ctx, &cp); err != nil {
		return err
	}
	r.mu.Lock()
	r.flow.UpdatedAt = cp.UpdatedAt
	r.mu.Unlock()
	return nil
}

func (r *run) send(u Update) {
	if r.events == nil {
		return
	}
	select {
	case r.events <- u:
	case <-r.parent.Done():
	}
}

// setFatal records the first fatal error and stops every worker.
func (r *run) setFatal(err error) {
	r.mu.Lock()
	if r.fatal == nil {
		r.fatal = err
	}
	r.mu.Unlock()
	r.cancel(err)
}

func (r *run) fatalErr() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.fatal
}

// stopped reports whether the run starts nothing new: integrate stopped
// the flow, a fatal error happened, or the budget is exhausted.
func (r *run) stopped() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stop != "" || r.fatal != nil || r.budget != ""
}

// haltNote is the detail of a task left with its work done but not
// verified when the run stopped (stopped).
func (r *run) haltNote() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stop == "" && r.fatal == nil && r.budget != "" {
		return "not verified: the flow's budget is exhausted"
	}
	return "not verified: the flow stopped at integrate"
}

// readsIntegrated reports whether read task t runs in a snapshot of the
// flow branch (snapshot.go): it depends (transitively) on a write task,
// so it must see the integrated changes. Other read tasks run in the base
// checkout.
func (r *run) readsIntegrated(t *store.FlowTask) bool {
	return r.snapshots() && r.hasWriteAncestor(t, map[string]bool{})
}

func (r *run) hasWriteAncestor(t *store.FlowTask, seen map[string]bool) bool {
	for _, d := range t.Deps {
		if seen[d] {
			continue
		}
		seen[d] = true
		dt := r.task(d)
		if dt.Kind == KindWrite || r.hasWriteAncestor(dt, seen) {
			return true
		}
	}
	return false
}

// verifyDir is where a write task's changes are, after integrate.
func (r *run) verifyDir() string {
	if r.inPlace || r.flow.Worktree == "" {
		return r.flow.Cwd
	}
	return r.flow.Worktree
}

func outcomeJSON(o Outcome) string {
	b, err := json.Marshal(o)
	if err != nil {
		return ""
	}
	return string(b)
}

// logPath returns a fresh log file path for one worker run, "" without
// Engine.Dir.
func (r *run) logPath(task, stage string) string {
	if r.e.Dir == "" {
		return ""
	}
	r.mu.Lock()
	r.logSeq++
	n := r.logSeq
	r.mu.Unlock()
	if task == "" {
		task = "flow"
	}
	return filepath.Join(r.e.Dir, r.flow.ID, "logs", fmt.Sprintf("%03d-%s-%s.jsonl", n, task, stage))
}

// lastLogSeq is the highest sequence number of the logs in dir
// ("<seq>-<task>-<stage>.jsonl"), 0 when there are none.
func lastLogSeq(dir string) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	last := 0
	for _, e := range entries {
		seq, _, ok := strings.Cut(e.Name(), "-")
		if !ok {
			continue
		}
		if n, err := strconv.Atoi(seq); err == nil && n > last {
			last = n
		}
	}
	return last
}

// roleNames are the roles a plan may use.
func roleNames() []string { return orchestrate.Roles() }

// configRefused returns the failed tasks when every failed task failed
// because its commit or merge would change Claude config (nil otherwise).
func (r *run) configRefused() []string {
	var ids []string
	for _, id := range r.order {
		t := r.task(id)
		if t.State != TaskFailed {
			continue
		}
		o, _ := DecodeOutcome(t.ResultJSON)
		if !strings.Contains(o.Note, ErrClaudeConfig.Error()) {
			return nil
		}
		ids = append(ids, id)
	}
	return ids
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 200 {
		s = clip200(s)
	}
	return s
}

func clip200(s string) string {
	n := 0
	for i := range s {
		if n == 200 {
			return s[:i] + "…"
		}
		n++
	}
	return s
}

// slotter is a counting semaphore.
type slotter interface {
	acquire(ctx context.Context) (release func(), err error)
}

type chanSlots chan struct{}

func newChanSlots(n int) chanSlots { return make(chanSlots, max(1, n)) }

func (c chanSlots) acquire(ctx context.Context) (func(), error) {
	select {
	case c <- struct{}{}:
		var once sync.Once
		return func() { once.Do(func() { <-c }) }, nil
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}

// fileSlots is a semaphore shared by processes: slot i is an exclusive
// flock on dir/slot-<i>.lock. The kernel drops a dead process's locks, so
// a crashed runner never leaks a slot.
//
// Waiters queue in arrival order across processes: each holds a flock on
// its own dir/wait-<time>-<pid>-<seq>.lock, and a waiter takes a slot
// only when more slots are free than live waiters are queued ahead of it
// (the oldest one just tries). Without the queue the runner that frees a slot
// would nearly always take it again (its next task asks at once while
// the other runners sleep between polls), so a flow whose max workers
// reaches the global cap would keep every other flow waiting until it
// ran out of tasks. A waiter's file is unlocked once its process is
// gone, and the next waiter that sees it removes it.
//
// A waiter polls, first after slotPollMin and backing off to slotPoll:
// a worker forked at the moment a slot is closed holds a copy of the
// slot's descriptor (and so its lock) until it execs, so a slot that was
// just freed may take a moment to become free.
type fileSlots struct {
	dir string
	n   int
}

// slotPollMin and slotPoll bound how often a waiting fileSlots.acquire
// retries.
const (
	slotPollMin = 5 * time.Millisecond
	slotPoll    = 200 * time.Millisecond
)

const waitPrefix = "wait-"

// waitSeq numbers this process's waiter files.
var waitSeq atomic.Uint64

func (s *fileSlots) acquire(ctx context.Context) (func(), error) {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return nil, err
	}
	name := fmt.Sprintf("%s%020d-%d-%d.lock", waitPrefix, time.Now().UnixNano(), os.Getpid(), waitSeq.Add(1))
	path := filepath.Join(s.dir, name)
	// Locked under a name outside the queue, then renamed into it: no
	// other waiter ever sees the file unlocked and removes it as dead.
	tmp := filepath.Join(s.dir, "new-"+name)
	w, err := os.OpenFile(tmp, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(w.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		w.Close()
		os.Remove(tmp)
		return nil, err
	}
	if err := os.Rename(tmp, path); err != nil {
		w.Close()
		os.Remove(tmp)
		return nil, err
	}
	defer func() {
		// Removed while still locked, so nobody takes it for a dead
		// waiter's file in between.
		os.Remove(path)
		w.Close()
	}()

	delay := slotPollMin
	timer := time.NewTimer(delay) // reset before each wait
	defer timer.Stop()
	for {
		if ahead := s.waitersBefore(name); ahead == 0 || ahead < s.freeSlots() {
			rel, err := s.tryTake()
			if rel != nil || err != nil {
				return rel, err
			}
		}
		timer.Reset(delay)
		select {
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		case <-timer.C:
			delay = min(2*delay, slotPoll)
		}
	}
}

// tryTake takes a free slot, or returns nil.
func (s *fileSlots) tryTake() (func(), error) {
	for i := 0; i < s.n; i++ {
		f, err := os.OpenFile(filepath.Join(s.dir, fmt.Sprintf("slot-%d.lock", i)), os.O_RDWR|os.O_CREATE, 0o600)
		if err != nil {
			return nil, err
		}
		if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
			var once sync.Once
			return func() { once.Do(func() { f.Close() }) }, nil
		}
		f.Close()
	}
	return nil, nil
}

// freeSlots counts the slots nobody holds right now (a probe: each lock
// is dropped at once).
func (s *fileSlots) freeSlots() int {
	n := 0
	for i := 0; i < s.n; i++ {
		f, err := os.OpenFile(filepath.Join(s.dir, fmt.Sprintf("slot-%d.lock", i)), os.O_RDWR|os.O_CREATE, 0o600)
		if err != nil {
			continue
		}
		if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
			n++
		}
		f.Close()
	}
	return n
}

// waitersBefore counts the live waiters queued ahead of the waiter file
// name, removing the files of dead ones.
func (s *fileSlots) waitersBefore(name string) int {
	ents, err := os.ReadDir(s.dir)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range ents { // sorted by name: oldest first
		other := e.Name()
		if other >= name {
			break
		}
		if !strings.HasPrefix(other, waitPrefix) {
			continue
		}
		p := filepath.Join(s.dir, other)
		f, err := os.OpenFile(p, os.O_RDWR, 0)
		if err != nil {
			continue // left the queue
		}
		if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
			os.Remove(p) // its waiter is gone
		} else {
			n++
		}
		f.Close()
	}
	return n
}

// ---- verify command ----

// defaultVerifyTimeout bounds one verify command run.
const defaultVerifyTimeout = 10 * time.Minute

// maxCheckOutput is how much of the verify command's output (its end)
// the reviewers and the journal see.
const maxCheckOutput = 4000

// checkResult is one run of the flow's verify command.
type checkResult struct {
	cmd      string
	exit     int
	timedOut bool
	errText  string // the command could not be started
	out      string // the end of its output
}

func (c *checkResult) passed() bool { return c.exit == 0 && !c.timedOut && c.errText == "" }

// status is PASS or FAIL with the reason.
func (c *checkResult) status() string {
	switch {
	case c.errText != "":
		return "FAIL: " + c.errText
	case c.timedOut:
		return "FAIL: timed out"
	case c.exit != 0:
		return fmt.Sprintf("FAIL: exit %d", c.exit)
	}
	return "PASS"
}

func (r *run) lastCheck() *checkResult {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.check
}

// runCheck runs the flow's verify command (Options.Verify) with sh -c in
// the directory holding the integrated changes, in its own process group
// with the workers' environment (so Cancel's sweep finds it), and records
// the result for the reviewers and the summary.
func (r *run) runCheck(ctx context.Context) {
	cmd := strings.TrimSpace(r.opts.Verify)
	if cmd == "" {
		return
	}
	r.flowUpdate(FlowRunning, StageVerify+": running "+firstLine(cmd))
	timeout := r.e.VerifyTimeout
	if timeout <= 0 {
		timeout = defaultVerifyTimeout
	}
	cctx, cancel := context.WithTimeoutCause(ctx, timeout, errCheckTimeout)
	defer cancel()
	out := &capBuffer{max: 4 << 20}
	exit, _, err := r.execGroup(cctx, "sh", r.verifyDir(), []string{"-c", cmd}, r.workerEnv("", StageVerify), out, out)
	if ctx.Err() != nil {
		return
	}
	c := &checkResult{cmd: cmd, exit: exit, out: tailBytes(out.String(), maxCheckOutput)}
	switch {
	case errors.Is(err, errCheckTimeout):
		c.timedOut = true
	case err != nil:
		c.errText = err.Error()
	}
	r.mu.Lock()
	r.check = c
	r.mu.Unlock()
	r.flowUpdate(FlowRunning, StageVerify+": `"+firstLine(cmd)+"` "+c.status())
}

var errCheckTimeout = errors.New("the verify command timed out")

// verifyNote tells a reviewer how the verify command c did (nil = none
// ran).
func verifyNote(c *checkResult) string {
	if c == nil {
		return ""
	}
	if c.passed() {
		return fmt.Sprintf("The flow's verify command `%s` passed on the merged result in the current directory.\n", firstLine(c.cmd))
	}
	return fmt.Sprintf("The flow's verify command `%s` FAILED on the merged result in the current directory (%s). The end of its output:\n```\n%s\n```\n"+
		"Fail the task if its changes caused this failure.\n", firstLine(c.cmd), c.status(), c.out)
}

// tailBytes is the end of s, at most n bytes on a rune boundary.
func tailBytes(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	cut := len(s) - n
	for cut < len(s) && !isRuneStart(s[cut]) {
		cut++
	}
	return "…" + s[cut:]
}

// ---- cleanup ----

// cleanTaskWorktrees removes, once the flow is done, the tasks' snapshots,
// the task worktrees whose branch is merged into the flow branch, and
// those branches: never
// by force (gitx.RemoveWorktree keeps a worktree with anything to lose,
// `git branch -d` an unmerged branch). The flow worktree and branch stay
// for the user to review and merge. Errors are reported, not fatal.
func (r *run) cleanTaskWorktrees(ctx context.Context) {
	if r.inPlace || r.flow.Worktree == "" || ctx.Err() != nil {
		return
	}
	for _, id := range r.order {
		// A snapshot (snapshot.go) goes unless a promoted session
		// changed something in it.
		r.dropSnapshot(id)
		t := r.task(id)
		if t.Kind != KindWrite || t.Worktree == "" || t.Branch == "" {
			continue
		}
		if ok, err := gitx.IsAncestor(ctx, r.flow.Worktree, t.Branch, "HEAD"); err != nil || !ok {
			continue
		}
		if _, err := gitx.RemoveWorktreeIn(ctx, r.flow.Cwd, t.Worktree, false); err != nil {
			r.progress(id, "cleanup: worktree "+t.Worktree+" kept: "+firstLine(err.Error()))
			continue
		}
		if err := gitx.DeleteMergedBranch(ctx, r.flow.Worktree, t.Branch); err != nil {
			r.progress(id, "cleanup: removed worktree "+t.Worktree+"; branch "+t.Branch+" kept: "+firstLine(err.Error()))
			continue
		}
		r.progress(id, "cleanup: removed worktree "+t.Worktree+" and branch "+t.Branch)
	}
}
