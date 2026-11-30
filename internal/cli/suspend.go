package cli

import (
	"flag"
	"fmt"

	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// cmdSuspend is `adhoc suspend <id|name>... | --idle` (v0.10): it stops
// the claude process of idle sessions to free memory (session.suspend);
// showing a suspended session resumes it (claude --resume, no prompt).
// --idle suspends every session that can be suspended now. It prints one
// line per session and exits 1 when any was refused (busy, on screen, not
// running, unknown), with the reason on stderr.
func (a *app) cmdSuspend(args []string) error {
	fs := flag.NewFlagSet("suspend", flag.ContinueOnError)
	idle := fs.Bool("idle", false, "suspend every idle session that is not on screen")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	switch {
	case *idle && len(pos) > 0:
		return usagef("suspend: give session names or --idle, not both")
	case !*idle && len(pos) == 0:
		return usagef("suspend: want <id|name>... or --idle")
	}
	var res rpc.SuspendResult
	if err := a.call(rpc.MethodSessionSuspend, rpc.SuspendParams{IDs: pos, Idle: *idle}, &res); err != nil {
		return err
	}
	for _, name := range res.Suspended {
		fmt.Fprintf(a.stdout, "suspended %s\n", cleanErrorText(name))
	}
	for _, name := range res.Already {
		fmt.Fprintf(a.stdout, "already suspended %s\n", cleanErrorText(name))
	}
	if *idle && len(res.Suspended) == 0 && len(res.Refused) == 0 {
		fmt.Fprintln(a.stdout, "no idle session to suspend (idle or done, off screen, no subagents)")
	}
	for _, r := range res.Refused {
		fmt.Fprintf(a.stderr, "adhoc: %s\n", cleanErrorText(r.Reason))
	}
	if len(res.Refused) > 0 {
		return exitError(1)
	}
	return nil
}
