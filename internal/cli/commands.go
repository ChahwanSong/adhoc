package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/daemon"
	"github.com/ChahwanSong/adhoc/internal/gitx"
	"github.com/ChahwanSong/adhoc/internal/paths"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/ui/form"
	"github.com/ChahwanSong/adhoc/internal/ui/placeholder"
	"github.com/ChahwanSong/adhoc/internal/ui/sidebar"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

func noArgs(cmd string, args []string) error {
	if len(args) != 0 {
		return usagef("%s takes no arguments", cmd)
	}
	return nil
}

// cmdDaemon runs the state owner until SIGTERM/SIGHUP/SIGINT or
// daemon.shutdown.
func (a *app) cmdDaemon(args []string) error {
	if err := noArgs("daemon", args); err != nil {
		return err
	}
	p, err := a.paths()
	if err != nil {
		return err
	}
	cfg := a.loadConfig(p)
	if err := p.Ensure(); err != nil {
		return err
	}
	exe, err := selfPath()
	if err != nil {
		return err
	}
	d, err := daemon.New(p, cfg, a.version, exe)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGHUP, syscall.SIGINT)
	defer stop()
	return d.Run(ctx)
}

// cmdSidebar runs the sidebar UI. A failed first dial is not an error: the
// model keeps redialling and shows "daemon reconnecting…".
func (a *app) cmdSidebar(args []string) error {
	if err := noArgs("sidebar", args); err != nil {
		return err
	}
	p, err := a.paths()
	if err != nil {
		return err
	}
	cfg := a.loadConfig(p)
	client, err := rpc.Dial(p.CtlSocket, time.Second)
	if err != nil {
		client = nil
	}
	// The daemon's snapshots carry the active theme; until the first one
	// arrives the sidebar uses the stored choice.
	m := sidebar.New(client, theme.ByName(storedTheme(p, cfg)), theme.IconSet(cfg.UI.Icons), cfg.UI.SidebarWidth,
		sidebar.GroupByStatus(cfg.UI.GroupByStatus))
	_, err = tea.NewProgram(m, theme.ProgramColorProfile()).Run()
	return err
}

// cmdPlaceholder implements `adhoc placeholder [--tile]`: the slot's
// placeholder, or (--tile) a grid tile.
func (a *app) cmdPlaceholder(args []string) error {
	run := placeholder.Run
	switch {
	case len(args) == 1 && args[0] == "--tile":
		run = placeholder.RunTile
	case len(args) == 3 && args[0] == "--tile" && args[1] == "--exited":
		// A tile standing in for a session that exited in the grid.
		run = func(sock string) error { return placeholder.RunExitedTile(sock, args[2]) }
	case len(args) != 0:
		return usagef("placeholder: want [--tile [--exited <session id>]]")
	}
	p, err := a.paths()
	if err != nil {
		return run("")
	}
	cfg := a.loadConfig(p)
	placeholder.UseTheme(theme.ByName(storedTheme(p, cfg)))
	placeholder.UseIcons(theme.IconSet(cfg.UI.Icons))
	// The placeholder follows the daemon's snapshots (theme switches).
	return run(p.CtlSocket)
}

// cmdForm runs a popup form inside tmux display-popup.
func (a *app) cmdForm(args []string) error {
	if len(args) == 0 {
		return usagef("form: want new|rename <id>|kill <id>|confirm <title>")
	}
	p, err := a.paths()
	if err != nil {
		return err
	}
	cfg := a.loadConfig(p)
	// The forms draw in the active theme (a runtime switch included).
	useTheme := func() { form.UseTheme(activeTheme(p, cfg)) }
	switch args[0] {
	case "new":
		if len(args) != 1 {
			return usagef("form new takes no arguments")
		}
		useTheme()
		return form.RunNew(p.CtlSocket, newFormDefaults(p, cfg, newFormDir(p)))
	case "rename":
		if len(args) != 2 {
			return usagef("form rename: want <id>")
		}
		var snap rpc.Snapshot
		if err := callAt(p, rpc.MethodStateGet, nil, &snap); err != nil {
			return err
		}
		v, ok := findSession(snap, args[1])
		if !ok {
			return fmt.Errorf("no session %q", args[1])
		}
		useTheme()
		return form.RunRename(p.CtlSocket, v.ID, v.Name)
	case "kill":
		if len(args) != 2 {
			return usagef("form kill: want <id>")
		}
		var snap rpc.Snapshot
		if err := callAt(p, rpc.MethodStateGet, nil, &snap); err != nil {
			return err
		}
		v, ok := findSession(snap, args[1])
		if !ok {
			return fmt.Errorf("no session %q", args[1])
		}
		useTheme()
		return form.RunKill(p.CtlSocket, form.KillTarget{ID: v.ID, Name: v.Name, Worktree: v.Worktree, Branch: v.Branch})
	case "confirm":
		if len(args) != 2 {
			return usagef("form confirm: want <title>")
		}
		useTheme()
		yes, err := form.RunConfirm(args[1])
		if err != nil {
			return err
		}
		if !yes {
			return exitError(1) // the sidebar chains `form confirm … && kill …`
		}
		return nil
	default:
		return usagef("form: unknown form %q", args[0])
	}
}

// newFormDir is the new-session form's initial directory: the shown
// session's, else the popup's working directory (where the tmux server was
// started), else HOME.
func newFormDir(p paths.Paths) string {
	var snap rpc.Snapshot
	if err := callAt(p, rpc.MethodStateGet, nil, &snap); err == nil {
		if v, ok := findSession(snap, snap.Shown); ok && snap.Shown != "" && v.Cwd != "" {
			return v.Cwd
		}
	}
	if cwd, err := os.Getwd(); err == nil {
		return cwd
	}
	return p.Home
}

// newFormDefaults pre-fills the new-session form opened in dir. The form
// asks the daemon for the recent directories and session names itself.
func newFormDefaults(p paths.Paths, cfg config.Config, dir string) form.NewDefaults {
	names := profileNames(cfg)
	sum := make(map[string]string, len(names))
	for _, n := range names {
		sum[n] = profileSummary(cfg.Profiles[n])
	}
	return form.NewDefaults{Cwd: dir, Profiles: names, Summaries: sum, ClaudeJSON: p.ClaudeJSON}
}

// profileSummary describes a profile in one line for the new-session
// form: the Claude settings it overrides (empty ones leave the user's own
// Claude settings in effect), then whether sessions start with
// orchestration on or off, with a non-default subagent cap.
func profileSummary(pr config.Profile) string {
	orch := "orchestration off"
	if pr.Orchestrate {
		orch = "orchestration on"
	}
	switch n := pr.SubagentLimit(); {
	case n < 0:
		orch += " · claude's subagent cap"
	case n != config.DefaultMaxSubagents:
		orch += fmt.Sprintf(" · ≤%d subagents", n)
	}
	return claudeSummary(pr) + " · " + orch
}

// claudeSummary is the Claude-settings part of profileSummary.
func claudeSummary(pr config.Profile) string {
	var parts []string
	if pr.Model != "" {
		parts = append(parts, "model "+pr.Model)
	}
	if pr.PermissionMode != "" {
		parts = append(parts, "permissions "+pr.PermissionMode)
	}
	switch pr.MCP {
	case "", "inherit":
	case "none":
		parts = append(parts, "no MCP")
	default:
		parts = append(parts, "MCP "+filepath.Base(pr.MCP))
	}
	if len(pr.ExtraArgs) > 0 {
		parts = append(parts, strings.Join(pr.ExtraArgs, " "))
	}
	if len(parts) == 0 {
		return "your Claude settings"
	}
	return strings.Join(parts, " · ")
}

// profileNames lists the configured profiles, the default one first.
func profileNames(cfg config.Config) []string {
	def := cfg.Claude.DefaultProfile
	if _, ok := cfg.Profiles[def]; !ok {
		def = "default"
	}
	names := make([]string, 0, len(cfg.Profiles))
	for name := range cfg.Profiles {
		if name != def {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	if _, ok := cfg.Profiles[def]; ok {
		names = append([]string{def}, names...)
	}
	return names
}

// findSession matches an exact id, then an exact name, then a unique id
// prefix (the daemon applies the same rules to IDParams).
func findSession(s rpc.Snapshot, ref string) (rpc.SessionView, bool) {
	for _, v := range s.Sessions {
		if v.ID == ref {
			return v, true
		}
	}
	for _, v := range s.Sessions {
		if v.Name == ref {
			return v, true
		}
	}
	var found rpc.SessionView
	n := 0
	for _, v := range s.Sessions {
		if ref != "" && strings.HasPrefix(v.ID, ref) {
			found, n = v, n+1
		}
	}
	return found, n == 1
}

func (a *app) cmdNav(args []string) error {
	if len(args) == 0 {
		return usagef("nav: want next|prev|jump <n>|attention")
	}
	switch args[0] {
	case "next", "prev", "attention":
		if len(args) != 1 {
			return usagef("nav %s takes no arguments", args[0])
		}
		method := map[string]string{
			"next":      rpc.MethodSessionNext,
			"prev":      rpc.MethodSessionPrev,
			"attention": rpc.MethodSessionAttention,
		}[args[0]]
		return a.call(method, nil, nil)
	case "jump":
		if len(args) != 2 {
			return usagef("nav jump: want <n>")
		}
		n, err := strconv.Atoi(args[1])
		if err != nil || n < 1 {
			return usagef("nav jump: %q is not a positive number", args[1])
		}
		return a.call(rpc.MethodSessionJump, rpc.JumpParams{Index: n}, nil)
	default:
		return usagef("nav: unknown direction %q", args[0])
	}
}

// cmdGrid implements `adhoc grid toggle [<id|name>...]` (the M-w binding):
// show the grid view of the given sessions (at most 4; none = the
// daemon's choice), or leave it.
func (a *app) cmdGrid(args []string) error {
	if len(args) == 0 || args[0] != "toggle" {
		return usagef("grid: want toggle [<id|name>...]")
	}
	ids := args[1:]
	if len(ids) > rpc.MaxGrid {
		return usagef("grid toggle: at most %d sessions", rpc.MaxGrid)
	}
	return a.call(rpc.MethodGridToggle, rpc.GridParams{IDs: ids}, nil)
}

func (a *app) cmdNew(args []string) error {
	fs := flag.NewFlagSet("new", flag.ContinueOnError)
	name := fs.String("name", "", "session name")
	cwd := fs.String("cwd", "", "working directory (default: current directory)")
	profile := fs.String("profile", "", "profile name")
	trust := fs.Bool("trust", false, "trust the directory")
	worktree := fs.Bool("worktree", false, "start the session in a new isolated git worktree of the directory's repository")
	base := fs.String("base", "", "with --worktree: the commit or branch the worktree starts from (default HEAD)")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return usagef("new: unexpected argument %q", pos[0])
	}
	if *base != "" && !*worktree {
		return usagef("new: --base needs --worktree")
	}
	dir := *cwd
	if dir == "" {
		if dir, err = os.Getwd(); err != nil {
			return err
		}
	}
	if dir, err = filepath.Abs(dir); err != nil {
		return err
	}
	if *name == "" {
		*name = filepath.Base(dir)
	}
	p, err := a.paths()
	if err != nil {
		return err
	}
	timeout := callTimeout
	if *worktree {
		timeout = rpc.NewWorktreeTimeout
	}
	var res rpc.NewResult
	params := rpc.NewParams{Name: *name, Cwd: dir, Profile: *profile, Trust: *trust, Worktree: *worktree, Base: *base}
	if err := callAtTimeout(p, rpc.MethodSessionNew, params, &res, timeout); err != nil {
		return err
	}
	fmt.Fprintln(a.stdout, res.ID)
	if res.Worktree != "" {
		fmt.Fprintf(a.stderr, "worktree %s (branch %s)\n", oneLine(res.Worktree), oneLine(res.Branch))
	}
	return nil
}

func (a *app) cmdIDMethod(cmd, method string, args []string) error {
	if len(args) != 1 {
		return usagef("%s: want <id|name>", cmd)
	}
	return a.call(method, rpc.IDParams{ID: args[0]}, nil)
}

// Worktree choices of `adhoc kill --worktree`.
const (
	wtKeep   = "keep"   // leave the worktree (default)
	wtRemove = "remove" // remove it only if nothing would be lost
	wtForce  = "force"  // remove it whatever it holds (typed confirmation)
)

// deleteWord is what the user types to confirm deleting a worktree.
const deleteWord = "delete"

// cmdKill is `kill <id|name> [--yes] [--worktree keep|remove|force]
// [--confirm delete]`. A worktree session's worktree is kept unless
// --worktree says otherwise; it is removed only after claude stopped.
// remove refuses when anything would be lost (and, on a terminal, offers
// the forced removal after typing "delete"); force asks for "delete" on a
// terminal and needs --confirm delete elsewhere. The branch is always
// kept.
func (a *app) cmdKill(args []string) error {
	fs := flag.NewFlagSet("kill", flag.ContinueOnError)
	yes := fs.Bool("yes", false, "do not ask for confirmation")
	fs.BoolVar(yes, "y", false, "do not ask for confirmation")
	wtMode := fs.String("worktree", "", "worktree session: keep (default), remove (only if nothing would be lost) or force")
	confirm := fs.String("confirm", "", `with --worktree force without a terminal: must be "delete"`)
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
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
	if *wtMode == wtForce && !confirmed {
		// Ask with the worktree's path; a session without one only gets
		// the usual question.
		p, err := a.paths()
		if err != nil {
			return err
		}
		var snap rpc.Snapshot
		if err := callAt(p, rpc.MethodStateGet, nil, &snap); err != nil {
			return err
		}
		if v, ok := findSession(snap, pos[0]); ok && v.Worktree != "" {
			fmt.Fprintf(a.stdout, "This stops %s and deletes its worktree %s with everything in it\n(uncommitted, untracked and ignored files; branch %s is kept).\nType %s to confirm: ",
				oneLine(v.Name), oneLine(v.Worktree), oneLine(v.Branch), deleteWord)
			if !a.readWord(deleteWord) {
				return exitError(1)
			}
			confirmed = true
		}
	}
	if !*yes && !confirmed {
		fmt.Fprintf(a.stdout, "Kill session %s? [y/N] ", pos[0])
		if ans := strings.ToLower(strings.TrimSpace(a.readLine())); ans != "y" && ans != "yes" {
			return exitError(1)
		}
	}
	var kr rpc.KillResult
	if err := a.call(rpc.MethodSessionKill, rpc.IDParams{ID: pos[0]}, &kr); err != nil {
		return err
	}
	if kr.Worktree == "" {
		return nil
	}
	switch *wtMode {
	case wtRemove:
		return a.removeWorktree(kr, false, true)
	case wtForce:
		return a.removeWorktree(kr, true, false)
	}
	fmt.Fprintf(a.stdout, "worktree kept: %s (branch %s); remove it with 'git worktree remove %s'\n",
		oneLine(kr.Worktree), oneLine(kr.Branch), shellArg(kr.Worktree))
	return nil
}

// removeWorktree removes a killed session's worktree. A refused safe
// removal prints what would be lost and, when offer is set and stdin is a
// terminal, removes it anyway after the user types "delete".
func (a *app) removeWorktree(kr rpc.KillResult, force, offer bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), gitx.LongTimeout+30*time.Second)
	defer cancel()
	res, err := gitx.RemoveWorktree(ctx, kr.Worktree, force)
	var ue *gitx.UnsafeRemoveError
	if errors.As(err, &ue) && offer && a.interactive {
		a.printClean(ue.Error())
		fmt.Fprintf(a.stdout, "The session is stopped. Type %s to remove the worktree anyway, anything else keeps it: ", deleteWord)
		if !a.readWord(deleteWord) {
			fmt.Fprintf(a.stdout, "worktree kept: %s\n", oneLine(kr.Worktree))
			return exitError(1)
		}
		res, err = gitx.RemoveWorktree(ctx, kr.Worktree, true)
	}
	if err != nil {
		return fmt.Errorf("session stopped, worktree kept: %w", err)
	}
	branch := res.Branch
	if branch == "" {
		branch = kr.Branch
	}
	fmt.Fprintf(a.stdout, "worktree removed: %s (branch %s kept)\n", oneLine(kr.Worktree), oneLine(branch))
	if res.KeptRef != "" {
		fmt.Fprintf(a.stdout, "its detached HEAD is kept as %s\n", oneLine(res.KeptRef))
	}
	return nil
}

// readWord reads one line from stdin and reports whether it is word.
func (a *app) readWord(word string) bool {
	return strings.TrimSpace(a.readLine()) == word
}

// shellArg quotes s for a shell command line shown to the user.
func shellArg(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_./=:@%+,") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(oneLine(s), "'", `'\''`) + "'"
}

func (a *app) cmdResume(args []string) error {
	switch len(args) {
	case 0:
		return a.call(rpc.MethodSessionResume, rpc.IDParams{}, nil)
	case 1:
		return a.call(rpc.MethodSessionResume, rpc.IDParams{ID: args[0]}, nil)
	default:
		return usagef("resume: want at most one <id|name>")
	}
}

// cmdOrchestrate is `adhoc orchestrate [on|off|toggle] [<id|name>]`: it
// sets or toggles a session's orchestrate flag (default: toggle the shown
// session; the M-a binding passes the active grid tile's session). It
// applies from the session's next prompt. A lone argument on, off or
// toggle is the verb; a session of that name is reached with an explicit
// verb (`adhoc orchestrate toggle off`).
func (a *app) cmdOrchestrate(args []string) error {
	p := rpc.OrchestrateParams{}
	if len(args) > 0 {
		switch args[0] {
		case "on", "off":
			on := args[0] == "on"
			p.On = &on
			args = args[1:]
		case "toggle":
			args = args[1:]
		}
	}
	switch len(args) {
	case 0:
	case 1:
		p.ID = args[0]
	default:
		return usagef("orchestrate: want [on|off|toggle] [<id|name>]")
	}
	var res rpc.OrchestrateResult
	if err := a.call(rpc.MethodSessionOrchestrate, p, &res); err != nil {
		return err
	}
	state := "off"
	if res.On {
		state = "on"
	}
	fmt.Fprintf(a.stdout, "orchestration %s (session %s; from the next prompt)\n", state, shortID(res.ID))
	return nil
}

// shortID is the first 8 characters of a session id.
func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

func (a *app) cmdRename(args []string) error {
	if len(args) != 2 {
		return usagef("rename: want <id|name> <new name>")
	}
	return a.call(rpc.MethodSessionRename, rpc.RenameParams{ID: args[0], Name: args[1]}, nil)
}

func (a *app) cmdFocus(args []string) error {
	if len(args) != 1 {
		return usagef("focus: want sidebar|slot|toggle")
	}
	switch args[0] {
	case rpc.FocusSidebar, rpc.FocusSlot, rpc.FocusToggle:
		return a.call(rpc.MethodUIFocus, rpc.FocusParams{Target: args[0]}, nil)
	default:
		return usagef("focus: unknown target %q", args[0])
	}
}

func (a *app) cmdList(args []string) error {
	fs := flag.NewFlagSet("list", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the daemon snapshot as JSON")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return usagef("list: unexpected argument %q", pos[0])
	}
	var snap rpc.Snapshot
	if err := a.call(rpc.MethodStateGet, nil, &snap); err != nil {
		return err
	}
	if *asJSON {
		enc := json.NewEncoder(a.stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(snap)
	}
	writeTable(a, snap)
	return nil
}

func writeTable(a *app, snap rpc.Snapshot) {
	if len(snap.Sessions) == 0 {
		fmt.Fprintln(a.stdout, "no sessions (create one with M-n or 'adhoc new')")
		return
	}
	rows := [][]string{{"", "#", "ID", "NAME", "STATE", "DETAIL", "GIT", "CWD"}}
	for _, v := range snap.Sessions {
		mark := ""
		if v.ID == snap.Shown {
			mark = "*"
		}
		state := v.State
		if v.Unread {
			state += "*"
		}
		rows = append(rows, []string{mark, strconv.Itoa(v.Index), v.Short, v.Name, state, v.Detail, gitBrief(v.Git), v.Cwd})
	}
	writeColumns(a.stdout, rows, 2)
}

// gitBrief is a session's git badge for the list: "main*↑2↓1",
// "(1a2b3c4)" detached, "!" for conflicts, "?" when stale, "-" without one.
func gitBrief(g *rpc.GitView) string {
	if g == nil {
		return "-"
	}
	b := oneLine(g.Branch)
	if g.Detached {
		b = "(" + b + ")"
	}
	switch {
	case g.Conflicts > 0:
		b += "!"
	case g.Dirty:
		b += "*"
	}
	if g.Ahead > 0 {
		b += "↑" + strconv.Itoa(g.Ahead)
	} else if g.Unpublished > 0 {
		b += "↑" + strconv.Itoa(g.Unpublished)
	}
	if g.Behind > 0 {
		b += "↓" + strconv.Itoa(g.Behind)
	}
	if g.Stale {
		b += "?"
	}
	return b
}

// writeColumns prints rows as left-aligned columns separated by at least
// gap spaces. Widths are display cells, so Korean (wide) names line up;
// text/tabwriter counts runes instead.
func writeColumns(w io.Writer, rows [][]string, gap int) {
	var widths []int
	for _, r := range rows {
		for i, c := range r {
			if i >= len(widths) {
				widths = append(widths, 0)
			}
			widths[i] = max(widths[i], lipgloss.Width(c))
		}
	}
	for _, r := range rows {
		var b strings.Builder
		for i, c := range r {
			b.WriteString(c)
			if i < len(r)-1 {
				b.WriteString(strings.Repeat(" ", widths[i]-lipgloss.Width(c)+gap))
			}
		}
		fmt.Fprintln(w, strings.TrimRight(b.String(), " "))
	}
}
