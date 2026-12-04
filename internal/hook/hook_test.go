package hook

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/ChahwanSong/adhoc/internal/paths"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/testutil"
)

const fixtureDir = "../../testdata/fixtures/plugin"

func envFunc(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestParseFixtures(t *testing.T) {
	f, err := os.Open(filepath.Join(fixtureDir, "hook-stdin.redacted.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	env := envFunc(map[string]string{EnvSID: "s1", EnvPane: "%7"})
	now := time.Unix(1795876578, 155000000)
	seen := map[string]int{}
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 4<<20)
	for n := 1; sc.Scan(); n++ {
		line := sc.Bytes()
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		ev, err := Parse("", line, env, 4242, now)
		if err != nil {
			t.Fatalf("line %d: %v", n, err)
		}
		if ev.Event == "" || ev.SessionID == "" || ev.Cwd == "" || ev.TranscriptPath == "" {
			t.Errorf("line %d: missing common fields: %+v", n, ev)
		}
		if ev.SID != "s1" || ev.Pane != "%7" || ev.ClaudePID != 4242 || ev.TS != now.UnixNano() {
			t.Errorf("line %d: env fields %q %q %d %d", n, ev.SID, ev.Pane, ev.ClaudePID, ev.TS)
		}
		if ev.Raw != nil {
			t.Errorf("line %d: Raw kept without %s", n, EnvDebug)
		}
		seen[ev.Event]++
		switch ev.Event {
		case PermissionRequest, PreToolUse, PostToolUse, PostToolUseFailure:
			if ev.ToolName == "" {
				t.Errorf("line %d: %s without ToolName", n, ev.Event)
			}
		case SubagentStart:
			if ev.AgentID == "" || ev.AgentType == "" {
				t.Errorf("line %d: SubagentStart without agent: %+v", n, ev)
			}
		case SubagentStop:
			if ev.AgentID == "" {
				t.Errorf("line %d: SubagentStop without AgentID", n)
			}
		case Stop:
			if ev.LastMessage == "" {
				t.Errorf("line %d: Stop without LastMessage", n)
			}
		case Notification:
			if ev.NotificationType == "" || ev.Message == "" {
				t.Errorf("line %d: Notification without type/message: %+v", n, ev)
			}
		case StopFailure:
			if ev.Error == "" {
				t.Errorf("line %d: StopFailure without Error", n)
			}
		case SessionStart:
			if ev.Source == "" {
				t.Errorf("line %d: SessionStart without Source", n)
			}
		case SessionEnd:
			if ev.Reason == "" {
				t.Errorf("line %d: SessionEnd without Reason", n)
			}
		case UserPromptSubmit:
			if ev.PromptHead == "" || len(ev.PromptHead) > MaxPromptHead {
				t.Errorf("line %d: PromptHead %q", n, ev.PromptHead)
			}
		}
		if len(ev.LastMessage) > MaxLastMessage {
			t.Errorf("line %d: LastMessage %d bytes", n, len(ev.LastMessage))
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	for _, ev := range []string{PermissionRequest, SubagentStart, Stop, Notification, StopFailure, PostToolUseFailure, SessionEnd} {
		if seen[ev] == 0 {
			t.Errorf("fixture has no %s line", ev)
		}
	}
}

func TestParseFieldDetails(t *testing.T) {
	env := envFunc(nil)
	now := time.Now()

	// background_tasks counts entries whatever their status.
	ev, err := Parse("Stop", []byte(`{"hook_event_name":"Stop","background_tasks":[{"id":"a","status":"running"},{"id":"b","status":"completed"}],"last_assistant_message":"done"}`), env, 10, now)
	if err != nil || ev.BackgroundTasks != 2 || ev.LastMessage != "done" {
		t.Errorf("Stop = %+v, %v", ev, err)
	}
	ev, _ = Parse("Stop", []byte(`{"background_tasks":[]}`), env, 10, now)
	if ev.BackgroundTasks != 0 || !ev.HasBackgroundTasks {
		t.Errorf("empty background_tasks = %d (present %v)", ev.BackgroundTasks, ev.HasBackgroundTasks)
	}
	for _, payload := range []string{`{}`, `{"background_tasks":null}`} {
		if ev, _ = Parse("Stop", []byte(payload), env, 10, now); ev.HasBackgroundTasks {
			t.Errorf("%s: background_tasks present", payload)
		}
	}

	// The argument wins over hook_event_name; the payload fills it in when
	// the argument is empty.
	ev, _ = Parse("Stop", []byte(`{"hook_event_name":"SubagentStop"}`), env, 10, now)
	if ev.Event != Stop {
		t.Errorf("Event = %q, want argument Stop", ev.Event)
	}
	ev, _ = Parse("", []byte(`{"hook_event_name":"SubagentStop"}`), env, 10, now)
	if ev.Event != SubagentStop {
		t.Errorf("Event = %q, want payload SubagentStop", ev.Event)
	}

	// A non-string error is kept as compact JSON.
	ev, _ = Parse("StopFailure", []byte(`{"error": {"type": "overloaded"}}`), env, 10, now)
	if ev.Error != `{"type":"overloaded"}` {
		t.Errorf("object error = %q", ev.Error)
	}

	// A field of the wrong type is skipped, the rest still decodes.
	ev, err = Parse("Notification", []byte(`{"session_id":"x","message":42,"notification_type":"idle_prompt"}`), env, 10, now)
	if err != nil || ev.SessionID != "x" || ev.NotificationType != NotifyIdlePrompt || ev.Message != "" {
		t.Errorf("type mismatch: %+v, %v", ev, err)
	}

	// Automatic turns survive PromptHead truncation.
	long := TaskNotificationPrefix + strings.Repeat("x", 1000)
	ev, _ = Parse("UserPromptSubmit", []byte(fmt.Sprintf(`{"prompt":%q}`, long)), env, 10, now)
	if !ev.IsAutomaticTurn() || len(ev.PromptHead) != MaxPromptHead {
		t.Errorf("automatic turn: %v, %d bytes", ev.IsAutomaticTurn(), len(ev.PromptHead))
	}

	// ADHOC_HOOK_DEBUG=1 keeps the compacted payload.
	ev, _ = Parse("Stop", []byte("{\n  \"session_id\": \"x\"\n}\n"), envFunc(map[string]string{EnvDebug: "1"}), 10, now)
	if string(ev.Raw) != `{"session_id":"x"}` {
		t.Errorf("Raw = %s", ev.Raw)
	}

	// Errors still return the env fields so the event can be forwarded.
	env2 := envFunc(map[string]string{EnvSID: "s", EnvPane: "%1", "CLAUDE_PID": "77"})
	for _, in := range []string{"", "  \n", "{not json"} {
		ev, err := Parse("Stop", []byte(in), env2, 1, now)
		if err == nil {
			t.Errorf("Parse(%q) succeeded", in)
		}
		if ev.Event != Stop || ev.SID != "s" || ev.Pane != "%1" || ev.ClaudePID != 77 || ev.TS != now.UnixNano() {
			t.Errorf("Parse(%q) base fields = %+v", in, ev)
		}
	}
}

func TestParseTruncatesUTF8(t *testing.T) {
	// 3-byte Hangul syllables never align with the 2000/200-byte limits
	// except by luck, so every cut must back up to a rune boundary.
	msg := "가" + strings.Repeat("안녕하세요 ", 400) // ~6.4 KB
	prompt := "x" + strings.Repeat("한글", 100)  // 601 bytes
	in, _ := json.Marshal(map[string]string{"last_assistant_message": msg, "prompt": prompt})
	ev, err := Parse("Stop", in, envFunc(nil), 10, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		got, full string
		max       int
	}{
		"LastMessage": {ev.LastMessage, msg, MaxLastMessage},
		"PromptHead":  {ev.PromptHead, prompt, MaxPromptHead},
	} {
		if len(tc.got) > tc.max || len(tc.got) < tc.max-3 {
			t.Errorf("%s: %d bytes, want (%d-3, %d]", name, len(tc.got), tc.max, tc.max)
		}
		if !utf8.ValidString(tc.got) {
			t.Errorf("%s: invalid UTF-8 after truncation", name)
		}
		if !strings.HasPrefix(tc.full, tc.got) {
			t.Errorf("%s: not a prefix of the input", name)
		}
	}
	if got := truncate("한", 2); got != "" {
		t.Errorf("truncate(한, 2) = %q", got)
	}
	if got := truncate("ab", 5); got != "ab" {
		t.Errorf("truncate(ab, 5) = %q", got)
	}
}

// testEnv returns a getenv for an isolated ADHOC_HOME and its paths.
func testEnv(t *testing.T, extra map[string]string) (func(string) string, paths.Paths) {
	t.Helper()
	root := testutil.ShortTempDir(t)
	m := map[string]string{"HOME": root, "ADHOC_HOME": root}
	for k, v := range extra {
		m[k] = v
	}
	getenv := envFunc(m)
	p, err := paths.Resolve(getenv)
	if err != nil {
		t.Fatal(err)
	}
	return getenv, p
}

const stopPayload = `{"session_id":"cs-1","transcript_path":"/t.jsonl","cwd":"/w","hook_event_name":"Stop","last_assistant_message":"hi","background_tasks":[]}`

func TestHookSpoolsWhenDaemonDown(t *testing.T) {
	getenv, p := testEnv(t, map[string]string{EnvSID: "sid-1", EnvPane: "%3"})
	var out bytes.Buffer
	start := time.Now()
	code := Run([]string{"Stop"}, strings.NewReader(stopPayload), &out, getenv)
	if el := time.Since(start); el > 300*time.Millisecond {
		t.Errorf("Run took %v with no daemon, want < 300ms", el)
	}
	if code != 0 {
		t.Errorf("Run = %d, want 0", code)
	}
	if out.Len() != 0 {
		t.Errorf("Run wrote to stdout: %q", out.String())
	}
	evs, err := ReadSpool(p.SpoolFile)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 {
		t.Fatalf("spool has %d events, want 1", len(evs))
	}
	if ev := evs[0]; ev.Event != Stop || ev.SID != "sid-1" || ev.Pane != "%3" || ev.SessionID != "cs-1" || ev.LastMessage != "hi" {
		t.Errorf("spooled %+v", ev)
	}
	raw, _ := os.ReadFile(p.SpoolFile)
	if n := bytes.Count(raw, []byte("\n")); n != 1 {
		t.Errorf("spool has %d lines, want 1", n)
	}
	if fi, err := os.Stat(p.SpoolFile); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("spool mode = %v, %v; want 0600", fi.Mode().Perm(), err)
	}
}

func TestHookNeverFails(t *testing.T) {
	// No HOME/ADHOC_HOME: paths cannot resolve, still exit 0 silently.
	var out bytes.Buffer
	if code := Run([]string{"Stop"}, strings.NewReader(stopPayload), &out, envFunc(nil)); code != 0 || out.Len() != 0 {
		t.Errorf("Run without paths = %d, %q", code, out.String())
	}
	// No args, no stdin.
	if code := Run(nil, nil, &out, envFunc(nil)); code != 0 || out.Len() != 0 {
		t.Errorf("Run(nil) = %d, %q", code, out.String())
	}
	// Garbage stdin: the event is still spooled with its env fields.
	getenv, p := testEnv(t, map[string]string{EnvSID: "sid-g"})
	if code := Run([]string{"PreToolUse"}, strings.NewReader("garbage"), &out, getenv); code != 0 {
		t.Errorf("Run(garbage) = %d", code)
	}
	evs, _ := ReadSpool(p.SpoolFile)
	if len(evs) != 1 || evs[0].Event != PreToolUse || evs[0].SID != "sid-g" {
		t.Errorf("garbage spooled %+v", evs)
	}
}

// fakeDaemon records hook.ingest calls and answers err for each.
type fakeDaemon struct {
	err error
	mu  sync.Mutex
	got []Event
	raw []string
}

func (d *fakeDaemon) Handle(_ context.Context, method string, params json.RawMessage) (any, error) {
	if method != rpc.MethodHookIngest {
		return nil, fmt.Errorf("unknown method %q", method)
	}
	var ev Event
	if err := json.Unmarshal(params, &ev); err != nil {
		return nil, err
	}
	d.mu.Lock()
	d.got = append(d.got, ev)
	d.raw = append(d.raw, string(params))
	d.mu.Unlock()
	return nil, d.err
}

func (d *fakeDaemon) Subscribe() (<-chan rpc.Snapshot, func()) {
	ch := make(chan rpc.Snapshot)
	return ch, func() {}
}

func (d *fakeDaemon) events() []Event {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.got)
}

// serve runs d on sock until the test ends and waits until it answers.
func serve(t testing.TB, sock string, d *fakeDaemon) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = rpc.Serve(ctx, sock, d) }()
	t.Cleanup(func() { cancel(); <-done })
	deadline := time.Now().Add(5 * time.Second)
	for {
		if c, err := rpc.Dial(sock, 100*time.Millisecond); err == nil {
			c.Close()
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("fake daemon did not start")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestHookSendsToDaemon(t *testing.T) {
	getenv, p := testEnv(t, map[string]string{EnvSID: "sid-42", EnvPane: "%9"})
	d := &fakeDaemon{}
	serve(t, p.CtlSocket, d)
	var out bytes.Buffer
	if code := Run([]string{"Stop"}, strings.NewReader(stopPayload), &out, getenv); code != 0 {
		t.Fatalf("Run = %d", code)
	}
	if out.Len() != 0 {
		t.Errorf("Run wrote to stdout: %q", out.String())
	}
	evs := d.events()
	if len(evs) != 1 {
		t.Fatalf("daemon got %d events, want 1", len(evs))
	}
	ev := evs[0]
	if ev.Event != Stop || ev.SID != "sid-42" || ev.Pane != "%9" || ev.SessionID != "cs-1" || ev.ClaudePID != os.Getppid() {
		t.Errorf("daemon got %+v", ev)
	}
	if time.Since(ev.Time()) > time.Minute {
		t.Errorf("TS %v not recent", ev.Time())
	}
	if _, err := os.Stat(p.SpoolFile); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("spool written although the daemon answered: %v", err)
	}
}

func TestHookErrorAnswerNotSpooled(t *testing.T) {
	// A daemon that answers with an error (e.g. v0.1 without hook.ingest)
	// has seen the event; replaying it later would only repeat the error.
	getenv, p := testEnv(t, nil)
	d := &fakeDaemon{err: errors.New("unknown method")}
	serve(t, p.CtlSocket, d)
	Run([]string{"Stop"}, strings.NewReader(stopPayload), &bytes.Buffer{}, getenv)
	if len(d.events()) != 1 {
		t.Fatalf("daemon got %d events", len(d.events()))
	}
	if evs, _ := ReadSpool(p.SpoolFile); len(evs) != 0 {
		t.Errorf("spooled %d events after an error answer", len(evs))
	}
}

func TestHookSpoolsWhenDaemonHangs(t *testing.T) {
	getenv, p := testEnv(t, nil)
	if err := os.MkdirAll(filepath.Dir(p.CtlSocket), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", p.CtlSocket)
	if err != nil {
		t.Fatal(err)
	}
	var conns []net.Conn
	var mu sync.Mutex
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, c) // accept, never answer
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		mu.Lock()
		for _, c := range conns {
			c.Close()
		}
		mu.Unlock()
	})
	start := time.Now()
	Run([]string{"PreToolUse"}, strings.NewReader(`{"tool_name":"Bash"}`), &bytes.Buffer{}, getenv)
	if el := time.Since(start); el > DialTimeout+callTimeout+300*time.Millisecond {
		t.Errorf("Run took %v against a hung daemon", el)
	}
	evs, _ := ReadSpool(p.SpoolFile)
	if len(evs) != 1 || evs[0].ToolName != "Bash" {
		t.Errorf("spool = %+v, want the PreToolUse event", evs)
	}
}

// loadAvg is the 1-minute load average, or 0 when unknown.
func loadAvg() float64 {
	b, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return 0
	}
	f := strings.Fields(string(b))
	if len(f) == 0 {
		return 0
	}
	v, _ := strconv.ParseFloat(f[0], 64)
	return v
}

// buildAdhoc builds cmd/adhoc into dir and returns the binary path.
func buildAdhoc(t testing.TB, dir string) string {
	t.Helper()
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not in PATH")
	}
	bin := filepath.Join(dir, "adhoc")
	cmd := exec.Command(gobin, "build", "-o", bin, "./cmd/adhoc")
	cmd.Dir = filepath.Join("..", "..")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build adhoc: %v\n%s", err, out)
	}
	return bin
}

// runHookProcess runs `<bin> hook Stop` once with the Stop payload.
func runHookProcess(bin string, env []string) (time.Duration, error) {
	cmd := exec.Command(bin, "hook", "Stop")
	cmd.Env = env
	cmd.Stdin = strings.NewReader(stopPayload)
	var out bytes.Buffer
	cmd.Stdout = &out
	start := time.Now()
	err := cmd.Run()
	el := time.Since(start)
	if err == nil && out.Len() != 0 {
		err = fmt.Errorf("hook wrote to stdout: %q", out.String())
	}
	return el, err
}

func hookProcessEnv(t testing.TB) ([]string, paths.Paths) {
	root := testutil.ShortTempDir(t)
	env := []string{"HOME=" + root, "ADHOC_HOME=" + root, "PATH=/usr/bin:/bin", EnvSID + "=sid-lat"}
	p, err := paths.Resolve(func(k string) string {
		switch k {
		case "HOME", "ADHOC_HOME":
			return root
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	return env, p
}

func TestHookLatency(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the adhoc binary")
	}
	if la := loadAvg(); la > 4.0 {
		t.Skipf("machine too loaded for a latency test (loadavg %.2f > 4.0)", la)
	}
	bin := buildAdhoc(t, t.TempDir())
	env, p := hookProcessEnv(t)
	d := &fakeDaemon{}
	serve(t, p.CtlSocket, d)

	// Warm the page cache before measuring.
	if _, err := runHookProcess(bin, env); err != nil {
		t.Fatal(err)
	}
	const runs = 50
	times := make([]time.Duration, 0, runs)
	for range runs {
		el, err := runHookProcess(bin, env)
		if err != nil {
			t.Fatal(err)
		}
		times = append(times, el)
	}
	slices.Sort(times)
	p95 := times[(runs*95+99)/100-1]
	t.Logf("adhoc hook: min %v  p50 %v  p95 %v  max %v", times[0], times[runs/2], p95, times[runs-1])
	if p95 >= 15*time.Millisecond {
		if la := loadAvg(); la > 4.0 {
			t.Skipf("p95 %v but machine became loaded (loadavg %.2f)", p95, la)
		}
		t.Errorf("p95 wall time %v, want < 15ms", p95)
	}
	if got := len(d.events()); got != runs+1 {
		t.Errorf("daemon got %d events, want %d", got, runs+1)
	}
	for _, ev := range d.events() {
		if ev.SID != "sid-lat" || ev.Event != Stop {
			t.Errorf("daemon got %+v", ev)
			break
		}
	}
	if evs, _ := ReadSpool(p.SpoolFile); len(evs) != 0 {
		t.Errorf("%d events spooled with a live daemon", len(evs))
	}
}

func BenchmarkHookProcess(b *testing.B) {
	bin := buildAdhoc(b, b.TempDir())
	env, p := hookProcessEnv(b)
	serve(b, p.CtlSocket, &fakeDaemon{})
	for b.Loop() {
		if _, err := runHookProcess(bin, env); err != nil {
			b.Fatal(err)
		}
	}
}
