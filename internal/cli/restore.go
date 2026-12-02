package cli

// Removing ended sessions and restoring killed ones on the command line
// (v0.10.5): `adhoc kill --exited [--yes]` and `adhoc restore [<id|name>]
// [--json]`.

import (
	"encoding/json"
	"flag"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/status"
	"github.com/ChahwanSong/adhoc/internal/ui/form"
)

// errOldDaemon is the message for a daemon that predates a v0.10.5 method
// (the binary was upgraded while the old daemon kept running).
const errOldDaemon = form.ErrOldDaemon

// newMethodErr maps a daemon's "unknown method" answer for a v0.10.5
// method to errOldDaemon.
func newMethodErr(method string, err error) error { return form.OldDaemonErr(method, err) }

// killExited is `adhoc kill --exited [--yes]`: it lists the ended
// sessions (claude not running, not suspended), asks on a terminal, and
// removes those still ended (session.killEnded). Worktrees are always
// kept.
func (a *app) killExited(yes bool) error {
	if !yes && !a.interactive {
		return usagef("kill --exited: refusing without --yes (stdin is not a terminal)")
	}
	var snap rpc.Snapshot
	if err := a.call(rpc.MethodStateGet, nil, &snap); err != nil {
		return err
	}
	var ended []rpc.SessionView
	for _, v := range snap.Sessions {
		if v.State == string(status.Exited) {
			ended = append(ended, v)
		}
	}
	if len(ended) == 0 {
		fmt.Fprintln(a.stdout, "no ended sessions")
		return nil
	}
	fmt.Fprintln(a.stdout, "ended sessions (claude is not running):")
	home := a.getenv("HOME")
	rows := make([][]string, 0, len(ended))
	ids := make([]string, 0, len(ended))
	for _, v := range ended {
		row := []string{"", oneLine(v.Name), dash(oneLine(v.Detail)), tildePath(v.Cwd, home)}
		if v.Worktree != "" {
			row = append(row, "worktree "+oneLine(v.Worktree))
		}
		rows = append(rows, row)
		ids = append(ids, v.ID)
	}
	writeColumns(a.stdout, rows, 2)
	if !yes {
		fmt.Fprintf(a.stdout, "Remove %s? Worktrees and conversations are kept. [y/N] ", plural(len(ended), "ended session"))
		if ans := strings.ToLower(strings.TrimSpace(a.readLine())); ans != "y" && ans != "yes" {
			return exitError(1)
		}
	}
	var res rpc.KillEndedResult
	if err := a.call(rpc.MethodSessionKillEnded, rpc.KillEndedParams{IDs: ids}, &res); err != nil {
		return newMethodErr(rpc.MethodSessionKillEnded, err)
	}
	restorable := 0
	for _, k := range res.Killed {
		switch k.NoRestore {
		case rpc.NoRestoreBG:
			fmt.Fprintf(a.stdout, "removed %s (its Claude background session goes on: reattach it from the palette)\n", oneLine(k.Name))
		case rpc.NoRestoreFresh:
			fmt.Fprintf(a.stdout, "removed %s (no conversation yet; nothing to restore)\n", oneLine(k.Name))
		default:
			restorable++
			fmt.Fprintf(a.stdout, "removed %s\n", oneLine(k.Name))
		}
	}
	for _, s := range res.Skipped {
		name := s.Name
		if name == "" {
			name = s.ID
		}
		fmt.Fprintf(a.stdout, "skipped %s: %s\n", oneLine(name), oneLine(s.Reason))
	}
	for _, k := range res.Killed {
		if k.Worktree != "" {
			fmt.Fprintf(a.stdout, "worktree kept: %s (branch %s); remove it later with: %s\n",
				oneLine(k.Worktree), oneLine(k.Branch), removeCommand(k.Worktree, false))
		}
	}
	if restorable > 0 {
		fmt.Fprintln(a.stdout, "restore any of them with: adhoc restore <name>")
	}
	if len(res.Killed) == 0 && len(res.Skipped) > 0 {
		return exitError(1)
	}
	return nil
}

// cmdRestore is `adhoc restore [--json]` (the killed sessions, newest
// first) and `adhoc restore <id|name>` (bring one back with its
// conversation: claude --resume, no prompt).
func (a *app) cmdRestore(args []string) error {
	fs := flag.NewFlagSet("restore", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the killed sessions as JSON")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	switch {
	case len(pos) > 1:
		return usagef("restore: want at most one <id|name>")
	case len(pos) == 1 && *asJSON:
		return usagef("restore: --json lists; give no session with it")
	case len(pos) == 1:
		var res rpc.RestoreResult
		if err := a.call(rpc.MethodSessionRestore, rpc.IDParams{ID: pos[0]}, &res); err != nil {
			return newMethodErr(rpc.MethodSessionRestore, err)
		}
		resumed := res.ClaudeSessionID
		if resumed == "" {
			resumed = res.ID
		}
		if res.Renamed {
			taken := "the name was taken"
			if res.OldName != "" {
				taken = oneLine(res.OldName) + " is taken"
			}
			fmt.Fprintf(a.stdout, "restored as %s (%s) (claude --resume %s)\n", oneLine(res.Name), taken, shortID(oneLine(resumed)))
		} else {
			fmt.Fprintf(a.stdout, "restored %s (claude --resume %s)\n", oneLine(res.Name), shortID(oneLine(resumed)))
		}
		return nil
	}
	var res rpc.ArchivedResult
	if err := a.call(rpc.MethodSessionArchived, rpc.ArchivedParams{}, &res); err != nil {
		return newMethodErr(rpc.MethodSessionArchived, err)
	}
	if *asJSON {
		enc := json.NewEncoder(a.stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(res)
	}
	if len(res.Sessions) == 0 {
		fmt.Fprintf(a.stdout, "no killed sessions (adhoc keeps the newest %d)\n", res.Keep)
		return nil
	}
	home := a.getenv("HOME")
	rows := [][]string{{"KILLED", "NAME", "CWD", "WORKTREE", "PROFILE", "MODEL", "ID", "NOTE"}}
	for _, v := range res.Sessions {
		rows = append(rows, []string{
			v.KilledAt.Local().Format("2006-01-02 15:04"), oneLine(v.Name), tildePath(v.Cwd, home),
			dash(tildePath(v.Worktree, home)), dash(oneLine(v.Profile)), dash(oneLine(v.Model)), oneLine(v.Short), dash(oneLine(v.Problem)),
		})
	}
	writeColumns(a.stdout, rows, 2)
	return nil
}

// tildePath shows path on one line with the home directory as ~.
func tildePath(path, home string) string {
	path = oneLine(path)
	if home != "" && path != "" {
		home = filepath.Clean(home)
		if path == home {
			return "~"
		}
		if rest, ok := strings.CutPrefix(path, home+"/"); ok {
			return "~/" + rest
		}
	}
	return path
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
