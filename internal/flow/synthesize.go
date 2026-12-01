package flow

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
)

// ReportFile is the HTML report's name in Engine.Dir/<flow>/report.
const ReportFile = "report.html"

// synthesize builds the flow's summary and, when the flow asks for one
// (Options.Report) and Engine.Dir is set, has the reporter role write an
// HTML report. A failed report never fails the flow.
func (r *run) synthesize(ctx context.Context, state, reason string) string {
	r.flowUpdate(r.flow.State, StageSynthesize)
	s := r.summary(state, reason)
	if !r.opts.Report || r.e.Dir == "" || ctx.Err() != nil {
		return s
	}
	dir := filepath.Join(r.e.Dir, r.flow.ID, "report")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return s + "\nReport: not written: " + err.Error() + "\n"
	}
	spec := workerSpec{Stage: StageSynthesize, Role: "reporter", Dir: dir, Brief: reportBrief(s), SessionID: uuid.NewString()}
	res, err := r.runWithRetry(ctx, spec)
	path := filepath.Join(dir, ReportFile)
	_, statErr := os.Stat(path)
	switch {
	case err != nil:
		return s + "\nReport: not written: " + err.Error() + "\n"
	case statErr != nil:
		return s + fmt.Sprintf("\nReport: not written (reporter %s: %s)\n", res.Class, firstLine(res.Text))
	}
	return s + "\nReport: " + path + "\n"
}

// summary is the flow's deterministic summary: state, tasks with their
// results, where the changes are and what the run cost.
func (r *run) summary(state, reason string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Flow %s: %s\n", r.flow.ID, state)
	// Every line of the goal (the TUI form takes several), joined.
	fmt.Fprintf(&b, "Goal: %s\n", oneLineText(r.flow.Goal))
	if reason != "" {
		fmt.Fprintf(&b, "Reason: %s\n", firstLine(reason))
	}
	if n := oneLineText(r.flow.Notes); n != "" {
		// The planner's assumptions, and any part of the goal the plan
		// could not cover: the user has to see them to trust "done".
		fmt.Fprintf(&b, "Planner notes: %s\n", n)
	}
	done, merged := 0, 0
	var lines, refused, kept []string
	hasWrite := false
	for _, id := range r.order {
		t := r.task(id)
		if t.State == TaskDone {
			done++
		}
		if t.Kind == KindWrite {
			hasWrite = true
			if t.State == TaskDone {
				merged++
			} else if t.Worktree != "" && t.State == TaskFailed {
				kept = append(kept, t.Worktree)
			}
		}
		o, _ := DecodeOutcome(t.ResultJSON)
		text := firstNonEmpty(o.Note, o.Result.Text)
		if o.Review != nil && !o.Review.Passed() && t.State != TaskDone {
			text = "review: " + strings.Join(o.Review.Issues, "; ")
		}
		if t.State == TaskFailed && strings.Contains(o.Note, ErrClaudeConfig.Error()) {
			// The refusal says how to go on: in full, below the list.
			refused = append(refused, fmt.Sprintf("  %s: %s", t.ID, oneLineText(o.Note)))
			text = "Claude config refused (see below)"
		}
		// The summary is written as the run ends: a task still stored
		// running was stopped with it (field demo flow N4).
		line := fmt.Sprintf("  [%s] %s (%s, %s", ShownTaskState(t.State, false), t.ID, CanonicalRole(t.Role), t.Kind)
		if t.Attempt > 1 {
			line += fmt.Sprintf(", attempt %d", t.Attempt)
		}
		line += "): " + firstLine(t.Title)
		if text = firstLine(text); text != "" {
			line += " - " + text
		}
		lines = append(lines, line)
	}
	if len(r.order) > 0 {
		fmt.Fprintf(&b, "Tasks: %d/%d done\n%s\n", done, len(r.order), strings.Join(lines, "\n"))
	}
	if len(refused) > 0 {
		fmt.Fprintf(&b, "Claude config refused (flows may not change it):\n%s\n", strings.Join(refused, "\n"))
	}
	if c := r.lastCheck(); c != nil {
		fmt.Fprintf(&b, "Verify: `%s` on the result: %s\n", firstLine(c.cmd), c.status())
	}
	switch {
	case r.flow.Branch != "" && !r.inPlace && merged == 0 && state != FlowDone && r.resumable(state):
		// Nothing reached the flow branch yet, but a resume goes on from
		// here: removing the branch or worktree would break it.
		fmt.Fprintf(&b, "Changes: nothing was merged into branch %s yet (worktree %s); adhoc flow resume %s continues the flow.\n",
			r.flow.Branch, r.flow.Worktree, r.flow.ID)
	case r.flow.Branch != "" && !r.inPlace && merged == 0 && state != FlowDone:
		// Nothing reached the flow branch: no merge advice.
		fmt.Fprintf(&b, "Changes: nothing was merged into branch %s (worktree %s).\n", r.flow.Branch, r.flow.Worktree)
		fmt.Fprintf(&b, "  clean up: adhoc worktree remove %s; git -C %s branch -D %s\n", shellWord(r.flow.Worktree), shellWord(r.flow.Cwd), shellWord(r.flow.Branch))
	case r.flow.Branch != "" && !r.inPlace:
		fmt.Fprintf(&b, "Changes: branch %s (worktree %s); merge it into %s when satisfied:\n", r.flow.Branch, r.flow.Worktree, r.flow.BaseBranch)
		base := r.flow.BaseBranch
		if base == "" {
			base = r.flow.BaseCommit
		}
		fmt.Fprintf(&b, "  review:   git -C %s diff %s...%s\n", shellWord(r.flow.Cwd), shellWord(base), shellWord(r.flow.Branch))
		fmt.Fprintf(&b, "  merge:    git -C %s merge --no-ff %s\n", shellWord(r.flow.Cwd), shellWord(r.flow.Branch))
		fmt.Fprintf(&b, "  clean up: adhoc worktree remove %s; git -C %s branch -d %s\n", shellWord(r.flow.Worktree), shellWord(r.flow.Cwd), shellWord(r.flow.Branch))
	case hasWrite && r.inPlace:
		fmt.Fprintf(&b, "Changes: uncommitted, in %s.\n", r.flow.Cwd)
	}
	for _, wt := range kept {
		// A failed task's worktree is kept for the user; say how to remove
		// it once they are done with it.
		fmt.Fprintf(&b, "Kept: %s (a failed task's work); when done with it: adhoc worktree remove %s\n", wt, shellWord(wt))
	}
	if s := r.spent(); s.Calls > 0 {
		fmt.Fprintf(&b, "Spent: %s (%d claude calls over every run of the flow)\n", SpendText(r.opts, s), s.Calls)
		if s.Stalls+s.Timeouts > 0 {
			fmt.Fprintf(&b, "Liveness: %d stall(s), %d timeout(s); see adhoc flow show %s\n", s.Stalls, s.Timeouts, r.flow.ID)
		}
	}
	return b.String()
}

// resumable reports whether a flow that ends in state has work a resume
// goes on with: anything but a failed flow (budget exhausted, waiting for
// approval, cancelled), or a failed one with a task whose work is done
// but not merged (refused for Claude config, or failed at integrate or
// verify), waiting for approval or skipped for the budget.
func (r *run) resumable(state string) bool {
	if state != FlowFailed {
		return true
	}
	for _, id := range r.order {
		t := r.task(id)
		o, _ := DecodeOutcome(t.ResultJSON)
		switch {
		case t.State == TaskNeedsApproval, budgetSkipped(t), gatedBefore(t):
			return true
		case t.Kind == KindWrite && t.State == TaskFailed && o.Stage == OutcomeWorked && o.Result.OK:
			return true
		}
	}
	return false
}

// reportBrief asks the reporter for an HTML report of the summary.
func reportBrief(summary string) string {
	return "You are the reporter of an adhoc flow, running non-interactively. Write a self-contained HTML report (inline CSS, no external " +
		"resources or scripts) of the flow summary below to the file " + ReportFile + " in the current directory. Present the goal, the outcome, " +
		"each task with its state and result, and the next steps for the user. Do not change any other file. Write the report in the language " +
		"of the flow goal.\n\nFlow summary:\n" + summary
}

// shellWord quotes s for a shell command line when it needs it.
func shellWord(s string) string {
	if s != "" && strings.IndexFunc(s, func(c rune) bool {
		return !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("-_./:@%+=,", c))
	}) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// oneLineText joins a text's lines (a note that may span lines).
func oneLineText(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
