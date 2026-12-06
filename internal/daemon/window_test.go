package daemon

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/guardwin"
	"github.com/ChahwanSong/adhoc/internal/hook"
	"github.com/ChahwanSong/adhoc/internal/paths"
	"github.com/ChahwanSong/adhoc/internal/remote"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/store"
	"github.com/ChahwanSong/adhoc/internal/tmux"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

// fakeProc is a fake /proc and tmux for the window's peer checks.
type fakeProc struct {
	mu      sync.Mutex
	stats   map[int]procStat
	adhoc   map[int]bool
	base    map[int]string
	cmd     map[int][]string
	env     map[int][]string
	fds     map[int][3]string
	devs    map[string]uint64
	panes   map[string]bool
	clients []int
	paneErr error
	masters map[int]map[int]bool // pid -> pts numbers whose master it holds
}

func (f *fakeProc) stat(pid int) (procStat, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.stats[pid]
	return s, ok
}
func (f *fakeProc) isAdhoc(pid int, exe string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.adhoc[pid]
}
func (f *fakeProc) exeBase(pid int) string   { f.mu.Lock(); defer f.mu.Unlock(); return f.base[pid] }
func (f *fakeProc) cmdline(pid int) []string { f.mu.Lock(); defer f.mu.Unlock(); return f.cmd[pid] }
func (f *fakeProc) environ(pid int) []string { f.mu.Lock(); defer f.mu.Unlock(); return f.env[pid] }
func (f *fakeProc) fdLink(pid, fd int) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.fds[pid][fd]
}
func (f *fakeProc) ttyDev(path string) (uint64, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, ok := f.devs[path]
	return d, ok
}
func (f *fakeProc) paneTTYs(context.Context) (map[string]bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.panes, f.paneErr
}
func (f *fakeProc) holdsPTYMaster(pid, n int) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.masters[pid][n]
}
func (f *fakeProc) clientPIDs(context.Context) ([]int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.clients, nil
}

// Fixture pids: the tmux server 100, the session's claude 500 (start
// "777") and its guard hook 600, the popup 900 on /dev/pts/5, an
// attached client 950.
const (
	fxServer = 100
	fxClaude = 500
	fxHook   = 600
	fxPopup  = 900
	fxClient = 950
	fxTTY    = "/dev/pts/5"
	fxTTYNr  = 136<<8 | 5
)

type winFakeClock struct {
	mu   sync.Mutex
	mono time.Duration
	wall time.Time
}

func (c *winFakeClock) clock() winClock {
	return winClock{
		mono: func() time.Duration { c.mu.Lock(); defer c.mu.Unlock(); return c.mono },
		wall: func() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.wall },
	}
}

func (c *winFakeClock) advance(mono, wall time.Duration) {
	c.mu.Lock()
	c.mono += mono
	c.wall = c.wall.Add(wall)
	c.mu.Unlock()
}

type winFixture struct {
	t      *testing.T
	dbPath string
	d      *Daemon
	proc   *fakeProc
	clock  *winFakeClock
	s      *session
	flashs []string
}

func newWinFixture(t *testing.T) *winFixture {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "adhoc.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	sock := "adhoc-test-win-" + randHex(t)
	fx := &winFixture{t: t, dbPath: filepath.Join(dir, "adhoc.db")}
	d := &Daemon{
		p:     paths.Paths{Socket: sock, ConfigFile: filepath.Join(dir, "config.toml")},
		cfg:   config.Default(),
		icons: theme.IconSet(""),
		hosts: newHostsState(),
		st:    st,
		log:   log.New(io.Discard, "", 0),
		tm:    tmux.New(sock),
		notes: make(chan note, 64),
		ready: true, serverPID: fxServer, adhocBin: "/x/adhoc",
		labels: map[string]string{}, globals: map[string]string{},
	}
	d.onFlash = func(msg string) { fx.flashs = append(fx.flashs, msg) }
	d.hosts.inv = remote.Inventory{Hosts: []remote.Host{
		{Name: "gpu3", Address: "10.0.0.3", Group: "rack7", Type: remote.TypeLinux, Risk: remote.RiskNormal},
		{Name: "gpu4", Address: "10.0.0.4", Group: "rack7", Type: remote.TypeLinux, Risk: remote.RiskNormal},
		{Name: "stor1", Address: "10.0.0.9", Group: "storage", Type: remote.TypeLinux, Risk: remote.RiskCritical},
		{Name: "s1", Address: "10.0.0.9", Group: "storage", Type: remote.TypeLinux, Risk: remote.RiskNormal},
	}}
	fx.proc = &fakeProc{
		stats: map[int]procStat{
			fxServer: {ppid: 1, start: "1"},
			fxClaude: {ppid: fxServer, start: "777"},
			fxHook:   {ppid: fxClaude, start: "800"},
			fxPopup:  {ppid: fxServer, ttyNr: fxTTYNr, start: "900"},
			fxClient: {ppid: 1, start: "950"},
		},
		adhoc:   map[int]bool{fxPopup: true},
		base:    map[int]string{fxServer: "tmux"},
		cmd:     map[int][]string{},
		env:     map[int][]string{fxPopup: {"HOME=/h", "TMUX=/tmp/tmux-1/" + sock + ",1,0"}, fxClient: {"HOME=/h"}},
		fds:     map[int][3]string{fxPopup: {fxTTY, fxTTY, fxTTY}},
		devs:    map[string]uint64{fxTTY: fxTTYNr},
		panes:   map[string]bool{"/dev/pts/1": true, "/dev/pts/2": true},
		clients: []int{fxClient},
		masters: map[int]map[int]bool{fxServer: {1: true, 2: true, 5: true}},
	}
	fx.clock = &winFakeClock{wall: time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)}
	d.wins = newWindowState()
	d.wins.proc = fx.proc
	d.wins.clock = fx.clock.clock()
	d.wins.cfgAt = fx.clock.wall // no config re-read before 5 s pass
	fx.s = &session{rec: &store.Session{ID: "aaaaaaaa-1111", Name: "storage-fix", Cwd: "/w", ClaudePID: fxClaude, LaunchCount: 1,
		PaneID: "%3"}, claudeStart: "777", lastMode: "default", lastModeSeen: true}
	d.sessions = []*session{fx.s}
	d.publishWinIndex()
	fx.d = d
	return fx
}

func (fx *winFixture) ctx(pid int) context.Context {
	return rpc.WithPeer(context.Background(), rpc.Peer{PID: pid, UID: os.Getuid()})
}

// open opens a window on hosts for dur through prepare and open.
func (fx *winFixture) open(hosts []string, dur time.Duration) (rpc.WindowView, error) {
	fx.t.Helper()
	pre, err := fx.prepare()
	if err != nil {
		return rpc.WindowView{}, err
	}
	if pre.Refusal != "" {
		return rpc.WindowView{}, errors.New(pre.Refusal)
	}
	return fx.openNonce(pre.Nonce, hosts, dur)
}

func (fx *winFixture) prepare() (rpc.GuardWindowPrepare, error) {
	ctx := fx.ctx(fxPopup)
	pi, refusal := fx.d.checkOpenPeer(ctx)
	fx.d.mu.Lock()
	defer fx.d.mu.Unlock()
	res, err := fx.d.windowPrepare(ctx, rpc.GuardWindowPrepareParams{SID: fx.s.rec.ID}, pi, refusal)
	if err != nil {
		return rpc.GuardWindowPrepare{}, err
	}
	return res.(rpc.GuardWindowPrepare), nil
}

func (fx *winFixture) openNonce(nonce string, hosts []string, dur time.Duration) (rpc.WindowView, error) {
	ctx := fx.ctx(fxPopup)
	pi, refusal := fx.d.checkOpenPeer(ctx)
	fx.d.mu.Lock()
	defer fx.d.mu.Unlock()
	res, err := fx.d.windowOpen(ctx, rpc.GuardWindowOpenParams{Nonce: nonce, SID: fx.s.rec.ID, Hosts: hosts,
		DurationSec: int64(dur / time.Second)}, pi, refusal)
	if err != nil {
		return rpc.WindowView{}, err
	}
	return res.(rpc.WindowView), nil
}

func (fx *winFixture) mustOpen(hosts []string, dur time.Duration) rpc.WindowView {
	fx.t.Helper()
	v, err := fx.open(hosts, dur)
	if err != nil {
		fx.t.Fatalf("open: %v", err)
	}
	return v
}

func refsOn(host, pattern string) []guardwin.Ref {
	return []guardwin.Ref{{Kind: guardwin.KindDanger, Pattern: pattern, Host: host, Label: host, Known: true}}
}

func (fx *winFixture) checkParams(refs []guardwin.Ref) rpc.GuardWindowCheckParams {
	return rpc.GuardWindowCheckParams{SID: fx.s.rec.ID, ClaudePID: fxClaude, PermissionMode: "default", ModeKnown: true,
		Refs: refs, Summary: "summary"}
}

func (fx *winFixture) check(p rpc.GuardWindowCheckParams) rpc.GuardWindowCheckResult {
	return fx.d.windowCheck(fx.ctx(fxHook), p)
}

func (fx *winFixture) events(kind string) []string {
	fx.d.evMu.Lock()
	defer fx.d.evMu.Unlock()
	var out []string
	for _, e := range fx.d.evBuf {
		if e.Kind == kind {
			out = append(out, e.Detail)
		}
	}
	return out
}

func (fx *winFixture) locked(f func()) {
	fx.d.mu.Lock()
	defer fx.d.mu.Unlock()
	f()
	fx.d.publishWinIndex()
}

func TestCheckCovered(t *testing.T) {
	fx := newWinFixture(t)
	fx.mustOpen([]string{"gpu3"}, 30*time.Minute)
	res := fx.check(fx.checkParams(refsOn("gpu3", "reboot")))
	if !res.Covered || !res.Logged || len(res.Hosts) != 1 || res.Hosts[0] != "gpu3" {
		t.Fatalf("check = %+v", res)
	}
	if ev := fx.events(eventKindGuardSkip); len(ev) != 1 || ev[0] != "skipped (maintenance window): summary" {
		t.Errorf("skip events %q", ev)
	}
	if st := fx.d.wins.stat(fx.d.wins.windows[fx.s.rec.ID].id); st.skipped != 1 || st.skippedBy["gpu3 reboot"] != 1 {
		t.Errorf("stats %+v", st)
	}
	// Not covered: another host, a never pattern; both still logged.
	for _, refs := range [][]guardwin.Ref{refsOn("gpu4", "reboot"), refsOn("gpu3", "rm -rf"), refsOn("stor1", "reboot")} {
		if res := fx.check(fx.checkParams(refs)); res.Covered || !res.Logged {
			t.Errorf("%+v: %+v", refs, res)
		}
	}
}

func TestCheckStrictIdentity(t *testing.T) {
	cases := []struct {
		name string
		mut  func(fx *winFixture, p *rpc.GuardWindowCheckParams)
	}{
		{"another claude pid", func(fx *winFixture, p *rpc.GuardWindowCheckParams) {
			fx.proc.stats[501] = procStat{ppid: fxServer, start: "5"}
			fx.proc.stats[fxHook] = procStat{ppid: 501}
			p.ClaudePID = 501
		}},
		{"same pid, other start", func(fx *winFixture, p *rpc.GuardWindowCheckParams) {
			fx.proc.stats[fxClaude] = procStat{ppid: fxServer, start: "778"}
		}},
		{"launch changed", func(fx *winFixture, p *rpc.GuardWindowCheckParams) {
			fx.locked(func() { fx.s.rec.LaunchCount++ })
		}},
		{"hook parent is not claude", func(fx *winFixture, p *rpc.GuardWindowCheckParams) {
			fx.proc.stats[fxHook] = procStat{ppid: 4242}
		}},
		{"bg session", func(fx *winFixture, p *rpc.GuardWindowCheckParams) {
			fx.locked(func() { fx.s.rec.Kind = store.KindBG })
		}},
		{"pane gone", func(fx *winFixture, p *rpc.GuardWindowCheckParams) {
			fx.locked(func() { fx.s.dead = true })
		}},
	}
	for _, c := range cases {
		fx := newWinFixture(t)
		fx.mustOpen([]string{"gpu3"}, 30*time.Minute)
		p := fx.checkParams(refsOn("gpu3", "reboot"))
		c.mut(fx, &p)
		if res := fx.check(p); res.Covered {
			t.Errorf("%s: covered", c.name)
		}
	}
	// No peer at all: nothing, not even logged.
	fx := newWinFixture(t)
	fx.mustOpen([]string{"gpu3"}, 30*time.Minute)
	if res := fx.d.windowCheck(context.Background(), fx.checkParams(refsOn("gpu3", "reboot"))); res.Covered || res.Logged {
		t.Errorf("no peer: %+v", res)
	}
}

func TestCheckSubagents(t *testing.T) {
	fx := newWinFixture(t)
	fx.mustOpen([]string{"gpu3"}, 30*time.Minute)
	p := fx.checkParams(refsOn("gpu3", "reboot"))
	p.AgentID = "a1"
	if fx.check(p).Covered {
		t.Error("subagent covered")
	}
	ctx := context.Background()
	fx.locked(func() {
		fx.d.windowHookEvent(ctx, fx.s, hook.Event{Event: hook.SubagentStart, AgentID: "a1"})
	})
	p.AgentID = ""
	if fx.check(p).Covered {
		t.Error("main-agent call covered while a subagent runs")
	}
	// Even once a subagent's call carried agent_id: a later one without
	// it would look like the main agent's.
	fx.locked(func() {
		fx.d.windowHookEvent(ctx, fx.s, hook.Event{Event: hook.PreToolUse, AgentID: "a1", ToolName: "Bash"})
	})
	if fx.check(p).Covered {
		t.Error("main-agent call covered while a subagent runs (agent_id seen before)")
	}
	fx.locked(func() {
		fx.d.windowHookEvent(ctx, fx.s, hook.Event{Event: hook.SubagentStop, AgentID: "a1"})
	})
	if !fx.check(p).Covered {
		t.Error("main-agent call not covered after the subagent stopped")
	}
	// A Stop without background_tasks says nothing about the subagents
	// still running; one that carries it (here none) resets the count.
	fx.locked(func() {
		fx.d.windowHookEvent(ctx, fx.s, hook.Event{Event: hook.SubagentStart, AgentID: "a2"})
		fx.d.windowHookEvent(ctx, fx.s, hook.Event{Event: hook.Stop})
	})
	if fx.check(p).Covered {
		t.Error("main-agent call covered after a Stop without background_tasks")
	}
	fx.locked(func() {
		fx.d.windowHookEvent(ctx, fx.s, hook.Event{Event: hook.Stop, HasBackgroundTasks: true})
	})
	if !fx.check(p).Covered {
		t.Error("main-agent call not covered after a Stop with no background task")
	}
}

func TestCheckModes(t *testing.T) {
	// The default no-prompt cap is the same 24h: a mode switch to
	// bypassPermissions does not end a 1h window early.
	fx := newWinFixture(t)
	fx.mustOpen([]string{"gpu3"}, time.Hour)
	fx.clock.advance(31*time.Minute, 31*time.Minute)
	p := fx.checkParams(refsOn("gpu3", "reboot"))
	for _, mode := range []string{"bypassPermissions", "default"} {
		p.PermissionMode = mode
		if !fx.check(p).Covered {
			t.Errorf("default caps: %s at minute 31 not covered", mode)
		}
	}
	p.ModeKnown, p.PermissionMode = false, ""
	if !fx.check(p).Covered {
		t.Error("default caps: missing mode at minute 31 not covered")
	}

	// An explicit, lower no_prompt_max still applies per call: the
	// stricter of the payload's and the session's mode.
	fx = newWinFixture(t)
	fx.locked(func() { fx.d.cfg.Guard.Window.NoPromptMax = "30m" })
	fx.mustOpen([]string{"gpu3"}, time.Hour)
	fx.clock.advance(31*time.Minute, 31*time.Minute)
	p = fx.checkParams(refsOn("gpu3", "reboot"))
	p.PermissionMode = "bypassPermissions"
	if fx.check(p).Covered {
		t.Error("bypassPermissions at minute 31 covered")
	}
	p.PermissionMode = "default"
	if !fx.check(p).Covered {
		t.Error("default at minute 31 not covered")
	}
	// No mode in the payload counts as cannot prompt: a stale last-seen
	// default must not lift the 30-minute cap (Claude may be in
	// bypassPermissions now).
	p.ModeKnown, p.PermissionMode = false, ""
	if fx.check(p).Covered {
		t.Error("missing mode, session default, at minute 31 covered")
	}
	// The stricter of the two: a payload default with a last seen
	// bypassPermissions is capped too.
	fx.locked(func() { fx.s.lastMode, fx.s.lastModeSeen = "bypassPermissions", true })
	p.ModeKnown, p.PermissionMode = true, "default"
	if fx.check(p).Covered {
		t.Error("payload default, session bypassPermissions, at minute 31 covered")
	}
	p.ModeKnown, p.PermissionMode = false, ""
	fx.locked(func() { fx.s.lastMode, fx.s.lastModeSeen = "", false })
	if fx.check(p).Covered {
		t.Error("missing mode, session mode unknown, at minute 31 covered")
	}
	fx.locked(func() { fx.s.lastMode, fx.s.lastModeSeen = "bypassPermissions", true })
	if fx.check(p).Covered {
		t.Error("missing mode, session bypassPermissions, at minute 31 covered")
	}
}

// TestCheckBundled: a ref of a tool call that runs other remote commands
// is covered only while Claude can prompt.
func TestCheckBundled(t *testing.T) {
	fx := newWinFixture(t)
	fx.mustOpen([]string{"gpu3"}, 30*time.Minute)
	refs := refsOn("gpu3", "reboot")
	refs[0].Bundled = true
	p := fx.checkParams(refs)
	p.PermissionMode = "default"
	if !fx.check(p).Covered {
		t.Error("bundled, default: not covered")
	}
	p.PermissionMode = "bypassPermissions"
	if fx.check(p).Covered {
		t.Error("bundled, bypassPermissions: covered")
	}
	refs[0].Bundled, refs[0].Mapped = false, true
	p = fx.checkParams(refs)
	if fx.check(p).Covered {
		t.Error("mapped target covered")
	}
}

// TestCheckSkipEvents: every skip is recorded (no per-minute limit) up to
// windowSkipEventsMax; the close event counts the rest.
func TestCheckSkipEvents(t *testing.T) {
	fx := newWinFixture(t)
	fx.mustOpen([]string{"gpu3"}, 30*time.Minute)
	p := fx.checkParams(refsOn("gpu3", "reboot"))
	for i := 0; i < 3; i++ {
		if !fx.check(p).Covered {
			t.Fatal("not covered")
		}
	}
	if ev := fx.events(eventKindGuardSkip); len(ev) != 3 {
		t.Errorf("skip events %d, want 3: %q", len(ev), ev)
	}
	fx.d.wins.statMu.Lock()
	for _, st := range fx.d.wins.stats {
		st.skipEvents = windowSkipEventsMax
	}
	fx.d.wins.statMu.Unlock()
	fx.check(p)
	if ev := fx.events(eventKindGuardSkip); len(ev) != 3 {
		t.Errorf("past the cap: skip events %d, want 3", len(ev))
	}
	fx.locked(func() { fx.d.closeWindow(context.Background(), fx.s, whyUser) })
	ends := fx.events(eventKindGuardWindow)
	if last := ends[len(ends)-1]; last != "closed by user: 4 skipped (1 not recorded as events)" {
		t.Errorf("close event %q", last)
	}
}

func TestCheckLockFree(t *testing.T) {
	fx := newWinFixture(t)
	fx.mustOpen([]string{"gpu3"}, 30*time.Minute)
	fx.d.mu.Lock()
	defer fx.d.mu.Unlock()
	done := make(chan rpc.GuardWindowCheckResult, 1)
	go func() { done <- fx.check(fx.checkParams(refsOn("gpu3", "reboot"))) }()
	select {
	case res := <-done:
		if !res.Covered {
			t.Errorf("%+v", res)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("check blocked on d.mu")
	}
}

func TestCheckANDCoverage(t *testing.T) {
	fx := newWinFixture(t)
	fx.mustOpen([]string{"gpu3", "gpu4"}, 30*time.Minute)
	// The ref says not critical, but the daemon's inventory says stor1 is.
	fx.d.wins.windows[fx.s.rec.ID].hosts = append(fx.d.wins.windows[fx.s.rec.ID].hosts, "stor1")
	fx.locked(func() {})
	if fx.check(fx.checkParams(refsOn("stor1", "reboot"))).Covered {
		t.Error("critical host covered")
	}
	if fx.check(fx.checkParams(refsOn("s1", "reboot"))).Covered {
		t.Error("alias sharing a critical address covered")
	}
	refs := []guardwin.Ref{{Kind: guardwin.KindDanger, Pattern: "reboot", Host: "gpu3", Known: true, Indirect: true}}
	if fx.check(fx.checkParams(refs)).Covered {
		t.Error("indirect ref covered")
	}
}

func TestOpenPeerChecks(t *testing.T) {
	cases := []struct {
		reason string
		mut    func(fx *winFixture) context.Context
	}{
		{refusePeer, func(fx *winFixture) context.Context { return context.Background() }},
		{refuseNotAdhoc, func(fx *winFixture) context.Context { delete(fx.proc.adhoc, fxPopup); return nil }},
		{refuseNotPopup, func(fx *winFixture) context.Context {
			fx.proc.stats[fxPopup] = procStat{ppid: 4000, ttyNr: fxTTYNr, start: "900"}
			fx.proc.stats[4000] = procStat{ppid: 4001}
			fx.proc.stats[4001] = procStat{ppid: fxServer}
			fx.proc.base[4000], fx.proc.cmd[4000] = "sh", []string{"sh", "-c", "adhoc form window x"}
			return nil
		}},
		{"runs under claude pid 500 (session aaaaaaaa)", func(fx *winFixture) context.Context {
			fx.proc.stats[fxPopup] = procStat{ppid: fxClaude, ttyNr: fxTTYNr, start: "900"}
			fx.proc.stats[fxClaude] = procStat{ppid: fxServer, start: "777"}
			fx.d.serverPID = fxClaude // make the parent check pass: only ancestry fails
			fx.d.publishWinIndex()
			return nil
		}},
		{refuseEnv, func(fx *winFixture) context.Context {
			fx.proc.env[fxPopup] = append(fx.proc.env[fxPopup], "ADHOC_SID=x")
			return nil
		}},
		{refuseEnv, func(fx *winFixture) context.Context {
			fx.proc.env[fxPopup] = append(fx.proc.env[fxPopup], "CLAUDECODE=1")
			return nil
		}},
		{refuseNoTTY, func(fx *winFixture) context.Context {
			fx.proc.stats[fxPopup] = procStat{ppid: fxServer, start: "900"}
			return nil
		}},
		{refuseStdio, func(fx *winFixture) context.Context {
			fx.proc.fds[fxPopup] = [3]string{fxTTY, "/dev/null", fxTTY}
			return nil
		}},
		{refusePaneTTY, func(fx *winFixture) context.Context { fx.proc.panes[fxTTY] = true; return nil }},
		// A pty a program claude runs made (a python pty driver reached
		// through a #() job): the server does not hold its master.
		{refuseNotServerTTY, func(fx *winFixture) context.Context { delete(fx.proc.masters[fxServer], 5); return nil }},
		// A client started by adhoc's tmux server itself (#(), run-shell,
		// a pane): never a human's terminal, even with allow_nested.
		{refuseClaudeClient + " (started by adhoc's own tmux server)", func(fx *winFixture) context.Context {
			fx.d.cfg.Guard.Window.AllowNested = true
			fx.locked(func() {})
			fx.proc.stats[fxClient] = procStat{ppid: 7200}
			fx.proc.stats[7200] = procStat{ppid: fxServer}
			return nil
		}},
		{refuseNested, func(fx *winFixture) context.Context {
			fx.proc.env[fxClient] = []string{"TMUX=/tmp/tmux-1/outer,9,0"}
			return nil
		}},
		{refuseNested, func(fx *winFixture) context.Context {
			fx.proc.stats[fxClient] = procStat{ppid: 7000}
			fx.proc.stats[7000] = procStat{ppid: 1}
			fx.proc.base[7000] = "tmux"
			return nil
		}},
		// A client a session's claude runs (TMUX= tmux -L adhoc attach
		// under a pty it owns): refused even with allow_nested.
		{refuseClaudeClient + " (under claude pid 500, session aaaaaaaa)", func(fx *winFixture) context.Context {
			fx.d.cfg.Guard.Window.AllowNested = true
			fx.locked(func() {})
			fx.proc.stats[fxClient] = procStat{ppid: 7100}
			fx.proc.stats[7100] = procStat{ppid: 7101}
			fx.proc.stats[7101] = procStat{ppid: fxClaude}
			return nil
		}},
		{refuseClaudeClient + " (it has a session's environment)", func(fx *winFixture) context.Context {
			fx.proc.env[fxClient] = []string{"TERM=xterm", "ADHOC_SID=aaaaaaaa-x"}
			return nil
		}},
	}
	for _, c := range cases {
		fx := newWinFixture(t)
		ctx := c.mut(fx)
		if ctx == nil {
			ctx = fx.ctx(fxPopup)
		}
		_, refusal := fx.d.checkOpenPeer(ctx)
		if refusal != c.reason {
			t.Errorf("want %q, got %q", c.reason, refusal)
			continue
		}
		fx.d.mu.Lock()
		_, err := fx.d.windowPrepare(ctx, rpc.GuardWindowPrepareParams{SID: fx.s.rec.ID}, peerInfo{}, refusal)
		fx.d.mu.Unlock()
		if err == nil || err.Error() != c.reason {
			t.Errorf("%s: prepare err %v", c.reason, err)
		}
		if ev := fx.events(eventKindGuardRefused); len(ev) != 1 || ev[0] != "refused: "+c.reason {
			t.Errorf("%s: events %q", c.reason, ev)
		}
		if len(fx.flashs) != 1 || !strings.Contains(fx.flashs[0], "storage-fix: maintenance window refused") {
			t.Errorf("%s: flash %q", c.reason, fx.flashs)
		}
		select {
		case n := <-fx.d.notes:
			if n.kind != noteWindowRefused {
				t.Errorf("note %+v", n)
			}
		default:
			t.Errorf("%s: no note", c.reason)
		}
	}
	// A shell hop is accepted; allow_nested lets a nested client pass.
	fx := newWinFixture(t)
	fx.proc.stats[fxPopup] = procStat{ppid: 4000, ttyNr: fxTTYNr, start: "900"}
	fx.proc.stats[4000] = procStat{ppid: fxServer}
	fx.proc.base[4000], fx.proc.cmd[4000] = "bash", []string{"/bin/bash", "-c", "adhoc form window x"}
	fx.proc.env[fxClient] = []string{"STY=1.x"}
	fx.d.cfg.Guard.Window.AllowNested = true
	fx.d.publishWinIndex()
	if _, refusal := fx.d.checkOpenPeer(fx.ctx(fxPopup)); refusal != "" {
		t.Errorf("shell hop refused: %s", refusal)
	}
}

func TestNonce(t *testing.T) {
	fx := newWinFixture(t)
	if _, err := fx.openNonce("", []string{"gpu3"}, 30*time.Minute); err == nil || err.Error() != refuseNonce {
		t.Errorf("missing: %v", err)
	}
	pre, _ := fx.prepare()
	fx.mustOpenNonce(pre.Nonce)
	if _, err := fx.openNonce(pre.Nonce, []string{"gpu3"}, 30*time.Minute); err == nil || err.Error() != refuseNonce {
		t.Errorf("reused: %v", err)
	}
	pre, _ = fx.prepare()
	fx.clock.advance(3*time.Minute, 3*time.Minute)
	if _, err := fx.openNonce(pre.Nonce, []string{"gpu3"}, 30*time.Minute); err == nil || err.Error() != refuseNonce {
		t.Errorf("expired: %v", err)
	}
	pre, _ = fx.prepare()
	fx.proc.stats[fxPopup] = procStat{ppid: fxServer, ttyNr: fxTTYNr, start: "901"} // pid reused
	if _, err := fx.openNonce(pre.Nonce, []string{"gpu3"}, 30*time.Minute); err == nil || err.Error() != refuseNonce {
		t.Errorf("another process: %v", err)
	}
	fx.proc.stats[fxPopup] = procStat{ppid: fxServer, ttyNr: fxTTYNr, start: "900"}
	pre, _ = fx.prepare()
	fx.locked(func() { fx.s.rec.LaunchCount++ })
	if _, err := fx.openNonce(pre.Nonce, []string{"gpu3"}, 30*time.Minute); err == nil || err.Error() != refuseChanged {
		t.Errorf("after a relaunch: %v", err)
	}
}

func (fx *winFixture) mustOpenNonce(nonce string) {
	fx.t.Helper()
	if _, err := fx.openNonce(nonce, []string{"gpu3"}, 30*time.Minute); err != nil {
		fx.t.Fatal(err)
	}
}

func TestOpenValidation(t *testing.T) {
	for _, c := range []struct {
		hosts []string
		dur   time.Duration
		mut   func(fx *winFixture)
		want  string
	}{
		{[]string{"stor1"}, 30 * time.Minute, nil, "critical host stor1"},
		{[]string{"s1"}, 30 * time.Minute, nil, "critical host s1"},
		{[]string{"nope"}, 30 * time.Minute, nil, "unknown host nope"},
		// 1m..24h in whole minutes, in every mode unless no_prompt_max
		// is set lower.
		{[]string{"gpu3"}, 24*time.Hour + time.Minute, nil, refuseNoDuration + " (at most 24h)"},
		{[]string{"gpu3"}, 25 * time.Hour, func(fx *winFixture) { fx.s.lastMode = "bypassPermissions" }, refuseNoDuration + " (at most 24h)"},
		{[]string{"gpu3"}, 30 * time.Second, nil, refuseNoDuration + " (a window lasts at least 1m)"},
		{[]string{"gpu3"}, 90 * time.Second, nil, refuseNoDuration + " (use whole minutes)"},
		{[]string{"gpu3"}, 0, nil, refuseNoDuration},
		{[]string{"gpu3"}, 2 * time.Hour, func(fx *winFixture) {
			fx.s.lastMode = "bypassPermissions"
			fx.d.cfg.Guard.Window.NoPromptMax = "1h"
		}, refuseNoDuration + " (at most 1h while Claude cannot prompt)"},
		{[]string{"gpu3"}, 3 * time.Hour, func(fx *winFixture) { fx.d.cfg.Guard.Window.Max = "2h" }, refuseNoDuration + " (at most 2h)"},
		{[]string{"gpu3"}, 30 * time.Minute, func(fx *winFixture) { fx.s.rec.Kind = store.KindBG }, refuseBG},
		{[]string{"gpu3"}, 30 * time.Minute, func(fx *winFixture) { fx.s.dead = true }, refuseNoClaude},
		{[]string{"gpu3"}, 30 * time.Minute, func(fx *winFixture) {
			// open re-reads enable from config.toml (no reload needed).
			if err := os.WriteFile(fx.d.p.ConfigFile, []byte("[guard.window]\nenable = false\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, refuseDisabled},
		{nil, 30 * time.Minute, nil, "tick at least one host"},
	} {
		fx := newWinFixture(t)
		pre, err := fx.prepare()
		if err != nil {
			t.Fatal(err)
		}
		if c.mut != nil {
			c.mut(fx)
		}
		_, err = fx.openNonce(pre.Nonce, c.hosts, c.dur)
		if err == nil || !strings.HasPrefix(err.Error(), c.want) {
			t.Errorf("%v %v: err %v, want %q", c.hosts, c.dur, err, c.want)
		}
		if len(fx.d.wins.windows) != 0 {
			t.Errorf("%v: a window opened", c.hosts)
		}
	}
	// Custom durations (whole minutes up to the cap) open.
	for _, dur := range []time.Duration{45 * time.Minute, 90 * time.Minute, 3 * time.Hour, 24 * time.Hour, time.Minute} {
		fx := newWinFixture(t)
		v := fx.mustOpen([]string{"gpu3"}, dur)
		if got := v.Until.Sub(v.OpenedAt); got != dur {
			t.Errorf("custom %v: window lasts %v", dur, got)
		}
	}
	// Prepare's refusals and offers: a Claude that cannot prompt gets the
	// same presets up to 24h.
	fx := newWinFixture(t)
	fx.s.lastMode = "bypassPermissions"
	pre, _ := fx.prepare()
	if !pre.NoPrompt || len(pre.Durations) != 6 || pre.DefaultSec != 1800 || pre.MaxSec != 86400 || pre.Nonce == "" ||
		!pre.CoverAll || len(pre.Coverable) != 0 {
		t.Errorf("no-prompt prepare %+v", pre)
	}
	for _, h := range pre.Hosts {
		if (h.Name == "stor1" || h.Name == "s1") == h.Eligible {
			t.Errorf("host %+v", h)
		}
		if h.Name == "s1" && h.Why != "same address as stor1" {
			t.Errorf("s1 why %q", h.Why)
		}
	}
	fx.s.dead = true
	if pre, _ := fx.prepare(); pre.Refusal != refuseNoClaude || pre.Nonce != "" {
		t.Errorf("dead prepare %+v", pre)
	}
}

func TestWindowLifecycle(t *testing.T) {
	ctx := context.Background()
	type step struct {
		name string
		do   func(fx *winFixture)
		want string // event detail of the end ("" = still open)
	}
	for _, c := range []step{
		{"mono expiry, wall still", func(fx *winFixture) { fx.clock.advance(31*time.Minute, 0) }, "expired: 0 skipped"},
		{"wall expiry, mono still", func(fx *winFixture) { fx.clock.advance(0, 8*time.Hour) }, "expired: 0 skipped"},
		{"idle", func(fx *winFixture) {
			fx.d.wins.windows[fx.s.rec.ID].dur = 2 * time.Hour
			fx.d.cfg.Guard.Window.IdleClose = "10m"
			fx.clock.advance(11*time.Minute, 11*time.Minute)
		}, "ended (idle 10m): 0 skipped"},
		{"compact keeps", func(fx *winFixture) {
			fx.d.windowHookEvent(ctx, fx.s, hook.Event{Event: hook.SessionStart, Source: hook.SourceCompact, ClaudePID: fxClaude})
		}, ""},
		{"clear", func(fx *winFixture) {
			fx.d.windowHookEvent(ctx, fx.s, hook.Event{Event: hook.SessionStart, Source: hook.SourceClear, ClaudePID: fxClaude})
		}, "ended (new conversation): 0 skipped"},
		{"resume in place", func(fx *winFixture) {
			fx.d.windowHookEvent(ctx, fx.s, hook.Event{Event: hook.SessionStart, Source: hook.SourceResume, ClaudePID: fxClaude})
		}, "ended (resumed another conversation): 0 skipped"},
		{"new claude", func(fx *winFixture) {
			fx.d.windowHookEvent(ctx, fx.s, hook.Event{Event: hook.SessionStart, Source: hook.SourceStartup, ClaudePID: 501})
		}, "ended (claude restarted): 0 skipped"},
		{"pane died", func(fx *winFixture) { fx.s.dead = true }, "ended (claude exited): 0 skipped"},
		{"relaunch", func(fx *winFixture) { fx.s.rec.LaunchCount++ }, "ended (relaunched): 0 skipped"},
		{"disabled", func(fx *winFixture) { f := false; fx.d.cfg.Guard.Window.Enable = &f }, "ended (disabled in config): 0 skipped"},
		{"user close", func(fx *winFixture) {
			if _, err := fx.d.windowClose(ctx, rpc.GuardWindowCloseParams{SID: fx.s.rec.ID}); err != nil {
				fx.t.Fatal(err)
			}
		}, "closed by user: 0 skipped"},
		{"quit", func(fx *winFixture) { fx.d.closeAllWindows(ctx, whyQuit, true) }, "ended (adhoc quit): 0 skipped"},
	} {
		fx := newWinFixture(t)
		fx.mustOpen([]string{"gpu3"}, 30*time.Minute)
		fx.locked(func() {
			c.do(fx)
			fx.d.windowTick(ctx)
		})
		ends := fx.events(eventKindGuardWindow)
		got := ""
		for _, e := range ends {
			if !strings.HasPrefix(e, "opened:") {
				got = e
			}
		}
		if got != c.want {
			t.Errorf("%s: end %q, want %q (events %q)", c.name, got, c.want, ends)
		}
		if open := len(fx.d.wins.windows) > 0; open != (c.want == "") {
			t.Errorf("%s: open = %v", c.name, open)
		}
	}
	// The T-2m toast, once; the end summary names what was skipped.
	fx := newWinFixture(t)
	fx.mustOpen([]string{"gpu3"}, 15*time.Minute)
	fx.check(fx.checkParams(refsOn("gpu3", "reboot")))
	fx.clock.advance(13*time.Minute+30*time.Second, 13*time.Minute+30*time.Second)
	fx.locked(func() { fx.d.windowTick(ctx); fx.d.windowTick(ctx) })
	n := 0
	for len(fx.d.notes) > 0 {
		if nt := <-fx.d.notes; nt.kind == noteWindowEnding {
			n++
			if nt.title != "⚒ storage-fix: maintenance window ends in 2m" {
				t.Errorf("toast %q", nt.title)
			}
		}
	}
	if n != 1 {
		t.Errorf("%d ending toasts", n)
	}
	fx.clock.advance(2*time.Minute, 2*time.Minute)
	fx.locked(func() { fx.d.windowTick(ctx) })
	last := fx.flashs[len(fx.flashs)-1]
	if last != "⚒ maintenance window on storage-fix ended (expired): 1 skipped (gpu3 reboot ×1)" {
		t.Errorf("end flash %q", last)
	}
}

func TestWindowOpenEvent(t *testing.T) {
	fx := newWinFixture(t)
	fx.s.lastMode = "bypassPermissions"
	v := fx.mustOpen([]string{"gpu4", "gpu3"}, 30*time.Minute)
	if ev := fx.events(eventKindGuardWindow); len(ev) != 1 ||
		ev[0] != "opened: gpu3,gpu4 for 30m [mode bypassPermissions] by popup pid 900 /dev/pts/5" {
		t.Errorf("open event %q", ev)
	}
	if !v.NoPrompt || !v.Until.Equal(fx.clock.wall.Add(30*time.Minute)) {
		t.Errorf("view %+v", v)
	}
	if len(fx.flashs) != 1 || fx.flashs[0] != "⚒ maintenance window on storage-fix: gpu3,gpu4 for 30m · Claude cannot prompt in bypassPermissions" {
		t.Errorf("flash %q", fx.flashs)
	}
}

func TestNoPersistence(t *testing.T) {
	fx := newWinFixture(t)
	count := func() (n int) {
		db, err := sql.Open("sqlite", fx.dbPath)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if err := db.QueryRow("select (select count(*) from kv) + (select count(*) from sessions)").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := count()
	fx.mustOpen([]string{"gpu3"}, 30*time.Minute)
	if after := count(); after != before {
		t.Errorf("store rows changed: %d -> %d", before, after)
	}
	d2 := &Daemon{}
	if d2.openWindows() != 0 || d2.windowViewOf(fx.s) != nil {
		t.Error("a new daemon has a window")
	}
}

func TestWindowDisplay(t *testing.T) {
	fx := newWinFixture(t)
	fx.mustOpen([]string{"gpu3"}, 30*time.Minute)
	fx.clock.advance(7*time.Minute, 7*time.Minute)
	fx.d.mu.Lock()
	defer fx.d.mu.Unlock()
	_, rest := fx.d.label(fx.s)
	if !strings.Contains(rest, " · ⚒ 23m") || strings.Contains(rest, "gpu3") {
		t.Errorf("border rest %q", rest)
	}
	if st := fx.d.statusText(map[string]int{}); st != "⚒ maint 1" {
		t.Errorf("status %q", st)
	}
	v := fx.d.windowViewOf(fx.s)
	if v == nil || !v.Until.Equal(fx.clock.wall.Add(-7*time.Minute+30*time.Minute)) {
		t.Errorf("view %+v", v)
	}
	b, _ := json.Marshal(fx.d.windowStatusLocked())
	if !strings.Contains(string(b), `"hosts":["gpu3"]`) {
		t.Errorf("status %s", b)
	}
}

// TestWindowEnableFollowsFile: the daemon follows [guard.window] enable in
// config.toml without a launcher's reload, in both directions, also with
// no window open.
func TestWindowEnableFollowsFile(t *testing.T) {
	fx := newWinFixture(t)
	f := false
	fx.locked(func() { fx.d.cfg.Guard.Window.Enable = &f }) // drifted from the file
	pre, err := fx.prepare()
	if err != nil || pre.Refusal != "" {
		t.Fatalf("file says enabled: %q %v", pre.Refusal, err)
	}
	if err := os.WriteFile(fx.d.p.ConfigFile, []byte("[guard.window]\nenable = false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fx.clock.advance(6*time.Second, 6*time.Second)
	fx.locked(func() { fx.d.windowTick(context.Background()) })
	if e := fx.d.cfg.Guard.Window.Enabled(); e {
		t.Error("tick with no window open did not follow enable = false")
	}
	if pre, _ := fx.prepare(); pre.Refusal != refuseDisabled {
		t.Errorf("refusal %q", pre.Refusal)
	}
	// A file that does not parse changes nothing.
	if err := os.WriteFile(fx.d.p.ConfigFile, []byte("[guard.window\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if pre, _ := fx.prepare(); pre.Refusal != refuseDisabled {
		t.Errorf("broken file: refusal %q", pre.Refusal)
	}
}

// TestWindowAllowNestedFollowsFile: allow_nested set in config.toml after
// the daemon started reaches the peer checks without a daemon restart
// (field v0.11: the refusal named the setting, but only restart-daemon
// made it work).
func TestWindowAllowNestedFollowsFile(t *testing.T) {
	fx := newWinFixture(t)
	fx.proc.env[fxClient] = []string{"TMUX=/tmp/tmux-1/outer,9,0"}
	if _, err := fx.prepare(); err == nil || err.Error() != refuseNested {
		t.Fatalf("nested client, allow_nested off: %v", err)
	}
	if err := os.WriteFile(fx.d.p.ConfigFile, []byte("[guard.window]\nallow_nested = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fx.clock.advance(6*time.Second, 6*time.Second)
	fx.locked(func() { fx.d.windowTick(context.Background()) })
	if pre, err := fx.prepare(); err != nil || pre.Refusal != "" {
		t.Fatalf("allow_nested = true in the file: refusal %q %v", pre.Refusal, err)
	}
	// And back off.
	if err := os.WriteFile(fx.d.p.ConfigFile, []byte("[guard.window]\nallow_nested = false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fx.clock.advance(6*time.Second, 6*time.Second)
	fx.locked(func() { fx.d.windowTick(context.Background()) })
	if _, err := fx.prepare(); err == nil || err.Error() != refuseNested {
		t.Errorf("allow_nested back to false: %v", err)
	}
}
