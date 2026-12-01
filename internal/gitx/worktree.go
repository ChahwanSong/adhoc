package gitx

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
)

// Names of adhoc's worktrees (spec §6.11; layout.go has where they go).
const (
	// WorktreeDir is where the in-repository layout (Layout{}, v0.6)
	// puts worktrees, relative to the main work tree. Worktrees made
	// there before v0.10 are still recognised whatever the layout.
	WorktreeDir = ".adhoc/worktrees"
	// BranchPrefix starts the name of every branch AddWorktree creates.
	BranchPrefix = "adhoc/"
	// excludeEntry keeps .adhoc/ out of `git status`; it goes into
	// .git/info/exclude, never into a tracked .gitignore.
	excludeEntry = "/.adhoc/"
)

// maxSuffix bounds the unique-suffix search of AddWorktree (slug-2 ...).
const maxSuffix = 100

// MaxUnpushed caps how many commits Unpushed lists.
const MaxUnpushed = 200

// maxListed caps the ignored files, hidden edits and submodule findings an
// UnsafeRemoveError lists.
const maxListed = 20

// slugRE is what a worktree slug may look like: one path component that is
// also a valid ref name component.
var slugRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// ValidSlug reports whether slug can name a worktree directory and its
// adhoc/<slug> branch.
func ValidSlug(slug string) bool {
	return slugRE.MatchString(slug) && !strings.Contains(slug, "..") &&
		!strings.HasSuffix(slug, ".lock") && !strings.HasSuffix(slug, ".")
}

// Slugify turns a session name into a worktree slug: letters and digits
// are kept (ASCII only), runs of anything else become one '-', and the
// result is cut to 40 characters. It returns "" when nothing is left (a
// Hangul-only name, for one); the caller picks a fallback then.
func Slugify(name string) string {
	var b strings.Builder
	dash := false
	for _, r := range name {
		switch {
		case r < 0x80 && (r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_'):
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			dash = false
			b.WriteRune(r)
		default:
			dash = true
		}
	}
	s := b.String()
	if len(s) > 40 {
		s = s[:40]
	}
	s = strings.Trim(s, "-._")
	for strings.Contains(s, "..") {
		s = strings.ReplaceAll(s, "..", ".")
	}
	s = strings.TrimSuffix(s, ".lock")
	if !ValidSlug(s) {
		return ""
	}
	return s
}

// addMu serializes AddWorktree's pick-a-free-name-then-add within this
// process.
var addMu sync.Mutex

// AddWorktree creates a worktree for the repository containing repo in
// l's directory for it (<root>/<repo key>/<slug>, or <main work
// tree>/.adhoc/worktrees/<slug> in the in-repository layout) on a new
// branch adhoc/<slug>, starting at base (HEAD when ""). When that branch
// or directory already exists (or a stale worktree is registered there)
// it uses the first free <slug>-2, <slug>-3, ... instead, and returns the
// path and branch it used. The current checkout is not touched,
// uncommitted changes included. Only the in-repository layout adds
// .adhoc/ to the repository's .git/info/exclude.
//
// In a bare repository with linked worktrees (`git clone --bare` plus
// `git worktree add`) the in-repository layout puts the worktrees under
// the work tree containing repo instead of the (absent) main work tree.
func AddWorktree(ctx context.Context, l Layout, repo, slug, base string) (path, branch string, err error) {
	if !ValidSlug(slug) {
		return "", "", fmt.Errorf("invalid worktree name %q (use letters, digits, '.', '_', '-')", slug)
	}
	if _, err := Root(ctx, repo); err != nil {
		return "", "", err
	}
	top, err := worktreeBase(ctx, repo)
	if err != nil {
		return "", "", err
	}
	if base == "" {
		base = "HEAD"
	}
	oid, err := resolveCommit(ctx, repo, base)
	if err != nil {
		if errors.Is(err, errNoCommits) {
			return "", "", fmt.Errorf("cannot create a worktree: %w", err)
		}
		return "", "", err
	}
	// A branch named "adhoc" makes every refs/heads/adhoc/<x> impossible
	// (a ref cannot be both a file and a directory).
	if taken, err := branchExists(ctx, repo, strings.TrimSuffix(BranchPrefix, "/")); err != nil {
		return "", "", err
	} else if taken {
		return "", "", fmt.Errorf("a branch named %q exists, which blocks the %s<name> branches of worktrees; rename it (git branch -m %s <new name>)",
			strings.TrimSuffix(BranchPrefix, "/"), BranchPrefix, strings.TrimSuffix(BranchPrefix, "/"))
	}

	addMu.Lock()
	defer addMu.Unlock()
	dir, err := l.prepare(ctx, repo)
	if err != nil {
		return "", "", err
	}
	registered, err := worktreePaths(ctx, repo)
	if err != nil {
		return "", "", err
	}
	for i := 1; i <= maxSuffix; i++ {
		name := slug
		if i > 1 {
			name = fmt.Sprintf("%s-%d", slug, i)
		}
		p := filepath.Join(dir, name)
		b := BranchPrefix + name
		if registered[p] {
			continue
		}
		if _, err := os.Lstat(p); err == nil || !errors.Is(err, fs.ErrNotExist) {
			continue
		}
		taken, err := refTaken(ctx, repo, b)
		if err != nil {
			return "", "", err
		}
		if taken {
			continue
		}
		if _, err := run(ctx, top, opts{timeout: LongTimeout},
			"worktree", "add", "--quiet", "-b", b, p, oid); err != nil {
			return "", "", err
		}
		l.keepMarker(ctx, dir, repo)
		return p, b, nil
	}
	return "", "", fmt.Errorf("no free worktree name for %q (tried %s .. %s-%d)", slug, slug, slug, maxSuffix)
}

// wtEntry is one entry of `git worktree list --porcelain`.
type wtEntry struct {
	path     string
	bare     bool
	branch   string // checked-out branch, e.g. "adhoc/x" ("" when detached)
	prunable bool   // its directory is gone
	locked   bool
}

// worktreeList parses `git worktree list --porcelain -z`; the main
// worktree (or the bare repository) comes first.
func worktreeList(ctx context.Context, dir string) ([]wtEntry, error) {
	out, err := run(ctx, dir, opts{readOnly: true}, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil, err
	}
	var list []wtEntry
	for _, rec := range strings.Split(out, "\x00\x00") {
		var e wtEntry
		for _, f := range strings.Split(rec, "\x00") {
			if p, ok := strings.CutPrefix(f, "worktree "); ok {
				e.path = filepath.Clean(p)
			}
			switch {
			case f == "bare":
				e.bare = true
			case strings.HasPrefix(f, "branch refs/heads/"):
				e.branch = strings.TrimPrefix(f, "branch refs/heads/")
			case f == "prunable" || strings.HasPrefix(f, "prunable "):
				e.prunable = true
			case f == "locked" || strings.HasPrefix(f, "locked "):
				e.locked = true
			}
		}
		if e.path != "" {
			list = append(list, e)
		}
	}
	if len(list) == 0 {
		return nil, fmt.Errorf("git worktree list: no worktrees in %q", out)
	}
	return list, nil
}

// worktreeBase is the work tree whose .adhoc/worktrees holds dir's
// repository's adhoc worktrees: the main work tree (even when dir is in a
// linked one), or, for a bare repository, the work tree containing dir.
func worktreeBase(ctx context.Context, dir string) (string, error) {
	list, err := worktreeList(ctx, dir)
	if err != nil {
		return "", err
	}
	if !list[0].bare {
		return list[0].path, nil
	}
	return Root(ctx, dir)
}

// worktreePaths returns every registered worktree path (stale ones too).
func worktreePaths(ctx context.Context, dir string) (map[string]bool, error) {
	list, err := worktreeList(ctx, dir)
	if err != nil {
		return nil, err
	}
	paths := map[string]bool{}
	for _, e := range list {
		paths[e.path] = true
	}
	return paths, nil
}

// branchExists reports whether refs/heads/<name> exists.
func branchExists(ctx context.Context, dir, name string) (bool, error) {
	_, err := run(ctx, dir, opts{readOnly: true}, "show-ref", "--verify", "--quiet", "refs/heads/"+name)
	if err == nil {
		return true, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == 1 {
		return false, nil
	}
	return false, err
}

// refTaken reports whether branch name cannot be created: it exists, or
// some branch lives under it (refs/heads/<name>/...).
func refTaken(ctx context.Context, dir, name string) (bool, error) {
	if ok, err := branchExists(ctx, dir, name); ok || err != nil {
		return ok, err
	}
	out, err := run(ctx, dir, opts{readOnly: true}, "for-each-ref", "--count=1", "--format=%(refname)", "refs/heads/"+name+"/")
	return out != "", err
}

// ensureExclude adds excludeEntry to the repository's info/exclude (shared
// by all its worktrees) unless an equivalent line is already there. The
// check and the append happen under an exclusive flock on the file, so
// concurrent adhoc processes (daemon, CLI) add the entry once.
func ensureExclude(ctx context.Context, dir string) error {
	file, err := run(ctx, dir, opts{readOnly: true}, "rev-parse", "--path-format=absolute", "--git-path", "info/exclude")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(file, os.O_RDWR|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return fmt.Errorf("lock %s: %w", file, err)
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN) //nolint:errcheck // Close unlocks too
	data, err := io.ReadAll(io.NewSectionReader(f, 0, 1<<30))
	if err != nil {
		return fmt.Errorf("read %s: %w", file, err)
	}
	sc := bufio.NewScanner(strings.NewReader(string(data)))
	for sc.Scan() {
		switch strings.TrimSpace(sc.Text()) {
		case ".adhoc", ".adhoc/", "/.adhoc", "/.adhoc/":
			return nil
		}
	}
	text := "# adhoc worktrees\n" + excludeEntry + "\n"
	if len(data) > 0 && !strings.HasSuffix(string(data), "\n") {
		text = "\n" + text
	}
	if _, err := f.WriteString(text); err != nil {
		return fmt.Errorf("write %s: %w", file, err)
	}
	return nil
}

// Unpushed returns, as "<short id> <subject>" lines (newest first, at most
// MaxUnpushed), the commits of HEAD that exist nowhere else: on no
// remote-tracking branch (as of the last fetch) and on no local branch
// other than the checked-out one. Commits HEAD shares with another branch
// (its base branch, say, pushed or not) are not listed. A repository
// without commits has none.
func Unpushed(ctx context.Context, dir string) ([]string, error) {
	if _, err := headCommit(ctx, dir); err != nil {
		if errors.Is(err, errNoCommits) {
			return nil, nil
		}
		return nil, err
	}
	args := []string{"log", "--no-color", "--format=%h %s", fmt.Sprintf("--max-count=%d", MaxUnpushed),
		"HEAD", "--not", "--remotes"}
	if b, err := run(ctx, dir, opts{readOnly: true}, "symbolic-ref", "--quiet", "--short", "HEAD"); err == nil && b != "" {
		args = append(args, "--exclude="+globEscape(b))
	}
	out, err := run(ctx, dir, opts{readOnly: true}, append(args, "--branches", "--")...)
	if err != nil {
		return nil, err
	}
	if out == "" {
		return nil, nil
	}
	return strings.Split(out, "\n"), nil
}

// globEscape escapes the wildcard characters of a ref name for --exclude.
func globEscape(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`)
	return r.Replace(s)
}

// ErrUnsafeRemove is matched (errors.Is) by the *UnsafeRemoveError
// RemoveWorktree returns when removing would lose work.
var ErrUnsafeRemove = errors.New("worktree has work that would be lost")

// UnsafeRemoveError is why RemoveWorktree refused to remove a worktree
// without force.
type UnsafeRemoveError struct {
	Path     string
	Branch   string // kept either way ("" when detached)
	Detached bool
	// Uncommitted entries (lost by a forced removal).
	Staged, Unstaged, Untracked, Conflicts int
	// Changed lists those entries ("modified: a.go", "untracked: notes/"),
	// at most maxListed.
	Changed []string
	// Ignored lists ignored files and directories (.env, local databases,
	// notes) that removing deletes, at most maxListed; regenerable build
	// and dependency directories (node_modules/, target/, ...) are left
	// out unless a git repository or worktree lives inside them.
	Ignored []string
	// Hidden lists files marked assume-unchanged or skip-worktree whose
	// content differs from the index: edits `git status` does not show.
	Hidden []string
	// Unpushed lists commits that exist only in this worktree's HEAD, as
	// Unpushed returns them. On a branch they are kept with the branch;
	// on a detached HEAD a forced removal keeps them under a
	// refs/adhoc/removed/ ref.
	Unpushed []string
	// Orphaned lists commits reachable only from what the worktree's git
	// directory holds: its HEAD reflog (a commit made on a detached HEAD,
	// then left) and its per-worktree refs (refs/worktree/*, refs/bisect/*).
	// A forced removal keeps them under refs/adhoc/removed/ refs.
	Orphaned []string
	// Submodules describes initialized submodules with uncommitted changes
	// or local-only commits ("sub: 2 uncommitted", "sub: 1a2b3c4 msg"):
	// their repositories live inside the worktree's git directory and are
	// deleted with it.
	Submodules []string
}

func (e *UnsafeRemoveError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "worktree %s not removed:", e.Path)
	for _, l := range e.Lines() {
		b.WriteString("\n" + l)
	}
	b.WriteString("\nremove with force to delete the worktree anyway")
	if e.Branch != "" {
		fmt.Fprintf(&b, " (branch %s is kept)", e.Branch)
	}
	return b.String()
}

// Lines describes what removing would lose: one "- " line per finding,
// each followed by its items indented by four spaces.
func (e *UnsafeRemoveError) Lines() []string {
	var lines []string
	var parts []string
	for _, c := range []struct {
		n    int
		what string
	}{{e.Staged, "staged"}, {e.Unstaged, "unstaged"}, {e.Untracked, "untracked"}, {e.Conflicts, "conflicted"}} {
		if c.n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", c.n, c.what))
		}
	}
	list := func(head string, items []string) {
		lines = append(lines, "- "+head+":")
		for _, it := range items {
			lines = append(lines, "    "+it)
		}
	}
	if len(parts) > 0 {
		list(fmt.Sprintf("uncommitted changes (%s): lost if removed", strings.Join(parts, ", ")), e.Changed)
	}
	if len(e.Ignored) > 0 {
		list(fmt.Sprintf("%s ignored file(s) deleted with the worktree", countText(len(e.Ignored), maxListed)), e.Ignored)
	}
	if len(e.Hidden) > 0 {
		list(fmt.Sprintf("%s hidden edit(s) (assume-unchanged/skip-worktree files): lost if removed", countText(len(e.Hidden), maxListed)), e.Hidden)
	}
	if len(e.Submodules) > 0 {
		list("submodule work deleted with the worktree", e.Submodules)
	}
	if n := len(e.Unpushed); n > 0 {
		where := "on no remote or other branch"
		if e.Branch != "" {
			where = fmt.Sprintf("only on branch %s (kept, not lost)", e.Branch)
		} else if e.Detached {
			where = "on a detached HEAD (a forced removal keeps them under refs/adhoc/removed/)"
		}
		list(fmt.Sprintf("%s commit(s) %s", countText(n, MaxUnpushed), where), e.Unpushed)
	}
	if n := len(e.Orphaned); n > 0 {
		list(fmt.Sprintf("%s commit(s) reachable only from this worktree's HEAD history or its own refs (a forced removal keeps them under refs/adhoc/removed/)",
			countText(n, MaxUnpushed)), e.Orphaned)
	}
	return lines
}

// countText is n, with " or more" when it reached the cap.
func countText(n, limit int) string {
	if n >= limit {
		return fmt.Sprintf("%d or more", n)
	}
	return fmt.Sprint(n)
}

// Is makes errors.Is(err, ErrUnsafeRemove) true.
func (e *UnsafeRemoveError) Is(target error) bool { return target == ErrUnsafeRemove }

// RemoveResult describes a removal.
type RemoveResult struct {
	Branch string // the worktree's branch, kept ("" when detached)
	// KeptRef names the first of KeptRefs ("" when there are none).
	KeptRef string
	// KeptRefs are the refs a forced removal created so that commits only
	// the worktree reached stay reachable: its detached HEAD (first) and
	// the tips of its HEAD reflog and per-worktree refs
	// (refs/adhoc/removed/<name>-<short id>).
	KeptRefs []string
	// Gone: the worktree's directory no longer existed; only its stale
	// registration was removed (the branch is kept).
	Gone bool
	// Unregistered (with Gone): no repository listed the path either, so
	// nothing was removed: it never was a worktree, or it was removed
	// before (field demo git N1).
	Unregistered bool
}

// RemoveWorktree removes the adhoc worktree at path (it must be the top of
// a linked worktree adhoc made, in either layout: see adhocWorktree; an
// emptied <root>/<key> directory goes too). It first waits up
// to IdleWait for the processes working inside it to exit and keeps it
// with a *BusyError, even with force, while any still do. Without force it
// refuses with an *UnsafeRemoveError when removing would lose anything:
// uncommitted changes (untracked files included, whatever
// status.showUntrackedFiles says), ignored files other than regenerable
// build directories, edits hidden by assume-unchanged or skip-worktree,
// work in initialized submodules, commits that exist only in this
// worktree, or commits only its HEAD reflog or per-worktree refs reach.
// With force it removes it anyway, first pointing refs/adhoc/removed/
// refs at commits that would otherwise become unreachable. The worktree's
// branch is always kept. When the directory is already gone, its stale
// registration is cleaned up instead (Gone).
func RemoveWorktree(ctx context.Context, path string, force bool) (RemoveResult, error) {
	return RemoveWorktreeIn(ctx, "", path, force)
}

// RemoveWorktreeIn is RemoveWorktree with a hint: repo, when not "", is a
// directory of the repository the worktree belongs to. It is only used to
// unregister a worktree whose directory is gone together with its
// <root>/<key> directory (and so its RepoMarker).
func RemoveWorktreeIn(ctx context.Context, repo, path string, force bool) (RemoveResult, error) {
	var res RemoveResult
	path, err := filepath.Abs(path)
	if err != nil {
		return res, err
	}
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return removeMissing(ctx, repo, path)
	} else if err != nil {
		return res, fmt.Errorf("worktree %s: %w", path, err)
	}
	owner, gitDir, keyDir, err := adhocWorktree(ctx, path)
	if err != nil {
		return res, err
	}
	if procs := waitIdle(ctx, path); len(procs) > 0 {
		return res, &BusyError{Path: path, Procs: procs}
	}
	rep, err := removalReport(ctx, path, gitDir)
	if err != nil {
		return res, err
	}
	res.Branch = rep.Branch
	if !force && !rep.safe() {
		return res, rep.UnsafeRemoveError
	}
	if force {
		var tips []string
		if rep.Detached && len(rep.Unpushed) > 0 && rep.head != "" {
			tips = append(tips, rep.head)
		}
		if tips, err = independent(ctx, path, append(tips, rep.orphanTips...)); err != nil {
			return res, fmt.Errorf("keep the worktree's commits before removing: %w", err)
		}
		for _, oid := range tips {
			name := fmt.Sprintf("refs/adhoc/removed/%s-%s", filepath.Base(path), oid[:min(len(oid), 12)])
			if _, err := run(ctx, path, opts{}, "update-ref", "-m", "adhoc: keep commits of a removed worktree", name, oid); err != nil {
				return res, fmt.Errorf("keep the worktree's commits before removing: %w", err)
			}
			res.KeptRefs = append(res.KeptRefs, name)
		}
		if len(res.KeptRefs) > 0 {
			res.KeptRef = res.KeptRefs[0]
		}
	}
	args := []string{"worktree", "remove"}
	// git refuses to remove a worktree with initialized submodules without
	// --force; the report above has checked them.
	if force || rep.submodules {
		args = append(args, "--force")
	}
	if _, err = run(ctx, owner, opts{timeout: LongTimeout}, append(args, path)...); err != nil {
		return res, err
	}
	removeRepoDirIfEmpty(keyDir)
	return res, nil
}

// adhocWorktree checks that path is the top of a linked worktree adhoc
// made, in either layout: under <work tree>/.adhoc/worktrees (v0.6), or
// directly in a directory named after its repository's RepoKey (v0.10
// root layout). The repository is found with git (the worktree's common
// directory and its main worktree), never from the path alone. It
// returns the directory to run `git worktree remove` in (owner), the
// worktree's git directory, and for the root layout the <root>/<key>
// directory (keyDir, "" otherwise).
func adhocWorktree(ctx context.Context, path string) (owner, gitDir, keyDir string, err error) {
	root, err := Root(ctx, path)
	if err != nil {
		return "", "", "", err
	}
	if !sameFile(root, path) {
		return "", "", "", fmt.Errorf("%s is not the top of a worktree (that is %s)", path, root)
	}
	dirs, err := run(ctx, path, opts{readOnly: true}, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir")
	if err != nil {
		return "", "", "", err
	}
	gitDir, commonDir, _ := strings.Cut(dirs, "\n")
	if sameFile(gitDir, commonDir) {
		return "", "", "", fmt.Errorf("refusing to remove %s: it is the main worktree", path)
	}
	list, err := worktreeList(ctx, path)
	if err != nil {
		return "", "", "", err
	}
	for _, e := range list {
		if !e.bare && !sameFile(e.path, path) && under(path, filepath.Join(e.path, filepath.FromSlash(WorktreeDir))) {
			return e.path, gitDir, "", nil
		}
	}
	key := repoKey(list[0])
	parents := []string{filepath.Dir(path), filepath.Dir(resolve(path))}
	for _, parent := range parents {
		if filepath.Base(parent) == key {
			return mainOwner(list, commonDir), gitDir, parent, nil
		}
	}
	// A repository that was moved has a new key, while its worktrees stay
	// in the old <root>/<key> directory: accept it when that directory's
	// RepoMarker names this repository, or names a common directory that
	// no longer exists (the old place) while git lists path as one of this
	// repository's worktrees; the marker is brought up to date.
	listed := slices.ContainsFunc(list[1:], func(e wtEntry) bool { return sameFile(e.path, path) })
	for _, parent := range parents {
		if !repoKeyRE.MatchString(filepath.Base(parent)) {
			continue
		}
		m := readRepoMarker(parent)
		switch {
		case m == "":
		case sameFile(m, commonDir):
			return mainOwner(list, commonDir), gitDir, parent, nil
		case listed && !dirExists(m):
			if err := writeRepoMarker(ctx, parent, path); err != nil {
				return "", "", "", err
			}
			return mainOwner(list, commonDir), gitDir, parent, nil
		}
	}
	return "", "", "", fmt.Errorf("refusing to remove %s: not an adhoc worktree (not in <worktree root>/%s or <work tree>/%s)", path, key, WorktreeDir)
}

// mainOwner is where git commands about the repository's worktrees run:
// its main work tree, or for a bare repository its git directory.
func mainOwner(list []wtEntry, commonDir string) string {
	if list[0].bare {
		return filepath.Clean(commonDir)
	}
	return list[0].path
}

// removeMissing handles RemoveWorktree of a path that no longer exists
// (deleted while adhoc was not looking): when its repository still
// registers it, the stale registration is removed (git worktree remove of
// a missing directory deletes nothing else), so the name can be used
// again. The branch is kept. The repository is the work tree above
// .adhoc/worktrees (v0.6 layout), or the one the RepoMarker of the
// <root>/<key> directory names (root layout).
func removeMissing(ctx context.Context, hint, path string) (RemoveResult, error) {
	res := RemoveResult{Gone: true}
	parent := filepath.Dir(path)
	var repo, keyDir string
	switch {
	case legacyDir(parent):
		repo = filepath.Dir(filepath.Dir(parent))
	case repoKeyRE.MatchString(filepath.Base(parent)) && readRepoMarker(parent) != "":
		repo, keyDir = readRepoMarker(parent), parent
	case repoKeyRE.MatchString(filepath.Base(parent)) && hint != "":
		// The whole <root>/<key> directory is gone with its marker: the
		// caller knows the repository.
		repo, keyDir = hint, parent
	case repoKeyRE.MatchString(filepath.Base(parent)):
		return res, fmt.Errorf("worktree %s: %w (its repository may still list it: run git -C <repository> worktree prune)", path, fs.ErrNotExist)
	default:
		return res, fmt.Errorf("worktree %s: %w", path, fs.ErrNotExist)
	}
	list, err := worktreeList(ctx, repo)
	if err != nil {
		if errors.Is(err, ErrNotRepo) || (keyDir != "" && !dirExists(repo)) {
			removeRepoDirIfEmpty(keyDir)
			res.Unregistered = true
			return res, nil // the repository is gone too: nothing registers it
		}
		return res, err
	}
	want := filepath.Join(resolve(parent), filepath.Base(path))
	for _, e := range list {
		if e.bare || (e.path != path && e.path != want) {
			continue
		}
		res.Branch = e.branch
		if !e.prunable {
			return res, fmt.Errorf("worktree %s: missing, but git does not report it as prunable", path)
		}
		if e.locked {
			return res, fmt.Errorf("worktree %s is gone but locked; unlock it with 'git worktree unlock %s' and remove it again", path, path)
		}
		owner := ""
		if keyDir != "" {
			owner = mainOwner(list, repo)
		} else if owner, err = worktreeBase(ctx, repo); err != nil {
			return res, err
		}
		if _, err := run(ctx, owner, opts{timeout: LongTimeout}, "worktree", "remove", e.path); err != nil {
			return res, err
		}
		removeRepoDirIfEmpty(keyDir)
		return res, nil
	}
	removeRepoDirIfEmpty(keyDir)
	res.Unregistered = true
	return res, nil // not registered: nothing left to do
}

// dirExists reports whether p is an existing directory.
func dirExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// DiscardWorktree removes a worktree AddWorktree has just created when
// the session it was made for could not start: only when its HEAD is
// still oid and it holds nothing but the checkout (no change, untracked
// or ignored file), and then also deletes its branch if that still points
// at oid. Otherwise it falls back to the safe RemoveWorktree.
func DiscardWorktree(ctx context.Context, path, oid string) error {
	path, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	owner, _, keyDir, err := adhocWorktree(ctx, path)
	if err != nil {
		return err
	}
	out, err := run(ctx, path, opts{readOnly: true}, "status", "--porcelain=v2", "--branch", "-z",
		"--untracked-files=all", "--ignored=matching", "--ignore-submodules=none")
	if err != nil {
		return err
	}
	st, err := parseStatus(out)
	if err != nil {
		return err
	}
	pristine := oid != "" && st.Head == oid && !st.Detached && st.Branch != ""
	for _, f := range strings.Split(out, "\x00") {
		if f != "" && f[0] != '#' {
			pristine = false
		}
	}
	if !pristine {
		_, err := RemoveWorktree(ctx, path, false)
		return err
	}
	if _, err := run(ctx, owner, opts{timeout: LongTimeout}, "worktree", "remove", path); err != nil {
		return err
	}
	removeRepoDirIfEmpty(keyDir)
	_, err = run(ctx, owner, opts{}, "update-ref", "-m", "adhoc: drop the branch of a session that did not start",
		"-d", "refs/heads/"+st.Branch, oid)
	return err
}

// report is removalReport's result.
type report struct {
	*UnsafeRemoveError
	head       string   // HEAD commit id ("" = unborn)
	submodules bool     // the worktree has initialized submodules
	orphanTips []string // full ids of the commits behind Orphaned that the worktree's reflog or refs name
}

func (r report) safe() bool {
	e := r.UnsafeRemoveError
	return e.Staged+e.Unstaged+e.Untracked+e.Conflicts == 0 && len(e.Ignored) == 0 &&
		len(e.Hidden) == 0 && len(e.Unpushed) == 0 && len(e.Orphaned) == 0 && len(e.Submodules) == 0
}

// regenerable are ignored directories (by base name) that removing a
// worktree may delete without asking: dependency and build output that
// the project recreates (unless a git repository or worktree lives
// inside, see nestedRepo).
var regenerable = map[string]bool{
	"node_modules": true, ".venv": true, "venv": true, "__pycache__": true,
	".pytest_cache": true, ".mypy_cache": true, ".ruff_cache": true, ".tox": true,
	".gradle": true, ".next": true, ".turbo": true, ".parcel-cache": true,
	"target": true, "dist": true, "build": true, ".cache": true,
}

// maxScan bounds how many entries of regenerable directories removalReport
// looks through for nested repositories.
const maxScan = 500_000

// removalReport collects what removing the worktree at path (git dir
// gitDir) would lose. It reads the work tree with its own flags, never the
// user's status configuration.
func removalReport(ctx context.Context, path, gitDir string) (report, error) {
	r := report{UnsafeRemoveError: &UnsafeRemoveError{Path: path}}
	out, err := run(ctx, path, opts{readOnly: true}, "status", "--porcelain=v2", "--branch", "-z",
		"--untracked-files=normal", "--ignored=matching", "--ignore-submodules=none")
	if err != nil {
		return r, err
	}
	st, err := parseStatus(out)
	if err != nil {
		return r, err
	}
	e := r.UnsafeRemoveError
	e.Branch, e.Detached, r.head = st.Branch, st.Detached, st.Head
	e.Staged, e.Unstaged, e.Untracked, e.Conflicts = st.Staged, st.Unstaged, st.Untracked, st.Conflicts
	e.Changed = changedEntries(out)
	budget := maxScan
	for _, f := range strings.Split(out, "\x00") {
		p, ok := strings.CutPrefix(f, "! ")
		if !ok {
			continue
		}
		if strings.HasSuffix(p, "/") && regenerable[filepath.Base(strings.TrimSuffix(p, "/"))] {
			nested, complete := nestedRepo(ctx, filepath.Join(path, filepath.FromSlash(p)), &budget)
			switch {
			case nested != "":
				p += " (holds the git repository " + filepath.ToSlash(filepath.Join(strings.TrimSuffix(p, "/"), nested)) + ")"
			case !complete:
				p += " (too large to check for git repositories inside)"
			default:
				continue
			}
		}
		if len(e.Ignored) < maxListed {
			e.Ignored = append(e.Ignored, p)
		}
	}
	if e.Hidden, err = hiddenEdits(ctx, path); err != nil {
		return r, err
	}
	if r.head != "" {
		if e.Unpushed, err = Unpushed(ctx, path); err != nil {
			return r, err
		}
		if e.Orphaned, r.orphanTips, err = orphaned(ctx, path); err != nil {
			return r, err
		}
	}
	if entries, err := os.ReadDir(filepath.Join(gitDir, "modules")); err == nil && len(entries) > 0 {
		r.submodules = true
		if e.Submodules, err = submoduleWork(ctx, path); err != nil {
			return r, err
		}
	}
	return r, nil
}

// changedEntries lists the uncommitted entries of NUL-separated `status
// --porcelain=v2` output as "<kind>: <path>", at most maxListed (with an
// "and N more" line past that).
func changedEntries(out string) []string {
	var list []string
	n := 0
	fields := strings.Split(out, "\x00")
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		if f == "" {
			continue
		}
		var kind, p string
		switch f[0] {
		case '1', '2':
			parts := strings.SplitN(f, " ", 9)
			if f[0] == '2' {
				parts = strings.SplitN(f, " ", 10)
				i++ // the rename source
			}
			if len(f) < 4 || len(parts) < 9 {
				continue
			}
			p = parts[len(parts)-1]
			switch xy := f[2:4]; {
			case strings.Contains(xy, "D"):
				kind = "deleted"
			case f[0] == '2':
				kind = "renamed"
			case strings.Contains(xy, "A"):
				kind = "added"
			default:
				kind = "modified"
			}
		case 'u':
			parts := strings.SplitN(f, " ", 11)
			if len(parts) < 11 {
				continue
			}
			kind, p = "conflicted", parts[10]
		case '?':
			kind, p = "untracked", strings.TrimPrefix(f, "? ")
		default:
			continue
		}
		if n++; n <= maxListed {
			list = append(list, kind+": "+p)
		}
	}
	if n > maxListed {
		list = append(list, fmt.Sprintf("and %d more", n-maxListed))
	}
	return list
}

// nestedRepo looks inside dir (an ignored directory removalReport would
// otherwise skip) for a ".git" entry: a nested repository or linked
// worktree whose commits and files removing would delete. It returns the
// first one's path relative to dir, and complete=false when the budget of
// entries (shared by one report) or ctx ran out first. Symlinks are not
// followed.
func nestedRepo(ctx context.Context, dir string, budget *int) (found string, complete bool) {
	complete = true
	stop := errors.New("stop")
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // unreadable: git status could not see inside either
		}
		if *budget--; *budget < 0 || ctx.Err() != nil {
			complete = false
			return stop
		}
		if d.Name() == ".git" && p != dir {
			found, _ = filepath.Rel(dir, filepath.Dir(p))
			return stop
		}
		return nil
	})
	return found, complete
}

// orphaned lists ("<short id> <subject>", newest first, at most
// MaxUnpushed) the commits that only dir's worktree reaches through what
// its own git directory holds, the HEAD reflog and per-worktree refs
// (refs/worktree/*, refs/bisect/*, refs/rewritten/*), and that no branch,
// remote-tracking branch, tag, refs/adhoc/ ref or the current HEAD
// reaches. tips are the full ids of those reflog entries and refs that
// are themselves such commits.
func orphaned(ctx context.Context, dir string) (lines, tips []string, err error) {
	seen := map[string]bool{}
	var starts []string
	add := func(oid string) {
		if oid = strings.TrimSpace(oid); oid != "" && !seen[oid] {
			seen[oid] = true
			starts = append(starts, oid)
		}
	}
	logs, err := run(ctx, dir, opts{readOnly: true}, "reflog", "show", "--format=%H", "HEAD", "--")
	if err != nil {
		return nil, nil, err
	}
	for _, oid := range strings.Split(logs, "\n") {
		add(oid)
	}
	refs, err := run(ctx, dir, opts{readOnly: true}, "for-each-ref", "--format=%(objecttype) %(objectname) %(*objectname)",
		"refs/worktree/", "refs/bisect/", "refs/rewritten/")
	if err != nil {
		return nil, nil, err
	}
	for _, l := range strings.Split(refs, "\n") {
		f := strings.Fields(l)
		switch {
		case len(f) >= 2 && f[0] == "commit":
			add(f[1])
		case len(f) >= 3 && f[0] == "tag":
			add(f[2])
		}
	}
	if len(starts) == 0 {
		return nil, nil, nil
	}
	not := []string{"--not", "--branches", "--remotes", "--tags", "--glob=refs/adhoc", "HEAD"}
	stdin := strings.Join(starts, "\n") + "\n"
	all, err := run(ctx, dir, opts{readOnly: true, stdin: stdin}, append(append([]string{"rev-list", "--stdin"}, not...), "--")...)
	if err != nil {
		return nil, nil, err
	}
	if all == "" {
		return nil, nil, nil
	}
	lost := map[string]bool{}
	for _, oid := range strings.Split(all, "\n") {
		lost[oid] = true
	}
	for _, oid := range starts {
		if lost[oid] {
			tips = append(tips, oid)
		}
	}
	out, err := run(ctx, dir, opts{readOnly: true, stdin: stdin}, append(append([]string{"log", "--no-color", "--format=%h %s",
		fmt.Sprintf("--max-count=%d", MaxUnpushed), "--stdin"}, not...), "--")...)
	if err != nil {
		return nil, nil, err
	}
	if out != "" {
		lines = strings.Split(out, "\n")
	}
	return lines, tips, nil
}

// independent reduces oids to those no other one of them reaches (git
// merge-base --independent), keeping the order of their first mention.
func independent(ctx context.Context, dir string, oids []string) ([]string, error) {
	var uniq []string
	seen := map[string]bool{}
	for _, o := range oids {
		if !seen[o] {
			seen[o] = true
			uniq = append(uniq, o)
		}
	}
	if len(uniq) < 2 {
		return uniq, nil
	}
	out, err := run(ctx, dir, opts{readOnly: true}, append([]string{"merge-base", "--independent"}, uniq...)...)
	if err != nil {
		return nil, err
	}
	keep := map[string]bool{}
	for _, o := range strings.Split(out, "\n") {
		keep[o] = true
	}
	var res []string
	for _, o := range uniq {
		if keep[o] {
			res = append(res, o)
		}
	}
	return res, nil
}

// hiddenEdits lists the files flagged assume-unchanged or skip-worktree
// whose work tree content differs from the index (at most maxListed).
func hiddenEdits(ctx context.Context, dir string) ([]string, error) {
	out, err := run(ctx, dir, opts{readOnly: true}, "ls-files", "-v", "-z")
	if err != nil {
		return nil, err
	}
	var flagged []string
	for _, f := range strings.Split(out, "\x00") {
		if len(f) < 3 || f[1] != ' ' {
			continue
		}
		// Lower case: assume-unchanged; S: skip-worktree.
		if tag := f[0]; tag == 'S' || (tag >= 'a' && tag <= 'z') {
			if _, err := os.Lstat(filepath.Join(dir, f[2:])); err == nil {
				flagged = append(flagged, f[2:])
			}
		}
	}
	if len(flagged) == 0 {
		return nil, nil
	}
	staged, err := run(ctx, dir, opts{readOnly: true}, append([]string{"ls-files", "-s", "-z", "--"}, flagged...)...)
	if err != nil {
		return nil, err
	}
	index := map[string]string{} // path -> blob id
	var plain []string
	var hidden []string
	for _, f := range strings.Split(staged, "\x00") {
		meta, p, ok := strings.Cut(f, "\t")
		cols := strings.Fields(meta)
		if !ok || len(cols) < 2 {
			continue
		}
		if cols[0] == "120000" || cols[0] == "160000" || strings.ContainsAny(p, "\n") {
			hidden = append(hidden, p) // cannot compare cheaply: count it
			continue
		}
		index[p] = cols[1]
		plain = append(plain, p)
	}
	if len(plain) > 0 {
		ids, err := run(ctx, dir, opts{readOnly: true, stdin: strings.Join(plain, "\n") + "\n"}, "hash-object", "--stdin-paths")
		if err != nil {
			return nil, err
		}
		got := strings.Split(ids, "\n")
		for i, p := range plain {
			if i >= len(got) || got[i] != index[p] {
				hidden = append(hidden, p)
			}
		}
	}
	if len(hidden) > maxListed {
		hidden = hidden[:maxListed]
	}
	return hidden, nil
}

// submoduleScript runs in every initialized submodule (recursively) and
// prints its path, its uncommitted entries and its commits on no remote
// branch, between markers.
const submoduleScript = `printf '@P %s\n' "$displaypath"; ` +
	`git status --porcelain --untracked-files=normal --ignore-submodules=none; ` +
	`printf '@C\n'; git log --no-color --format='%h %s' --max-count=20 HEAD --branches --not --remotes --`

// submoduleWork describes the uncommitted changes and local-only commits
// of dir's initialized submodules (at most maxListed lines).
func submoduleWork(ctx context.Context, dir string) ([]string, error) {
	out, err := run(ctx, dir, opts{readOnly: true, timeout: LongTimeout},
		"submodule", "foreach", "--quiet", "--recursive", submoduleScript)
	if err != nil {
		return nil, err
	}
	var found []string
	sub, dirty, commits := "", 0, false
	flush := func() {
		if sub != "" && dirty > 0 {
			found = append(found, fmt.Sprintf("%s: %d uncommitted", sub, dirty))
		}
	}
	for _, l := range strings.Split(out, "\n") {
		switch {
		case strings.HasPrefix(l, "@P "):
			flush()
			sub, dirty, commits = strings.TrimPrefix(l, "@P "), 0, false
		case l == "@C":
			commits = true
		case l == "":
		case commits:
			found = append(found, sub+": "+l)
		default:
			dirty++
		}
	}
	flush()
	if len(found) > maxListed {
		found = found[:maxListed]
	}
	return found, nil
}

// sameFile reports whether a and b name the same directory, following
// symlinks.
func sameFile(a, b string) bool {
	return resolve(a) == resolve(b)
}

// under reports whether path lies strictly inside dir, following symlinks.
func under(path, dir string) bool {
	rel, err := filepath.Rel(resolve(dir), resolve(path))
	return err == nil && rel != "." && !strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel)
}

func resolve(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}

// FindWorktree returns the worktree AddWorktree(ctx, repo, slug, ...)
// would have made under the exact name slug (no -2, -3 suffix) when it is
// registered, its directory exists and it has branch adhoc/<slug>
// checked out: a caller that crashed between creating a worktree and
// recording it can adopt it instead of making a second one.
func FindWorktree(ctx context.Context, l Layout, repo, slug string) (path, branch string, ok bool, err error) {
	if !ValidSlug(slug) {
		return "", "", false, fmt.Errorf("invalid worktree name %q", slug)
	}
	want, err := l.Target(ctx, repo, slug)
	if err != nil {
		return "", "", false, err
	}
	list, err := worktreeList(ctx, repo)
	if err != nil {
		return "", "", false, err
	}
	real := filepath.Join(resolve(filepath.Dir(want)), slug)
	for _, e := range list {
		if (e.path != want && e.path != real) || e.prunable || e.branch != BranchPrefix+slug {
			continue
		}
		if st, err := os.Stat(e.path); err == nil && st.IsDir() {
			return e.path, e.branch, true, nil
		}
	}
	return "", "", false, nil
}
