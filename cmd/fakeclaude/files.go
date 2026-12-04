package main

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"

	"github.com/google/uuid"
)

// session holds the identity and the files fakeclaude maintains.
type session struct {
	home, cwd  string
	id, name   string
	started    time.Time
	procStart  string
	status     string
	waitingFor string
	transcript string // "" until the first prompt (unless resumed)
	lastUUID   string // parentUuid chain for transcript records
	model      string // message.model of assistant records ("" = claude-fake)
}

func (s *session) sessionFilePath() string {
	return filepath.Join(s.home, "sessions", strconv.Itoa(os.Getpid())+".json")
}

func (s *session) ownTranscriptPath() string {
	return filepath.Join(s.home, "projects", projectSlug(s.cwd), s.id+".jsonl")
}

// transcriptPath is the hook payload's transcript_path: the resumed file,
// or this directory's path for the id even before the file exists (as in
// claude).
func (s *session) transcriptPath() string {
	if s.transcript != "" {
		return s.transcript
	}
	return s.ownTranscriptPath()
}

// findTranscript prefers this directory's project, then any project, like
// the recovery rule in docs/research/spikes/identity.md.
func (s *session) findTranscript() (string, bool) {
	if p := s.ownTranscriptPath(); fileExists(p) {
		return p, true
	}
	matches, _ := filepath.Glob(filepath.Join(s.home, "projects", "*", s.id+".jsonl"))
	if len(matches) > 0 {
		return matches[0], true
	}
	return "", false
}

func (s *session) setStatus(status, waitingFor string) {
	s.status, s.waitingFor = status, waitingFor
	if err := s.writeSessionFile(); err != nil {
		fmt.Fprintln(os.Stderr, "fakeclaude:", err)
	}
}

// writeSessionFile writes sessions/<pid>.json in claude's format
// (testdata/fixtures/identity/sessions-pid-*.json), atomically so readers
// never see a partial file.
func (s *session) writeSessionFile() error {
	now := time.Now().UnixMilli()
	rec := map[string]any{
		"pid":             os.Getpid(),
		"sessionId":       s.id,
		"cwd":             s.cwd,
		"startedAt":       s.started.UnixMilli(),
		"procStart":       s.procStart,
		"version":         "fake",
		"kind":            "interactive",
		"entrypoint":      "cli",
		"updatedAt":       now,
		"status":          s.status,
		"statusUpdatedAt": now,
	}
	if s.name != "" {
		rec["name"] = s.name
		rec["nameSource"] = "user"
	}
	if s.waitingFor != "" {
		rec["waitingFor"] = s.waitingFor
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	path := s.sessionFilePath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".tmp")
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (s *session) removeSessionFile() {
	_ = os.Remove(s.sessionFilePath())
}

func (s *session) appendUser(text string) {
	if s.transcript == "" {
		s.transcript = s.ownTranscriptPath()
		if s.name != "" {
			s.appendRecord(map[string]any{"type": "custom-title", "customTitle": s.name, "sessionId": s.id})
		}
	}
	s.appendMessage("user", text)
}

func (s *session) appendAssistant(text string) {
	if s.transcript != "" {
		s.appendMessage("assistant", text)
	}
}

// fakeUsage is the usage every assistant message reports, like the API's
// message.usage: $FAKECLAUDE_USAGE as "input,output,cache_read,cache_write"
// (non-negative integers), default 1200,300,5000,800.
func fakeUsage() map[string]any {
	n := []int64{1200, 300, 5000, 800}
	if parts := strings.Split(os.Getenv("FAKECLAUDE_USAGE"), ","); len(parts) == 4 {
		for i, p := range parts {
			if v, err := strconv.ParseInt(strings.TrimSpace(p), 10, 64); err == nil && v >= 0 {
				n[i] = v
			}
		}
	}
	return map[string]any{"input_tokens": n[0], "output_tokens": n[1],
		"cache_read_input_tokens": n[2], "cache_creation_input_tokens": n[3]}
}

func (s *session) appendMessage(role, text string) {
	id := uuid.NewString()
	msg := map[string]any{"role": role, "content": text}
	if role == "assistant" {
		// Shaped like claude's transcript: the API message id, model and
		// usage (adhoc's usage parser counts it).
		msg["id"] = "msg_fake_" + strings.ReplaceAll(uuid.NewString(), "-", "")
		msg["model"] = cmp.Or(s.model, "claude-fake")
		msg["usage"] = fakeUsage()
	}
	rec := map[string]any{
		"type":       role,
		"uuid":       id,
		"parentUuid": nil,
		"sessionId":  s.id,
		"cwd":        s.cwd,
		"timestamp":  time.Now().UTC().Format(time.RFC3339Nano),
		"message":    msg,
	}
	if s.lastUUID != "" {
		rec["parentUuid"] = s.lastUUID
	}
	s.lastUUID = id
	s.appendRecord(rec)
}

func (s *session) appendRecord(rec map[string]any) {
	line, err := json.Marshal(rec)
	if err == nil {
		err = appendLine(s.transcript, line, 0o700)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "fakeclaude: transcript:", err)
	}
}

// appendLine appends line+"\n" with a single write, creating parent dirs.
func appendLine(path string, line []byte, dirMode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), dirMode); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(line, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// lastCustomTitle returns the name a previous run stored in the transcript,
// so --resume without -n keeps the session name like claude does.
func lastCustomTitle(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	title := ""
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 16<<20)
	for sc.Scan() {
		if !bytes.Contains(sc.Bytes(), []byte(`"custom-title"`)) {
			continue
		}
		var rec struct {
			Type        string `json:"type"`
			CustomTitle string `json:"customTitle"`
		}
		if json.Unmarshal(sc.Bytes(), &rec) == nil && rec.Type == "custom-title" {
			title = rec.CustomTitle
		}
	}
	return title
}

// projectSlug is claude's project directory name for a cwd: every UTF-16
// code unit outside [A-Za-z0-9] becomes '-' (so an emoji becomes "--"); a
// result longer than 200 is cut to 200 and suffixed with
// "-" + base36(abs(int32 Java hashCode of the path)).
func projectSlug(path string) string {
	units := utf16.Encode([]rune(path))
	b := make([]byte, len(units))
	for i, u := range units {
		switch {
		case u >= 'a' && u <= 'z', u >= 'A' && u <= 'Z', u >= '0' && u <= '9':
			b[i] = byte(u)
		default:
			b[i] = '-'
		}
	}
	if len(b) <= 200 {
		return string(b)
	}
	var h int32
	for _, u := range units {
		h = 31*h + int32(u)
	}
	n := int64(h)
	if n < 0 {
		n = -n
	}
	return string(b[:200]) + "-" + strconv.FormatInt(n, 36)
}

// selfProcStart returns field 22 (starttime) of /proc/self/stat.
func selfProcStart() string {
	data, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		return ""
	}
	fields := strings.Fields(string(data[bytes.LastIndexByte(data, ')')+1:]))
	if len(fields) < 20 {
		return ""
	}
	return fields[19]
}

// envMaxSubagents is claude's per-session subagent cap, which adhoc sets
// from the profile's max_subagents (v0.5).
const envMaxSubagents = "CLAUDE_CODE_MAX_CONCURRENT_SUBAGENTS"

// scrubbedEnv lists the parent-Claude variables adhoc must never pass to a
// session pane (plan Global Constraints). CLAUDE_CODE_PLUGIN_DIRS and
// CLAUDE_CODE_MAX_CONCURRENT_SUBAGENTS are not among them: adhoc sets them
// on purpose (v0.2 plugin, v0.5 subagent cap).
func scrubbedEnv() []string {
	var names []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		switch {
		case k == envPluginDirs, k == envMaxSubagents:
		case k == "CLAUDECODE", strings.HasPrefix(k, "CLAUDE_CODE_"),
			k == "CLAUDE_PID", k == "CLAUDE_JOB_DIR", k == "CLAUDE_EFFORT", k == "AI_AGENT":
			names = append(names, k)
		}
	}
	return names
}

// logStart appends the start record to $FAKECLAUDE_LOG. Variable values are
// never logged, only names, except the subagent cap adhoc sets
// (maxSubagents, "" when unset).
func logStart(args []string, cwd string) {
	path := os.Getenv("FAKECLAUDE_LOG")
	if path == "" {
		return
	}
	leaked := scrubbedEnv()
	if args == nil {
		args = []string{}
	}
	if leaked == nil {
		leaked = []string{}
	}
	line, err := json.Marshal(struct {
		Argv         []string `json:"argv"`
		PID          int      `json:"pid"`
		Cwd          string   `json:"cwd"`
		HasClaudeEnv bool     `json:"hasClaudeEnv"`
		ClaudeEnv    []string `json:"claudeEnv"`
		AdhocSid     string   `json:"adhocSid"`
		MaxSubagents string   `json:"maxSubagents,omitempty"`
		TS           int64    `json:"ts"`
	}{args, os.Getpid(), cwd, len(leaked) > 0, leaked, os.Getenv("ADHOC_SID"), os.Getenv(envMaxSubagents), time.Now().UnixNano()})
	if err == nil {
		err = appendLine(path, line, 0o755)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "fakeclaude: log:", err)
	}
}

// keyLogPath is $FAKECLAUDE_KEYLOG, else $FAKECLAUDE_LOG + ".keys" (a
// separate file, so harnesses that read every $FAKECLAUDE_LOG line as a
// start record keep working), else "" (no key log).
func keyLogPath() string {
	if p := os.Getenv("FAKECLAUDE_KEYLOG"); p != "" {
		return p
	}
	if p := os.Getenv("FAKECLAUDE_LOG"); p != "" {
		return p + ".keys"
	}
	return ""
}

// logKey appends {"pid":N,"adhocSid":"...","mode":"trust","key":"Down"} to
// the key log. Keys use tmux send-keys names ("Down", "Enter", "Escape").
func logKey(mode, key string) {
	path := keyLogPath()
	if path == "" {
		return
	}
	line, err := json.Marshal(struct {
		PID      int    `json:"pid"`
		AdhocSid string `json:"adhocSid"`
		Mode     string `json:"mode"`
		Key      string `json:"key"`
	}{os.Getpid(), os.Getenv("ADHOC_SID"), mode, key})
	if err == nil {
		err = appendLine(path, line, 0o755)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "fakeclaude: key log:", err)
	}
}

// orchestrationMarker starts adhoc's orchestration protocol
// (orchestrate.Marker, spelled out because the fake must not import adhoc).
const orchestrationMarker = "[adhoc] Orchestration mode is ON"

// contextLogPath is $FAKECLAUDE_CONTEXTLOG, else $FAKECLAUDE_LOG +
// ".context" (a separate file, like the key log), else "" (no log).
func contextLogPath() string {
	if p := os.Getenv("FAKECLAUDE_CONTEXTLOG"); p != "" {
		return p
	}
	if p := os.Getenv("FAKECLAUDE_LOG"); p != "" {
		return p + ".context"
	}
	return ""
}

// contextRecord is one line of the context log: additionalContext a sync
// hook returned for event. Prompt is the submitted prompt
// (UserPromptSubmit), Source the SessionStart source.
type contextRecord struct {
	PID           int    `json:"pid"`
	AdhocSid      string `json:"adhocSid"`
	SessionID     string `json:"sessionId"`
	Event         string `json:"event"`
	Prompt        string `json:"prompt,omitempty"`
	Source        string `json:"source,omitempty"`
	Orchestration bool   `json:"orchestration"` // the context starts adhoc's protocol
	Context       string `json:"context"`
	TS            int64  `json:"ts"`
}

// logContext appends a contextRecord to the context log.
func logContext(sessionID, event, prompt, source, context string) {
	path := contextLogPath()
	if path == "" {
		return
	}
	line, err := json.Marshal(contextRecord{
		PID: os.Getpid(), AdhocSid: os.Getenv("ADHOC_SID"), SessionID: sessionID, Event: event,
		Prompt: prompt, Source: source, Orchestration: strings.Contains(context, orchestrationMarker),
		Context: context, TS: time.Now().UnixNano(),
	})
	if err == nil {
		err = appendLine(path, line, 0o755)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "fakeclaude: context log:", err)
	}
}

// decisionLogPath is $FAKECLAUDE_DECISIONLOG, else $FAKECLAUDE_LOG +
// ".decisions", else "" (no log).
func decisionLogPath() string {
	if p := os.Getenv("FAKECLAUDE_DECISIONLOG"); p != "" {
		return p
	}
	if p := os.Getenv("FAKECLAUDE_LOG"); p != "" {
		return p + ".decisions"
	}
	return ""
}

// decisionRecord is one line of the decision log: what the sync
// PreToolUse hooks decided about a "/fake bash" tool call. Decision is
// "allow", "ask", "deny", or "" when no hook printed one.
type decisionRecord struct {
	PID       int    `json:"pid"`
	AdhocSid  string `json:"adhocSid"`
	SessionID string `json:"sessionId"`
	Tool      string `json:"tool"`
	Command   string `json:"command"`
	Decision  string `json:"decision"`
	Reason    string `json:"reason,omitempty"`
	TS        int64  `json:"ts"`
	// PermissionMode is the permission_mode the hook was sent ("" =
	// left out); AgentID the subagent that made the call.
	PermissionMode string `json:"permissionMode,omitempty"`
	AgentID        string `json:"agentId,omitempty"`
}

// logDecision appends a decisionRecord to the decision log.
func logDecision(sessionID, tool, command string, d permDecision, mode, agentID string) {
	path := decisionLogPath()
	if path == "" {
		return
	}
	line, err := json.Marshal(decisionRecord{
		PID: os.Getpid(), AdhocSid: os.Getenv("ADHOC_SID"), SessionID: sessionID, Tool: tool,
		Command: command, Decision: d.Decision, Reason: d.Reason, TS: time.Now().UnixNano(),
		PermissionMode: mode, AgentID: agentID,
	})
	if err == nil {
		err = appendLine(path, line, 0o755)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "fakeclaude: decision log:", err)
	}
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// runDetached runs command with /bin/sh in a new session (no controlling
// terminal), stdin /dev/null, stdout and stderr appended to
// $FAKECLAUDE_LOG.run with a final "exit N" line (/fake run).
func runDetached(command string) {
	logPath := os.Getenv("FAKECLAUDE_LOG")
	if logPath == "" {
		return
	}
	f, err := os.OpenFile(logPath+".run", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	cmd := exec.Command("/bin/sh", "-c", command)
	cmd.Stdout, cmd.Stderr = f, f
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	code := 0
	if err := cmd.Run(); err != nil {
		code = -1
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		}
	}
	fmt.Fprintf(f, "exit %d\n", code)
}
