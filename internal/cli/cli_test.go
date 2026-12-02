package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"charm.land/lipgloss/v2"

	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/doctor"
	"github.com/ChahwanSong/adhoc/internal/paths"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/testutil"
)

// fakeDaemon records every RPC and answers state.get with snap.
type fakeDaemon struct {
	mu     sync.Mutex
	calls  []string // "method params-json"
	snap   rpc.Snapshot
	fail   string          // method that returns an error
	events []rpc.EventView // session.events result
	kill   rpc.KillResult  // session.kill result
	// results answers other methods (v0.9 report, usage, bg commands).
	results map[string]any
	// errs makes a method fail with that message (v0.10.5 tests).
	errs map[string]string
	pid  int // daemon.ping's PID (0: 1)
	// delay makes a method answer that late (a busy daemon).
	delay map[string]time.Duration
}

// setPID changes the PID daemon.ping reports (a restarted daemon).
func (f *fakeDaemon) setPID(pid int) {
	f.mu.Lock()
	f.pid = pid
	f.mu.Unlock()
}

func (f *fakeDaemon) Handle(_ context.Context, method string, params json.RawMessage) (any, error) {
	f.mu.Lock()
	d := f.delay[method]
	f.mu.Unlock()
	time.Sleep(d)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, strings.TrimSpace(method+" "+string(params)))
	if method == f.fail {
		return nil, errors.New("boom")
	}
	if msg, ok := f.errs[method]; ok {
		return nil, errors.New(msg)
	}
	switch method {
	case rpc.MethodStateGet:
		return f.snap, nil
	case rpc.MethodSessionNew:
		return rpc.NewResult{ID: "0123456789abcdef"}, nil
	case rpc.MethodPing:
		return rpc.PingResult{Version: "test", PID: max(f.pid, 1)}, nil
	case rpc.MethodSessionEvents:
		return rpc.EventsResult{Events: f.events}, nil
	case rpc.MethodSessionKill:
		return f.kill, nil
	case rpc.MethodFlowStart:
		return rpc.FlowStartResult{Window: "@9", Started: true}, nil
	}
	if r, ok := f.results[method]; ok {
		return r, nil
	}
	return nil, nil
}

func (f *fakeDaemon) Subscribe() (<-chan rpc.Snapshot, func()) {
	ch := make(chan rpc.Snapshot, 1)
	ch <- f.snap
	return ch, func() {}
}

func (f *fakeDaemon) taken() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := slices.Clone(f.calls)
	f.calls = nil
	return out
}

type testApp struct {
	*app
	out, errb *bytes.Buffer
	vars      map[string]string
	d         *fakeDaemon
}

// newTestApp starts a fake daemon on a temp ADHOC_HOME and returns an app
// wired to it.
func newTestApp(t *testing.T) *testApp {
	t.Helper()
	root := testutil.ShortTempDir(t)
	vars := map[string]string{
		"HOME":              filepath.Join(root, "home"),
		"ADHOC_HOME":        filepath.Join(root, "h"),
		"ADHOC_SOCKET":      "adhoc-test-cli",
		"ADHOC_CLAUDE_HOME": filepath.Join(root, "claude"),
	}
	ta := &testApp{out: &bytes.Buffer{}, errb: &bytes.Buffer{}, vars: vars, d: &fakeDaemon{}}
	ta.app = &app{
		version: "v9.9.9",
		stdin:   strings.NewReader(""),
		stdout:  ta.out,
		stderr:  ta.errb,
		getenv:  func(k string) string { return vars[k] },
		environ: func() []string { return nil },
	}
	p, err := ta.paths()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = rpc.Serve(ctx, p.CtlSocket, ta.d) }()
	t.Cleanup(func() { cancel(); <-done })
	deadline := time.Now().Add(5 * time.Second)
	for {
		if c, err := rpc.Dial(p.CtlSocket, 100*time.Millisecond); err == nil {
			c.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("fake daemon did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	return ta
}

func (ta *testApp) exec(args ...string) int {
	ta.out.Reset()
	ta.errb.Reset()
	return ta.exitCode(args, ta.run(args))
}

func TestCommandsSendRPCs(t *testing.T) {
	ta := newTestApp(t)
	work := t.TempDir()
	cases := []struct {
		args []string
		want []string
	}{
		{[]string{"new", "--name", "a b", "--cwd", work, "--profile", "orchestrator", "--trust"},
			[]string{`session.new {"name":"a b","cwd":"` + work + `","profile":"orchestrator","trust":true}`}},
		{[]string{"new", "--cwd", work}, []string{`session.new {"name":"` + filepath.Base(work) + `","cwd":"` + work + `"}`}},
		{[]string{"show", "foo"}, []string{`session.show {"id":"foo"}`}},
		{[]string{"kill", "foo", "--yes"}, []string{`session.kill {"id":"foo"}`}},
		{[]string{"kill", "-y", "foo"}, []string{`session.kill {"id":"foo"}`}},
		{[]string{"resume"}, []string{`session.resume {"id":""}`}},
		{[]string{"resume", "foo"}, []string{`session.resume {"id":"foo"}`}},
		{[]string{"rename", "foo", "새 이름"}, []string{`session.rename {"id":"foo","name":"새 이름"}`}},
		{[]string{"focus", "toggle"}, []string{`ui.focus {"target":"toggle"}`}},
		{[]string{"nav", "next"}, []string{"session.next"}},
		{[]string{"nav", "prev"}, []string{"session.prev"}},
		{[]string{"nav", "attention"}, []string{"session.attention"}},
		{[]string{"nav", "jump", "3"}, []string{`session.jump {"index":3}`}},
		{[]string{"theme", "light"}, []string{`ui.theme {"name":"light"}`}},
		{[]string{"grid", "toggle"}, []string{`grid.toggle {}`}},
		{[]string{"grid", "toggle", "a", "b"}, []string{`grid.toggle {"ids":["a","b"]}`}},
		{[]string{"orchestrate"}, []string{`session.orchestrate {"id":""}`}},
		{[]string{"orchestrate", "toggle", ""}, []string{`session.orchestrate {"id":""}`}},
		{[]string{"orchestrate", "on", "foo"}, []string{`session.orchestrate {"id":"foo","on":true}`}},
		{[]string{"orchestrate", "off"}, []string{`session.orchestrate {"id":"","on":false}`}},
		{[]string{"orchestrate", "foo"}, []string{`session.orchestrate {"id":"foo"}`}},
		// A session named like a verb is reached with an explicit verb.
		{[]string{"orchestrate", "toggle", "off"}, []string{`session.orchestrate {"id":"off"}`}},
		{[]string{"hook-tmux", "died", "%7", "0", "9"}, []string{`tmux.event {"kind":"died","pane":"%7","status":0,"signal":9}`}},
		{[]string{"hook-tmux", "died", "%7", "", "x"}, []string{`tmux.event {"kind":"died","pane":"%7","status":0,"signal":0}`}},
	}
	for _, c := range cases {
		if code := ta.exec(c.args...); code != 0 {
			t.Errorf("%v: exit %d, stderr %q", c.args, code, ta.errb)
			continue
		}
		if got := ta.d.taken(); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%v: calls %q, want %q", c.args, got, c.want)
		}
	}
}

// TestThemeLists: `adhoc theme` lists the themes and marks the daemon's
// active one (a runtime switch), not just the configured one.
func TestThemeLists(t *testing.T) {
	ta := newTestApp(t)
	ta.d.snap.Theme = "contrast"
	if code := ta.exec("theme"); code != 0 {
		t.Fatalf("exit %d: %s", code, ta.errb)
	}
	want := "  tokyonight  for dark terminal backgrounds\n" +
		"  catppuccin  for dark terminal backgrounds\n" +
		"  light       for light terminal backgrounds\n" +
		"* contrast    for dark terminal backgrounds\n"
	if got := ta.out.String(); got != want {
		t.Errorf("theme output =\n%s\nwant\n%s", got, want)
	}
}

func TestNewPrintsID(t *testing.T) {
	ta := newTestApp(t)
	if code := ta.exec("new", "--name", "x", "--cwd", t.TempDir()); code != 0 {
		t.Fatalf("exit %d: %s", code, ta.errb)
	}
	if got := strings.TrimSpace(ta.out.String()); got != "0123456789abcdef" {
		t.Errorf("stdout %q", got)
	}
	// The folder is not trusted (no claude.json): say where the session
	// waits (field demo core I6); --trust needs no note.
	if !strings.Contains(ta.errb.String(), "note: claude does not trust") || !strings.Contains(ta.errb.String(), "--trust") {
		t.Errorf("no trust note: %q", ta.errb)
	}
	ta.errb.Reset()
	if code := ta.exec("new", "--name", "y", "--cwd", t.TempDir(), "--trust"); code != 0 || strings.Contains(ta.errb.String(), "note:") {
		t.Errorf("--trust: exit %d, stderr %q", code, ta.errb)
	}
}

func TestUsageErrors(t *testing.T) {
	ta := newTestApp(t)
	for _, args := range [][]string{
		{"bogus"},
		{"nav"},
		{"nav", "jump", "0"},
		{"nav", "sideways"},
		{"show"},
		{"rename", "only-one"},
		{"focus", "elsewhere"},
		{"kill", "foo"}, // not interactive, no --yes
		{"hook-tmux", "died", "7", "0", "0"},
		{"hook-tmux", "exited", "%7", "0", "0"},
		{"list", "extra"},
		{"new", "--bogus"},
		{"form", "nope"},
		{"grid"},
		{"grid", "toggle", "1", "2", "3", "4", "5"},
		{"theme", "a", "b"},
		{"--no-attach", "extra"},
	} {
		if code := ta.exec(args...); code != 2 {
			t.Errorf("%v: exit %d, want 2 (stderr %q)", args, code, ta.errb)
		}
	}
	if calls := ta.d.taken(); len(calls) != 0 {
		t.Errorf("usage errors sent RPCs: %q", calls)
	}
}

func TestRemoteErrorExits1(t *testing.T) {
	ta := newTestApp(t)
	ta.d.fail = rpc.MethodSessionShow
	if code := ta.exec("show", "x"); code != 1 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(ta.errb.String(), "boom") {
		t.Errorf("stderr %q", ta.errb)
	}
}

func TestKillConfirm(t *testing.T) {
	ta := newTestApp(t)
	ta.interactive = true
	ta.stdin = strings.NewReader("n\n")
	if code := ta.exec("kill", "foo"); code != 1 {
		t.Errorf("declined kill: exit %d", code)
	}
	if calls := ta.d.taken(); len(calls) != 0 {
		t.Errorf("declined kill sent %q", calls)
	}
	ta.stdin = strings.NewReader("yes\n")
	if code := ta.exec("kill", "foo"); code != 0 {
		t.Errorf("confirmed kill: exit %d (%s)", code, ta.errb)
	}
	if calls := ta.d.taken(); len(calls) != 1 {
		t.Errorf("confirmed kill sent %q", calls)
	}
}

func TestList(t *testing.T) {
	ta := newTestApp(t)
	ta.d.snap = rpc.Snapshot{
		Version: "x", Shown: "bbbb2222",
		Sessions: []rpc.SessionView{
			{ID: "aaaa1111", Short: "aaaa1111", Name: "alpha", State: "working", Cwd: "/w", Index: 1,
				Git: &rpc.GitView{Branch: "main", Dirty: true, Ahead: 2}},
			{ID: "bbbb2222", Short: "bbbb2222", Name: "beta", State: "done", Unread: true, Cwd: "/w", Index: 2},
		},
		Counts: map[string]int{"working": 1, "done": 1},
	}
	if code := ta.exec("list", "--json"); code != 0 {
		t.Fatalf("exit %d", code)
	}
	var got rpc.Snapshot
	if err := json.Unmarshal(ta.out.Bytes(), &got); err != nil {
		t.Fatalf("list --json: %v\n%s", err, ta.out)
	}
	if !reflect.DeepEqual(got, ta.d.snap) {
		t.Errorf("snapshot %+v", got)
	}
	if code := ta.exec("list"); code != 0 {
		t.Fatalf("exit %d", code)
	}
	lines := strings.Split(strings.TrimSpace(ta.out.String()), "\n")
	if len(lines) != 3 || !strings.Contains(lines[1], "alpha") || !strings.Contains(lines[1], "main*↑2") || !strings.HasPrefix(lines[2], "*") ||
		!strings.Contains(lines[2], "done*") {
		t.Errorf("table:\n%s", ta.out)
	}
	ta.d.snap = rpc.Snapshot{}
	ta.exec("list")
	if !strings.Contains(ta.out.String(), "no sessions") {
		t.Errorf("empty list: %q", ta.out)
	}
}

func TestDaemonDownIsError(t *testing.T) {
	root := testutil.ShortTempDir(t)
	a := &app{
		stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{},
		getenv: func(k string) string {
			return map[string]string{"HOME": root, "ADHOC_HOME": root, "ADHOC_SOCKET": "adhoc-test-none"}[k]
		},
	}
	if code := a.exitCode(nil, a.run([]string{"nav", "next"})); code != 1 {
		t.Errorf("exit %d", code)
	}
	if !strings.Contains(a.stderr.(*bytes.Buffer).String(), "daemon not reachable") {
		t.Errorf("stderr %q", a.stderr)
	}
}

func TestVersionAndHelp(t *testing.T) {
	ta := newTestApp(t)
	if ta.exec("version"); ta.out.String() != "adhoc v9.9.9\n" {
		t.Errorf("version %q", ta.out)
	}
	for _, h := range []string{"help", "--help", "-h"} {
		if code := ta.exec(h); code != 0 || !strings.Contains(ta.out.String(), "adhoc new") {
			t.Errorf("%s: exit %d %q", h, code, ta.out)
		}
	}
}

func TestParseFlagsInterleaved(t *testing.T) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	yes := fs.Bool("yes", false, "")
	name := fs.String("name", "", "")
	pos, err := parseFlags(fs, []string{"a", "--yes", "b", "--name", "n", "--", "--c"})
	if err != nil {
		t.Fatal(err)
	}
	if !*yes || *name != "n" || !reflect.DeepEqual(pos, []string{"a", "b", "--c"}) {
		t.Errorf("yes=%v name=%q pos=%q", *yes, *name, pos)
	}
}

// TestWriteColumnsWideNames: columns line up by display width, so a Korean
// (double-width) name does not shift the following columns.
func TestWriteColumnsWideNames(t *testing.T) {
	var b bytes.Buffer
	writeColumns(&b, [][]string{
		{"NAME", "STATE"},
		{"한글 세션", "idle"},
		{"plain-name", "done"},
	}, 2)
	lines := strings.Split(strings.TrimRight(b.String(), "\n"), "\n")
	col := func(l string) int { return lipgloss.Width(l[:strings.LastIndex(l, " ")+1]) }
	if col(lines[1]) != col(lines[2]) || col(lines[0]) != col(lines[2]) {
		t.Errorf("STATE column misaligned:\n%s", b.String())
	}
}

func TestServerEnv(t *testing.T) {
	parent := []string{
		"PATH=/bin", "HOME=/h", "CLAUDECODE=1", "CLAUDE_CODE_SESSION_ID=x", "TMUX=/tmp/x,1,0",
		"TMUX_PANE=%1", "FAKECLAUDE_LOG=/l", "RANDOM_VAR=1", "ADHOC_HOME=/stale",
	}
	vars := map[string]string{"ADHOC_HOME": "/ah", "ADHOC_CLAUDE": "/fc", "ADHOC_CONFIG": "/c.toml"}
	env := serverEnv(parent, []string{"FAKECLAUDE_*", "ADHOC_*"}, func(k string) string { return vars[k] }, "adhoc-test-x")
	want := []string{"PATH=/bin", "HOME=/h", "FAKECLAUDE_LOG=/l", "ADHOC_HOME=/ah", "ADHOC_CLAUDE=/fc", "ADHOC_CONFIG=/c.toml", "ADHOC_SOCKET=adhoc-test-x"}
	if !reflect.DeepEqual(env, want) {
		t.Errorf("env\n got %q\nwant %q", env, want)
	}
}

func TestFindSession(t *testing.T) {
	s := rpc.Snapshot{Sessions: []rpc.SessionView{
		{ID: "abcd1111", Name: "b"},
		{ID: "b0000000", Name: "abcd"},
		{ID: "abce2222", Name: "c"},
	}}
	for ref, want := range map[string]string{
		"abcd1111": "abcd1111", // exact id
		"b":        "abcd1111", // name beats id prefix
		"abcd":     "b0000000", // name beats id prefix
		"abce":     "abce2222", // unique prefix
	} {
		if v, ok := findSession(s, ref); !ok || v.ID != want {
			t.Errorf("findSession(%q) = %q, %v; want %q", ref, v.ID, ok, want)
		}
	}
	for _, ref := range []string{"abc", "zzz", ""} {
		if v, ok := findSession(s, ref); ok {
			t.Errorf("findSession(%q) = %q, want no match", ref, v.ID)
		}
	}
}

func TestProfileNames(t *testing.T) {
	cfg := config.Default()
	cfg.Profiles["zeta"] = config.Profile{}
	cfg.Profiles["alpha"] = config.Profile{}
	if got, want := profileNames(cfg), []string{"default", "alpha", "orchestrator", "zeta"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %q want %q", got, want)
	}
	cfg.Claude.DefaultProfile = "zeta"
	if got, want := profileNames(cfg), []string{"zeta", "alpha", "default", "orchestrator"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %q want %q", got, want)
	}
}

func TestProfileSummary(t *testing.T) {
	for _, c := range []struct {
		p    config.Profile
		want string
	}{
		{config.Profile{}, "your Claude settings · orchestration off"},
		{config.Profile{MCP: "inherit"}, "your Claude settings · orchestration off"},
		{config.Profile{Model: "haiku", PermissionMode: "plan", MCP: "none", Orchestrate: true},
			"model haiku · permissions plan · no MCP · orchestration on"},
		{config.Profile{MCP: "/etc/adhoc/mcp.json", ExtraArgs: []string{"--verbose"}}, "MCP mcp.json · --verbose · orchestration off"},
		{config.Profile{Orchestrate: true, MaxSubagents: 4}, "your Claude settings · orchestration on · ≤4 subagents"},
		{config.Profile{MaxSubagents: -1}, "your Claude settings · orchestration off · claude's subagent cap"},
		{config.Profile{MaxSubagents: config.DefaultMaxSubagents}, "your Claude settings · orchestration off"},
	} {
		if got := profileSummary(c.p); got != c.want {
			t.Errorf("profileSummary(%+v) = %q, want %q", c.p, got, c.want)
		}
	}
	cfg := config.Default()
	d := newFormDefaults(paths.Paths{ClaudeJSON: "/x/.claude.json"}, cfg, "/work")
	if d.Cwd != "/work" || d.ClaudeJSON != "/x/.claude.json" || len(d.Summaries) != len(d.Profiles) ||
		d.Summaries["orchestrator"] != "your Claude settings · orchestration on" {
		t.Errorf("newFormDefaults = %+v", d)
	}
}

func TestWSLWarning(t *testing.T) {
	files := map[string]string{"/proc/version": "Linux version 6.8.0-49-generic"}
	vars := map[string]string{}
	env := doctor.Env{
		Getenv: func(k string) string { return vars[k] },
		ReadFile: func(name string) ([]byte, error) {
			if s, ok := files[name]; ok {
				return []byte(s), nil
			}
			return nil, os.ErrNotExist
		},
		Glob: func(string) ([]string, error) { return nil, nil },
	}
	if msg := wslWarning(env); msg != "" {
		t.Errorf("non-WSL warned: %q", msg)
	}
	files["/proc/version"] = "Linux version 6.6.87.2-microsoft-standard-WSL2"
	vars[doctor.EnvWSLConfig] = "/w/.wslconfig"
	for body, warn := range map[string]bool{
		"[general]\n instanceIdleTimeout = -1 # keep alive\n": false,
		"[general]\ninstanceIdleTimeout=60000\n":              true,
		"[general]\n# instanceIdleTimeout=-1\n":               true,
		"[wsl2]\ninstanceIdleTimeout=-1\n":                    true,
	} {
		files["/w/.wslconfig"] = body
		if msg := wslWarning(env); (msg != "") != warn || (warn && !strings.Contains(msg, "adhoc setup-wsl")) {
			t.Errorf("%q: warning %q", body, msg)
		}
	}
	delete(files, "/w/.wslconfig")
	if msg := wslWarning(env); msg == "" {
		t.Error("missing .wslconfig did not warn")
	}
}

func TestLogErrorWhenNotTerminal(t *testing.T) {
	ta := newTestApp(t)
	ta.d.fail = rpc.MethodSessionNext
	ta.exec("nav", "next")
	p, _ := ta.paths()
	data, err := os.ReadFile(filepath.Join(p.LogDir, "cli.log"))
	if err != nil || !strings.Contains(string(data), "adhoc nav next: boom") {
		t.Errorf("cli.log = %q, %v", data, err)
	}
}

// TestOrchestrateStatus: `adhoc orchestrate status` reads the flag of the
// shown (or named) session and changes nothing (field demo orch I5).
func TestOrchestrateStatus(t *testing.T) {
	ta := newTestApp(t)
	ta.d.snap = rpc.Snapshot{Shown: "aaaa1111", Sessions: []rpc.SessionView{
		{ID: "aaaa1111", Name: "api", Orchestrate: true}, {ID: "bbbb2222", Name: "web"}}}
	if code := ta.exec("orchestrate", "status"); code != 0 || !strings.Contains(ta.out.String(), "orchestration on (session api") {
		t.Errorf("status: exit %d, out %q, err %q", code, ta.out, ta.errb)
	}
	ta.out.Reset()
	if code := ta.exec("orchestrate", "status", "web"); code != 0 || !strings.Contains(ta.out.String(), "orchestration off (session web") {
		t.Errorf("status web: exit %d, out %q", code, ta.out)
	}
	for _, c := range ta.d.calls {
		if strings.HasPrefix(c, rpc.MethodSessionOrchestrate) {
			t.Errorf("status changed the flag: %s", c)
		}
	}
}
