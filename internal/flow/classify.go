package flow

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

// Result classes. Classification never trusts subtype alone: an unknown
// model or a 401 reports subtype "success" with is_error=true and exit 1,
// and a permission denial exits 0 with is_error=false
// (docs/research/spikes/headless.md GOTCHAS).
const (
	ClassOK       = "ok"       // exit 0, !is_error, terminal_reason completed/absent, no denials
	ClassDenied   = "denied"   // otherwise ok, but permission_denials is not empty → needs_approval
	ClassAuth     = "auth"     // 401/403: credential or header mismatch
	ClassModel    = "model"    // 404: model id unknown to the gateway
	ClassRate     = "rate"     // 429: rate limited (retry with backoff)
	ClassOverload = "overload" // 529 or other 5xx: overloaded (retry with backoff)
	ClassBudget   = "budget"   // error_max_budget_usd / budget_exhausted
	ClassCrash    = "crash"    // no result event, or a non-zero exit without an error result
	ClassUnknown  = "unknown"  // an error result with no recognised cause
	// ClassNoSession: --resume named a session claude has no transcript
	// for ("No conversation found with session ID"); the task starts over
	// in a fresh session.
	ClassNoSession = "no_session"
	// ClassStalled and ClassTimeout: the worker printed nothing for
	// Engine.StallTimeout, or ran longer than Engine.WorkerTimeout, and
	// still did after its restarts (the engine sets these, never Classify).
	ClassStalled = "stalled"
	ClassTimeout = "timeout"
)

// maxErrText bounds Result.Text when it is taken from stderr.
const maxErrText = 2000

// Denial is one entry of a result's permission_denials: the denied tool
// and its input (the command for Bash, the path for file tools, else the
// compact JSON input).
type Denial struct {
	Tool  string `json:"tool"`
	Input string `json:"input"`
}

// Result is the classified outcome of one headless claude run. OK, Class,
// Text, SessionID, CostUSD and Denials are the verdict; the remaining
// fields are the raw evidence it was judged from.
type Result struct {
	OK        bool   `json:"ok"`
	Class     string `json:"class"`
	Text      string `json:"text,omitempty"`
	SessionID string `json:"sessionId,omitempty"`
	// CostUSD is the result's total_cost_usd, which claude reports for
	// the whole session: after --resume it includes the earlier runs.
	CostUSD float64 `json:"costUsd,omitempty"`
	// Usage is this run's own token usage (the result's usage; for a run
	// without a result event, its assistant messages').
	Usage   Usage    `json:"usage,omitzero"`
	Denials []Denial `json:"denials,omitempty"`

	// Structured is the result's structured_output (planner and reviewer
	// calls made with --json-schema), nil when absent.
	Structured     json.RawMessage `json:"structured,omitempty"`
	ExitCode       int             `json:"exitCode"`
	IsError        bool            `json:"isError,omitempty"`
	Subtype        string          `json:"subtype,omitempty"`
	TerminalReason string          `json:"terminalReason,omitempty"`
	APIErrorStatus int             `json:"apiErrorStatus,omitempty"`
	// Results counts the result events seen; a background subagent makes
	// more than one (the last one wins).
	Results int `json:"results"`
}

// Retryable reports whether the run failed transiently (rate limit or
// overload) and may be retried with backoff.
func (r Result) Retryable() bool {
	return r.Class == ClassRate || r.Class == ClassOverload
}

// Fatal reports whether the failure is environmental (credentials or model
// id) so the whole flow must stop: every further worker would fail the
// same way.
func (r Result) Fatal() bool {
	return r.Class == ClassAuth || r.Class == ClassModel
}

// Hint is a short remedy for the failure class, or "".
func (r Result) Hint() string {
	switch r.Class {
	case ClassAuth:
		return "the gateway rejected the credentials; run `adhoc doctor --probe` (ANTHROPIC_AUTH_TOKEN sends Bearer, ANTHROPIC_API_KEY sends x-api-key)"
	case ClassModel:
		return "the model id is unknown to the gateway; run `adhoc doctor --probe` and set --model or ANTHROPIC_DEFAULT_*_MODEL"
	case ClassRate, ClassOverload:
		return "the gateway is busy; the task is retried with backoff"
	case ClassBudget:
		return "the worker hit its --max-budget-usd cap ([flow] worker_budget_usd)"
	case ClassStalled:
		return "raise [flow] stall_timeout if its tools run that long without output"
	case ClassTimeout:
		return "raise [flow] worker_timeout for longer tasks"
	case ClassDenied:
		return "a tool call needed approval; approve it to add the allow rule and re-run the task"
	}
	return ""
}

// Classify judges one finished headless claude run from its exit code,
// stdout and stderr. stdout may be a single (possibly pretty-printed) JSON
// result (--output-format json), the JSON array of every message that
// --verbose makes --output-format json print, or stream-json lines; in
// each case the last result event wins. A run is OK only when exit == 0,
// !is_error, terminal_reason is "completed" or absent and there are no
// permission_denials.
func Classify(exitCode int, stdout []byte, stderr string) Result {
	var st streamState
	trimmed := bytes.TrimSpace(stdout)
	var one rawEvent
	var all []rawEvent
	switch {
	case len(trimmed) > 0 && trimmed[0] == '{' && json.Unmarshal(trimmed, &one) == nil && one.Type == "result":
		st.handle(&one, nil)
	case len(trimmed) > 0 && trimmed[0] == '[' && json.Unmarshal(trimmed, &all) == nil:
		for i := range all {
			st.handle(&all[i], nil)
		}
	default:
		// Ignore the error: a bytes.Reader cannot fail and over-long
		// lines are skipped.
		_ = st.read(bytes.NewReader(stdout), nil)
	}
	return st.result(exitCode, stderr)
}

// WithExit re-judges a result parsed by ParseStream (which assumes exit 0)
// with the process's real exit code and stderr.
func (r Result) WithExit(exitCode int, stderr string) Result {
	if r.Results == 0 {
		out := classifyNoResult(exitCode, stderr)
		out.SessionID, out.Usage = r.SessionID, r.Usage
		return out
	}
	r.ExitCode = exitCode
	r.Class = judge(r, stderr)
	r.OK = r.Class == ClassOK
	if r.Text == "" && !r.OK {
		r.Text = tail(stderr)
	}
	return r
}

// judge classifies a run that produced at least one result event.
func judge(r Result, stderr string) string {
	switch r.APIErrorStatus {
	case 0:
	case 401, 403:
		return ClassAuth
	case 404:
		return ClassModel
	case 429:
		return ClassRate
	case 529:
		return ClassOverload
	default:
		if r.APIErrorStatus >= 500 {
			return ClassOverload
		}
	}
	if r.Subtype == "error_max_budget_usd" || r.TerminalReason == "budget_exhausted" {
		return ClassBudget
	}
	terminalOK := r.TerminalReason == "" || r.TerminalReason == "completed"
	if r.IsError || r.ExitCode != 0 || !terminalOK {
		// The result text is the model's own answer unless is_error, so
		// only then may it, or stderr, name the cause: a run whose
		// result is no error may still have printed hook warnings that
		// mention a rate limit.
		if !r.IsError {
			if r.ExitCode != 0 {
				return ClassCrash
			}
			return ClassUnknown
		}
		if c := classFromText(r.Text + "\n" + stderr); c != "" {
			return c
		}
		return ClassUnknown
	}
	if len(r.Denials) > 0 {
		return ClassDenied
	}
	return ClassOK
}

// classifyNoResult judges a run whose stdout held no result event: the
// process crashed or claude refused its arguments (e.g. "Session ID ... is
// already in use", which prints plain text to stderr).
func classifyNoResult(exitCode int, stderr string) Result {
	r := Result{Class: ClassCrash, ExitCode: exitCode, Text: tail(stderr)}
	if exitCode != 0 {
		if c := classFromText(stderr); c != "" {
			r.Class = c
		}
	}
	if r.Text == "" {
		r.Text = fmt.Sprintf("claude exited with code %d without a result", exitCode)
	}
	return r
}

// textPatterns map error text to a class when no api_error_status is
// available. Order matters: the first match wins.
var textPatterns = []struct {
	class    string
	patterns []string
}{
	{ClassAuth, []string{"failed to authenticate", "invalid bearer token", "invalid api key", "invalid x-api-key", "authentication_error", "api error: 401", "api error: 403"}},
	{ClassModel, []string{"issue with the selected model", "not_found_error", "api error: 404"}},
	{ClassNoSession, []string{"no conversation found with session id"}},
	{ClassRate, []string{"rate limit", "rate_limit", "too many requests", "api error: 429"}},
	// Transient network failures between claude and the gateway are
	// retried like an overload.
	{ClassOverload, []string{"overloaded", "api error: 529", "api error: connection error", "connection error.",
		"request timed out", "econnreset", "econnrefused", "etimedout", "socket hang up", "fetch failed"}},
}

func classFromText(s string) string {
	l := strings.ToLower(s)
	for _, tp := range textPatterns {
		for _, p := range tp.patterns {
			if strings.Contains(l, p) {
				return tp.class
			}
		}
	}
	return ""
}

// tail is the end of s, trimmed, at most maxErrText bytes on a rune
// boundary.
func tail(s string) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxErrText {
		return s
	}
	cut := len(s) - maxErrText
	for cut < len(s) && !utf8.RuneStart(s[cut]) {
		cut++
	}
	return "…" + s[cut:]
}
