package gitx

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// lockRetry are the waits before Merge tries again after finding the
// index locked by another git command.
var lockRetry = []time.Duration{100 * time.Millisecond, 250 * time.Millisecond, 500 * time.Millisecond, time.Second, 2 * time.Second}

// This file holds the git operations of the flow engine's integrate stage
// (plan v0.8 Task 2): committing a worker's changes on its task branch and
// merging task branches into the flow branch. None of them discards work:
// a conflicted merge is left in progress for a resolver (or the user).

// Rev returns the commit id rev names in dir's repository.
func Rev(ctx context.Context, dir, rev string) (string, error) {
	return resolveCommit(ctx, dir, rev)
}

// CurrentBranch is the short name of dir's checked-out branch, "" when
// HEAD is detached.
func CurrentBranch(ctx context.Context, dir string) (string, error) {
	branch, err := run(ctx, dir, opts{readOnly: true}, "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && !errors.Is(err, ErrNotRepo) {
			return "", nil
		}
		return "", err
	}
	return branch, nil
}

// BranchExists reports whether refs/heads/<name> exists in dir's
// repository.
func BranchExists(ctx context.Context, dir, name string) (bool, error) {
	return branchExists(ctx, dir, name)
}

// CommitAll stages every change of dir's work tree (new, modified and
// deleted files that are not ignored: `git add -A`) and commits it with
// msg. It reports false, and makes no commit, when there was nothing to
// commit.
func CommitAll(ctx context.Context, dir, msg string) (bool, error) {
	if strings.TrimSpace(msg) == "" {
		return false, errors.New("git commit: empty commit message")
	}
	if _, err := run(ctx, dir, opts{timeout: LongTimeout}, "add", "-A", "--", "."); err != nil {
		return false, err
	}
	staged, err := hasStaged(ctx, dir)
	if err != nil || !staged {
		return false, err
	}
	if err := Commit(ctx, dir, msg, false); err != nil {
		return false, err
	}
	return true, nil
}

// hasStaged reports whether the index differs from HEAD (or holds
// anything at all in a repository without commits).
func hasStaged(ctx context.Context, dir string) (bool, error) {
	if _, err := headCommit(ctx, dir); errors.Is(err, errNoCommits) {
		out, err := run(ctx, dir, opts{readOnly: true}, "ls-files", "--cached")
		return out != "", err
	}
	_, err := run(ctx, dir, opts{readOnly: true}, "diff", "--cached", "--quiet")
	if err == nil {
		return false, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == 1 {
		return true, nil
	}
	return false, err
}

// Merge merges branch into dir's checked-out branch with a merge commit
// (`git merge --no-ff --no-edit -m msg`). When the merge stops on
// conflicts it returns the conflicted paths and a nil error, leaving the
// merge in progress (MERGE_HEAD, conflict markers) for a resolver;
// ConcludeMerge finishes it. A branch already merged is a no-op.
func Merge(ctx context.Context, dir, branch, msg string) (conflicts []string, err error) {
	if strings.HasPrefix(branch, "-") || branch == "" {
		return nil, errors.New("git merge: invalid branch name")
	}
	if strings.TrimSpace(msg) == "" {
		return nil, errors.New("git merge: empty message")
	}
	var mergeErr error
	for try := 0; ; try++ {
		_, mergeErr = run(ctx, dir, opts{timeout: LongTimeout},
			"merge", "--no-ff", "--no-edit", "-m", msg, branch)
		if mergeErr == nil {
			return nil, nil
		}
		// Another git command (an editor's or a shell prompt's status)
		// holding the index lock makes git refuse before it starts the
		// merge: wait a moment and try again.
		if msg := mergeErr.Error(); !strings.Contains(msg, "index.lock") && !strings.Contains(msg, "Unable to write index") {
			break
		}
		// git may also have recorded the merge (MERGE_HEAD) before it
		// failed to write the index: nothing of it is applied then, and
		// it is forgotten (also on the last try: concluding it would
		// record the branch as merged without its changes).
		if op, err := InProgress(ctx, dir); err != nil || op != "" && ForgetEmptyMerge(ctx, dir) != nil {
			break
		}
		if try >= len(lockRetry) {
			return nil, fmt.Errorf("git merge: the index.lock of %s is held by another process; remove it if it is stale: %w", dir, mergeErr)
		}
		select {
		case <-ctx.Done():
			return nil, mergeErr
		case <-time.After(lockRetry[try]):
		}
	}
	if ctx.Err() != nil || errors.Is(mergeErr, context.DeadlineExceeded) {
		return nil, mergeErr
	}
	files, err := UnmergedFiles(ctx, dir)
	if err != nil {
		return nil, errors.Join(mergeErr, err)
	}
	if len(files) == 0 {
		return nil, mergeErr
	}
	return files, nil
}

// UnmergedFiles lists the paths with unresolved merge conflicts in dir's
// index.
func UnmergedFiles(ctx context.Context, dir string) ([]string, error) {
	out, err := run(ctx, dir, opts{readOnly: true}, "diff", "--name-only", "--diff-filter=U", "-z")
	if err != nil {
		return nil, err
	}
	var files []string
	seen := map[string]bool{}
	for _, f := range strings.Split(out, "\x00") {
		if f != "" && !seen[f] {
			seen[f] = true
			files = append(files, f)
		}
	}
	return files, nil
}

// StagedFiles lists the paths whose content in dir's index differs from
// HEAD and still exists there (added, copied, modified, renamed or with a
// changed type): what a commit would change.
func StagedFiles(ctx context.Context, dir string) ([]string, error) {
	out, err := run(ctx, dir, opts{readOnly: true}, "diff", "--cached", "--name-only", "--no-renames", "--diff-filter=ACMT", "-z", "HEAD", "--")
	if err != nil {
		return nil, err
	}
	var files []string
	for _, f := range strings.Split(out, "\x00") {
		if f != "" {
			files = append(files, f)
		}
	}
	return files, nil
}

// ConcludeMerge finishes the merge in progress in dir after its conflicts
// were resolved in the work tree: it stages every change (`git add -A`)
// and records the merge commit with msg. It fails when no merge is in
// progress.
func ConcludeMerge(ctx context.Context, dir, msg string) error {
	op, err := InProgress(ctx, dir)
	if err != nil {
		return err
	}
	if op != "merging" {
		return errors.New("git merge: no merge in progress")
	}
	if _, err := run(ctx, dir, opts{timeout: LongTimeout}, "add", "-A", "--", "."); err != nil {
		return err
	}
	_, err = run(ctx, dir, opts{timeout: LongTimeout, stdin: msg}, "commit", "--no-edit", "--file=-")
	return err
}

// ForgetEmptyMerge forgets (`git merge --quit`) a merge in progress in dir
// that has applied nothing: MERGE_HEAD is not in HEAD's history, and the
// index and the work tree match HEAD with no untracked file. git leaves
// such a merge when it cannot write the index (another git command holds
// index.lock); concluding it would record the branch as merged without
// its changes. It refuses (an error) any other state.
func ForgetEmptyMerge(ctx context.Context, dir string) error {
	op, err := InProgress(ctx, dir)
	if err != nil {
		return err
	}
	if op != "merging" {
		return errors.New("git merge: no merge in progress")
	}
	head, err := Rev(ctx, dir, "MERGE_HEAD")
	if err != nil {
		return err
	}
	if ok, err := IsAncestor(ctx, dir, head, "HEAD"); err != nil || ok {
		return errors.Join(errors.New("git merge: MERGE_HEAD is already committed"), err)
	}
	for _, args := range [][]string{{"diff", "--quiet", "--cached", "HEAD", "--"}, {"diff", "--quiet", "--", "."}} {
		if _, err := run(ctx, dir, opts{readOnly: true}, args...); err != nil {
			return fmt.Errorf("git merge: the merge in progress has changes: %w", err)
		}
	}
	out, err := run(ctx, dir, opts{readOnly: true}, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return err
	}
	if strings.TrimSpace(out) != "" {
		return errors.New("git merge: the merge in progress left files in the work tree")
	}
	_, err = run(ctx, dir, opts{}, "merge", "--quit")
	return err
}

// ForgetConcludedMerge clears the merge state (MERGE_HEAD, MERGE_MSG,
// MERGE_MODE, AUTO_MERGE) that a merge left in dir after it had already
// committed: git merge killed between its commit and its cleanup (by
// SIGPIPE once the process that read its output died) leaves HEAD at the
// merge commit with MERGE_HEAD still there, and concluding it again would
// make a second merge commit. It refuses unless MERGE_HEAD is in HEAD's
// history and the index and the tracked files match HEAD.
func ForgetConcludedMerge(ctx context.Context, dir string) error {
	op, err := InProgress(ctx, dir)
	if err != nil {
		return err
	}
	if op != "merging" {
		return errors.New("git merge: no merge in progress")
	}
	head, err := Rev(ctx, dir, "MERGE_HEAD")
	if err != nil {
		return err
	}
	if ok, err := IsAncestor(ctx, dir, head, "HEAD"); err != nil || !ok {
		return errors.Join(errors.New("git merge: MERGE_HEAD is not committed yet"), err)
	}
	for _, args := range [][]string{{"diff", "--quiet", "--cached", "HEAD", "--"}, {"diff", "--quiet", "--", "."}} {
		if _, err := run(ctx, dir, opts{readOnly: true}, args...); err != nil {
			return fmt.Errorf("git merge: the merge left changes besides its commit: %w", err)
		}
	}
	names := []string{"MERGE_HEAD", "MERGE_MSG", "MERGE_MODE", "AUTO_MERGE"}
	args := []string{"rev-parse", "--path-format=absolute"}
	for _, n := range names {
		args = append(args, "--git-path", n)
	}
	out, err := run(ctx, dir, opts{readOnly: true}, args...)
	if err != nil {
		return err
	}
	paths := strings.Split(out, "\n")
	if len(paths) != len(names) {
		return fmt.Errorf("git rev-parse --git-path: %d paths for %d names", len(paths), len(names))
	}
	for _, p := range paths {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// DiffRange returns the uncolored diff between two commits (capped at
// DiffMaxBytes, ending in DiffTruncatedNote when cut).
func DiffRange(ctx context.Context, dir, from, to string) (string, error) {
	for _, r := range []string{from, to} {
		if r == "" || strings.HasPrefix(r, "-") {
			return "", errors.New("git diff: invalid revision")
		}
	}
	r, err := runRaw(ctx, dir, opts{readOnly: true, maxOut: DiffMaxBytes},
		"diff", "--no-color", "--no-ext-diff", "--stat", "--patch", from, to, "--")
	if err != nil {
		return "", err
	}
	if r.truncated {
		return trimPartialRune(r.out) + DiffTruncatedNote, nil
	}
	return r.out, nil
}

// IsAncestor reports whether commit a is an ancestor of (or equal to)
// commit b in dir's repository (`git merge-base --is-ancestor`).
func IsAncestor(ctx context.Context, dir, a, b string) (bool, error) {
	for _, r := range []string{a, b} {
		if r == "" || strings.HasPrefix(r, "-") {
			return false, errors.New("git merge-base: invalid revision")
		}
	}
	_, err := run(ctx, dir, opts{readOnly: true}, "merge-base", "--is-ancestor", a, b)
	if err == nil {
		return true, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == 1 {
		return false, nil
	}
	return false, err
}

// UnstagedChanges reports whether dir's work tree differs from its index:
// a modified or deleted tracked file, or an untracked file that is not
// ignored. A merge interrupted while git was updating the work tree
// leaves such changes; one interrupted after it leaves none.
func UnstagedChanges(ctx context.Context, dir string) (bool, error) {
	out, err := run(ctx, dir, opts{readOnly: true}, "status", "--porcelain", "-z", "--untracked-files=normal")
	if err != nil {
		return false, err
	}
	recs := strings.Split(out, "\x00")
	for i := 0; i < len(recs); i++ {
		rec := recs[i]
		if len(rec) < 3 || rec[2] != ' ' {
			continue
		}
		x, y := rec[0], rec[1]
		if x == 'R' || x == 'C' {
			i++ // the next record is the source path
		}
		if y != ' ' || x == '?' {
			return true, nil
		}
	}
	return false, nil
}

// DeleteMergedBranch deletes branch with `git branch -d`, run in dir:
// git refuses (and nothing changes) unless the branch is merged into
// dir's checked-out branch.
func DeleteMergedBranch(ctx context.Context, dir, branch string) error {
	if branch == "" || strings.HasPrefix(branch, "-") {
		return errors.New("git branch: invalid branch name")
	}
	_, err := run(ctx, dir, opts{}, "branch", "-d", "--", branch)
	return err
}
