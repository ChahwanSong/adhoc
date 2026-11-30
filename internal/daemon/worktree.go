package daemon

// This file holds worktree sessions (spec §6.11, plan v0.6 Task 4): a
// session.new with Worktree first creates <root>/<repo key>/<slug> (v0.10
// [worktree] root, d.layout; <repo>/.adhoc/worktrees/<slug> with root =
// "repo") on branch adhoc/<slug> (gitx.AddWorktree, outside d.mu: a
// checkout can take a while) and then starts the session inside it.
// Worktree sessions recorded before v0.10 keep their in-repository
// worktree. The daemon never
// removes a worktree a session ran in: session.kill returns it
// (rpc.KillResult, with the other sessions still working inside it) and
// the client removes it, safely or forced, as the user chose;
// gitx.RemoveWorktree first waits for claude and whatever it started to
// leave the directory.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/ChahwanSong/adhoc/internal/claude"
	"github.com/ChahwanSong/adhoc/internal/gitx"
	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// worktreeFallbackSlug names the worktree of a session whose name and
// directory have no usable characters (gitx.Slugify returned "").
const worktreeFallbackSlug = "session"

// newWorktree is the worktree a session.new created.
type newWorktree struct {
	path, branch string
	cwd          string // the session's directory inside it
	head         string // the commit it was created at
}

// newSessionRPC handles session.new: for a worktree session it creates the
// worktree first (without d.mu), then creates the session as usual under
// d.mu. When the session cannot be created the fresh worktree and its
// branch are discarded again (gitx.DiscardWorktree: only while nothing but
// the checkout is in it).
func (d *Daemon) newSessionRPC(ctx context.Context, p rpc.NewParams) (any, error) {
	var wt *newWorktree
	if p.Worktree && strings.TrimSpace(p.Resume) != "" {
		return nil, errors.New("a resumed conversation cannot start in a new worktree")
	}
	if p.Worktree {
		// Checks that would fail newSession anyway come first, so a
		// doomed request leaves no worktree or branch behind.
		d.mu.Lock()
		ready, cerr := d.ready, d.checkClaude()
		if name := strings.TrimSpace(p.Name); cerr == nil && name != "" && d.nameTaken(name, nil) {
			cerr = d.errNameTaken(name)
		}
		layout := d.layout()
		d.mu.Unlock()
		if !ready {
			return nil, errors.New("daemon is not running")
		}
		if cerr != nil {
			return nil, cerr
		}
		var err error
		if wt, err = d.addWorktree(ctx, layout, &p); err != nil {
			return nil, err
		}
		d.log.Printf("worktree %s (branch %s) created for session %q", wt.path, wt.branch, p.Name)
	}
	res, err := d.locked(ctx, func() (any, error) { return d.newSession(ctx, p, wt) })
	if err != nil && wt != nil {
		rctx, cancel := context.WithTimeout(context.Background(), gitx.LongTimeout)
		defer cancel()
		if rerr := gitx.DiscardWorktree(rctx, wt.path, wt.head); rerr != nil {
			d.log.Printf("remove worktree %s of a failed session.new: %v", wt.path, rerr)
		}
	}
	return res, err
}

// layout is where new session worktrees go: [worktree] root, by default
// paths.WorktreesDir (d.mu held: daemon.reload may change it).
func (d *Daemon) layout() gitx.Layout {
	return gitx.ResolveLayout(d.cfg.Worktree.Root, d.p.WorktreesDir)
}

// othersIn names the sessions other than s that work inside the worktree
// at path (their cwd is in it): removing it would pull the directory from
// under them.
func (d *Daemon) othersIn(s *session, path string) []string {
	if path == "" {
		return nil
	}
	dirs := []string{filepath.Clean(path)}
	if real, err := filepath.EvalSymlinks(path); err == nil && real != dirs[0] {
		dirs = append(dirs, real)
	}
	var names []string
	for _, o := range d.sessions {
		if o == s {
			continue
		}
		for _, dir := range dirs {
			if o.rec.Worktree == path || within(filepath.Clean(o.rec.Cwd), dir) {
				names = append(names, o.rec.Name)
				break
			}
		}
	}
	return names
}

// within reports whether p is dir or lies inside it (lexically).
func within(p, dir string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && filepath.IsLocal(rel)
}

// addWorktree creates the worktree of a session.new with Worktree. The
// slug comes from the session name (else the directory's name); the
// session's directory is the same subdirectory of the worktree as Cwd is
// of its work tree, when that exists in the worktree, else its top.
//
// A claude.json trusting the source directory makes p.Trust true: the
// worktree is a new git root claude has never been told to trust, but it
// is a checkout of that same repository.
func (d *Daemon) addWorktree(ctx context.Context, layout gitx.Layout, p *rpc.NewParams) (*newWorktree, error) {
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
		slug = gitx.Slugify(filepath.Base(cwd)) // a Hangul-only name, say
	}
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
	path, branch, err := gitx.AddWorktree(ctx, layout, cwd, slug, strings.TrimSpace(p.Base))
	if err != nil {
		return nil, err
	}
	wt := &newWorktree{path: path, branch: branch, cwd: path}
	if st, err := gitx.GetStatus(ctx, path); err == nil {
		wt.head = st.Head
	}
	if real, err := filepath.EvalSymlinks(cwd); err == nil {
		if rel, err := filepath.Rel(root, real); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
			if fi, err := os.Stat(filepath.Join(path, rel)); err == nil && fi.IsDir() {
				wt.cwd = filepath.Join(path, rel)
			}
		}
	}
	if !p.Trust && d.p.ClaudeJSON != "" {
		if ok, err := claude.IsTrusted(d.p.ClaudeJSON, cwd); err == nil && ok {
			p.Trust = true
			d.log.Printf("worktree %s: trusted like its repository %s", path, cwd)
		}
	}
	return wt, nil
}
