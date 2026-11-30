package flow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/ChahwanSong/adhoc/internal/gitx"
	"github.com/ChahwanSong/adhoc/internal/store"
)

// This file is the flow engine's protected-path gate (plan v0.10 Task 3):
// a flow never commits or merges Claude configuration. A project's
// .claude/settings*.json or .mcp.json that reached the flow branch would,
// once the user merges it, load hooks and MCP servers into every
// interactive session opened in the result. configDeny keeps workers from
// writing those files with the editing tools; the gate also catches a
// shell command (or a worker's own git commit) that did.

// ErrClaudeConfig is wrapped by the error of a flow commit or merge that
// was refused because it changes Claude configuration.
var ErrClaudeConfig = errors.New("flows may not change Claude config")

// maxShownPaths caps the paths a ClaudeConfigError names.
const maxShownPaths = 10

// Stages of a ClaudeConfigError: where the flow refused.
const (
	GateCommit   = "commit"   // a worker's work, before its task commit
	GateMerge    = "merge"    // a task branch, before integrate merges it
	GateConclude = "conclude" // a merge in progress in the flow worktree
)

// ClaudeConfigError is a commit or merge a flow refused: it would add,
// change or delete the protected Paths (relative to the work tree).
// Worktree is where the change is kept (the task worktree for a worker's
// commit or a task branch, the flow worktree for a merge in progress).
// Stage (GateCommit, GateMerge, GateConclude), FlowID, TaskID, Branch and
// Base, when set, make the message say how to go on.
type ClaudeConfigError struct {
	Paths    []string
	Worktree string
	Stage    string
	FlowID   string
	TaskID   string
	Branch   string // the task branch (GateMerge)
	Base     string // the commit the task branch started from (GateMerge)
}

// shownPaths lists the paths (at most maxShownPaths).
func (e *ClaudeConfigError) shownPaths() string {
	shown := make([]string, 0, min(len(e.Paths), maxShownPaths)+1)
	for _, p := range e.Paths[:min(len(e.Paths), maxShownPaths)] {
		shown = append(shown, showPath(p))
	}
	if n := len(e.Paths) - maxShownPaths; n > 0 {
		shown = append(shown, fmt.Sprintf("+%d more", n))
	}
	return strings.Join(shown, ", ")
}

// Error names the paths, where the change is kept and the ways on: review
// it (adhoc flow promote), accept it (resume --allow-claude-config) or
// take it out and resume.
func (e *ClaudeConfigError) Error() string {
	paths, wt := e.shownPaths(), showPath(tildePath(e.Worktree))
	flow, task := firstNonEmpty(e.FlowID, "<flow>"), firstNonEmpty(e.TaskID, "<task>")
	accept := "adhoc flow resume " + flow + " --allow-claude-config"
	switch e.Stage {
	case GateCommit:
		return fmt.Sprintf("%s (%s); the work is kept uncommitted in %s: review it (adhoc flow promote %s %s opens a session there), "+
			"then commit it with %s, or restore those paths there and run adhoc flow resume %s",
			ErrClaudeConfig.Error(), paths, wt, flow, task, accept, flow)
	case GateMerge:
		base := firstNonEmpty(shortSHA(e.Base), "<base>")
		return fmt.Sprintf("%s (%s): branch %s of task %s commits it (worktree %s); merge it anyway with %s, "+
			"or commit their restore on that branch (git -C %s checkout %s -- <path>, git rm the new ones, git commit) and run adhoc flow resume %s",
			ErrClaudeConfig.Error(), paths, showPath(e.Branch), task, wt, accept, wt, base, flow)
	case GateConclude:
		return fmt.Sprintf("%s (%s): the merge in progress in %s would commit it; conclude it anyway with %s, "+
			"or take those paths out of the merge (or abort it) and run adhoc flow resume %s",
			ErrClaudeConfig.Error(), paths, wt, accept, flow)
	}
	return fmt.Sprintf("%s (%s); apply by hand from %s or rerun with --allow-claude-config", ErrClaudeConfig.Error(), paths, wt)
}

// Short is the refusal in a few words for a task row: the paths and where
// to read the rest.
func (e *ClaudeConfigError) Short() string {
	s := "Claude config refused (" + e.shownPaths() + ")"
	if e.FlowID != "" {
		s += "; see adhoc flow show " + e.FlowID
	}
	return s
}

// claudeConfigShort turns the note of a Claude-config refusal ("commit:
// flows may not change Claude config (P); ...") into its Short form for a
// task row; ok is false for any other note.
func claudeConfigShort(note, flowID string) (string, bool) {
	i := strings.Index(note, ErrClaudeConfig.Error()+" (")
	if i < 0 {
		return "", false
	}
	rest := note[i+len(ErrClaudeConfig.Error())+2:]
	j := strings.Index(rest, ")")
	if j < 0 {
		return "", false
	}
	e := &ClaudeConfigError{Paths: []string{rest[:j]}, FlowID: flowID}
	return note[:i] + e.Short(), true
}

// tildePath shortens a path under the home directory to ~/...
func tildePath(p string) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" && home != "/" {
		if rest, ok := strings.CutPrefix(p, home+"/"); ok {
			return "~/" + rest
		}
	}
	return p
}

// Is makes errors.Is(err, ErrClaudeConfig) hold.
func (e *ClaudeConfigError) Is(target error) bool { return target == ErrClaudeConfig }

// showPath keeps a path that a model or a repository chose on one
// printable line: one with a control or otherwise unprintable character
// is quoted.
func showPath(p string) string {
	if strings.IndexFunc(p, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
		return strconv.Quote(p)
	}
	return p
}

// ClaudeConfigPaths returns the protected paths among paths (slash
// separated, relative to a work tree), sorted and each once: every path
// with a ".claude" component at any depth (a file named .claude too) and
// every file named ".mcp.json", compared without regard to case (a
// checkout under /mnt/c is case-insensitive).
func ClaudeConfigPaths(paths []string) []string {
	var out []string
	for _, p := range paths {
		if protectedPath(p) {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func protectedPath(p string) bool {
	parts := strings.Split(strings.ReplaceAll(p, `\`, "/"), "/")
	for _, c := range parts {
		if strings.EqualFold(c, ".claude") {
			return true
		}
	}
	return strings.EqualFold(parts[len(parts)-1], ".mcp.json")
}

// claudeConfigGate refuses (a *ClaudeConfigError naming worktree, stage
// and task id) when changes holds a protected path; nil when the flow
// allows Claude config (Options.AllowClaudeConfig) or nothing is
// protected. A listing error is returned as it is: the commit or merge
// does not happen either.
func (r *run) claudeConfigGate(stage, id, worktree string, changes []string, err error) error {
	if err != nil {
		return fmt.Errorf("list the changes to check for Claude config: %w", err)
	}
	if r.opts.AllowClaudeConfig {
		return nil
	}
	if ps := ClaudeConfigPaths(changes); len(ps) > 0 {
		e := &ClaudeConfigError{Paths: ps, Worktree: worktree, Stage: stage, FlowID: r.flow.ID, TaskID: id}
		if t := r.task(id); t != nil && stage == GateMerge {
			o, _ := DecodeOutcome(t.ResultJSON)
			e.Branch, e.Base = t.Branch, o.Base
		}
		return e
	}
	return nil
}

// workChangesGate checks what committing write task's worktree dir would
// put on its branch: the net change from base (the flow branch commit the
// worktree started from) to the work tree, so the commits the worker made
// itself count, and a path restored in the work tree (uncommitted) no
// longer does. With base unknown (""), the work tree's changes
// (integrate's gate still sees the worker's commits).
func (r *run) workChangesGate(ctx context.Context, id, dir, base string) error {
	if r.opts.AllowClaudeConfig {
		return nil
	}
	var changes []string
	var err error
	if base != "" {
		changes, err = gitx.ChangesSince(ctx, dir, base)
	} else {
		changes, err = gitx.WorkTreeChanges(ctx, dir)
	}
	return r.claudeConfigGate(GateCommit, id, dir, changes, err)
}

// mergeGate checks what merging task t's branch into the flow worktree
// brings; a refusal names the task's worktree (where its work is), else
// the flow worktree.
func (r *run) mergeGate(ctx context.Context, t *store.FlowTask) error {
	if r.opts.AllowClaudeConfig {
		return nil
	}
	changes, err := gitx.BranchChanges(ctx, r.flow.Worktree, t.Branch)
	return r.claudeConfigGate(GateMerge, t.ID, firstNonEmpty(t.Worktree, r.flow.Worktree), changes, err)
}

// concludeGate checks what concluding the merge in progress in the flow
// worktree would commit (everything `git add -A` stages: the merged
// changes and the resolver's edits).
func (r *run) concludeGate(ctx context.Context, id string) error {
	if r.opts.AllowClaudeConfig {
		return nil
	}
	changes, err := gitx.WorkTreeChanges(ctx, r.flow.Worktree)
	return r.claudeConfigGate(GateConclude, id, r.flow.Worktree, changes, err)
}

// gatedBefore reports whether write task t's work is done but its commit
// was refused for Claude config (Outcome.Stage gated): a later run commits
// it (the gate again) without running its worker again.
func gatedBefore(t *store.FlowTask) bool {
	if t.Kind != KindWrite {
		return false
	}
	o, err := DecodeOutcome(t.ResultJSON)
	return err == nil && o.Stage == OutcomeGated && o.Result.OK
}

// commitGated commits the work of task id whose commit an earlier run
// refused (gatedBefore), checking it again: the user may have taken the
// Claude config out of the worktree, or resumed with
// --allow-claude-config. It reports whether the task is committed (Stage
// worked, ready to integrate); otherwise the task failed again.
func (r *run) commitGated(ctx context.Context, id string) bool {
	t := r.task(id)
	o, _ := DecodeOutcome(t.ResultJSON)
	fail := func(note, detail string) bool {
		o.Note = note
		r.setTask(ctx, id, TaskFailed, detail, func(t *store.FlowTask) { t.ResultJSON = outcomeJSON(o) })
		return false
	}
	if t.Worktree == "" {
		return fail("commit: the task's worktree is gone", "commit: the task's worktree is gone")
	}
	if err := r.workChangesGate(ctx, id, t.Worktree, o.Base); err != nil {
		var ce *ClaudeConfigError
		if errors.As(err, &ce) {
			return fail("commit: "+err.Error(), "commit: "+ce.Short())
		}
		return fail("commit: "+err.Error(), "commit: "+firstLine(err.Error()))
	}
	if _, err := gitx.CommitAll(ctx, t.Worktree, commitMessage(r.flow.ID, t)); err != nil {
		return fail("commit: "+err.Error(), "commit: "+firstLine(err.Error()))
	}
	o.Stage, o.Note = OutcomeWorked, ""
	r.setTask(ctx, id, TaskRunning, StageWork+": done by an earlier run; committed, integrating", func(t *store.FlowTask) {
		t.ResultJSON = outcomeJSON(o)
	})
	return true
}
