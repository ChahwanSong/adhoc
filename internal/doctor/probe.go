package doctor

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ChahwanSong/adhoc/internal/envx"
)

// Probe error classes (docs/research/spikes/headless.md "Engine health
// check"): judged from api_error_status, subtype/terminal_reason and stderr,
// never from subtype alone (an unknown model or a 401 says "success").
const (
	ProbeAuth    = "auth"    // 401/403: credential or header mismatch
	ProbeModel   = "model"   // 404: model id unknown to the gateway
	ProbeRate    = "rate"    // 429/529: rate limit or overload
	ProbeNetwork = "network" // no answer: DNS, connect, TLS, proxy, timeout
	ProbeBeta    = "beta"    // 400 "Extra inputs": gateway rejects beta fields
	ProbeBudget  = "budget"  // error_max_budget_usd
	ProbeUnknown = "unknown"
)

// ProbePrompt is the one-turn prompt the probe sends.
const ProbePrompt = "Reply with OK"

// ProbeResult is the outcome of one `claude -p` probe.
type ProbeResult struct {
	OK                bool     `json:"ok"`
	Tools             []string `json:"tools,omitempty"`
	HasAgent          bool     `json:"hasAgent"`    // init tools list "Agent" or "Task"
	HasWorkflow       bool     `json:"hasWorkflow"` // init tools list "Workflow"
	Model             string   `json:"model,omitempty"`
	ServedByAnthropic *bool    `json:"servedByAnthropic,omitempty"`
	APIStatus         int      `json:"apiStatus,omitempty"`
	ErrorClass        string   `json:"errorClass,omitempty"` // one of the Probe* classes when !OK
	Detail            string   `json:"detail,omitempty"`
}

// ProbeArgs returns the probe's claude arguments (without the binary):
// one streamed turn that leaves no transcript, loads no MCP servers and
// reads only the user's settings (--setting-sources user: the env block of
// ~/.claude/settings.json and managed policy still apply, but no project's
// .claude/settings*.json, whose hooks would run in -p mode without a trust
// dialog).
func ProbeArgs(model string) []string {
	args := []string{"-p", "--output-format", "stream-json", "--verbose",
		"--no-session-persistence", "--strict-mcp-config", "--setting-sources", "user"}
	if model != "" {
		args = append(args, "--model", model)
	}
	return append(args, "--", ProbePrompt)
}

// Probe runs `claude -p --output-format stream-json --verbose [--model m]
// -- "Reply with OK"` (plus the flags of ProbeArgs) with stdin /dev/null, a
// 90 s timeout, the session environment (envx.Build of this process's
// environment, no passthrough) and the system temp dir as its working
// directory, and classifies the outcome. It costs one tiny request. The
// result's Detail has secrets masked (Redact).
func Probe(ctx context.Context, claudeBin, model string) ProbeResult {
	ctx, cancel := context.WithTimeout(ctx, DefaultProbeTimeout)
	defer cancel()
	environ := envx.Build(os.Environ(), nil)
	return probeWith(ctx, ExecIn(environ, os.TempDir()), claudeBin, model, SecretValues(os.Environ(), nil))
}

// probeWith runs the probe through run and classifies it; every value in
// secrets, and anything shaped like a credential, is masked in Detail.
func probeWith(ctx context.Context, run func(context.Context, string, ...string) ([]byte, error), claudeBin, model string, secrets []string) ProbeResult {
	res := probeRaw(ctx, run, claudeBin, model)
	res.Detail = Redact(res.Detail, secrets)
	return res
}

func probeRaw(ctx context.Context, run func(context.Context, string, ...string) ([]byte, error), claudeBin, model string) ProbeResult {
	limit := "the time limit"
	if dl, has := ctx.Deadline(); has {
		limit = time.Until(dl).Round(time.Second).String()
	}
	out, err := execCtx(ctx, run, claudeBin, ProbeArgs(model)...)
	if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
		return ProbeResult{ErrorClass: ProbeUnknown, Detail: claudeBin + " not found"}
	}
	if errors.Is(err, errTimeout) {
		res := parseProbe(out, nil, err)
		res.OK, res.ErrorClass = false, ProbeNetwork
		res.Detail = "no answer within " + limit
		return res
	}
	var stderr []byte
	var ee *ExitError
	if errors.As(err, &ee) {
		stderr = ee.Stderr
	}
	return parseProbe(out, stderr, err)
}

// streamEvent is the subset of stream-json (and --output-format json)
// events the probe reads.
type streamEvent struct {
	Type              string          `json:"type"`
	Subtype           string          `json:"subtype"`
	Tools             []string        `json:"tools"`
	Model             string          `json:"model"`
	ServedByAnthropic *bool           `json:"served_by_anthropic"`
	IsError           bool            `json:"is_error"`
	APIErrorStatus    int             `json:"api_error_status"`
	TerminalReason    string          `json:"terminal_reason"`
	Result            json.RawMessage `json:"result"`
	Errors            []string        `json:"errors"`

	// Read by the structured-output probe (schemaprobe.go).
	StructuredOutput json.RawMessage            `json:"structured_output"`
	ModelUsage       map[string]json.RawMessage `json:"modelUsage"`
	TotalCostUSD     *float64                   `json:"total_cost_usd"`
}

// parseProbe classifies claude's stdout, stderr and exit error. stdout may
// be stream-json (one event per line, last result wins: a background task
// adds result_index 1) or a single, possibly pretty-printed, JSON result.
func parseProbe(stdout, stderr []byte, runErr error) ProbeResult {
	events := decodeEvents(stdout)
	var res ProbeResult
	var result *streamEvent
	for i := range events {
		ev := &events[i]
		switch ev.Type {
		case "system":
			if ev.Subtype == "init" {
				res.Tools = ev.Tools
				res.Model = ev.Model
				res.ServedByAnthropic = ev.ServedByAnthropic
				res.HasAgent = slices.Contains(ev.Tools, "Agent") || slices.Contains(ev.Tools, "Task")
				res.HasWorkflow = slices.Contains(ev.Tools, "Workflow")
			}
		case "result":
			result = ev
		}
	}
	if result != nil && !result.IsError && runErr == nil {
		res.OK = true
		return res
	}

	text := string(stderr)
	if result != nil {
		res.APIStatus = result.APIErrorStatus
		msg := resultText(result)
		text = msg + "\n" + text
		res.Detail = oneLine(msg)
		res.ErrorClass = classifyResult(result, text)
	} else {
		res.ErrorClass = ProbeUnknown
		if matchesAny(text+string(stdout), networkPatterns) {
			res.ErrorClass = ProbeNetwork
		}
	}
	if res.Detail == "" {
		res.Detail = oneLine(string(stderr))
	}
	if res.Detail == "" && runErr != nil {
		res.Detail = oneLine(runErr.Error())
	}
	if res.Detail == "" {
		res.Detail = "no result event in claude's output"
	}
	return res
}

func classifyResult(r *streamEvent, text string) string {
	switch r.APIErrorStatus {
	case 401, 403:
		return ProbeAuth
	case 404:
		return ProbeModel
	case 429, 529:
		return ProbeRate
	case 400:
		if strings.Contains(text, "Extra inputs") {
			return ProbeBeta
		}
	}
	switch {
	case r.Subtype == "error_max_budget_usd" || r.TerminalReason == "budget_exhausted":
		return ProbeBudget
	case matchesAny(text, networkPatterns):
		return ProbeNetwork
	case strings.Contains(text, "Extra inputs"):
		return ProbeBeta
	}
	return ProbeUnknown
}

var networkPatterns = []string{
	"econnrefused", "enotfound", "etimedout", "econnreset", "eai_again", "getaddrinfo",
	"fetch failed", "connection error", "socket hang up", "certificate", "self signed",
	"self-signed", "unable_to_verify", "unable to verify",
}

func matchesAny(s string, patterns []string) bool {
	l := strings.ToLower(s)
	for _, p := range patterns {
		if strings.Contains(l, p) {
			return true
		}
	}
	return false
}

// resultText is the result message: "result" when it is a string, else the
// "errors" list.
func resultText(r *streamEvent) string {
	var s string
	if len(r.Result) > 0 && json.Unmarshal(r.Result, &s) == nil && s != "" {
		return s
	}
	return strings.Join(r.Errors, "; ")
}

// decodeEvents parses newline-delimited JSON, skipping lines that are not
// JSON objects; when no line parses, the whole output is decoded as a
// sequence of (possibly multi-line) JSON values.
func decodeEvents(b []byte) []streamEvent {
	var events []streamEvent
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 64*1024), 16<<20)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var ev streamEvent
		if json.Unmarshal(line, &ev) == nil && ev.Type != "" {
			events = append(events, ev)
		}
	}
	if len(events) > 0 {
		return events
	}
	// --output-format json under --verbose prints one JSON array of every
	// message (flow.Classify accepts it too).
	if t := bytes.TrimSpace(b); len(t) > 0 && t[0] == '[' {
		var arr []streamEvent
		if json.Unmarshal(t, &arr) == nil {
			for _, ev := range arr {
				if ev.Type != "" {
					events = append(events, ev)
				}
			}
			return events
		}
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	for {
		var ev streamEvent
		if err := dec.Decode(&ev); err != nil {
			break
		}
		if ev.Type != "" {
			events = append(events, ev)
		}
	}
	return events
}

// oneLine collapses s to its first non-empty line, at most 240 bytes.
func oneLine(s string) string {
	s = firstLine(s)
	const max = 240
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}
