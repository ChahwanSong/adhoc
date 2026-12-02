package cli

// This file holds the interactive side of `adhoc flow` (plan v0.8 Task
// 4): the popup forms the sidebar's Flows tab and the palette open
// (`adhoc form flow-new`, `adhoc form flow <verb> <id> [task]`) and the
// live view of `flow show <id> --follow` on a terminal (flowview), with
// the tail of a task's worker log.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ChahwanSong/adhoc/internal/claude"
	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/flow"
	"github.com/ChahwanSong/adhoc/internal/paths"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/store"
	"github.com/ChahwanSong/adhoc/internal/ui/flowview"
	"github.com/ChahwanSong/adhoc/internal/ui/form"
)

// maxTailRead is how much of the end of a worker log the live view reads.
const maxTailRead = 1 << 20

// formFlowNew runs the new-flow form; the flow starts in its window.
func (a *app) formFlowNew(p paths.Paths, cfg config.Config) error {
	d := form.FlowNewDefaults{Cwd: newFormDir(p), MaxWorkers: cfg.Flow.MaxWorkers, Model: cfg.Flow.Model}
	return form.RunFlowNew(d, func(fp form.FlowNewParams) (string, error) {
		// A config whose flow budget could not be read creates no flow
		// (it would run without its ceiling).
		cfg, err := a.loadFlowConfig(p, false)
		if err != nil {
			return "", err
		}
		_, j, closeStore, err := a.flowJournal()
		if err != nil {
			return "", err
		}
		defer closeStore()
		o := flow.Options{MaxWorkers: fp.MaxWorkers, InPlace: fp.InPlace, Model: fp.Model,
			BudgetUSD: cfg.Flow.BudgetUSD, BudgetTokens: cfg.Flow.BudgetTokens}
		f, err := j.Create(context.Background(), fp.Goal, fp.Cwd, o)
		if err != nil {
			return "", err
		}
		res, err := a.startFlow(p, f.ID)
		if err != nil {
			return "", err
		}
		// Show the Flows tab, whichever tab (or the palette) the form
		// came from; best effort: the flow runs either way.
		_ = callAt(p, rpc.MethodUIFocus, rpc.FocusParams{Target: rpc.FocusFlows}, nil)
		if !res.Started {
			return fmt.Sprintf("flow %s recorded; its runner is already active", f.ID), nil
		}
		return fmt.Sprintf("flow %s started; follow it in the Flows tab (Enter)", f.ID), nil
	})
}

// formFlowAction runs `form flow <verb> <id> [task]`: approve and cancel
// ask first, resume and promote run at once; each shows its result.
func (a *app) formFlowAction(p paths.Paths, args []string) error {
	if len(args) < 2 || len(args) > 3 {
		return usagef("form flow: want approve|cancel|resume|promote <id> [task]")
	}
	verb, id, task := args[0], args[1], ""
	if len(args) == 3 {
		task = args[2]
	}
	_, j, closeStore, err := a.flowJournal()
	if err != nil {
		return err
	}
	defer closeStore()
	act, err := a.flowAction(p, j, verb, id, task)
	if err != nil {
		return err
	}
	return form.RunFlowAction(act)
}

// flowAction describes and prepares one journal operation for the action
// form. Errors finding the flow or task are shown by the form too.
func (a *app) flowAction(p paths.Paths, j *flow.Journal, verb, id, task string) (form.FlowAction, error) {
	ctx := context.Background()
	failed := func(title string, err error) form.FlowAction {
		return form.FlowAction{Title: title, Run: func() (string, error) { return "", err }}
	}
	f, err := j.Store.GetFlow(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return failed("Flow "+id, fmt.Errorf("no flow %q", id)), nil
	}
	if err != nil {
		return form.FlowAction{}, err
	}
	// One or two lines of the goal: the popup is 76x22 and the denials,
	// rules and buttons matter more.
	head := fmt.Sprintf("Flow %s: %s", f.ID, clipRunes(oneLine(f.Goal), 120))
	needTask := func() (*store.FlowTask, error) {
		if task == "" {
			return nil, fmt.Errorf("form flow %s: want <id> <task>", verb)
		}
		t, err := j.Store.GetFlowTask(ctx, id, task)
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("flow %s has no task %q", id, task)
		}
		return t, err
	}
	switch verb {
	case "approve":
		title := "Approve task " + task + " of flow " + id
		t, err := needTask()
		if err != nil {
			return failed(title, err), nil
		}
		o, _ := flow.DecodeOutcome(t.ResultJSON)
		if t.State != flow.TaskNeedsApproval {
			return failed(title, fmt.Errorf("task %s is %s: nothing to approve", task, stateText(t.State))), nil
		}
		rules, skipped := flow.ApprovalRules(o.Result.Denials)
		if len(skipped) > 0 || len(rules) == 0 {
			return failed(title, fmt.Errorf("a denied call has no default rule; approve it with "+
				"'adhoc flow approve %s %s --rule <rule>'", id, task)), nil
		}
		lines := []string{head, "", fmt.Sprintf("Task %s (%s) was denied:", oneLine(t.ID), oneLine(t.Role))}
		for _, d := range o.Result.Denials {
			lines = append(lines, "  "+oneLine(d.Tool)+": "+clipRunes(oneLine(d.Input), 160))
		}
		lines = append(lines, "", "Approving allows, for every "+oneLine(t.Role)+" worker of this flow:")
		for _, r := range rules {
			lines = append(lines, "  "+clipRunes(oneLine(r), 160))
		}
		lines = append(lines, "", "The task then resumes its own session. The guard hook still denies destructive and remote commands.")
		return form.FlowAction{Title: title, Lines: lines, Confirm: true, Run: func() (string, error) {
			res, err := j.Approve(ctx, id, task, nil)
			if err != nil {
				return "", err
			}
			msg := "approved " + oneLine(strings.Join(res.Rules, ", "))
			if !res.Start {
				return msg + "; the active runner re-runs the task", nil
			}
			if _, err := a.startFlow(p, id); err != nil {
				return "", err
			}
			return msg + "; the flow runs again", nil
		}}, nil
	case "cancel":
		lines := []string{head, "", "State: " + stateText(f.State),
			"Its workers are stopped (SIGTERM, then SIGKILL after 5 s). Running tasks keep their sessions:",
			"R in the Flows tab (adhoc flow resume " + id + ") continues them later."}
		return form.FlowAction{Title: "Cancel flow " + id + "?", Lines: lines, Confirm: true, Run: func() (string, error) {
			res, err := j.Cancel(ctx, id, flow.DefaultCancelGrace)
			switch {
			case err != nil:
				return "", err
			case res.State != flow.FlowCancelled:
				return "the flow had already finished: " + stateText(res.State), nil
			case res.RunnerStopped:
				return "flow " + id + " cancelled; its workers were stopped", nil
			}
			return "flow " + id + " cancelled", nil
		}}, nil
	case "resume":
		lines := []string{head}
		if opts, _ := flow.ParseOptions(f.OptionsJSON); opts.Budgeted() {
			lines = append(lines, "", "Spent: "+flow.SpendText(opts, flow.DecodeSpend(f.SpendJSON)))
			if f.State == flow.FlowBudgetExhausted {
				lines = append(lines, "The budget is exhausted: raise it from a terminal with",
					"adhoc flow resume "+id+" --budget-usd N (or --budget-tokens N; 0 removes a ceiling).")
			}
		}
		return form.FlowAction{Title: "Resume flow " + id, Lines: lines, Run: func() (string, error) {
			if _, err := j.Resume(ctx, id); err != nil {
				return "", err
			}
			res, err := a.startFlow(p, id)
			switch {
			case err != nil:
				return "", err
			case !res.Started:
				return "its runner is already active", nil
			}
			return "flow " + id + " resumed: done tasks are kept, running ones continue their sessions", nil
		}}, nil
	case "promote":
		title := "Promote task " + task + " of flow " + id
		if _, err := needTask(); err != nil {
			return failed(title, err), nil
		}
		return form.FlowAction{Title: title, Lines: []string{head, "",
			"A new interactive session continues the task worker's conversation (claude --resume)."},
			Run: func() (string, error) {
				pr, err := j.PromoteTarget(ctx, id, task)
				if err != nil {
					return "", err
				}
				// The task's worktree is adhoc's own, outside the repository,
				// so claude never trusts it by itself: like a worktree session
				// of M-n, it is trusted when the flow's folder is (field demo
				// flow I9: P opened on claude's trust dialog).
				// Not when the worker may have left Claude config there
				// (hooks, MCP servers that trusting the folder would load):
				// the user looks first and answers claude's trust question.
				trust := false
				if ok, err := claude.IsTrusted(p.ClaudeJSON, f.Cwd); err == nil && ok && len(pr.ClaudeConfig) == 0 {
					trust = true
				}
				var res rpc.NewResult
				if err := callAt(p, rpc.MethodSessionNew, rpc.NewParams{Name: pr.Name, Cwd: pr.Cwd, Resume: pr.SessionUUID, Trust: trust}, &res); err != nil {
					return "", err
				}
				msg := fmt.Sprintf("session %s (%s) continues task %s", short8(res.ID), oneLine(pr.Name), oneLine(task))
				switch {
				case len(pr.ClaudeConfig) > 0:
					msg += "; not trusted automatically: the task folder has Claude config the worker may have written (" +
						oneLine(strings.Join(pr.ClaudeConfig, ", ")) + "). Check it before answering claude's trust question"
				case !trust:
					msg += "; claude asks whether to trust its folder: answer in the session (or adhoc flow promote --trust)"
				}
				if !flow.Final(f.State) {
					msg += fmt.Sprintf("; note: flow %s is %s, resuming it would run this conversation twice", id, stateText(f.State))
				}
				return msg, nil
			}}, nil
	}
	return form.FlowAction{}, usagef("form flow: unknown action %q (want approve|cancel|resume|promote)", verb)
}

func stateText(s string) string { return strings.ReplaceAll(s, "_", " ") }

// spendLine is the live view's line on what flow v spent and its
// liveness events ("" before its first claude call without a budget).
func spendLine(v flowView) string {
	if v.Spend.Calls == 0 && !v.Options.Budgeted() {
		return ""
	}
	s := flow.ViewSpend(v.Spend.CostUSD, 0, v.Spend.Unpriced)
	s.Usage = v.Spend.Usage
	line := "spent " + flow.SpendText(v.Options, s)
	if n := v.Spend.Stalls + v.Spend.Timeouts; n > 0 {
		line += fmt.Sprintf(" · %d stall(s), %d timeout(s)", v.Spend.Stalls, v.Spend.Timeouts)
	}
	return line
}

// followFlowView runs the live view of flow id with task selected.
func (a *app) followFlowView(p paths.Paths, cfg config.Config, j *flow.Journal, id, task string) error {
	tail := &logTailer{dir: flow.LogDir(p.FlowsDir, id)}
	src := flowview.Source{
		Load: func() (flowview.Flow, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			v, err := loadFlowView(ctx, j, id)
			if err != nil {
				return flowview.Flow{}, err
			}
			return liveFlow(v), nil
		},
		Tail: tail.tail,
	}
	return flowview.Run(src, task, activeTheme(p, cfg))
}

// liveFlow is flow v as the live view shows it.
func liveFlow(v flowView) flowview.Flow {
	f := flowview.Flow{ID: v.ID, State: v.State, Goal: v.Goal, Error: v.Error, Summary: v.Summary,
		Done: v.Done, Total: v.Total, Running: v.Running, Spend: spendLine(v)}
	for _, t := range v.Tasks {
		f.Tasks = append(f.Tasks, flowview.Task{ID: t.ID, Title: t.Title, Role: t.Role, Kind: t.Kind,
			// Not "running" with a spinner once no runner holds the flow
			// (field demo flow N4).
			State: flow.ShownTaskState(t.State, v.Running), Detail: t.Detail, Attempt: t.Attempt})
	}
	return f
}

// logTailer renders the end of a task's latest worker log, caching the
// result while the file does not change.
type logTailer struct {
	dir string

	mu    sync.Mutex
	path  string
	size  int64
	mod   time.Time
	lines []string
	stage string
}

// tail returns the last n rendered lines of task's latest log and its
// stage (nil when the task has no log yet).
func (t *logTailer) tail(task string, n int) ([]string, string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	entries, err := os.ReadDir(t.dir)
	if err != nil {
		return nil, ""
	}
	var latest logFile
	found := false
	for _, e := range entries {
		lf, ok := parseLogName(e.Name())
		if !ok || lf.task != task || (found && lf.seq < latest.seq) {
			continue
		}
		lf.path = filepath.Join(t.dir, e.Name())
		latest, found = lf, true
	}
	if !found {
		return nil, ""
	}
	fi, err := os.Stat(latest.path)
	if err != nil {
		return nil, ""
	}
	if latest.path != t.path || fi.Size() != t.size || !fi.ModTime().Equal(t.mod) {
		t.lines = renderLogTail(latest, fi.Size())
		t.path, t.size, t.mod, t.stage = latest.path, fi.Size(), fi.ModTime(), latest.stage
	}
	lines := t.lines
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return lines, t.stage
}

// renderLogTail renders the last maxTailRead bytes of a worker log as
// `flow logs` does (a cut first line is skipped as not JSON).
func renderLogTail(lf logFile, size int64) []string {
	f, err := os.Open(lf.path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var r io.Reader = f
	if size > maxTailRead {
		if _, err := f.Seek(size-maxTailRead, io.SeekStart); err != nil {
			return nil
		}
		r = io.LimitReader(f, maxTailRead)
	}
	var b bytes.Buffer
	sub := &app{stdout: &b}
	if lf.stage == flow.StagePlan {
		data, _ := io.ReadAll(r)
		sub.writeResult(flow.Classify(0, data, ""))
	} else {
		res, _ := flow.ParseStream(r, func(ev flow.StreamEvent) {
			if line := streamLine(ev); line != "" {
				fmt.Fprintln(&b, line)
			}
		})
		if res.Results > 0 { // a running worker has no result yet
			sub.writeResult(res)
		}
	}
	return strings.Split(strings.TrimRight(b.String(), "\n"), "\n")
}
