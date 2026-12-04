package hook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/ChahwanSong/adhoc/internal/paths"
	"github.com/ChahwanSong/adhoc/internal/rpc"
)

const (
	// callTimeout bounds the hook.ingest round trip of an async hook after
	// a successful dial. Sync hooks (SessionStart, UserPromptSubmit) use
	// one rpc.ContextTimeout deadline for everything instead (deliverSync),
	// since claude waits for them.
	callTimeout = 300 * time.Millisecond
	// maxStdin is the largest payload Parse sees; the rest is drained and
	// discarded (a PostToolUse tool_response can be huge). A cut payload
	// is malformed JSON, so the event is still forwarded with its env
	// fields only.
	maxStdin = 16 << 20
)

// payload is the subset of the hook stdin JSON adhoc keeps.
type payload struct {
	HookEventName        string          `json:"hook_event_name"`
	SessionID            string          `json:"session_id"`
	TranscriptPath       string          `json:"transcript_path"`
	Cwd                  string          `json:"cwd"`
	ToolName             string          `json:"tool_name"`
	ToolInput            json.RawMessage `json:"tool_input"`
	NotificationType     string          `json:"notification_type"`
	Message              string          `json:"message"`
	AgentID              string          `json:"agent_id"`
	AgentType            string          `json:"agent_type"`
	PermissionMode       string          `json:"permission_mode"`
	LastAssistantMessage string          `json:"last_assistant_message"`
	Prompt               string          `json:"prompt"`
	Reason               string          `json:"reason"`
	Source               string          `json:"source"`
	Trigger              string          `json:"trigger"`
	Error                json.RawMessage `json:"error"`
	BackgroundTasks      json.RawMessage `json:"background_tasks"`
}

// Parse builds the Event for one hook invocation from its stdin payload.
// getenv supplies EnvSID, EnvPane and EnvDebug; ppid is the hook's parent
// pid (claude) and becomes ClaudePID; now becomes TS. eventName (the
// command-line argument) wins over hook_event_name in the payload.
// LastMessage and PromptHead are truncated on a rune boundary.
//
// Message and Error (a failed tool's output can be long) are capped at
// MaxLastMessage bytes the same way. A non-string error is kept as compact
// JSON. A field of an unexpected JSON type is skipped without failing.
//
// An empty or malformed payload is an error; the returned Event still
// carries Event, TS, SID, Pane and ClaudePID so the caller may forward it.
func Parse(eventName string, stdin []byte, getenv func(string) string, ppid int, now time.Time) (Event, error) {
	ev := Event{
		Event:     eventName,
		TS:        now.UnixNano(),
		SID:       getenv(EnvSID),
		Pane:      getenv(EnvPane),
		ClaudePID: claudePID(ppid, getenv),
	}
	data := bytes.TrimSpace(stdin)
	if len(data) == 0 {
		return ev, errors.New("hook: empty payload")
	}
	var p payload
	if err := json.Unmarshal(data, &p); err != nil {
		var te *json.UnmarshalTypeError
		if !errors.As(err, &te) {
			return ev, err
		}
		// A type mismatch leaves the other fields decoded.
	}
	if ev.Event == "" {
		ev.Event = p.HookEventName
	}
	ev.SessionID = p.SessionID
	ev.TranscriptPath = p.TranscriptPath
	ev.Cwd = p.Cwd
	ev.ToolName = p.ToolName
	ev.FilePath = toolFilePath(p.ToolName, p.ToolInput)
	ev.NotificationType = p.NotificationType
	ev.Message = p.Message
	ev.AgentID = p.AgentID
	ev.AgentType = p.AgentType
	ev.PermissionMode = p.PermissionMode
	ev.LastMessage = p.LastAssistantMessage
	ev.PromptHead = p.Prompt
	ev.Reason = p.Reason
	ev.Source = p.Source
	ev.Trigger = p.Trigger
	ev.Error = rawText(p.Error)
	ev.BackgroundTasks = count(p.BackgroundTasks)
	ev.HasBackgroundTasks = len(bytes.TrimSpace(p.BackgroundTasks)) > 0 && string(bytes.TrimSpace(p.BackgroundTasks)) != "null"
	if getenv(EnvDebug) == "1" {
		var buf bytes.Buffer
		if json.Compact(&buf, data) == nil {
			ev.Raw = buf.Bytes()
		}
	}
	return ev.Clip(), nil
}

// fileTools are the tools whose tool_input.file_path Parse keeps
// (Event.FilePath).
var fileTools = map[string]bool{"Write": true, "Edit": true, "MultiEdit": true}

// toolFilePath is tool_input.file_path of a file-writing tool call, ""
// for other tools, a malformed input or a non-string file_path. Only that
// field is decoded (a Write's content can be large); a path longer than
// MaxField is dropped rather than cut.
func toolFilePath(tool string, input json.RawMessage) string {
	if !fileTools[tool] || len(input) == 0 {
		return ""
	}
	var in struct {
		FilePath json.RawMessage `json:"file_path"`
	}
	if json.Unmarshal(input, &in) != nil || len(in.FilePath) == 0 {
		return ""
	}
	var path string
	if json.Unmarshal(in.FilePath, &path) != nil || len(path) > MaxField || strings.ContainsRune(path, 0) {
		return ""
	}
	return path
}

// claudePID is the hook's parent (claude runs exec-form hooks directly),
// falling back to $CLAUDE_PID when the parent is unknown or init (the hook
// was reparented because claude already exited).
func claudePID(ppid int, getenv func(string) string) int {
	if ppid > 1 {
		return ppid
	}
	if n, err := strconv.Atoi(getenv("CLAUDE_PID")); err == nil && n > 1 {
		return n
	}
	return 0
}

// truncate cuts s to at most n bytes without splitting a UTF-8 sequence.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	i := n
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i]
}

// rawText returns a JSON string's value, or other JSON compacted, or "" for
// absent/null.
func rawText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var buf bytes.Buffer
	if json.Compact(&buf, raw) != nil {
		return ""
	}
	return buf.String()
}

// count is the number of subagents in background_tasks: the entries of a
// JSON array or object whose "type" is "subagent" or absent (any status: a
// finished subagent whose report is still pending also brings an automatic
// turn), or the value of a JSON number; anything else counts 0. Other task
// types, e.g. a background shell (run_in_background) that may run for
// hours, are not counted: claude does not take a turn for them, so a Stop
// that leaves one running ends the turn.
func count(raw json.RawMessage) int {
	if len(raw) == 0 {
		return 0
	}
	var arr []json.RawMessage
	if json.Unmarshal(raw, &arr) == nil {
		return countTasks(arr)
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) == nil {
		vals := make([]json.RawMessage, 0, len(obj))
		for _, v := range obj {
			vals = append(vals, v)
		}
		return countTasks(vals)
	}
	var n int
	if json.Unmarshal(raw, &n) == nil && n > 0 {
		return n
	}
	return 0
}

// countTasks counts the background task entries that are subagents (see
// count). An entry that is not an object (e.g. a bare id) is counted.
func countTasks(entries []json.RawMessage) int {
	n := 0
	for _, raw := range entries {
		var t struct {
			Type *string `json:"type"`
		}
		if json.Unmarshal(raw, &t) != nil || t.Type == nil || *t.Type == "subagent" {
			n++
		}
	}
	return n
}

// Run is the `adhoc hook <Event>` entry point; args are the arguments after
// "hook" (args[0] is the event name). It reads stdin, sends the Event to the
// daemon (rpc method hook.ingest, dial timeout DialTimeout) and appends it
// to the spool file when that fails. Paths come from getenv only
// (paths.Resolve); config and SQLite are never touched.
//
// The event is spooled only when the daemon could not be reached, did not
// answer in time or answered BusyAnswer; any other error answer (e.g. a
// daemon that predates hook.ingest) means the daemon saw the event, so it
// is dropped rather than replayed.
//
// The sync hooks (SessionStart, UserPromptSubmit; claude waits for them)
// also ask the daemon for additionalContext (rpc method session.context,
// v0.5: the orchestration protocol of an orchestrated session) on the same
// connection, concurrently with hook.ingest, and print it as the hook JSON
// output (writeContext). Dial and both calls share one rpc.ContextTimeout
// deadline from the hook's start, so a slow or hung daemon delays the
// user's prompt by at most that; the context is then dropped and the
// event spooled. An automatic turn (a <task-notification> prompt) never
// asks for context.
//
// `adhoc hook PreToolUse guard` (GuardArg, the synchronous Bash guard) is
// handled by runGuard instead: it checks the command against the remote
// host guard and prints a permission decision, without contacting the
// daemon (the asynchronous `adhoc hook PreToolUse` reports the event).
//
// Run always returns 0 and writes nothing to stdout except one valid hook
// JSON object (only from a sync hook that got context, or a guard ask or
// deny), so a hook can never disturb claude.
func Run(args []string, stdin io.Reader, stdout io.Writer, getenv func(string) string) (code int) {
	now := time.Now()
	defer func() {
		if recover() != nil {
			code = 0
		}
	}()
	var name string
	if len(args) > 0 {
		name = args[0]
	}
	var data []byte
	if stdin != nil {
		data, _ = io.ReadAll(io.LimitReader(stdin, maxStdin))
		// Drain the rest so claude never sees EPIPE on a huge payload.
		_, _ = io.Copy(io.Discard, stdin)
	}
	if name == PreToolUse && len(args) > 1 && args[1] == GuardArg {
		runGuard(data, stdout, getenv, now)
		return 0
	}
	ev, _ := Parse(name, data, getenv, os.Getppid(), now)
	if ev.Event == "" {
		return 0
	}
	p, err := paths.Resolve(getenv)
	if err != nil {
		return 0
	}
	if IsSync(ev.Event) {
		delivered, extra := deliverSync(p.CtlSocket, ev, now.Add(rpc.ContextTimeout))
		if extra != "" {
			writeContext(stdout, ev.Event, extra)
		}
		if !delivered {
			_ = AppendSpool(p.SpoolFile, ev)
		}
		return 0
	}
	if !deliver(p.CtlSocket, ev) {
		_ = AppendSpool(p.SpoolFile, ev)
	}
	return 0
}

// IsSync reports whether claude waits for the hook of event (the plugin
// registers it without "async"), so its output can add context.
func IsSync(event string) bool { return event == SessionStart || event == UserPromptSubmit }

// WantsContext reports whether the sync hook ev asks the daemon for
// additionalContext: never for an automatic turn, which would repeat the
// protocol after every finished background agent.
func WantsContext(ev Event) bool { return IsSync(ev.Event) && !ev.IsAutomaticTurn() }

// ContextParams are the session.context parameters for ev.
func ContextParams(ev Event) rpc.ContextParams {
	return rpc.ContextParams{SID: ev.SID, Pane: ev.Pane, ClaudePID: ev.ClaudePID, Event: ev.Event,
		PromptHead: ev.PromptHead, SessionID: ev.SessionID, Source: ev.Source}
}

// deliverSync sends ev (hook.ingest) and, when WantsContext, asks for its
// additionalContext (session.context) concurrently on one connection, all
// within deadline. delivered is as for deliver; extra is the context, ""
// on any failure.
func deliverSync(sock string, ev Event, deadline time.Time) (delivered bool, extra string) {
	wait := time.Until(deadline)
	if wait <= 0 {
		return false, ""
	}
	c, err := rpc.Dial(sock, min(wait, DialTimeout))
	if err != nil {
		return false, ""
	}
	defer c.Close()
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	var (
		res  rpc.ContextResult
		cerr error
		wg   sync.WaitGroup
	)
	if WantsContext(ev) {
		wg.Go(func() { cerr = c.Call(ctx, rpc.MethodSessionContext, ContextParams(ev), &res) })
	}
	err = c.Call(ctx, rpc.MethodHookIngest, ev, nil)
	wg.Wait()
	if WantsContext(ev) && cerr == nil {
		extra = res.Context
	}
	return err == nil || answered(err), extra
}

// hookOutput is the JSON a sync hook prints to add context (Claude Code
// hooks reference, "UserPromptSubmit decision control" and "SessionStart
// decision control", checked 2026-11-29): one object, nothing around it.
type hookOutput struct {
	HookSpecificOutput hookSpecific `json:"hookSpecificOutput"`
}

type hookSpecific struct {
	HookEventName     string `json:"hookEventName"`
	AdditionalContext string `json:"additionalContext"`
}

// writeContext prints {"hookSpecificOutput":{"hookEventName":event,
// "additionalContext":text}} and a newline.
func writeContext(w io.Writer, event, text string) {
	b, err := json.Marshal(hookOutput{hookSpecific{HookEventName: event, AdditionalContext: text}})
	if err != nil {
		return
	}
	_, _ = w.Write(append(b, '\n'))
}

// deliver sends ev to the daemon with method hook.ingest and reports
// whether the daemon received it (an error answer counts as received).
func deliver(sock string, ev Event) bool {
	c, err := rpc.Dial(sock, DialTimeout)
	if err != nil {
		return false
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	err = c.Call(ctx, rpc.MethodHookIngest, ev, nil)
	return err == nil || answered(err)
}

// answered reports whether a send error is the daemon's own error answer
// rather than a failure to reach it or a timeout.
func answered(err error) bool {
	var opErr *net.OpError
	switch {
	case err.Error() == BusyAnswer,
		errors.Is(err, net.ErrClosed),
		errors.Is(err, context.DeadlineExceeded),
		errors.Is(err, os.ErrDeadlineExceeded),
		errors.Is(err, syscall.EPIPE),
		errors.Is(err, syscall.ECONNRESET),
		errors.As(err, &opErr):
		return false
	}
	return true
}
