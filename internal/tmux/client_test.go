package tmux

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStartServerAndListPanes(t *testing.T) {
	c := newTestClient(t)
	ctx := context.Background()
	if c.HasServer(ctx) {
		t.Fatal("HasServer true before StartServer")
	}
	startServer(t, c)
	if !c.HasServer(ctx) {
		t.Fatal("HasServer false after StartServer")
	}
	panes, err := c.ListPanes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(panes) != 1 {
		t.Fatalf("got %d panes, want 1: %+v", len(panes), panes)
	}
	p := panes[0]
	if p.PID <= 0 || p.Dead {
		t.Errorf("pane PID=%d Dead=%v, want PID>0 and alive", p.PID, p.Dead)
	}
	if !strings.HasPrefix(p.ID, "%") || !strings.HasPrefix(p.WindowID, "@") || !strings.HasPrefix(p.SessionID, "$") {
		t.Errorf("bad ids: %+v", p)
	}
	if p.WindowName != MainWindowName || p.Width != 120 || p.CurrentCommand != "sleep" || !p.Active {
		t.Errorf("unexpected pane: %+v", p)
	}
}

func TestPaneOptionsRoundTrip(t *testing.T) {
	c := newTestClient(t)
	ctx := context.Background()
	startServer(t, c)
	p2, w2, err := c.NewWindow(ctx, WindowOpts{
		Session: DefaultSession, Name: "s-a|b", Cwd: t.TempDir(),
		Command: "sleep 1000", Env: map[string]string{"ADHOC_SID": "abc"}, Detached: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.SetPaneOption(ctx, p2, OptSID, "abc"); err != nil {
		t.Fatal(err)
	}
	if err := c.SetPaneOption(ctx, p2, OptRole, "x"); err != nil {
		t.Fatal(err)
	}
	panes, err := c.ListPanes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(panes) != 2 {
		t.Fatalf("got %d panes, want 2", len(panes))
	}
	got, ok := paneByID(panes, p2)
	if !ok {
		t.Fatalf("pane %s missing", p2)
	}
	if got.SID != "abc" || got.Role != "x" || got.WindowID != w2 || got.WindowName != "s-a|b" || got.CurrentCommand != "sleep" {
		t.Errorf("session pane = %+v", got)
	}
	for _, p := range panes {
		if p.ID == p2 {
			continue
		}
		// Empty options on the other pane must not shift its fields.
		if p.SID != "" || p.Role != "" || p.WindowName != MainWindowName || p.CurrentCommand != "sleep" || p.PID <= 0 {
			t.Errorf("main pane = %+v", p)
		}
	}
}

func TestRunTimeoutKills(t *testing.T) {
	c := newTestClient(t)
	startServer(t, c)
	c.Timeout = 100 * time.Millisecond
	start := time.Now()
	// The server outlives kill-server until this job ends, so keep it short.
	_, err := c.Run(context.Background(), "run-shell", "sleep 2")
	if err == nil {
		t.Fatal("expected a timeout error")
	}
	if el := time.Since(start); el > time.Second {
		t.Fatalf("Run returned after %v, want < 1s", el)
	}
}

func TestRunRefusesEmptySocket(t *testing.T) {
	c := New("")
	if _, err := c.Run(context.Background(), "list-sessions"); err == nil {
		t.Fatal("Run with empty socket must fail")
	}
}

func TestServerEnvIsExactlyClientEnv(t *testing.T) {
	c := newTestClient(t)
	t.Setenv("ADHOC_TEST_LEAK", "1")
	t.Setenv("CLAUDECODE", "1")
	dir := t.TempDir()
	envFile := filepath.Join(dir, "env.txt")
	c.Env = []string{"HOME=" + dir, "PATH=/usr/bin:/bin", "FOO=1"}
	err := c.StartServer(context.Background(), ServerOpts{
		Session: DefaultSession, Window: MainWindowName, Cwd: dir,
		Command: "env > " + envFile + ".tmp && mv " + envFile + ".tmp " + envFile + "; exec sleep 1000",
	})
	if err != nil {
		t.Fatal(err)
	}
	var data []byte
	waitFor(t, 5*time.Second, "env file", func() bool {
		data, err = os.ReadFile(envFile)
		return err == nil
	})
	// Variables tmux or the pane shell set themselves.
	allowed := map[string]bool{"HOME": true, "PATH": true, "FOO": true,
		"TMUX": true, "TMUX_PANE": true, "PWD": true, "OLDPWD": true, "SHLVL": true, "_": true, "TERM": true,
		"SHELL": true, "TERM_PROGRAM": true, "TERM_PROGRAM_VERSION": true, "LOGNAME": true}
	var sawFoo bool
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		k, v, _ := strings.Cut(line, "=")
		if !allowed[k] {
			t.Errorf("unexpected variable in pane: %s", line)
		}
		if k == "FOO" && v == "1" {
			sawFoo = true
		}
	}
	if !sawFoo {
		t.Errorf("FOO=1 missing from pane env:\n%s", data)
	}
}

func TestNewWindowAndCapture(t *testing.T) {
	c := newTestClient(t)
	ctx := context.Background()
	startServer(t, c)
	pane, win, err := c.NewWindow(ctx, WindowOpts{
		Session: DefaultSession, Name: "s-1", Command: "echo hello-$ADHOC_SID; exec sleep 1000",
		Env: map[string]string{"ADHOC_SID": "xyz"}, Detached: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(pane, "%") || !strings.HasPrefix(win, "@") {
		t.Fatalf("ids %q %q", pane, win)
	}
	waitFor(t, 5*time.Second, "pane output", func() bool {
		out, err := c.CapturePane(ctx, pane, false)
		return err == nil && strings.Contains(out, "hello-xyz")
	})
	// The main window must stay current (-d).
	if cur := mustRun(t, c, "display", "-p", "-t", "=adhoc:", "#{window_name}"); cur != MainWindowName {
		t.Errorf("current window %q, want %q", cur, MainWindowName)
	}
}

func TestBatchAndTrailingSemicolon(t *testing.T) {
	c := newTestClient(t)
	ctx := context.Background()
	startServer(t, c)
	_, err := c.Batch(ctx,
		[]string{"set-option", "-g", "@a", "x;"},
		[]string{"set-option", "-g", "@b", ";"},
		[]string{"set-option", "-g", "@c", "plain"},
	)
	if err != nil {
		t.Fatal(err)
	}
	for opt, want := range map[string]string{"@a": "x;", "@b": ";", "@c": "plain"} {
		if got := mustRun(t, c, "show-options", "-gv", opt); got != want {
			t.Errorf("%s = %q, want %q", opt, got, want)
		}
	}
	// Run keeps a bare ";" as a separator.
	mustRun(t, c, "set-option", "-g", "@d", "1", ";", "set-option", "-g", "@e", "2;")
	if got := mustRun(t, c, "show-options", "-gv", "@e"); got != "2;" {
		t.Errorf("@e = %q", got)
	}
}

func TestSetGlobalOptionRefusesWindowSize(t *testing.T) {
	c := New("adhoc-test-never-started")
	if err := c.SetGlobalOption(context.Background(), "window-size", "manual"); err == nil {
		t.Fatal("expected refusal")
	}
}

func TestListClientsEmpty(t *testing.T) {
	c := newTestClient(t)
	startServer(t, c)
	cl, err := c.ListClients(context.Background())
	if err != nil || len(cl) != 0 {
		t.Fatalf("ListClients = %v, %v", cl, err)
	}
}

func TestParsePanes(t *testing.T) {
	out := "%0|@0|$0|10|0|||30|49|1|0|sidebar||3|adhoc|main\n" +
		"%4|@3|$0|12|1|0|9|169|49|0|1||sid-1||claude|s-a|b c\n"
	panes, err := parsePanes(out)
	if err != nil {
		t.Fatal(err)
	}
	want := []Pane{
		{ID: "%0", WindowID: "@0", SessionID: "$0", PID: 10, Width: 30, Height: 49, Active: true, Role: "sidebar", Drags: "3", CurrentCommand: "adhoc", WindowName: "main"},
		{ID: "%4", WindowID: "@3", SessionID: "$0", PID: 12, Dead: true, DeadSignal: 9, Width: 169, Height: 49, Zoomed: true, SID: "sid-1", CurrentCommand: "claude", WindowName: "s-a|b c"},
	}
	if len(panes) != len(want) {
		t.Fatalf("got %d panes", len(panes))
	}
	for i := range want {
		if panes[i] != want[i] {
			t.Errorf("pane %d = %+v, want %+v", i, panes[i], want[i])
		}
	}
	if _, err := parsePanes("%0|@0\n"); err == nil {
		t.Error("malformed line accepted")
	}
}

func TestParseVersion(t *testing.T) {
	for in, want := range map[string][3]int{
		"tmux 3.4\n":     {3, 4, 1},
		"tmux 3.3a":      {3, 3, 1},
		"tmux 3.2a":      {3, 2, 1},
		"tmux next-3.5":  {3, 5, 1},
		"tmux 10.1-rc2":  {10, 1, 1},
		"tmux master":    {0, 0, 0},
		"something else": {0, 0, 0},
	} {
		maj, mn, ok := ParseVersion(in)
		if got := [3]int{maj, mn, map[bool]int{true: 1}[ok]}; got != want {
			t.Errorf("ParseVersion(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestCheckVersion(t *testing.T) {
	c := New("adhoc-test-never-started")
	if _, err := exec.LookPath("tmux"); err == nil {
		if v, err := c.CheckVersion(context.Background()); err != nil {
			t.Errorf("installed tmux %q rejected: %v", v, err)
		}
	}
	c.Bin = "adhoc-no-such-tmux"
	if _, err := c.CheckVersion(context.Background()); err == nil || !strings.Contains(err.Error(), "apt-get install -y tmux") {
		t.Errorf("missing tmux: %v", err)
	}
}

func TestDescribeSkipsGlobalOptionValues(t *testing.T) {
	got := describe([]string{"-f", "/x/tmux.conf", "new-session", "-d", ";", "set", "-g", "@a", "b"})
	if got != "new-session;set" {
		t.Errorf("describe = %q", got)
	}
}

// TestCwdIsNotFormatExpanded: tmux expands -c as a format, so a directory
// named like "#S" or "#(cmd)" must reach the pane literally and never run
// a shell job.
func TestCwdIsNotFormatExpanded(t *testing.T) {
	c := newTestClient(t)
	ctx := context.Background()
	base := t.TempDir()
	// A path cannot hold '/', so the job finds the marker via the server env.
	marker := filepath.Join(base, "marker")
	c.Env = append(c.Env, "ADHOC_TEST_MARKER="+marker)
	dirs := []string{
		filepath.Join(base, "a#(touch $ADHOC_TEST_MARKER)"),
		filepath.Join(base, "b#{pane_id}"),
		filepath.Join(base, "c#S"),
		filepath.Join(base, "d##e;"),
	}
	for _, d := range dirs {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.StartServer(ctx, ServerOpts{
		Session: DefaultSession, Window: MainWindowName, Cwd: dirs[0],
		Command: "sleep 1000", Width: 120, Height: 40,
	}); err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	panes, err := c.ListPanes(ctx)
	if err != nil || len(panes) != 1 {
		t.Fatalf("panes %v %v", panes, err)
	}
	want := map[string]string{panes[0].ID: dirs[0]}
	for _, d := range dirs[1:] {
		pane, _, err := c.NewWindow(ctx, WindowOpts{Session: DefaultSession, Cwd: d, Command: "sleep 1000", Detached: true})
		if err != nil {
			t.Fatalf("NewWindow %s: %v", d, err)
		}
		want[pane] = d
	}
	if panes, err = c.ListPanes(ctx); err != nil {
		t.Fatal(err)
	}
	for _, p := range panes {
		got, err := os.Readlink(fmt.Sprintf("/proc/%d/cwd", p.PID))
		if err != nil {
			t.Fatal(err)
		}
		if got != want[p.ID] {
			t.Errorf("pane %s runs in %q, want %q", p.ID, got, want[p.ID])
		}
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("a #(...) job in the directory name was executed")
	}
}
