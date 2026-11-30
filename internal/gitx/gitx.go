// Package gitx wraps the git CLI for adhoc (spec §6.11): live status for the
// session badges, isolated worktrees (outside the repository under the
// [worktree] root since v0.10, or in <repo>/.adhoc/worktrees; layout.go), and the
// diff/log/commit/push actions of the git popup.
//
// Every call is `git -C <dir> -c core.quotePath=false ...`, never
// interactive and bounded by a timeout (DefaultTimeout; LongTimeout for
// push, commit and worktree add/remove): GIT_TERMINAL_PROMPT=0 and an empty
// GIT_ASKPASS turn every credential prompt into an error, ssh runs with
// BatchMode=yes, and git runs in its own session (no controlling terminal,
// so nothing can open /dev/tty) whose whole process group is stopped on
// timeout: read-only calls are SIGKILLed at once; calls that may write
// (commit, push, worktree add/remove) get SIGTERM first, so git removes its
// .git/index.lock and ref locks, and SIGKILL killGrace later. Read-only
// calls set
// GIT_OPTIONAL_LOCKS=0 so polling never takes the index lock away from the
// user's own git commands. LC_ALL=C keeps git's messages parseable.
//
// gitx never force-pushes and never deletes branches.
package gitx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

// DefaultTimeout bounds every local git call.
const DefaultTimeout = 10 * time.Second

// LongTimeout bounds calls that talk to a remote (push) and the local calls
// that may legitimately run long on a big repository or through hooks
// (commit, worktree add/remove): killing those midway would leave
// .git/index.lock or a half-written work tree behind.
const LongTimeout = 120 * time.Second

// ErrNotRepo reports that a directory is not inside a git work tree: not a
// repository at all, a bare repository, the inside of a .git directory, or a
// directory that does not exist.
var ErrNotRepo = errors.New("not a git work tree")

// waitDelay bounds how long Wait keeps reading pipes after git exits or is
// killed.
const waitDelay = time.Second

// killGrace is how long a writing git call (and the hooks it runs) has to
// exit after SIGTERM before the process group is SIGKILLed.
const killGrace = 5 * time.Second

// scrubbedEnv are variables that would make `git -C <dir>` act on some
// other repository (they are set when adhoc itself is started from a git
// hook) or override the locale forced below.
var scrubbedEnv = map[string]bool{
	"GIT_DIR": true, "GIT_WORK_TREE": true, "GIT_INDEX_FILE": true,
	"GIT_OBJECT_DIRECTORY": true, "GIT_ALTERNATE_OBJECT_DIRECTORIES": true,
	"GIT_COMMON_DIR": true, "GIT_NAMESPACE": true, "GIT_PREFIX": true,
	"GIT_CONFIG_PARAMETERS": true, "GIT_CONFIG_COUNT": true,
	"GIT_TERMINAL_PROMPT": true, "GIT_OPTIONAL_LOCKS": true, "GIT_ASKPASS": true,
	"GIT_PAGER": true,
	"LC_ALL":    true, "LANGUAGE": true,
}

// opts tunes one git call.
type opts struct {
	timeout  time.Duration // 0 = DefaultTimeout
	readOnly bool          // GIT_OPTIONAL_LOCKS=0
	net      bool          // talks to a remote: ssh BatchMode, no GUI credential prompts
	sshCmd   string        // GIT_SSH_COMMAND for net calls ("" = leave unset)
	stdin    string
	maxOut   int // keep at most this many stdout bytes (0 = unlimited)
}

// result is the outcome of one git call.
type result struct {
	out       string
	truncated bool
}

// env returns the environment of a git call: ours minus scrubbedEnv, plus
// the non-interactive settings. o.sshCmd replaces an inherited
// GIT_SSH_COMMAND; without it the user's own stays in effect.
func env(o opts) []string {
	parent := os.Environ()
	out := make([]string, 0, len(parent)+8)
	for _, kv := range parent {
		key, _, _ := strings.Cut(kv, "=")
		if scrubbedEnv[key] || (key == "GIT_SSH_COMMAND" && o.net && o.sshCmd != "") {
			continue
		}
		out = append(out, kv)
	}
	out = append(out,
		"LC_ALL=C",
		"GIT_TERMINAL_PROMPT=0",
		// Empty, not unset: git then skips core.askPass and SSH_ASKPASS
		// too and fails instead of prompting.
		"GIT_ASKPASS=",
		"GIT_PAGER=cat",
	)
	if o.readOnly {
		out = append(out, "GIT_OPTIONAL_LOCKS=0")
	}
	if o.net {
		out = append(out,
			"SSH_ASKPASS_REQUIRE=never",
			// Git Credential Manager (common on WSL) fails instead of
			// opening a sign-in window.
			"GCM_INTERACTIVE=never",
		)
		if o.sshCmd != "" {
			out = append(out, "GIT_SSH_COMMAND="+o.sshCmd)
		}
	}
	return out
}

// run executes `git -C dir -c core.quotePath=false args...` and returns its
// stdout (one trailing newline trimmed). A failure carries git's stderr; a
// directory that is not a work tree yields an error wrapping ErrNotRepo and
// a timeout one wrapping context.DeadlineExceeded.
func run(ctx context.Context, dir string, o opts, args ...string) (string, error) {
	r, err := runRaw(ctx, dir, o, args...)
	return strings.TrimSuffix(r.out, "\n"), err
}

func runRaw(ctx context.Context, dir string, o opts, args ...string) (result, error) {
	if dir == "" {
		return result{}, fmt.Errorf("git: empty directory: %w", ErrNotRepo)
	}
	timeout := o.timeout
	if timeout == 0 {
		timeout = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	argv := append([]string{"-C", dir, "-c", "core.quotePath=false"}, args...)
	cmd := exec.CommandContext(ctx, "git", argv...)
	cmd.Env = env(o)
	// A new session has no controlling terminal: ssh, gpg or a credential
	// helper cannot open /dev/tty and wait for an answer that never comes.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.WaitDelay = waitDelay
	if o.readOnly {
		cmd.Cancel = func() error {
			// Kill the whole group (git plus ssh it started), not just git.
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
	} else {
		// A writing git holds .git/index.lock (or a ref lock) while hooks
		// run: SIGKILL would leave the lock behind and block every later
		// git command in the repository. git removes its locks on SIGTERM.
		cmd.Cancel = func() error {
			pgid := cmd.Process.Pid
			time.AfterFunc(killGrace, func() { _ = syscall.Kill(-pgid, syscall.SIGKILL) })
			return syscall.Kill(-pgid, syscall.SIGTERM)
		}
		// Wait would SIGKILL git itself after WaitDelay: give it the grace.
		cmd.WaitDelay = killGrace + waitDelay
	}
	if o.stdin != "" {
		cmd.Stdin = strings.NewReader(o.stdin)
	}
	stdout := &capWriter{max: o.maxOut}
	var stderr bytes.Buffer
	cmd.Stdout = stdout
	cmd.Stderr = &capWriter{buf: &stderr, max: 64 << 10}
	err := cmd.Run()
	res := result{out: stdout.String(), truncated: stdout.truncated}
	if err == nil {
		return res, nil
	}
	if ctx.Err() != nil {
		return res, fmt.Errorf("git %s in %s: %w", subcommand(args), dir, ctx.Err())
	}
	msg := strings.TrimSpace(stderr.String())
	if msg == "" {
		msg = strings.TrimSpace(res.out)
	}
	if notRepo(msg) {
		return res, fmt.Errorf("%s: %w", firstLine(msg), ErrNotRepo)
	}
	if msg == "" {
		return res, fmt.Errorf("git %s: %w", subcommand(args), err)
	}
	return res, fmt.Errorf("git %s: %w: %s", subcommand(args), err, msg)
}

// notRepo reports whether git's message means "dir is not a work tree".
func notRepo(msg string) bool {
	for _, s := range []string{
		"not a git repository",
		"must be run in a work tree",
		"cannot change to",
	} {
		if strings.Contains(msg, s) {
			return true
		}
	}
	return false
}

// subcommand names a failed call by its first non-option argument.
func subcommand(args []string) string {
	for i := 0; i < len(args); i++ {
		if args[i] == "-c" {
			i++
			continue
		}
		if !strings.HasPrefix(args[i], "-") {
			return args[i]
		}
	}
	return strings.Join(args, " ")
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	return strings.TrimPrefix(s, "fatal: ")
}

// capWriter keeps the first max bytes written (all of them when max is 0)
// and discards the rest while still accepting it, so git never blocks on a
// full pipe.
type capWriter struct {
	buf       *bytes.Buffer
	max       int
	truncated bool
}

func (w *capWriter) Write(p []byte) (int, error) {
	if w.buf == nil {
		w.buf = new(bytes.Buffer)
	}
	n := len(p)
	if w.max > 0 {
		room := w.max - w.buf.Len()
		if room <= 0 {
			w.truncated = w.truncated || n > 0
			return n, nil
		}
		if len(p) > room {
			p = p[:room]
			w.truncated = true
		}
	}
	w.buf.Write(p)
	return n, nil
}

func (w *capWriter) String() string {
	if w.buf == nil {
		return ""
	}
	return w.buf.String()
}

var _ io.Writer = (*capWriter)(nil)

// Root returns the top-level directory of the work tree containing dir. It
// fails with ErrNotRepo outside a work tree (including bare repositories).
func Root(ctx context.Context, dir string) (string, error) {
	out, err := run(ctx, dir, opts{readOnly: true}, "rev-parse", "--show-toplevel")
	if errors.Is(err, ErrNotRepo) || (err == nil && out == "") {
		return "", &NotRepoError{Dir: dir}
	}
	if err != nil {
		return "", err
	}
	return filepath.Clean(out), nil
}

// NotRepoError is Root's error for a directory outside any work tree; it
// matches ErrNotRepo (errors.Is).
type NotRepoError struct{ Dir string }

func (e *NotRepoError) Error() string { return e.Dir + " is not inside a git work tree" }

// Is makes errors.Is(err, ErrNotRepo) true.
func (e *NotRepoError) Is(target error) bool { return target == ErrNotRepo }

// DiffMaxBytes caps the text Diff returns; a longer diff is cut and ends
// with DiffTruncatedNote.
const DiffMaxBytes = 4 << 20

// DiffTruncatedNote ends a diff cut at DiffMaxBytes.
const DiffTruncatedNote = "\n[diff truncated]\n"

// Diff returns the uncolored diff of the work tree against the index, or of
// the index against HEAD when staged. External diff drivers are disabled
// (they may be interactive); the caller colors the text itself.
func Diff(ctx context.Context, dir string, staged bool) (string, error) {
	args := []string{"diff", "--no-color", "--no-ext-diff"}
	if staged {
		args = append(args, "--cached")
	}
	r, err := runRaw(ctx, dir, opts{readOnly: true, maxOut: DiffMaxBytes}, args...)
	if err != nil {
		return "", err
	}
	if r.truncated {
		return trimPartialRune(r.out) + DiffTruncatedNote, nil
	}
	return r.out, nil
}

// trimPartialRune drops a UTF-8 sequence cut short at the end of s.
// CommitTrees identifies exactly what a commit in dir would record, unlike
// the display diffs, which are capped at DiffMaxBytes: index is the tree
// `git commit` records (write-tree of the index) and all the tree
// `git commit -a` records (the work tree of tracked files, from
// `git stash create`, which writes objects but no ref; HEAD's tree when
// nothing changed). A state git cannot commit as is (unmerged entries, no
// initial commit for -a) yields a stable "state:" marker instead of a tree,
// so two snapshots still compare equal only when nothing changed in between
// as far as git can tell.
func CommitTrees(ctx context.Context, dir string) (index, all string, err error) {
	index, err = run(ctx, dir, opts{readOnly: true}, "write-tree")
	if err != nil {
		if errors.Is(err, ErrNotRepo) || errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
			return "", "", err
		}
		index = "state:unmerged"
	}
	stash, err := run(ctx, dir, opts{readOnly: true}, "stash", "create")
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
			return "", "", err
		}
		// No initial commit (or unmerged entries): commit -a records the
		// index there, so the index tree identifies it.
		return index, index, nil
	}
	rev := "HEAD"
	if stash != "" {
		rev = stash
	}
	all, err = run(ctx, dir, opts{readOnly: true}, "rev-parse", "--verify", "--quiet", rev+"^{tree}")
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
			return "", "", err
		}
		return index, index, nil
	}
	return index, all, nil
}

func trimPartialRune(s string) string {
	for i := 0; i < utf8.UTFMax-1 && s != ""; i++ {
		if r, size := utf8.DecodeLastRuneInString(s); r != utf8.RuneError || size != 1 {
			break
		}
		s = s[:len(s)-1]
	}
	return s
}

// DefaultLogCount is how many commits Log shows when n <= 0.
const DefaultLogCount = 50

// Log returns the last n commits of HEAD as an uncolored one-line graph
// with ref names. A repository without commits yields "".
func Log(ctx context.Context, dir string, n int) (string, error) {
	if n <= 0 {
		n = DefaultLogCount
	}
	if _, err := headCommit(ctx, dir); err != nil {
		if errors.Is(err, errNoCommits) {
			return "", nil
		}
		return "", err
	}
	return run(ctx, dir, opts{readOnly: true}, "log", "--no-color", "--graph", "--decorate",
		"--format=%h %ad %an%d %s", "--date=short", fmt.Sprintf("--max-count=%d", n), "HEAD", "--")
}

// Subjects returns the subject lines of the last n commits of HEAD, newest
// first (none in a repository without commits).
func Subjects(ctx context.Context, dir string, n int) ([]string, error) {
	if _, err := headCommit(ctx, dir); err != nil {
		if errors.Is(err, errNoCommits) {
			return nil, nil
		}
		return nil, err
	}
	out, err := run(ctx, dir, opts{readOnly: true}, "log", "--no-color", "--format=%s",
		fmt.Sprintf("--max-count=%d", max(n, 1)), "HEAD", "--")
	if err != nil || out == "" {
		return nil, err
	}
	return strings.Split(out, "\n"), nil
}

// InProgress names the operation a work tree is in the middle of:
// "merging", "rebasing", "cherry-picking", "reverting" or "bisecting"
// ("" = none).
func InProgress(ctx context.Context, dir string) (string, error) {
	marks := []struct{ path, op string }{
		{"rebase-merge", "rebasing"}, {"rebase-apply", "rebasing"}, {"MERGE_HEAD", "merging"},
		{"CHERRY_PICK_HEAD", "cherry-picking"}, {"REVERT_HEAD", "reverting"}, {"BISECT_LOG", "bisecting"},
	}
	args := []string{"rev-parse", "--path-format=absolute"}
	for _, m := range marks {
		args = append(args, "--git-path", m.path)
	}
	out, err := run(ctx, dir, opts{readOnly: true}, args...)
	if err != nil {
		return "", err
	}
	paths := strings.Split(out, "\n")
	for i, m := range marks {
		if i < len(paths) {
			if _, err := os.Lstat(paths[i]); err == nil {
				return m.op, nil
			}
		}
	}
	return "", nil
}

// errNoCommits reports a repository whose HEAD is unborn.
var errNoCommits = errors.New("repository has no commits yet")

// headCommit returns HEAD's commit id, or errNoCommits when HEAD is unborn.
func headCommit(ctx context.Context, dir string) (string, error) {
	return resolveCommit(ctx, dir, "HEAD")
}

// resolveCommit returns the commit id rev names; for an unresolvable HEAD
// it returns errNoCommits.
func resolveCommit(ctx context.Context, dir, rev string) (string, error) {
	if strings.HasPrefix(rev, "-") {
		return "", fmt.Errorf("invalid revision %q", rev)
	}
	out, err := run(ctx, dir, opts{readOnly: true}, "rev-parse", "--verify", "--quiet",
		"--end-of-options", rev+"^{commit}")
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && !errors.Is(err, ErrNotRepo) {
			if rev == "HEAD" {
				return "", errNoCommits
			}
			return "", fmt.Errorf("unknown revision %q", rev)
		}
		return "", err
	}
	return out, nil
}

// Commit records a commit with message msg in dir's repository, first
// staging every modified tracked file when all is set (`commit -a`; new
// files are never added). The message is passed verbatim on stdin.
func Commit(ctx context.Context, dir, msg string, all bool) error {
	if strings.TrimSpace(msg) == "" {
		return errors.New("git commit: empty commit message")
	}
	args := []string{"commit", "--no-edit", "--file=-"}
	if all {
		args = append(args, "--all")
	}
	_, err := run(ctx, dir, opts{timeout: LongTimeout, stdin: msg}, args...)
	return err
}

// DefaultRemote is the remote a push uses when nothing else names one.
const DefaultRemote = "origin"

// lowSpeed makes git give up on an HTTP transfer slower than 1 KB/s for
// 20 s (a stalled or half-down server) well before LongTimeout.
var lowSpeed = []string{"-c", "http.lowSpeedLimit=1000", "-c", "http.lowSpeedTime=20"}

// PushTarget is where a push of the current branch goes.
type PushTarget struct {
	Branch string // the checked-out branch, pushed to the same name
	Remote string
	// Upstream is the branch's current upstream ("origin/main"; "" =
	// none). SetUpstream: the push makes Remote/Branch the upstream,
	// which it does only for a branch without one.
	Upstream    string
	SetUpstream bool
}

// ResolvePush picks the remote a push of dir's current branch goes to, the
// way git itself does, with adhoc's settings in between: explicit (the
// --remote flag), then branch.<b>.pushRemote, remote.pushDefault,
// branch.<b>.remote, then fallback (config [git] remote), then the only
// remote when there is exactly one, then origin. It fails on a detached
// HEAD and when the chosen remote does not exist.
func ResolvePush(ctx context.Context, dir, explicit, fallback string) (PushTarget, error) {
	branch, err := currentBranch(ctx, dir)
	if err != nil {
		return PushTarget{}, err
	}
	t := PushTarget{Branch: branch}
	var branchRemote, merge, pushRemote, pushDefault string
	for _, kv := range []struct {
		key string
		val *string
	}{
		{"branch." + branch + ".remote", &branchRemote},
		{"branch." + branch + ".merge", &merge},
		{"branch." + branch + ".pushRemote", &pushRemote},
		{"remote.pushDefault", &pushDefault},
	} {
		if *kv.val, err = configGet(ctx, dir, kv.key); err != nil {
			return t, err
		}
	}
	if branchRemote != "" && merge != "" {
		t.Upstream = branchRemote + "/" + strings.TrimPrefix(merge, "refs/heads/")
	}
	out, err := run(ctx, dir, opts{readOnly: true}, "remote")
	if err != nil {
		return t, err
	}
	remotes := strings.Fields(out)
	for _, c := range []string{explicit, pushRemote, pushDefault, branchRemote, fallback} {
		if c != "" {
			t.Remote = c
			break
		}
	}
	if t.Remote == "" {
		t.Remote = DefaultRemote
		if len(remotes) == 1 {
			t.Remote = remotes[0]
		}
	}
	switch {
	case strings.HasPrefix(t.Remote, "-"):
		return t, fmt.Errorf("git push: invalid remote %q", t.Remote)
	case len(remotes) == 0:
		return t, errors.New("git push: this repository has no remote (add one with git remote add)")
	case !slices.Contains(remotes, t.Remote):
		return t, fmt.Errorf("git push: no remote %q here (remotes: %s)", t.Remote, strings.Join(remotes, ", "))
	}
	t.SetUpstream = t.Upstream == ""
	return t, nil
}

// currentBranch is the short name of the checked-out branch; a detached
// HEAD is an error.
func currentBranch(ctx context.Context, dir string) (string, error) {
	branch, err := run(ctx, dir, opts{readOnly: true}, "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil {
		if errors.Is(err, ErrNotRepo) || errors.Is(err, context.DeadlineExceeded) {
			return "", err
		}
		return "", errors.New("git push: HEAD is detached; check out a branch first")
	}
	return branch, nil
}

// configGet returns git config key in dir ("" when unset).
func configGet(ctx context.Context, dir, key string) (string, error) {
	out, err := run(ctx, dir, opts{readOnly: true}, "config", "--get", key)
	var ee *exec.ExitError
	if err != nil && errors.As(err, &ee) && ee.ExitCode() == 1 && !errors.Is(err, ErrNotRepo) {
		return "", nil
	}
	return out, err
}

// Push publishes the current branch of dir to the same-named branch on
// remote ("" = ResolvePush's choice): see PushBranch.
func Push(ctx context.Context, dir, remote string) error {
	t, err := ResolvePush(ctx, dir, remote, "")
	if err != nil {
		return err
	}
	return PushBranch(ctx, dir, t)
}

// PushBranch pushes t.Branch to the same-named branch on t.Remote: `git
// push [--set-upstream] <remote> refs/heads/<b>:refs/heads/<b>`, with
// --set-upstream only when t.SetUpstream, so an existing upstream is never
// re-pointed. It refuses when HEAD is no longer on t.Branch (the branch the
// user confirmed). It never forces and never prompts: an authentication
// problem comes back as an error carrying git's message.
func PushBranch(ctx context.Context, dir string, t PushTarget) error {
	if t.Remote == "" || strings.HasPrefix(t.Remote, "-") {
		return fmt.Errorf("git push: invalid remote %q", t.Remote)
	}
	branch, err := currentBranch(ctx, dir)
	if err != nil {
		return err
	}
	if branch != t.Branch {
		return fmt.Errorf("git push: the checked-out branch is now %s, not %s; review again", branch, t.Branch)
	}
	ssh, err := sshCommand(ctx, dir)
	if err != nil {
		return err
	}
	ref := "refs/heads/" + branch
	args := append(append([]string{}, lowSpeed...), "push")
	if t.SetUpstream {
		args = append(args, "--set-upstream")
	}
	_, err = run(ctx, dir, opts{timeout: LongTimeout, net: true, sshCmd: ssh},
		append(args, "--", t.Remote, ref+":"+ref)...)
	return err
}

// sshBatchOpts are appended to the ssh command of network calls: never ask
// for a passphrase, password or host-key confirmation, and give up on an
// unreachable host instead of waiting for TCP to time out.
const sshBatchOpts = "-o BatchMode=yes -o ConnectTimeout=20"

// sshCommand returns the GIT_SSH_COMMAND for a network call in dir. It
// resolves the ssh command the way git does (GIT_SSH_COMMAND, then
// core.sshCommand, then GIT_SSH, then ssh) and appends sshBatchOpts when
// that command is OpenSSH, keeping the user's own options (ssh honors the
// first value given for an option). A non-ssh wrapper is left alone ("" =
// do not override); prompts are still impossible there because git runs
// without a terminal.
func sshCommand(ctx context.Context, dir string) (string, error) {
	base := os.Getenv("GIT_SSH_COMMAND")
	if base == "" {
		out, err := run(ctx, dir, opts{readOnly: true}, "config", "--get", "core.sshCommand")
		var ee *exec.ExitError
		switch {
		case err == nil:
			base = out
		case errors.As(err, &ee) && ee.ExitCode() == 1: // unset
		default:
			return "", err
		}
	}
	if base == "" {
		if prog := os.Getenv("GIT_SSH"); prog != "" {
			if !isOpenSSH(prog) {
				return "", nil
			}
			base = shellQuote(prog)
		}
	}
	return withBatchMode(base), nil
}

// withBatchMode appends sshBatchOpts to an ssh command line ("" = plain
// ssh), or returns "" when the command is not OpenSSH.
func withBatchMode(base string) string {
	base = strings.TrimSpace(base)
	if base == "" {
		return "ssh " + sshBatchOpts
	}
	fields := strings.Fields(base)
	i := 0
	if filepath.Base(strings.Trim(fields[0], `'"`)) == "env" {
		// `env VAR=value ... ssh ...`
		i = 1
		for i < len(fields) && strings.Contains(fields[i], "=") && !strings.HasPrefix(fields[i], "-") {
			i++
		}
		if i == len(fields) {
			return ""
		}
	}
	if !isOpenSSH(strings.Trim(fields[i], `'"`)) {
		return ""
	}
	return base + " " + sshBatchOpts
}

// isOpenSSH reports whether prog is OpenSSH's client: ssh, or ssh.exe
// (Windows OpenSSH, used under WSL to reach the Windows agent, takes the
// same -o options).
func isOpenSSH(prog string) bool {
	b := filepath.Base(prog)
	return b == "ssh" || strings.EqualFold(b, "ssh.exe")
}

// shellQuote quotes s for sh.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
