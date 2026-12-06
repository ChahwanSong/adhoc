package palette

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/charmbracelet/x/ansi"

	"github.com/ChahwanSong/adhoc/internal/guardwin"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/status"
	"github.com/ChahwanSong/adhoc/internal/tmux"
	"github.com/ChahwanSong/adhoc/internal/ui/form"
	"github.com/ChahwanSong/adhoc/internal/ui/fuzzy"
	"github.com/ChahwanSong/adhoc/internal/ui/keyhint"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

// Item kinds; the kind filter (Tab) cycles through them.
const (
	KindSession = "session"
	KindAction  = "action"
	KindDir     = "dir"
	// KindHost is an inventory host (v0.7): Enter opens its SSH window.
	// Host items show under All (no kind filter of their own); State holds
	// the host type ("linux" | "switch") for the icon.
	KindHost = "host"
)

// Item is one palette entry.
type Item struct {
	Kind     string // KindSession | KindAction | KindDir
	Title    string // matched and highlighted
	Subtitle string // dim text after the title; also searched (weighted lower)
	Key      string // key hint drawn right-aligned, e.g. "M-n"
	State    string // session items: status.State string, picks the icon
	// Aliases are other words the item is found by (v0.10.5: "삭제" and
	// "delete" find Kill session); searched, never drawn. See matchItem.
	Aliases []string
	// Run performs the item after the palette closes, on the popup's
	// terminal (forms may take it over). An error reopens the palette with
	// the message in its footer.
	Run func() error
}

// Env is what the palette's items do. Nil functions leave out the items
// that need them, so tests and partial environments stay safe.
type Env struct {
	// Call performs one daemon RPC (result may be nil).
	Call func(method string, params, result any) error
	// NewSession opens the new-session form with its directory set to dir
	// ("" = the form's default).
	NewSession func(dir string) error
	// Rename opens the rename form for session id (current name name).
	Rename func(id, name string) error
	// Confirm asks a yes/no question.
	Confirm func(title string) (bool, error)
	// ConfirmDetails asks a yes/no question with muted details below it;
	// nil falls back to Confirm with the details as further lines.
	ConfirmDetails func(question, details string) (bool, error)
	// Events opens the session's event log view.
	Events func(id, name string) error
	// Exec runs an adhoc subcommand on the popup's terminal; hold keeps
	// its output on screen until a key is pressed.
	Exec func(hold bool, args ...string) error
	// Tmux runs one command on adhoc's tmux server.
	Tmux func(args ...string) error
	// Restore opens the restore picker of killed sessions (v0.10.5).
	Restore func() error
	// Window opens the maintenance-window popup of session id (v0.11) on
	// the palette's terminal; the palette's process is the popup.
	Window func(id string) error

	Themes []string // selectable theme names (theme.Names)
	// Theme is the current theme, marked in its item; the snapshot's
	// theme (a runtime switch) takes precedence.
	Theme string
	Dirs  []string // more recent directories, most recent first
	Home  string   // shortens paths to "~/…"; "" keeps them absolute
	Dot   string   // subtitle separator glyph; "" = "·"
	// Focused is the session of the active grid tile when the palette was
	// opened over the grid view (tmux.FocusedSessionFormat; "" for a free
	// tile). While the grid is up the session actions act on it, not on the
	// session hidden in the slot behind the grid.
	Focused string
}

// windowAliases find the maintenance-window items.
var windowAliases = []string{"maintenance", "maint", "window", "guard", "점검", "정비", "창"}

// windowNow is the clock of the window items (tests replace it).
var windowNow = time.Now

// windowLeft is how long w stays open: "23m left" (ceil) or "40s left".
func windowLeft(w *rpc.WindowView) string {
	left := w.Left(windowNow())
	if left < time.Minute {
		return fmt.Sprintf("%ds left", int((left+time.Second-1)/time.Second))
	}
	return guardwin.LeftText(left) + " left"
}

// DefaultEnv wires the palette to the daemon at sock and the popup forms.
// Exec and Tmux are left for the caller (they need the adhoc CLI and the
// tmux socket).
func DefaultEnv(sock string) Env {
	home, _ := os.UserHomeDir()
	return Env{
		Call: func(method string, params, result any) error { return call(sock, method, params, result) },
		NewSession: func(dir string) error {
			return form.RunNew(sock, form.NewDefaults{Cwd: dir})
		},
		Rename:         func(id, name string) error { return form.RunRename(sock, id, name) },
		Confirm:        form.RunConfirm,
		ConfirmDetails: form.RunConfirmDetails,
		Events:         func(id, name string) error { return form.RunEvents(sock, id, name) },
		Restore:        func() error { return form.RunRestore(sock) },
		Window:         func(id string) error { return form.RunWindow(sock, id) },
		Home:           home,
	}
}

// Items lists the palette entries for snapshot s: every session (sidebar
// order), then the actions, then recent directories. Key hints name the
// keys in effect (s.Keys, from [keys]); an unbound action has none.
//
//   - Sessions: title = name, subtitle = cwd · state; Enter shows it.
//   - Actions: New session, then for the shown session (the active tile's
//     while the grid is up, env.Focused) Resume (when it is not running),
//     Rename, Kill (confirmed), Pin/Unpin, Move up/down, Toggle
//     orchestration, Events, Git: status/diff/commit/push (the git view)
//     and Zoom; v0.10 Suspend session per session that can be suspended
//     and Suspend idle sessions (suspendItems); Grid (while a session runs or the
//     grid is up), Theme: <each>, with an inventory (v0.7) Hosts and
//     Exec on group <each>, then Doctor, Help and Detach.
//   - Flows (v0.8): New flow… (the new-flow form), with flows the Flows
//     tab and per flow Follow, Approve (a waiting task), Cancel and
//     Resume (flowItems).
//   - v0.9 (polishItems): the Reports tab, the report server, Open
//     report <title> for the newest reports, Token usage, Claude
//     background sessions (list, Attach per session), "Update: check for
//     a new release" and "Update: install the latest release" (confirmed).
//   - Hosts (v0.7, KindHost): "SSH to <host>" per inventory host; Enter
//     opens its SSH window.
//   - Directories: distinct session directories, most recently active
//     first, then env.Dirs; Enter opens the new-session form there.
func Items(s rpc.Snapshot, env Env) []Item {
	dot := env.Dot
	if dot == "" {
		dot = "·"
	}
	sep := " " + dot + " "
	rpcCall := func(method string, params any) func() error {
		return func() error { return env.Call(method, params, nil) }
	}

	key := func(action string) string { return keyhint.Global(s.Keys, action) }
	// The session the session actions act on: the shown one, or over the
	// grid the active tile's (none for a free tile).
	targetID := s.Shown
	if len(s.Grid) > 0 {
		targetID = env.Focused
	}
	var items []Item
	var shown *rpc.SessionView
	running := false
	for i := range s.Sessions {
		v := s.Sessions[i]
		if v.ID == targetID && targetID != "" {
			shown = &s.Sessions[i]
		}
		running = running || (!resumable(v) && !v.Dead)
		sub := []string{}
		if c := compactPath(shortPath(v.Cwd, env.Home), maxSubtitlePath); c != "" {
			sub = append(sub, c)
		}
		sub = append(sub, stateLabel(v))
		if v.ID == s.Shown {
			sub = append(sub, "shown")
		}
		it := Item{Kind: KindSession, Title: v.Name, Subtitle: strings.Join(sub, sep), State: sessionState(v)}
		if v.Index >= 1 && v.Index <= 9 {
			it.Key = key("jump" + strconv.Itoa(v.Index))
		}
		if env.Call != nil {
			it.Run = rpcCall(rpc.MethodSessionShow, rpc.IDParams{ID: v.ID})
		}
		items = append(items, it)
	}

	action := func(title, sub, key string, run func() error) {
		items = append(items, Item{Kind: KindAction, Title: title, Subtitle: sub, Key: key, Run: run})
	}
	// aliased adds aliases to the item just added.
	aliased := func(aliases []string) { items[len(items)-1].Aliases = aliases }
	if env.NewSession != nil {
		action("New session", "open the new-session form", key("new"), func() error { return env.NewSession("") })
	}
	if v := shown; v != nil {
		name := cleanLine(v.Name)
		if env.Call != nil && resumable(*v) {
			action("Resume session", name, key("resume"), rpcCall(rpc.MethodSessionResume, rpc.IDParams{ID: v.ID}))
		}
		if env.Rename != nil {
			action("Rename session", name, "", func() error { return env.Rename(v.ID, v.Name) })
		}
		if v.Worktree != "" && env.Exec != nil {
			// A worktree session: the kill form asks what to do with the
			// worktree (keep, remove if safe, delete after typing "delete").
			action("Kill session", name+sep+"and keep or remove its worktree", "", func() error {
				return env.Exec(false, "form", "kill", v.ID)
			})
			aliased(killAliases)
		} else if env.Call != nil && (env.Confirm != nil || env.ConfirmDetails != nil) {
			action("Kill session", name, "", func() error {
				id := v.ID
				if len(id) > 8 {
					id = id[:8]
				}
				question := "Kill " + name + "?"
				details := form.KillDetails(id, shortPath(cleanLine(v.Cwd), env.Home), form.KillRestoreOf(*v))
				var yes bool
				var err error
				if env.ConfirmDetails != nil {
					yes, err = env.ConfirmDetails(question, details)
				} else {
					yes, err = env.Confirm(question + "\n" + details)
				}
				if err != nil || !yes {
					return err
				}
				return env.Call(rpc.MethodSessionKill, rpc.IDParams{ID: v.ID}, nil)
			})
			aliased(killAliases)
		}
		if env.Call != nil {
			if v.Pinned {
				action("Unpin session", name, "", rpcCall(rpc.MethodSessionPin, rpc.PinParams{ID: v.ID, Pinned: false}))
			} else {
				action("Pin session", name, "", rpcCall(rpc.MethodSessionPin, rpc.PinParams{ID: v.ID, Pinned: true}))
			}
			action("Move session up", name, "", rpcCall(rpc.MethodSessionMove, rpc.MoveParams{ID: v.ID, Delta: -1}))
			action("Move session down", name, "", rpcCall(rpc.MethodSessionMove, rpc.MoveParams{ID: v.ID, Delta: 1}))
			on := !v.Orchestrate
			sub := name + sep + "now off: claude splits work across role agents"
			if v.Orchestrate {
				sub = name + sep + "now on: turn it off"
			}
			action("Toggle orchestration", sub, key("orchestrate"),
				rpcCall(rpc.MethodSessionOrchestrate, rpc.OrchestrateParams{ID: v.ID, On: &on}))
		}
		if env.Window != nil && v.Kind != rpc.KindBG {
			// v0.11: the maintenance-window popup (it asks for a code);
			// the palette never opens a window itself.
			title, sub := "Maintenance window…", name+sep+"hosts, duration, code"
			if w := v.Window; w != nil {
				title = "Maintenance window: " + cleanLine(strings.Join(w.Hosts, ",")) + sep + windowLeft(w)
				if w.Subagents {
					title += sep + "subagents too"
				}
				sub = name + sep + "close it, or change it with a new code"
			}
			id := v.ID
			action(title, sub, key("window"), func() error { return env.Window(id) })
			aliased(windowAliases)
			if v.Window != nil && env.Call != nil {
				action("Close maintenance window", name, "", rpcCall(rpc.MethodGuardWindowClose, rpc.GuardWindowCloseParams{SID: v.ID}))
				aliased(windowAliases)
			}
		}
		if env.Events != nil {
			action("Session events", name, "", func() error { return env.Events(v.ID, v.Name) })
		}
		if env.Exec != nil && v.Git != nil {
			// The git view (`adhoc git --popup`) on the palette's terminal,
			// only for a session in a git work tree (its git badge); M-g
			// still explains why elsewhere.
			for _, g := range []struct{ title, verb, sub, key string }{
				{"Git: status", "status", "branch and changed files", key("git")},
				{"Git: diff", "diff", "staged and unstaged changes", ""},
				{"Git: commit", "commit", "write or suggest a message, confirm, commit", ""},
				{"Git: push", "push", "push the branch (asks first, never forced)", ""},
			} {
				action(g.title, name+sep+g.sub, g.key, func() error { return env.Exec(false, "git", "--popup", g.verb, v.ID) })
			}
		}
		if env.Tmux != nil {
			// The zoom key's target: the active tile in the grid, else the
			// slot. tmux 3.4 does not format-expand -t; run-shell -C does.
			sub := "toggle the slot's zoom"
			if len(s.Grid) > 0 {
				sub = "toggle the tile's zoom"
			}
			action("Zoom session", sub, key("zoom"), func() error {
				return env.Tmux("run-shell", "-C", `resize-pane -Z -t "`+tmux.ZoomTargetFormat+`"`)
			})
		}
	}
	if shown == nil && env.Call != nil && len(s.Sessions) > 0 {
		// Nothing to act on (no session shown, or a free grid tile): say
		// where a session is killed instead of hiding the action.
		action("Kill session…", "pick it in the sidebar, then press x", "",
			rpcCall(rpc.MethodUIFocus, rpc.FocusParams{Target: rpc.FocusSidebar}))
		aliased(killAliases)
	}
	if env.Call != nil {
		items = append(items, endedItems(s, env, sep)...)
	}
	if env.Restore != nil {
		action("Restore killed session…", "reopen a killed session with its conversation", "", env.Restore)
		aliased(restoreAliases)
	}
	if env.Call != nil {
		items = append(items, suspendItems(s, env, sep)...)
	}
	if env.Call != nil && (running || len(s.Grid) > 0) {
		sub := "up to 4 sessions side by side"
		if len(s.Grid) > 0 {
			sub = "leave the grid view"
		}
		action("Toggle grid", sub, key("grid"), rpcCall(rpc.MethodGridToggle, rpc.GridParams{}))
	}
	if env.Call != nil {
		current := env.Theme
		if s.Theme != "" {
			current = s.Theme
		}
		for _, name := range env.Themes {
			sub := "switch the colour theme" + sep + theme.ForBackground(name)
			if name == current {
				sub = "current theme"
			}
			action("Theme: "+name, sub, "", rpcCall(rpc.MethodUITheme, rpc.ThemeParams{Name: name}))
		}
	}
	if env.Call != nil && len(s.Hosts) > 0 {
		// v0.7: the Hosts tab and per-group quick exec.
		action("Hosts", "remote nodes: reachability, SSH windows, quick exec", key("hosts"),
			rpcCall(rpc.MethodUIFocus, rpc.FocusParams{Target: rpc.FocusHosts}))
	}
	if env.Exec != nil {
		for _, g := range hostGroups(s) {
			action("Exec on group "+g.name, fmt.Sprintf("run a command on %s with adhoc exec", plural(g.count, "host")), "",
				func() error { return env.Exec(false, "exec-popup", "-g", g.name) })
		}
	}
	if env.Exec != nil {
		// v0.8: the flow engine.
		action("New flow…", "plan, parallel headless workers, integrate, verify (adhoc flow new)", "",
			func() error { return env.Exec(false, "form", "flow-new") })
	}
	if env.Call != nil && len(s.Flows) > 0 {
		action("Flows", "the Flows tab: progress, approvals, logs", "",
			rpcCall(rpc.MethodUIFocus, rpc.FocusParams{Target: rpc.FocusFlows}))
	}
	if env.Exec != nil {
		items = append(items, flowItems(s, sep, env.Exec)...)
	}
	items = append(items, polishItems(s, env, sep, key("reports"), rpcCall)...)
	if env.Exec != nil {
		action("Doctor", "check the environment", "", func() error { return env.Exec(true, "doctor") })
		action("Help", "keys and tips", key("help"), func() error { return env.Exec(false, "help", "--popup") })
	}
	if env.Call != nil {
		// v0.10.5: the sidebar width (< > = in the sidebar), persisted.
		action("Sidebar wider", "2 columns wider (> in the sidebar)", "",
			rpcCall(rpc.MethodUISidebarWidth, rpc.SidebarWidthParams{Delta: 2, Flash: true}))
		aliased(widthAliases)
		action("Sidebar narrower", "2 columns narrower (< in the sidebar)", "",
			rpcCall(rpc.MethodUISidebarWidth, rpc.SidebarWidthParams{Delta: -2, Flash: true}))
		aliased(widthAliases)
		action("Sidebar default width", "back to the configured [ui] sidebar_width, like =", "",
			rpcCall(rpc.MethodUISidebarWidth, rpc.SidebarWidthParams{Reset: true, Flash: true}))
		aliased(widthAliases)
	}
	if env.Tmux != nil {
		action("Detach", "leave adhoc; sessions keep running", key("detach"), func() error { return env.Tmux("detach-client") })
	}
	if env.Exec != nil && (env.Confirm != nil || env.ConfirmDetails != nil) {
		// v0.10.5: quit adhoc, like Ctrl+D in the sidebar.
		action("Quit adhoc (stop all sessions)", "conversations are kept; adhoc resumes them", "",
			func() error {
				n := form.RunningSessions(s)
				var yes bool
				var err error
				if env.ConfirmDetails != nil {
					yes, err = env.ConfirmDetails(form.QuitQuestion(n), form.QuitDetails(n))
				} else {
					yes, err = env.Confirm(form.QuitQuestion(n) + "\n" + form.QuitDetails(n))
				}
				if err != nil || !yes {
					return err
				}
				return env.Exec(false, "quit", "--yes")
			})
		aliased(quitAliases)
	}

	if env.Call != nil {
		for _, h := range s.Hosts {
			sub := []string{"ssh", cleanLine(h.Group)}
			if a := cleanLine(h.Address); a != "" && a != h.Name {
				sub = append(sub, a)
			}
			sub = append(sub, hostReach(h))
			if h.Risk == "critical" {
				sub = append(sub, "critical")
			}
			if h.SSH != "" {
				sub = append(sub, "window "+h.SSH)
			}
			items = append(items, Item{
				Kind:     KindHost,
				Title:    "SSH to " + cleanLine(h.Name),
				Subtitle: strings.Join(sub, sep),
				State:    h.Type,
				Run:      rpcCall(rpc.MethodSSHOpen, rpc.SSHParams{Host: h.Name}),
			})
		}
	}

	if env.NewSession != nil {
		for _, dir := range recentDirs(s, env.Dirs) {
			items = append(items, Item{
				Kind:     KindDir,
				Title:    shortPath(dir, env.Home),
				Subtitle: "new session here",
				Run:      func() error { return env.NewSession(dir) },
			})
		}
	}
	return items
}

// suspendable reports whether v can be suspended as far as the snapshot
// tells (the daemon checks again): idle or done, running, not shown, not
// tiled in the grid, no running subagent, not attached to a Claude
// background session.
func suspendable(s rpc.Snapshot, v rpc.SessionView) bool {
	switch {
	case v.State != string(status.Idle) && v.State != string(status.Done):
		return false
	case v.Dead, v.ID == s.Shown, slices.Contains(s.Grid, v.ID), v.Subagents > 0, v.Kind == "bg":
		return false
	}
	return true
}

// suspendItems (v0.10) are "Suspend session" for every session that can
// be suspended (the shown one never can, so they are not shown-session
// actions) and "Suspend idle sessions" for all of them at once. A refusal
// comes back as the item's error.
func suspendItems(s rpc.Snapshot, env Env, sep string) []Item {
	run := func(p rpc.SuspendParams) func() error {
		return func() error {
			var res rpc.SuspendResult
			if err := env.Call(rpc.MethodSessionSuspend, p, &res); err != nil {
				return err
			}
			if len(res.Refused) > 0 {
				return errors.New(cleanLine(res.Refused[0].Reason))
			}
			return nil
		}
	}
	var items []Item
	for _, v := range s.Sessions {
		if !suspendable(s, v) {
			continue
		}
		items = append(items, Item{Kind: KindAction, Title: "Suspend session",
			Subtitle: cleanLine(v.Name) + sep + "frees its memory; showing it resumes it",
			Run:      run(rpc.SuspendParams{IDs: []string{v.ID}})})
	}
	if n := len(items); n > 0 {
		items = append(items, Item{Kind: KindAction, Title: "Suspend idle sessions",
			Subtitle: fmt.Sprintf("%d eligible", n) + sep + "idle or done, off screen",
			Run:      run(rpc.SuspendParams{Idle: true})})
	}
	return items
}

// recentDirs returns the distinct session directories, most recently
// active first, followed by extra.
func recentDirs(s rpc.Snapshot, extra []string) []string {
	byRecent := make([]rpc.SessionView, len(s.Sessions))
	copy(byRecent, s.Sessions)
	sort.SliceStable(byRecent, func(i, j int) bool { return byRecent[i].Since.After(byRecent[j].Since) })
	seen := map[string]bool{}
	var out []string
	add := func(d string) {
		if d != "" && !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	for _, v := range byRecent {
		add(v.Cwd)
	}
	for _, d := range extra {
		add(d)
	}
	return out
}

// sessionState folds a dead pane into "exited" for the icon.
func sessionState(v rpc.SessionView) string {
	if v.Dead && v.State != string(status.Suspended) {
		return string(status.Exited)
	}
	return v.State
}

// resumable reports whether Resume applies: the claude process is gone.
func resumable(v rpc.SessionView) bool {
	switch status.State(sessionState(v)) {
	case status.Exited, status.Suspended:
		return true
	}
	return false
}

func stateLabel(v rpc.SessionView) string {
	st := sessionState(v)
	switch status.State(st) {
	case status.NeedsInput:
		return "needs input"
	case status.Done:
		if v.Unread {
			return "done, unread"
		}
	case "":
		return "unknown"
	}
	return st
}

// maxSubtitlePath caps the cwd in a session subtitle (in runes), so the
// state after it stays visible; the directory items carry full paths.
const maxSubtitlePath = 32

// compactPath keeps the tail of a long path: "…/palette/s/work/api".
func compactPath(p string, n int) string {
	rs := []rune(p)
	if len(rs) <= n {
		return p
	}
	tail := string(rs[len(rs)-(n-1):])
	if i := strings.IndexByte(tail, '/'); i >= 0 && i < len(tail)-1 {
		tail = tail[i:] // start at a component boundary
	}
	return "…" + tail
}

func shortPath(p, home string) string {
	if home != "" && home != "/" {
		if p == home {
			return "~"
		}
		if rest, ok := strings.CutPrefix(p, home+"/"); ok {
			return "~/" + rest
		}
	}
	return p
}

// cleanLine makes untrusted text (session names, paths) safe to draw on
// one line: control and bidi-override characters become spaces, runs of
// whitespace collapse, and Hangul is composed (fuzzy.NFC) so match
// positions and drawn runes agree.
func cleanLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || isBidiControl(r) || r == unicode.ReplacementChar {
			return ' '
		}
		return r
	}, s)
	return fuzzy.NFC(strings.Join(strings.Fields(s), " "))
}

func isBidiControl(r rune) bool {
	return (r >= 0x202A && r <= 0x202E) || (r >= 0x2066 && r <= 0x2069) || r == 0x200E || r == 0x200F || r == 0x061C
}

type hostGroup struct {
	name  string
	count int
}

// hostGroups lists the inventory's groups in snapshot order with their
// host counts.
func hostGroups(s rpc.Snapshot) []hostGroup {
	var out []hostGroup
	for _, h := range s.Hosts {
		if n := len(out); n > 0 && out[n-1].name == h.Group {
			out[n-1].count++
			continue
		}
		out = append(out, hostGroup{name: h.Group, count: 1})
	}
	return out
}

// hostReach is a host's reachability for its subtitle.
func hostReach(h rpc.HostView) string {
	switch {
	case h.Reach == nil:
		return "not probed"
	case h.Reach.Skipped:
		return "via proxy"
	case h.Reach.OK:
		return "up " + fmtLatency(h.Reach.Latency)
	case h.Reach.Err != "":
		return "down (" + cleanLine(h.Reach.Err) + ")"
	}
	return "down"
}

// fmtLatency formats a connect time like the sidebar: "<1ms", "12ms",
// "1.2s".
func fmtLatency(d time.Duration) string {
	switch {
	case d < time.Millisecond:
		return "<1ms"
	case d < time.Second:
		return strconv.Itoa(int(d/time.Millisecond)) + "ms"
	}
	return strconv.FormatFloat(d.Seconds(), 'f', 1, 64) + "s"
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return strconv.Itoa(n) + " " + word + "s"
}

// Flow states the palette acts on (flow.Flow* and flow.Task* values).
const (
	flowDone          = "done"
	flowFailed        = "failed"
	flowNeedsApproval = "needs_approval"
	flowCancelled     = "cancelled"
)

// flowItems are the per-flow actions (v0.8): follow every flow; approve
// a task waiting for approval (when its rules are known), cancel an
// unfinished flow and resume a stopped one. The journal operations run
// in their forms (`adhoc form flow <verb>`), which ask first where it
// matters and show the result.
func flowItems(s rpc.Snapshot, sep string, exec func(hold bool, args ...string) error) []Item {
	var items []Item
	action := func(title, sub string, args ...string) {
		items = append(items, Item{Kind: KindAction, Title: title, Subtitle: sub,
			Run: func() error { return exec(false, args...) }})
	}
	for _, v := range s.Flows {
		goal := cleanLine(ansi.Strip(v.Goal)) // model text: escapes go entirely
		if r := []rune(goal); len(r) > 48 {
			goal = string(r[:47]) + "…"
		}
		state := strings.ReplaceAll(v.State, "_", " ")
		sub := v.ID + sep + state + sep + strconv.Itoa(v.Done) + "/" + strconv.Itoa(v.Total) + " tasks"
		action("Follow flow: "+goal, sub, "flow", "show", v.ID, "--follow")
		for _, t := range v.Tasks {
			if t.State == flowNeedsApproval && !t.NeedsRule && len(t.Approve) > 0 {
				action("Approve flow task: "+cleanLine(t.ID), goal+sep+"allow "+cleanLine(strings.Join(t.Approve, ", ")),
					"form", "flow", "approve", v.ID, t.ID)
			}
		}
		final := v.State == flowDone || v.State == flowFailed || v.State == flowNeedsApproval || v.State == flowCancelled
		switch {
		case !final || v.Running:
			action("Cancel flow: "+goal, sub+sep+"asks first", "form", "flow", "cancel", v.ID)
		case v.State != flowDone:
			action("Resume flow: "+goal, sub+sep+"done tasks are kept", "form", "flow", "resume", v.ID)
		}
	}
	return items
}
