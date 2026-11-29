package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
)

// Background-session listing via `claude agents --json` (spec §6.13).
//
// The command is read-only, but each call costs about 130 MB of transient
// RSS, so callers go through BGCache, which runs it at most once per
// BGMinInterval. adhoc never runs any state-changing agents subcommand
// (stop, rm, respawn, --bg); AttachCommand only builds `claude attach <id>`
// for the user's explicit Enter.

const (
	// KindBackground is the "kind" value of a background session.
	KindBackground = "background"
	// BGDefaultTimeout bounds one `claude agents --json` call.
	BGDefaultTimeout = 10 * time.Second
	// BGMinInterval is the minimum time between two calls (Global
	// Constraints: at most every 30 s).
	BGMinInterval = 30 * time.Second
	// bgOnDemandInterval is the minimum time between two forced refreshes.
	bgOnDemandInterval = 2 * time.Second
	// maxAgentsOutput caps the stdout read from claude.
	maxAgentsOutput = 4 << 20
	// maxAgentsStderr caps the stderr kept for the reason text.
	maxAgentsStderr = 4 << 10
	// maxBGField caps every text field after sanitizing.
	maxBGField = 512
)

// Reasons ListBackground reports instead of an error. The UI hides the
// background section whenever the reason is not empty.
const (
	BGReasonNotFound    = "claude not found"
	BGReasonTimeout     = "claude agents timed out"
	BGReasonFailed      = "claude agents failed"
	BGReasonUnsupported = "claude agents --json not supported"
	BGReasonTooLarge    = "claude agents output too large"
)

// BGSession is one entry of `claude agents --json`. Text fields are
// sanitized (no control, bidi or line-separator characters, valid UTF-8)
// and safe to draw.
type BGSession struct {
	ID         string    // agent id ("id"); the argument of `claude attach`
	SessionID  string    // claude session uuid ("sessionId")
	Name       string    // display name
	State      string    // e.g. "working", "waiting", "idle"
	Status     string    // e.g. "busy", "idle"
	WaitingFor string    // what a waiting session waits for, when reported
	Cwd        string    // working directory
	StartedAt  time.Time // zero when absent or unparsable
	Kind       string    // "background", "interactive", ...
	PID        int
}

// Background reports whether s is a background session.
func (s BGSession) Background() bool { return s.Kind == KindBackground }

// agentEntry is the loose wire form: every field is optional and
// tolerant to type changes between claude versions.
type agentEntry struct {
	ID         json.RawMessage `json:"id"`
	SessionID  json.RawMessage `json:"sessionId"`
	Name       json.RawMessage `json:"name"`
	State      json.RawMessage `json:"state"`
	Status     json.RawMessage `json:"status"`
	WaitingFor json.RawMessage `json:"waitingFor"`
	Cwd        json.RawMessage `json:"cwd"`
	StartedAt  json.RawMessage `json:"startedAt"`
	Kind       json.RawMessage `json:"kind"`
	PID        json.RawMessage `json:"pid"`
}

// ParseAgentsJSON parses the output of `claude agents --json`: a JSON
// array of entries, or an object wrapping it under "agents" or
// "sessions". Unknown fields are ignored and fields of an unexpected type
// read as empty. All entries are returned (every kind), newest first; use
// BackgroundOnly to keep the background ones.
func ParseAgentsJSON(data []byte) ([]BGSession, error) {
	data = bytes.TrimSpace(data)
	if len(data) == 0 {
		return nil, errors.New("empty output")
	}
	var raw []json.RawMessage
	switch data[0] {
	case '[':
		if err := json.Unmarshal(data, &raw); err != nil {
			return nil, fmt.Errorf("parse agents json: %w", err)
		}
	case '{':
		var wrap map[string]json.RawMessage
		if err := json.Unmarshal(data, &wrap); err != nil {
			return nil, fmt.Errorf("parse agents json: %w", err)
		}
		list, ok := wrap["agents"]
		if !ok {
			list, ok = wrap["sessions"]
		}
		if !ok {
			return nil, errors.New("parse agents json: object without agents list")
		}
		if err := json.Unmarshal(list, &raw); err != nil {
			return nil, fmt.Errorf("parse agents json: %w", err)
		}
	default:
		return nil, errors.New("parse agents json: not a JSON array")
	}
	out := make([]BGSession, 0, len(raw))
	for _, r := range raw {
		var e agentEntry
		if err := json.Unmarshal(r, &e); err != nil {
			continue // not an object: skip the entry, keep the rest
		}
		out = append(out, BGSession{
			ID:         cleanBGField(looseString(e.ID)),
			SessionID:  cleanBGField(looseString(e.SessionID)),
			Name:       cleanBGField(looseString(e.Name)),
			State:      cleanBGField(looseString(e.State)),
			Status:     cleanBGField(looseString(e.Status)),
			WaitingFor: cleanBGField(looseLabel(e.WaitingFor)),
			Cwd:        cleanBGField(looseString(e.Cwd)),
			StartedAt:  looseTime(e.StartedAt),
			Kind:       cleanBGField(looseString(e.Kind)),
			PID:        looseInt(e.PID),
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].StartedAt.After(out[j].StartedAt) })
	return out, nil
}

// BackgroundOnly returns the background entries of all, in order.
func BackgroundOnly(all []BGSession) []BGSession {
	var out []BGSession
	for _, s := range all {
		if s.Background() {
			out = append(out, s)
		}
	}
	return out
}

// ValidBGID reports whether id can be passed to `claude attach`: 1–128
// characters of [A-Za-z0-9._:-], not starting with '-' (it would parse as
// a flag).
func ValidBGID(id string) bool {
	if id == "" || len(id) > 128 || id[0] == '-' {
		return false
	}
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '.', r == '_', r == ':', r == '-':
		default:
			return false
		}
	}
	return true
}

// AttachCommand returns the argv `bin attach <id>` that opens background
// session id in a terminal, or an error for an id ValidBGID rejects.
func AttachCommand(bin, id string) ([]string, error) {
	if !ValidBGID(id) {
		return nil, fmt.Errorf("invalid background session id %q", id)
	}
	if bin == "" {
		bin = "claude"
	}
	return []string{bin, "attach", id}, nil
}

// BGRunner runs bin with args and returns its stdout. Errors from a
// non-zero exit should carry stderr (see BGExitError) so the reason can
// tell an old claude apart from other failures.
type BGRunner func(ctx context.Context, bin string, args ...string) ([]byte, error)

// BGExitError is a non-zero exit of the agents command.
type BGExitError struct {
	Code   int
	Stderr string
}

func (e *BGExitError) Error() string {
	return fmt.Sprintf("exit status %d: %s", e.Code, e.Stderr)
}

// errOutputTooLarge is returned by the default runner when stdout exceeds
// maxAgentsOutput.
var errOutputTooLarge = errors.New("output too large")

// BGLister runs `claude agents --json`.
type BGLister struct {
	Bin     string        // claude executable; "" means "claude" on PATH
	Timeout time.Duration // per call; 0 means BGDefaultTimeout
	Run     BGRunner      // nil means ExecBGRunner
}

// BGResult is the outcome of one listing. Reason is empty on success;
// otherwise Sessions is empty and Reason says why (BGReason* prefix,
// optionally followed by ": detail"). Detail is sanitized.
type BGResult struct {
	Sessions []BGSession
	Reason   string
	At       time.Time
}

// OK reports whether the listing succeeded (it may still be empty).
func (r BGResult) OK() bool { return r.Reason == "" }

// ListBackground runs the agents command once and returns the background
// sessions. It never returns an error: a missing or old claude, a
// timeout, a failing gateway or unparsable output all yield an empty list
// and a reason.
func (l BGLister) ListBackground(ctx context.Context) BGResult {
	bin := l.Bin
	if bin == "" {
		bin = "claude"
	}
	timeout := l.Timeout
	if timeout <= 0 {
		timeout = BGDefaultTimeout
	}
	run := l.Run
	if run == nil {
		run = ExecBGRunner
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out, err := run(cctx, bin, "agents", "--json")
	res := BGResult{At: time.Now()}
	if err != nil {
		res.Reason = bgReason(cctx, err)
		return res
	}
	all, perr := ParseAgentsJSON(out)
	if perr != nil {
		res.Reason = BGReasonUnsupported
		return res
	}
	res.Sessions = BackgroundOnly(all)
	return res
}

func bgReason(ctx context.Context, err error) string {
	var exitErr *BGExitError
	switch {
	case errors.Is(err, exec.ErrNotFound), errors.Is(err, syscall.ENOENT):
		return BGReasonNotFound
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded):
		return BGReasonTimeout
	case errors.Is(err, context.Canceled):
		return BGReasonFailed + ": canceled"
	case errors.Is(err, errOutputTooLarge):
		return BGReasonTooLarge
	case errors.As(err, &exitErr):
		msg := strings.ToLower(exitErr.Stderr)
		if strings.Contains(msg, "unknown command") || strings.Contains(msg, "unknown option") ||
			strings.Contains(msg, "unknown argument") || strings.Contains(msg, "too many arguments") {
			return BGReasonUnsupported
		}
		detail := cleanBGField(firstLine(exitErr.Stderr))
		if detail == "" {
			detail = "exit status " + strconv.Itoa(exitErr.Code)
		}
		return BGReasonFailed + ": " + truncateRunes(detail, 120)
	default:
		return BGReasonFailed + ": " + truncateRunes(cleanBGField(err.Error()), 120)
	}
}

// ExecBGRunner is the default BGRunner: it runs bin in its own process
// group with stdin from /dev/null, kills the whole group when ctx ends,
// caps stdout at 4 MiB and returns a *BGExitError on a non-zero exit.
func ExecBGRunner(ctx context.Context, bin string, args ...string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = time.Second
	stdout := &limitedBuffer{max: maxAgentsOutput}
	stderr := &limitedBuffer{max: maxAgentsStderr}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	err := cmd.Run()
	if stdout.overflow {
		return nil, errOutputTooLarge
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return nil, &BGExitError{Code: ee.ExitCode(), Stderr: stderr.buf.String()}
		}
		return nil, err
	}
	return stdout.buf.Bytes(), nil
}

// limitedBuffer keeps at most max bytes and discards the rest (so the
// child never blocks on a full pipe); overflow records that bytes were
// dropped.
type limitedBuffer struct {
	buf      bytes.Buffer
	max      int
	overflow bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	room := b.max - b.buf.Len()
	if len(p) > room {
		b.overflow = true
		if room > 0 {
			b.buf.Write(p[:room])
		}
		return len(p), nil
	}
	return b.buf.Write(p)
}

// BGCache rate-limits ListBackground: Get reuses the last result for
// MinInterval (failures included, so a missing claude is not retried on
// every tick), Refresh runs it on demand at most once per 2 s, and
// concurrent callers share one run.
type BGCache struct {
	Lister      BGLister
	MinInterval time.Duration // 0 means BGMinInterval
	Now         func() time.Time

	mu      sync.Mutex
	last    BGResult
	have    bool
	running chan struct{}
}

// Get returns the cached result when it is younger than MinInterval and
// otherwise runs the agents command.
func (c *BGCache) Get(ctx context.Context) BGResult {
	iv := c.MinInterval
	if iv <= 0 {
		iv = BGMinInterval
	}
	return c.get(ctx, iv)
}

// Refresh runs the agents command unless the cached result is younger
// than 2 s (on-demand refresh from the UI).
func (c *BGCache) Refresh(ctx context.Context) BGResult {
	return c.get(ctx, bgOnDemandInterval)
}

// Last returns the cached result without running anything.
func (c *BGCache) Last() (BGResult, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.last, c.have
}

func (c *BGCache) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *BGCache) get(ctx context.Context, maxAge time.Duration) BGResult {
	for {
		c.mu.Lock()
		if c.have && c.now().Sub(c.last.At) < maxAge {
			r := c.last
			c.mu.Unlock()
			return r
		}
		if wait := c.running; wait != nil {
			c.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return BGResult{Reason: BGReasonFailed + ": canceled", At: c.now()}
			}
		}
		done := make(chan struct{})
		c.running = done
		c.mu.Unlock()

		r := c.Lister.ListBackground(ctx)
		r.At = c.now()

		c.mu.Lock()
		c.last, c.have = r, true
		c.running = nil
		c.mu.Unlock()
		close(done)
		return r
	}
}

// looseString reads a JSON string or number as text; anything else is "".
func looseString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var n json.Number
	if json.Unmarshal(raw, &n) == nil {
		return n.String()
	}
	return ""
}

// looseLabel is looseString that also reads an object's "type", "kind" or
// "tool" field, for fields a newer claude may turn into objects.
func looseLabel(raw json.RawMessage) string {
	if s := looseString(raw); s != "" {
		return s
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return ""
	}
	for _, k := range []string{"type", "kind", "tool", "name"} {
		if s := looseString(m[k]); s != "" {
			return s
		}
	}
	return ""
}

func looseInt(raw json.RawMessage) int {
	s := looseString(raw)
	if s == "" {
		return 0
	}
	if n, err := strconv.Atoi(s); err == nil {
		return n
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil && f >= 0 && f < 1<<31 {
		return int(f)
	}
	return 0
}

// looseTime reads Unix milliseconds (number or numeric string) or an
// RFC 3339 string.
func looseTime(raw json.RawMessage) time.Time {
	s := looseString(raw)
	if s == "" {
		return time.Time{}
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		if f <= 0 || f > 1e15 {
			return time.Time{}
		}
		return time.UnixMilli(int64(f))
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t
	}
	return time.Time{}
}

// cleanBGField makes external text safe to draw: invalid UTF-8 is
// replaced, control characters (ESC, C1), line/paragraph separators and
// bidi controls become spaces, the result is trimmed and capped.
func cleanBGField(s string) string {
	s = strings.ToValidUTF8(s, "�")
	s = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsControl(r),
			r == ' ', r == ' ',
			r >= '‪' && r <= '‮',
			r >= '⁦' && r <= '⁩',
			r == '‎', r == '‏', r == '؜':
			return ' '
		}
		return r
	}, s)
	return truncateRunes(strings.TrimSpace(s), maxBGField)
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return s
}

func truncateRunes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	i := 0
	for j := range s {
		if i == n {
			return s[:j]
		}
		i++
	}
	return s
}
