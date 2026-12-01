package daemon

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/claude"
	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/hook"
	"github.com/ChahwanSong/adhoc/internal/paths"
	"github.com/ChahwanSong/adhoc/internal/plugin"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/sshloop"
	"github.com/ChahwanSong/adhoc/internal/status"
	"github.com/ChahwanSong/adhoc/internal/store"
	"github.com/ChahwanSong/adhoc/internal/testutil"
	"github.com/ChahwanSong/adhoc/internal/tmux"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

// stubEnv makes the test binary act as the adhoc binary inside tmux panes
// and hooks: `sidebar`/`placeholder` block, `hook-tmux died …` forwards to
// the daemon like the real CLI.
const stubEnv = "ADHOC_DAEMON_TEST_STUB"

var (
	fakeBin string // fakeclaude built in TestMain
	stubBin string // this test binary
)

func TestMain(m *testing.M) {
	if os.Getenv(stubEnv) == "1" {
		os.Exit(stubMain(os.Args[1:]))
	}
	if _, err := exec.LookPath("tmux"); err != nil {
		fmt.Fprintln(os.Stderr, "daemon tests need tmux")
		os.Exit(1)
	}
	dir, err := os.MkdirTemp("", "adhoc-daemon-test-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fakeBin = filepath.Join(dir, "fakeclaude")
	out, err := exec.Command("go", "build", "-o", fakeBin, "github.com/ChahwanSong/adhoc/cmd/fakeclaude").CombinedOutput()
	if err != nil {
		fmt.Fprintf(os.Stderr, "build fakeclaude: %v\n%s", err, out)
		os.RemoveAll(dir)
		os.Exit(1)
	}
	if stubBin, err = os.Executable(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.RemoveAll(dir)
		os.Exit(1)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func stubMain(args []string) int {
	if len(args) == 0 {
		return 0
	}
	switch args[0] {
	case "sidebar", "placeholder":
		for {
			time.Sleep(time.Hour) // until SIGHUP/SIGTERM from tmux or the test
		}
	case "hook":
		// The plugin's bin/adhoc points at this binary (the daemon installs
		// it with adhocBin = stubBin), so hooks reach the daemon as in prod.
		return hook.Run(args[1:], os.Stdin, os.Stdout, os.Getenv)
	case "ssh-loop":
		// SSH windows run the real ssh-loop (v0.7); ssh is a fake on PATH.
		return sshloop.Main(args[1:], os.Stdin, os.Stdout, os.Stderr, os.Getenv)
	case "flow":
		// Flow windows (v0.8) run a stand-in runner (flows_test.go).
		return flowStubMain(args[1:])
	case "hook-tmux":
		if len(args) != 5 || args[1] != "died" {
			return 2
		}
		var st, sig int
		fmt.Sscan(args[3], &st)
		fmt.Sscan(args[4], &sig)
		p, err := paths.Resolve(os.Getenv)
		if err != nil {
			return 1
		}
		c, err := rpc.Dial(p.CtlSocket, 2*time.Second)
		if err != nil {
			return 1
		}
		defer c.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := c.Call(ctx, rpc.MethodTmuxEvent, rpc.TmuxEventParams{Kind: "died", Pane: args[2], Status: st, Signal: sig}, nil); err != nil {
			return 1
		}
	}
	return 0
}

// testEnv is one private tmux server (socket adhoc-test-daemon-*) laid out
// like the launcher does, plus temp ADHOC_HOME / claude home and a daemon.
type testEnv struct {
	t       *testing.T
	p       paths.Paths
	cfg     config.Config
	tm      *tmux.Client
	cwd     string
	logPath string
	root    string // short temp dir holding everything
	hooks   bool   // sessions load the adhoc plugin
	// beforeRun, if set, adjusts each Daemon between New and Run.
	beforeRun func(*Daemon)
	// noViewer keeps the real attached-terminal check (none is attached
	// to a test server): a shown session then counts as unseen.
	noViewer bool

	d      *Daemon
	cancel context.CancelFunc
	done   chan error
	c      *rpc.Client
}

func randHex(t *testing.T) string {
	b := make([]byte, 5)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

// envOpt adjusts a testEnv before its tmux server starts.
type envOpt func(e *testEnv, vars map[string]string)

// withHooks makes every session load the adhoc plugin the daemon installs
// (<DataDir>/plugin, CLAUDE_CODE_PLUGIN_DIRS in the server env like the
// launcher sets it), so fakeclaude's hooks reach the daemon.
func withHooks() envOpt {
	return func(e *testEnv, vars map[string]string) { e.hooks = true }
}

// withClaude replaces the claude binary (ADHOC_CLAUDE).
func withClaude(bin string) envOpt {
	return func(e *testEnv, vars map[string]string) { vars["ADHOC_CLAUDE"] = bin }
}

func newEnv(t *testing.T, opts ...envOpt) *testEnv {
	t.Helper()
	root := testutil.ShortTempDir(t)
	e := &testEnv{t: t, cfg: config.Default(), cwd: filepath.Join(root, "work"), logPath: filepath.Join(root, "fakeclaude.log")}
	home := filepath.Join(root, "home")
	for _, dir := range []string{e.cwd, home} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	vars := map[string]string{
		"HOME":              home,
		"ADHOC_HOME":        filepath.Join(root, "h"),
		"ADHOC_SOCKET":      "adhoc-test-daemon-" + randHex(t),
		"ADHOC_CLAUDE":      fakeBin,
		"ADHOC_CLAUDE_HOME": filepath.Join(root, "claude"),
	}
	e.root = root
	for _, o := range opts {
		o(e, vars)
	}
	p, err := paths.Resolve(func(k string) string { return vars[k] })
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Ensure(); err != nil {
		t.Fatal(err)
	}
	e.p = p
	conf, err := tmux.RenderConf(tmux.ConfData{
		AdhocBin: stubBin, SidebarWidth: e.cfg.UI.SidebarWidth,
		Colors: theme.ByName("").TmuxColors(), Bindings: tmux.DefaultBindings(stubBin),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.TmuxConf, []byte(conf), 0o644); err != nil {
		t.Fatal(err)
	}
	e.tm = tmux.New(p.Socket)
	e.tm.ConfigFile = p.TmuxConf
	e.tm.Env = []string{
		"PATH=" + os.Getenv("PATH"), "LANG=C.UTF-8", "TERM=xterm-256color",
		stubEnv + "=1", "FAKECLAUDE_LOG=" + e.logPath,
		// The stub (sidebar, hooks) is this test binary; under -race it
		// would sleep 1 s at every exit (atexit_sleep_ms).
		"GORACE=atexit_sleep_ms=0",
	}
	for k, v := range vars {
		e.tm.Env = append(e.tm.Env, k+"="+v)
	}
	if e.hooks {
		e.tm.Env = append(e.tm.Env, plugin.EnvPluginDirs+"="+p.PluginDir, "FAKECLAUDE_PERM_NOTIFY_SECS=0")
	}
	t.Cleanup(e.cleanup)
	e.startServer()
	return e
}

// startServer starts the private tmux server with the sidebar window the
// launcher creates.
func (e *testEnv) startServer() {
	e.t.Helper()
	ctx := context.Background()
	if err := e.tm.StartServer(ctx, tmux.ServerOpts{
		Session: tmux.DefaultSession, Window: tmux.MainWindowName, Cwd: e.cwd,
		Command: claude.ShellQuote([]string{stubBin, "sidebar"}), Width: 200, Height: 50,
	}); err != nil {
		e.t.Fatalf("start tmux: %v", err)
	}
	panes := e.panes()
	if len(panes) != 1 {
		e.t.Fatalf("panes after start = %d", len(panes))
	}
	// The launcher tags the first pane as the sidebar.
	if err := e.tm.SetPaneOption(ctx, panes[0].ID, tmux.OptRole, tmux.RoleSidebar); err != nil {
		e.t.Fatal(err)
	}
}

func (e *testEnv) cleanup() {
	e.stopDaemon()
	if e.t.Failed() {
		if data, err := os.ReadFile(filepath.Join(e.p.LogDir, "daemon.log")); err == nil {
			e.t.Logf("daemon.log:\n%s", data)
		}
	}
	ctx := context.Background()
	sock, _ := e.tm.Run(ctx, "display-message", "-p", "#{socket_path}")
	if _, err := e.tm.Run(ctx, "kill-server"); err != nil && e.tm.HasServer(ctx) {
		e.t.Errorf("kill-server %s: %v", e.p.Socket, err)
	}
	// tmux 3.4 does not always unlink the socket on kill-server.
	if strings.HasSuffix(sock, "/"+e.p.Socket) {
		_ = os.Remove(sock)
	}
	// Pane processes (fakeclaude, hooks) exit on SIGHUP a moment after
	// kill-server; let them finish writing before the temp dir goes.
	if n := testutil.WaitEnvGone(e.t, "ADHOC_SOCKET="+e.p.Socket, 5*time.Second); n > 0 {
		e.t.Logf("%d pane processes of %s still running after kill-server", n, e.p.Socket)
	}
}

func (e *testEnv) startDaemon() {
	e.t.Helper()
	d, err := New(e.p, e.cfg, "test", stubBin)
	if err != nil {
		e.t.Fatal(err)
	}
	if !e.noViewer {
		// No terminal is attached to the test servers: act as if one
		// were, so a shown session's turn counts as seen (viewer.go).
		d.viewerAttached = func(context.Context) bool { return true }
	}
	if e.beforeRun != nil {
		e.beforeRun(d)
	}
	ctx, cancel := context.WithCancel(context.Background())
	e.d, e.cancel, e.done = d, cancel, make(chan error, 1)
	go func() { e.done <- d.Run(ctx) }()
	deadline := time.Now().Add(10 * time.Second)
	for {
		c, err := rpc.Dial(e.p.CtlSocket, time.Second)
		if err == nil {
			var res rpc.PingResult
			if err = c.Call(ctx, rpc.MethodPing, nil, &res); err == nil {
				e.c = c
				return
			}
			c.Close()
		}
		select {
		case err := <-e.done:
			e.t.Fatalf("daemon exited during startup: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("daemon did not answer ping: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (e *testEnv) stopDaemon() {
	if e.cancel == nil {
		return
	}
	if e.c != nil {
		e.c.Close()
		e.c = nil
	}
	e.cancel()
	e.cancel = nil
	select {
	case err := <-e.done:
		if err != nil {
			e.t.Errorf("daemon Run: %v", err)
		}
	case <-time.After(10 * time.Second):
		e.t.Errorf("daemon did not stop")
	}
}

func (e *testEnv) call(method string, params, result any) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return e.c.Call(ctx, method, params, result)
}

func (e *testEnv) mustCall(method string, params, result any) {
	e.t.Helper()
	if err := e.call(method, params, result); err != nil {
		e.t.Fatalf("%s: %v", method, err)
	}
}

func (e *testEnv) state() rpc.Snapshot {
	e.t.Helper()
	var s rpc.Snapshot
	e.mustCall(rpc.MethodStateGet, nil, &s)
	return s
}

// waitState polls state.get until cond holds.
func (e *testEnv) waitState(what string, d time.Duration, cond func(rpc.Snapshot) bool) rpc.Snapshot {
	e.t.Helper()
	deadline := time.Now().Add(d)
	for {
		s := e.state()
		if cond(s) {
			return s
		}
		if time.Now().After(deadline) {
			b, _ := json.MarshalIndent(s, "", " ")
			e.t.Fatalf("timed out after %v waiting for %s; last snapshot:\n%s", d, what, b)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func waitFor(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %v waiting for %s", d, what)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func (e *testEnv) panes() []tmux.Pane {
	e.t.Helper()
	panes, err := e.tm.ListPanes(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	return panes
}

func (e *testEnv) global(name string) string {
	e.t.Helper()
	out, err := e.tm.Run(context.Background(), "show-options", "-gqv", name)
	if err != nil {
		e.t.Fatal(err)
	}
	return out
}

// paneOf returns the pane carrying session id's @adhoc_sid.
func (e *testEnv) paneOf(id string) tmux.Pane {
	e.t.Helper()
	for _, p := range e.panes() {
		if p.SID == id {
			return p
		}
	}
	e.t.Fatalf("no pane for session %s", id)
	return tmux.Pane{}
}

func (e *testEnv) role(role string) tmux.Pane {
	e.t.Helper()
	for _, p := range e.panes() {
		if p.Role == role {
			return p
		}
	}
	e.t.Fatalf("no %s pane", role)
	return tmux.Pane{}
}

// homeWindow is the id of the window named s-<short id>.
func (e *testEnv) homeWindow(id string) string {
	e.t.Helper()
	for _, p := range e.panes() {
		if p.WindowName == "s-"+id[:8] {
			return p.WindowID
		}
	}
	e.t.Fatalf("no home window for %s", id)
	return ""
}

func (e *testEnv) newSession(name string) string {
	e.t.Helper()
	var res rpc.NewResult
	e.mustCall(rpc.MethodSessionNew, rpc.NewParams{Name: name, Cwd: e.cwd}, &res)
	if res.ID == "" {
		e.t.Fatal("session.new returned no id")
	}
	return res.ID
}

// waitReady waits until fakeclaude in session id reported idle.
func (e *testEnv) waitReady(id string) {
	e.t.Helper()
	e.waitState("session "+id[:8]+" idle", 10*time.Second, func(s rpc.Snapshot) bool {
		v, ok := view(s, id)
		return ok && v.State == string(status.Idle)
	})
}

// typeLine types text into session id's pane and presses Enter.
func (e *testEnv) typeLine(id, text string) {
	e.t.Helper()
	pane := e.paneOf(id).ID
	ctx := context.Background()
	if _, err := e.tm.Run(ctx, "send-keys", "-t", pane, "-l", text); err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.tm.Run(ctx, "send-keys", "-t", pane, "Enter"); err != nil {
		e.t.Fatal(err)
	}
}

func view(s rpc.Snapshot, id string) (rpc.SessionView, bool) {
	for _, v := range s.Sessions {
		if v.ID == id {
			return v, true
		}
	}
	return rpc.SessionView{}, false
}

type logLine struct {
	Argv     []string `json:"argv"`
	PID      int      `json:"pid"`
	Cwd      string   `json:"cwd"`
	AdhocSid string   `json:"adhocSid"`
	TS       int64    `json:"ts"` // Unix nanos at start
	// MaxSubagents is CLAUDE_CODE_MAX_CONCURRENT_SUBAGENTS ("" = unset).
	MaxSubagents string `json:"maxSubagents"`
}

// starts returns the fakeclaude starts recorded for session id.
func (e *testEnv) starts(id string) []logLine {
	e.t.Helper()
	f, err := os.Open(e.logPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		e.t.Fatal(err)
	}
	defer f.Close()
	var out []logLine
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var l logLine
		if json.Unmarshal(sc.Bytes(), &l) == nil && l.AdhocSid == id {
			out = append(out, l)
		}
	}
	return out
}

// borderRows is the row the main window's pane-border-status (top, v0.2
// slot label) takes from the slot.
const borderRows = 1

// checkSizes asserts the configured sidebar width and that every hidden
// session or placeholder window has the slot's size.
func (e *testEnv) checkSizes(wantSlotW, wantSlotH int) {
	e.t.Helper()
	e.checkSidebarSizes(e.cfg.UI.SidebarWidth, wantSlotW, wantSlotH)
}

// checkSidebarSizes is checkSizes with sidebar width sbW (narrowed in a
// small window).
func (e *testEnv) checkSidebarSizes(sbW, wantSlotW, wantSlotH int) {
	e.t.Helper()
	waitFor(e.t, 5*time.Second, fmt.Sprintf("sidebar %d and hidden windows %dx%d", sbW, wantSlotW, wantSlotH), func() bool {
		panes := e.panes()
		mainW := e.global(tmux.OptMainWindow)
		for _, p := range panes {
			switch {
			case p.Role == tmux.RoleSidebar && p.Width != sbW:
				return false
			case p.WindowID == mainW && p.Role != tmux.RoleSidebar && (p.Width != wantSlotW || p.Height != wantSlotH):
				return false
			case p.WindowID != mainW && (p.SID != "" || p.Role == tmux.RolePlaceholder) &&
				(p.Width != wantSlotW || p.Height != wantSlotH):
				return false
			}
		}
		return true
	})
}

func TestNewShowSwitch(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()

	sb := e.role(tmux.RoleSidebar)
	if sb.Width != 34 {
		t.Fatalf("sidebar width = %d, want 34", sb.Width)
	}
	mainW := e.global(tmux.OptMainWindow)
	if mainW != sb.WindowID {
		t.Fatalf("@adhoc_mainw = %q, sidebar window %q", mainW, sb.WindowID)
	}
	ph := e.role(tmux.RolePlaceholder)
	if ph.WindowID != mainW || e.global(tmux.OptShown) != ph.ID || e.global(tmux.OptPlaceholder) != ph.ID {
		t.Fatalf("placeholder %+v not in the slot (shown %q)", ph, e.global(tmux.OptShown))
	}
	slotW, slotH := ph.Width, ph.Height

	ids := []string{e.newSession("one"), e.newSession("two"), e.newSession("three")}
	homes := map[string]string{}
	for _, id := range ids {
		homes[id] = e.homeWindow(id)
	}
	if len(homes) != 3 || homes[ids[0]] == homes[ids[1]] || homes[ids[1]] == homes[ids[2]] {
		t.Fatalf("home windows %v", homes)
	}
	s := e.waitState("3 sessions, three shown", 5*time.Second, func(s rpc.Snapshot) bool {
		return len(s.Sessions) == 3 && s.Shown == ids[2]
	})
	for i, v := range s.Sessions {
		if v.ID != ids[i] || v.Index != i+1 || v.Short != ids[i][:8] {
			t.Errorf("session %d = %+v, want id %s", i, v, ids[i])
		}
	}
	e.checkSizes(slotW, slotH)

	showAs := func(arg, id string) {
		t.Helper()
		e.mustCall(rpc.MethodSessionShow, rpc.IDParams{ID: arg}, nil)
		p := e.paneOf(id)
		if got := e.global(tmux.OptShown); got != p.ID {
			t.Fatalf("@adhoc_shown = %q, want %s", got, p.ID)
		}
		if p.WindowID != mainW {
			t.Fatalf("shown pane %s in window %s, want main %s", p.ID, p.WindowID, mainW)
		}
		if st := e.state(); st.Shown != id || st.Focus != rpc.FocusSlot {
			t.Fatalf("snapshot shown %q focus %q, want %s/slot", st.Shown, st.Focus, id)
		}
	}
	show := func(id string) { t.Helper(); showAs(id, id) }
	show(ids[1])
	if got := e.role(tmux.RoleSidebar).Width; got != 34 {
		t.Errorf("sidebar width after show = %d", got)
	}
	show(ids[2])
	if w := e.paneOf(ids[1]).WindowID; w != homes[ids[1]] {
		t.Errorf("session two's pane went to %s, want home %s", w, homes[ids[1]])
	}
	if w := e.role(tmux.RolePlaceholder).WindowID; w != homes[ids[2]] {
		t.Errorf("placeholder in %s, want three's home %s", w, homes[ids[2]])
	}
	e.checkSizes(slotW, slotH)

	// Name and id-prefix resolution.
	showAs("one", ids[0])
	showAs(ids[1][:8], ids[1])

	// next/prev/jump follow the stable order and wrap.
	for _, step := range []struct {
		method string
		params any
		want   string
	}{
		{rpc.MethodSessionNext, nil, ids[2]},
		{rpc.MethodSessionNext, nil, ids[0]},
		{rpc.MethodSessionPrev, nil, ids[2]},
		{rpc.MethodSessionJump, rpc.JumpParams{Index: 2}, ids[1]},
	} {
		e.mustCall(step.method, step.params, nil)
		if got := e.state().Shown; got != step.want {
			t.Fatalf("%s: shown %s, want %s", step.method, got, step.want)
		}
		if p := e.paneOf(step.want); p.WindowID != mainW {
			t.Fatalf("%s: pane not in main", step.method)
		}
	}
	if err := e.call(rpc.MethodSessionJump, rpc.JumpParams{Index: 9}, nil); err == nil {
		t.Error("jump 9 with 3 sessions succeeded")
	}
	if got := e.role(tmux.RoleSidebar).Width; got != 34 {
		t.Errorf("sidebar width after switching = %d", got)
	}

	if err := e.call(rpc.MethodUIFocus, rpc.FocusParams{Target: rpc.FocusSidebar}, nil); err != nil {
		t.Fatal(err)
	}
	if !e.role(tmux.RoleSidebar).Active || e.state().Focus != rpc.FocusSidebar {
		t.Error("focus sidebar did not select the sidebar")
	}
	e.mustCall(rpc.MethodUIFocus, rpc.FocusParams{Target: rpc.FocusToggle}, nil)
	if e.role(tmux.RoleSidebar).Active || !e.paneOf(ids[1]).Active {
		t.Error("focus toggle did not select the slot")
	}

	// Pane commands: claude directly, ADHOC_SID set.
	l := e.starts(ids[0])
	if len(l) != 1 || !slices.Equal(l[0].Argv, []string{"--session-id", ids[0], "-n", "one"}) {
		t.Errorf("fakeclaude starts for one: %+v", l)
	}
	if e.global(tmux.OptTitle) != "two" {
		t.Errorf("@adhoc_title = %q, want two", e.global(tmux.OptTitle))
	}
}

func TestNewValidation(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	if err := e.call(rpc.MethodSessionNew, rpc.NewParams{Name: "x", Cwd: filepath.Join(e.cwd, "nope")}, nil); err == nil {
		t.Error("missing directory accepted")
	}
	if err := e.call(rpc.MethodSessionNew, rpc.NewParams{Name: "x", Cwd: "relative"}, nil); err == nil {
		t.Error("relative directory accepted")
	}
	if err := e.call(rpc.MethodSessionNew, rpc.NewParams{Name: "a\nb", Cwd: e.cwd}, nil); err == nil {
		t.Error("name with newline accepted")
	}
	var res rpc.NewResult
	e.mustCall(rpc.MethodSessionNew, rpc.NewParams{Cwd: e.cwd, Profile: "nope"}, &res)
	v, _ := view(e.state(), res.ID)
	if v.Name != "work" || v.Profile != "default" {
		t.Errorf("defaults: name %q profile %q, want work/default", v.Name, v.Profile)
	}
	if len(e.state().Sessions) != 1 {
		t.Errorf("failed creations left rows: %+v", e.state().Sessions)
	}
}

func TestKillArchives(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	a, b := e.newSession("a"), e.newSession("b")
	homeA := e.homeWindow(a)
	paneB := e.paneOf(b).ID

	// Killing the shown session shows its neighbour (v0.4; before, the
	// placeholder).
	e.mustCall(rpc.MethodSessionKill, rpc.IDParams{ID: b}, nil)
	if pa := e.paneOf(a); e.global(tmux.OptShown) != pa.ID || pa.WindowID != e.global(tmux.OptMainWindow) {
		t.Errorf("neighbour a not in the slot after killing the shown session")
	}
	for _, p := range e.panes() {
		if p.ID == paneB || p.SID == b {
			t.Errorf("killed pane still exists: %+v", p)
		}
	}
	s := e.state()
	if _, ok := view(s, b); ok || len(s.Sessions) != 1 || s.Shown != a {
		t.Errorf("snapshot after kill: %+v", s)
	}

	// The last session: the placeholder comes back.
	e.mustCall(rpc.MethodSessionKill, rpc.IDParams{ID: "a"}, nil)
	ph := e.role(tmux.RolePlaceholder)
	if e.global(tmux.OptShown) != ph.ID || ph.WindowID != e.global(tmux.OptMainWindow) {
		t.Errorf("placeholder not back in the slot after killing the last session")
	}
	if s := e.state(); s.Shown != "" {
		t.Errorf("shown = %q after killing every session", s.Shown)
	}
	for _, p := range e.panes() {
		if p.WindowID == homeA {
			t.Errorf("home window of a still exists")
		}
	}
	if s := e.state(); len(s.Sessions) != 0 {
		t.Errorf("sessions after killing all: %+v", s.Sessions)
	}
	e.checkSizes(e.role(tmux.RolePlaceholder).Width, e.role(tmux.RolePlaceholder).Height)

	st, err := store.Open(e.p.DBFile)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, id := range []string{a, b} {
		rec, err := st.GetSession(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if rec.DesiredState != store.DesiredArchived {
			t.Errorf("session %s desired state %q, want archived", id, rec.DesiredState)
		}
	}
	if err := e.call(rpc.MethodSessionKill, rpc.IDParams{ID: a}, nil); err == nil {
		t.Error("killing an archived session succeeded")
	}
}

func TestStatusFromProcFile(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	a := e.newSession("a")
	e.waitReady(a)
	b := e.newSession("b") // shown; a is hidden
	e.waitReady(b)

	e.typeLine(a, "/fake busy 1.5")
	e.waitState("a working", 2*time.Second, func(s rpc.Snapshot) bool {
		v, _ := view(s, a)
		return v.State == string(status.Working) && s.Counts[string(status.Working)] == 1
	})
	s := e.waitState("a done+unread", 5*time.Second, func(s rpc.Snapshot) bool {
		v, _ := view(s, a)
		return v.State == string(status.Done) && v.Unread
	})
	if s.Counts[string(status.Done)] != 1 {
		t.Errorf("counts %v", s.Counts)
	}
	waitFor(t, 2*time.Second, "@adhoc_status ✓1", func() bool { return e.global(tmux.OptStatus) == "✓1" })

	e.mustCall(rpc.MethodSessionShow, rpc.IDParams{ID: a}, nil)
	v, _ := view(e.state(), a)
	if v.State != string(status.Idle) || v.Unread {
		t.Errorf("after show: %+v, want idle and read", v)
	}

	// A turn finishing in the shown session needs no attention.
	e.typeLine(a, "/fake busy 0.5")
	e.waitState("a working", 2*time.Second, func(s rpc.Snapshot) bool {
		v, _ := view(s, a)
		return v.State == string(status.Working)
	})
	e.waitState("a idle", 5*time.Second, func(s rpc.Snapshot) bool {
		v, _ := view(s, a)
		return v.State == string(status.Idle) && !v.Unread
	})
}

func TestNeedsInputAndAttention(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	a, b, c := e.newSession("a"), e.newSession("b"), e.newSession("c")
	for _, id := range []string{a, b, c} {
		e.waitReady(id)
	}
	// Nothing needs attention yet.
	e.mustCall(rpc.MethodSessionAttention, nil, nil)
	if got := e.state().Shown; got != c {
		t.Fatalf("attention with nothing pending moved to %s", got)
	}

	e.typeLine(b, "/fake busy 0.3")
	e.waitState("b done", 5*time.Second, func(s rpc.Snapshot) bool {
		v, _ := view(s, b)
		return v.State == string(status.Done) && v.Unread
	})
	e.typeLine(a, "/fake perm")
	e.waitState("a needs input", 3*time.Second, func(s rpc.Snapshot) bool {
		v, _ := view(s, a)
		return v.State == string(status.NeedsInput) && v.Detail == "permission prompt"
	})

	for i, want := range []string{a, b, a, a} {
		e.mustCall(rpc.MethodSessionAttention, nil, nil)
		if got := e.state().Shown; got != want {
			t.Fatalf("attention #%d showed %s, want %s", i+1, got, want)
		}
	}
	if v, _ := view(e.state(), b); v.State != string(status.Idle) || v.Unread {
		t.Errorf("b after being shown: %+v", v)
	}

	e.typeLine(a, "y")
	e.waitState("a idle", 3*time.Second, func(s rpc.Snapshot) bool {
		v, _ := view(s, a)
		return v.State == string(status.Idle)
	})
}

func TestResumeAfterExit(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()

	// A conversation that has started resumes with --resume.
	a := e.newSession("a")
	e.waitReady(a)
	paneA := e.paneOf(a).ID
	e.typeLine(a, "hello")
	waitFor(t, 5*time.Second, "transcript of a", func() bool {
		_, ok := claude.FindTranscript(e.p.ClaudeHome, a)
		return ok
	})
	e.waitReady(a)
	e.typeLine(a, "/exit")
	e.waitState("a exited", 5*time.Second, func(s rpc.Snapshot) bool {
		v, _ := view(s, a)
		return v.State == string(status.Exited) && v.Dead && v.Detail == "exit 0"
	})
	e.mustCall(rpc.MethodSessionResume, rpc.IDParams{}, nil) // "" = shown session
	e.waitReady(a)
	if v, _ := view(e.state(), a); v.Dead {
		t.Errorf("a still dead after resume: %+v", v)
	}
	if p := e.paneOf(a); p.ID != paneA || p.Dead {
		t.Errorf("resume changed the pane: %+v, want %s alive", p, paneA)
	}
	l := e.starts(a)
	if len(l) != 2 || !slices.Equal(l[1].Argv, []string{"--resume", a, "-n", "a"}) {
		t.Fatalf("starts of a: %+v", l)
	}
	// Resuming a running session is a no-op.
	e.mustCall(rpc.MethodSessionResume, rpc.IDParams{ID: a}, nil)
	if n := len(e.starts(a)); n != 2 {
		t.Errorf("resume of a running session started claude again (%d starts)", n)
	}

	// Without a transcript the same id is reused with --session-id.
	b := e.newSession("b")
	e.waitReady(b)
	e.typeLine(b, "/fake exit 3")
	e.waitState("b exited 3", 5*time.Second, func(s rpc.Snapshot) bool {
		v, _ := view(s, b)
		return v.State == string(status.Exited) && v.Detail == "exit 3"
	})
	// The pane-died hook (tmux.conf -> `adhoc hook-tmux died`) reached the
	// daemon; only tmuxEvent logs this line.
	waitFor(t, 5*time.Second, "pane-died hook delivered", func() bool {
		data, _ := os.ReadFile(filepath.Join(e.p.LogDir, "daemon.log"))
		return strings.Contains(string(data), "session "+b[:8]+" exited: exit 3")
	})
	e.mustCall(rpc.MethodSessionShow, rpc.IDParams{ID: a}, nil)
	e.mustCall(rpc.MethodSessionResume, rpc.IDParams{ID: "b"}, nil)
	e.waitReady(b)
	if got := e.state().Shown; got != b {
		t.Errorf("resume did not show b (shown %s)", got)
	}
	l = e.starts(b)
	if len(l) != 2 || !slices.Equal(l[1].Argv, []string{"--session-id", b, "-n", "b"}) {
		t.Fatalf("starts of b: %+v", l)
	}

	// SIGKILL is reported as a signal.
	if err := syscall.Kill(e.paneOf(b).PID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	e.waitState("b killed", 5*time.Second, func(s rpc.Snapshot) bool {
		v, _ := view(s, b)
		return v.State == string(status.Exited) && v.Detail == "signal 9"
	})
}

func TestDaemonRestartRebuildsMapping(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	ids := []string{e.newSession("one"), e.newSession("two"), e.newSession("three")}
	for _, id := range ids {
		e.waitReady(id)
	}
	e.mustCall(rpc.MethodSessionShow, rpc.IDParams{ID: ids[1]}, nil)
	paneTwo := e.paneOf(ids[1]).ID
	e.stopDaemon()

	// Wipe the stored pane ids: the mapping must come from @adhoc_sid.
	st, err := store.Open(e.p.DBFile)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, id := range ids {
		rec, err := st.GetSession(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		rec.PaneID, rec.WindowID = "", ""
		if err := st.UpdateSession(ctx, rec); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()
	// Session three's window disappears while no daemon runs.
	if _, err := e.tm.Run(ctx, "kill-window", "-t", e.homeWindow(ids[2])); err != nil {
		t.Fatal(err)
	}

	e.startDaemon()
	s := e.state()
	if len(s.Sessions) != 3 || s.Shown != ids[1] {
		t.Fatalf("after restart: %+v", s)
	}
	for i, id := range ids[:2] {
		v := s.Sessions[i]
		if v.ID != id || v.Dead || v.State == string(status.Exited) {
			t.Errorf("session %d after restart: %+v", i, v)
		}
	}
	// The tmux server lived on, so three's window was closed by hand: a
	// daemon respawn neither relaunches nor suspends it (v0.3 restore only
	// reconciles a new server).
	if v := s.Sessions[2]; !v.Dead || v.State != string(status.Exited) || v.Detail != detailNotRunning {
		t.Errorf("session three after restart: %+v, want exited/not running", v)
	}
	if got := e.global(tmux.OptShown); got != paneTwo {
		t.Errorf("@adhoc_shown = %s, want %s", got, paneTwo)
	}
	if l := e.starts(ids[2]); len(l) != 1 {
		t.Fatalf("restart started three again: %+v", l)
	}
	// Resuming it starts it in a new home window (--session-id: it was
	// never prompted); then it can be shown.
	e.mustCall(rpc.MethodSessionResume, rpc.IDParams{ID: ids[2]}, nil)
	e.mustCall(rpc.MethodSessionShow, rpc.IDParams{ID: ids[2]}, nil)
	if e.state().Shown != ids[2] {
		t.Fatal("show did not show three")
	}
	e.waitReady(ids[2])
	if l := e.starts(ids[2]); len(l) != 2 || l[1].Argv[0] != "--session-id" {
		t.Errorf("starts of three: %+v", l)
	}
	e.mustCall(rpc.MethodSessionShow, rpc.IDParams{ID: ids[0]}, nil)
	if p := e.paneOf(ids[2]); p.WindowID != e.homeWindow(ids[2]) {
		t.Errorf("three's pane %+v not in its new home window", p)
	}

	st, err = store.Open(e.p.DBFile)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	waitFor(t, 3*time.Second, "pane ids re-adopted", func() bool {
		for _, id := range ids {
			rec, err := st.GetSession(ctx, id)
			if err != nil || rec.PaneID != e.paneOf(id).ID {
				return false
			}
		}
		return true
	})

	// A window closed while the daemon runs is not restored: three is
	// exited/not running, browsing skips it, showing it is refused and
	// only an explicit resume starts it.
	if _, err := e.tm.Run(ctx, "kill-window", "-t", e.homeWindow(ids[2])); err != nil {
		t.Fatal(err)
	}
	e.waitState("three not running", 5*time.Second, func(s rpc.Snapshot) bool {
		v, _ := view(s, ids[2])
		return v.Dead && v.State == string(status.Exited) && v.Detail == "not running"
	})
	e.mustCall(rpc.MethodSessionShow, rpc.IDParams{ID: ids[1]}, nil)
	e.mustCall(rpc.MethodSessionNext, nil, nil)
	if got := e.state().Shown; got != ids[0] {
		t.Fatalf("next showed %s, want one (three has no pane)", got)
	}
	if err := e.call(rpc.MethodSessionShow, rpc.IDParams{ID: ids[2]}, nil); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Errorf("show of a session without a pane: %v, want a not-running error", err)
	}
	if err := e.call(rpc.MethodSessionJump, rpc.JumpParams{Index: 3}, nil); err == nil {
		t.Error("jump to a session without a pane succeeded")
	}
	if l := e.starts(ids[2]); len(l) != 2 {
		t.Fatalf("browsing started three again: %+v", l)
	}
	e.mustCall(rpc.MethodSessionResume, rpc.IDParams{ID: ids[2]}, nil)
	if e.state().Shown != ids[2] {
		t.Fatal("resume did not show three")
	}
	if l := e.starts(ids[2]); len(l) != 3 {
		t.Errorf("starts of three after resume: %+v", l)
	}
}

func TestResizeSync(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	a, b := e.newSession("a"), e.newSession("b")
	_ = a
	mainW := e.global(tmux.OptMainWindow)
	ctx := context.Background()
	resize := func(w, h int) {
		t.Helper()
		if _, err := e.tm.Run(ctx, "resize-window", "-t", mainW, "-x", fmt.Sprint(w), "-y", fmt.Sprint(h)); err != nil {
			t.Fatal(err)
		}
	}
	// A narrow window narrows the sidebar to 35% (at least 24 cells).
	for _, sz := range [][3]int{{150, 40, 34}, {60, 15, 24}, {80, 24, 28}, {200, 50, 34}} {
		resize(sz[0], sz[1])
		e.checkSidebarSizes(sz[2], sz[0]-sz[2]-1, sz[1]-borderRows)
	}
	// A slot narrower than 20 columns is not propagated.
	resize(40, 20)
	waitFor(t, 3*time.Second, "sidebar pinned in a 40-column window", func() bool {
		return e.role(tmux.RoleSidebar).Width == 24 && e.paneOf(b).Width == 15
	})
	time.Sleep(3 * tickInterval)
	if p := e.paneOf(a); p.Width != 165 || p.Height != 50-borderRows {
		t.Errorf("hidden window resized to a degenerate slot: %dx%d", p.Width, p.Height)
	}
	resize(120, 30)
	e.checkSizes(85, 30-borderRows)

	// The sync settles: no further resize batches once sizes match.
	e.d.mu.Lock()
	n := len(e.d.resizes)
	e.d.mu.Unlock()
	time.Sleep(4 * tickInterval)
	e.d.mu.Lock()
	m := len(e.d.resizes)
	e.d.mu.Unlock()
	if m > n {
		t.Errorf("resize sync keeps resizing: %d -> %d batches", n, m)
	}
}

// TestZoomKeepsHiddenSizes: while M-z zooms the slot, hidden windows keep
// the unzoomed slot size and new sessions are created at that size.
func TestZoomKeepsHiddenSizes(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	a, b := e.newSession("a"), e.newSession("b")
	e.checkSizes(165, 50-borderRows)
	ctx := context.Background()
	zoom := func() {
		t.Helper()
		if _, err := e.tm.Run(ctx, "resize-pane", "-Z", "-t", e.paneOf(b).ID); err != nil {
			t.Fatal(err)
		}
	}
	zoom()
	waitFor(t, 3*time.Second, "slot zoomed", func() bool {
		p := e.paneOf(b)
		return p.Zoomed && p.Width == 200
	})
	// Give the resize sync several passes to (wrongly) react.
	deadline := time.Now().Add(4 * tickInterval)
	for time.Now().Before(deadline) {
		if p := e.paneOf(a); p.Width != 165 || p.Height != 50-borderRows {
			t.Fatalf("hidden window resized while zoomed: %dx%d", p.Width, p.Height)
		}
		if p := e.role(tmux.RolePlaceholder); p.Width != 165 {
			t.Fatalf("placeholder window resized while zoomed: %dx%d", p.Width, p.Height)
		}
		time.Sleep(25 * time.Millisecond)
	}
	e.d.mu.Lock()
	w, h, ok := e.d.slotSize()
	e.d.mu.Unlock()
	if !ok || w != 165 || h != 50-borderRows {
		t.Errorf("slotSize while zoomed = %dx%d %v, want 165x%d", w, h, ok, 50-borderRows)
	}
	zoom()
	waitFor(t, 3*time.Second, "slot unzoomed", func() bool { return !e.paneOf(b).Zoomed })
	e.checkSizes(165, 50-borderRows)
}

// TestHashInCwd: a '#' in the session directory must not be expanded by
// tmux, neither on creation (new-window -c) nor on resume (respawn-pane -c).
func TestHashInCwd(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	dir := filepath.Join(e.cwd, "c#h #S")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	var res rpc.NewResult
	e.mustCall(rpc.MethodSessionNew, rpc.NewParams{Name: "hash", Cwd: dir}, &res)
	id := res.ID
	e.waitReady(id)
	e.typeLine(id, "/fake exit 3")
	e.waitState("hash exited", 5*time.Second, func(s rpc.Snapshot) bool {
		v, _ := view(s, id)
		return v.State == string(status.Exited)
	})
	e.mustCall(rpc.MethodSessionResume, rpc.IDParams{ID: id}, nil)
	e.waitReady(id)
	l := e.starts(id)
	if len(l) != 2 {
		t.Fatalf("starts: %+v", l)
	}
	for i, st := range l {
		if st.Cwd != dir {
			t.Errorf("start %d ran in %q, want %q", i, st.Cwd, dir)
		}
	}
}

// TestMissingClaudeBinary: a claude binary that cannot be found is
// reported by session.new instead of creating a session that exits 127.
func TestMissingClaudeBinary(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	e.d.mu.Lock()
	e.d.claudeBin = filepath.Join(e.cwd, "no-such-claude")
	e.d.mu.Unlock()
	err := e.call(rpc.MethodSessionNew, rpc.NewParams{Name: "nc", Cwd: e.cwd}, &rpc.NewResult{})
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("session.new with a missing claude: %v", err)
	}
	if s := e.state(); len(s.Sessions) != 0 {
		t.Errorf("sessions after a failed new: %+v", s.Sessions)
	}
	for _, p := range e.panes() {
		if p.SID != "" {
			t.Errorf("orphan session pane %+v", p)
		}
	}
}

func TestRolePanesRespawn(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	for _, role := range []string{tmux.RoleSidebar, tmux.RolePlaceholder} {
		p := e.role(role)
		if err := syscall.Kill(p.PID, syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		waitFor(t, 5*time.Second, role+" respawned", func() bool {
			q := e.role(role)
			return q.ID == p.ID && !q.Dead && q.PID != p.PID
		})
	}
	if e.role(tmux.RoleSidebar).Width != 34 {
		t.Error("sidebar width changed by respawn")
	}
}

func TestLayoutRepair(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	a := e.newSession("a")
	e.waitReady(a)
	// Kill the placeholder (hidden in a's home window) from outside.
	ph := e.role(tmux.RolePlaceholder)
	if _, err := e.tm.Run(context.Background(), "kill-pane", "-t", ph.ID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 3*time.Second, "placeholder recreated", func() bool {
		for _, p := range e.panes() {
			if p.Role == tmux.RolePlaceholder && p.ID != ph.ID {
				return true
			}
		}
		return false
	})
	// Hiding and showing still works with the new placeholder.
	b := e.newSession("b")
	e.mustCall(rpc.MethodSessionShow, rpc.IDParams{ID: a}, nil)
	if e.paneOf(a).WindowID != e.global(tmux.OptMainWindow) {
		t.Error("a not shown after repair")
	}
	e.mustCall(rpc.MethodSessionKill, rpc.IDParams{ID: a}, nil)
	e.mustCall(rpc.MethodSessionKill, rpc.IDParams{ID: b}, nil)
	if p := e.role(tmux.RolePlaceholder); p.WindowID != e.global(tmux.OptMainWindow) {
		t.Errorf("placeholder %+v not back in main", p)
	}
}

func TestShutdownRPC(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	e.mustCall(rpc.MethodDaemonShutdown, nil, nil)
	select {
	case err := <-e.done:
		if err != nil {
			t.Errorf("Run after shutdown: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("daemon.shutdown did not stop Run")
	}
	e.cancel()
	e.cancel = nil
	if _, err := os.Stat(e.p.CtlSocket); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("control socket left behind: %v", err)
	}
	// A restarted daemon picks up the same server.
	e.startDaemon()
	if s := e.state(); s.Shown != "" || len(s.Sessions) != 0 {
		t.Errorf("state after restart: %+v", s)
	}
}

func TestRunWithoutServer(t *testing.T) {
	root := testutil.ShortTempDir(t)
	p, err := paths.Resolve(func(k string) string {
		return map[string]string{"HOME": root, "ADHOC_HOME": filepath.Join(root, "h"),
			"ADHOC_SOCKET": "adhoc-test-daemon-none-" + randHex(t), "ADHOC_CLAUDE_HOME": filepath.Join(root, "c")}[k]
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Ensure(); err != nil {
		t.Fatal(err)
	}
	d, err := New(p, config.Default(), "test", stubBin)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := d.Run(ctx); err == nil {
		t.Fatal("Run without a tmux server succeeded")
	}
	if _, err := os.Stat(p.CtlSocket); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("control socket created without a server: %v", err)
	}
}

func TestStepIndex(t *testing.T) {
	ids := []string{"a", "b", "c"}
	for _, tc := range []struct {
		cur   string
		delta int
		want  int
	}{
		{"", 1, 0}, {"", -1, 2}, {"a", 1, 1}, {"c", 1, 0}, {"a", -1, 2}, {"gone", 1, 0},
	} {
		if got, ok := stepIndex(ids, tc.cur, tc.delta); !ok || got != tc.want {
			t.Errorf("stepIndex(%q, %d) = %d, %v; want %d", tc.cur, tc.delta, got, ok, tc.want)
		}
	}
	if _, ok := stepIndex(nil, "", 1); ok {
		t.Error("stepIndex on no sessions reported a target")
	}
}

func TestAttentionOrder(t *testing.T) {
	t0 := time.Now()
	views := []rpc.SessionView{
		{ID: "done-old", State: string(status.Done), Unread: true, Since: t0},
		{ID: "needs-new", State: string(status.NeedsInput), Since: t0.Add(3 * time.Second)},
		{ID: "idle", State: string(status.Idle)},
		{ID: "done-read", State: string(status.Done), Since: t0},
		{ID: "needs-old", State: string(status.NeedsInput), Since: t0.Add(time.Second)},
		{ID: "done-new", State: string(status.Done), Unread: true, Since: t0.Add(2 * time.Second)},
		{ID: "suspended-unread", State: string(status.Suspended), Unread: true, Since: t0.Add(time.Second)},
		{ID: "suspended-read", State: string(status.Suspended), Since: t0},
	}
	order := attentionOrder(views)
	want := []string{"needs-old", "needs-new", "done-old", "suspended-unread", "done-new"}
	if !slices.Equal(order, want) {
		t.Fatalf("attentionOrder = %v, want %v", order, want)
	}
	for _, tc := range []struct {
		shown, want string
		ok          bool
	}{
		{"", "needs-old", true}, {"idle", "needs-old", true}, {"needs-old", "needs-new", true}, {"done-new", "needs-old", true},
	} {
		if got, ok := attentionTarget(order, tc.shown); got != tc.want || ok != tc.ok {
			t.Errorf("attentionTarget(shown %q) = %q %v, want %q", tc.shown, got, ok, tc.want)
		}
	}
	if _, ok := attentionTarget([]string{"x"}, "x"); ok {
		t.Error("attentionTarget cycled to the shown session itself")
	}
	// Nowhere to go: M-u says why instead of doing nothing (field demo
	// core I3).
	if m := attentionNone(0); !strings.Contains(m, "nothing needs attention") {
		t.Errorf("attentionNone(0) = %q", m)
	}
	if m := attentionNone(1); !strings.Contains(m, "only the shown session") {
		t.Errorf("attentionNone(1) = %q", m)
	}
}

func TestResolve(t *testing.T) {
	d := &Daemon{sessions: []*session{
		{rec: &store.Session{ID: "aaaa1111-0000", Name: "web"}},
		{rec: &store.Session{ID: "aaaa2222-0000", Name: "api"}},
		{rec: &store.Session{ID: "bbbb3333-0000", Name: "aaaa"}},
		{rec: &store.Session{ID: "cccc4444-0000", Name: "dup"}},
		{rec: &store.Session{ID: "dddd5555-0000", Name: "dup"}},
	}}
	for id, want := range map[string]string{
		"aaaa1111-0000": "aaaa1111-0000", "aaaa2": "aaaa2222-0000", "web": "aaaa1111-0000",
		"bbbb": "bbbb3333-0000", "aaaa": "bbbb3333-0000", // a name beats an id prefix
	} {
		s, err := d.resolve(id)
		if err != nil || s.rec.ID != want {
			t.Errorf("resolve(%q) = %v, %v; want %s", id, s, err, want)
		}
	}
	for _, id := range []string{"", "aaa", "aaaa1", "zzzz", "dup", "b"} {
		if s, err := d.resolve(id); err == nil && id != "aaaa1" {
			t.Errorf("resolve(%q) = %s, want error", id, s.rec.ID)
		}
	}
}

func TestOwnerPane(t *testing.T) {
	self, parent := os.Getpid(), os.Getppid()
	if got := ownerPane(self, map[int]bool{self: true}, 0); got != self {
		t.Errorf("ownerPane(pane itself) = %d, want %d", got, self)
	}
	if got := ownerPane(self, map[int]bool{parent: true}, 1); got != parent {
		t.Errorf("ownerPane(child of pane) = %d, want %d", got, parent)
	}
	if got := ownerPane(self, map[int]bool{parent: true}, 0); got != 0 {
		t.Errorf("ownerPane beyond depth = %d, want 0", got)
	}
	if got := ownerPane(parent, map[int]bool{self: true}, 4); got != 0 {
		t.Errorf("ownerPane(parent of pane) = %d, want 0", got)
	}
}

func TestProcsByPane(t *testing.T) {
	self, parent := os.Getpid(), os.Getppid()
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", self))
	if err != nil {
		t.Skip(err)
	}
	start := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))[19]
	now := time.Now()
	older := claude.ProcStatus{PID: self, ProcStart: start, SessionID: "older", UpdatedAt: now.Add(-time.Minute)}
	newer := claude.ProcStatus{PID: self, ProcStart: start, SessionID: "newer", UpdatedAt: now}
	stale := claude.ProcStatus{PID: self, ProcStart: "1", SessionID: "stale", UpdatedAt: now.Add(time.Hour)}

	got := procsByPane([]claude.ProcStatus{older, stale, newer}, map[int]bool{parent: true})
	if ps, ok := got[parent]; !ok || ps.SessionID != "newer" {
		t.Errorf("descendant match = %+v %v, want newest valid (newer)", ps, ok)
	}
	got = procsByPane([]claude.ProcStatus{newer}, map[int]bool{self: true, parent: true})
	if ps, ok := got[self]; !ok || ps.SessionID != "newer" {
		t.Errorf("direct match = %+v %v", ps, ok)
	}
	if _, ok := got[parent]; ok {
		t.Error("a proc must be assigned to its nearest pane only")
	}
	if got := procsByPane([]claude.ProcStatus{stale}, map[int]bool{self: true}); len(got) != 0 {
		t.Errorf("stale procStart matched: %+v", got)
	}
}
