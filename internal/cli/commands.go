package cli

import (
	"bufio"
	"context"
	"encoding/json"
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
		return usagef("form: want new|rename <id>|confirm <title>")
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
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return usagef("new: unexpected argument %q", pos[0])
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
	var res rpc.NewResult
	if err := a.call(rpc.MethodSessionNew, rpc.NewParams{Name: *name, Cwd: dir, Profile: *profile, Trust: *trust}, &res); err != nil {
		return err
	}
	fmt.Fprintln(a.stdout, res.ID)
	return nil
}

func (a *app) cmdIDMethod(cmd, method string, args []string) error {
	if len(args) != 1 {
		return usagef("%s: want <id|name>", cmd)
	}
	return a.call(method, rpc.IDParams{ID: args[0]}, nil)
}

func (a *app) cmdKill(args []string) error {
	fs := flag.NewFlagSet("kill", flag.ContinueOnError)
	yes := fs.Bool("yes", false, "do not ask for confirmation")
	fs.BoolVar(yes, "y", false, "do not ask for confirmation")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usagef("kill: want <id|name>")
	}
	if !*yes {
		if !a.interactive {
			return usagef("kill: refusing without --yes (stdin is not a terminal)")
		}
		fmt.Fprintf(a.stdout, "Kill session %s? [y/N] ", pos[0])
		line, _ := bufio.NewReader(a.stdin).ReadString('\n')
		if ans := strings.ToLower(strings.TrimSpace(line)); ans != "y" && ans != "yes" {
			return exitError(1)
		}
	}
	return a.call(rpc.MethodSessionKill, rpc.IDParams{ID: pos[0]}, nil)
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
	rows := [][]string{{"", "#", "ID", "NAME", "STATE", "DETAIL", "CWD"}}
	for _, v := range snap.Sessions {
		mark := ""
		if v.ID == snap.Shown {
			mark = "*"
		}
		state := v.State
		if v.Unread {
			state += "*"
		}
		rows = append(rows, []string{mark, strconv.Itoa(v.Index), v.Short, v.Name, state, v.Detail, v.Cwd})
	}
	writeColumns(a.stdout, rows, 2)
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
