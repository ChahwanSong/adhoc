package gitx

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// Snapshots are detached worktrees at a fixed commit: a view of that
// commit with its own index and work tree, so that readers (the flow
// engine's reviewers and read tasks) neither see nor block what happens in
// the worktree the commit came from (a merge in progress, its index.lock).
//
// A snapshot can be handed to a person (an interactive session promoted
// from a flow's read task runs in it), so it is removed by force only when
// the caller says it is its own: otherwise only an untouched snapshot is
// removed (ErrSnapshotTouched), one whose HEAD is still the commit it was
// made at (snapshotMark) with nothing changed or added in its work tree.

// ErrSnapshotTouched is why a snapshot was not removed: it has
// uncommitted changes, untracked files or commits made in it.
var ErrSnapshotTouched = errors.New("the snapshot has changes or commits made in it")

// snapshotMark is the file in a snapshot's own git directory that holds
// the commit the snapshot was made at.
const snapshotMark = "adhoc-snapshot"

// AddSnapshot creates a detached worktree <l's directory for repo>/<slug>
// at commit, replacing a snapshot an earlier call left there. It returns
// the worktree's path. The path is fixed by slug, so a claude session
// started in it can be resumed in a later snapshot of the same name.
//
// With force the earlier snapshot is removed whatever is in it. Without,
// an earlier snapshot that was touched (ErrSnapshotTouched) is not lost:
// it is moved aside to <slug>.kept<N>, whose path is returned as kept.
func AddSnapshot(ctx context.Context, l Layout, repo, slug, commit string, force bool) (path, kept string, err error) {
	if !ValidSlug(slug) {
		return "", "", fmt.Errorf("invalid worktree name %q (use letters, digits, '.', '_', '-')", slug)
	}
	top, err := worktreeBase(ctx, repo)
	if err != nil {
		return "", "", err
	}
	oid, err := resolveCommit(ctx, repo, commit)
	if err != nil {
		return "", "", err
	}
	addMu.Lock()
	defer addMu.Unlock()
	dir, err := l.prepare(ctx, repo)
	if err != nil {
		return "", "", err
	}
	p := filepath.Join(dir, slug)
	err = RemoveSnapshot(ctx, p, force)
	if errors.Is(err, ErrSnapshotTouched) {
		kept, err = moveAside(ctx, top, p)
	}
	if err != nil {
		return "", "", fmt.Errorf("replace the snapshot %s: %w", p, err)
	}
	if !l.InRepo() {
		// Removing the earlier snapshot may have removed the emptied
		// <root>/<key> directory with it.
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return "", kept, fmt.Errorf("create the worktree directory: %w", err)
		}
	}
	if _, err := run(ctx, top, opts{timeout: LongTimeout}, "worktree", "add", "--quiet", "--detach", p, oid); err != nil {
		return "", kept, err
	}
	l.keepMarker(ctx, dir, repo)
	gitDir, err := run(ctx, p, opts{readOnly: true}, "rev-parse", "--path-format=absolute", "--git-dir")
	if err == nil {
		err = os.WriteFile(filepath.Join(gitDir, snapshotMark), []byte(oid+"\n"), 0o644)
	}
	if err != nil {
		return "", kept, fmt.Errorf("record the commit of the snapshot %s: %w", p, err)
	}
	return p, kept, nil
}

// moveAside moves the worktree at p to the first free <p>.kept<N> and
// returns that path.
func moveAside(ctx context.Context, top, p string) (string, error) {
	for n := 1; ; n++ {
		aside := p + ".kept" + strconv.Itoa(n)
		if _, err := os.Lstat(aside); errors.Is(err, fs.ErrNotExist) {
			if _, err := run(ctx, top, opts{timeout: LongTimeout}, "worktree", "move", p, aside); err != nil {
				return "", fmt.Errorf("%w; moving it aside failed: %w", ErrSnapshotTouched, err)
			}
			return aside, nil
		} else if err != nil {
			return "", err
		}
	}
}

// RemoveSnapshot removes the snapshot at path (a detached adhoc worktree,
// see AddSnapshot). With force it goes with whatever is in it; without,
// a snapshot that was touched is refused (ErrSnapshotTouched). A path
// that does not exist is no error (a stale registration of it is cleaned
// up); a worktree with a branch checked out is refused, since it is no
// snapshot.
func RemoveSnapshot(ctx context.Context, path string, force bool) error {
	path, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		_, err := removeMissing(ctx, "", path)
		return err
	} else if err != nil {
		return err
	}
	owner, gitDir, keyDir, err := adhocWorktree(ctx, path)
	if err != nil {
		return err
	}
	if _, err := run(ctx, path, opts{readOnly: true}, "symbolic-ref", "--quiet", "HEAD"); err == nil {
		return fmt.Errorf("refusing to remove %s: it has a branch checked out, so it is no snapshot", path)
	} else if ee := (*exec.ExitError)(nil); !errors.As(err, &ee) {
		return err
	}
	if !force {
		if err := untouched(ctx, path, gitDir); err != nil {
			return err
		}
	}
	if _, err := run(ctx, owner, opts{timeout: LongTimeout}, "worktree", "remove", "--force", path); err != nil {
		return err
	}
	removeRepoDirIfEmpty(keyDir)
	return nil
}

// untouched checks that the snapshot at path (its own git directory
// gitDir) has nothing to lose: its HEAD is the commit it was made at (or,
// for one without that record, a commit some branch or tag holds), and
// its work tree has no change and no untracked file that is not ignored.
func untouched(ctx context.Context, path, gitDir string) error {
	head, err := run(ctx, path, opts{readOnly: true}, "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	if err != nil {
		return err
	}
	if mark, err := os.ReadFile(filepath.Join(gitDir, snapshotMark)); err == nil {
		if strings.TrimSpace(string(mark)) != head {
			return fmt.Errorf("%w: its HEAD moved from %s to %s", ErrSnapshotTouched, short(strings.TrimSpace(string(mark))), short(head))
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	} else {
		refs, err := run(ctx, path, opts{readOnly: true}, "for-each-ref", "--count=1", "--contains", head, "refs/heads", "refs/tags")
		if err != nil {
			return err
		}
		if refs == "" {
			return fmt.Errorf("%w: its HEAD %s is on no branch", ErrSnapshotTouched, short(head))
		}
	}
	out, err := run(ctx, path, opts{readOnly: true}, "status", "--porcelain", "--untracked-files=normal")
	if err != nil {
		return err
	}
	if out != "" {
		return fmt.Errorf("%w: %s", ErrSnapshotTouched, firstStatusLine(out))
	}
	return nil
}

func short(oid string) string {
	if len(oid) > 12 {
		return oid[:12]
	}
	return oid
}

// firstStatusLine describes `git status --porcelain` output by its first
// path and how many more there are.
func firstStatusLine(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	s := "changed: " + strings.TrimSpace(lines[0])
	if len(lines) > 1 {
		s += fmt.Sprintf(" and %d more", len(lines)-1)
	}
	return s
}
