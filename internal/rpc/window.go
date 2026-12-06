package rpc

import (
	"time"

	"github.com/ChahwanSong/adhoc/internal/guardwin"
)

// v0.11 methods: the maintenance window (guardwin). There is no method a
// session's claude can use to open one: prepare and open check that the
// caller is adhoc's own popup (peer credentials, process tree, terminal)
// and need a nonce from prepare; check only reports coverage to the guard
// hook of the session's own claude.
const (
	// MethodGuardWindowCheck (GuardWindowCheckParams ->
	// GuardWindowCheckResult): the guard hook asks whether a window covers
	// an ask. The daemon answers without its lock, within the hook's
	// ContextTimeout.
	MethodGuardWindowCheck = "guard.window.check"
	// MethodGuardWindowPrepare (GuardWindowPrepareParams ->
	// GuardWindowPrepare): the popup's first call; it returns the
	// session's details and a one-time nonce for open.
	MethodGuardWindowPrepare = "guard.window.prepare"
	// MethodGuardWindowOpen (GuardWindowOpenParams -> WindowView): the
	// popup opens (or replaces) the window after the user typed the code.
	MethodGuardWindowOpen = "guard.window.open"
	// MethodGuardWindowClose (GuardWindowCloseParams ->
	// GuardWindowCloseResult): anyone may close; closing only removes.
	MethodGuardWindowClose = "guard.window.close"
	// MethodGuardWindowStatus (no params -> GuardWindowStatus): the open
	// windows.
	MethodGuardWindowStatus = "guard.window.status"
)

// GuardWindowCheckParams are what the guard hook knows about an ask.
type GuardWindowCheckParams struct {
	SID            string         `json:"sid"`
	ClaudePID      int            `json:"claude_pid"`
	AgentID        string         `json:"agent_id,omitempty"`
	AgentType      string         `json:"agent_type,omitempty"`
	PermissionMode string         `json:"permission_mode,omitempty"`
	ModeKnown      bool           `json:"mode_known"`
	ToolUseID      string         `json:"tool_use_id,omitempty"`
	Refs           []guardwin.Ref `json:"refs"`
	Summary        string         `json:"summary,omitempty"`
}

// GuardWindowCheckResult: Covered with the window's hosts (the hook checks
// the refs against them again) and whether the window includes subagent
// commands (the hook leaves a call with agent_id uncovered unless it
// does); Logged when the daemon recorded the ask or the skip, so the hook
// does not spool a GuardAsk too.
type GuardWindowCheckResult struct {
	Covered   bool     `json:"covered"`
	Hosts     []string `json:"hosts,omitempty"`
	Subagents bool     `json:"subagents,omitempty"`
	Logged    bool     `json:"logged"`
}

// GuardWindowPrepareParams name the session (an id, prefix or name; "" =
// the shown session). Peek asks only for the session, its open window
// and why a window cannot be opened: no nonce, so it does not count
// toward the daemon's limit on open attempts (the popup peeks first, and
// asks for a nonce only when it shows the form).
type GuardWindowPrepareParams struct {
	SID  string `json:"sid"`
	Peek bool   `json:"peek,omitempty"`
}

// GuardWindowSession is the session a popup is about.
type GuardWindowSession struct {
	ID            string `json:"id"`
	Short         string `json:"short"`
	Name          string `json:"name"`
	Cwd           string `json:"cwd"`
	Kind          string `json:"kind,omitempty"`
	ClaudeRunning bool   `json:"claude_running"`
}

// GuardWindowHost is one inventory host in the popup. Ineligible hosts
// (critical, sharing a critical host's address, wildcard aliases) are
// shown but cannot be ticked; Why says why.
type GuardWindowHost struct {
	Name     string `json:"name"`
	Group    string `json:"group,omitempty"`
	Risk     string `json:"risk,omitempty"`
	Eligible bool   `json:"eligible"`
	Why      string `json:"why,omitempty"`
}

// GuardWindowPrepare is the prepare result. Refusal, when set, is why no
// window can be opened (the rest may be empty; Open is still set when a
// window is open, so the popup can close it).
type GuardWindowPrepare struct {
	Nonce      string             `json:"nonce,omitempty"`
	Session    GuardWindowSession `json:"session"`
	Mode       string             `json:"mode,omitempty"`
	ModeSeen   bool               `json:"mode_seen"`
	NoPrompt   bool               `json:"no_prompt"`
	Hosts      []GuardWindowHost  `json:"hosts,omitempty"`
	Durations  []int64            `json:"durations_sec,omitempty"`
	DefaultSec int64              `json:"default_sec,omitempty"`
	// MaxSec is the longest window this session may get now (a custom
	// duration is checked against it; the daemon checks again).
	MaxSec int64 `json:"max_sec,omitempty"`
	// CoverAll: every dangerous pattern except the never list is covered
	// (Coverable is then empty); otherwise Coverable lists the names.
	CoverAll   bool        `json:"cover_all,omitempty"`
	Coverable  []string    `json:"coverable,omitempty"`
	NeverShort []string    `json:"never_short,omitempty"`
	Open       *WindowView `json:"open,omitempty"`
	Refusal    string      `json:"refusal,omitempty"`
}

// GuardWindowOpenParams open a window with the nonce prepare returned.
// Subagents: the window also covers the session's subagent commands
// (calls that carry agent_id); off by default.
type GuardWindowOpenParams struct {
	Nonce       string   `json:"nonce"`
	SID         string   `json:"sid"`
	Hosts       []string `json:"hosts"`
	DurationSec int64    `json:"duration_sec"`
	Subagents   bool     `json:"subagents,omitempty"`
}

// GuardWindowCloseParams close the window of SID ("" = the shown
// session), or every window.
type GuardWindowCloseParams struct {
	SID string `json:"sid,omitempty"`
	All bool   `json:"all,omitempty"`
}

// GuardWindowCloseResult names the sessions whose window was closed.
type GuardWindowCloseResult struct {
	Closed []string `json:"closed"`
}

// GuardWindowStatus lists the open windows.
type GuardWindowStatus struct {
	Windows []WindowView `json:"windows"`
}

// WindowView is an open maintenance window. Until is the effective wall
// deadline ([guard.window] no_prompt_max applied while Claude cannot
// prompt), so a UI can count down by itself.
type WindowView struct {
	SID      string    `json:"sid"`
	Name     string    `json:"name"`
	Hosts    []string  `json:"hosts"`
	OpenedAt time.Time `json:"opened_at"`
	Until    time.Time `json:"until"`
	NoPrompt bool      `json:"no_prompt,omitempty"`
	// CappedMode is the mode the window was opened in when Claude could
	// not prompt then ("unknown" included) but can now: the no_prompt_max
	// cap opened with it still applies (only when it is below the
	// window's duration).
	CappedMode string `json:"capped_mode,omitempty"`
	Mode       string `json:"mode,omitempty"`
	Skipped    int    `json:"skipped,omitempty"`
	// Subagents: the window also covers the session's subagent commands.
	Subagents bool `json:"subagents,omitempty"`
}

// Left is how long w stays open at now (0 when past Until).
func (w WindowView) Left(now time.Time) time.Duration {
	return max(w.Until.Sub(now), 0)
}
