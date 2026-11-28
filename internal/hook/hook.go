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
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/ChahwanSong/adhoc/internal/paths"
	"github.com/ChahwanSong/adhoc/internal/rpc"
)

const (
	// callTimeout bounds the hook.ingest round trip after a successful dial.
	// Sync hooks (SessionStart, UserPromptSubmit) delay claude by at most
	// DialTimeout + callTimeout when the daemon hangs.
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
	NotificationType     string          `json:"notification_type"`
	Message              string          `json:"message"`
	AgentID              string          `json:"agent_id"`
	AgentType            string          `json:"agent_type"`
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
	ev.NotificationType = p.NotificationType
	ev.Message = p.Message
	ev.AgentID = p.AgentID
	ev.AgentType = p.AgentType
	ev.LastMessage = p.LastAssistantMessage
	ev.PromptHead = p.Prompt
	ev.Reason = p.Reason
	ev.Source = p.Source
	ev.Trigger = p.Trigger
	ev.Error = rawText(p.Error)
	ev.BackgroundTasks = count(p.BackgroundTasks)
	if getenv(EnvDebug) == "1" {
		var buf bytes.Buffer
		if json.Compact(&buf, data) == nil {
			ev.Raw = buf.Bytes()
		}
	}
	return ev.Clip(), nil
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
// Run always returns 0 and writes nothing to stdout except valid hook JSON
// output (nothing at all in v0.2), so a hook can never disturb claude.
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
	ev, _ := Parse(name, data, getenv, os.Getppid(), now)
	if ev.Event == "" {
		return 0
	}
	p, err := paths.Resolve(getenv)
	if err != nil {
		return 0
	}
	if !deliver(p.CtlSocket, ev) {
		_ = AppendSpool(p.SpoolFile, ev)
	}
	return 0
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
