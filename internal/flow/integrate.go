package flow

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"

	"github.com/ChahwanSong/adhoc/internal/gitx"
	"github.com/ChahwanSong/adhoc/internal/store"
)

// maxReviewDiff caps the diff quoted in a reviewer brief.
const maxReviewDiff = 60 << 10

// VerdictSchema is the reviewer's --json-schema: {verdict: pass|fail,
// issues: [string]}.
func VerdictSchema() string {
	return `{"type":"object","additionalProperties":false,"required":["verdict","issues"],"properties":{` +
		`"verdict":{"type":"string","enum":["pass","fail"],"description":"pass when every acceptance criterion is met"},` +
		`"issues":{"type":"array","items":{"type":"string"},"description":"concrete problems to fix; empty when passing"}}}`
}

// TaskSlug is the worktree slug of a write task: its worktree is
// <worktree root>/<repo key>/flow-<flow>-<task> (or, in the
// in-repository layout, <repo>/.adhoc/worktrees/flow-<flow>-<task>; see
// run.layout) on branch
// adhoc/flow-<flow>-<task>. (Task branches cannot live under the flow
// branch's name, adhoc/flow-<flow>/<task>: git cannot store a ref both as
// a branch and as a directory of branches.)
func TaskSlug(flowID, taskID string) string {
	return flowBranchSlugPref + flowID + "-" + taskID
}

// FlowBranch is the flow branch for flowID: adhoc/flow-<flow>.
func FlowBranch(flowID string) string {
	return gitx.BranchPrefix + flowBranchSlugPref + flowID
}

// taskWorktree returns task id's worktree, creating it from the flow
// branch's current tip (which holds every task integrated so far) or
// reusing the one recorded in the journal. The commit it starts from is
// recorded as Outcome.Base.
func (r *run) taskWorktree(ctx context.Context, id string) (string, error) {
	t := r.task(id)
	if t.Worktree != "" {
		if st, err := os.Stat(t.Worktree); err == nil && st.IsDir() {
			return t.Worktree, nil
		}
	}
	slug := TaskSlug(r.flow.ID, id)
	if !gitx.ValidSlug(slug) {
		return "", fmt.Errorf("worktree name %q is not valid (flow id too long?)", slug)
	}
	// A runner that stopped between creating the worktree and recording
	// it left it behind, with no commit of its own yet (the worker starts
	// only after the journal write): adopt it.
	path, branch, ok, err := gitx.FindWorktree(ctx, r.layout(), r.repo, slug)
	if err != nil {
		return "", err
	}
	var base string
	if ok {
		base, err = gitx.Rev(ctx, r.repo, branch)
	} else if base, err = gitx.Rev(ctx, r.repo, r.flow.Branch); err == nil {
		path, branch, err = gitx.AddWorktree(ctx, r.layout(), r.repo, slug, base)
	}
	if err != nil {
		return "", err
	}
	r.setTask(ctx, id, r.task(id).State, "worktree "+branch, func(t *store.FlowTask) {
		t.Worktree, t.Branch = path, branch
		o, _ := DecodeOutcome(t.ResultJSON)
		o.Base = base
		t.ResultJSON = outcomeJSON(o)
	})
	return path, nil
}

// mergeMessage is the flow branch's merge commit message for task t.
func mergeMessage(flowID string, t *store.FlowTask) string {
	return fmt.Sprintf("flow %s: merge %s\n\n%s", flowID, t.ID, firstLine(t.Title))
}

// integrate merges task id's branch into the flow branch with `git merge
// --no-ff`. The scheduler calls it for one task at a time, in merge-queue
// order (Outcome.MergeSeq), so the flow worktree never sees two merges at
// once; the verify command runs afterwards (verifyMerged), once for the
// tasks merged in a row. A conflict goes to an implementer worker in the
// flow worktree; when it is not resolved, integrate stops the flow,
// leaving the merge in progress and both branches as they are. A merge an
// earlier run left in progress is finished first (recoverMerge; queued
// are the other tasks waiting to merge, whose branch it may be). A branch
// already merged (a resume after the merge) is a no-op. In-place mode has
// nothing to merge.
//
// It returns whether the task is integrated and the flow branch's commit
// right after its merge ("" in place).
func (r *run) integrate(ctx context.Context, id string, queued []string) (bool, string) {
	if r.inPlace {
		return true, ""
	}
	if rid, err := r.recoverMerge(ctx, append([]string{id}, queued...)); err != nil {
		if ctx.Err() == nil && !errors.Is(err, errBudgetStop) {
			r.stopIntegrate(ctx, rid, err)
		}
		return false, ""
	}
	t := r.task(id)
	// A branch that changes Claude configuration (a worker's own commit)
	// is not merged: the task fails and integrate stops, keeping the
	// branches and the task worktree.
	if err := r.mergeGate(ctx, t); err != nil {
		if ctx.Err() == nil {
			r.stopIntegrate(ctx, id, err)
		}
		return false, ""
	}
	r.progress(id, StageIntegrate+": merging "+t.Branch)
	msg := mergeMessage(r.flow.ID, t)
	conflicts, err := gitx.Merge(ctx, r.flow.Worktree, t.Branch, msg)
	if err == nil && len(conflicts) > 0 {
		err = r.resolve(ctx, id, conflicts, msg)
	}
	if err == nil {
		err = r.checkMerged(ctx, t)
	}
	head := ""
	if err == nil {
		head, err = gitx.Rev(ctx, r.flow.Worktree, "HEAD")
	}
	if err != nil {
		// A conflict whose resolver the budget did not let start (or
		// stopped) stays in progress: the next run resolves it
		// (recoverMerge).
		if ctx.Err() == nil && !errors.Is(err, errBudgetStop) {
			r.stopIntegrate(ctx, id, err)
		}
		return false, ""
	}
	return true, head
}

// verifyMerged runs the flow's verify command on what is integrated so
// far and returns its result (nil = no command) and the flow branch's
// commit it ran on ("" in place). ok is false when ctx ended.
func (r *run) verifyMerged(ctx context.Context) (check *checkResult, head string, ok bool) {
	if r.snapshots() {
		head, _ = gitx.Rev(ctx, r.flow.Worktree, "HEAD")
	}
	r.runCheck(ctx)
	if ctx.Err() != nil {
		return nil, "", false
	}
	return r.lastCheck(), head, true
}

// checkMerged makes sure task t's branch tip is in the flow branch.
func (r *run) checkMerged(ctx context.Context, t *store.FlowTask) error {
	ok, err := gitx.IsAncestor(ctx, r.flow.Worktree, t.Branch, "HEAD")
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("branch %s is not part of the flow branch after its merge", t.Branch)
	}
	return nil
}

// recoverMerge finishes a merge an earlier run left in progress in the
// flow worktree (stopped on a conflict the resolver could not fix, or
// interrupted while git ran). MERGE_HEAD must be the tip of one of
// writes' task branches: its conflicts go to the resolver again under
// that task, or, with none left and a work tree that matches the index,
// the merge is concluded. Otherwise it returns an error that says how to
// get out (merge --abort). It returns the task it acted for ("" when none).
func (r *run) recoverMerge(ctx context.Context, writes []string) (string, error) {
	wt := r.flow.Worktree
	op, err := gitx.InProgress(ctx, wt)
	if err != nil || op == "" {
		return "", err
	}
	if op != "merging" {
		return "", fmt.Errorf("a git operation (%s) is in progress in the flow worktree %s; finish or abort it, then resume the flow", op, wt)
	}
	abort := fmt.Sprintf("resolve and commit it, or abort it with `git -C %s merge --abort`, then resume the flow", wt)
	head, err := gitx.Rev(ctx, wt, "MERGE_HEAD")
	if err != nil {
		return "", err
	}
	id := ""
	for _, w := range writes {
		if b := r.task(w).Branch; b != "" {
			if tip, err := gitx.Rev(ctx, wt, b); err == nil && tip == head {
				id = w
				break
			}
		}
	}
	if id == "" {
		return "", fmt.Errorf("a merge of commit %s, which is no task branch being integrated, is in progress in the flow worktree; %s", shortSHA(head), abort)
	}
	t := r.task(id)
	msg := mergeMessage(r.flow.ID, t)
	if done, err := gitx.IsAncestor(ctx, wt, head, "HEAD"); err != nil {
		return id, err
	} else if done {
		// git committed the merge but was killed before it removed
		// MERGE_HEAD (SIGPIPE once the runner reading its output died):
		// concluding it again would merge the task twice.
		r.progress(id, StageIntegrate+": the merge of "+t.Branch+" an earlier run left was already committed")
		if err := gitx.ForgetConcludedMerge(ctx, wt); err != nil {
			return id, fmt.Errorf("the merge of %s an earlier run committed left its merge state behind: %w; %s", t.Branch, err, abort)
		}
		return id, nil
	}
	r.progress(id, StageIntegrate+": finishing the merge of "+t.Branch+" an earlier run left in progress")
	// A merge that changes Claude configuration is neither resolved nor
	// concluded: it stays in progress for the user.
	if err := r.concludeGate(ctx, id); err != nil {
		return id, err
	}
	conflicts, err := gitx.UnmergedFiles(ctx, wt)
	if err != nil {
		return id, err
	}
	if len(conflicts) > 0 {
		return id, r.resolve(ctx, id, conflicts, msg)
	}
	// git records a merge before it writes the index; one that could not
	// (another git command held index.lock) applied nothing, and
	// concluding it would record the branch as merged without its
	// changes: forget it, and merge the task again.
	if gitx.ForgetEmptyMerge(ctx, wt) == nil {
		r.progress(id, StageIntegrate+": the merge of "+t.Branch+" an earlier run left had applied nothing; it is merged again")
		return id, nil
	}
	dirty, err := gitx.UnstagedChanges(ctx, wt)
	if err != nil {
		return id, err
	}
	if dirty {
		return id, fmt.Errorf("the merge of %s left in progress by an earlier run has changes outside the index (interrupted while git updated files); %s", t.Branch, abort)
	}
	// Conflicts staged by hand (or by a resolver's approved git add)
	// with their markers still in them are not committed.
	staged, err := gitx.StagedFiles(ctx, wt)
	if err != nil {
		return id, err
	}
	if left := markersLeft(wt, staged); len(left) > 0 {
		return id, fmt.Errorf("the merge of %s left in progress by an earlier run has conflict markers in %s; %s", t.Branch, strings.Join(left, ", "), abort)
	}
	return id, gitx.ConcludeMerge(ctx, wt, msg)
}

func shortSHA(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

// stopIntegrate fails task id at integrate (id "" = no task to blame)
// and stops the flow. The tasks still waiting to merge stay running with
// their work done (Outcome.Stage worked; the scheduler marks them): a
// resume integrates and verifies them without running their workers
// again, and Journal.Resume puts id back to integrate the same way.
func (r *run) stopIntegrate(ctx context.Context, id string, err error) {
	reason := fmt.Sprintf("integrate stopped: %v; branch %s is kept", err, r.flow.Branch)
	if id != "" {
		reason = fmt.Sprintf("integrate stopped at task %s: %v; branches %s and %s are kept", id, err, r.task(id).Branch, r.flow.Branch)
		detail := "integrate: " + firstLine(err.Error())
		var ce *ClaudeConfigError
		if errors.As(err, &ce) {
			detail = "integrate: " + ce.Short()
		}
		r.setTask(ctx, id, TaskFailed, detail, func(t *store.FlowTask) {
			o, _ := DecodeOutcome(t.ResultJSON)
			o.Note = "integrate: " + err.Error()
			t.ResultJSON = outcomeJSON(o)
		})
	}
	if op, _ := gitx.InProgress(context.WithoutCancel(ctx), r.flow.Worktree); op == "merging" && !strings.Contains(reason, "merge --abort") {
		reason += fmt.Sprintf(" (the merge is left in progress in %s: resolve and commit it, or abort it with `git -C %s merge --abort`, then resume the flow)",
			r.flow.Worktree, r.flow.Worktree)
	}
	r.mu.Lock()
	r.stop = reason
	r.mu.Unlock()
}

// resolve has an implementer worker resolve a conflicted merge in the
// flow worktree, then concludes the merge. It fails (leaving the merge in
// progress) when conflict markers or unmerged paths remain.
func (r *run) resolve(ctx context.Context, id string, conflicts []string, msg string) error {
	t := r.task(id)
	r.progress(id, fmt.Sprintf("%s: conflicts in %s; running the resolver", StageResolve, strings.Join(conflicts, ", ")))
	spec := workerSpec{
		Task: id, Stage: StageResolve, Role: "implementer", Dir: r.flow.Worktree,
		Brief: resolveBrief(r.flow.Goal, t, r.flow.Branch, conflicts), SessionID: uuid.NewString(),
	}
	// Under BudgetHard the budget stops the resolver too: the merge stays
	// in progress and a resumed run resolves it again (recoverMerge).
	res, err := r.runWithRetry(r.workerCtx(ctx), spec)
	if err != nil {
		return err
	}
	if res.Fatal() {
		r.setFatal(fmt.Errorf("%w: resolver for task %s: %s error: %s; %s", ErrFatal, id, res.Class, firstLine(res.Text), res.Hint()))
		return fmt.Errorf("resolver: %s error", res.Class)
	}
	if left := markersLeft(r.flow.Worktree, conflicts); len(left) > 0 {
		why := "the resolver left conflict markers in " + strings.Join(left, ", ")
		if !res.OK {
			why += fmt.Sprintf(" (resolver %s: %s)", res.Class, firstLine(res.Text))
		}
		return fmt.Errorf("merge conflict in %s not resolved: %s", strings.Join(conflicts, ", "), why)
	}
	// Neither the merged branch nor the resolver may bring Claude
	// configuration: the merge stays in progress.
	if err := r.concludeGate(ctx, id); err != nil {
		return err
	}
	if err := gitx.ConcludeMerge(ctx, r.flow.Worktree, msg+"\n\nConflicts resolved by the adhoc resolver: "+strings.Join(conflicts, ", ")); err != nil {
		return fmt.Errorf("conclude the merge: %w", err)
	}
	r.progress(id, StageResolve+": conflicts resolved")
	return nil
}

// markersLeft lists the files (of files, relative to dir) that still hold
// a conflict marker line, or are unreadable.
func markersLeft(dir string, files []string) []string {
	var left []string
	for _, f := range files {
		data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(f)))
		if errors.Is(err, os.ErrNotExist) {
			continue // resolved by deleting the file
		}
		if err != nil || hasMarkers(data) {
			left = append(left, f)
		}
	}
	return left
}

// hasMarkers reports whether data has a line starting a conflict hunk
// ("<<<<<<< ", ">>>>>>> ") or its separator ("=======" alone).
func hasMarkers(data []byte) bool {
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		if strings.HasPrefix(line, "<<<<<<< ") || strings.HasPrefix(line, ">>>>>>> ") || line == "=======" {
			return true
		}
	}
	return sc.Err() != nil
}

// review runs the reviewer for task id on the integrated result: in a
// snapshot of the flow branch at head (the commit the verify command ran
// on, after the task's merge; "" = the flow branch now), so merges that
// go on meanwhile stay out of its view. check is the verify command's
// result on head (nil = none). A task whose reviewer gave no verdict is
// failed here.
func (r *run) review(ctx context.Context, id string, check *checkResult, head string) (Verdict, bool) {
	t := r.task(id)
	r.progress(id, StageVerify)
	dir := r.verifyDir()
	if r.snapshots() {
		var err error
		if head == "" {
			head, err = gitx.Rev(ctx, r.flow.Worktree, "HEAD")
		}
		if err == nil {
			dir, err = r.snapshot(ctx, id, head)
		}
		if err != nil {
			if ctx.Err() == nil {
				note := "verify: snapshot of the flow branch: " + err.Error()
				r.setTask(ctx, id, TaskFailed, firstLine(note), func(t *store.FlowTask) {
					o, _ := DecodeOutcome(t.ResultJSON)
					o.Note = note
					t.ResultJSON = outcomeJSON(o)
				})
			}
			return Verdict{}, false
		}
		defer r.dropSnapshot(id)
	}
	// The task's own changes: its branch against the flow branch commit
	// its worktree started from (not the flow branch's history, which
	// also holds the tasks merged beside it).
	diff, known := "", r.inPlace
	if o, _ := DecodeOutcome(t.ResultJSON); !r.inPlace && o.Base != "" && t.Branch != "" {
		if d, err := gitx.DiffRange(ctx, dir, o.Base, t.Branch); err == nil {
			diff, known = clipBytes(d, maxReviewDiff), true
		}
	}
	spec := workerSpec{
		Task: id, Stage: StageVerify, Role: "reviewer", Kind: KindRead, Dir: dir,
		Brief: reviewBrief(r.flow.Goal, t, diff, known, r.inPlace, verifyNote(check)), SessionID: uuid.NewString(), Schema: VerdictSchema(),
	}
	res, err := r.runWithRetry(r.workerCtx(ctx), spec)
	if err != nil {
		r.workStopped(ctx, id, err)
		return Verdict{}, false
	}
	if res.Fatal() {
		r.setTask(ctx, id, TaskFailed, "verify: "+res.Class+" error", nil)
		r.setFatal(fmt.Errorf("%w: reviewer for task %s: %s error: %s; %s", ErrFatal, id, res.Class, firstLine(res.Text), res.Hint()))
		return Verdict{}, false
	}
	v, verr := parseVerdict(res)
	if verr != nil {
		note := fmt.Sprintf("verify: the reviewer gave no verdict (%s: %s)", res.Class, firstLine(firstNonEmpty(res.Text, verr.Error())))
		r.setTask(ctx, id, TaskFailed, note, func(t *store.FlowTask) {
			o, _ := DecodeOutcome(t.ResultJSON)
			o.Note = note
			t.ResultJSON = outcomeJSON(o)
		})
		return Verdict{}, false
	}
	detail := "verify: pass"
	if !v.Passed() {
		detail = "verify: fail: " + firstLine(strings.Join(v.Issues, "; "))
	}
	r.setTask(ctx, id, TaskRunning, detail, func(t *store.FlowTask) {
		o, _ := DecodeOutcome(t.ResultJSON)
		o.Review = &v
		t.ResultJSON = outcomeJSON(o)
	})
	return v, true
}

// parseVerdict reads the reviewer's structured output (or, failing that,
// a JSON verdict in its text). A verdict counts even when the reviewer
// also hit permission denials.
func parseVerdict(res Result) (Verdict, error) {
	raw := []byte(res.Structured)
	if len(raw) == 0 {
		raw = []byte(stripFences(res.Text))
	}
	var v Verdict
	if len(raw) == 0 {
		return v, errors.New("empty result")
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return v, fmt.Errorf("verdict is not JSON: %w", err)
	}
	if v.Verdict != "pass" && v.Verdict != "fail" {
		return v, fmt.Errorf("verdict %q is neither pass nor fail", v.Verdict)
	}
	return v, nil
}

func firstNonEmpty(s ...string) string {
	for _, x := range s {
		if strings.TrimSpace(x) != "" {
			return x
		}
	}
	return ""
}

// resolveBrief is the conflict resolver's prompt.
func resolveBrief(goal string, t *store.FlowTask, flowBranch string, conflicts []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You are the integrator of an adhoc flow, running non-interactively. Merging branch %s (task %q: %s) into the flow branch %s "+
		"stopped with merge conflicts in the current directory.\n\n", t.Branch, t.ID, firstLine(t.Title), flowBranch)
	b.WriteString("Flow goal:\n")
	b.WriteString(goal)
	b.WriteString("\n\nConflicted files:\n")
	for _, c := range conflicts {
		b.WriteString("- ")
		b.WriteString(c)
		b.WriteByte('\n')
	}
	b.WriteString("\nEdit each conflicted file so that it keeps the intent of both sides and contains no conflict markers (<<<<<<<, =======, >>>>>>>). " +
		"Change only what the conflicts require. Do not run git commands that commit, abort, reset or check out anything: adhoc concludes the merge. " +
		"End with a short report, in the language of the flow goal, of how you resolved each file.\n")
	return b.String()
}

// reviewBrief is the reviewer's prompt for one write task. known tells
// whether diff is the task's diff (empty: no changes); check is the
// result of the flow's verify command ("" = none).
func reviewBrief(goal string, t *store.FlowTask, diff string, known, inPlace bool, check string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You are the reviewer of an adhoc flow, running non-interactively. Review task %q against its acceptance criteria. "+
		"Do not modify any files.\n\n", t.ID)
	b.WriteString("Flow goal:\n")
	b.WriteString(goal)
	b.WriteString("\n\nTask: ")
	b.WriteString(t.Title)
	b.WriteString("\n")
	b.WriteString(t.Brief)
	b.WriteString("\n\nAcceptance criteria:\n")
	b.WriteString(firstNonEmpty(t.Acceptance, "(none given: judge whether the task is done)"))
	b.WriteString("\n")
	if len(t.Files) > 0 {
		b.WriteString("\nFiles the task was to change: ")
		b.WriteString(strings.Join(t.Files, ", "))
		b.WriteString("\n")
	}
	switch {
	case diff != "":
		b.WriteString("\nThe task's changes (its branch against the flow commit it started from; they are merged into the current directory):\n```diff\n")
		b.WriteString(diff)
		b.WriteString("\n```\n")
	case inPlace:
		b.WriteString("\nThe changes are in the current directory (not committed); inspect the files above.\n")
	case known:
		b.WriteString("\nThe task made no file changes.\n")
	default:
		b.WriteString("\nThe task's diff is not available; inspect the files above in the current directory.\n")
	}
	if check != "" {
		b.WriteString("\n")
		b.WriteString(check)
	}
	b.WriteString("\nInspect the files as needed with the Read, Grep and Glob tools (you run read-only: no edits and no shell commands). " +
		"Answer with verdict \"pass\" when every acceptance criterion is met, even if you would have done it differently: what the task and its criteria " +
		"do not ask for (style, file modes, extra cases or polish) is no reason to fail. Answer \"fail\" only for an unmet criterion or a real defect " +
		"(wrong behavior, a broken or missing file), with concrete, actionable issues the worker can fix by editing files.\n")
	return b.String()
}
