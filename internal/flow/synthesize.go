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
	fmt.Fprintf(&b, "Goal: %s\n", firstLine(r.flow.Goal))
	if reason != "" {
		fmt.Fprintf(&b, "Reason: %s\n", firstLine(reason))
	}
	done := 0
	var lines []string
	hasWrite := false
	for _, id := range r.order {
		t := r.task(id)
		if t.State == TaskDone {
			done++
		}
		if t.Kind == KindWrite {
			hasWrite = true
		}
		o, _ := DecodeOutcome(t.ResultJSON)
		text := firstNonEmpty(o.Note, o.Result.Text)
		if o.Review != nil && !o.Review.Passed() && t.State != TaskDone {
			text = "review: " + strings.Join(o.Review.Issues, "; ")
		}
		line := fmt.Sprintf("  [%s] %s (%s, %s", t.State, t.ID, CanonicalRole(t.Role), t.Kind)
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
	if c := r.lastCheck(); c != nil {
		fmt.Fprintf(&b, "Verify: `%s` on the result: %s\n", firstLine(c.cmd), c.status())
	}
	switch {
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
	if s := r.spent(); s.Calls > 0 {
		fmt.Fprintf(&b, "Spent: %s (%d claude calls over every run of the flow)\n", SpendText(r.opts, s), s.Calls)
		if s.Stalls+s.Timeouts > 0 {
			fmt.Fprintf(&b, "Liveness: %d stall(s), %d timeout(s); see adhoc flow show %s\n", s.Stalls, s.Timeouts, r.flow.ID)
		}
	}
	return b.String()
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
