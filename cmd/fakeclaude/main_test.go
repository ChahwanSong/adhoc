package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/claude"
)

var binPath string

func TestMain(m *testing.M) {
	// Hook commands in test plugins run this test binary as a recorder.
	if out := os.Getenv(recorderEnv); out != "" {
		os.Exit(recordHook(out))
	}
	dir, err := os.MkdirTemp("", "fakeclaude-bin-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	binPath = filepath.Join(dir, "fakeclaude")
	out, err := exec.Command("go", "build", "-o", binPath, ".").CombinedOutput()
	if err != nil {
		fmt.Fprintf(os.Stderr, "build fakeclaude: %v\n%s", err, out)
		os.RemoveAll(dir)
		os.Exit(1)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

const testUUID = "0d6e8a5c-3f0e-4a59-9a39-5a1d2b7c9e11"

// cleanEnv is the test process environment without anything that could
// leak a parent Claude session or point at real adhoc/claude state.
func cleanEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(k, "CLAUDE") || strings.HasPrefix(k, "ADHOC_") || strings.HasPrefix(k, "TMUX") ||
			k == "AI_AGENT" || k == "FAKECLAUDE_LOG" || k == "GORACE" {
			continue
		}
		env = append(env, kv)
	}
	// Hook recorders are this test binary; under -race each would sleep
	// 1 s at exit (the race runtime's atexit_sleep_ms) and sync hooks
	// would blow the tests' timeouts.
	return append(env, "GORACE=atexit_sleep_ms=0")
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type env struct {
	home, cwd, log string
}

func newEnv(t *testing.T) env {
	root := t.TempDir()
	e := env{home: filepath.Join(root, "claude-home"), cwd: filepath.Join(root, "work dir"), log: filepath.Join(root, "log.jsonl")}
	if err := os.MkdirAll(e.cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e env) vars(extra ...string) []string {
	return append(cleanEnv(), append([]string{
		"ADHOC_CLAUDE_HOME=" + e.home, "FAKECLAUDE_LOG=" + e.log, "ADHOC_SID=sid-1",
	}, extra...)...)
}

func (e env) transcriptPath(id string) string {
	return filepath.Join(e.home, "projects", projectSlug(e.cwd), id+".jsonl")
}

type proc struct {
	t      *testing.T
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout syncBuffer
	stderr syncBuffer
	done   chan struct{}
	home   string
}

func start(t *testing.T, e env, extraEnv []string, args ...string) *proc {
	t.Helper()
	p := &proc{t: t, done: make(chan struct{}), home: e.home}
	p.cmd = exec.Command(binPath, args...)
	p.cmd.Dir = e.cwd
	p.cmd.Env = e.vars(extraEnv...)
	p.cmd.Stdout = &p.stdout
	p.cmd.Stderr = &p.stderr
	var err error
	if p.stdin, err = p.cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	if err := p.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		_ = p.cmd.Wait()
		close(p.done)
	}()
	t.Cleanup(func() {
		select {
		case <-p.done:
		default:
			_ = p.cmd.Process.Kill()
			<-p.done
		}
	})
	return p
}

func (p *proc) send(line string) {
	p.t.Helper()
	if _, err := io.WriteString(p.stdin, line+"\n"); err != nil {
		p.t.Fatalf("write %q: %v", line, err)
	}
}

func (p *proc) wait(d time.Duration) int {
	p.t.Helper()
	select {
	case <-p.done:
		return p.cmd.ProcessState.ExitCode()
	case <-time.After(d):
		p.t.Fatalf("process did not exit within %v; stdout=%q stderr=%q", d, p.stdout.String(), p.stderr.String())
		return -1
	}
}

func (p *proc) sessionFile() string {
	return filepath.Join(p.home, "sessions", fmt.Sprintf("%d.json", p.cmd.Process.Pid))
}

// status reads this process's entry through claude.ReadSessionsDir, which
// also proves the file format matches what the daemon parses.
func (p *proc) status() (claude.ProcStatus, bool) {
	list, _ := claude.ReadSessionsDir(filepath.Join(p.home, "sessions"))
	for _, ps := range list {
		if ps.PID == p.cmd.Process.Pid {
			return ps, true
		}
	}
	return claude.ProcStatus{}, false
}

func (p *proc) waitStatus(want string, d time.Duration) claude.ProcStatus {
	p.t.Helper()
	var last claude.ProcStatus
	waitFor(p.t, d, func() (bool, string) {
		ps, ok := p.status()
		last = ps
		return ok && ps.Status == want, fmt.Sprintf("status %q (want %q); stderr=%q", ps.Status, want, p.stderr.String())
	})
	return last
}

func waitFor(t *testing.T, d time.Duration, cond func() (bool, string)) {
	t.Helper()
	deadline := time.Now().Add(d)
	for {
		ok, msg := cond()
		if ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %v: %s", d, msg)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestNewSessionWritesSessionsFile(t *testing.T) {
	e := newEnv(t)
	p := start(t, e, nil, "--session-id", testUUID, "-n", "demo", "--model", "haiku")
	ps := p.waitStatus("idle", 5*time.Second)
	if ps.SessionID != testUUID || ps.Name != "demo" || ps.Kind != "interactive" || ps.Cwd != e.cwd {
		t.Errorf("sessions entry = %+v", ps)
	}
	if !claude.ProcStartMatches(ps.PID, ps.ProcStart) {
		t.Errorf("procStart %q does not match /proc/%d/stat", ps.ProcStart, ps.PID)
	}
	if ps.UpdatedAt.IsZero() {
		t.Error("updatedAt missing")
	}
	if _, err := os.Stat(e.transcriptPath(testUUID)); err == nil {
		t.Error("transcript exists before the first prompt")
	}
	if !strings.Contains(p.stdout.String(), "fakeclaude demo 0d6e8a5c") {
		t.Errorf("header missing: %q", p.stdout.String())
	}
	p.stdin.Close()
	if code := p.wait(5 * time.Second); code != 0 {
		t.Errorf("exit code %d after EOF", code)
	}
	if _, err := os.Stat(p.sessionFile()); !os.IsNotExist(err) {
		t.Errorf("sessions file not removed: %v", err)
	}
}

func TestBusyThenIdle(t *testing.T) {
	e := newEnv(t)
	p := start(t, e, nil, "--session-id", testUUID)
	p.waitStatus("idle", 5*time.Second)
	p.send("/fake busy 1")
	p.waitStatus("busy", 2*time.Second)
	p.waitStatus("idle", 3*time.Second)
	if !strings.Contains(p.stdout.String(), "✻ Working…") {
		t.Errorf("busy status line missing: %q", p.stdout.String())
	}
}

func TestTranscriptCreatedOnFirstPrompt(t *testing.T) {
	e := newEnv(t)
	p := start(t, e, nil, "--session-id", testUUID, "-n", "tx")
	p.waitStatus("idle", 5*time.Second)
	if _, ok := claude.FindTranscript(e.home, testUUID); ok {
		t.Fatal("transcript before first prompt")
	}
	p.send("hello there")
	p.waitStatus("busy", 2*time.Second)
	got, ok := claude.FindTranscript(e.home, testUUID)
	if !ok || got != e.transcriptPath(testUUID) {
		t.Fatalf("FindTranscript = %q, %v; want %q", got, ok, e.transcriptPath(testUUID))
	}
	p.waitStatus("idle", 3*time.Second)
	data, err := os.ReadFile(got)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 3 {
		t.Fatalf("transcript lines = %d:\n%s", len(lines), data)
	}
	types := []string{}
	for _, l := range lines {
		var rec map[string]any
		if err := json.Unmarshal([]byte(l), &rec); err != nil {
			t.Fatalf("bad JSON line %q: %v", l, err)
		}
		if rec["sessionId"] != testUUID {
			t.Errorf("sessionId = %v", rec["sessionId"])
		}
		types = append(types, rec["type"].(string))
	}
	if want := []string{"custom-title", "user", "assistant"}; !reflect.DeepEqual(types, want) {
		t.Errorf("record types = %v, want %v", types, want)
	}
	if !strings.Contains(lines[1], "hello there") {
		t.Errorf("user record = %s", lines[1])
	}
}

func TestPositionalPromptIsFirstInput(t *testing.T) {
	e := newEnv(t)
	p := start(t, e, nil, "--session-id", testUUID, "--model", "haiku", "start now")
	waitFor(t, 5*time.Second, func() (bool, string) {
		data, err := os.ReadFile(e.transcriptPath(testUUID))
		return err == nil && strings.Contains(string(data), "start now"), "transcript lacks the prompt"
	})
	p.waitStatus("idle", 3*time.Second)
}

func TestQueuedWhileBusy(t *testing.T) {
	e := newEnv(t)
	p := start(t, e, nil, "--session-id", testUUID)
	p.waitStatus("idle", 5*time.Second)
	p.send("/fake busy 0.5")
	p.send("/fake exit 4")
	p.waitStatus("busy", 2*time.Second)
	if code := p.wait(5 * time.Second); code != 4 {
		t.Errorf("exit code = %d, want 4", code)
	}
}

func TestReusedSessionIDFails(t *testing.T) {
	e := newEnv(t)
	tp := e.transcriptPath(testUUID)
	if err := os.MkdirAll(filepath.Dir(tp), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tp, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p := start(t, e, nil, "--session-id", testUUID, "-n", "dup")
	if code := p.wait(5 * time.Second); code != 1 {
		t.Errorf("exit code = %d, want 1", code)
	}
	if want := "Error: Session ID " + testUUID + " is already in use."; !strings.Contains(p.stderr.String(), want) {
		t.Errorf("stderr = %q, want %q", p.stderr.String(), want)
	}
	if entries, _ := os.ReadDir(filepath.Join(e.home, "sessions")); len(entries) != 0 {
		t.Errorf("sessions dir not empty: %v", entries)
	}
}

func TestResumeMissingFails(t *testing.T) {
	e := newEnv(t)
	p := start(t, e, nil, "--resume", testUUID)
	if code := p.wait(5 * time.Second); code != 1 {
		t.Errorf("exit code = %d, want 1", code)
	}
	if want := "No conversation found with session ID: " + testUUID; !strings.Contains(p.stderr.String(), want) {
		t.Errorf("stderr = %q, want %q", p.stderr.String(), want)
	}
}

func TestResumeExistingKeepsNameAndFile(t *testing.T) {
	e := newEnv(t)
	first := start(t, e, nil, "--session-id", testUUID, "-n", "keep", "remember this")
	first.waitStatus("idle", 5*time.Second)
	waitFor(t, 3*time.Second, func() (bool, string) {
		_, err := os.Stat(e.transcriptPath(testUUID))
		return err == nil, "no transcript"
	})
	first.send("/exit")
	if code := first.wait(5 * time.Second); code != 0 {
		t.Fatalf("first exit = %d", code)
	}

	p := start(t, e, nil, "--resume", testUUID, "again")
	ps := p.waitStatus("idle", 5*time.Second)
	if ps.Name != "keep" || ps.SessionID != testUUID {
		t.Errorf("resumed entry = %+v", ps)
	}
	waitFor(t, 3*time.Second, func() (bool, string) {
		data, _ := os.ReadFile(e.transcriptPath(testUUID))
		return strings.Contains(string(data), "again") && strings.Contains(string(data), "remember this"), string(data)
	})
	if !strings.Contains(p.stdout.String(), "fakeclaude keep 0d6e8a5c") {
		t.Errorf("header = %q", p.stdout.String())
	}
}

func TestExitPrintsResumeHint(t *testing.T) {
	e := newEnv(t)
	p := start(t, e, nil, "--session-id", testUUID)
	p.waitStatus("idle", 5*time.Second)
	p.send("/exit")
	if code := p.wait(5 * time.Second); code != 0 {
		t.Errorf("exit code = %d", code)
	}
	if want := "Resume this session with:\nclaude --resume " + testUUID; !strings.Contains(p.stdout.String(), want) {
		t.Errorf("stdout = %q", p.stdout.String())
	}
	if _, err := os.Stat(p.sessionFile()); !os.IsNotExist(err) {
		t.Errorf("sessions file not removed: %v", err)
	}
}

func TestFakeExitCode(t *testing.T) {
	e := newEnv(t)
	p := start(t, e, nil, "--session-id", testUUID)
	p.send("/fake exit 3")
	if code := p.wait(5 * time.Second); code != 3 {
		t.Errorf("exit code = %d, want 3", code)
	}
	if strings.Contains(p.stdout.String(), "Resume this session") {
		t.Error("crash exit printed the resume hint")
	}
}

func TestPermissionPrompt(t *testing.T) {
	e := newEnv(t)
	p := start(t, e, nil, "--session-id", testUUID)
	p.waitStatus("idle", 5*time.Second)
	p.send("/fake perm")
	ps := p.waitStatus("waiting", 2*time.Second)
	if ps.WaitingFor != "permission prompt" {
		t.Errorf("WaitingFor = %q", ps.WaitingFor)
	}
	p.send("maybe")
	waitFor(t, 2*time.Second, func() (bool, string) {
		return strings.Contains(p.stdout.String(), "answer y or n"), p.stdout.String()
	})
	if ps, _ := p.status(); ps.Status != "waiting" {
		t.Errorf("status after invalid answer = %q", ps.Status)
	}
	p.send("y")
	if ps := p.waitStatus("idle", 2*time.Second); ps.WaitingFor != "" {
		t.Errorf("WaitingFor after approve = %q", ps.WaitingFor)
	}
}

func TestAskWaitsForAnswer(t *testing.T) {
	e := newEnv(t)
	p := start(t, e, nil, "--session-id", testUUID)
	p.waitStatus("idle", 5*time.Second)
	p.send("/fake ask")
	if ps := p.waitStatus("waiting", 2*time.Second); ps.WaitingFor != "input needed" {
		t.Errorf("WaitingFor = %q", ps.WaitingFor)
	}
	p.send("option 2")
	p.waitStatus("busy", 2*time.Second)
	p.waitStatus("idle", 3*time.Second)
}

func TestSIGHUPExits129(t *testing.T) {
	e := newEnv(t)
	p := start(t, e, nil, "--session-id", testUUID)
	p.waitStatus("idle", 5*time.Second)
	if err := p.cmd.Process.Signal(syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	if code := p.wait(5 * time.Second); code != 129 {
		t.Errorf("exit code = %d, want 129", code)
	}
	if _, err := os.Stat(p.sessionFile()); !os.IsNotExist(err) {
		t.Errorf("sessions file not removed: %v", err)
	}
}

type logLine struct {
	Argv         []string `json:"argv"`
	PID          int      `json:"pid"`
	Cwd          string   `json:"cwd"`
	HasClaudeEnv bool     `json:"hasClaudeEnv"`
	ClaudeEnv    []string `json:"claudeEnv"`
	AdhocSid     string   `json:"adhocSid"`
}

func readLog(t *testing.T, path string) []logLine {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []logLine
	for _, l := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var ll logLine
		if err := json.Unmarshal([]byte(l), &ll); err != nil {
			t.Fatalf("bad log line %q: %v", l, err)
		}
		out = append(out, ll)
	}
	return out
}

func TestLogRecordsArgvAndEnv(t *testing.T) {
	e := newEnv(t)
	args := []string{"--resume", testUUID, "--model", "haiku"}
	clean := start(t, e, nil, args...)
	clean.wait(5 * time.Second) // fails: no transcript, but the start is still logged
	leaky := start(t, e, []string{"CLAUDECODE=1", "CLAUDE_CODE_SESSION_ID=x"}, args...)
	leaky.wait(5 * time.Second)

	logs := readLog(t, e.log)
	if len(logs) != 2 {
		t.Fatalf("log lines = %d", len(logs))
	}
	for i, p := range []*proc{clean, leaky} {
		l := logs[i]
		if !reflect.DeepEqual(l.Argv, args) || l.PID != p.cmd.Process.Pid || l.Cwd != e.cwd || l.AdhocSid != "sid-1" {
			t.Errorf("log %d = %+v", i, l)
		}
	}
	if logs[0].HasClaudeEnv || len(logs[0].ClaudeEnv) != 0 {
		t.Errorf("clean start reported leaked env: %+v", logs[0])
	}
	if !logs[1].HasClaudeEnv || !reflect.DeepEqual(logs[1].ClaudeEnv, []string{"CLAUDECODE", "CLAUDE_CODE_SESSION_ID"}) &&
		!reflect.DeepEqual(logs[1].ClaudeEnv, []string{"CLAUDE_CODE_SESSION_ID", "CLAUDECODE"}) {
		t.Errorf("leaky start = %+v", logs[1])
	}
}

// TestLogRecordsMaxSubagents: the subagent cap adhoc sets on purpose (v0.5)
// is logged with its value and not reported as a leaked variable.
func TestLogRecordsMaxSubagents(t *testing.T) {
	e := newEnv(t)
	p := start(t, e, []string{envMaxSubagents + "=7"}, "--resume", testUUID)
	p.wait(5 * time.Second)
	data, err := os.ReadFile(e.log)
	if err != nil {
		t.Fatal(err)
	}
	var l struct {
		HasClaudeEnv bool     `json:"hasClaudeEnv"`
		ClaudeEnv    []string `json:"claudeEnv"`
		MaxSubagents string   `json:"maxSubagents"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(data))), &l); err != nil {
		t.Fatalf("log %q: %v", data, err)
	}
	if l.HasClaudeEnv || len(l.ClaudeEnv) != 0 || l.MaxSubagents != "7" {
		t.Errorf("log = %+v", l)
	}
}

func TestVersionPrintsAndLogsNoStart(t *testing.T) {
	e := newEnv(t)
	for _, arg := range []string{"--version", "-v"} {
		cmd := exec.Command(binPath, arg)
		cmd.Env = e.vars()
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("fakeclaude %s: %v", arg, err)
		}
		if got := strings.TrimSpace(string(out)); got != Version {
			t.Errorf("fakeclaude %s = %q, want %q", arg, got, Version)
		}
	}
	if _, err := os.Stat(e.log); !os.IsNotExist(err) {
		t.Errorf("--version logged a start (stat: %v)", err)
	}
}

func TestProjectSlug(t *testing.T) {
	long := "/home/mason/.claude/jobs/1eda59e7/tmp/spike-identity/long/" +
		strings.Repeat("a", 50) + "/" + strings.Repeat("b", 50) + "/" + strings.Repeat("c", 50) + "/" + strings.Repeat("d", 50)
	tests := map[string]string{
		// Both observed in real ~/.claude/projects (docs/research, spike-identity).
		"/home/user/.claude/jobs/1eda59e7/tmp/spike-plugin/proj": "-home-user--claude-jobs-1eda59e7-tmp-spike-plugin-proj",
		long: "-home-mason--claude-jobs-1eda59e7-tmp-spike-identity-long-" + strings.Repeat("a", 50) + "-" +
			strings.Repeat("b", 50) + "-" + strings.Repeat("c", 40) + "-o1uqt2",
		"/a b+한글":  "-a-b---",
		"/x😀":      "-x--", // one emoji is two UTF-16 units
		"/A_Z.0-9": "-A-Z-0-9",
	}
	for in, want := range tests {
		if got := projectSlug(in); got != want {
			t.Errorf("projectSlug(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}

func TestParseArgs(t *testing.T) {
	o, err := parseArgs([]string{"--resume", testUUID, "-n", "x", "--model=haiku", "--permission-mode", "plan",
		"--mcp-config", "/a.json", "/b.json", "--strict-mcp-config", "--foo", "--", "--not a flag"})
	if err != nil {
		t.Fatal(err)
	}
	want := options{sessionID: testUUID, resume: true, name: "x", model: "haiku", permMode: "plan",
		mcpConfig: []string{"/a.json", "/b.json"}, strictMCP: true, prompt: "--not a flag"}
	if !reflect.DeepEqual(o, want) {
		t.Errorf("parseArgs = %+v\nwant %+v", o, want)
	}
	if _, err := parseArgs([]string{"--session-id", "nope"}); err == nil {
		t.Error("invalid uuid accepted")
	}
	if _, err := parseArgs([]string{"--model"}); err == nil {
		t.Error("missing value accepted")
	}
}

func TestFakeHomeRefusesRealClaudeHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("ADHOC_CLAUDE_HOME", filepath.Join(home, ".claude"))
	if _, err := fakeHome(); err == nil {
		t.Error("fakeHome accepted ~/.claude")
	}
	t.Setenv("ADHOC_CLAUDE_HOME", "")
	if got, err := fakeHome(); err != nil || got != filepath.Join(home, ".claude-fake") {
		t.Errorf("default fakeHome = %q, %v", got, err)
	}
}

// tmuxRun runs tmux on a private test socket with a timeout.
func tmuxRun(t *testing.T, socket string, env []string, args ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "tmux", append([]string{"-L", socket}, args...)...)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	return strings.TrimRight(string(out), "\n"), err
}

// TestRawModeInTmuxPane drives fakeclaude through a real pty: alternate
// screen, the "❯ " prompt, raw-mode editing with multibyte input and the
// resume hint left in a remain-on-exit pane.
func TestRawModeInTmuxPane(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	e := newEnv(t)
	conf := filepath.Join(t.TempDir(), "tmux.conf")
	if err := os.WriteFile(conf, []byte("set -g remain-on-exit on\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	socket := fmt.Sprintf("adhoc-test-fakeclaude-%d", rand.Uint32())
	env := e.vars("TERM=xterm-256color")
	t.Cleanup(func() {
		// kill-server does not always unlink the socket file in tmux 3.4.
		path, _ := tmuxRun(t, socket, env, "display", "-p", "#{socket_path}")
		_, _ = tmuxRun(t, socket, env, "kill-server")
		if strings.HasSuffix(path, "/"+socket) {
			_ = os.Remove(path)
		}
	})
	command := shellJoin(binPath, "--session-id", testUUID, "-n", "tty")
	if out, err := tmuxRun(t, socket, env, "-f", conf, "new-session", "-d", "-s", "t", "-x", "100", "-y", "30",
		"-c", e.cwd, command); err != nil {
		t.Fatalf("new-session: %v %s", err, out)
	}
	paneID, err := tmuxRun(t, socket, env, "display", "-p", "-t", "t", "#{pane_id}")
	if err != nil {
		t.Fatal(err)
	}
	capture := func() string {
		out, _ := tmuxRun(t, socket, env, "capture-pane", "-p", "-S", "-40", "-t", paneID)
		return out
	}
	waitFor(t, 5*time.Second, func() (bool, string) {
		s := capture()
		return strings.Contains(s, "fakeclaude tty 0d6e8a5c") && strings.Contains(s, "\n❯"), s
	})
	if alt, _ := tmuxRun(t, socket, env, "display", "-p", "-t", paneID, "#{alternate_on}"); alt != "1" {
		t.Errorf("alternate_on = %q", alt)
	}

	keys := func(args ...string) {
		t.Helper()
		if out, err := tmuxRun(t, socket, env, append([]string{"send-keys", "-t", paneID}, args...)...); err != nil {
			t.Fatalf("send-keys %v: %v %s", args, err, out)
		}
	}
	keys("-l", "héllo 한글 xyz")
	keys("BSpace", "BSpace", "BSpace", "BSpace")
	waitFor(t, 3*time.Second, func() (bool, string) {
		s := capture()
		return strings.Contains(s, "❯ héllo 한글") && !strings.Contains(s, "xyz"), s
	})
	keys("Enter")
	waitFor(t, 5*time.Second, func() (bool, string) {
		data, _ := os.ReadFile(e.transcriptPath(testUUID))
		return strings.Contains(string(data), `"content":"héllo 한글"`), string(data)
	})
	waitFor(t, 5*time.Second, func() (bool, string) {
		s := capture()
		return strings.Contains(s, "status: idle"), s
	})
	keys("-l", "/exit")
	keys("Enter")
	waitFor(t, 5*time.Second, func() (bool, string) {
		out, _ := tmuxRun(t, socket, env, "display", "-p", "-t", paneID, "#{pane_dead} #{pane_dead_status}")
		// pane_dead_status is sometimes left empty for a fast exit (spike notes).
		return out == "1 0" || out == "1 ", "pane state " + out
	})
	if s := capture(); !strings.Contains(s, "Resume this session with:") || !strings.Contains(s, "claude --resume "+testUUID) {
		t.Errorf("resume hint missing after exit:\n%s", s)
	}
}

func shellJoin(argv ...string) string {
	q := make([]string, len(argv))
	for i, a := range argv {
		q[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
	}
	return strings.Join(q, " ")
}
