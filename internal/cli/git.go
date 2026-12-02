package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"strings"
	"time"

	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/envx"
	"github.com/ChahwanSong/adhoc/internal/gitx"
	"github.com/ChahwanSong/adhoc/internal/paths"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/selfupdate"
	"github.com/ChahwanSong/adhoc/internal/tmux"
	"github.com/ChahwanSong/adhoc/internal/ui/gitview"
)

// runGitView runs the git popup; tests replace it.
var runGitView = gitview.Run

// focusedSession returns the session of the active grid tile while the
// grid is up ("" elsewhere: the shown session), from the tmux server at
// socket; tests replace it.
var focusedSession = func(socket string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := tmux.New(socket).Run(ctx, "display-message", "-p", tmux.FocusedSessionFormat)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// gitReadTimeout bounds the read-only git calls of one command.
const gitReadTimeout = 30 * time.Second

var gitVerbs = map[string]bool{"status": true, "diff": true, "log": true, "commit": true, "push": true}

// cmdGit handles `git [status|diff|log|commit|push] [<session>]` (spec
// §6.11) for a session's working directory ("" or none = the shown
// session; in a popup over the grid view, the active tile's session).
//
// On a terminal (like `adhoc events`), and always with --popup (the M-g
// binding, the palette, the sidebar's g), it opens the git view: the verb
// picks the first tab, or starts the commit editor or the push
// confirmation; errors are shown in the view. Elsewhere, with --plain, or
// for `commit -m`:
//
//   - status, diff, log print the branch and changed files, the staged
//     and unstaged diffs, or the last -n commits;
//   - commit -m MSG [--all] commits after a y/N confirmation (--yes skips
//     it; required without a terminal);
//   - push [--remote R] pushes the current branch (never forced, never
//     prompting for credentials) and sets its upstream.
func (a *app) cmdGit(args []string) error {
	fs := flag.NewFlagSet("git", flag.ContinueOnError)
	popup := fs.Bool("popup", false, "open the git view")
	plain := fs.Bool("plain", false, "print or act instead of opening the git view")
	msg := fs.String("m", "", "commit message")
	all := fs.Bool("all", false, "commit all tracked changes (commit -a)")
	fs.BoolVar(all, "a", false, "commit all tracked changes (commit -a)")
	yes := fs.Bool("yes", false, "commit without asking")
	fs.BoolVar(yes, "y", false, "commit without asking")
	remote := fs.String("remote", "", "push remote (default: the branch's remote, [git] remote, the only remote, origin)")
	n := fs.Int("n", 20, "log: number of commits")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	verb := ""
	if len(pos) > 0 && gitVerbs[pos[0]] {
		verb, pos = pos[0], pos[1:]
		if len(pos) == 0 {
			if err := a.verbNotSession(verb); err != nil {
				return err
			}
		}
	}
	if len(pos) > 1 {
		return usagef("git: want [status|diff|log|commit|push] [<id|name>]")
	}
	ref := ""
	if len(pos) == 1 {
		ref = pos[0]
	}
	if strings.HasPrefix(*remote, "-") {
		return usagef("git: invalid --remote %q", *remote)
	}
	p, err := a.paths()
	if err != nil {
		return err
	}
	if *popup && *plain {
		return usagef("git: --popup and --plain exclude each other")
	}
	terminal := a.interactive && isTerminal(a.stdout)
	if *popup || (terminal && !*plain && (verb != "commit" || *msg == "")) {
		return a.gitPopup(p, verb, ref, *remote)
	}
	v, _, err := gitSession(p, ref)
	if err != nil {
		return err
	}
	switch verb {
	case "", "status":
		return a.gitStatus(v)
	case "diff":
		return a.gitDiff(v)
	case "log":
		return a.gitLog(v, *n)
	case "commit":
		return a.gitCommit(p, v, *msg, *all, *yes)
	default: // push
		return a.gitPush(p, a.loadConfig(p), v, *remote)
	}
}

// verbNotSession refuses a lone verb that is also a session's name
// (`adhoc git push` with a session named push): the user must say which
// they mean (`adhoc git status push`, or `adhoc git push <session>`).
func (a *app) verbNotSession(verb string) error {
	p, err := a.paths()
	if err != nil {
		return nil
	}
	var snap rpc.Snapshot
	if callAt(p, rpc.MethodStateGet, nil, &snap) != nil {
		return nil // the command reports the daemon itself
	}
	for _, v := range snap.Sessions {
		if v.Name == verb {
			return usagef("git: %q is both a verb and a session name; use 'adhoc git status %s' for the session or 'adhoc git %s <session>'", verb, verb, verb)
		}
	}
	return nil
}

// gitSession resolves ref ("" = the shown session) through the daemon.
// gitSession returns session ref ("" = the shown one) and the daemon's
// version.
func gitSession(p paths.Paths, ref string) (rpc.SessionView, string, error) {
	var snap rpc.Snapshot
	if err := callAt(p, rpc.MethodStateGet, nil, &snap); err != nil {
		return rpc.SessionView{}, "", err
	}
	if ref == "" {
		if snap.Shown == "" {
			return rpc.SessionView{}, snap.Version, errors.New("no session is shown")
		}
		ref = snap.Shown
	}
	v, ok := findSession(snap, ref)
	if !ok {
		return rpc.SessionView{}, snap.Version, fmt.Errorf("no session %q", ref)
	}
	return v, snap.Version, nil
}

// sessionViewModelSince is the first daemon version whose SessionView
// carries Model.
const sessionViewModelSince = "v0.10.4"

// sessionModel is the --model session v runs with. A daemon older than
// sessionViewModelSince (still running after a self-update, until
// restart-daemon) sends no model, so its profile's model stands in, as
// before. A release that cannot be told (a dev build) is taken as new.
func sessionModel(v rpc.SessionView, daemonVersion string, cfg config.Config) string {
	if v.Model != "" {
		return v.Model
	}
	if dv, err := selfupdate.ParseVersion(daemonVersion); err == nil && !dv.Dev {
		if since, _ := selfupdate.ParseVersion(sessionViewModelSince); dv.Compare(since) < 0 {
			return cfg.Profile(v.Profile).Model
		}
	}
	return ""
}

// gitPopup opens the git view for session ref.
func (a *app) gitPopup(p paths.Paths, verb, ref, remote string) error {
	cfg := a.loadConfig(p)
	o := a.gitViewOptions(p, cfg, verb, ref, remote)
	return runGitView(o)
}

func (a *app) gitViewOptions(p paths.Paths, cfg config.Config, verb, ref, remote string) gitview.Options {
	o := gitview.Options{Remote: remote, Theme: activeTheme(p, cfg)}
	switch verb {
	case "diff":
		o.Tab = gitview.TabDiff
	case "log":
		o.Tab = gitview.TabLog
	case "commit":
		o.Action = gitview.ActionCommit
	case "push":
		o.Action = gitview.ActionPush
	}
	// tmux 3.4 does not expand formats in a popup's command, so the M-g
	// popup asks tmux which session it is for (like the palette does).
	if ref == "" && a.getenv("TMUX") != "" {
		ref = focusedSession(p.Socket)
	}
	v, daemonVersion, err := gitSession(p, ref)
	if err != nil {
		o.Err = err
		return o
	}
	o.Title, o.Dir = v.Name, v.Cwd
	o.RemoteFor = gitRemoteFor(cfg.Git)
	o.Refresh = func(cwd, repo string) { gitRefresh(p, cwd, repo) }
	o.LookTools()
	// The suggestion runs claude like the session does: the allowlisted
	// environment and the session's model (recorded when it was created,
	// like its relaunches use; "" = claude's default, no --model).
	o.Suggest = gitview.ClaudeSuggester(p.ClaudeBinary(cfg.Claude.Binary), sessionModel(v, daemonVersion, cfg),
		envx.Build(a.environ(), cfg.Env.Passthrough))
	return o
}

func (a *app) gitStatus(v rpc.SessionView) error {
	ctx, cancel := context.WithTimeout(context.Background(), gitReadTimeout)
	defer cancel()
	st, err := gitx.GetStatus(ctx, v.Cwd)
	if err != nil {
		return err
	}
	files, more, err := gitx.Files(ctx, v.Cwd)
	if err != nil {
		return err
	}
	branch := st.Branch
	switch {
	case st.Detached:
		branch = "detached at " + shortHash(st.Head)
	case st.Head == "":
		branch += " (no commits yet)"
	}
	if st.Upstream != "" {
		branch += fmt.Sprintf(" → %s (ahead %d, behind %d)", st.Upstream, st.Ahead, st.Behind)
	}
	changes := fmt.Sprintf("%d staged, %d unstaged, %d untracked", st.Staged, st.Unstaged, st.Untracked)
	if st.Conflicts > 0 {
		changes += fmt.Sprintf(", %d conflicts", st.Conflicts)
	}
	writeColumns(a.stdout, [][]string{
		{"session", oneLine(v.Name)},
		{"repo", oneLine(st.Repo)},
		{"branch", oneLine(branch)},
		{"changes", changes},
	}, 2)
	for _, c := range files {
		xy := string([]byte{c.Index, c.Work})
		if c.Kind == gitx.ChangeUntracked {
			xy = "??"
		}
		xy = strings.ReplaceAll(xy, ".", " ")
		path := gitview.Clean(c.Path)
		if c.Kind == gitx.ChangeRenamed {
			path = gitview.Clean(c.Orig) + " -> " + path
		}
		fmt.Fprintf(a.stdout, "%s %s\n", xy, path)
	}
	if more {
		fmt.Fprintf(a.stdout, "… (only the first %d files)\n", gitx.MaxFiles)
	}
	return nil
}

func (a *app) gitDiff(v rpc.SessionView) error {
	ctx, cancel := context.WithTimeout(context.Background(), gitReadTimeout)
	defer cancel()
	for _, sec := range []struct {
		title  string
		staged bool
	}{{"staged", true}, {"unstaged", false}} {
		d, err := gitx.Diff(ctx, v.Cwd, sec.staged)
		if err != nil {
			return err
		}
		if d == "" {
			continue
		}
		fmt.Fprintf(a.stdout, "## %s changes\n", sec.title)
		a.printClean(d)
	}
	return nil
}

func (a *app) gitLog(v rpc.SessionView, n int) error {
	ctx, cancel := context.WithTimeout(context.Background(), gitReadTimeout)
	defer cancel()
	out, err := gitx.Log(ctx, v.Cwd, n)
	if err != nil {
		return err
	}
	a.printClean(out)
	return nil
}

// printClean prints untrusted multi-line text with control characters
// made visible, so it cannot drive the terminal.
func (a *app) printClean(text string) {
	for _, l := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		fmt.Fprintln(a.stdout, gitview.Clean(l))
	}
}

func (a *app) gitCommit(p paths.Paths, v rpc.SessionView, msg string, all, yes bool) error {
	if strings.TrimSpace(msg) == "" {
		return usagef("git commit: want -m <message> (or run it on a terminal for the editor)")
	}
	ctx, cancel := context.WithTimeout(context.Background(), gitReadTimeout)
	st, err := gitx.GetStatus(ctx, v.Cwd)
	var digest string
	var untracked []string
	if err == nil {
		digest, untracked, err = gitview.CommitState(ctx, v.Cwd, all)
	}
	cancel()
	if err != nil {
		return err
	}
	what := fmt.Sprintf("%d staged changes", st.Staged)
	switch {
	case st.Conflicts > 0:
		return fmt.Errorf("git commit: resolve the %d conflicts first", st.Conflicts)
	case all && st.Staged+st.Unstaged == 0, !all && st.Staged == 0 && st.Unstaged == 0:
		return errors.New("git commit: nothing to commit (untracked files are never added)")
	case !all && st.Staged == 0:
		return errors.New("git commit: nothing is staged (use --all to commit the tracked changes)")
	case all:
		what = fmt.Sprintf("all tracked changes (%d staged, %d unstaged)", st.Staged, st.Unstaged)
	}
	if !yes {
		if !a.interactive {
			return usagef("git commit: refusing without --yes (stdin is not a terminal)")
		}
		fmt.Fprintf(a.stdout, "Commit %s on %s in %s with this message?\n", what, oneLine(st.Branch), oneLine(st.Repo))
		for _, l := range strings.Split(strings.TrimSpace(msg), "\n") {
			fmt.Fprintln(a.stdout, "  │ "+gitview.Clean(l))
		}
		if len(untracked) > 0 {
			fmt.Fprintf(a.stdout, "%d untracked file(s) are NOT included (git add them first)\n", len(untracked))
		}
		fmt.Fprint(a.stdout, "[y/N] ")
		if ans := strings.ToLower(strings.TrimSpace(a.readLine())); ans != "y" && ans != "yes" {
			return exitError(1)
		}
	}
	ctx, cancel = context.WithTimeout(context.Background(), gitx.LongTimeout+gitReadTimeout)
	defer cancel()
	if !yes {
		// The session's claude may have changed the work tree while the
		// question was open: commit only what was confirmed.
		now, _, err := gitview.CommitState(ctx, v.Cwd, all)
		if err != nil {
			return err
		}
		if now != digest {
			return errors.New("git commit: the changes moved since you confirmed; nothing was committed, review them again")
		}
	}
	if err := gitx.Commit(ctx, v.Cwd, msg, all); err != nil {
		return err
	}
	gitRefresh(p, v.Cwd, st.Repo)
	subject, _, _ := strings.Cut(strings.TrimSpace(msg), "\n")
	if st2, err := gitx.GetStatus(ctx, v.Cwd); err == nil {
		fmt.Fprintf(a.stdout, "committed %s %s\n", shortHash(st2.Head), oneLine(subject))
	} else {
		fmt.Fprintf(a.stdout, "committed %s\n", oneLine(subject))
	}
	return nil
}

// gitRemoteFor is the [git] remote(s) lookup for a work tree top: a
// [git] remotes entry for the repository also covers its worktrees
// outside it (v0.10 [worktree] root), found through the main worktree.
func gitRemoteFor(g config.GitConfig) func(root string) string {
	return func(root string) string {
		ctx, cancel := context.WithTimeout(context.Background(), gitReadTimeout)
		defer cancel()
		main, err := gitx.MainWorktree(ctx, root)
		if err != nil {
			main = ""
		}
		return g.RemoteForAny(root, main)
	}
}

// gitPush pushes the session's branch to the remote gitx.ResolvePush picks
// (--remote, the branch's own configuration, [git] remote, the only
// remote, origin).
func (a *app) gitPush(p paths.Paths, cfg config.Config, v rpc.SessionView, remote string) error {
	ctx, cancel := context.WithTimeout(context.Background(), gitx.LongTimeout+gitReadTimeout)
	defer cancel()
	root, err := gitx.Root(ctx, v.Cwd)
	if err != nil {
		return err
	}
	t, err := gitx.ResolvePush(ctx, v.Cwd, remote, gitRemoteFor(cfg.Git)(root))
	if err != nil {
		return err
	}
	if err := gitx.PushBranch(ctx, v.Cwd, t); err != nil {
		return err
	}
	gitRefresh(p, v.Cwd, root)
	fmt.Fprintf(a.stdout, "pushed %s to %s\n", oneLine(t.Branch), oneLine(t.Remote))
	return nil
}

// gitRefresh asks the daemon to re-check the badges of cwd and the
// sessions inside repo (best effort: a daemon that is gone or older than
// v0.6 just keeps its schedule).
func gitRefresh(p paths.Paths, cwd, repo string) {
	_ = callAtTimeout(p, rpc.MethodGitRefresh, rpc.GitRefreshParams{Cwd: cwd, Repo: repo}, nil, 2*time.Second)
}

func shortHash(h string) string {
	if len(h) > 7 {
		return h[:7]
	}
	return h
}
