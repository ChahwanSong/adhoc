package flow

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/gitx"
	"github.com/ChahwanSong/adhoc/internal/store"
)

// Output caps.
const (
	maxStderr        = 64 << 10
	maxPlannerOutput = 16 << 20
	maxDepText       = 3000 // per dependency result quoted in a brief
)

// workerSpec is one headless worker run.
type workerSpec struct {
	Task      string // task id ("" for the reporter)
	Stage     string
	Role      string
	Kind      string // the task's kind: a read task runs read-only whatever its role
	Dir       string
	Brief     string
	SessionID string
	Resume    bool   // --resume SessionID instead of --session-id
	Schema    string // --json-schema (reviewer)
	// Start, if set, runs once the worker holds its slots, right before
	// claude starts (again for each rate-limit retry). It may fill in
	// Dir and Brief; an error ends the run without starting claude.
	Start func(s *workerSpec) error
}

// workerArgs is the worker command line (plan v0.8 Global Constraints):
//
//	-p --output-format stream-json --verbose --include-hook-events
//	--session-id <uuid> | --resume <uuid>
//	--permission-mode <mode> --permission-prompts none
//	--setting-sources user [<mcp flags>]
//	[--json-schema <schema>] [--allowedTools <rule>...]
//	[--disallowedTools <rule>...] [--model M] -- <brief>
//
// "--" ends the variadic rule lists before the brief.
func workerArgs(s workerSpec, mode string, allow, deny, mcp []string, model string) []string {
	args := []string{"-p", "--output-format", "stream-json", "--verbose", "--include-hook-events"}
	if s.Resume {
		args = append(args, "--resume", s.SessionID)
	} else {
		args = append(args, "--session-id", s.SessionID)
	}
	args = append(args, "--permission-mode", mode, "--permission-prompts", "none")
	args = append(args, settingSources...)
	args = append(args, mcp...)
	if s.Schema != "" {
		args = append(args, "--json-schema", s.Schema)
	}
	args = appendRules(args, allow, deny, model)
	return append(args, "--", s.Brief)
}

// settingSources makes the planner and the workers read only the user's
// settings (its env block carries the gateway): a project's
// .claude/settings*.json would otherwise load without a trust dialog in
// -p mode, with its hooks, allow rules or disableAllHooks, and a worker
// could write one into its own worktree (doctor's probe does the same).
var settingSources = []string{"--setting-sources", "user"}

// appendRules appends the allow and deny rule lists and the model.
func appendRules(args, allow, deny []string, model string) []string {
	if len(allow) > 0 {
		args = append(args, "--allowedTools")
		args = append(args, allow...)
	}
	if len(deny) > 0 {
		args = append(args, "--disallowedTools")
		args = append(args, deny...)
	}
	if model != "" {
		args = append(args, "--model", model)
	}
	return args
}

// plannerArgs is the planner command line: one --output-format json call
// whose result carries the plan in structured_output. The planner's
// permission profile is passed explicitly (a user default of
// bypassPermissions would otherwise apply).
func plannerArgs(mode string, allow, deny, mcp []string, model, prompt string) []string {
	args := []string{"-p", "--output-format", "json", "--json-schema", PlanSchema(),
		"--no-session-persistence", "--permission-mode", mode, "--permission-prompts", "none"}
	args = append(args, settingSources...)
	args = append(args, mcp...)
	args = appendRules(args, allow, deny, model)
	return append(args, "--", prompt)
}

// scrubbedWorkerEnv are inherited variables that would make a worker
// adopt the identity of a claude session adhoc itself runs in or reach
// adhoc's tmux server, plus the ones the engine sets.
var scrubbedWorkerEnv = func() map[string]bool {
	m := map[string]bool{}
	for _, k := range []string{
		"CLAUDECODE", "CLAUDE_PID", "CLAUDE_JOB_DIR", "CLAUDE_EFFORT", "AI_AGENT",
		"CLAUDE_CODE_ENTRYPOINT", "CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_SSE_PORT",
		EnvFlow, EnvFlowTask, EnvFlowStage, EnvDisableBGTasks,
		// The runner's tmux pane: a worker (or a program it runs) must
		// not reach adhoc's tmux server, where it could type into an
		// interactive session or kill the server.
		"TMUX", "TMUX_PANE", "ADHOC_SID", "ADHOC_SOCKET", "ADHOC_SSH_HOST",
	} {
		m[k] = true
	}
	return m
}()

// workerEnv is the environment of a planner or worker process.
func (r *run) workerEnv(task, stage string) []string {
	parent := os.Environ()
	env := make([]string, 0, len(parent)+len(r.e.Env)+4)
	for _, kv := range parent {
		k, _, _ := strings.Cut(kv, "=")
		if !scrubbedWorkerEnv[k] {
			env = append(env, kv)
		}
	}
	env = append(env, r.e.Env...)
	return append(env,
		EnvDisableBGTasks+"=1",
		EnvFlow+"="+r.flow.ID,
		EnvFlowTask+"="+task,
		EnvFlowStage+"="+stage,
	)
}

// execClaude runs claude in its own process group (execGroup).
func (r *run) execClaude(ctx context.Context, dir string, args, env []string, stdout io.Writer) (int, string, error) {
	return r.execGroup(ctx, r.e.claude(), dir, args, env, stdout, nil)
}

// execGroup runs a program in its own process group with stdin /dev/null.
// When ctx ends the group gets SIGTERM, then SIGKILL after KillGrace; once
// the program exits, anything it left running in its group is killed too.
// The error is ctx's cause when ctx ended, or a start failure; a non-zero
// exit is reported through the exit code (-1 for a signal). stderr is
// returned (capped) and also written to errOut when that is not nil.
//
// The program gets SIGKILL when the runner dies (Pdeathsig), so a runner
// killed with SIGKILL never leaves a worker editing on behalf of a flow
// that a later runner resumes; what such a worker started in its group
// is reaped by the next runner (RunExclusive). Pdeathsig fires when the
// thread that forked exits, so this goroutine stays on its OS thread
// until the program has exited.
func (r *run) execGroup(ctx context.Context, bin, dir string, args, env []string, stdout, errOut io.Writer) (int, string, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdout = stdout
	stderr := &capBuffer{max: maxStderr}
	if errOut != nil {
		cmd.Stderr = io.MultiWriter(stderr, errOut)
	} else {
		cmd.Stderr = stderr
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	grace := r.e.killGrace()
	cmd.Cancel = func() error {
		pgid := cmd.Process.Pid
		_ = syscall.Kill(-pgid, syscall.SIGTERM)
		time.AfterFunc(grace, func() { killGroup(pgid) })
		return nil
	}
	cmd.WaitDelay = grace + time.Second
	if err := cmd.Start(); err != nil {
		return -1, "", err
	}
	pgid := cmd.Process.Pid
	err := cmd.Wait()
	killGroup(pgid)
	if ctx.Err() != nil {
		return -1, stderr.String(), context.Cause(ctx)
	}
	if err != nil {
		var ee *exec.ExitError
		switch {
		case errors.As(err, &ee):
		case errors.Is(err, exec.ErrWaitDelay):
		default:
			return -1, stderr.String(), err
		}
	}
	return cmd.ProcessState.ExitCode(), stderr.String(), nil
}

// killGroup SIGKILLs process group pgid if it still has members. A group
// id is not reused while any member lives, so a successful probe means
// the group is still the worker's.
func killGroup(pgid int) {
	if syscall.Kill(-pgid, 0) == nil {
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
	}
}

// acquire takes a per-flow and a global worker slot.
func (r *run) acquire(ctx context.Context) (func(), error) {
	relLocal, err := r.local.acquire(ctx)
	if err != nil {
		return nil, err
	}
	relGlobal, err := r.e.globalSlots().acquire(ctx)
	if err != nil {
		relLocal()
		return nil, err
	}
	return func() { relGlobal(); relLocal() }, nil
}

// runWorker runs one worker to completion and classifies its result.
func (r *run) runWorker(ctx context.Context, s workerSpec) (Result, error) {
	release, err := r.acquire(ctx)
	if err != nil {
		return Result{}, err
	}
	defer release()
	if s.Start != nil {
		if err := s.Start(&s); err != nil {
			return Result{}, err
		}
	}

	mode, allow, deny := r.e.profile(s.Role, s.Kind, r.opts)
	args := workerArgs(s, mode, allow, deny, r.e.mcpArgs(), r.opts.Model)
	logf := openLog(r.logPath(s.Task, s.Stage))
	if logf != nil {
		defer logf.Close()
	}
	// A worker whose init event lacks the required plugin (the guard
	// hook) is stopped at once, and with it the flow: every other worker
	// would start the same way. The check fails closed: a worker that
	// gets to work (an assistant or tool event) or finishes successfully
	// without any init event is treated the same. (Init comes before
	// every assistant event in claude's stream, after hook events.)
	wctx, wcancel := context.WithCancelCause(ctx)
	defer wcancel(nil)
	initSeen, stopped := false, false
	noPlugin := func(why string) error {
		err := fmt.Errorf("%w: the %s plugin (adhoc's guard hook) %s; check %s and run adhoc once to install it",
			ErrFatal, r.e.RequirePlugin, why, "CLAUDE_CODE_PLUGIN_DIRS")
		r.setFatal(err)
		wcancel(err)
		stopped = true
		return err
	}
	onEvent := func(ev StreamEvent) {
		if r.e.RequirePlugin != "" && !stopped {
			switch {
			case ev.Type == "system" && ev.Subtype == "init":
				initSeen = true
				if !slices.Contains(ev.Plugins, r.e.RequirePlugin) {
					noPlugin("is not loaded in the workers")
				}
			case !initSeen && (ev.Type == "assistant" || ev.Type == "user"):
				noPlugin("could not be confirmed: a worker started without an init event")
			}
		}
		r.onStream(s, ev)
	}
	pr, pw := io.Pipe()
	type parsed struct {
		res Result
		err error
	}
	ch := make(chan parsed, 1)
	go func() {
		res, err := ParseStream(pr, onEvent)
		ch <- parsed{res, err}
	}()
	exit, stderr, err := r.execClaude(wctx, s.Dir, args, r.workerEnv(s.Task, s.Stage), &teeWriter{w: pw, log: logf})
	pw.Close()
	p := <-ch
	if logf != nil && strings.TrimSpace(stderr) != "" {
		fmt.Fprintf(logf, "{\"type\":\"adhoc_stderr\",\"text\":%q}\n", stderr)
	}
	if err != nil {
		return Result{}, err
	}
	res := p.res.WithExit(exit, stderr)
	r.addCost(res.CostUSD)
	if res.SessionID == "" {
		res.SessionID = s.SessionID
	}
	if r.e.RequirePlugin != "" && !initSeen && !stopped && res.OK {
		return Result{}, noPlugin("could not be confirmed: a worker finished without an init event")
	}
	return res, nil
}

// onStream turns live worker events into progress updates.
func (r *run) onStream(s workerSpec, ev StreamEvent) {
	if s.Task == "" {
		return
	}
	var detail string
	switch {
	case ev.Type == "assistant" && ev.Tool != "":
		detail = s.Stage + ": " + ev.Tool
	case ev.Type == "system" && strings.HasPrefix(ev.Subtype, "task_") && ev.Description != "":
		detail = s.Stage + ": agent " + strings.TrimPrefix(ev.Subtype, "task_") + ": " + ev.Description
	case ev.Type == "system" && ev.Subtype == "permission_denied":
		detail = s.Stage + ": denied " + ev.Tool
	default:
		return
	}
	r.progressNB(s.Task, firstLine(detail))
}

// progressNB sends a progress update unless the receiver is busy: live
// tool events are dropped rather than stalling the worker's stdout.
func (r *run) progressNB(id, detail string) {
	if r.events == nil {
		return
	}
	select {
	case r.events <- Update{FlowID: r.flow.ID, TaskID: id, State: r.task(id).State, Detail: detail, At: r.e.now()}:
	default:
	}
}

// runWithRetry runs a worker and retries rate-limit and overload errors
// (429/529) up to maxRateRetries times with Engine.Backoff, each time in a
// fresh session (a failed --session-id run may already have claimed its
// id; workerSpec.Start sees each one).
func (r *run) runWithRetry(ctx context.Context, s workerSpec) (Result, error) {
	for n := 0; ; n++ {
		res, err := r.runWorker(ctx, s)
		if err != nil || !res.Retryable() || n >= maxRateRetries {
			return res, err
		}
		d := r.e.backoff(n + 1)
		if s.Task != "" {
			r.progress(s.Task, fmt.Sprintf("%s: %s (HTTP %d); retry %d/%d in %s", s.Stage, res.Class, res.APIErrorStatus, n+1, maxRateRetries, d))
		}
		if err := sleepCtx(ctx, d); err != nil {
			return res, err
		}
		if !s.Resume {
			s.SessionID = uuid.NewString()
		}
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// work runs task id's worker (extra, when set, is the reviewer feedback
// of a retry) and judges the result. It reports whether the task's work
// succeeded; for a write task in a worktree the changes are committed on
// the task branch. A write task whose work an earlier run finished
// (Outcome.Stage worked: committed, then stopped before it was verified)
// is not run again: it goes straight on to integrate and verify.
func (r *run) work(ctx context.Context, id, extra string) bool {
	t := r.task(id)
	if extra == "" && t.Kind == KindWrite {
		if o, err := DecodeOutcome(t.ResultJSON); err == nil && o.Stage == OutcomeWorked && o.Result.OK {
			r.setTask(ctx, id, TaskRunning, StageWork+": done by an earlier run; integrating", nil)
			return true
		}
	}
	resume := t.State == TaskRunning && t.SessionUUID != "" && extra == ""
	// An approved task continues its session: the worker already did the
	// work up to the denied call.
	var approved []string
	if t.State == TaskPending && t.SessionUUID != "" && extra == "" {
		if o, err := DecodeOutcome(t.ResultJSON); err == nil && len(o.Approved) > 0 {
			approved, resume = o.Approved, true
		}
	}

	if t.Kind == KindWrite && r.inPlace {
		r.writeMu.Lock()
		defer r.writeMu.Unlock()
	}
	sid := t.SessionUUID
	if !resume {
		sid = uuid.NewString()
	}
	detail := StageWork
	switch {
	case len(approved) > 0:
		detail = StageWork + " (approved: " + firstLine(strings.Join(approved, ", ")) + ")"
	case resume:
		detail = StageWork + " (resumed)"
	}
	if extra != "" {
		detail = StageWork + " (retry after review)"
	}

	// The task's directory, session and running state are set up only
	// once it holds a worker slot: a task still queued when the run is
	// cancelled (or the machine reboots) stays as it was, without a
	// worktree and without a session id that claude never created (a
	// later Run would try to --resume it).
	var dir, brief string
	var prepErr error
	spec := workerSpec{Task: id, Stage: StageWork, Role: t.Role, Kind: t.Kind, SessionID: sid, Resume: resume}
	spec.Start = func(s *workerSpec) error {
		if dir == "" {
			if dir, prepErr = r.workDir(ctx, id); prepErr != nil {
				return prepErr
			}
			r.setTask(ctx, id, TaskRunning, detail, func(t *store.FlowTask) {
				// Attempt counts the task's work runs that a review
				// asked for (plus the first): a resume, an approval or a
				// rerun after the flow stopped elsewhere is no new
				// attempt, so it never uses up the review retry.
				if t.Attempt == 0 || extra != "" {
					t.Attempt++
				}
				t.SessionUUID = s.SessionID
				if o, err := DecodeOutcome(t.ResultJSON); err == nil && o.Stage != "" {
					o.Stage = ""
					t.ResultJSON = outcomeJSON(o)
				}
			})
			switch {
			case len(approved) > 0:
				brief = approvedBrief(id, approved)
			case resume:
				brief = resumeBrief(id)
			default:
				brief = r.taskBrief(r.task(id), extra)
			}
		} else if s.SessionID != r.task(id).SessionUUID {
			// A rate-limit retry (or a session claude never created)
			// runs in a fresh session.
			r.setTask(ctx, id, TaskRunning, "", func(t *store.FlowTask) { t.SessionUUID = s.SessionID })
		}
		s.Dir, s.Brief = dir, brief
		return nil
	}
	res, err := r.runWithRetry(ctx, spec)
	if err == nil && prepErr == nil && spec.Resume && res.Class == ClassNoSession {
		// The journal names a session claude never stored (the runner
		// stopped while the worker was starting): start the task over in
		// a fresh session, in the same directory, with its full brief.
		r.progress(id, StageWork+": the session to resume does not exist; starting the task over")
		// A review retry whose session never got stored still owes the
		// reviewer's issues to the worker.
		note := ""
		if o, err := DecodeOutcome(r.task(id).ResultJSON); err == nil && o.Review != nil && !o.Review.Passed() {
			note = retryNote(*o.Review)
		}
		brief = r.taskBrief(r.task(id), note)
		spec.Resume, spec.SessionID = false, uuid.NewString()
		res, err = r.runWithRetry(ctx, spec)
	}
	switch {
	case prepErr != nil:
		if ctx.Err() == nil {
			r.setTask(ctx, id, TaskFailed, "worktree: "+prepErr.Error(), func(t *store.FlowTask) {
				t.ResultJSON = outcomeJSON(Outcome{Note: "worktree: " + prepErr.Error()})
			})
		}
		return false
	case err != nil:
		r.workStopped(ctx, id, err)
		return false
	}
	return r.judgeWork(ctx, id, dir, res)
}

// workDir is the directory task id's worker runs in: its worktree (made
// on first use) for a write task, the base checkout in place.
func (r *run) workDir(ctx context.Context, id string) (string, error) {
	t := r.task(id)
	switch {
	case t.Kind != KindWrite:
		return r.readDir(t), nil
	case r.inPlace:
		return r.flow.Cwd, nil
	}
	return r.taskWorktree(ctx, id)
}

// workStopped handles a worker that did not finish: a fatal error
// elsewhere puts the task back to pending, a cancelled run leaves it
// running (a later Run resumes it), anything else fails it.
func (r *run) workStopped(ctx context.Context, id string, err error) {
	switch {
	case r.fatalErr() != nil:
		r.setTask(ctx, id, TaskPending, "stopped: "+firstLine(r.fatalErr().Error()), nil)
	case r.parent.Err() != nil:
	default:
		r.setTask(ctx, id, TaskFailed, "start claude: "+err.Error(), func(t *store.FlowTask) {
			o, _ := DecodeOutcome(t.ResultJSON)
			o.Note = "start claude: " + err.Error()
			t.ResultJSON = outcomeJSON(o)
		})
	}
}

// judgeWork records a work result and reports whether it succeeded.
func (r *run) judgeWork(ctx context.Context, id, dir string, res Result) bool {
	t := r.task(id)
	prev, _ := DecodeOutcome(t.ResultJSON)
	out := Outcome{Result: res, Base: prev.Base}
	switch {
	case res.OK:
		detail := "work done"
		if t.Kind == KindWrite && !r.inPlace {
			committed, err := gitx.CommitAll(ctx, dir, commitMessage(r.flow.ID, t))
			if err != nil {
				out.Note = "commit: " + err.Error()
				r.setTask(ctx, id, TaskFailed, out.Note, func(t *store.FlowTask) { t.ResultJSON = outcomeJSON(out) })
				return false
			}
			if !committed {
				detail = "work done (no file changes)"
			}
		}
		if t.Kind == KindWrite {
			out.Stage = OutcomeWorked
		}
		r.setTask(ctx, id, TaskRunning, detail, func(t *store.FlowTask) { t.ResultJSON = outcomeJSON(out) })
		return true
	case res.Class == ClassDenied:
		r.setTask(ctx, id, TaskNeedsApproval, "permission denied: "+denialText(res.Denials), func(t *store.FlowTask) {
			t.ResultJSON = outcomeJSON(out)
		})
	case res.Fatal():
		msg := fmt.Sprintf("%s error: %s", res.Class, firstLine(res.Text))
		r.setTask(ctx, id, TaskFailed, msg, func(t *store.FlowTask) { t.ResultJSON = outcomeJSON(out) })
		r.setFatal(fmt.Errorf("%w: task %s: %s; %s", ErrFatal, id, msg, res.Hint()))
	default:
		msg := res.Class + ": " + firstLine(res.Text)
		if h := res.Hint(); h != "" {
			msg += " (" + h + ")"
		}
		r.setTask(ctx, id, TaskFailed, msg, func(t *store.FlowTask) { t.ResultJSON = outcomeJSON(out) })
	}
	return false
}

func denialText(ds []Denial) string {
	parts := make([]string, 0, len(ds))
	for _, d := range ds {
		parts = append(parts, firstLine(d.Tool+": "+d.Input))
	}
	return strings.Join(parts, "; ")
}

func commitMessage(flowID string, t *store.FlowTask) string {
	return fmt.Sprintf("flow %s: %s\n\n%s\n\nadhoc flow task %s (role %s)", flowID, t.ID, firstLine(t.Title), t.ID, CanonicalRole(t.Role))
}

// ---- planner ----

// plan runs the planner, validates its plan (one repair round with the
// validation errors) and writes the tasks to the journal. No worker
// starts before the plan is valid.
func (r *run) plan(ctx context.Context) error {
	r.setFlow(ctx, FlowPlanning, "", "")
	prompt := plannerPrompt(r.flow.Goal, r.opts, r.workerPermissions())
	p, raw, problems, err := r.askPlanner(ctx, prompt)
	var failed *plannerFailure
	if errors.As(err, &failed) {
		// claude itself gave up on the structured output (or failed
		// for no recognised reason): one repair round with its error.
		problems, err = []string{failed.msg}, nil
	}
	if err != nil {
		return err
	}
	if len(problems) > 0 {
		r.flowUpdate(FlowPlanning, fmt.Sprintf("the plan has %d problem(s); asking the planner to repair it", len(problems)))
		p, _, problems, err = r.askPlanner(ctx, repairPrompt(prompt, raw, problems))
		if err != nil {
			return err
		}
		if len(problems) > 0 {
			return fmt.Errorf("the planner returned an invalid plan after one repair attempt:\n- %s", strings.Join(problems, "\n- "))
		}
	}
	tasks := make([]store.FlowTask, len(p.Tasks))
	for i, t := range p.Tasks {
		tasks[i] = store.FlowTask{ID: t.ID, Seq: i, Title: t.Title, Role: CanonicalRole(t.Role), Kind: t.Kind,
			Deps: t.Deps, Brief: t.Brief, Acceptance: t.Acceptance, Files: t.Files, State: TaskPending}
	}
	if err := r.e.Store.ReplaceFlowTasks(ctx, r.flow.ID, tasks); err != nil {
		return err
	}
	r.mu.Lock()
	r.flow.Notes = p.Notes
	r.mu.Unlock()
	if err := r.saveFlow(ctx); err != nil {
		return err
	}
	r.flowUpdate(FlowPlanning, fmt.Sprintf("plan: %d tasks", len(tasks)))
	return nil
}

// askPlanner makes one planner call and returns the plan, its raw JSON
// and the validation problems (empty = valid).
func (r *run) askPlanner(ctx context.Context, prompt string) (Plan, string, []string, error) {
	res, err := r.callPlanner(ctx, prompt)
	if err != nil {
		return Plan{}, "", nil, err
	}
	raw := string(res.Structured)
	if raw == "" {
		raw = stripFences(res.Text)
	}
	if res.Class == ClassDenied {
		// The planner's read-only profile denies tools it may have
		// tried (WebFetch, Bash): a plan that came back anyway is used;
		// without one, a repair round. There is no task to approve, so
		// the approval hint does not apply.
		r.flowUpdate(FlowPlanning, "planner: denied "+firstLine(denialText(res.Denials)))
		if _, err := ParsePlan([]byte(raw)); len(res.Structured) == 0 && err != nil {
			return Plan{}, "", nil, &plannerFailure{msg: "the planner returned no plan (its tool calls were denied: " +
				firstLine(denialText(res.Denials)) + "); plan from what you can read"}
		}
	} else if !res.OK {
		msg := fmt.Sprintf("planner failed (%s): %s", res.Class, firstLine(res.Text))
		if h := res.Hint(); h != "" {
			msg += "; " + h
		}
		if res.Fatal() {
			return Plan{}, "", nil, fmt.Errorf("%w: %s", ErrFatal, msg)
		}
		if res.Class == ClassUnknown {
			return Plan{}, "", nil, &plannerFailure{msg: msg}
		}
		return Plan{}, "", nil, errors.New(msg)
	}
	p, err := ParsePlan([]byte(raw))
	if err != nil {
		return Plan{}, raw, []string{err.Error()}, nil
	}
	var problems []string
	for _, e := range Validate(p, roleNames()) {
		problems = append(problems, e.Error())
	}
	return p, raw, problems, nil
}

// plannerFailure is a planner call that ended with an error result of no
// recognised class (for instance error_max_structured_output_retries):
// worth one repair round.
type plannerFailure struct{ msg string }

func (e *plannerFailure) Error() string { return e.msg }

// callPlanner runs the planner call with rate-limit retries.
func (r *run) callPlanner(ctx context.Context, prompt string) (Result, error) {
	mode, allow, deny := r.e.profile("planner", KindRead, Options{})
	args := plannerArgs(mode, allow, deny, r.e.mcpArgs(), r.opts.Model, prompt)
	for n := 0; ; n++ {
		res, err := r.plannerOnce(ctx, args)
		if err != nil || !res.Retryable() || n >= maxRateRetries {
			return res, err
		}
		d := r.e.backoff(n + 1)
		r.flowUpdate(FlowPlanning, fmt.Sprintf("planner: %s (HTTP %d); retry %d/%d in %s", res.Class, res.APIErrorStatus, n+1, maxRateRetries, d))
		if err := sleepCtx(ctx, d); err != nil {
			return res, err
		}
	}
}

func (r *run) plannerOnce(ctx context.Context, args []string) (Result, error) {
	release, err := r.acquire(ctx)
	if err != nil {
		return Result{}, err
	}
	defer release()
	logf := openLog(r.logPath("", StagePlan))
	if logf != nil {
		defer logf.Close()
	}
	out := &capBuffer{max: maxPlannerOutput}
	exit, stderr, err := r.execClaude(ctx, r.flow.Cwd, args, r.workerEnv("", StagePlan), &teeWriter{w: out, log: logf})
	if err != nil {
		return Result{}, err
	}
	res := Classify(exit, out.Bytes(), stderr)
	r.addCost(res.CostUSD)
	return res, nil
}

// stripFences removes a ```json fence around text.
func stripFences(s string) string {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "```") {
		return s
	}
	s = strings.TrimPrefix(s, "```")
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[i+1:]
	}
	return strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(s), "```"))
}

// plannerPrompt asks for a TaskPlan for goal. perms describes what the
// workers of each role may do (workerPermissions), so the planner does not
// write briefs or acceptance criteria that only a denied tool call could
// satisfy.
func plannerPrompt(goal string, o Options, perms string) string {
	var b strings.Builder
	b.WriteString("You are the planner of adhoc's flow engine. Split the goal below into a small plan of tasks for headless worker agents, " +
		"and return it as the structured output (the TaskPlan JSON schema). Do not do the work yourself and do not modify any files: only inspect the repository as needed.\n\n")
	b.WriteString("Goal:\n")
	b.WriteString(goal)
	b.WriteString("\n\nRules:\n")
	b.WriteString("- Use as few tasks as the goal needs (at most 30); every task must be self-contained, because each worker starts with no other context than its brief and the results of its dependencies.\n")
	b.WriteString("- id: unique, short kebab-case (e.g. add-readme-usage). deps: ids of tasks that must finish first; no cycles.\n")
	fmt.Fprintf(&b, "- role: one of %s.\n", strings.Join(bareRoles(roleNames()), ", "))
	b.WriteString("- kind \"read\" only inspects (explore, research, review); kind \"write\" changes files and must list every repository-relative file it changes in files.\n")
	b.WriteString("- Write tasks without a dependency between them run in parallel in separate git worktrees and are merged afterwards: when two write tasks change the same file, make one depend on the other.\n")
	b.WriteString("- Add a dependency only when a task changes the same file as another or needs its result (for example a name or an interface it defines); otherwise leave the tasks independent so they run in parallel.\n")
	b.WriteString("- Every task costs a separate worker, and every write task a review: put changes to the same files into one task unless they need different roles; split work only when the parts can run in parallel (different files) or one needs another's result.\n")
	b.WriteString("- Every write task is reviewed against its acceptance criteria after it is merged, by a reviewer who reads the changed files and the diff, so write concrete acceptance criteria that can be checked by reading the files.\n")
	b.WriteString("- Do not add a task that writes a report or summary of the flow into the repository unless the goal names such a file: adhoc writes the flow's summary itself.\n")
	if !o.AllowRemote {
		b.WriteString("- remote-ops tasks will be skipped in this flow (remote work is not allowed); avoid them.\n")
	}
	b.WriteString("- Put assumptions and anything the integrator should know in notes.\n")
	if perms != "" {
		b.WriteString("\nWorker permissions. Workers run unattended: a tool call outside these permissions is denied, and the task then stops until a human approves it.\n")
		b.WriteString(perms)
		b.WriteString("Fit every brief and acceptance criterion to these permissions: do not ask a worker to run commands it may not run (running a script or a program, " +
			"changing file modes, installing packages, ad-hoc checks) or to prove its work by executing it, unless the goal cannot be reached otherwise.\n")
	}
	return b.String()
}

// workerPermissions describes, for the planner, what the workers of each
// role may do in this flow: one line per group of roles with the same
// permission mode and allow rules.
func (r *run) workerPermissions() string {
	type group struct {
		roles []string
		text  string
	}
	var groups []*group
	for _, role := range bareRoles(roleNames()) {
		if role == "planner" || role == remoteRole && !r.opts.AllowRemote {
			continue
		}
		mode, allow, deny := r.e.role(role, r.opts)
		text := permissionText(mode, allow, deny)
		var g *group
		for _, x := range groups {
			if x.text == text {
				g = x
			}
		}
		if g == nil {
			g = &group{text: text}
			groups = append(groups, g)
		}
		g.roles = append(g.roles, role)
	}
	var b strings.Builder
	for _, g := range groups {
		fmt.Fprintf(&b, "- %s: %s\n", strings.Join(g.roles, ", "), g.text)
	}
	return b.String()
}

// permissionText is a one-line description of a permission profile.
func permissionText(mode string, allow, deny []string) string {
	var bash, tools []string
	for _, a := range allow {
		switch {
		case strings.HasPrefix(a, "Bash("):
			bash = append(bash, a)
		case a == "Read" || a == "Grep" || a == "Glob":
		default:
			tools = append(tools, a)
		}
	}
	noEdits := slices.Contains(deny, "Edit") && slices.Contains(deny, "Write")
	noShell := slices.Contains(deny, "Bash")
	cmds := "no shell commands"
	if len(bash) > 0 {
		cmds = "shell commands only when they match " + strings.Join(bash, ", ") + " (these run the repository's own code)"
	}
	extra := ""
	if len(tools) > 0 {
		extra = "; also " + strings.Join(tools, ", ")
	}
	switch {
	case noEdits && noShell:
		return "read and search files only (Read, Grep, Glob): no edits, no shell commands" + extra
	case mode == config.ModeBypass && noEdits:
		return "read files and run shell commands, but no edits (adhoc's guard denies destructive local commands and remote commands)" + extra
	case mode == config.ModeBypass:
		return "any tool (adhoc's guard denies destructive local commands and remote commands)"
	case noEdits:
		return "read and search files only, no edits; " + cmds + extra
	case mode == config.ModePlan:
		return "read and search files only: no edits, no commands"
	case mode == config.ModeAcceptEdits:
		return "read and edit files in their working directory; " + cmds + extra
	}
	return "read files; edits need approval; " + cmds + extra
}

// repairPrompt asks the planner to fix its invalid plan.
func repairPrompt(prompt, raw string, problems []string) string {
	var b strings.Builder
	b.WriteString(prompt)
	b.WriteString("\nYour previous plan was rejected by the validator:\n")
	for _, p := range problems {
		b.WriteString("- ")
		b.WriteString(p)
		b.WriteByte('\n')
	}
	if raw != "" {
		b.WriteString("\nPrevious plan:\n")
		b.WriteString(clipBytes(raw, 20000))
		b.WriteByte('\n')
	}
	b.WriteString("\nReturn a corrected plan that fixes every problem.\n")
	return b.String()
}

// taskBrief is the prompt of a task's worker.
func (r *run) taskBrief(t *store.FlowTask, extra string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You are the %s worker for task %q of an adhoc flow. You run non-interactively: nobody can answer questions or permission prompts, "+
		"so do not ask; make reasonable assumptions and state them in your report.\n\n", CanonicalRole(t.Role), t.ID)
	b.WriteString("Flow goal:\n")
	b.WriteString(r.flow.Goal)
	b.WriteString("\n\nYour task: ")
	b.WriteString(t.Title)
	b.WriteString("\n")
	b.WriteString(t.Brief)
	b.WriteString("\n")
	if strings.TrimSpace(t.Acceptance) != "" {
		b.WriteString("\nAcceptance criteria:\n")
		b.WriteString(t.Acceptance)
		b.WriteString("\n")
	}
	if t.Kind == KindWrite {
		if len(t.Files) > 0 {
			b.WriteString("\nFiles this task is expected to change: ")
			b.WriteString(strings.Join(t.Files, ", "))
			b.WriteString("\n")
		}
		b.WriteString("Work only inside the current directory. Do not commit, push, switch branches or change git configuration: adhoc commits and integrates your changes.\n")
		if base := r.flow.BaseCommit; base != "" && !r.inPlace {
			fmt.Fprintf(&b, "This flow started from commit %s; your directory starts from the flow branch, which holds every task merged so far "+
				"(`git diff %s` shows all of them, plain `git diff` only your own edits).\n", shortSHA(base), shortSHA(base))
		}
	} else {
		b.WriteString("\nThis is a read-only task: do not create, modify or delete any files.\n")
	}
	if rule := r.permissionNote(t.Role, t.Kind); rule != "" {
		b.WriteString(rule)
	}
	if deps := r.depResults(t); deps != "" {
		b.WriteString("\nResults of the tasks this one depends on:\n")
		b.WriteString(deps)
	}
	if extra != "" {
		b.WriteString("\n")
		b.WriteString(extra)
	}
	b.WriteString("\nEnd with a short report in the language of the flow goal: what you changed or found, and anything left undone.\n")
	return b.String()
}

// permissionNote tells a worker which tool calls run without approval: in
// -p every other call is denied automatically and the task then waits for
// approval, so a worker should not try them (for instance to "verify" its
// work with an arbitrary shell command).
func (r *run) permissionNote(role, kind string) string {
	mode, allow, deny := r.e.profile(role, kind, r.opts)
	noEdits := slices.Contains(deny, "Edit")
	switch {
	case noEdits && slices.Contains(deny, "Bash"):
		return "Permissions: you run read-only: use the Read, Grep and Glob tools; there are no editing tools and no shell.\n"
	case mode == config.ModeBypass && noEdits:
		return "Permissions: you run read-only: there are no editing tools; do not run commands that change files.\n"
	case mode == config.ModeBypass:
		return ""
	case mode == config.ModePlan:
		return "Permissions: you run in read-only plan mode; do not try to edit files or run commands that change anything.\n"
	}
	var bash []string
	for _, a := range allow {
		if strings.HasPrefix(a, "Bash(") {
			bash = append(bash, a)
		}
	}
	note := "Permissions: file edits inside the current directory are allowed. Look at files with the Read, Grep and Glob tools, not with shell commands. "
	if noEdits {
		note = "Permissions: you run read-only (there are no editing tools). Look at files with the Read, Grep and Glob tools, not with shell commands. "
	}
	if len(bash) > 0 {
		note += "The only shell commands that run without approval match: " + strings.Join(bash, ", ") +
			" (a command joined with &&, ; or | runs only when every part matches). "
	} else {
		note += "Shell commands are not pre-approved. "
	}
	return note + "Any other command is denied automatically and the task then waits for a human approval. " +
		"Run such a command only when the task cannot be completed without it (for example chmod +x on a script the task asks for): " +
		"a human can approve it and you continue from there. Never run a command that is not pre-approved just to check or test your work " +
		"(running the program, syntax checks, listings): verify by reading the files; a reviewer checks the result afterwards.\n"
}

// depResults quotes the result text of t's dependencies.
func (r *run) depResults(t *store.FlowTask) string {
	var b strings.Builder
	for _, d := range t.Deps {
		dt := r.task(d)
		o, _ := DecodeOutcome(dt.ResultJSON)
		text := strings.TrimSpace(o.Result.Text)
		if text == "" {
			text = "(no report)"
		}
		fmt.Fprintf(&b, "### %s: %s\n%s\n", d, firstLine(dt.Title), clipBytes(text, maxDepText))
	}
	return b.String()
}

// retryNote appends a rejected review to a retry brief.
func retryNote(v Verdict) string {
	var b strings.Builder
	b.WriteString("A reviewer rejected your previous attempt at this task (the changes are already in the current directory). Fix these issues:\n")
	if len(v.Issues) == 0 {
		b.WriteString("- (the reviewer gave no details; re-check the acceptance criteria)\n")
	}
	for _, i := range v.Issues {
		b.WriteString("- ")
		b.WriteString(firstLine(i))
		b.WriteByte('\n')
	}
	return b.String()
}

// resumeBrief continues a worker interrupted by a restart (the session
// restore rule of spec §6.7).
func resumeBrief(id string) string {
	return fmt.Sprintf("[adhoc flow, task %s] %s", id, config.DefaultResumePrompt)
}

// approvedBrief continues a worker whose denied tool calls a human
// approved (Journal.Approve).
func approvedBrief(id string, rules []string) string {
	return fmt.Sprintf("[adhoc flow, task %s] A human approved these permission rules for your role in this flow: %s. "+
		"The tool calls that were denied before are allowed now: retry them, then finish the task. "+
		"Do not repeat steps that already succeeded.", id, strings.Join(rules, ", "))
}

func clipBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !isRuneStart(s[n]) {
		n--
	}
	return s[:n] + "\n[truncated]"
}

func isRuneStart(b byte) bool { return b&0xC0 != 0x80 }

// ---- small io helpers ----

// capBuffer keeps the first max bytes written and discards the rest.
type capBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
	max int
}

func (c *capBuffer) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if room := c.max - c.buf.Len(); room > 0 {
		c.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func (c *capBuffer) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

func (c *capBuffer) Bytes() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return bytes.Clone(c.buf.Bytes())
}

// teeWriter writes to w and, best effort, to log: a log write error never
// stops the worker's output.
type teeWriter struct {
	w   io.Writer
	log *os.File
}

func (t *teeWriter) Write(p []byte) (int, error) {
	if t.log != nil {
		if _, err := t.log.Write(p); err != nil {
			t.log = nil
		}
	}
	return t.w.Write(p)
}

// openLog creates a worker log file (nil when path is "" or on error).
func openLog(path string) *os.File {
	if path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return nil
	}
	return f
}
