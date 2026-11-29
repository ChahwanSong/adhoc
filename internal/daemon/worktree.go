package daemon

// This file holds worktree sessions (spec §6.11, plan v0.6 Task 4): a
// session.new with Worktree first creates <repo>/.adhoc/worktrees/<slug>
// on branch adhoc/<slug> (gitx.AddWorktree, outside d.mu: a checkout can
// take a while) and then starts the session inside it. The daemon never
// removes a worktree: session.kill returns it (rpc.KillResult) and the
// client removes it, safely or forced, as the user chose, once claude has
// stopped.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/ChahwanSong/adhoc/internal/gitx"
	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// worktreeFallbackSlug names the worktree of a session whose name has no
// usable characters (gitx.Slugify returned "").
const worktreeFallbackSlug = "session"

// newWorktree is the worktree a session.new created.
type newWorktree struct {
	path, branch string
	cwd          string // the session's directory inside it
}

// newSessionRPC handles session.new: for a worktree session it creates the
// worktree first (without d.mu), then creates the session as usual under
// d.mu. When the session cannot be created the fresh worktree is removed
// again (only if it is still clean; its branch is kept).
func (d *Daemon) newSessionRPC(ctx context.Context, p rpc.NewParams) (any, error) {
	var wt *newWorktree
	if p.Worktree {
		var err error
		if wt, err = d.addWorktree(ctx, p); err != nil {
			return nil, err
		}
		d.log.Printf("worktree %s (branch %s) created for session %q", wt.path, wt.branch, p.Name)
	}
	res, err := d.locked(ctx, func() (any, error) { return d.newSession(ctx, p, wt) })
	if err != nil && wt != nil {
		rctx, cancel := context.WithTimeout(context.Background(), gitx.LongTimeout)
		defer cancel()
		if _, rerr := gitx.RemoveWorktree(rctx, wt.path, false); rerr != nil {
			d.log.Printf("remove worktree %s of a failed session.new: %v", wt.path, rerr)
		}
	}
	return res, err
}

// addWorktree creates the worktree of a session.new with Worktree. The
// slug comes from the session name (or the directory's name); the
// session's directory is the same subdirectory of the worktree as Cwd is of
// its work tree, when that exists in the worktree, else its top.
func (d *Daemon) addWorktree(ctx context.Context, p rpc.NewParams) (*newWorktree, error) {
	cwd := strings.TrimSpace(p.Cwd)
	if cwd == "" {
		cwd = d.p.Home
	}
	if !filepath.IsAbs(cwd) {
		return nil, fmt.Errorf("directory %q is not absolute", p.Cwd)
	}
	cwd = filepath.Clean(cwd)
	switch statDir(cwd) {
	case dirMissing:
		return nil, fmt.Errorf("directory %q does not exist", cwd)
	case dirUnavailable:
		return nil, fmt.Errorf("directory %q is not responding (a hung mount?)", cwd)
	}
	name := strings.TrimSpace(p.Name)
	if name == "" {
		name = filepath.Base(cwd)
	}
	if err := validName(name); err != nil {
		return nil, err
	}
	slug := gitx.Slugify(name)
	if slug == "" {
		slug = worktreeFallbackSlug
	}
	ctx, cancel := context.WithTimeout(ctx, gitx.LongTimeout)
	defer cancel()
	root, err := gitx.Root(ctx, cwd)
	if err != nil {
		if errors.Is(err, gitx.ErrNotRepo) {
			return nil, fmt.Errorf("cannot create a worktree: %w", err)
		}
		return nil, err
	}
	path, branch, err := gitx.AddWorktree(ctx, cwd, slug, strings.TrimSpace(p.Base))
	if err != nil {
		return nil, err
	}
	wt := &newWorktree{path: path, branch: branch, cwd: path}
	if real, err := filepath.EvalSymlinks(cwd); err == nil {
		if rel, err := filepath.Rel(root, real); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
			if fi, err := os.Stat(filepath.Join(path, rel)); err == nil && fi.IsDir() {
				wt.cwd = filepath.Join(path, rel)
			}
		}
	}
	return wt, nil
}
