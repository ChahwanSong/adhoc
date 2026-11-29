//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/plugin"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/tmux"
)

func TestMain(m *testing.M) {
	cleanup, err := Build()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	code := m.Run()
	cleanup()
	os.Exit(code)
}

const sidebarWidth = 34 // config default

func shownIs(id string) func(rpc.Snapshot) bool {
	return func(s rpc.Snapshot) bool { return s.Shown == id }
}

func TestLaunchShowsSidebar(t *testing.T) {
	h := New(t)
	screen := h.WaitScreen("M-n", 10*time.Second)
	if !strings.Contains(screen, "adhoc") {
		t.Fatalf("no adhoc header:\n%s", screen)
	}
	sb, ok := h.RolePane(tmux.RoleSidebar)
	if !ok || sb.Width != sidebarWidth {
		t.Errorf("sidebar pane %+v (found %v), want width %d", sb, ok, sidebarWidth)
	}
	if _, ok := h.RolePane(tmux.RolePlaceholder); !ok {
		t.Error("no placeholder pane")
	}
	if _, ok := h.RolePane(tmux.RoleDaemon); !ok {
		t.Error("no daemon pane")
	}

	// Running adhoc inside one of its own panes focuses the sidebar
	// instead of nesting a client.
	h.MustCLI("focus", "slot")
	h.WaitState(func(s rpc.Snapshot) bool { return s.Focus == rpc.FocusSlot }, 5*time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sock, err := h.Inner.Run(ctx, "display-message", "-p", "#{socket_path}")
	if err != nil {
		t.Fatal(err)
	}
	if out, err := h.CLIEnv([]string{"TMUX=" + sock + ",1,0", "TMUX_PANE=" + sb.ID}); err != nil {
		t.Fatalf("launcher inside adhoc: %v (%s)", err, out)
	}
	h.WaitState(func(s rpc.Snapshot) bool { return s.Focus == rpc.FocusSidebar }, 5*time.Second)
	if n := countRole(h, tmux.RoleDaemon); n != 1 {
		t.Errorf("%d daemon panes", n)
	}
}

func countRole(h *Harness, role string) int {
	n := 0
	for _, p := range h.Panes() {
		if p.Role == role {
			n++
		}
	}
	return n
}

func TestCreateAndSwitch(t *testing.T) {
	h := New(t)
	ids := []string{h.NewSession("one"), h.NewSession("two"), h.NewSession("three")}
	h.WaitScreen("fakeclaude three", 10*time.Second)
	h.WaitScreen("3 ○ three", 5*time.Second) // sidebar row: index, icon, name

	// Fourth session through the M-n popup: type a name and press Enter.
	h.Keys("M-n")
	h.WaitScreen("New session", 10*time.Second)
	h.Type("four")
	h.Keys("Enter")
	s := h.WaitState(func(s rpc.Snapshot) bool { return len(s.Sessions) == 4 }, 10*time.Second)
	four := s.Sessions[3]
	if four.Name != "four" || four.Cwd != h.Work {
		t.Fatalf("popup session %+v, want name four in %s", four, h.Work)
	}
	ids = append(ids, four.ID)
	h.WaitState(shownIs(four.ID), 10*time.Second)
	h.WaitScreen("fakeclaude four", 10*time.Second)

	steps := []struct {
		key  string
		want int // index into ids
	}{
		{"M-j", 0}, // wraps after the last
		{"M-k", 3}, // wraps before the first
		{"M-2", 1},
		{"M-ㅓ", 2}, // Hangul-mode M-j
		{"M-ㅏ", 1}, // Hangul-mode M-k
	}
	for _, st := range steps {
		h.Keys(st.key)
		h.WaitState(shownIs(ids[st.want]), 5*time.Second)
		name := []string{"one", "two", "three", "four"}[st.want]
		h.WaitScreen("fakeclaude "+name, 5*time.Second)
	}
	// Hidden sessions stay in their home windows; the sidebar keeps its width.
	if sb, _ := h.RolePane(tmux.RoleSidebar); sb.Width != sidebarWidth {
		t.Errorf("sidebar width %d", sb.Width)
	}
	if n := len(h.Starts()); n != 4 {
		t.Errorf("fakeclaude starts = %d, want 4", n)
	}
}

func TestDetachReattachKeepsSessions(t *testing.T) {
	t.Run("detach", func(t *testing.T) { testReattach(t, (*Harness).Detach) })
	// Spec §7 v0.1: closing the terminal (the client gets SIGHUP) keeps
	// every session, like a detach.
	t.Run("terminal closed", func(t *testing.T) { testReattach(t, (*Harness).CloseTerminal) })
}

func testReattach(t *testing.T, leave func(*Harness)) {
	h := New(t)
	a, b := h.NewSession("a"), h.NewSession("b")
	before := h.Starts()
	if len(before) != 2 {
		t.Fatalf("starts = %d", len(before))
	}
	leave(h)
	if n := len(h.Panes()); n == 0 {
		t.Fatal("adhoc server has no panes after the client left")
	}
	// Sessions keep running with no client attached.
	for _, st := range before {
		if err := syscall.Kill(st.PID, 0); err != nil {
			t.Errorf("fakeclaude %d died after detach: %v", st.PID, err)
		}
	}
	h.Reattach()
	s := h.WaitState(func(s rpc.Snapshot) bool { return len(s.Sessions) == 2 }, 10*time.Second)
	if s.Sessions[0].ID != a || s.Sessions[1].ID != b || s.Shown != b {
		t.Errorf("after reattach: %+v", s)
	}
	for _, v := range s.Sessions {
		if v.Dead || v.State == "exited" {
			t.Errorf("session %s %s after reattach", v.Name, v.State)
		}
	}
	h.WaitScreen("fakeclaude b", 10*time.Second)
	if n := countRole(h, tmux.RoleDaemon); n != 1 {
		t.Errorf("%d daemon panes after reattach", n)
	}
	if after := h.Starts(); len(after) != 2 {
		t.Errorf("reattach started claude again: %d starts", len(after))
	}
	for _, st := range before {
		if err := syscall.Kill(st.PID, 0); err != nil {
			t.Errorf("fakeclaude %d gone after reattach: %v", st.PID, err)
		}
	}
}

func TestResizeKeepsSidebarWidth(t *testing.T) {
	h := New(t)
	id := h.NewSession("r")
	other := h.NewSession("hidden")
	h.MustCLI("show", id)
	h.WaitState(shownIs(id), 5*time.Second)

	for _, sz := range [][2]int{{120, 40}, {60, 15}, {200, 50}, {150, 30}, {OuterWidth, OuterHeight}} {
		w, ht := sz[0], sz[1]
		h.ResizeClient(w, ht)
		// A narrow terminal narrows the sidebar to 35% (at least 24) so
		// the slot keeps room for claude.
		sbW := min(sidebarWidth, max(24, w*35/100))
		slotW := w - sbW - 1 // border column
		h.WaitFor(fmt.Sprintf("layout at %dx%d", w, ht), 10*time.Second, func() bool {
			sb, ok1 := h.RolePane(tmux.RoleSidebar)
			slot, ok2 := h.SessionPane(id)
			hid, ok3 := h.SessionPane(other)
			// The inner status line takes one row and the main window's
			// pane-border-status (the slot's session label) another.
			return ok1 && ok2 && ok3 && sb.Width == sbW &&
				slot.Width == slotW && slot.Height == ht-2 &&
				hid.Width == slotW && hid.Height == ht-2
		})
	}
	// No resize storm: the inner server is idle once the layout settled.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	pidStr, err := h.Inner.Run(ctx, "display-message", "-p", "#{pid}")
	if err != nil {
		t.Fatal(err)
	}
	pid, _ := strconv.Atoi(pidStr)
	if cpu := cpuPercent(t, pid, time.Second); cpu > 50 {
		t.Errorf("tmux server at %.0f%% CPU after resizes", cpu)
	}
	if cpu := cpuPercent(t, daemonPID(h), time.Second); cpu > 50 {
		t.Errorf("daemon at %.0f%% CPU after resizes", cpu)
	}
}

func daemonPID(h *Harness) int {
	h.t.Helper()
	p, ok := h.RolePane(tmux.RoleDaemon)
	if !ok {
		h.t.Fatal("no daemon pane")
	}
	return p.PID
}

// cpuPercent samples utime+stime of pid over d.
func cpuPercent(t *testing.T, pid int, d time.Duration) float64 {
	t.Helper()
	ticks := func() int {
		data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			t.Fatal(err)
		}
		s := string(data)
		f := strings.Fields(s[strings.LastIndexByte(s, ')')+2:])
		u, _ := strconv.Atoi(f[11]) // field 14 utime
		k, _ := strconv.Atoi(f[12]) // field 15 stime
		return u + k
	}
	start := ticks()
	time.Sleep(d)
	const clkTck = 100 // USER_HZ on Linux
	return float64(ticks()-start) / clkTck / d.Seconds() * 100
}

func TestPaneEnvIsScrubbed(t *testing.T) {
	// Launched from "inside Claude Code inside another tmux".
	h := New(t, KeepTMUX(), WithLaunchEnv("CLAUDECODE=1", "CLAUDE_CODE_SESSION_ID=x", "AI_AGENT=claude"))
	id := h.NewSession("env")
	h.WaitFor("fakeclaude start", 5*time.Second, func() bool { return len(h.StartsFor(id)) == 1 })
	st := h.StartsFor(id)[0]
	if st.HasClaudeEnv || len(st.ClaudeEnv) != 0 {
		t.Errorf("session pane saw %v", st.ClaudeEnv)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	env, err := h.Inner.Run(ctx, "show-environment", "-g")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(env, "\n") {
		name, _, _ := strings.Cut(line, "=")
		if name == plugin.EnvPluginDirs {
			continue // set by adhoc on purpose (v0.2 plugin), checked below
		}
		if name == "CLAUDECODE" || name == "AI_AGENT" || strings.HasPrefix(name, "CLAUDE_CODE_") ||
			name == "TMUX" || name == "TMUX_PANE" {
			t.Errorf("tmux server environment has %s", line)
		}
	}
	pluginDirs := plugin.EnvPluginDirs + "=" + filepath.Join(h.AdhocHome, "data", "plugin")
	for _, want := range []string{"ADHOC_SOCKET=" + h.Socket, "ADHOC_HOME=" + h.AdhocHome, "FAKECLAUDE_LOG=" + h.FakeLog, pluginDirs} {
		if !slices.Contains(strings.Split(env, "\n"), want) {
			t.Errorf("tmux server environment lacks %s", want)
		}
	}
}

func TestDaemonRespawnKeepsSessions(t *testing.T) {
	h := New(t)
	a, b := h.NewSession("a"), h.NewSession("b")
	h.WaitScreen("2 ○ b", 5*time.Second)
	pid := daemonPID(h)
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	h.WaitFor("a new daemon", 3*time.Second, func() bool {
		p, ok := h.RolePane(tmux.RoleDaemon)
		return ok && !p.Dead && p.PID != pid
	})
	s := h.WaitState(func(s rpc.Snapshot) bool { return len(s.Sessions) == 2 }, 3*time.Second)
	if s.Sessions[0].ID != a || s.Sessions[1].ID != b || s.Shown != b {
		t.Errorf("after daemon respawn: %+v", s)
	}
	for _, v := range s.Sessions {
		if v.Dead {
			t.Errorf("session %s dead after daemon respawn", v.Name)
		}
	}
	h.WaitFor("the sidebar to reconnect", 5*time.Second, func() bool {
		sc := h.Screen()
		return strings.Contains(sc, "2 ○ b") && !strings.Contains(sc, "reconnecting")
	})
	// The new daemon still drives the layout.
	h.Keys("M-k")
	h.WaitState(shownIs(a), 5*time.Second)
	h.WaitScreen("fakeclaude a", 5*time.Second)
	if n := len(h.Starts()); n != 2 {
		t.Errorf("fakeclaude starts = %d, want 2", n)
	}
}

func TestResumeAfterExit(t *testing.T) {
	h := New(t)
	id := h.NewSession("res")
	h.WaitScreen("fakeclaude res", 10*time.Second)
	// A first prompt creates the transcript, so resume uses --resume.
	h.Type("hello")
	h.Keys("Enter")
	h.WaitState(func(s rpc.Snapshot) bool {
		v, _ := Session(s, id)
		return v.State == "working"
	}, 10*time.Second)
	h.WaitState(func(s rpc.Snapshot) bool {
		v, _ := Session(s, id)
		return v.State == "idle" || v.State == "done"
	}, 10*time.Second)
	h.Type("/exit")
	h.Keys("Enter")
	h.WaitState(func(s rpc.Snapshot) bool {
		v, _ := Session(s, id)
		return v.State == "exited" && v.Dead
	}, 10*time.Second)
	h.WaitScreen("exit 0", 5*time.Second) // sidebar detail line

	h.Keys("M-r")
	h.WaitFor("a second fakeclaude start", 10*time.Second, func() bool { return len(h.StartsFor(id)) == 2 })
	st := h.StartsFor(id)
	if !slices.Contains(st[0].Argv, "--session-id") {
		t.Errorf("first start argv %q", st[0].Argv)
	}
	if i := slices.Index(st[1].Argv, "--resume"); i < 0 || i+1 >= len(st[1].Argv) || st[1].Argv[i+1] != id {
		t.Errorf("resume argv %q, want --resume %s", st[1].Argv, id)
	}
	h.WaitState(func(s rpc.Snapshot) bool {
		v, _ := Session(s, id)
		return !v.Dead && v.State != "exited" && s.Shown == id
	}, 10*time.Second)
	h.WaitScreen("fakeclaude res", 10*time.Second)
}

func TestStatusWorkingAndDone(t *testing.T) {
	h := New(t)
	other := h.NewSession("other")
	id := h.NewSession("busy")
	h.WaitScreen("fakeclaude busy", 10*time.Second)
	h.Type("/fake busy 4")
	h.Keys("Enter")
	h.WaitState(func(s rpc.Snapshot) bool {
		v, _ := Session(s, id)
		return v.State == "working"
	}, 5*time.Second)
	h.WaitScreen("⚡1", 5*time.Second) // header count

	// Switch away while it works; the finished turn is then unread.
	h.Keys("M-k")
	h.WaitState(shownIs(other), 5*time.Second)
	s := h.WaitState(func(s rpc.Snapshot) bool {
		v, _ := Session(s, id)
		return v.State == "done" && v.Unread
	}, 10*time.Second)
	if s.Counts["done"] != 1 {
		t.Errorf("counts %v", s.Counts)
	}
	h.WaitScreen("✓1", 5*time.Second)

	// M-u jumps to it and marks it seen.
	h.Keys("M-u")
	h.WaitState(func(s rpc.Snapshot) bool {
		v, _ := Session(s, id)
		return s.Shown == id && v.State == "idle" && !v.Unread
	}, 5*time.Second)
}
