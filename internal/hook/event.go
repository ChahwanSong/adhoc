// Package hook implements `adhoc hook <Event>`, the command every Claude
// Code hook registered by the embedded adhoc plugin runs (spec §6.4,
// plan v0.2 Task 2). It turns the hook's stdin payload into a compact Event
// and forwards it to the daemon (rpc method hook.ingest), falling back to an
// append-only spool file when the daemon does not answer.
//
// The package must stay cheap to start: it never opens SQLite. The status
// path never loads the config file; the remote host guard (guard.go, the
// synchronous `adhoc hook PreToolUse guard`, v0.7) reads the small
// <StateDir>/hosts-cache.json and parses the inventory sources and the
// config file only when that cache is stale.
package hook

import (
	"encoding/json"
	"strings"
	"time"
)

// Hook event names (Claude Code hook_event_name values). Only the names in
// plugin.Events are registered by the adhoc plugin; Parse accepts any name.
const (
	SessionStart       = "SessionStart"
	UserPromptSubmit   = "UserPromptSubmit"
	PreToolUse         = "PreToolUse"
	PermissionRequest  = "PermissionRequest"
	PostToolUse        = "PostToolUse"
	PostToolUseFailure = "PostToolUseFailure"
	Notification       = "Notification"
	SubagentStart      = "SubagentStart"
	SubagentStop       = "SubagentStop"
	Stop               = "Stop"
	StopFailure        = "StopFailure"
	PreCompact         = "PreCompact"
	PostCompact        = "PostCompact"
	SessionEnd         = "SessionEnd"
)

// GuardAsk is not a Claude Code hook: the guard (`adhoc hook PreToolUse
// guard`) spools one after it asks in an interactive session, and the
// daemon records it as a guard-ask event (v0.11). Message holds
// remote.AskSummary.
const GuardAsk = "GuardAsk"

// Notification notification_type values that drive status.
const (
	NotifyPermissionPrompt = "permission_prompt"
	NotifyIdlePrompt       = "idle_prompt"
)

// SessionStart source values. A SessionStart with SourceClear carries the
// new claude session id after /clear; the daemon re-keys the adhoc session
// to it (spec §6.3).
const (
	SourceStartup = "startup"
	SourceResume  = "resume"
	SourceClear   = "clear"
	SourceCompact = "compact"
)

// SessionEnd reason values (docs/research/spikes/plugin.md): /exit gives
// ReasonPromptInputExit, a signal (SIGHUP from tmux kill-server, a reboot)
// gives ReasonOther, /clear gives SourceClear.
const (
	ReasonPromptInputExit = "prompt_input_exit"
	ReasonLogout          = "logout"
	ReasonOther           = "other"
)

// PreCompact trigger values. An auto compaction happens inside a turn, which
// goes on after the compacted SessionStart.
const (
	TriggerManual = "manual"
	TriggerAuto   = "auto"
)

// TaskNotificationPrefix starts the prompt of an automatic turn claude
// takes when a background task reports back; such a UserPromptSubmit is not
// a user prompt (the session is still working).
const TaskNotificationPrefix = "<task-notification>"

// Size limits applied by Parse and AppendSpool.
const (
	MaxLastMessage = 2000     // bytes kept of last_assistant_message
	MaxPromptHead  = 200      // bytes kept of prompt
	MaxSpoolLine   = 64 << 10 // longest spool line in bytes, newline included
	// MaxSpoolSize caps the spool file: while it is this large, AppendSpool
	// drops events (the daemon has been unreachable for a long time and a
	// full replay would be stale anyway).
	MaxSpoolSize = 8 << 20
	// MaxField caps the id, path and name fields of an Event (Clip).
	MaxField = 4096
)

// BusyAnswer is the error text hook.ingest answers with when the daemon
// cannot take the event (queue full, shutting down). Unlike other error
// answers it makes `adhoc hook` spool the event for a later replay.
const BusyAnswer = "hook.ingest: daemon busy, spool the event"

// Environment variables read by Parse and Run.
const (
	EnvSID   = "ADHOC_SID"        // adhoc session id exported to every session pane
	EnvPane  = "TMUX_PANE"        // tmux pane id of the session ("%N")
	EnvDebug = "ADHOC_HOOK_DEBUG" // "1" = keep the raw payload in Event.Raw
)

// DialTimeout bounds the RPC dial in Run; past it the event is spooled.
const DialTimeout = 200 * time.Millisecond

// Event is the compact form of one hook invocation. It is both the params
// of the rpc method hook.ingest and one JSON line of the spool file.
//
// Fields an event's payload does not carry are left empty. JSON names are
// snake_case and empty fields are omitted to keep spool lines small.
type Event struct {
	// Event is the hook event name (one of the constants above, or any
	// other hook_event_name).
	Event string `json:"event"`
	// TS is when the hook process started, in Unix nanoseconds. Async hooks
	// can arrive out of order; consumers order events by TS.
	TS int64 `json:"ts"`
	// SID is $ADHOC_SID ("" when the hook runs outside an adhoc pane).
	SID string `json:"sid,omitempty"`
	// Pane is $TMUX_PANE ("%N"), used to map the event when SID is empty.
	Pane string `json:"pane,omitempty"`
	// ClaudePID is the pid of the claude process that ran the hook (the
	// hook's parent), 0 when unknown.
	ClaudePID int `json:"claude_pid,omitempty"`

	SessionID        string `json:"session_id,omitempty"`        // claude session id (session_id)
	TranscriptPath   string `json:"transcript_path,omitempty"`   // transcript_path
	Cwd              string `json:"cwd,omitempty"`               // cwd
	ToolName         string `json:"tool_name,omitempty"`         // tool_name: PreToolUse, PostToolUse(Failure), PermissionRequest
	NotificationType string `json:"notification_type,omitempty"` // notification_type: Notification
	Message          string `json:"message,omitempty"`           // message: Notification
	AgentID          string `json:"agent_id,omitempty"`          // agent_id: SubagentStart/Stop
	AgentType        string `json:"agent_type,omitempty"`        // agent_type; "" on SubagentStop = claude-internal agent
	// PermissionMode is Claude Code's permission_mode ("" when the
	// payload has none).
	PermissionMode string `json:"permission_mode,omitempty"`
	// FilePath is tool_input.file_path of a Write, Edit or MultiEdit call
	// (PreToolUse, PostToolUse, PostToolUseFailure, PermissionRequest;
	// v0.9: the daemon registers the HTML reports a session writes), ""
	// for other tools.
	FilePath string `json:"file_path,omitempty"`
	// LastMessage is last_assistant_message (Stop, StopFailure,
	// SubagentStop), truncated to MaxLastMessage bytes on a rune boundary.
	LastMessage string `json:"last_message,omitempty"`
	// PromptHead is the start of prompt (UserPromptSubmit), truncated to
	// MaxPromptHead bytes on a rune boundary.
	PromptHead string `json:"prompt_head,omitempty"`
	Reason     string `json:"reason,omitempty"`  // reason: SessionEnd ("prompt_input_exit", "clear", "other", ...)
	Source     string `json:"source,omitempty"`  // source: SessionStart (SourceStartup, SourceClear, ...)
	Trigger    string `json:"trigger,omitempty"` // trigger: PreCompact (TriggerManual, TriggerAuto)
	Error      string `json:"error,omitempty"`   // error: StopFailure, PostToolUseFailure
	// BackgroundTasks is the number of running subagents in
	// background_tasks (Stop, SubagentStop): entries of another type (e.g.
	// a background shell, which claude does not wait for) or status are
	// not counted. On Stop, > 0 means subagents keep running and claude
	// will take an automatic turn when they report back.
	BackgroundTasks int `json:"background_tasks,omitempty"`
	// HasBackgroundTasks reports whether the payload carried
	// background_tasks at all (a missing field says nothing about the
	// subagents still running).
	HasBackgroundTasks bool `json:"has_background_tasks,omitempty"`
	// Raw is the full stdin payload, kept only when ADHOC_HOOK_DEBUG=1.
	Raw json.RawMessage `json:"raw,omitempty"`
}

// Clip enforces the size limits Parse applies (LastMessage, Message and
// Error at most MaxLastMessage bytes, PromptHead MaxPromptHead, other text
// fields MaxField, Raw at most MaxSpoolLine) on a rune boundary. The daemon
// applies it to events it receives, which need not come from Parse.
func (e Event) Clip() Event {
	e.LastMessage = truncate(e.LastMessage, MaxLastMessage)
	e.Message = truncate(e.Message, MaxLastMessage)
	e.Error = truncate(e.Error, MaxLastMessage)
	e.PromptHead = truncate(e.PromptHead, MaxPromptHead)
	for _, f := range []*string{&e.Event, &e.SID, &e.Pane, &e.SessionID, &e.TranscriptPath, &e.Cwd,
		&e.ToolName, &e.FilePath, &e.NotificationType, &e.AgentID, &e.AgentType, &e.PermissionMode, &e.Reason, &e.Source, &e.Trigger} {
		*f = truncate(*f, MaxField)
	}
	if len(e.Raw) > MaxSpoolLine {
		e.Raw = nil
	}
	return e
}

// Time returns TS as a time.Time.
func (e Event) Time() time.Time {
	return time.Unix(0, e.TS)
}

// IsAutomaticTurn reports whether e is a UserPromptSubmit that claude
// generated for a finished background task rather than a user prompt.
func (e Event) IsAutomaticTurn() bool {
	return e.Event == UserPromptSubmit && strings.HasPrefix(e.PromptHead, TaskNotificationPrefix)
}
