package flow

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
)

// maxLine bounds one stream-json line. Longer lines (huge tool results)
// are skipped, not fatal, so the pipe is always drained.
var maxLine = 32 << 20

// maxEventText bounds StreamEvent.Text.
const maxEventText = 4000

// StreamEvent is one stream-json event surfaced for the live UI: every
// system event (hook_*, init, status, task_started/progress/updated/
// notification, permission_denied, ...), assistant messages and result
// events. user, stream_event and rate_limit_event lines are not surfaced.
type StreamEvent struct {
	Type    string `json:"type"`              // "system", "assistant" or "result"
	Subtype string `json:"subtype,omitempty"` // system subtype, result subtype

	SessionID       string   `json:"sessionId,omitempty"`
	TaskID          string   `json:"taskId,omitempty"`          // task_*: the subagent/workflow task id
	ToolUseID       string   `json:"toolUseId,omitempty"`       // task_*, permission_denied
	ParentToolUseID string   `json:"parentToolUseId,omitempty"` // assistant: set inside a subagent
	Description     string   `json:"description,omitempty"`     // task_*
	Status          string   `json:"status,omitempty"`          // task_notification status, task_updated patch.status, status
	Summary         string   `json:"summary,omitempty"`         // task_progress / task_notification
	SubagentType    string   `json:"subagentType,omitempty"`    // task_started, subagent assistant messages
	TaskType        string   `json:"taskType,omitempty"`        // local_agent, local_workflow
	Hook            string   `json:"hook,omitempty"`            // hook_*: hook_event
	Tool            string   `json:"tool,omitempty"`            // permission_denied tool_name; assistant: last tool_use name
	Tools           []string `json:"tools,omitempty"`           // init: available tools
	Plugins         []string `json:"plugins,omitempty"`         // init: names of the loaded plugins
	Model           string   `json:"model,omitempty"`           // init
	Text            string   `json:"text,omitempty"`            // assistant text, result text, denial message (truncated)
	// MessageID and Usage are an assistant message's API message id and
	// token usage (one API call; its content blocks arrive as several
	// assistant events with the same id and usage).
	MessageID string `json:"messageId,omitempty"`
	Usage     *Usage `json:"usage,omitempty"`
}

// Usage is token usage: a claude run's (the result's "usage", which
// covers that invocation only, also after --resume) or one API call's
// (an assistant message's).
type Usage struct {
	Input         int64 `json:"input,omitempty"`
	Output        int64 `json:"output,omitempty"`
	CacheRead     int64 `json:"cacheRead,omitempty"`
	CacheCreation int64 `json:"cacheCreation,omitempty"`
}

// Tokens is every token of u, cache reads and writes included: through a
// gateway that reports no cost they are what a run consumed.
func (u Usage) Tokens() int64 { return u.Input + u.Output + u.CacheRead + u.CacheCreation }

// Add returns u plus v.
func (u Usage) Add(v Usage) Usage {
	return Usage{Input: u.Input + v.Input, Output: u.Output + v.Output,
		CacheRead: u.CacheRead + v.CacheRead, CacheCreation: u.CacheCreation + v.CacheCreation}
}

// Sub returns u minus v.
func (u Usage) Sub(v Usage) Usage {
	return Usage{Input: u.Input - v.Input, Output: u.Output - v.Output,
		CacheRead: u.CacheRead - v.CacheRead, CacheCreation: u.CacheCreation - v.CacheCreation}
}

// rawUsage is the API's usage object.
type rawUsage struct {
	Input         int64 `json:"input_tokens"`
	Output        int64 `json:"output_tokens"`
	CacheRead     int64 `json:"cache_read_input_tokens"`
	CacheCreation int64 `json:"cache_creation_input_tokens"`
}

func (u *rawUsage) usage() Usage {
	if u == nil {
		return Usage{}
	}
	return Usage{Input: u.Input, Output: u.Output, CacheRead: u.CacheRead, CacheCreation: u.CacheCreation}
}

// ParseStream reads claude's stream-json stdout until EOF, calling on (if
// not nil) for each surfaced event, and returns the result of the last
// result event (a background subagent produces several; the last one is the
// real answer). System events before init (SessionStart hooks) and
// non-JSON lines are tolerated. The returned Result is classified as if the
// process exited 0; call WithExit with the real exit code and stderr once
// the process has exited. The error is only a read error from r; r is
// drained to EOF otherwise.
func ParseStream(r io.Reader, on func(StreamEvent)) (Result, error) {
	var st streamState
	err := st.read(r, on)
	return st.result(0, ""), err
}

// rawEvent is the union of the stream-json fields adhoc reads.
type rawEvent struct {
	Type            string          `json:"type"`
	Subtype         string          `json:"subtype"`
	SessionID       string          `json:"session_id"`
	TaskID          string          `json:"task_id"`
	ToolUseID       string          `json:"tool_use_id"`
	ParentToolUseID *string         `json:"parent_tool_use_id"`
	Description     string          `json:"description"`
	Status          string          `json:"status"`
	Summary         string          `json:"summary"`
	SubagentType    string          `json:"subagent_type"`
	TaskType        string          `json:"task_type"`
	HookEvent       string          `json:"hook_event"`
	ToolName        string          `json:"tool_name"`
	Tools           []string        `json:"tools"`
	Plugins         []rawPlugin     `json:"plugins"`
	Model           string          `json:"model"`
	Message         json.RawMessage `json:"message"` // object (assistant) or string (permission_denied)
	Patch           *struct {
		Status string `json:"status"`
	} `json:"patch"`

	// result events
	IsError           bool            `json:"is_error"`
	Result            json.RawMessage `json:"result"`
	Errors            []string        `json:"errors"`
	TerminalReason    string          `json:"terminal_reason"`
	APIErrorStatus    *int            `json:"api_error_status"`
	TotalCostUSD      float64         `json:"total_cost_usd"`
	Usage             *rawUsage       `json:"usage"`
	StructuredOutput  json.RawMessage `json:"structured_output"`
	PermissionDenials []rawDenial     `json:"permission_denials"`
}

type rawPlugin struct {
	Name string `json:"name"`
}

type rawDenial struct {
	ToolName  string          `json:"tool_name"`
	ToolInput json.RawMessage `json:"tool_input"`
}

type contentBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
	Name string `json:"name"`
}

// streamState accumulates what Classify and ParseStream need.
type streamState struct {
	initSession string
	last        *rawEvent
	results     int
	// denials are the permission_denials of every result event, in
	// order, without duplicates: a background subagent's result may come
	// last and hide a denial of the main turn.
	denials []Denial
	// calls is the usage of the assistant messages seen, by message id: a
	// run stopped before its result event reports their sum instead.
	calls map[string]Usage
}

// read consumes r line by line. Over-long lines are skipped.
func (st *streamState) read(r io.Reader, on func(StreamEvent)) error {
	br := bufio.NewReaderSize(r, 64<<10)
	var line []byte
	skipping := false
	for {
		frag, err := br.ReadSlice('\n')
		switch {
		case skipping:
		case len(line)+len(frag) > maxLine:
			skipping, line = true, line[:0]
		default:
			line = append(line, frag...)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if !skipping {
			st.line(line, on)
		}
		skipping, line = false, line[:0]
		if err == io.EOF {
			return nil
		}
		if err != nil {
			// Drain so the writer never blocks on a full pipe.
			_, _ = io.Copy(io.Discard, r)
			return err
		}
	}
}

func (st *streamState) line(b []byte, on func(StreamEvent)) {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || b[0] != '{' {
		return
	}
	var ev rawEvent
	if json.Unmarshal(b, &ev) != nil || ev.Type == "" {
		return
	}
	st.handle(&ev, on)
}

func (st *streamState) handle(ev *rawEvent, on func(StreamEvent)) {
	switch ev.Type {
	case "system":
		if ev.Subtype == "init" && ev.SessionID != "" && st.initSession == "" {
			st.initSession = ev.SessionID
		}
	case "result":
		st.last = ev
		st.results++
		for _, d := range ev.PermissionDenials {
			dn := Denial{Tool: d.ToolName, Input: denialInput(d.ToolInput)}
			if !slices.Contains(st.denials, dn) {
				st.denials = append(st.denials, dn)
			}
		}
	case "assistant":
	default:
		return
	}
	if on == nil && ev.Type != "assistant" {
		return
	}
	se := toStreamEvent(ev)
	if se.MessageID != "" && se.Usage != nil {
		if st.calls == nil {
			st.calls = map[string]Usage{}
		}
		st.calls[se.MessageID] = *se.Usage
	}
	if on != nil {
		on(se)
	}
}

// result builds the classified Result from the last result event.
func (st *streamState) result(exitCode int, stderr string) Result {
	if st.last == nil {
		r := classifyNoResult(exitCode, stderr)
		r.SessionID = st.initSession
		for _, u := range st.calls {
			r.Usage = r.Usage.Add(u)
		}
		return r
	}
	ev := st.last
	r := Result{
		Text:           resultText(ev),
		SessionID:      ev.SessionID,
		CostUSD:        ev.TotalCostUSD,
		Usage:          ev.Usage.usage(),
		IsError:        ev.IsError,
		Subtype:        ev.Subtype,
		TerminalReason: ev.TerminalReason,
		Results:        st.results,
	}
	if r.SessionID == "" {
		r.SessionID = st.initSession
	}
	if ev.APIErrorStatus != nil {
		r.APIErrorStatus = *ev.APIErrorStatus
	}
	if s := bytes.TrimSpace(ev.StructuredOutput); len(s) > 0 && !bytes.Equal(s, []byte("null")) {
		var buf bytes.Buffer
		if json.Compact(&buf, s) == nil {
			r.Structured = json.RawMessage(buf.Bytes())
		}
	}
	r.Denials = slices.Clone(st.denials)
	return r.WithExit(exitCode, stderr)
}

// resultText is the result's "result" string, else its "errors" joined.
func resultText(ev *rawEvent) string {
	var s string
	if len(ev.Result) > 0 && json.Unmarshal(ev.Result, &s) == nil && s != "" {
		return s
	}
	return strings.Join(ev.Errors, "; ")
}

// denialInput renders a denied tool input: the Bash command, the path of a
// file tool, else the compact JSON.
func denialInput(in json.RawMessage) string {
	var m map[string]any
	if json.Unmarshal(in, &m) == nil {
		for _, k := range []string{"command", "file_path", "notebook_path", "path", "url", "pattern"} {
			if s, ok := m[k].(string); ok && s != "" {
				return s
			}
		}
	}
	var buf bytes.Buffer
	if json.Compact(&buf, in) == nil {
		return buf.String()
	}
	return strings.TrimSpace(string(in))
}

func toStreamEvent(ev *rawEvent) StreamEvent {
	se := StreamEvent{
		Type:         ev.Type,
		Subtype:      ev.Subtype,
		SessionID:    ev.SessionID,
		TaskID:       ev.TaskID,
		ToolUseID:    ev.ToolUseID,
		Description:  ev.Description,
		Status:       ev.Status,
		Summary:      ev.Summary,
		SubagentType: ev.SubagentType,
		TaskType:     ev.TaskType,
		Hook:         ev.HookEvent,
		Tool:         ev.ToolName,
		Model:        ev.Model,
	}
	if ev.ParentToolUseID != nil {
		se.ParentToolUseID = *ev.ParentToolUseID
	}
	if se.Status == "" && ev.Patch != nil {
		se.Status = ev.Patch.Status
	}
	switch ev.Type {
	case "system":
		if ev.Subtype == "init" {
			se.Tools = ev.Tools
			for _, p := range ev.Plugins {
				se.Plugins = append(se.Plugins, p.Name)
			}
		}
		var msg string
		if json.Unmarshal(ev.Message, &msg) == nil {
			se.Text = clip(msg)
		}
	case "assistant":
		var m struct {
			ID      string         `json:"id"`
			Content []contentBlock `json:"content"`
			Usage   *rawUsage      `json:"usage"`
		}
		if json.Unmarshal(ev.Message, &m) == nil {
			se.MessageID = m.ID
			if m.Usage != nil {
				u := m.Usage.usage()
				se.Usage = &u
			}
			var texts []string
			for _, c := range m.Content {
				switch c.Type {
				case "text":
					texts = append(texts, c.Text)
				case "tool_use":
					se.Tool = c.Name
				}
			}
			se.Text = clip(strings.Join(texts, "\n"))
		}
	case "result":
		se.Text = clip(resultText(ev))
	}
	return se
}

// clip bounds s to maxEventText bytes on a rune boundary.
func clip(s string) string {
	if len(s) <= maxEventText {
		return s
	}
	cut := maxEventText
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return s[:cut] + "…"
}
