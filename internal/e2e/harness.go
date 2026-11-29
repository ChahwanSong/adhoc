//go:build e2e

// Package e2e drives a real adhoc inside a nested tmux (spec §8, recipe in
// docs/research/spikes/tmux.md): an outer private tmux server (socket
// adhoc-e2e-<rand>-outer) runs the adhoc launcher in one fixed-size pane,
// so the launcher's `tmux attach` is a real client of the inner adhoc
// server (socket adhoc-e2e-<rand>). Tests type into the outer pane with
// send-keys and read what the user would see with capture-pane. claude is
// replaced by cmd/fakeclaude; everything lives under a temp directory.
package e2e

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/claude"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/testutil"
	"github.com/ChahwanSong/adhoc/internal/tmux"
)

// Outer terminal size.
const (
	OuterWidth  = 200
	OuterHeight = 50
)

// Binaries built once by Build.
var (
	adhocBin string
	fakeBin  string
)

// Build compiles adhoc and fakeclaude into a temp dir. TestMain calls it
// and runs the returned cleanup after the tests.
func Build() (cleanup func(), err error) {
	dir, err := os.MkdirTemp("", "adhoc-e2e-bin-")
	if err != nil {
		return nil, err
	}
	cleanup = func() { os.RemoveAll(dir) }
	for _, name := range []string{"adhoc", "fakeclaude"} {
		cmd := exec.Command("go", "build", "-o", filepath.Join(dir, name), "github.com/ChahwanSong/adhoc/cmd/"+name)
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			cleanup()
			return nil, fmt.Errorf("build %s: %v\n%s", name, err, out)
		}
	}
	adhocBin, fakeBin = filepath.Join(dir, "adhoc"), filepath.Join(dir, "fakeclaude")
	return cleanup, nil
}

// Harness is one isolated adhoc (inner server) attached from an outer pane.
type Harness struct {
	t *testing.T

	Root       string // temp root
	Home       string // HOME for every process (never the real one)
	AdhocHome  string // ADHOC_HOME
	ClaudeHome string // ADHOC_CLAUDE_HOME (fakeclaude's ~/.claude)
	Work       string // trusted working directory for sessions
	FakeLog    string // FAKECLAUDE_LOG

	Socket      string       // inner (adhoc) tmux socket name
	OuterSocket string       // outer harness tmux socket name
	Inner       *tmux.Client // inspection of the adhoc server
	Outer       *tmux.Client
	OuterPane   string // the pane running the launcher / tmux client

	launchEnv []string
	env       []string // WithEnv: launcher and CLI
	config    string   // extra config.toml text (WithConfig)
	keepTMUX  bool
	claudeBin string // ADHOC_CLAUDE (default: the fakeclaude build)
}

// Option customises New.
type Option func(*Harness)

// WithLaunchEnv adds KEY=VALUE entries to the launcher's environment.
func WithLaunchEnv(kv ...string) Option {
	return func(h *Harness) { h.launchEnv = append(h.launchEnv, kv...) }
}

// WithEnv adds KEY=VALUE entries to the environment of the launcher and of
// every CLI call (Env), e.g. the inventory overrides ADHOC_SSH_CONFIG and
// ADHOC_HOSTS, which the launcher copies into the tmux server.
func WithEnv(kv ...string) Option {
	return func(h *Harness) { h.env = append(h.env, kv...) }
}

// ShortRoot puts the harness under a fresh short directory in /tmp
// (removed at cleanup), so that <ADHOC_HOME>/run is short enough for ssh
// ControlMaster sockets (remote.ControlDirUsable); t.TempDir() embeds the
// test name and can be too long.
func ShortRoot() Option {
	return func(h *Harness) {
		dir, err := os.MkdirTemp("/tmp", "ah-")
		if err != nil {
			h.t.Fatal(err)
		}
		h.t.Cleanup(func() { os.RemoveAll(dir) })
		h.Root = dir
	}
}

// WithConfig appends TOML text (whole tables, e.g. "[claude]\n...") to the
// harness config.toml, which holds only [env] passthrough otherwise.
func WithConfig(toml string) Option {
	return func(h *Harness) { h.config += "\n" + toml }
}

// WithClaude runs sessions with bin instead of the plain fakeclaude build
// (e.g. a wrapper script adding fakeclaude flags). It is called with
// claude's launch arguments.
func WithClaude(bin string) Option { return func(h *Harness) { h.claudeBin = bin } }

// FakeBin is the fakeclaude binary built by Build, for wrapper scripts.
func FakeBin() string { return fakeBin }

// KeepTMUX leaves the outer server's $TMUX/$TMUX_PANE in the launcher's
// environment, as when adhoc is started from inside another tmux.
func KeepTMUX() Option { return func(h *Harness) { h.keepTMUX = true } }

func randHex(t *testing.T) string {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

// New starts the outer server with the launcher in its pane and waits
// until the sidebar is drawn and the daemon answers.
func New(t *testing.T, opts ...Option) *Harness {
	t.Helper()
	if adhocBin == "" {
		t.Fatal("e2e: Build was not called (TestMain)")
	}
	id := randHex(t)
	h := &Harness{
		t:           t,
		Socket:      "adhoc-e2e-" + id,
		OuterSocket: "adhoc-e2e-" + id + "-outer",
		claudeBin:   fakeBin,
	}
	for _, o := range opts {
		o(h)
	}
	root := h.Root
	if root == "" {
		root = testutil.ShortTempDir(t)
	}
	h.Root = root
	h.Home = filepath.Join(root, "home")
	h.AdhocHome = filepath.Join(root, "ah")
	h.ClaudeHome = filepath.Join(root, "claude")
	h.Work = filepath.Join(root, "work")
	h.FakeLog = filepath.Join(root, "fakeclaude.log")
	for _, d := range []string{h.Home, filepath.Join(h.AdhocHome, "config"), h.ClaudeHome, h.Work} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	h.writeFile(filepath.Join(h.AdhocHome, "config", "config.toml"), "[env]\npassthrough = [\"FAKECLAUDE_*\"]\n"+h.config)
	// Trust the work dir in fakeclaude's claude.json so the new-session
	// form does not ask (adhoc only reads this file).
	trust, _ := json.Marshal(map[string]any{"projects": map[string]any{h.Work: map[string]any{"hasTrustDialogAccepted": true}}})
	h.writeFile(filepath.Join(h.ClaudeHome, ".claude.json"), string(trust))
	outerConf := filepath.Join(root, "outer.conf")
	h.writeFile(outerConf, "set -g status off\nset -g remain-on-exit on\nset -s escape-time 0\nset -g history-limit 5000\n")

	h.Inner = tmux.New(h.Socket)
	h.Outer = tmux.New(h.OuterSocket)
	h.Outer.ConfigFile = outerConf
	h.Outer.Env = []string{
		"HOME=" + h.Home, "PATH=" + os.Getenv("PATH"), "LANG=C.UTF-8", "TERM=xterm-256color",
	}
	t.Cleanup(h.cleanup)

	ctx := context.Background()
	if err := h.Outer.StartServer(ctx, tmux.ServerOpts{
		Session: "harness", Window: "term", Cwd: h.Work, Command: h.launchCommand(),
		Width: OuterWidth, Height: OuterHeight,
	}); err != nil {
		t.Fatalf("start outer tmux: %v", err)
	}
	panes, err := h.Outer.ListPanes(ctx)
	if err != nil || len(panes) != 1 {
		t.Fatalf("outer panes: %v %v", panes, err)
	}
	h.OuterPane = panes[0].ID
	h.WaitAttached()
	return h
}

func (h *Harness) writeFile(path, body string) {
	h.t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		h.t.Fatal(err)
	}
}

// Env is the environment adhoc runs with (launcher and CLI calls).
func (h *Harness) Env() []string {
	return append([]string{
		"HOME=" + h.Home,
		"PATH=" + os.Getenv("PATH"),
		"LANG=C.UTF-8",
		"ADHOC_HOME=" + h.AdhocHome,
		"ADHOC_SOCKET=" + h.Socket,
		"ADHOC_CLAUDE=" + h.claudeBin,
		"ADHOC_CLAUDE_HOME=" + h.ClaudeHome,
		"FAKECLAUDE_LOG=" + h.FakeLog,
	}, h.env...)
}

// AdhocBin is the adhoc binary built by Build.
func AdhocBin() string { return adhocBin }

// launchCommand is the outer pane's shell command: the launcher with the
// harness environment.
func (h *Harness) launchCommand() string {
	argv := []string{"env"}
	if !h.keepTMUX {
		argv = append(argv, "-u", "TMUX", "-u", "TMUX_PANE")
	}
	argv = append(argv, h.Env()...)
	argv = append(argv, h.launchEnv...)
	argv = append(argv, adhocBin)
	return claude.ShellQuote(argv)
}

func (h *Harness) ctx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 5*time.Second)
}

// WaitAttached waits until the outer pane shows the sidebar and the
// daemon answers.
func (h *Harness) WaitAttached() {
	h.t.Helper()
	h.WaitState(func(rpc.Snapshot) bool { return true }, 15*time.Second)
	// The launcher execs `tmux attach`, so the outer pane then runs tmux.
	h.WaitFor("the launcher to attach", 10*time.Second, func() bool {
		ctx, cancel := h.ctx()
		defer cancel()
		out, err := h.Outer.Run(ctx, "display-message", "-p", "-t", h.OuterPane, "#{pane_dead}|#{pane_current_command}")
		return err == nil && out == "0|tmux"
	})
	h.WaitScreen("adhoc", 10*time.Second)
}

// Keys sends tmux key names (e.g. "M-j", "M-ㅓ", "Enter") to the outer pane.
func (h *Harness) Keys(keys ...string) {
	h.t.Helper()
	ctx, cancel := h.ctx()
	defer cancel()
	if _, err := h.Outer.Run(ctx, append([]string{"send-keys", "-t", h.OuterPane}, keys...)...); err != nil {
		h.t.Fatalf("send-keys %q: %v", keys, err)
	}
}

// Type sends text literally to the outer pane.
func (h *Harness) Type(text string) {
	h.t.Helper()
	ctx, cancel := h.ctx()
	defer cancel()
	if _, err := h.Outer.Run(ctx, "send-keys", "-t", h.OuterPane, "-l", text); err != nil {
		h.t.Fatalf("send-keys -l %q: %v", text, err)
	}
}

// Screen is what the user sees.
func (h *Harness) Screen() string {
	ctx, cancel := h.ctx()
	defer cancel()
	s, err := h.Outer.CapturePane(ctx, h.OuterPane, false)
	if err != nil {
		return "capture failed: " + err.Error()
	}
	return s
}

// WaitFor polls cond every 50ms until it holds or d passes.
func (h *Harness) WaitFor(what string, d time.Duration, cond func() bool) {
	h.t.Helper()
	deadline := time.Now().Add(d)
	for !cond() {
		if time.Now().After(deadline) {
			h.t.Fatalf("timed out after %s waiting for %s\nscreen:\n%s", d, what, h.Screen())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// WaitScreen waits until the screen contains substr and returns it.
func (h *Harness) WaitScreen(substr string, d time.Duration) string {
	h.t.Helper()
	var s string
	h.WaitFor(fmt.Sprintf("screen to contain %q", substr), d, func() bool {
		s = h.Screen()
		return strings.Contains(s, substr)
	})
	return s
}

// CLI runs `adhoc args...` with the harness environment.
func (h *Harness) CLI(args ...string) (string, error) {
	return h.CLIEnv(nil, args...)
}

// CLIEnv is CLI with extra KEY=VALUE environment entries.
func (h *Harness) CLIEnv(extra []string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, adhocBin, args...)
	cmd.Env = append(h.Env(), extra...)
	cmd.Dir = h.Work
	out, err := cmd.Output()
	if ee, ok := err.(*exec.ExitError); ok {
		err = fmt.Errorf("adhoc %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(ee.Stderr)))
	}
	return strings.TrimSpace(string(out)), err
}

// MustCLI is CLI that fails the test on error.
func (h *Harness) MustCLI(args ...string) string {
	h.t.Helper()
	out, err := h.CLI(args...)
	if err != nil {
		h.t.Fatal(err)
	}
	return out
}

// NewSession creates a session in the work dir via the CLI and returns its id.
func (h *Harness) NewSession(name string) string {
	h.t.Helper()
	id := h.MustCLI("new", "--name", name, "--cwd", h.Work)
	h.WaitState(func(s rpc.Snapshot) bool { return s.Shown == id }, 10*time.Second)
	return id
}

func (h *Harness) state() (rpc.Snapshot, error) {
	out, err := h.CLI("list", "--json")
	if err != nil {
		return rpc.Snapshot{}, err
	}
	var s rpc.Snapshot
	if err := json.Unmarshal([]byte(out), &s); err != nil {
		return rpc.Snapshot{}, fmt.Errorf("list --json: %v: %q", err, out)
	}
	return s, nil
}

// State is the daemon snapshot (via `adhoc list --json`).
func (h *Harness) State() rpc.Snapshot {
	h.t.Helper()
	s, err := h.state()
	if err != nil {
		h.t.Fatal(err)
	}
	return s
}

// WaitState polls the snapshot until pred holds; CLI errors (daemon
// restarting) are retried.
func (h *Harness) WaitState(pred func(rpc.Snapshot) bool, d time.Duration) rpc.Snapshot {
	h.t.Helper()
	deadline := time.Now().Add(d)
	for {
		s, err := h.state()
		if err == nil && pred(s) {
			return s
		}
		if time.Now().After(deadline) {
			js, _ := json.MarshalIndent(s, "", "  ")
			h.t.Fatalf("timed out after %s waiting for state (last error %v)\nstate: %s\nscreen:\n%s", d, err, js, h.Screen())
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// Session returns the view of id in s.
func Session(s rpc.Snapshot, id string) (rpc.SessionView, bool) {
	for _, v := range s.Sessions {
		if v.ID == id {
			return v, true
		}
	}
	return rpc.SessionView{}, false
}

// ResizeClient resizes the outer window, i.e. the user's terminal.
func (h *Harness) ResizeClient(w, ht int) {
	h.t.Helper()
	ctx, cancel := h.ctx()
	defer cancel()
	if _, err := h.Outer.Run(ctx, "resize-window", "-t", h.OuterPane, "-x", fmt.Sprint(w), "-y", fmt.Sprint(ht)); err != nil {
		h.t.Fatalf("resize outer: %v", err)
	}
}

// OuterDead reports whether the outer pane's process (launcher / tmux
// client) has exited.
func (h *Harness) OuterDead() bool {
	ctx, cancel := h.ctx()
	defer cancel()
	out, err := h.Outer.Run(ctx, "display-message", "-p", "-t", h.OuterPane, "#{pane_dead}")
	return err == nil && out == "1"
}

// Detach presses M-q and waits for the tmux client to exit.
func (h *Harness) Detach() {
	h.t.Helper()
	h.Keys("M-q")
	h.WaitFor("the client to detach", 10*time.Second, h.OuterDead)
}

// CloseTerminal simulates closing the user's terminal: the attached tmux
// client (the outer pane's process) gets SIGHUP.
func (h *Harness) CloseTerminal() {
	h.t.Helper()
	ctx, cancel := h.ctx()
	defer cancel()
	out, err := h.Outer.Run(ctx, "display-message", "-p", "-t", h.OuterPane, "#{pane_pid}")
	if err != nil {
		h.t.Fatalf("outer pane pid: %v", err)
	}
	pid, err := strconv.Atoi(out)
	if err != nil || pid <= 1 {
		h.t.Fatalf("outer pane pid %q", out)
	}
	if err := syscall.Kill(pid, syscall.SIGHUP); err != nil {
		h.t.Fatalf("SIGHUP client %d: %v", pid, err)
	}
	h.WaitFor("the client to exit", 10*time.Second, h.OuterDead)
}

// Reattach re-runs the launcher in the outer pane.
func (h *Harness) Reattach() {
	h.t.Helper()
	ctx, cancel := h.ctx()
	defer cancel()
	if _, err := h.Outer.Run(ctx, "respawn-pane", "-k", "-t", h.OuterPane, h.launchCommand()); err != nil {
		h.t.Fatalf("respawn outer pane: %v", err)
	}
	h.WaitAttached()
}

// KillInner simulates a reboot or WSL shutdown: the inner tmux server dies
// with every process in it (claude sessions, the daemon), so the attached
// client in the outer pane exits too. It waits until every process of the
// test is gone; the store and claude's files survive.
func (h *Harness) KillInner() {
	h.t.Helper()
	killServer(h.t, h.Inner)
	h.WaitFor("the inner server to die", 10*time.Second, func() bool {
		ctx, cancel := h.ctx()
		defer cancel()
		return !h.Inner.HasServer(ctx)
	})
	h.WaitFor("the attached client to exit", 10*time.Second, h.OuterDead)
	h.WaitFor("every adhoc and fakeclaude process to exit", 15*time.Second, func() bool {
		return len(h.ourProcs()) == 0
	})
}

// Panes lists the inner server's panes.
func (h *Harness) Panes() []tmux.Pane {
	h.t.Helper()
	ctx, cancel := h.ctx()
	defer cancel()
	panes, err := h.Inner.ListPanes(ctx)
	if err != nil {
		h.t.Fatalf("list inner panes: %v", err)
	}
	return panes
}

// RolePane returns the inner pane with @adhoc_role role.
func (h *Harness) RolePane(role string) (tmux.Pane, bool) {
	for _, p := range h.Panes() {
		if p.Role == role {
			return p, true
		}
	}
	return tmux.Pane{}, false
}

// SessionPane returns the pane carrying @adhoc_sid id.
func (h *Harness) SessionPane(id string) (tmux.Pane, bool) {
	for _, p := range h.Panes() {
		if p.SID == id {
			return p, true
		}
	}
	return tmux.Pane{}, false
}

// Start is one fakeclaude start record from FAKECLAUDE_LOG.
type Start struct {
	Argv         []string `json:"argv"`
	PID          int      `json:"pid"`
	Cwd          string   `json:"cwd"`
	HasClaudeEnv bool     `json:"hasClaudeEnv"`
	ClaudeEnv    []string `json:"claudeEnv"`
	AdhocSid     string   `json:"adhocSid"`
	TS           int64    `json:"ts"` // start time, Unix nanoseconds
}

// Time is when the process started.
func (s Start) Time() time.Time { return time.Unix(0, s.TS) }

// Starts reads every fakeclaude start so far.
func (h *Harness) Starts() []Start {
	h.t.Helper()
	f, err := os.Open(h.FakeLog)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		h.t.Fatal(err)
	}
	defer f.Close()
	var out []Start
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var s Start
		if err := json.Unmarshal(sc.Bytes(), &s); err != nil {
			h.t.Fatalf("fakeclaude log line %q: %v", sc.Text(), err)
		}
		out = append(out, s)
	}
	return out
}

// StartsFor returns the starts of session id.
func (h *Harness) StartsFor(id string) []Start {
	h.t.Helper()
	var out []Start
	for _, s := range h.Starts() {
		if s.AdhocSid == id {
			out = append(out, s)
		}
	}
	return out
}

func (h *Harness) cleanup() {
	if h.t.Failed() {
		h.t.Logf("final screen:\n%s", h.Screen())
		for _, name := range []string{"daemon.log", "cli.log"} {
			if data, err := os.ReadFile(filepath.Join(h.AdhocHome, "state", "logs", name)); err == nil {
				h.t.Logf("%s:\n%s", name, data)
			}
		}
	}
	for _, c := range []*tmux.Client{h.Inner, h.Outer} {
		if c != nil {
			killServer(h.t, c)
		}
	}
	// Killing the servers hangs up every fakeclaude, which runs its
	// SessionEnd hook (`adhoc hook`) on the way out; with the daemon gone
	// the hook writes the spool. Wait for them, or the temp dir removal
	// races with those writes ("directory not empty").
	deadline := time.Now().Add(10 * time.Second)
	for {
		left := h.ourProcs()
		if len(left) == 0 {
			break
		}
		if time.Now().After(deadline) {
			h.t.Logf("processes still running after cleanup: %v", left)
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// ourProcs lists the pids of running processes started from the binaries
// Build made (adhoc, fakeclaude) or from the plugin's adhoc symlink
// (hooks). Tests run one at a time, so these belong to the current test.
func (h *Harness) ourProcs() []int {
	hookBin := filepath.Join(h.AdhocHome, "data", "plugin", "bin", "adhoc")
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	var pids []int
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		cmdline, err := os.ReadFile("/proc/" + e.Name() + "/cmdline")
		if err != nil {
			continue
		}
		argv0, _, _ := strings.Cut(string(cmdline), "\x00")
		if argv0 == adhocBin || argv0 == fakeBin || argv0 == hookBin {
			// Zombies have an empty cmdline, so they never match.
			pids = append(pids, pid)
		}
	}
	return pids
}

// killServer stops a harness server and removes its socket file, which
// tmux 3.4 does not always unlink.
func killServer(t *testing.T, c *tmux.Client) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !c.HasServer(ctx) {
		return
	}
	sock, _ := c.Run(ctx, "display-message", "-p", "#{socket_path}")
	if _, err := c.Run(ctx, "kill-server"); err != nil && c.HasServer(ctx) {
		t.Errorf("kill-server %s: %v", c.Socket, err)
	}
	if strings.HasSuffix(sock, "/"+c.Socket) {
		_ = os.Remove(sock)
	}
}

// sessionPaneID returns the pane of session id, failing the test if there
// is none.
func (h *Harness) sessionPaneID(id string) string {
	h.t.Helper()
	p, ok := h.SessionPane(id)
	if !ok {
		h.t.Fatalf("no pane for session %s", id)
	}
	return p.ID
}

// SessionKeys sends tmux key names straight to session id's pane on the
// inner server (shown or hidden), whatever has the user's focus.
func (h *Harness) SessionKeys(id string, keys ...string) {
	h.t.Helper()
	pane := h.sessionPaneID(id)
	ctx, cancel := h.ctx()
	defer cancel()
	if _, err := h.Inner.Run(ctx, append([]string{"send-keys", "-t", pane}, keys...)...); err != nil {
		h.t.Fatalf("send-keys to %s %q: %v", id, keys, err)
	}
}

// SessionLine types text literally into session id's pane and presses
// Enter.
func (h *Harness) SessionLine(id, text string) {
	h.t.Helper()
	pane := h.sessionPaneID(id)
	ctx, cancel := h.ctx()
	defer cancel()
	if _, err := h.Inner.Run(ctx, "send-keys", "-t", pane, "-l", text); err != nil {
		h.t.Fatalf("send-keys -l to %s %q: %v", id, text, err)
	}
	if _, err := h.Inner.Run(ctx, "send-keys", "-t", pane, "Enter"); err != nil {
		h.t.Fatalf("send-keys Enter to %s: %v", id, err)
	}
}

// PaneScreen captures an inner pane.
func (h *Harness) PaneScreen(pane string) string {
	ctx, cancel := h.ctx()
	defer cancel()
	s, err := h.Inner.CapturePane(ctx, pane, false)
	if err != nil {
		return "capture failed: " + err.Error()
	}
	return s
}

// SidebarScreen is the sidebar pane alone, without the session output
// next to it.
func (h *Harness) SidebarScreen() string {
	h.t.Helper()
	sb, ok := h.RolePane(tmux.RoleSidebar)
	if !ok {
		h.t.Fatal("no sidebar pane")
	}
	return h.PaneScreen(sb.ID)
}

// WaitSidebar waits until cond holds for the sidebar pane's text and
// returns that text.
func (h *Harness) WaitSidebar(what string, d time.Duration, cond func(string) bool) string {
	h.t.Helper()
	var s string
	deadline := time.Now().Add(d)
	for {
		s = h.SidebarScreen()
		if cond(s) {
			return s
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("timed out after %s waiting for %s in the sidebar\nsidebar:\n%s", d, what, s)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// WaitSession polls the snapshot until pred holds for session id and
// returns that session's view.
func (h *Harness) WaitSession(id string, d time.Duration, pred func(rpc.SessionView) bool) rpc.SessionView {
	h.t.Helper()
	s := h.WaitState(func(s rpc.Snapshot) bool {
		v, ok := Session(s, id)
		return ok && pred(v)
	}, d)
	v, _ := Session(s, id)
	return v
}

// Event is one line of `adhoc events --plain`.
type Event struct{ Kind, Detail string }

// Events lists the recorded events of session id, oldest first.
func (h *Harness) Events(id string) []Event {
	h.t.Helper()
	out := h.MustCLI("events", id, "--plain", "--limit", "500")
	var evs []Event
	for _, line := range strings.Split(out, "\n") {
		// "2006-01-02 15:04:05.000  Kind  detail"
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		evs = append(evs, Event{Kind: f[2], Detail: strings.Join(f[3:], " ")})
	}
	return evs
}

// SpoolFile is the hook spool (paths.Paths.SpoolFile under ADHOC_HOME).
func (h *Harness) SpoolFile() string { return filepath.Join(h.AdhocHome, "state", "spool.jsonl") }
