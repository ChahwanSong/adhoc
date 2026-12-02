package cli

// This file holds `adhoc flow` (plan v0.8 Task 3): new, list, show, logs,
// resume, cancel, approve, promote and the internal run. Flows live in the
// journal (the store's flows/flow_tasks tables), which these commands
// read and change directly; the daemon only starts runners (flow.start:
// `adhoc flow run <id>` in a hidden tmux window, so a flow survives the
// terminal) and creates the interactive session of a promote.
//
// Everything a flow records may hold model text (task results, notes,
// errors, worker logs), so every line printed here goes through oneLine
// or cleanErrorText first.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ChahwanSong/adhoc/internal/flow"
	"github.com/ChahwanSong/adhoc/internal/gitx"
	"github.com/ChahwanSong/adhoc/internal/paths"
	"github.com/ChahwanSong/adhoc/internal/plugin"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/store"
)

const flowUsage = "flow: want new|list|show|logs|resume|cancel|approve|promote (see 'adhoc help')"

// Timing of `flow show --follow` and the runner's update forwarding.
const (
	flowFollowPoll   = 500 * time.Millisecond
	flowUpdateQueue  = 256
	flowUpdateCall   = 2 * time.Second
	flowRedialPeriod = 2 * time.Second
	flowGoalWidth    = 60
)

func (a *app) cmdFlow(args []string) error {
	if len(args) == 0 {
		return usagef(flowUsage)
	}
	rest := args[1:]
	switch args[0] {
	case "new":
		return a.flowNew(rest)
	case "list", "ls":
		return a.flowList(rest)
	case "show":
		return a.flowShow(rest)
	case "logs":
		return a.flowLogs(rest)
	case "resume":
		return a.flowResume(rest)
	case "cancel":
		return a.flowCancel(rest)
	case "approve":
		return a.flowApprove(rest)
	case "promote":
		return a.flowPromote(rest)
	case "run":
		return a.flowRun(rest)
	}
	return usagef("flow: unknown subcommand %q; %s", args[0], flowUsage[len("flow: "):])
}

// flowJournal opens the store and returns the journal on it.
func (a *app) flowJournal() (paths.Paths, *flow.Journal, func(), error) {
	p, err := a.paths()
	if err != nil {
		return p, nil, nil, err
	}
	if err := p.Ensure(); err != nil {
		return p, nil, nil, err
	}
	st, err := store.Open(p.DBFile)
	if err != nil {
		return p, nil, nil, err
	}
	return p, &flow.Journal{Store: st, Dir: p.FlowsDir}, func() { st.Close() }, nil
}

// startFlow asks the daemon to run flow id in its hidden window.
func (a *app) startFlow(p paths.Paths, id string) (rpc.FlowStartResult, error) {
	var res rpc.FlowStartResult
	err := callAt(p, rpc.MethodFlowStart, rpc.FlowStartParams{ID: id}, &res)
	if err != nil {
		return res, fmt.Errorf("flow %s is recorded but not started: %w\n"+
			"start adhoc and run 'adhoc flow resume %s', or run it in this terminal with 'adhoc flow run %s'", id, err, id, id)
	}
	return res, nil
}

func (a *app) reportStart(id string, res rpc.FlowStartResult) {
	switch {
	case res.Started:
		fmt.Fprintf(a.stdout, "flow %s running in window flow-%s; follow it with 'adhoc flow show %s --follow'\n", id, id, id)
	default:
		fmt.Fprintf(a.stdout, "flow %s: its runner is already active\n", id)
	}
}

// flowMaxWorkersHelp says what --max-workers (config flow.max_workers,
// formerly max-par) limits.
const flowMaxWorkersHelp = "most claude processes this flow runs at once (planner, task workers, reviewers, resolver, reporter); all flows together are also capped at CPUs/2"

// flowNew handles `flow new "<goal>" [--cwd D] [--max-workers N] [--in-place]
// [--allow-remote] [--yolo] [--model M] [--report] [--verify CMD]
// [--budget-usd X] [--budget-tokens N] [--budget-hard]
// [--allow-claude-config]`.
func (a *app) flowNew(args []string) error {
	fs := flag.NewFlagSet("flow new", flag.ContinueOnError)
	cwd := fs.String("cwd", "", "directory the flow works in (default: current)")
	maxWorkers := fs.Int("max-workers", 0, flowMaxWorkersHelp+" (default: config flow.max_workers)")
	maxParOld := fs.Int("max-par", 0, "deprecated: the old name of --max-workers")
	inPlace := fs.Bool("in-place", false, "run write tasks one at a time in the checkout, without worktrees")
	allowRemote := fs.Bool("allow-remote", false, "run remote-ops tasks")
	yolo := fs.Bool("yolo", false, "write-task workers run with bypassPermissions (read tasks keep the default mode, read-only roles stay read-only; the guard hook denies destructive local and dangerous remote commands)")
	model := fs.String("model", "", "model of every claude the flow runs (planner, workers, reviewers, resolver, reporter), passed verbatim to claude --model: an alias such as sonnet or an id your gateway serves such as glm-5.3 (default: config flow.model, else claude's own default)")
	report := fs.Bool("report", false, "write an HTML report at the end")
	verify := fs.String("verify", "", "shell command run on the merged result after each integrate, e.g. 'go test ./...' (default: config flow.verify)")
	budgetUSD := fs.Float64("budget-usd", 0, "cost ceiling of the flow in USD; no new worker starts once reached (default: config flow.budget_usd; 0 = none)")
	budgetTokens := fs.Int64("budget-tokens", 0, "token ceiling of the flow, cache reads and writes included: even a trivial claude call counts about 30k tokens (default: config flow.budget_tokens; 0 = none)")
	budgetHard := fs.Bool("budget-hard", false, "also stop the running claude calls when a ceiling is reached (they resume after the budget is raised)")
	allowClaudeConfig := fs.Bool("allow-claude-config", false, "let workers create, change or delete .claude/ and .mcp.json files and commit them (they load hooks and MCP servers into sessions that open the result)")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	set := map[string]bool{}
	fs.Visit(func(fl *flag.Flag) { set[fl.Name] = true })
	if set["max-par"] {
		if set["max-workers"] && *maxParOld != *maxWorkers {
			return usagef("flow new: --max-par is the old name of --max-workers; give only --max-workers")
		}
		*maxWorkers = *maxParOld
	}
	if err := checkBudgetFlags(*budgetUSD, *budgetTokens, "flow new"); err != nil {
		return err
	}
	goal := strings.TrimSpace(strings.Join(pos, " "))
	if goal == "" {
		return usagef(`flow new: want "<goal>"`)
	}
	if *maxWorkers < 0 {
		return usagef("flow new: --max-workers must be positive")
	}
	if strings.HasPrefix(strings.TrimSpace(*model), "-") {
		return usagef("flow new: invalid --model %q", *model)
	}
	dir := *cwd
	if dir == "" {
		if dir, err = os.Getwd(); err != nil {
			return err
		}
	}
	if dir, err = filepath.Abs(dir); err != nil {
		return err
	}
	p, j, closeStore, err := a.flowJournal()
	if err != nil {
		return err
	}
	defer closeStore()
	o := flow.Options{MaxWorkers: *maxWorkers, InPlace: *inPlace, AllowRemote: *allowRemote, Yolo: *yolo,
		Model: strings.TrimSpace(*model), Report: *report, Verify: strings.TrimSpace(*verify), BudgetHard: *budgetHard,
		AllowClaudeConfig: *allowClaudeConfig}
	// The budget is fixed when the flow is created (a later config change
	// does not move it): the flags, else the config defaults.
	cfg, err := a.loadFlowConfig(p, set["budget-usd"] && set["budget-tokens"])
	if err != nil {
		return err
	}
	o.BudgetUSD, o.BudgetTokens = cfg.Flow.BudgetUSD, cfg.Flow.BudgetTokens
	if set["budget-usd"] {
		o.BudgetUSD = *budgetUSD
	}
	if set["budget-tokens"] {
		o.BudgetTokens = *budgetTokens
	}
	if o.BudgetHard && !o.Budgeted() {
		fmt.Fprintln(a.stderr, "adhoc: warning: --budget-hard has no effect without a budget (--budget-usd, --budget-tokens or config flow.budget_*)")
	}
	f, err := j.Create(context.Background(), goal, dir, o)
	if err != nil {
		return err
	}
	fmt.Fprintf(a.stdout, "flow %s created\n", f.ID)
	res, err := a.startFlow(p, f.ID)
	if err != nil {
		return err
	}
	a.reportStart(f.ID, res)
	return nil
}

// flowRow is one flow of `flow list --json`.
type flowRow struct {
	ID       string    `json:"id"`
	State    string    `json:"state"`
	Goal     string    `json:"goal"`
	Cwd      string    `json:"cwd"`
	Done     int       `json:"done"`
	Total    int       `json:"total"`
	Running  bool      `json:"running"`
	Created  time.Time `json:"created"`
	Updated  time.Time `json:"updated"`
	Error    string    `json:"error,omitempty"`
	Worktree string    `json:"worktree,omitempty"`
}

// flowList handles `flow list [--json]`.
func (a *app) flowList(args []string) error {
	fs := flag.NewFlagSet("flow list", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print JSON")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return usagef("flow list: want no arguments")
	}
	_, j, closeStore, err := a.flowJournal()
	if err != nil {
		return err
	}
	defer closeStore()
	ctx := context.Background()
	flows, err := j.Store.ListFlows(ctx)
	if err != nil {
		return err
	}
	out := make([]flowRow, 0, len(flows))
	for _, f := range flows {
		tasks, err := j.Store.ListFlowTasks(ctx, f.ID)
		if err != nil {
			return err
		}
		done, total := flow.Progress(tasks)
		out = append(out, flowRow{ID: f.ID, State: f.State, Goal: f.Goal, Cwd: f.Cwd, Done: done, Total: total,
			Running: j.RunnerActive(f.ID), Created: f.CreatedAt, Updated: f.UpdatedAt, Error: f.Error, Worktree: f.Worktree})
	}
	if *asJSON {
		enc := json.NewEncoder(a.stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(out)
	}
	if len(out) == 0 {
		fmt.Fprintln(a.stdout, "no flows (start one with 'adhoc flow new \"<goal>\"')")
		return nil
	}
	rows := [][]string{{"ID", "STATE", "TASKS", "AGE", "GOAL"}}
	now := time.Now()
	for _, r := range out {
		state := r.State
		if r.Running && !flow.Final(state) {
			state += "*"
		}
		rows = append(rows, []string{r.ID, state, fmt.Sprintf("%d/%d", r.Done, r.Total),
			shortAge(now.Sub(r.Created)), clipRunes(oneLine(r.Goal), flowGoalWidth)})
	}
	writeColumns(a.stdout, rows, 2)
	return nil
}

// shortAge formats a duration as 45s, 12m, 3h or 2d.
func shortAge(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", max(0, int(d.Seconds())))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

func clipRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

// flowView is `flow show --json`.
type flowView struct {
	flowRow
	BaseBranch string         `json:"baseBranch,omitempty"`
	Branch     string         `json:"branch,omitempty"`
	Notes      string         `json:"notes,omitempty"`
	Summary    string         `json:"summary,omitempty"`
	Options    flow.Options   `json:"options"`
	Spend      flowSpendView  `json:"spend"`
	Tasks      []flowTaskView `json:"tasks"`
}

// flowSpendView is what a flow's claude calls spent, against its budget,
// and its liveness events (stalled or timed-out workers).
type flowSpendView struct {
	CostUSD      float64          `json:"costUsd"`
	Tokens       int64            `json:"tokens"`
	Usage        flow.Usage       `json:"usage"`
	Calls        int              `json:"calls"`
	BudgetUSD    float64          `json:"budgetUsd,omitempty"`
	BudgetTokens int64            `json:"budgetTokens,omitempty"`
	Stalls       int              `json:"stalls,omitempty"`
	Timeouts     int              `json:"timeouts,omitempty"`
	Events       []flow.LiveEvent `json:"events,omitempty"`
	// Unpriced: no call reported a cost (flow.Spend.Unpriced), so a USD
	// budget is not enforced.
	Unpriced bool `json:"unpriced,omitempty"`
}

// maxShownLiveEvents is how many liveness events `flow show` lists.
const maxShownLiveEvents = 5

type flowTaskView struct {
	ID          string        `json:"id"`
	Title       string        `json:"title"`
	Role        string        `json:"role"`
	Kind        string        `json:"kind"`
	Deps        []string      `json:"deps"`
	State       string        `json:"state"`
	Attempt     int           `json:"attempt"`
	SessionUUID string        `json:"sessionUuid,omitempty"`
	Worktree    string        `json:"worktree,omitempty"`
	Branch      string        `json:"branch,omitempty"`
	Started     time.Time     `json:"started,omitzero"`
	Ended       time.Time     `json:"ended,omitzero"`
	Detail      string        `json:"detail,omitempty"`
	Denials     []flow.Denial `json:"denials,omitempty"`
	// Result is the last worker's report (model text: sanitize before
	// drawing) and Review the reviewer's last verdict of a write task.
	Result string        `json:"result,omitempty"`
	Review *flow.Verdict `json:"review,omitempty"`
}

// loadFlowView reads flow id from the journal.
func loadFlowView(ctx context.Context, j *flow.Journal, id string) (flowView, error) {
	f, err := j.Store.GetFlow(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return flowView{}, fmt.Errorf("no flow %q (see 'adhoc flow list')", id)
	}
	if err != nil {
		return flowView{}, err
	}
	tasks, err := j.Store.ListFlowTasks(ctx, id)
	if err != nil {
		return flowView{}, err
	}
	done, total := flow.Progress(tasks)
	opts, _ := flow.ParseOptions(f.OptionsJSON)
	v := flowView{
		flowRow: flowRow{ID: f.ID, State: f.State, Goal: f.Goal, Cwd: f.Cwd, Done: done, Total: total,
			Running: j.RunnerActive(f.ID), Created: f.CreatedAt, Updated: f.UpdatedAt, Error: f.Error, Worktree: f.Worktree},
		BaseBranch: f.BaseBranch, Branch: f.Branch, Notes: f.Notes, Summary: f.Summary, Options: opts,
		Tasks: []flowTaskView{},
	}
	s := flow.DecodeSpend(f.SpendJSON)
	v.Spend = flowSpendView{CostUSD: s.CostUSD, Tokens: s.Tokens(), Usage: s.Usage, Calls: s.Calls,
		BudgetUSD: opts.BudgetUSD, BudgetTokens: opts.BudgetTokens, Stalls: s.Stalls, Timeouts: s.Timeouts, Events: s.Events,
		Unpriced: s.Unpriced()}
	for _, t := range tasks {
		o, _ := flow.DecodeOutcome(t.ResultJSON)
		tv := flowTaskView{ID: t.ID, Title: t.Title, Role: t.Role, Kind: t.Kind, Deps: t.Deps, State: t.State,
			Attempt: t.Attempt, SessionUUID: t.SessionUUID, Worktree: t.Worktree, Branch: t.Branch,
			Started: t.StartedAt, Ended: t.EndedAt, Detail: flow.TaskDetail(t), Result: o.Result.Text, Review: o.Review}
		if t.State == flow.TaskNeedsApproval {
			tv.Denials = o.Result.Denials
		}
		v.Tasks = append(v.Tasks, tv)
	}
	return v, nil
}

// flowShow handles `flow show <id> [--json] [--follow]`.
func (a *app) flowShow(args []string) error {
	fs := flag.NewFlagSet("flow show", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print JSON")
	follow := fs.Bool("follow", false, "keep showing the flow until it stops (on a terminal: the live view)")
	task := fs.String("task", "", "with --follow on a terminal: the task whose log the live view shows first")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usagef("flow show: want <id>")
	}
	p, j, closeStore, err := a.flowJournal()
	if err != nil {
		return err
	}
	defer closeStore()
	if *follow && !*asJSON && a.interactive && isTerminal(a.stdout) {
		if _, err := loadFlowView(context.Background(), j, pos[0]); err != nil {
			return err
		}
		return a.followFlowView(p, a.loadConfig(p), j, pos[0], *task)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	v, err := loadFlowView(ctx, j, pos[0])
	if err != nil {
		return err
	}
	if *asJSON && !*follow {
		enc := json.NewEncoder(a.stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(v)
	}
	if !*follow {
		a.writeFlow(v)
		return nil
	}
	return a.followFlow(ctx, j, v)
}

// followFlow redraws the flow whenever it changes until it stops (a final
// state without a runner) or ctx ends (Ctrl-C).
func (a *app) followFlow(ctx context.Context, j *flow.Journal, v flowView) error {
	clear := a.interactive && isTerminal(a.stdout)
	last := ""
	for {
		var b strings.Builder
		sub := *a
		sub.stdout = &b
		sub.writeFlow(v)
		if text := b.String(); text != last {
			if clear {
				fmt.Fprint(a.stdout, "\x1b[H\x1b[2J")
			} else if last != "" {
				fmt.Fprintln(a.stdout, "---")
			}
			fmt.Fprint(a.stdout, text)
			last = text
		}
		if flow.Final(v.State) && !v.Running {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(flowFollowPoll):
		}
		next, err := loadFlowView(ctx, j, v.ID)
		if err != nil {
			return err
		}
		v = next
	}
}

// writeFlow prints a flow and its tasks.
func (a *app) writeFlow(v flowView) {
	w := a.stdout
	state := v.State
	if v.Running {
		state += " (runner active)"
	}
	fmt.Fprintf(w, "Flow %s: %s, %d/%d tasks done\n", v.ID, state, v.Done, v.Total)
	fmt.Fprintf(w, "Goal: %s\n", oneLine(v.Goal))
	if n := strings.TrimSpace(v.Notes); n != "" {
		// The planner's assumptions, and any part of the goal the plan
		// leaves out (field demo flow I3: they were stored, never shown).
		fmt.Fprintf(w, "Planner notes: %s\n", clipRunes(oneLine(n), 400))
	}
	fmt.Fprintf(w, "Directory: %s\n", oneLine(v.Cwd))
	if v.Branch != "" {
		fmt.Fprintf(w, "Branch: %s (worktree %s, from %s)\n", oneLine(v.Branch), oneLine(v.Worktree), oneLine(v.BaseBranch))
	}
	if s := optionsText(v.Options); s != "" {
		fmt.Fprintf(w, "Options: %s\n", s)
	}
	if v.Spend.Calls > 0 || v.Options.Budgeted() {
		s := flow.ViewSpend(v.Spend.CostUSD, 0, v.Spend.Unpriced)
		s.Usage = v.Spend.Usage
		fmt.Fprintf(w, "Spent: %s (%d claude calls)\n", flow.SpendText(v.Options, s), v.Spend.Calls)
	}
	if v.Spend.Stalls+v.Spend.Timeouts > 0 {
		fmt.Fprintf(w, "Liveness: %d stall(s), %d timeout(s)\n", v.Spend.Stalls, v.Spend.Timeouts)
		evs := v.Spend.Events[max(0, len(v.Spend.Events)-maxShownLiveEvents):]
		for _, e := range evs {
			who := e.Task
			if who == "" {
				who = "(flow)"
			}
			fmt.Fprintf(w, "  %s %s %s\n", e.At.Local().Format("15:04:05"), oneLine(who), clipRunes(oneLine(e.Detail), 120))
		}
	}
	if v.Error != "" {
		fmt.Fprintf(w, "Error: %s\n", cleanErrorText(v.Error))
	}
	if len(v.Tasks) > 0 {
		fmt.Fprintln(w)
		rows := [][]string{{"TASK", "STATE", "ROLE", "KIND", "TRY", "DETAIL"}}
		for _, t := range v.Tasks {
			state := flow.ShownTaskState(t.State, v.Running) // field demo flow I6
			rows = append(rows, []string{oneLine(t.ID), state, oneLine(t.Role), t.Kind, strconv.Itoa(t.Attempt),
				clipRunes(oneLine(t.Detail), 100)})
		}
		writeColumns(w, rows, 2)
	}
	var approvals []string
	for _, t := range v.Tasks {
		if t.State == flow.TaskNeedsApproval {
			approvals = append(approvals, t.ID)
		}
	}
	if len(approvals) > 0 {
		fmt.Fprintln(w)
		for _, id := range approvals {
			fmt.Fprintf(w, "Approve with: adhoc flow approve %s %s [--rule RULE]\n", v.ID, oneLine(id))
		}
	}
	if flow.Final(v.State) && v.Summary != "" && !v.Running {
		fmt.Fprintln(w)
		fmt.Fprint(w, cleanErrorText(strings.TrimRight(v.Summary, "\n")))
		fmt.Fprintln(w)
	}
}

func optionsText(o flow.Options) string {
	var parts []string
	if o.MaxWorkers > 0 {
		parts = append(parts, fmt.Sprintf("max workers %d", o.MaxWorkers))
	}
	if o.InPlace {
		parts = append(parts, "in-place")
	}
	if o.AllowRemote {
		parts = append(parts, "allow-remote")
	}
	if o.Yolo {
		parts = append(parts, "yolo")
	}
	if o.Model != "" {
		parts = append(parts, "model "+oneLine(o.Model))
	}
	if o.Report {
		parts = append(parts, "report")
	}
	if o.BudgetHard && o.Budgeted() {
		parts = append(parts, "budget-hard")
	}
	if o.AllowClaudeConfig {
		parts = append(parts, "claude config: allowed (--allow-claude-config)")
	}
	if len(o.Allow) > 0 {
		parts = append(parts, "allowed "+oneLine(strings.Join(o.Allow, ", ")))
	}
	for _, role := range slices.Sorted(maps.Keys(o.RoleAllow)) {
		parts = append(parts, "approved for "+oneLine(role)+": "+oneLine(strings.Join(o.RoleAllow[role], ", ")))
	}
	return strings.Join(parts, ", ")
}

// flowLogs handles `flow logs <id> [task] [--raw]`: the worker logs of
// the flow (or of one task), oldest first, rendered as the events the
// workers produced; --raw prints the stream-json lines.
func (a *app) flowLogs(args []string) error {
	fs := flag.NewFlagSet("flow logs", flag.ContinueOnError)
	raw := fs.Bool("raw", false, "print the recorded stream-json lines")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 1 || len(pos) > 2 {
		return usagef("flow logs: want <id> [task]")
	}
	id := pos[0]
	if !flow.ValidID(id) {
		return fmt.Errorf("no flow %q", id)
	}
	task := ""
	if len(pos) == 2 {
		task = pos[1]
	}
	p, err := a.paths()
	if err != nil {
		return err
	}
	dir := flow.LogDir(p.FlowsDir, id)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("flow %s has no logs yet", id)
	}
	if err != nil {
		return err
	}
	var files []logFile
	for _, e := range entries {
		lf, ok := parseLogName(e.Name())
		if !ok || (task != "" && lf.task != task) {
			continue
		}
		lf.path = filepath.Join(dir, e.Name())
		files = append(files, lf)
	}
	if len(files) == 0 {
		if task != "" {
			return fmt.Errorf("flow %s has no logs of task %q", id, task)
		}
		return fmt.Errorf("flow %s has no logs yet", id)
	}
	sort.Slice(files, func(i, k int) bool { return files[i].seq < files[k].seq })
	for i, lf := range files {
		if i > 0 {
			fmt.Fprintln(a.stdout)
		}
		label := lf.task
		if label == "flow" {
			label = "(flow)"
		}
		fmt.Fprintf(a.stdout, "== %s %s (%s) ==\n", oneLine(label), lf.stage, filepath.Base(lf.path))
		if err := a.writeLog(lf, *raw); err != nil {
			fmt.Fprintf(a.stdout, "(unreadable: %s)\n", oneLine(err.Error()))
		}
	}
	return nil
}

// logFile is one worker log: <seq>-<task>-<stage>.jsonl (Engine.Dir).
type logFile struct {
	path        string
	seq         int
	task, stage string
}

func parseLogName(name string) (logFile, bool) {
	base, ok := strings.CutSuffix(name, ".jsonl")
	if !ok {
		return logFile{}, false
	}
	seqText, rest, ok := strings.Cut(base, "-")
	if !ok {
		return logFile{}, false
	}
	i := strings.LastIndexByte(rest, '-')
	if i <= 0 {
		return logFile{}, false
	}
	seq, err := strconv.Atoi(seqText)
	if err != nil {
		return logFile{}, false
	}
	return logFile{seq: seq, task: rest[:i], stage: rest[i+1:]}, true
}

// writeLog prints one log, raw or rendered.
func (a *app) writeLog(lf logFile, raw bool) error {
	f, err := os.Open(lf.path)
	if err != nil {
		return err
	}
	defer f.Close()
	if raw {
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64<<10), 32<<20)
		for sc.Scan() {
			fmt.Fprintln(a.stdout, cleanErrorText(sc.Text()))
		}
		return sc.Err()
	}
	if lf.stage == flow.StagePlan {
		data, err := io.ReadAll(io.LimitReader(f, 32<<20))
		if err != nil {
			return err
		}
		res := flow.Classify(0, data, "")
		a.writeResult(res)
		return nil
	}
	res, err := flow.ParseStream(f, func(ev flow.StreamEvent) {
		if line := streamLine(ev); line != "" {
			fmt.Fprintln(a.stdout, line)
		}
	})
	a.writeResult(res)
	return err
}

// streamLine renders one worker event ("" = not shown).
func streamLine(ev flow.StreamEvent) string {
	switch {
	case ev.Type == "system" && ev.Subtype == "init":
		var parts []string
		if m := oneLine(ev.Model); m != "" {
			parts = append(parts, "model "+m)
		}
		if id := oneLine(ev.SessionID); id != "" {
			parts = append(parts, "session "+id)
		}
		if len(parts) == 0 {
			return "  started"
		}
		return "  started (" + strings.Join(parts, ", ") + ")"
	case ev.Type == "system" && ev.Subtype == "permission_denied":
		return "  denied " + oneLine(ev.Tool) + ": " + clipRunes(oneLine(ev.Text), 200)
	case ev.Type == "system" && strings.HasPrefix(ev.Subtype, "task_") && ev.Description != "":
		return "  agent " + strings.TrimPrefix(ev.Subtype, "task_") + ": " + clipRunes(oneLine(ev.Description), 200)
	case ev.Type == "assistant" && ev.Tool != "":
		return "  tool " + oneLine(ev.Tool)
	case ev.Type == "assistant" && strings.TrimSpace(ev.Text) != "":
		return "  " + clipRunes(oneLine(ev.Text), 300)
	}
	return ""
}

func (a *app) writeResult(res flow.Result) {
	if res.Results == 0 && res.Class == "" {
		return
	}
	line := fmt.Sprintf("  result: %s", res.Class)
	if res.CostUSD > 0 {
		line += fmt.Sprintf(", $%.4f", res.CostUSD)
	}
	fmt.Fprintln(a.stdout, line)
	for _, d := range res.Denials {
		fmt.Fprintf(a.stdout, "  denied %s: %s\n", oneLine(d.Tool), clipRunes(oneLine(d.Input), 200))
	}
	if text := strings.TrimSpace(res.Text); text != "" {
		for _, l := range strings.Split(cleanErrorText(text), "\n") {
			fmt.Fprintln(a.stdout, "    "+l)
		}
	}
}

// checkBudgetFlags rejects negative or non-finite budget flags.
func checkBudgetFlags(usd float64, tokens int64, cmd string) error {
	if usd < 0 || math.IsNaN(usd) || math.IsInf(usd, 0) {
		return usagef("%s: --budget-usd must be a cost of 0 or more", cmd)
	}
	if tokens < 0 {
		return usagef("%s: --budget-tokens must be 0 or more", cmd)
	}
	return nil
}

// flowResume handles `flow resume <id> [--budget-usd X] [--budget-tokens
// N] [--allow-claude-config]`: a given budget flag replaces that ceiling
// (0 removes it); --allow-claude-config lets the flow commit and merge the
// Claude config a commit or merge was refused for (stored with the flow).
func (a *app) flowResume(args []string) error {
	fs := flag.NewFlagSet("flow resume", flag.ContinueOnError)
	budgetUSD := fs.Float64("budget-usd", 0, "new cost ceiling in USD (0 = none)")
	budgetTokens := fs.Int64("budget-tokens", 0, "new token ceiling (0 = none)")
	allowClaudeConfig := fs.Bool("allow-claude-config", false, "let the flow commit and merge changes to .claude/ and .mcp.json from now on")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usagef("flow resume: want <id>")
	}
	if err := checkBudgetFlags(*budgetUSD, *budgetTokens, "flow resume"); err != nil {
		return err
	}
	change := flow.BudgetChange{AllowClaudeConfig: *allowClaudeConfig}
	fs.Visit(func(fl *flag.Flag) {
		switch fl.Name {
		case "budget-usd":
			change.USD = budgetUSD
		case "budget-tokens":
			change.Tokens = budgetTokens
		}
	})
	p, j, closeStore, err := a.flowJournal()
	if err != nil {
		return err
	}
	defer closeStore()
	f, err := j.ResumeWith(context.Background(), pos[0], change)
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("no flow %q (see 'adhoc flow list')", pos[0])
	}
	if err != nil {
		return err
	}
	res, err := a.startFlow(p, f.ID)
	if err != nil {
		return err
	}
	a.reportStart(f.ID, res)
	return nil
}

// flowCancel handles `flow cancel <id> [--grace D]`.
func (a *app) flowCancel(args []string) error {
	fs := flag.NewFlagSet("flow cancel", flag.ContinueOnError)
	grace := fs.Duration("grace", flow.DefaultCancelGrace, "time between SIGTERM and SIGKILL")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usagef("flow cancel: want <id>")
	}
	_, j, closeStore, err := a.flowJournal()
	if err != nil {
		return err
	}
	defer closeStore()
	res, err := j.Cancel(context.Background(), pos[0], *grace)
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("no flow %q (see 'adhoc flow list')", pos[0])
	}
	if err != nil {
		return err
	}
	switch {
	case res.State != flow.FlowCancelled:
		fmt.Fprintf(a.stdout, "flow %s had already finished: %s\n", pos[0], res.State)
	case res.RunnerStopped:
		fmt.Fprintf(a.stdout, "flow %s cancelled; its workers were stopped\n", pos[0])
	default:
		fmt.Fprintf(a.stdout, "flow %s cancelled\n", pos[0])
	}
	if res.Groups > 0 {
		fmt.Fprintf(a.stdout, "stopped %d leftover worker process group(s)\n", res.Groups)
	}
	if res.State == flow.FlowCancelled {
		fmt.Fprintf(a.stdout, "resume it later with 'adhoc flow resume %s'\n", pos[0])
	}
	return nil
}

// ruleList collects repeated --rule flags.
type ruleList []string

func (r *ruleList) String() string     { return strings.Join(*r, ",") }
func (r *ruleList) Set(v string) error { *r = append(*r, v); return nil }

// flowApprove handles `flow approve <id> <task> [--rule RULE]...`.
func (a *app) flowApprove(args []string) error {
	fs := flag.NewFlagSet("flow approve", flag.ContinueOnError)
	var rules ruleList
	fs.Var(&rules, "rule", "permission rule to allow (repeatable; default: the denied calls)")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 2 {
		return usagef("flow approve: want <id> <task>")
	}
	p, j, closeStore, err := a.flowJournal()
	if err != nil {
		return err
	}
	defer closeStore()
	res, err := j.Approve(context.Background(), pos[0], pos[1], slices.Clone(rules))
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("no flow %q with task %q", pos[0], pos[1])
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(a.stdout, "approved for flow %s: %s\n", pos[0], oneLine(strings.Join(res.Rules, ", ")))
	if !res.Start {
		fmt.Fprintf(a.stdout, "the active runner re-runs task %s when its current work is done\n", oneLine(pos[1]))
		return nil
	}
	sres, err := a.startFlow(p, pos[0])
	if err != nil {
		return err
	}
	a.reportStart(pos[0], sres)
	return nil
}

// flowPromote handles `flow promote <id> <task> [--trust]`: an
// interactive adhoc session continues the task worker's conversation.
func (a *app) flowPromote(args []string) error {
	fs := flag.NewFlagSet("flow promote", flag.ContinueOnError)
	trust := fs.Bool("trust", false, "answer claude's trust dialog for the directory")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 2 {
		return usagef("flow promote: want <id> <task>")
	}
	p, j, closeStore, err := a.flowJournal()
	if err != nil {
		return err
	}
	defer closeStore()
	pr, err := j.PromoteTarget(context.Background(), pos[0], pos[1])
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("no flow %q (see 'adhoc flow list')", pos[0])
	}
	if err != nil {
		return err
	}
	var res rpc.NewResult
	if len(pr.ClaudeConfig) > 0 {
		// --trust is the user's explicit choice; say what it will load.
		what := "claude will ask whether to trust it: check these files first"
		if *trust {
			what = "--trust makes claude load them (hooks, MCP servers) without asking"
		}
		fmt.Fprintf(a.stderr, "warning: the task folder %s has Claude config the worker may have written: %s; %s\n",
			oneLine(pr.Cwd), oneLine(strings.Join(pr.ClaudeConfig, ", ")), what)
	}
	params := rpc.NewParams{Name: pr.Name, Cwd: pr.Cwd, Trust: *trust, Resume: pr.SessionUUID}
	if err := callAt(p, rpc.MethodSessionNew, params, &res); err != nil {
		return err
	}
	fmt.Fprintf(a.stdout, "session %s (%s) continues the worker of task %s in %s\n",
		short8(res.ID), oneLine(pr.Name), oneLine(pos[1]), oneLine(pr.Cwd))
	if f, err := j.Store.GetFlow(context.Background(), pos[0]); err == nil && !flow.Final(f.State) {
		fmt.Fprintf(a.stdout, "note: flow %s is %s; resuming it while this session is open would run the task's conversation twice\n", pos[0], f.State)
	}
	return nil
}

func short8(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// flowRun handles the internal `flow run <id>`: the flow's runner, which
// the daemon starts in the flow's hidden window. It runs the flow to a
// stop, printing progress and forwarding it to the daemon (flow.update).
// SIGTERM (cancel), SIGINT and SIGHUP (the window or the tmux server
// went away) stop the workers; the journal then keeps the running tasks
// for a resume.
func (a *app) flowRun(args []string) error {
	pos, err := parseFlags(flag.NewFlagSet("flow run", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usagef("flow run: want <id>")
	}
	id := pos[0]
	p, j, closeStore, err := a.flowJournal()
	if err != nil {
		return err
	}
	defer closeStore()
	cfg := a.loadConfig(p)
	env, err := a.flowWorkerEnv(p)
	if err != nil {
		return err
	}
	e := &flow.Engine{
		Store:         j.Store,
		Claude:        p.ClaudeBinary(cfg.Claude.Binary),
		Roles:         cfg.Roles,
		MaxWorkers:    cfg.Flow.MaxWorkers,
		Model:         cfg.Flow.Model,
		MCP:           cfg.Flow.MCP,
		Verify:        cfg.Flow.Verify,
		Dir:           p.FlowsDir,
		SlotDir:       p.FlowSlotsDir,
		Env:           env,
		RequirePlugin: plugin.Name,
		Layout:        gitx.ResolveLayout(cfg.Worktree.Root, p.WorktreesDir),

		WorkerBudgetUSD: cfg.Flow.WorkerBudgetUSD,
		WorkerTimeout:   cfg.Flow.WorkerTimeout,
		StallTimeout:    cfg.Flow.StallTimeout,
		StallRetries:    cfg.Flow.StallRetries,
		PlannerTimeout:  cfg.Flow.PlannerTimeout,
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer stop()
	fw := newFlowForwarder(p, a.stdout)
	events := make(chan flow.Update, 64)
	done := make(chan struct{})
	go func() { fw.loop(events); close(done) }()
	fmt.Fprintf(a.stdout, "adhoc flow %s: runner started (pid %d)\n", id, os.Getpid())
	err = e.RunExclusive(ctx, id, events)
	close(events)
	<-done
	fw.close()
	if ctx.Err() != nil {
		fmt.Fprintf(a.stdout, "adhoc flow %s: runner stopped (%v)\n", id, context.Cause(ctx))
		return nil
	}
	if err != nil {
		return err
	}
	if f, gerr := j.Store.GetFlow(context.Background(), id); gerr == nil {
		fmt.Fprintf(a.stdout, "\n%s\n", cleanErrorText(strings.TrimRight(f.Summary, "\n")))
	}
	return nil
}

// flowWorkerEnv makes the workers load adhoc's plugin, whose guard hook
// denies destructive local commands and dangerous remote commands in a
// flow: it installs the plugin (a runner may start before any session
// did) and puts its directory first in CLAUDE_CODE_PLUGIN_DIRS, keeping
// the directories already listed there. Without the plugin no worker
// runs (the engine also checks every worker's init event).
func (a *app) flowWorkerEnv(p paths.Paths) ([]string, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("flow: find the adhoc binary for the guard hook: %w", err)
	}
	dir, err := plugin.Install(p.DataDir, exe, a.version)
	if err != nil {
		return nil, fmt.Errorf("flow: install the guard hook plugin: %w", err)
	}
	if strings.Contains(dir, ":") {
		return nil, fmt.Errorf("flow: the plugin directory %q contains ':' and cannot be listed in %s", dir, plugin.EnvPluginDirs)
	}
	dirs := []string{dir}
	for _, d := range strings.Split(a.getenv(plugin.EnvPluginDirs), ":") {
		if d != "" && d != dir {
			dirs = append(dirs, d)
		}
	}
	return []string{plugin.EnvPluginDirs + "=" + strings.Join(dirs, ":")}, nil
}

// flowForwarder prints a runner's updates and forwards them to the daemon
// without ever stalling the runner: the RPC side has its own queue and
// drops updates when the daemon is slow or gone.
type flowForwarder struct {
	p     paths.Paths
	out   io.Writer
	queue chan rpc.FlowUpdateParams
	wg    sync.WaitGroup
}

func newFlowForwarder(p paths.Paths, out io.Writer) *flowForwarder {
	f := &flowForwarder{p: p, out: out, queue: make(chan rpc.FlowUpdateParams, flowUpdateQueue)}
	f.wg.Add(1)
	go f.send()
	return f
}

// loop prints and queues every update until events is closed.
func (f *flowForwarder) loop(events <-chan flow.Update) {
	for u := range events {
		who := "flow"
		if u.TaskID != "" {
			who = u.TaskID
		}
		line := fmt.Sprintf("%s %-20s %-14s %s", u.At.Local().Format("15:04:05"), clipRunes(oneLine(who), 20), u.State, clipRunes(oneLine(u.Detail), 160))
		fmt.Fprintln(f.out, strings.TrimRight(line, " "))
		select {
		case f.queue <- rpc.FlowUpdateParams{FlowID: u.FlowID, TaskID: u.TaskID, State: u.State, Detail: u.Detail, At: u.At, Event: u.Event}:
		default:
		}
	}
}

// close stops the sender after the queued updates went out (or failed).
func (f *flowForwarder) close() {
	close(f.queue)
	f.wg.Wait()
}

func (f *flowForwarder) send() {
	defer f.wg.Done()
	var c *rpc.Client
	var lastDial time.Time
	defer func() {
		if c != nil {
			c.Close()
		}
	}()
	for u := range f.queue {
		if c == nil {
			if time.Since(lastDial) < flowRedialPeriod {
				continue // the daemon is gone; drop until the next try
			}
			lastDial = time.Now()
			var err error
			if c, err = rpc.Dial(f.p.CtlSocket, dialTimeout); err != nil {
				c = nil
				continue
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), flowUpdateCall)
		err := c.Call(ctx, rpc.MethodFlowUpdate, u, nil)
		cancel()
		if err != nil {
			c.Close()
			c = nil
		}
	}
}
