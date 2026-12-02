package cli

// Worktree sessions on the command line (spec §6.11, plan v0.6 Task 4):
// `adhoc kill --worktree keep|remove|force` and `adhoc worktree remove`,
// which removes a kept worktree later with the same safety checks.

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ChahwanSong/adhoc/internal/gitx"
	"github.com/ChahwanSong/adhoc/internal/paths"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/ui/gitview"
)

// Worktree choices of `adhoc kill --worktree`.
const (
	wtKeep   = "keep"   // leave the worktree (default)
	wtRemove = "remove" // remove it only if nothing would be lost
	wtForce  = "force"  // remove it whatever it holds (typed confirmation)
)

// deleteWord is what the user types to confirm deleting a worktree.
const deleteWord = "delete"

// removeTimeout bounds one worktree removal: waiting for processes to
// leave, the safety checks and git worktree remove.
var removeTimeout = gitx.LongTimeout + gitx.IdleWait + 30*time.Second

// removeCommand is the command that removes the worktree at path later.
func removeCommand(path string, force bool) string {
	if force {
		return "adhoc worktree remove --force " + shellArg(path)
	}
	return "adhoc worktree remove " + shellArg(path)
}

// cmdKill is `kill <id|name> [--yes] [--worktree keep|remove|force]
// [--confirm delete]`. A worktree session's worktree is kept unless
// --worktree says otherwise, and always while other sessions work inside
// it. remove refuses when anything would be lost (and, on a terminal,
// offers the forced removal after typing "delete"); force asks for
// "delete" on a terminal and needs --confirm delete elsewhere. Either
// waits for claude and what it started to leave the worktree first. The
// branch is always kept.
func (a *app) cmdKill(args []string) error {
	fs := flag.NewFlagSet("kill", flag.ContinueOnError)
	yes := fs.Bool("yes", false, "do not ask for confirmation")
	fs.BoolVar(yes, "y", false, "do not ask for confirmation")
	wtMode := fs.String("worktree", "", "worktree session: keep (default), remove (only if nothing would be lost) or force")
	confirm := fs.String("confirm", "", `with --worktree force without a terminal: must be "delete"`)
	exited := fs.Bool("exited", false, "remove every ended session (claude not running, not suspended); worktrees are kept")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if *exited {
		switch {
		case len(pos) > 0:
			return usagef("kill --exited: takes no session names")
		case *wtMode != "" || *confirm != "":
			return usagef("kill --exited: worktrees are always kept; remove them later with adhoc worktree remove <path>")
		}
		return a.killExited(*yes)
	}
	if len(pos) != 1 {
		return usagef("kill: want <id|name>")
	}
	switch *wtMode {
	case "", wtKeep, wtRemove, wtForce:
	default:
		return usagef("kill: --worktree wants keep, remove or force")
	}
	confirmed := *wtMode == wtForce && *confirm == deleteWord
	switch {
	case *confirm != "" && *confirm != deleteWord:
		return usagef(`kill: --confirm wants "delete"`)
	case *wtMode == wtForce && !confirmed && !a.interactive:
		return usagef("kill: --worktree force deletes everything in the worktree; add --confirm delete (stdin is not a terminal)")
	case !*yes && !confirmed && !a.interactive:
		return usagef("kill: refusing without --yes (stdin is not a terminal)")
	}
	p, err := a.paths()
	if err != nil {
		return err
	}
	if *wtMode == wtRemove || *wtMode == wtForce {
		// Look before killing: a worktree other sessions work in stays.
		// The daemon checks again (KillResult.Others) with its own lookup.
		var snap rpc.Snapshot
		if err := callAt(p, rpc.MethodStateGet, nil, &snap); err != nil {
			return err
		}
		if v, ok := findSession(snap, strings.TrimSpace(pos[0])); ok && v.Worktree != "" {
			if others := sessionsIn(snap, v.Worktree, v.ID); len(others) > 0 {
				return fmt.Errorf("not killed: worktree %s is also used by %s; kill those first, or kill with --worktree keep",
					oneLine(v.Worktree), names(others))
			}
			if *wtMode == wtForce && !confirmed {
				a.forcePrompt(v.Name, v.Worktree, v.Branch)
				if !a.readWord(deleteWord) {
					return exitError(1)
				}
				confirmed = true
			}
		}
	}
	if !*yes && !confirmed {
		fmt.Fprintf(a.stdout, "Stops claude and removes it from the list; the conversation is kept (adhoc restore %s).\n", shellArg(pos[0]))
		fmt.Fprintf(a.stdout, "Kill session %s? [y/N] ", oneLine(pos[0]))
		if ans := strings.ToLower(strings.TrimSpace(a.readLine())); ans != "y" && ans != "yes" {
			return exitError(1)
		}
	}
	var kr rpc.KillResult
	if err := a.call(rpc.MethodSessionKill, rpc.IDParams{ID: pos[0]}, &kr); err != nil {
		return err
	}
	removing := kr.Worktree != "" && (*wtMode == wtRemove || *wtMode == wtForce)
	switch {
	case kr.NoRestore != "":
		fmt.Fprintln(a.stdout, killedLine(pos[0], kr.NoRestore))
	case removing:
		// The restore hint waits for the outcome of the removal.
		fmt.Fprintf(a.stdout, "killed %s\n", oneLine(pos[0]))
	default:
		fmt.Fprintln(a.stdout, killedLine(pos[0], ""))
	}
	if kr.Worktree == "" {
		return nil
	}
	if !removing {
		fmt.Fprintf(a.stdout, "worktree kept: %s (branch %s)\nremove it later with: %s\n",
			oneLine(kr.Worktree), oneLine(kr.Branch), removeCommand(kr.Worktree, false))
		return nil
	}
	if len(kr.Others) > 0 {
		fmt.Fprintf(a.stderr, "session stopped; worktree %s kept: still used by %s\nkill those first, then: %s\n",
			oneLine(kr.Worktree), names(kr.Others), removeCommand(kr.Worktree, false))
		return exitError(1)
	}
	force := *wtMode == wtForce
	if force && !confirmed {
		// The session was not recognized above (the daemon resolves
		// references its own way): ask now, with the worktree's path.
		a.forcePrompt(pos[0], kr.Worktree, kr.Branch)
		if !a.readWord(deleteWord) {
			fmt.Fprintf(a.stdout, "session stopped; worktree kept: %s\nremove it later with: %s\n",
				oneLine(kr.Worktree), removeCommand(kr.Worktree, false))
			return exitError(1)
		}
	}
	repo := worktreeMainRepo(kr.Worktree)
	err = a.removeWorktree(kr.Worktree, kr.Branch, force, !force, "session stopped; ")
	if kr.NoRestore == "" {
		if _, serr := os.Lstat(kr.Worktree); serr == nil {
			fmt.Fprintf(a.stdout, "restore it with: adhoc restore %s\n", shellArg(pos[0]))
		} else {
			fmt.Fprintf(a.stdout, "the conversation is kept; restoring it needs the worktree back: %s, then: adhoc restore %s\n",
				worktreeAddCommand(repo, kr.Worktree, kr.Branch), shellArg(pos[0]))
		}
	}
	return err
}

// killedLine is what `adhoc kill` prints after killing ref; why is the
// daemon's rpc.KillResult.NoRestore.
func killedLine(ref, why string) string {
	switch why {
	case rpc.NoRestoreBG:
		return fmt.Sprintf("killed %s; its Claude background session goes on: reattach it from the palette (Claude background sessions)", oneLine(ref))
	case rpc.NoRestoreFresh:
		return fmt.Sprintf("killed %s (no conversation yet; nothing to restore)", oneLine(ref))
	}
	return fmt.Sprintf("killed %s; restore it with: adhoc restore %s", oneLine(ref), shellArg(ref))
}

// worktreeMainRepo is the main work tree of the repository of the linked
// worktree wt, "" when git cannot tell (in time).
func worktreeMainRepo(wt string) string {
	ctx, cancel := context.WithTimeout(context.Background(), mainCheckoutTimeout)
	defer cancel()
	repo, err := gitx.MainWorktree(ctx, wt)
	if err != nil || sameDir(repo, wt) {
		return ""
	}
	return repo
}

// worktreeAddCommand recreates the worktree path of branch (in repo when
// known).
func worktreeAddCommand(repo, path, branch string) string {
	if repo == "" {
		return "git worktree add " + shellArg(path) + " " + shellArg(branch) + " (inside its repository)"
	}
	return "git -C " + shellArg(repo) + " worktree add " + shellArg(path) + " " + shellArg(branch)
}

// forcePrompt asks for the typed confirmation of a forced removal.
func (a *app) forcePrompt(name, path, branch string) {
	fmt.Fprintf(a.stdout, "This stops %s and deletes its worktree %s with everything in it\n(uncommitted, untracked and ignored files; branch %s is kept).\nType %s to confirm: ",
		oneLine(name), oneLine(path), oneLine(branch), deleteWord)
}

// sessionsIn returns the sessions of snap other than skip whose cwd is
// path or inside it, or whose worktree it is.
func sessionsIn(snap rpc.Snapshot, path, skip string) []string {
	var found []string
	for _, v := range snap.Sessions {
		if v.ID == skip {
			continue
		}
		if v.Worktree == path || within(v.Cwd, path) {
			found = append(found, v.Name)
		}
	}
	return found
}

// within reports whether p is dir or lies inside it (lexically).
func within(p, dir string) bool {
	if p == "" || dir == "" {
		return false
	}
	rel, err := filepath.Rel(filepath.Clean(dir), filepath.Clean(p))
	return err == nil && filepath.IsLocal(rel)
}

// names lists session names for a message: "session a" or "sessions a, b".
func names(list []string) string {
	clean := make([]string, len(list))
	for i, n := range list {
		clean[i] = oneLine(n)
	}
	if len(clean) == 1 {
		return "session " + clean[0]
	}
	return "sessions " + strings.Join(clean, ", ")
}

// removeWorktree removes the worktree at path and reports the outcome
// (prefix starts each failure, e.g. "session stopped; "). A refused safe
// removal prints what would be lost and, when offer is set and stdin is a
// terminal, removes it anyway after the user types "delete"; elsewhere it
// names the command that does.
func (a *app) removeWorktree(path, branch string, force, offer bool, prefix string) error {
	ctx, cancel := context.WithTimeout(context.Background(), removeTimeout)
	defer cancel()
	res, err := gitx.RemoveWorktree(ctx, path, force)
	var ue *gitx.UnsafeRemoveError
	var be *gitx.BusyError
	switch {
	case errors.As(err, &ue):
		if ue.Branch != "" {
			branch = ue.Branch
		}
		w := a.stderr
		if offer && a.interactive {
			w = a.stdout
		}
		// "refused because of", not "would lose": the list also names
		// commits that the kept branch keeps (field demo git I5).
		fmt.Fprintf(w, "%sworktree kept: removing %s is refused because of:\n", prefix, oneLine(path))
		for _, l := range ue.Lines() {
			fmt.Fprintln(w, gitview.Clean(l))
		}
		if branch != "" {
			fmt.Fprintf(w, "(branch %s is kept either way)\n", oneLine(branch))
		}
		if !offer || !a.interactive {
			fmt.Fprintf(w, "to delete it anyway: %s\n", removeCommand(path, true))
			return exitError(1)
		}
		fmt.Fprintf(a.stdout, "Type %s to delete the worktree anyway, anything else keeps it: ", deleteWord)
		if !a.readWord(deleteWord) {
			fmt.Fprintf(a.stdout, "worktree kept: %s\nremove it later with: %s\n", oneLine(path), removeCommand(path, false))
			return exitError(1)
		}
		force = true // confirmed: a retry after a busy refusal needs --force too
		res, err = gitx.RemoveWorktree(ctx, path, true)
		if err != nil && !errors.As(err, &be) {
			return fmt.Errorf("%sworktree kept: %w", prefix, err)
		}
	case errors.As(err, &be):
	case err != nil:
		if _, serr := os.Lstat(path); errors.Is(serr, fs.ErrNotExist) {
			// Nothing is "kept" (field demo git I8).
			return fmt.Errorf("%sno worktree at %s, nothing removed: %w", prefix, oneLine(path), err)
		}
		return fmt.Errorf("%sworktree kept: %w", prefix, err)
	}
	if be != nil {
		// The command to run once they stop keeps --force when this one
		// had it: without it the untracked files refuse it (field demo
		// git I2).
		fmt.Fprintf(a.stderr, "%sworktree %s kept: still in use by %s\nstop them, then: %s\n",
			prefix, oneLine(path), oneLine(strings.Join(be.Procs, ", ")), removeCommand(path, force))
		return exitError(1)
	}
	if res.Branch != "" {
		branch = res.Branch
	}
	kept := ""
	if branch != "" {
		kept = fmt.Sprintf(" (branch %s kept)", oneLine(branch))
	}
	switch {
	case res.Gone && res.Unregistered && prefix == "":
		// `adhoc worktree remove` of a path no repository lists (never a
		// worktree, or removed before): nothing was cleaned up either
		// (field demo git N1).
		return fmt.Errorf("no worktree at %s, nothing removed: no repository lists it", oneLine(path))
	case res.Gone && res.Unregistered:
		// A killed session's worktree that is gone for good is no failure.
		fmt.Fprintf(a.stdout, "worktree already gone: %s%s\n", oneLine(path), kept)
		return nil
	case res.Gone:
		fmt.Fprintf(a.stdout, "worktree already gone: %s; its registration is cleaned up%s\n", oneLine(path), kept)
		return nil
	}
	fmt.Fprintf(a.stdout, "worktree removed: %s%s\n", oneLine(path), kept)
	for _, r := range res.KeptRefs {
		fmt.Fprintf(a.stdout, "commits only it had are kept as %s\n", oneLine(r))
	}
	return nil
}

// cmdWorktree is `adhoc worktree remove [--force [--confirm delete]]
// <path>`: it removes an adhoc worktree (one kept when its session was
// killed) with the checks of `adhoc kill --worktree remove|force`. A
// worktree some session still works in is kept.
func (a *app) cmdWorktree(args []string) error {
	if len(args) == 0 || args[0] != "remove" {
		return usagef("worktree: want remove [--force [--confirm delete]] <path>")
	}
	fs := flag.NewFlagSet("worktree remove", flag.ContinueOnError)
	force := fs.Bool("force", false, `delete it whatever it holds (asks for "delete")`)
	confirm := fs.String("confirm", "", `with --force without a terminal: must be "delete"`)
	pos, err := parseFlags(fs, args[1:])
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usagef("worktree remove: want <path>")
	}
	confirmed := *confirm == deleteWord
	switch {
	case *confirm != "" && !confirmed:
		return usagef(`worktree remove: --confirm wants "delete"`)
	case *confirm != "" && !*force:
		return usagef("worktree remove: --confirm needs --force")
	case *force && !confirmed && !a.interactive:
		return usagef("worktree remove: --force deletes everything in the worktree; add --confirm delete (stdin is not a terminal)")
	}
	path, err := filepath.Abs(pos[0])
	if err != nil {
		return err
	}
	if p, err := a.paths(); err == nil {
		if others := a.sessionsUsing(p, path); len(others) > 0 {
			return fmt.Errorf("worktree %s kept: used by %s; kill those first", oneLine(path), names(others))
		}
	}
	if *force && !confirmed {
		fmt.Fprintf(a.stdout, "This deletes the worktree %s with everything in it\n(uncommitted, untracked and ignored files; its branch is kept).\nType %s to confirm: ",
			oneLine(path), deleteWord)
		if !a.readWord(deleteWord) {
			return exitError(1)
		}
	}
	return a.removeWorktree(path, "", *force, !*force, "")
}

// sessionsUsing asks the daemon (when it runs) which sessions work inside
// path.
func (a *app) sessionsUsing(p paths.Paths, path string) []string {
	var snap rpc.Snapshot
	if err := callAt(p, rpc.MethodStateGet, nil, &snap); err != nil {
		return nil // no daemon, no sessions; running processes are still checked
	}
	found := sessionsIn(snap, path, "")
	if real, err := filepath.EvalSymlinks(path); err == nil && real != path && len(found) == 0 {
		found = sessionsIn(snap, real, "")
	}
	return found
}
