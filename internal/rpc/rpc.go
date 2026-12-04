// Package rpc is the line-delimited JSON protocol between the daemon and its
// clients (sidebar, CLI, popups, tmux hooks) over a unix socket (spec §5.3).
//
// Every line is one JSON object. Clients send Request; the server answers
// with Response carrying the same ID. After a successful state.subscribe
// call the server also writes Push lines on that connection. A line with a
// non-empty "event" field is a Push; anything else is a Response.
package rpc

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// Method names.
const (
	MethodPing             = "daemon.ping"       // result: PingResult
	MethodStateGet         = "state.get"         // result: Snapshot
	MethodStateSubscribe   = "state.subscribe"   // result: null, then Push lines
	MethodSessionNew       = "session.new"       // params: NewParams; result: NewResult
	MethodSessionShow      = "session.show"      // params: IDParams
	MethodSessionNext      = "session.next"      // no params
	MethodSessionPrev      = "session.prev"      // no params
	MethodSessionJump      = "session.jump"      // params: JumpParams
	MethodSessionAttention = "session.attention" // show next needs_input / unread done session; no-op if none
	MethodSessionKill      = "session.kill"      // params: IDParams; result: KillResult (v0.6; null before)
	MethodSessionResume    = "session.resume"    // params: IDParams; empty ID = shown session
	MethodSessionRename    = "session.rename"    // params: RenameParams
	MethodUIFocus          = "ui.focus"          // params: FocusParams
	MethodTmuxEvent        = "tmux.event"        // params: TmuxEventParams
	MethodDaemonShutdown   = "daemon.shutdown"   // no params
	// MethodHookIngest carries one Claude Code hook event from `adhoc hook`.
	// params: a hook.Event as JSON (rpc does not import package hook, which
	// depends on rpc); result: null. Unmapped events are dropped silently.
	MethodHookIngest    = "hook.ingest"
	MethodSessionEvents = "session.events" // params: EventsParams; result: EventsResult
	// MethodDaemonRestoreStatus reports the restore reconciler's progress
	// (v0.3); result: RestoreStatus.
	MethodDaemonRestoreStatus = "daemon.restoreStatus"

	// v0.4 methods.
	MethodSessionPin  = "session.pin"  // params: PinParams
	MethodSessionMove = "session.move" // params: MoveParams
	// MethodGridToggle shows or leaves the grid view of up to 4 sessions;
	// params: GridParams (no ids = the daemon picks the sessions).
	MethodGridToggle = "grid.toggle"
	// MethodUITheme switches the colour theme at runtime: the daemon
	// persists it, restyles tmux and pushes it in Snapshot.Theme.
	MethodUITheme = "ui.theme" // params: ThemeParams
	// MethodSessionRecentDirs lists the directories sessions ran in,
	// ranked by frecency, for the new-session form and the palette.
	MethodSessionRecentDirs = "session.recentDirs" // params: RecentDirsParams; result: RecentDirsResult
	// MethodDaemonReload re-reads config.toml's ui.theme, [keys],
	// [orchestration] and [worktree] (no params). The launcher calls it
	// after re-sourcing tmux.conf on a running server, so the daemon's
	// theme and key hints agree with tmux; other settings still need a
	// daemon restart.
	MethodDaemonReload = "daemon.reload"

	// v0.5 methods.

	// MethodSessionContext is asked by `adhoc hook` for the synchronous
	// UserPromptSubmit and SessionStart hooks: params ContextParams,
	// result ContextResult (an empty Context = add nothing). The daemon
	// answers from memory without waiting for d.mu, well inside the
	// hook's ContextTimeout.
	MethodSessionContext = "session.context"
	// MethodSessionOrchestrate sets or toggles a session's orchestrate
	// flag (persisted; takes effect from the next prompt); params
	// OrchestrateParams, result OrchestrateResult.
	MethodSessionOrchestrate = "session.orchestrate"

	// v0.6 methods.

	// MethodGitRefresh asks the git poller to re-check the badges of a
	// directory soon (the git popup sends it after a commit, a push or
	// tig/lazygit, and when it closes); params GitRefreshParams, result
	// null. The daemon answers without waiting for d.mu.
	MethodGitRefresh = "git.refresh"

	// v0.7 methods (remote nodes, spec §6.12).

	// MethodSSHOpen shows the SSH window of a host in the slot, creating
	// it (`adhoc ssh-loop <host>` in a hidden window, like a session's
	// home window) when it does not exist; params SSHParams, result null.
	MethodSSHOpen = "ssh.open"
	// MethodSSHClose closes a host's SSH window (the slot falls back to
	// the placeholder when it was shown); params SSHParams, result null.
	// ssh-loop sends it when the user presses q at its reconnect prompt.
	MethodSSHClose = "ssh.close"
	// MethodHostsRefresh re-reads the inventory and probes every host now
	// instead of at the next 30 s tick (no params, result null). The
	// daemon answers without waiting for the probe.
	MethodHostsRefresh = "hosts.refresh"
	// MethodFlowStart starts `adhoc flow run <id>` for a flow of the
	// journal in a hidden tmux window (role "flow", named flow-<id>), so
	// the flow survives the terminal (v0.8). params: FlowStartParams;
	// result: FlowStartResult. A flow whose runner already runs is left
	// alone.
	MethodFlowStart = "flow.start"
	// MethodFlowUpdate carries one progress update of a flow runner to
	// the daemon (params: FlowUpdateParams; result null).
	MethodFlowUpdate = "flow.update"

	// v0.9 methods (reports, usage, Claude background sessions). The
	// daemon answers them without holding its state lock (they do file
	// and process I/O), except bg.attach, which creates a session.

	// MethodReportsList scans the report directories now and returns
	// every report (params: none; result: ReportsResult).
	MethodReportsList = "reports.list"
	// MethodReportsOpen opens a report in the browser (wslview /
	// explorer.exe on WSL, xdg-open elsewhere; params ReportsOpenParams,
	// result ReportsOpenResult).
	MethodReportsOpen = "reports.open"
	// MethodReportsServe starts or stops the local report server on
	// 127.0.0.1 (params ReportsServeParams; result ReportsServeResult).
	MethodReportsServe = "reports.serve"
	// MethodUsageGet returns the token usage of every session (params
	// UsageParams; result UsageResult).
	MethodUsageGet = "usage.get"
	// MethodBGList lists Claude Code's background sessions (`claude
	// agents --json`, read-only; params BGListParams, result
	// BGListResult). Without Refresh it answers from the last poll.
	MethodBGList = "bg.list"
	// MethodBGAttach creates an adhoc session of kind "bg" running
	// `claude attach <id>` and shows it (params BGAttachParams, result
	// NewResult). A background session already attached is shown again.
	// Background sessions are never stopped or removed by adhoc.
	MethodBGAttach = "bg.attach"

	// MethodSessionSuspend (v0.10) stops the claude process of idle
	// sessions to free memory (params SuspendParams, result
	// SuspendResult). A suspended session keeps its conversation and
	// starts again (claude --resume, no prompt) when shown. The call
	// returns once the processes were signalled; the snapshot shows each
	// session Suspended once its process has gone.
	MethodSessionSuspend = "session.suspend"

	// v0.10.5 methods (removing ended sessions, restoring killed ones).

	// MethodSessionKillEnded kills the given sessions that are still
	// ended (claude exited or never started, not suspended, not being
	// launched) in one pass; any other is skipped with its reason
	// (params KillEndedParams, result KillEndedResult). Worktrees are
	// always kept: they are reported, never removed.
	MethodSessionKillEnded = "session.killEnded"
	// MethodSessionArchived lists the killed (archived) sessions, newest
	// first, each with why it cannot be restored now, if so (params
	// ArchivedParams, result ArchivedResult). The daemon answers it
	// without its state lock (it stats directories and finds
	// transcripts).
	MethodSessionArchived = "session.archived"
	// MethodSessionRestore brings a killed session back with its
	// conversation (params IDParams: an archived session's id, name or id
	// prefix; result RestoreResult): the same session row, claude session
	// id, cwd, profile, model and permission mode, started with claude
	// --resume and no prompt, then shown.
	MethodSessionRestore = "session.restore"

	// v0.10.5 sidebar width and quit.

	// MethodUISidebarWidth changes the sidebar width (params
	// SidebarWidthParams, result SidebarWidthResult). The daemon persists
	// the chosen width (it outlives reattach, a daemon restart and a
	// reboot) and resizes the sidebar at once; Reset goes back to
	// [ui] sidebar_width.
	MethodUISidebarWidth = "ui.sidebarWidth"
	// MethodDaemonQuit stops adhoc entirely (no params, result
	// QuitResult): the daemon stops recording, answers, then kills the
	// tmux server with every session in it. The sessions stay in the
	// store as after a reboot, so the next `adhoc` restores them
	// (claude.restore).
	MethodDaemonQuit = "daemon.quit"
)

// SidebarWidthParams are the ui.sidebarWidth parameters: Delta columns
// wider (negative = narrower) from the width in effect, or Reset to the
// configured width ([ui] sidebar_width), or Width (> 0) exactly. Zero
// params only report the widths.
//
// Flash makes the daemon show the result on the status line (the palette,
// which closes at once; the sidebar flashes it in its footer itself).
type SidebarWidthParams struct {
	Delta int  `json:"delta,omitempty"`
	Reset bool `json:"reset,omitempty"`
	Width int  `json:"width,omitempty"`
	Flash bool `json:"flash,omitempty"`
}

// SidebarWidthResult is the ui.sidebarWidth result: the chosen width
// (Custom: chosen by the user, else [ui] sidebar_width = Default), the
// width in effect in the current window (a narrow window narrows it) and
// the widest the current window allows (Max; Min is the narrowest).
type SidebarWidthResult struct {
	Width     int  `json:"width"`
	Effective int  `json:"effective"`
	Default   int  `json:"default"`
	Min       int  `json:"min"`
	Max       int  `json:"max"`
	Custom    bool `json:"custom,omitempty"`
}

// SidebarMaxWidth is the widest sidebar a user can choose.
const SidebarMaxWidth = 80

// Message is the short line (at most 33 cells: the footer of a 34-column
// sidebar) shown after ui.sidebarWidth with p changed the width from
// before (the width in effect before the call) to r.
func (r SidebarWidthResult) Message(p SidebarWidthParams, before int) string {
	narrowed := r.Effective < r.Width // the window narrows the chosen width
	switch {
	case p.Delta > 0 && r.Effective == before && (narrowed || r.Max < SidebarMaxWidth):
		return fmt.Sprintf("width %d: widest for this window", r.Effective)
	case p.Delta > 0 && r.Effective == before:
		return fmt.Sprintf("width %d: widest", r.Effective)
	case p.Delta < 0 && r.Effective <= r.Min && r.Effective == before:
		return fmt.Sprintf("width %d: narrowest", r.Effective)
	case narrowed:
		return fmt.Sprintf("width %d (%d when wider)", r.Effective, r.Width)
	case p.Reset:
		return fmt.Sprintf("width %d (default)", r.Effective)
	}
	return fmt.Sprintf("width %d · = resets", r.Effective)
}

// QuitResult is the daemon.quit result: how many sessions had a running
// claude (they are stopped and restored by the next adhoc) and those
// claude processes (`adhoc quit` waits for them to exit).
type QuitResult struct {
	Running int       `json:"running"`
	Procs   []ProcRef `json:"procs,omitempty"`
}

// ProcRef names a process: its pid and its start time (field 22 of
// /proc/<pid>/stat), so a reused pid is not taken for it, and the
// executable it ran when the daemon recorded it: `adhoc quit` signals it
// only while it still runs that (an empty Exe is waited for, never
// signalled).
type ProcRef struct {
	PID   int    `json:"pid"`
	Start string `json:"start"`
	Exe   string `json:"exe,omitempty"`
}

// KillEndedParams are the session.killEnded parameters: the sessions to
// remove (id, name or id prefix), as confirmed by the user.
type KillEndedParams struct {
	IDs []string `json:"ids"`
}

// KillEndedResult is the session.killEnded result: the sessions killed
// and those skipped (gone meanwhile, or no longer ended).
type KillEndedResult struct {
	Killed  []KilledSession `json:"killed,omitempty"`
	Skipped []KillSkip      `json:"skipped,omitempty"`
}

// KilledSession is one session session.killEnded removed; Worktree and
// Branch are its isolated worktree, which is kept ("" for an ordinary
// session).
type KilledSession struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Worktree  string `json:"worktree,omitempty"`
	Branch    string `json:"branch,omitempty"`
	NoRestore string `json:"noRestore,omitempty"` // as in KillResult
}

// KillSkip is one session session.killEnded did not remove, and why.
type KillSkip struct {
	ID     string `json:"id,omitempty"`
	Name   string `json:"name,omitempty"`
	Reason string `json:"reason"`
}

// ArchivedParams are the session.archived parameters: at most Limit rows
// (0 = every one kept).
type ArchivedParams struct {
	Limit int `json:"limit,omitempty"`
}

// ArchivedResult is the session.archived result: the killed sessions,
// newest first, and how many the daemon keeps (older ones are pruned).
type ArchivedResult struct {
	Sessions []ArchivedView `json:"sessions"`
	Keep     int            `json:"keep"`
}

// ArchivedView is one killed session. Problem says why session.restore
// would refuse it now ("" = restorable): "cwd missing", "worktree
// missing", "cwd not responding", "no transcript" or "open as <name>".
// Name, Cwd and the rest are user and file system text: UIs sanitize them
// before drawing.
type ArchivedView struct {
	ID              string    `json:"id"`
	Short           string    `json:"short"`
	Name            string    `json:"name"`
	Cwd             string    `json:"cwd"`
	ClaudeSessionID string    `json:"claudeSessionId"`
	KilledAt        time.Time `json:"killedAt"`
	Worktree        string    `json:"worktree,omitempty"`
	Branch          string    `json:"branch,omitempty"`
	Profile         string    `json:"profile,omitempty"`
	Model           string    `json:"model,omitempty"`
	PermissionMode  string    `json:"permissionMode,omitempty"`
	Problem         string    `json:"problem,omitempty"`
}

// RestoreResult is the session.restore result: the restored session's id
// and name, Renamed when its old name was taken (Name is then the new
// one), its worktree ("" for an ordinary session) and the claude
// conversation it resumed.
type RestoreResult struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Renamed         bool   `json:"renamed,omitempty"`
	Worktree        string `json:"worktree,omitempty"`
	ClaudeSessionID string `json:"claudeSessionId,omitempty"`
	// OldName is the name the session was killed with, when Renamed.
	OldName string `json:"oldName,omitempty"`
}

// SuspendParams are the session.suspend parameters: the sessions to
// suspend (id, name or id prefix), or Idle for every session that can be
// suspended now (idle or done, not on screen, nothing running). IDs and
// Idle are mutually exclusive.
type SuspendParams struct {
	IDs  []string `json:"ids,omitempty"`
	Idle bool     `json:"idle,omitempty"`
}

// SuspendResult is the session.suspend result, by session name:
// Suspended were signalled now, Already were suspended (or being
// suspended) before, Refused could not be suspended (busy, on screen,
// not running, unknown).
type SuspendResult struct {
	Suspended []string         `json:"suspended,omitempty"`
	Already   []string         `json:"already,omitempty"`
	Refused   []SuspendRefusal `json:"refused,omitempty"`
}

// SuspendRefusal is one session session.suspend did not suspend, and why
// (a sentence naming the session). Short says why in a few words without
// the name (for the sidebar's footer, where the row is selected).
type SuspendRefusal struct {
	ID     string `json:"id,omitempty"`
	Name   string `json:"name,omitempty"`
	Reason string `json:"reason"`
	Short  string `json:"short,omitempty"`
}

// Usage is a token count split like the API reports it (v0.9).
type Usage struct {
	Input      int64 `json:"input"`
	Output     int64 `json:"output"`
	CacheRead  int64 `json:"cacheRead"`
	CacheWrite int64 `json:"cacheWrite"`
}

// Total is the sum of all four counts.
func (u Usage) Total() int64 { return u.Input + u.Output + u.CacheRead + u.CacheWrite }

// IsZero reports whether every count is zero.
func (u Usage) IsZero() bool { return u == Usage{} }

// ReportView is one HTML report (v0.9). Path and Title are file system
// and document text: UIs sanitize them before drawing.
type ReportView struct {
	Path    string    `json:"path"`
	Title   string    `json:"title"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"modTime"`
	// Session is the adhoc session that wrote the report (or whose cwd
	// holds it); "" for reports of the configured directories.
	Session string `json:"session,omitempty"`
	// Registered: a session wrote it (PostToolUse of Write/Edit) rather
	// than a directory scan finding it.
	Registered bool `json:"registered,omitempty"`
	// URL serves the report while the report server runs ("" otherwise).
	URL string `json:"url,omitempty"`
}

// ReportsResult is the reports.list result.
type ReportsResult struct {
	Reports []ReportView `json:"reports"`
	// URL is the report server's base URL ("" while it is stopped) and
	// Dirs the configured directories scanned (session reports/ dirs and
	// registered files come on top).
	URL  string   `json:"url,omitempty"`
	Dirs []string `json:"dirs,omitempty"`
}

// ReportsOpenParams name the report to open: an absolute path of a known
// report.
type ReportsOpenParams struct {
	Path string `json:"path"`
}

// ReportsOpenResult is what reports.open ran (argv, never a shell line)
// and the report's server URL ("" while the server is stopped).
type ReportsOpenResult struct {
	Command []string `json:"command"`
	// URL is the report's server URL (it carries the server's capability
	// token: clients copy or print it on request, never draw it).
	URL string `json:"url,omitempty"`
	// OpenError is why no browser could be started when the daemon fell
	// back to serving the report (URL is then set); "" when it opened.
	OpenError string `json:"openError,omitempty"`
}

// ReportsServeParams: On true starts the server, false stops it, nil
// toggles.
type ReportsServeParams struct {
	On *bool `json:"on,omitempty"`
}

// ReportsServeResult is the server state after reports.serve.
type ReportsServeResult struct {
	Running bool   `json:"running"`
	URL     string `json:"url,omitempty"`
}

// UsageParams: Since (zero = the start of today, local time) is the start
// of the window UsageResult.Since counts.
type UsageParams struct {
	Since time.Time `json:"since,omitzero"`
}

// UsageResult is the usage.get result.
type UsageResult struct {
	Since    time.Time      `json:"since"`
	Sessions []SessionUsage `json:"sessions"`
	// Total is every listed session's whole usage. SinceTotal is their
	// usage since Since and Today since local midnight; both include the
	// sessions killed meanwhile, whose part of SinceTotal is Killed.
	Total      Usage `json:"total"`
	SinceTotal Usage `json:"sinceTotal"`
	Today      Usage `json:"today"`
	Killed     Usage `json:"killed,omitzero"`
}

// SessionUsage is one session's usage (its transcripts, subagents
// included). Since is at hour granularity and reaches back at most the
// usage cache's retention (8 days).
type SessionUsage struct {
	ID       string           `json:"id"`
	Name     string           `json:"name"`
	Total    Usage            `json:"total"`
	Since    Usage            `json:"since"`
	Messages int64            `json:"messages"`
	Models   map[string]Usage `json:"models,omitempty"`
	Last     time.Time        `json:"last,omitzero"`
}

// BGView is one Claude Code background session (`claude agents --json`,
// kind "background"). The text fields come from claude and are already
// stripped of control characters; UIs still sanitize them.
type BGView struct {
	ID         string    `json:"id"`
	SessionID  string    `json:"sessionId,omitempty"`
	Name       string    `json:"name"`
	State      string    `json:"state,omitempty"`
	Status     string    `json:"status,omitempty"`
	WaitingFor string    `json:"waitingFor,omitempty"`
	Cwd        string    `json:"cwd,omitempty"`
	StartedAt  time.Time `json:"startedAt,omitzero"`
	// Attachable: the id is safe to pass to `claude attach`.
	Attachable bool `json:"attachable,omitempty"`
	// Attached is the adhoc session attached to it ("" = none).
	Attached string `json:"attached,omitempty"`
}

// BGListParams: Refresh asks claude now (rate-limited to one call per 2
// s) instead of answering from the last 30 s poll.
type BGListParams struct {
	Refresh bool `json:"refresh,omitempty"`
}

// BGListResult is the bg.list result. Reason says why the list is empty
// when `claude agents --json` failed ("claude not found", "not
// supported", "timed out", ...); At is when claude was asked.
type BGListResult struct {
	Sessions []BGView  `json:"sessions"`
	Reason   string    `json:"reason,omitempty"`
	At       time.Time `json:"at,omitzero"`
}

// BGAttachParams name a background session (BGView.ID).
type BGAttachParams struct {
	ID string `json:"id"`
}

// FlowStartParams name a flow of the journal (flows.id).
type FlowStartParams struct {
	ID string `json:"id"`
}

// FlowStartResult is the flow.start result. Started is false when a
// runner was already active (Window is then its window, "" for a runner
// outside tmux).
type FlowStartResult struct {
	Window  string `json:"window,omitempty"`
	Started bool   `json:"started"`
}

// FlowUpdateParams are one flow progress update (flow.Update): a task's
// state change or live activity (TaskID set) or the flow's (TaskID "").
// Detail may hold model text; UIs sanitize it before drawing.
type FlowUpdateParams struct {
	FlowID string    `json:"flowId"`
	TaskID string    `json:"taskId,omitempty"`
	State  string    `json:"state"`
	Detail string    `json:"detail,omitempty"`
	At     time.Time `json:"at"`
	// Event marks an update worth a notification of its own: "stalled" or
	// "timeout" (a worker the liveness watchdog stopped), "budget".
	Event string `json:"event,omitempty"`
}

// SSHParams name a host of the inventory (Snapshot.Hosts[].Name).
type SSHParams struct {
	Host string `json:"host"`
}

// SSHPrefix starts the @adhoc_sid of an SSH window pane ("ssh:<host>"),
// so the slot machinery treats it like a session pane while nothing
// mistakes it for a claude session id (a UUID).
const SSHPrefix = "ssh:"

// SSH window states (HostView.SSH).
const (
	SSHConnected = "connected" // ssh runs in the window and the host answers its probe (or is not probed)
	// SSHConnecting: ssh runs in the window but the host's last probe
	// failed (down, timeout), so ssh is still trying to reach it.
	SSHConnecting   = "connecting"
	SSHDisconnected = "disconnected" // ssh-loop waits at its reconnect prompt
)

// GroupOpenWindows is the HostView group of SSH windows whose host is
// not in the inventory (adhoc ssh <wildcard-matched host>, or a host
// removed from it), so they stay reachable from the Hosts tab. It cannot
// clash with a hosts.toml group name.
const GroupOpenWindows = "(open windows)"

// Sidebar tabs (Snapshot.Tab).
const (
	TabSessions = "sessions"
	TabHosts    = "hosts"
	TabFlows    = "flows"   // v0.8
	TabReports  = "reports" // v0.9
)

// FlowView is one flow of the journal with its live progress (v0.8): the
// journal row merged with the latest flow.update events of its runner.
// Goal, Detail, Error and the task details may hold model text; UIs strip
// control characters before drawing them.
type FlowView struct {
	ID    string `json:"id"`
	Goal  string `json:"goal"`
	Cwd   string `json:"cwd"`
	State string `json:"state"` // flow.Flow* states
	// Detail is the runner's latest note on the flow (the stage it is
	// in); Error is why the flow failed or stopped.
	Detail string `json:"detail,omitempty"`
	Error  string `json:"error,omitempty"`
	// Done of Total tasks are finished (done or skipped).
	Done  int `json:"done"`
	Total int `json:"total"`
	// Running: a runner holds the flow (its hidden window, or `adhoc flow
	// run` outside tmux).
	Running bool           `json:"running,omitempty"`
	Created time.Time      `json:"created"`
	Updated time.Time      `json:"updated"`
	Tasks   []FlowTaskView `json:"tasks,omitempty"`
	// CostUSD and Tokens are what the flow's claude calls spent over all its
	// runs; BudgetUSD and BudgetTokens are its ceilings (0 = none).
	CostUSD      float64 `json:"costUsd,omitempty"`
	Tokens       int64   `json:"tokens,omitempty"`
	BudgetUSD    float64 `json:"budgetUsd,omitempty"`
	BudgetTokens int64   `json:"budgetTokens,omitempty"`
	// Unpriced: the flow's claude calls reported no cost at all (a gateway
	// without prices), so a USD budget is not enforced (v0.10.4).
	Unpriced bool `json:"unpriced,omitempty"`
	// Stalls and Timeouts count the workers the liveness watchdog stopped.
	Stalls   int `json:"stalls,omitempty"`
	Timeouts int `json:"timeouts,omitempty"`
}

// FlowTaskView is one task of a FlowView.
type FlowTaskView struct {
	ID      string `json:"id"`
	Title   string `json:"title,omitempty"`
	Role    string `json:"role"`
	Kind    string `json:"kind"`  // "read" | "write"
	State   string `json:"state"` // flow.Task* states
	Attempt int    `json:"attempt,omitempty"`
	// Detail is the live activity of a running task ("tool Edit") or the
	// one-line explanation of its state (result, denial, review issues).
	Detail  string    `json:"detail,omitempty"`
	Started time.Time `json:"started,omitzero"`
	Ended   time.Time `json:"ended,omitzero"`
	// Session: the task has a worker session, so it can be promoted to an
	// interactive session once it stopped running.
	Session bool `json:"session,omitempty"`
	// Approve are the permission rules approving a needs_approval task
	// adds (flow.ApprovalRules of its denials); NeedsRule is set when a
	// denial has no default rule (`adhoc flow approve --rule` is needed).
	Approve   []string `json:"approve,omitempty"`
	NeedsRule bool     `json:"needsRule,omitempty"`
}

// HostView is one host of the inventory with its reachability (v0.7).
// The text fields come from the user's ssh config and hosts.toml; UIs
// still strip control characters before drawing them.
type HostView struct {
	Name    string   `json:"name"`
	Group   string   `json:"group"`
	Type    string   `json:"type"`             // "linux" | "switch"
	Vendor  string   `json:"vendor,omitempty"` // switch vendor, lower case
	Risk    string   `json:"risk"`             // "normal" | "critical"
	Address string   `json:"address,omitempty"`
	User    string   `json:"user,omitempty"`
	Port    int      `json:"port,omitempty"`
	Tags    []string `json:"tags,omitempty"`
	Notes   string   `json:"notes,omitempty"`
	// Proxy is the host's ProxyJump ("command" for a ProxyCommand); such
	// hosts are not probed (Reach.Skipped).
	Proxy string `json:"proxy,omitempty"`
	// Reach is the last TCP probe of the ssh port; nil until the first.
	Reach *HostReach `json:"reach,omitempty"`
	// SSH is the state of the host's SSH window (SSHConnected,
	// SSHConnecting, SSHDisconnected), "" when it has none.
	SSH string `json:"ssh,omitempty"`
}

// HostReach is one reachability probe (remote.Reach).
type HostReach struct {
	OK      bool          `json:"ok"`
	Latency time.Duration `json:"latency"`
	Err     string        `json:"err,omitempty"` // "timeout", "dns", "refused", ... when !OK
	At      time.Time     `json:"at"`
	// Skipped: reached through a proxy, not probed (state unknown).
	Skipped bool `json:"skipped,omitempty"`
}

// HostGroup is a group of the inventory with its hosts.toml
// [groups.<name>] description (v0.7).
type HostGroup struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// GitRefreshParams are the git.refresh parameters: the session cwd whose
// badge to refresh and, when known, the top of its work tree (every
// session directory inside Repo is refreshed too).
type GitRefreshParams struct {
	Cwd  string `json:"cwd"`
	Repo string `json:"repo,omitempty"`
}

// KillResult is the session.kill result (v0.6): the session's isolated
// worktree and branch, which the daemon leaves in place ("" for an
// ordinary session). The caller removes the worktree (gitx.RemoveWorktree,
// which first waits for claude and what it started to exit) when the user
// chose to, unless Others is set.
type KillResult struct {
	Worktree string `json:"worktree,omitempty"`
	Branch   string `json:"branch,omitempty"`
	// Others names the sessions still working inside the worktree (their
	// cwd is in it, e.g. one opened there with M-n): the worktree must be
	// kept while they exist.
	Others []string `json:"others,omitempty"`
	// NoRestore says why session.restore cannot bring the session back
	// (v0.10.5): NoRestoreBG or NoRestoreFresh; "" when it can.
	NoRestore string `json:"noRestore,omitempty"`
}

// KillResult.NoRestore and KilledSession.NoRestore values.
const (
	// NoRestoreBG: the session only attached to a Claude background
	// session, which goes on; it is reattached, not restored.
	NoRestoreBG = "bg"
	// NoRestoreFresh: claude kept no transcript (it never got a prompt).
	NoRestoreFresh = "fresh"
)

// ContextTimeout bounds the session.context round trip of a sync hook,
// dial included: past it the hook adds no context and claude goes on
// (plan v0.5 Global Constraints).
const ContextTimeout = 150 * time.Millisecond

// ContextParams are the session.context parameters: the hook event's
// identity (as in a hook.Event) and, for UserPromptSubmit, the start of
// the prompt.
type ContextParams struct {
	SID        string `json:"sid,omitempty"`        // $ADHOC_SID
	Pane       string `json:"pane,omitempty"`       // $TMUX_PANE
	ClaudePID  int    `json:"claude_pid,omitempty"` // the hook's parent
	Event      string `json:"event"`                // "UserPromptSubmit" | "SessionStart"
	PromptHead string `json:"prompt_head,omitempty"`
	SessionID  string `json:"session_id,omitempty"` // claude session id
	Source     string `json:"source,omitempty"`     // SessionStart source
}

// ContextResult is the session.context result: the additionalContext the
// hook returns to claude, "" for none.
type ContextResult struct {
	Context string `json:"context,omitempty"`
}

// OrchestrateParams are the session.orchestrate parameters. ID is resolved
// as IDParams ("" = the shown session); On nil toggles the flag.
type OrchestrateParams struct {
	ID string `json:"id"`
	On *bool  `json:"on,omitempty"`
}

// OrchestrateResult is the session's orchestrate flag after the call.
type OrchestrateResult struct {
	ID string `json:"id"`
	On bool   `json:"on"`
}

// Push.Event values.
const EventSnapshot = "snapshot"

// Focus values (Snapshot.Focus and FocusParams.Target).
const (
	FocusSidebar = "sidebar"
	FocusSlot    = "slot"
	FocusToggle  = "toggle" // FocusParams.Target only
	// FocusHosts and FocusSessions (FocusParams.Target only, v0.7) focus
	// the sidebar on that tab (Snapshot.Tab, TabSeq); FocusFlows (v0.8)
	// on the Flows tab.
	FocusHosts    = "hosts"
	FocusSessions = "sessions"
	FocusFlows    = "flows"
	FocusReports  = "reports" // v0.9: the Reports tab
)

// Request is a client call.
type Request struct {
	ID     int64           `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

// Response answers the Request with the same ID. Error is non-empty on
// failure, in which case Result is absent.
type Response struct {
	ID     int64           `json:"id"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
}

// Push is an unsolicited server message on a subscribed connection.
type Push struct {
	Event    string    `json:"event"` // EventSnapshot
	Snapshot *Snapshot `json:"snapshot,omitempty"`
}

// Snapshot is the complete UI-relevant daemon state.
type Snapshot struct {
	Version  string         `json:"version"`  // daemon version
	Shown    string         `json:"shown"`    // id of the session in the slot, "" = placeholder
	Focus    string         `json:"focus"`    // FocusSidebar | FocusSlot
	Sessions []SessionView  `json:"sessions"` // stable order: pinned, then sort order; archived excluded
	Counts   map[string]int `json:"counts"`   // status.State string -> count
	Seq      uint64         `json:"seq"`      // increases with every published change
	// Restore is the restore reconciler's progress while it launches
	// sessions after a restart (v0.3); nil when no restore is running.
	Restore *RestoreStatus `json:"restore,omitempty"`
	// Theme is the active colour theme (v0.4): ui.theme, or the last
	// MethodUITheme switch. UIs re-render with it; "" (an older daemon)
	// means the configured theme.
	Theme string `json:"theme,omitempty"`
	// Grid lists the sessions tiled in the grid view (v0.4), in tile
	// order; empty when no grid is up.
	Grid []string `json:"grid,omitempty"`
	// Keys maps every bound global action (tmux.Actions names: "palette",
	// "next", "jump1", ...) to its primary key, so the UIs' key hints follow
	// [keys] (v0.4). An unbound action is absent; nil (an older daemon)
	// means the default keys.
	Keys map[string]string `json:"keys,omitempty"`

	// v0.7 (remote nodes). Hosts is the inventory (ssh config +
	// hosts.toml) sorted by group then name, with reachability and SSH
	// window state; HostGroups lists the groups it uses. HostsErr is why
	// the inventory could not be (re)read, e.g. a malformed hosts.toml
	// (the last good inventory stays).
	Hosts      []HostView  `json:"hosts,omitempty"`
	HostGroups []HostGroup `json:"hostGroups,omitempty"`
	HostsErr   string      `json:"hostsErr,omitempty"`
	// HostsSources are the inventory files the daemon reads (the ssh
	// config, hosts.toml), shortened with "~" (for the empty Hosts tab).
	HostsSources []string `json:"hostsSources,omitempty"`
	// ShownSSH is the host whose SSH window is in the slot ("" = none;
	// Shown is then "").
	ShownSSH string `json:"shownSSH,omitempty"`
	// Tab is the sidebar tab the last focus request asked for (M-h:
	// FocusHosts); TabSeq counts those requests, so a sidebar switches
	// only when it changes (Tab inside the sidebar switches locally).
	Tab    string `json:"tab,omitempty"`
	TabSeq uint64 `json:"tabSeq,omitempty"`

	// Flows are the flow engine's flows (v0.8), newest first: every
	// unfinished flow and the most recent finished ones.
	Flows []FlowView `json:"flows,omitempty"`

	// v0.9. Reports are the newest HTML reports (at most MaxSnapshotReports),
	// newest first; ReportsURL is the report server's base URL ("" while it
	// is stopped). UsageToday is the token usage of the sessions since
	// local midnight (nil before any usage is known). BG are Claude Code's
	// background sessions, newest first; empty (the sidebar section is
	// hidden) when there are none or `claude agents --json` failed.
	Reports    []ReportView `json:"reports,omitempty"`
	ReportsURL string       `json:"reportsUrl,omitempty"`
	UsageToday *Usage       `json:"usageToday,omitempty"`
	BG         []BGView     `json:"bg,omitempty"`
}

// MaxSnapshotReports caps Snapshot.Reports; reports.list returns all.
const MaxSnapshotReports = 200

// RestoreStatus is the progress of the restore reconciler: Done of Total
// planned launches have been handled. Running is false once all are.
type RestoreStatus struct {
	Running bool `json:"running"`
	Done    int  `json:"done"`
	Total   int  `json:"total"`
}

// SessionView is one sidebar row.
type SessionView struct {
	ID      string    `json:"id"`
	Short   string    `json:"short"` // first 8 characters of ID (window name is "s-"+Short)
	Name    string    `json:"name"`
	Cwd     string    `json:"cwd"`
	State   string    `json:"state"` // a status.State string
	Detail  string    `json:"detail"`
	Profile string    `json:"profile"`
	Unread  bool      `json:"unread"`
	Pinned  bool      `json:"pinned"`
	Dead    bool      `json:"dead"`  // pane is dead (remain-on-exit) or missing
	Index   int       `json:"index"` // 1-based position in Sessions (M-1..M-9 target)
	Since   time.Time `json:"since"` // when State last changed

	// v0.2 fields. They are omitted when empty, so v0.1 peers decode
	// snapshots unchanged and their zero values mean "unknown / none".
	Tool        string `json:"tool,omitempty"`        // tool of the current/last tool call (status.Info.Tool)
	Subagents   int    `json:"subagents,omitempty"`   // running subagents (len(status.Info.Subagents))
	LastMessage string `json:"lastMessage,omitempty"` // last assistant message (status.Info.LastMessage)
	Attention   bool   `json:"attention,omitempty"`   // needs the user (status.Info.Attention)

	// v0.5: the session's orchestrate flag (the UserPromptSubmit hook
	// injects the orchestration protocol while it is on).
	Orchestrate bool `json:"orchestrate,omitempty"`
	// Agents is the session's agent team (v0.5, status.Info.Team): the
	// running subagents, oldest first, then those finished within the last
	// minute (at most five), newest first. Omitted when empty.
	Agents []AgentView `json:"agents,omitempty"`
	// Git is the git state of the session's cwd (v0.6): nil when the cwd
	// is not in a git work tree or has not been checked yet.
	Git *GitView `json:"git,omitempty"`
	// Worktree is the session's isolated git worktree (v0.6; "" for an
	// ordinary session) and Branch its adhoc/<slug> branch.
	Worktree string `json:"worktree,omitempty"`
	Branch   string `json:"branch,omitempty"`

	// Usage is the session's token usage over all its transcripts (v0.9;
	// nil before any is known). Kind is "bg" for a session attached to a
	// Claude Code background session ("" otherwise).
	Usage *Usage `json:"usage,omitempty"`
	Kind  string `json:"kind,omitempty"`
	// PanePID is the pid of the session pane's process (claude, or the
	// wrapper that runs it) while the pane is alive, 0 otherwise (v0.9:
	// `adhoc doctor` measures the live RSS of its process tree).
	PanePID int `json:"panePid,omitempty"`
	// Model is the --model the session runs with: its profile's model
	// when it was created, kept across restarts ("" = no --model, claude's
	// own default). v0.10.4: the git popup's AI commit message uses it.
	Model string `json:"model,omitempty"`
	// Window is the session's open maintenance window (v0.11), nil when
	// none is open.
	Window *WindowView `json:"window,omitempty"`
}

// KindBG is SessionView.Kind of a session attached to a Claude Code
// background session (store.KindBG).
const KindBG = "bg"

// GitView is the git badge of a session (v0.6), polled by the daemon (the
// shown session every 5 s, the others every 30 s, and about a second after
// a tool call that may change files).
type GitView struct {
	// Branch is the checked-out branch, or the abbreviated HEAD commit when
	// Detached. It may be "" only when Stale (the first check failed).
	Branch   string `json:"branch,omitempty"`
	Detached bool   `json:"detached,omitempty"`
	// Dirty: anything not committed (staged, unstaged, untracked or
	// conflicted entries).
	Dirty bool `json:"dirty,omitempty"`
	// Conflicts counts unmerged entries (a merge or rebase stopped).
	Conflicts int `json:"conflicts,omitempty"`
	// Ahead and Behind count commits relative to the upstream branch (0
	// without one).
	Ahead  int `json:"ahead,omitempty"`
	Behind int `json:"behind,omitempty"`
	// Gone: the branch's upstream no longer exists on the remote (as of
	// the last fetch).
	Gone bool `json:"gone,omitempty"`
	// Unpublished counts, for a branch without an upstream, the commits on
	// no remote branch (an adhoc/<slug> branch before its first push).
	Unpublished int `json:"unpublished,omitempty"`
	// Stale: the last check failed (timed out, or git reported an error),
	// so the other fields are from an earlier check, if any.
	Stale bool `json:"stale,omitempty"`
}

// AgentView states.
const (
	AgentRunning = "running"
	AgentDone    = "done"
)

// AgentView is one subagent of a session's team.
type AgentView struct {
	ID    string `json:"id"`    // agent_id
	Type  string `json:"type"`  // agent_type, e.g. "adhoc:implementer"
	State string `json:"state"` // AgentRunning | AgentDone
	// Since is when the agent started (running) or finished (done); zero
	// when unknown (a stop whose start was never seen).
	Since time.Time `json:"since"`
	// Summary is the finished agent's last message (at most
	// status.MaxAgentMessage bytes, untrusted text); "" while running.
	Summary string `json:"summary,omitempty"`
}

// EventsParams are the session.events parameters (ID resolved as
// IDParams). Limit <= 0 means the daemon default (50).
type EventsParams struct {
	ID    string `json:"id"`
	Limit int    `json:"limit,omitempty"`
}

// EventsResult is the session.events result: the newest Limit events of
// the session, oldest first.
type EventsResult struct {
	Events []EventView `json:"events"`
}

// EventView is one recorded session event (a hook event or a daemon-side
// observation such as a state change).
type EventView struct {
	TS     time.Time `json:"ts"`
	Kind   string    `json:"kind"`   // e.g. hook event name "PermissionRequest"
	Detail string    `json:"detail"` // short human-readable detail, may be ""
}

// PingResult is the daemon.ping result.
type PingResult struct {
	Version string `json:"version"`
	PID     int    `json:"pid"`
}

// NewParams are the session.new parameters. Empty Profile = default
// profile; Trust = the user agreed to trust Cwd (spec §6.3).
type NewParams struct {
	Name    string `json:"name"`
	Cwd     string `json:"cwd"`
	Profile string `json:"profile,omitempty"`
	Trust   bool   `json:"trust,omitempty"`
	// Worktree (v0.6) starts the session in a new isolated git worktree of
	// the repository containing Cwd (<worktree root>/<repo>-<hash>/<slug>,
	// or <repo>/.adhoc/worktrees/<slug> with [worktree] root = "repo", on
	// branch adhoc/<slug>, slug from Name), created from Base ("" = the
	// repository's HEAD).
	Worktree bool   `json:"worktree,omitempty"`
	Base     string `json:"base,omitempty"`
	// Resume (v0.8, `adhoc flow promote`) is an existing claude session
	// id the new session continues (claude --resume <id>) instead of
	// starting a conversation; its transcript must exist, and no other
	// session may already hold it. Not with Worktree.
	Resume string `json:"resume,omitempty"`
}

// NewResult is the session.new result; Worktree and Branch are set when
// the session got a worktree (v0.6).
type NewResult struct {
	ID       string `json:"id"`
	Worktree string `json:"worktree,omitempty"`
	Branch   string `json:"branch,omitempty"`
	// Warning is set when the new session takes adhoc past
	// limits.max_sessions_warn (v0.9); the session is created anyway.
	Warning string `json:"warning,omitempty"`
}

// ErrNoWorktree is what a client reports when a session.new with Worktree
// came back without one: the daemon predates v0.6 (it ignores unknown
// parameters) and started claude in the checkout itself, so the client
// stops that session again.
var ErrNoWorktree = errors.New("the running adhoc daemon is older than this adhoc and cannot create worktree sessions; " +
	"the session it started in the checkout was stopped. Restart the daemon (sessions keep running): " +
	"adhoc restart-daemon")

// NewWorktreeTimeout is how long a client waits for a session.new with
// Worktree: creating the worktree checks out the whole tree, which takes a
// while in a big repository.
const NewWorktreeTimeout = 3 * time.Minute

// IDParams select one session. The daemon resolves ID as an exact session
// id, then an exact name, then an unambiguous id prefix of at least 4
// characters (e.g. Short), so CLI arguments can be passed through unchanged.
// Names win over prefixes so a short name such as "b" or "cafe" is never
// taken for an id prefix.
type IDParams struct {
	ID string `json:"id"`
}

// JumpParams are the session.jump parameters; Index is 1-based.
type JumpParams struct {
	Index int `json:"index"`
}

// RenameParams are the session.rename parameters (ID resolved as IDParams).
type RenameParams struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// PinParams are the session.pin parameters (ID resolved as IDParams).
// Pinned sessions come first in the stable order.
type PinParams struct {
	ID     string `json:"id"`
	Pinned bool   `json:"pinned"`
}

// MoveParams are the session.move parameters (ID resolved as IDParams):
// the session moves Delta places (negative = up) within its group, pinned
// or not, stopping at the group's ends.
type MoveParams struct {
	ID    string `json:"id"`
	Delta int    `json:"delta"`
}

// GridParams are the grid.toggle parameters: the sessions to tile (at most
// 4, resolved as IDParams). Empty IDs toggle: leave the grid, or show the
// daemon's choice (the shown session, then those needing attention, then
// the rest in order). IDs naming exactly the tiled sessions leave the grid;
// other IDs rebuild it with them.
type GridParams struct {
	IDs []string `json:"ids,omitempty"`
}

// MaxGrid is the most sessions the grid view tiles (2x2).
const MaxGrid = 4

// ThemeParams are the ui.theme parameters: a theme name (theme.Names).
type ThemeParams struct {
	Name string `json:"name"`
}

// RecentDirsParams are the session.recentDirs parameters. Limit <= 0
// means DefaultRecentDirs; the daemon caps it at MaxRecentDirs.
type RecentDirsParams struct {
	Limit int `json:"limit,omitempty"`
}

// Limits of session.recentDirs.
const (
	DefaultRecentDirs = 20
	MaxRecentDirs     = 200
)

// RecentDirsResult is the session.recentDirs result, best first.
type RecentDirsResult struct {
	Dirs []RecentDir `json:"dirs"`
}

// RecentDir is one directory sessions ran in (archived ones included).
// Only directories that still exist are listed.
type RecentDir struct {
	Path  string    `json:"path"`  // absolute, cleaned
	Uses  int       `json:"uses"`  // sessions created in it
	Last  time.Time `json:"last"`  // latest activity of any of them
	Score float64   `json:"score"` // frecency: recency-weighted uses
}

// FocusParams are the ui.focus parameters.
type FocusParams struct {
	Target string `json:"target"` // FocusSidebar | FocusSlot | FocusToggle
}

// TmuxEventParams carry a tmux hook (`adhoc hook-tmux died <pane> <status>
// <signal>` -> Kind "died").
type TmuxEventParams struct {
	Kind   string `json:"kind"`
	Pane   string `json:"pane"`
	Status int    `json:"status"`
	Signal int    `json:"signal"`
}

// Handler is implemented by the daemon.
type Handler interface {
	// Handle executes one method. The result is JSON-encoded into
	// Response.Result; an error becomes Response.Error.
	Handle(ctx context.Context, method string, params json.RawMessage) (any, error)
	// Subscribe returns a channel that delivers the current snapshot
	// immediately and then every change (intermediate snapshots may be
	// skipped for slow readers; the latest is never lost), plus a cancel
	// func that releases the subscription. Distinct snapshots must carry
	// distinct non-zero Seqs (the server encodes each Seq once for all
	// subscribers); Seq 0 is never reused from that cache.
	Subscribe() (<-chan Snapshot, func())
}

const (
	maxLineSize = 16 << 20 // largest accepted line (a snapshot with many sessions)
	// writeTimeout bounds one line write. A peer that stops reading for this
	// long is disconnected instead of tying up a goroutine forever.
	writeTimeout      = 10 * time.Second
	shutdownGrace     = 2 * time.Second // in-flight requests may finish after ctx is done
	staleProbeTimeout = 500 * time.Millisecond
)

var errClosed = fmt.Errorf("rpc: connection closed: %w", net.ErrClosed)

// Serve listens on sockPath (removing a stale socket file first, mode 0600)
// and serves h until ctx is done. state.subscribe is handled by Serve itself
// using h.Subscribe; every other method goes to h.Handle.
//
// The parent directory is created with mode 0700 if missing. Serve refuses to
// start when sockPath is not a socket or another server answers on it.
// Requests on one connection run concurrently and receive ctx; a panic in
// Handle becomes an error response. When ctx is done Serve stops accepting,
// lets in-flight requests answer for a short grace period, closes every
// connection, removes the socket and returns nil.
func Serve(ctx context.Context, sockPath string, h Handler) error {
	ln, err := listen(sockPath)
	if err != nil {
		return err
	}
	defer ln.Close()
	stop := context.AfterFunc(ctx, func() { ln.Close() })
	defer stop()

	s := &server{ctx: ctx, h: h, conns: map[*serverConn]struct{}{}}
	var wg sync.WaitGroup
	backoff := 5 * time.Millisecond
	for {
		nc, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				break
			}
			// Transient failures such as EMFILE: back off and retry.
			select {
			case <-time.After(backoff):
			case <-ctx.Done():
			}
			backoff = min(backoff*2, time.Second)
			continue
		}
		backoff = 5 * time.Millisecond
		c := s.add(nc)
		wg.Go(c.serve)
	}
	s.shutdown(&wg)
	return nil
}

// MaxSocketPath is the longest unix socket path Linux accepts (sun_path is
// 108 bytes including the terminating NUL).
const MaxSocketPath = 107

// CheckSocketPath reports a socket path too long to bind or dial, which the
// kernel would otherwise reject with a bare "invalid argument".
func CheckSocketPath(sockPath string) error {
	if len(sockPath) > MaxSocketPath {
		return fmt.Errorf("rpc: socket path %s is %d bytes, longer than the %d-byte unix socket limit; use a shorter ADHOC_HOME or XDG_RUNTIME_DIR",
			sockPath, len(sockPath), MaxSocketPath)
	}
	return nil
}

func listen(sockPath string) (*net.UnixListener, error) {
	if err := CheckSocketPath(sockPath); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(sockPath), 0o700); err != nil {
		return nil, fmt.Errorf("rpc: create socket dir: %w", err)
	}
	if err := removeStale(sockPath); err != nil {
		return nil, err
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: sockPath, Net: "unix"})
	if err != nil {
		return nil, fmt.Errorf("rpc: listen: %w", err)
	}
	if err := os.Chmod(sockPath, 0o600); err != nil {
		ln.Close()
		return nil, fmt.Errorf("rpc: chmod socket: %w", err)
	}
	return ln, nil
}

// removeStale deletes a socket left behind by a dead server. Only a socket
// that actively refuses connections is removed.
func removeStale(sockPath string) error {
	fi, err := os.Lstat(sockPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("rpc: %w", err)
	}
	if fi.Mode().Type() != fs.ModeSocket {
		return fmt.Errorf("rpc: %s exists and is not a socket", sockPath)
	}
	nc, err := net.DialTimeout("unix", sockPath, staleProbeTimeout)
	if err == nil {
		nc.Close()
		return fmt.Errorf("rpc: %s: another server is listening", sockPath)
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		return fmt.Errorf("rpc: probe existing socket: %w", err)
	}
	if err := os.Remove(sockPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("rpc: remove stale socket: %w", err)
	}
	return nil
}

type server struct {
	ctx   context.Context
	h     Handler
	mu    sync.Mutex
	conns map[*serverConn]struct{}

	// pushMu guards the last encoded push line (pushLine): snapshot Seq
	// pushSeq encodes to pushBuf.
	pushMu  sync.Mutex
	pushSeq uint64
	pushBuf []byte
}

func (s *server) add(nc net.Conn) *serverConn {
	c := &serverConn{s: s, nc: nc, done: make(chan struct{})}
	c.peer, c.havePeer = readPeer(nc)
	s.mu.Lock()
	s.conns[c] = struct{}{}
	s.mu.Unlock()
	return c
}

func (s *server) remove(c *serverConn) {
	s.mu.Lock()
	delete(s.conns, c)
	s.mu.Unlock()
}

func (s *server) shutdown(wg *sync.WaitGroup) {
	s.mu.Lock()
	conns := make([]*serverConn, 0, len(s.conns))
	for c := range s.conns {
		conns = append(conns, c)
	}
	s.mu.Unlock()
	// Wake every reader so no new requests are taken; in-flight requests
	// (e.g. daemon.shutdown itself) still get their response written.
	for _, c := range conns {
		c.nc.SetReadDeadline(time.Now())
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(shutdownGrace):
		// A handler is ignoring ctx; drop the connections and leave it.
		for _, c := range conns {
			c.nc.Close()
		}
	}
}

type serverConn struct {
	s        *server
	nc       net.Conn
	wmu      sync.Mutex
	inflight sync.WaitGroup
	done     chan struct{} // closed once the connection is torn down

	subMu      sync.Mutex
	subscribed bool

	// peer is the connecting process (SO_PEERCRED at accept); havePeer is
	// false when it could not be read.
	peer     Peer
	havePeer bool
}

func (c *serverConn) serve() {
	defer c.s.remove(c)
	sc := bufio.NewScanner(c.nc)
	sc.Buffer(make([]byte, 0, 64<<10), maxLineSize)
	for sc.Scan() {
		line := sc.Bytes()
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var req Request
		if err := json.Unmarshal(line, &req); err != nil {
			c.write(Response{Error: "rpc: malformed request: " + err.Error()})
			continue
		}
		c.inflight.Go(func() { c.handle(req) })
	}
	c.inflight.Wait()
	close(c.done)
	c.nc.Close()
}

func (c *serverConn) handle(req Request) {
	resp := Response{ID: req.ID}
	switch req.Method {
	case "":
		resp.Error = "rpc: missing method"
	case MethodStateSubscribe:
		err := c.subscribe(req.ID)
		if err == nil {
			return // subscribe wrote the response before the first push
		}
		resp.Error = err.Error()
	default:
		res, err := c.call(req)
		if err != nil {
			resp.Error = err.Error()
			if resp.Error == "" {
				resp.Error = "rpc: " + req.Method + " failed"
			}
		} else {
			resp.Result = res
		}
	}
	c.write(resp)
}

func (c *serverConn) call(req Request) (raw json.RawMessage, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("rpc: %s panicked: %v", req.Method, r)
		}
	}()
	ctx := c.s.ctx
	if c.havePeer {
		ctx = WithPeer(ctx, c.peer)
	}
	res, err := c.s.h.Handle(ctx, req.Method, req.Params)
	if err != nil {
		return nil, err
	}
	if res == nil {
		return nil, nil
	}
	raw, err = json.Marshal(res)
	if err != nil {
		return nil, fmt.Errorf("rpc: encode %s result: %w", req.Method, err)
	}
	return raw, nil
}

// subscribe registers with the handler and streams snapshots to the peer.
// The handler's channel is drained continuously into a single "latest" slot,
// so a slow peer never backs up the daemon: intermediate snapshots are
// dropped and the newest one is always written next.
func (c *serverConn) subscribe(id int64) error {
	c.subMu.Lock()
	if c.subscribed {
		c.subMu.Unlock()
		return errors.New("rpc: already subscribed")
	}
	c.subscribed = true
	c.subMu.Unlock()

	ch, cancel := c.s.h.Subscribe()
	var (
		mu     sync.Mutex
		latest Snapshot
		have   bool
		ended  bool
	)
	notify := make(chan struct{}, 1)
	go func() {
		for {
			select {
			case snap, ok := <-ch:
				mu.Lock()
				if ok {
					latest, have = snap, true
				} else {
					ended = true
				}
				mu.Unlock()
				select {
				case notify <- struct{}{}:
				default:
				}
				if !ok {
					return
				}
			case <-c.done:
				return
			}
		}
	}()

	// The response goes out before any push so the client sees them in order.
	c.write(Response{ID: id})
	go func() {
		defer cancel()
		for {
			select {
			case <-notify:
			case <-c.done:
				return
			}
			mu.Lock()
			snap, ok, end := latest, have, ended
			have = false
			mu.Unlock()
			if ok {
				line, err := c.s.pushLine(&snap)
				if err == nil {
					err = c.writeLine(line)
				}
				if err != nil {
					return
				}
			}
			if end {
				// The handler ended the subscription; closing the
				// connection tells the client its stream is over.
				c.nc.Close()
				return
			}
		}
	}()
	return nil
}

// write sends one line. A failed or timed-out write leaves the stream in an
// unknown state, so the connection is closed.
func (c *serverConn) write(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.writeLine(append(b, '\n'))
}

// pushLine is the encoded push line of snap. Every subscriber is sent the
// same snapshot, so it is encoded once per Seq and the bytes shared; Seq 0
// (nothing published yet) is encoded every time.
func (s *server) pushLine(snap *Snapshot) ([]byte, error) {
	encode := func() ([]byte, error) {
		b, err := json.Marshal(Push{Event: EventSnapshot, Snapshot: snap})
		return append(b, '\n'), err
	}
	if snap.Seq == 0 {
		return encode()
	}
	s.pushMu.Lock()
	defer s.pushMu.Unlock()
	if s.pushBuf != nil && s.pushSeq == snap.Seq {
		return s.pushBuf, nil
	}
	b, err := encode()
	if err != nil {
		return nil, err
	}
	s.pushSeq, s.pushBuf = snap.Seq, b
	return b, nil
}

// writeLine sends b, one complete line (it is not modified).
func (c *serverConn) writeLine(b []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	c.nc.SetWriteDeadline(time.Now().Add(writeTimeout))
	if _, err := c.nc.Write(b); err != nil {
		c.nc.Close()
		return err
	}
	return nil
}

// Client is a connection to the daemon. Call and Subscribe may be used
// concurrently on the same Client.
type Client struct {
	conn   net.Conn
	path   string
	nextID atomic.Int64
	wmu    sync.Mutex

	mu         sync.Mutex
	pending    map[int64]chan Response
	subscribed bool
	latest     *Snapshot     // newest pushed snapshot not yet handed out
	notify     chan struct{} // cap 1; signalled when latest is set
	readErr    error         // why the read loop ended (valid after done)

	done      chan struct{} // closed when the read loop ends
	closeOnce sync.Once
	closeErr  error
}

// Dial connects to sockPath, failing after timeout.
func Dial(sockPath string, timeout time.Duration) (*Client, error) {
	if err := CheckSocketPath(sockPath); err != nil {
		return nil, err
	}
	nc, err := net.DialTimeout("unix", sockPath, timeout)
	if err != nil {
		return nil, fmt.Errorf("rpc: dial %s: %w", sockPath, err)
	}
	c := &Client{
		conn:    nc,
		path:    sockPath,
		pending: map[int64]chan Response{},
		notify:  make(chan struct{}, 1),
		done:    make(chan struct{}),
	}
	go c.readLoop()
	return c, nil
}

// Path returns the socket path the Client was dialed with (used to redial).
func (c *Client) Path() string {
	return c.path
}

// incoming is the union of Response and Push as seen on the wire.
type incoming struct {
	ID       int64           `json:"id"`
	Result   json.RawMessage `json:"result"`
	Error    string          `json:"error"`
	Event    string          `json:"event"`
	Snapshot *Snapshot       `json:"snapshot"`
}

func (c *Client) readLoop() {
	sc := bufio.NewScanner(c.conn)
	sc.Buffer(make([]byte, 0, 64<<10), maxLineSize)
	var err error
	for sc.Scan() {
		var m incoming
		if err = json.Unmarshal(sc.Bytes(), &m); err != nil {
			err = fmt.Errorf("malformed message: %w", err)
			break
		}
		if m.Event != "" {
			// Unknown events are ignored for forward compatibility.
			if m.Event == EventSnapshot && m.Snapshot != nil {
				c.mu.Lock()
				c.latest = m.Snapshot
				c.mu.Unlock()
				select {
				case c.notify <- struct{}{}:
				default:
				}
			}
			continue
		}
		c.mu.Lock()
		ch := c.pending[m.ID]
		delete(c.pending, m.ID)
		c.mu.Unlock()
		if ch != nil {
			ch <- Response{ID: m.ID, Result: m.Result, Error: m.Error}
		}
	}
	if err == nil {
		err = sc.Err()
	}
	c.mu.Lock()
	c.readErr = err
	c.mu.Unlock()
	close(c.done)
	c.conn.Close()
}

func (c *Client) closedErr() error {
	c.mu.Lock()
	err := c.readErr
	c.mu.Unlock()
	if err == nil || errors.Is(err, net.ErrClosed) {
		return errClosed
	}
	return fmt.Errorf("rpc: connection closed: %v: %w", err, net.ErrClosed)
}

// Call sends method with params (nil = no params) and decodes the result
// into result (nil = discard). A Response.Error is returned as an error.
// Errors caused by a lost connection satisfy errors.Is(err, net.ErrClosed).
func (c *Client) Call(ctx context.Context, method string, params, result any) error {
	req := Request{ID: c.nextID.Add(1), Method: method}
	if params != nil {
		raw, err := json.Marshal(params)
		if err != nil {
			return fmt.Errorf("rpc: encode %s params: %w", method, err)
		}
		req.Params = raw
	}
	line, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("rpc: encode %s request: %w", method, err)
	}
	line = append(line, '\n')

	ch := make(chan Response, 1)
	c.mu.Lock()
	select {
	case <-c.done:
		c.mu.Unlock()
		return c.closedErr()
	default:
	}
	c.pending[req.ID] = ch
	c.mu.Unlock()

	if err := c.write(ctx, line); err != nil {
		c.forget(req.ID)
		return err
	}
	select {
	case resp := <-ch:
		return decodeResult(method, resp, result)
	case <-ctx.Done():
		c.forget(req.ID)
		return ctx.Err()
	case <-c.done:
		select {
		case resp := <-ch:
			return decodeResult(method, resp, result)
		default:
			return c.closedErr()
		}
	}
}

func decodeResult(method string, resp Response, result any) error {
	if resp.Error != "" {
		return errors.New(resp.Error)
	}
	if result == nil || len(resp.Result) == 0 {
		return nil
	}
	if err := json.Unmarshal(resp.Result, result); err != nil {
		return fmt.Errorf("rpc: decode %s result: %w", method, err)
	}
	return nil
}

func (c *Client) forget(id int64) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

// write sends one line. A partial write would corrupt the stream, so any
// write error closes the connection.
func (c *Client) write(ctx context.Context, line []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	deadline := time.Now().Add(writeTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	c.conn.SetWriteDeadline(deadline)
	if _, err := c.conn.Write(line); err != nil {
		c.conn.Close()
		select {
		case <-c.done:
			return c.closedErr()
		default:
			return fmt.Errorf("rpc: write: %w", err)
		}
	}
	return nil
}

// Subscribe issues state.subscribe and returns the snapshot stream. It may
// be called at most once per Client; the channel is closed when the
// connection drops, ctx is done or the Client is closed.
//
// A reader that falls behind skips intermediate snapshots but always
// receives the newest one, and never stalls Call on the same Client.
func (c *Client) Subscribe(ctx context.Context) (<-chan Snapshot, error) {
	c.mu.Lock()
	if c.subscribed {
		c.mu.Unlock()
		return nil, errors.New("rpc: already subscribed")
	}
	c.subscribed = true
	c.mu.Unlock()

	if err := c.Call(ctx, MethodStateSubscribe, nil, nil); err != nil {
		return nil, err
	}
	out := make(chan Snapshot)
	go func() {
		defer close(out)
		for {
			select {
			case <-c.notify:
			case <-ctx.Done():
				return
			case <-c.done:
				return
			}
			snap, ok := c.takeLatest()
			for ok {
				select {
				case out <- snap:
					ok = false
				case <-c.notify:
					// A newer snapshot replaced the one being held.
					if newer, have := c.takeLatest(); have {
						snap = newer
					}
				case <-ctx.Done():
					return
				case <-c.done:
					return
				}
			}
		}
	}()
	return out, nil
}

func (c *Client) takeLatest() (Snapshot, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.latest == nil {
		return Snapshot{}, false
	}
	s := *c.latest
	c.latest = nil
	return s, true
}

// Close closes the connection.
func (c *Client) Close() error {
	c.closeOnce.Do(func() { c.closeErr = c.conn.Close() })
	return c.closeErr
}
