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
	"strings"
	"sync"
	"syscall"
)

// Layout of adhoc's worktrees inside a repository (spec §6.11).
const (
	// WorktreeDir is where AddWorktree puts worktrees, relative to the
	// main work tree.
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

// AddWorktree creates a worktree for the repository containing repo at
// <main work tree>/.adhoc/worktrees/<slug> on a new branch adhoc/<slug>,
// starting at base (HEAD when ""). When that branch or directory already
// exists (or a stale worktree is registered there) it uses the first free
// <slug>-2, <slug>-3, ... instead, and returns the path and branch it
// used. The current checkout is not touched, uncommitted changes included,
// and .adhoc/ is added to the repository's .git/info/exclude.
//
// In a bare repository with linked worktrees (`git clone --bare` plus
// `git worktree add`) the worktrees go under the work tree containing repo
// instead of the (absent) main work tree.
func AddWorktree(ctx context.Context, repo, slug, base string) (path, branch string, err error) {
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
	if err := ensureExclude(ctx, repo); err != nil {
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
		p := filepath.Join(top, filepath.FromSlash(WorktreeDir), name)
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
		return p, b, nil
	}
	return "", "", fmt.Errorf("no free worktree name for %q (tried %s .. %s-%d)", slug, slug, slug, maxSuffix)
}

// wtEntry is one entry of `git worktree list --porcelain`.
type wtEntry struct {
	path string
	bare bool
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
			if f == "bare" {
				e.bare = true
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
	// Ignored lists ignored files and directories (.env, local databases,
	// notes) that removing deletes, at most maxListed; regenerable build
	// and dependency directories (node_modules/, target/, ...) are left
	// out.
	Ignored []string
	// Hidden lists files marked assume-unchanged or skip-worktree whose
	// content differs from the index: edits `git status` does not show.
	Hidden []string
	// Unpushed lists commits that exist only in this worktree's HEAD, as
	// Unpushed returns them. On a branch they are kept with the branch;
	// on a detached HEAD a forced removal keeps them under a
	// refs/adhoc/removed/ ref.
	Unpushed []string
	// Submodules describes initialized submodules with uncommitted changes
	// or local-only commits ("sub: 2 uncommitted", "sub: 1a2b3c4 msg"):
	// their repositories live inside the worktree's git directory and are
	// deleted with it.
	Submodules []string
}

func (e *UnsafeRemoveError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "worktree %s not removed:", e.Path)
	var parts []string
	for _, c := range []struct {
		n    int
		what string
	}{{e.Staged, "staged"}, {e.Unstaged, "unstaged"}, {e.Untracked, "untracked"}, {e.Conflicts, "conflicted"}} {
		if c.n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", c.n, c.what))
		}
	}
	if len(parts) > 0 {
		fmt.Fprintf(&b, "\n- uncommitted changes (%s): lost if removed", strings.Join(parts, ", "))
	}
	list := func(head string, items []string) {
		if len(items) == 0 {
			return
		}
		b.WriteString("\n- " + head + ":")
		for _, it := range items {
			b.WriteString("\n    " + it)
		}
	}
	list(fmt.Sprintf("%s ignored file(s) deleted with the worktree", countText(len(e.Ignored), maxListed)), e.Ignored)
	list(fmt.Sprintf("%s hidden edit(s) (assume-unchanged/skip-worktree files): lost if removed", countText(len(e.Hidden), maxListed)), e.Hidden)
	list("submodule work deleted with the worktree", e.Submodules)
	if n := len(e.Unpushed); n > 0 {
		where := "on no remote or other branch"
		if e.Branch != "" {
			where = fmt.Sprintf("only on branch %s (kept, not lost)", e.Branch)
		} else if e.Detached {
			where = "on a detached HEAD (a forced removal keeps them under refs/adhoc/removed/)"
		}
		list(fmt.Sprintf("%s commit(s) %s", countText(n, MaxUnpushed), where), e.Unpushed)
	}
	b.WriteString("\nremove with force to delete the worktree anyway")
	if e.Branch != "" {
		fmt.Fprintf(&b, " (branch %s is kept)", e.Branch)
	}
	return b.String()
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
	// KeptRef names the ref a forced removal of a detached HEAD with
	// local-only commits created so they stay reachable
	// (refs/adhoc/removed/<name>-<short id>); "" when none was needed.
	KeptRef string
}

// RemoveWorktree removes the adhoc worktree at path (it must be the top of
// a linked worktree under <work tree>/.adhoc/worktrees). Without force it
// refuses with an *UnsafeRemoveError when removing would lose anything:
// uncommitted changes (untracked files included, whatever
// status.showUntrackedFiles says), ignored files other than regenerable
// build directories, edits hidden by assume-unchanged or skip-worktree,
// work in initialized submodules, or commits that exist only in this
// worktree. With force it removes it anyway, first pointing
// refs/adhoc/removed/<name>-<id> at a detached HEAD whose commits would
// otherwise become unreachable. The worktree's branch is always kept.
func RemoveWorktree(ctx context.Context, path string, force bool) (RemoveResult, error) {
	var res RemoveResult
	path, err := filepath.Abs(path)
	if err != nil {
		return res, err
	}
	if _, err := os.Lstat(path); err != nil {
		return res, fmt.Errorf("worktree %s: %w", path, err)
	}
	root, err := Root(ctx, path)
	if err != nil {
		return res, err
	}
	if !sameFile(root, path) {
		return res, fmt.Errorf("%s is not the top of a worktree (that is %s)", path, root)
	}
	dirs, err := run(ctx, path, opts{readOnly: true}, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir")
	if err != nil {
		return res, err
	}
	gitDir, commonDir, _ := strings.Cut(dirs, "\n")
	if sameFile(gitDir, commonDir) {
		return res, fmt.Errorf("refusing to remove %s: it is the main worktree", path)
	}
	list, err := worktreeList(ctx, path)
	if err != nil {
		return res, err
	}
	owner := ""
	for _, e := range list {
		if !e.bare && !sameFile(e.path, path) && under(path, filepath.Join(e.path, filepath.FromSlash(WorktreeDir))) {
			owner = e.path
			break
		}
	}
	if owner == "" {
		return res, fmt.Errorf("refusing to remove %s: not an adhoc worktree (under <work tree>/%s)", path, WorktreeDir)
	}
	rep, err := removalReport(ctx, path, gitDir)
	if err != nil {
		return res, err
	}
	res.Branch = rep.Branch
	if !force && !rep.safe() {
		return res, rep.UnsafeRemoveError
	}
	if force && rep.Detached && len(rep.Unpushed) > 0 && rep.head != "" {
		name := fmt.Sprintf("refs/adhoc/removed/%s-%s", filepath.Base(path), rep.head[:min(len(rep.head), 12)])
		if _, err := run(ctx, path, opts{}, "update-ref", "-m", "adhoc: keep the detached HEAD of a removed worktree", name, rep.head); err != nil {
			return res, fmt.Errorf("keep the detached HEAD before removing: %w", err)
		}
		res.KeptRef = name
	}
	args := []string{"worktree", "remove"}
	// git refuses to remove a worktree with initialized submodules without
	// --force; the report above has checked them.
	if force || rep.submodules {
		args = append(args, "--force")
	}
	_, err = run(ctx, owner, opts{timeout: LongTimeout}, append(args, path)...)
	return res, err
}

// report is removalReport's result.
type report struct {
	*UnsafeRemoveError
	head       string // HEAD commit id ("" = unborn)
	submodules bool   // the worktree has initialized submodules
}

func (r report) safe() bool {
	e := r.UnsafeRemoveError
	return e.Staged+e.Unstaged+e.Untracked+e.Conflicts == 0 && len(e.Ignored) == 0 &&
		len(e.Hidden) == 0 && len(e.Unpushed) == 0 && len(e.Submodules) == 0
}

// regenerable are ignored directories (by base name) that removing a
// worktree may delete without asking: dependency and build output that
// the project recreates.
var regenerable = map[string]bool{
	"node_modules": true, ".venv": true, "venv": true, "__pycache__": true,
	".pytest_cache": true, ".mypy_cache": true, ".ruff_cache": true, ".tox": true,
	".gradle": true, ".next": true, ".turbo": true, ".parcel-cache": true,
	"target": true, "dist": true, "build": true, ".cache": true,
}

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
	for _, f := range strings.Split(out, "\x00") {
		p, ok := strings.CutPrefix(f, "! ")
		if !ok || (strings.HasSuffix(p, "/") && regenerable[filepath.Base(strings.TrimSuffix(p, "/"))]) {
			continue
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
	}
	if entries, err := os.ReadDir(filepath.Join(gitDir, "modules")); err == nil && len(entries) > 0 {
		r.submodules = true
		if e.Submodules, err = submoduleWork(ctx, path); err != nil {
			return r, err
		}
	}
	return r, nil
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
