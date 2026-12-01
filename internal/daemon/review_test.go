package daemon

import (
	"context"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/claude"
	"github.com/ChahwanSong/adhoc/internal/hook"
	"github.com/ChahwanSong/adhoc/internal/notify"
	"github.com/ChahwanSong/adhoc/internal/paths"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/screen"
	"github.com/ChahwanSong/adhoc/internal/status"
	"github.com/ChahwanSong/adhoc/internal/store"
)

// noteRecorder collects the tmux messages of a test notifier.
type noteRecorder struct {
	mu   sync.Mutex
	msgs []string
}

func (r *noteRecorder) install(d *Daemon) {
	d.notifier = &notify.Notifier{TmuxMessage: func(m string) error {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.msgs = append(r.msgs, m)
		return nil
	}}
}

func (r *noteRecorder) all() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.msgs)
}

func (r *noteRecorder) count(sub string) int {
	n := 0
	for _, m := range r.all() {
		if strings.Contains(m, sub) {
			n++
		}
	}
	return n
}

// TestNestedClaudeHooksDropped: a claude started inside a session (e.g.
// `claude -p` run by the Bash tool) inherits ADHOC_SID and TMUX_PANE; its
// hooks must neither re-key the session nor change its status.
func TestNestedClaudeHooksDropped(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	a := e.newSession("a")
	e.waitReady(a)
	pane := e.paneOf(a)
	claudeID := func() *store.Session {
		t.Helper()
		rec, err := e.d.st.GetSession(context.Background(), a)
		if err != nil {
			t.Fatal(err)
		}
		return rec
	}

	now := time.Now().UnixNano()
	// The test process stands in for a nested claude: alive, not the pane
	// process and not a child of the tmux server. 4242424 is not running.
	for i, pid := range []int{os.Getpid(), 4242424} {
		base := now + int64(i)*10
		e.ingest(hook.Event{Event: hook.SessionStart, TS: base, SID: a, Pane: pane.ID, ClaudePID: pid,
			SessionID: "11111111-nested", Source: hook.SourceStartup, TranscriptPath: "/tmp/nested.jsonl"})
		e.ingest(hook.Event{Event: hook.Stop, TS: base + 1, SID: a, ClaudePID: pid, SessionID: "11111111-nested", LastMessage: "nested answer"})
		e.ingest(hook.Event{Event: hook.SessionEnd, TS: base + 2, Pane: pane.ID, ClaudePID: pid, SessionID: "11111111-nested", Reason: "other"})
	}
	time.Sleep(3 * tickInterval)
	if rec := claudeID(); rec.ClaudeSessionID != a || rec.TranscriptPath == "/tmp/nested.jsonl" {
		t.Errorf("nested claude re-keyed the session: %+v", rec)
	}
	v, _ := view(e.state(), a)
	if v.State != string(status.Idle) || v.LastMessage == "nested answer" {
		t.Errorf("nested claude changed the status: %+v", v)
	}
	if got := hookKinds(e.events(a, 0)); slices.Contains(got, hook.Stop) {
		t.Errorf("nested events recorded: %v", got)
	}

	// The session's own claude (the pane process) still re-keys on /clear
	// and its SessionStart records pid and transcript.
	e.ingest(hook.Event{Event: hook.SessionStart, TS: now + 100, SID: a, ClaudePID: pane.PID,
		SessionID: "22222222-cleared", Source: hook.SourceClear, TranscriptPath: "/tmp/cleared.jsonl"})
	waitFor(t, 3*time.Second, "re-key by the own claude", func() bool {
		rec := claudeID()
		return rec.ClaudeSessionID == "22222222-cleared" && rec.TranscriptPath == "/tmp/cleared.jsonl" && rec.ClaudePID == pane.PID
	})
}

// TestDuplicateHookIgnored: an event delivered live and replayed from the
// spool (the hook timed out after the daemon queued it) applies once; the
// replayed Stop must not mark a seen turn unread again.
func TestDuplicateHookIgnored(t *testing.T) {
	rec := &noteRecorder{}
	e := newEnv(t)
	e.beforeRun = func(d *Daemon) { d.doneGrace = 100 * time.Millisecond; rec.install(d) }
	e.startDaemon()
	a := e.newSession("a")
	e.waitReady(a)
	b := e.newSession("b") // shown
	e.waitReady(b)

	stop := hook.Event{Event: hook.Stop, TS: time.Now().UnixNano(), SID: a, LastMessage: "once"}
	e.ingest(stop)
	e.waitState("a done", 3*time.Second, func(s rpc.Snapshot) bool {
		v, _ := view(s, a)
		return v.State == string(status.Done) && v.Unread
	})
	waitFor(t, 3*time.Second, "done notification", func() bool { return rec.count("adhoc: a: once") == 1 })
	e.mustCall(rpc.MethodSessionShow, rpc.IDParams{ID: a}, nil)
	e.mustCall(rpc.MethodSessionShow, rpc.IDParams{ID: b}, nil)
	if err := hook.AppendSpool(e.p.SpoolFile, stop); err != nil {
		t.Fatal(err)
	}
	e.ingest(stop)
	time.Sleep(4 * tickInterval)
	if v, _ := view(e.state(), a); v.State != string(status.Idle) || v.Unread {
		t.Errorf("duplicate Stop re-applied: %+v", v)
	}
	if n := len(slices.DeleteFunc(hookKinds(e.events(a, 0)), func(k string) bool { return k != hook.Stop })); n != 1 {
		t.Errorf("Stop recorded %d times", n)
	}
}

// TestDoneDeferredOverAutomaticTurns (Review Focus 2): subagents that
// finished before Stop make claude take automatic <task-notification>
// turns right after it; only the final Stop notifies "done".
func TestDoneDeferredOverAutomaticTurns(t *testing.T) {
	rec := &noteRecorder{}
	e := newEnv(t)
	e.beforeRun = func(d *Daemon) { d.doneGrace = time.Second; rec.install(d) }
	e.startDaemon()
	a := e.newSession("a")
	e.waitReady(a)
	b := e.newSession("b") // shown
	e.waitReady(b)

	t0 := time.Now()
	ts := func(d time.Duration) int64 { return t0.Add(d).UnixNano() }
	e.ingest(hook.Event{Event: hook.UserPromptSubmit, TS: ts(0), SID: a, PromptHead: "fan out"})
	e.ingest(hook.Event{Event: hook.Stop, TS: ts(10 * time.Millisecond), SID: a, LastMessage: "launched"})
	e.waitState("a done (tentatively)", 3*time.Second, func(s rpc.Snapshot) bool {
		v, _ := view(s, a)
		return v.State == string(status.Done)
	})
	time.Sleep(300 * time.Millisecond)
	e.ingest(hook.Event{Event: hook.UserPromptSubmit, TS: ts(320 * time.Millisecond), SID: a, PromptHead: hook.TaskNotificationPrefix + "<task-id>x"})
	e.ingest(hook.Event{Event: hook.Stop, TS: ts(330 * time.Millisecond), SID: a, LastMessage: "summary"})
	waitFor(t, 4*time.Second, "final done notification", func() bool { return rec.count("adhoc: a: summary") == 1 })
	time.Sleep(1500 * time.Millisecond)
	if n := rec.count("adhoc: a: launched"); n != 0 {
		t.Errorf("premature done notified %d times: %q", n, rec.all())
	}
	if n := rec.count("adhoc: a:"); n != 1 {
		t.Errorf("%d notifications for a, want 1: %q", n, rec.all())
	}
}

// TestNeedsInputNoteNamesTool: the sessions json "waiting" often lands
// before the async PermissionRequest hook; the notification still names
// the tool.
func TestNeedsInputNoteNamesTool(t *testing.T) {
	if got := needsInputText(status.Info{State: status.NeedsInput, Detail: "permission prompt", Tool: "Bash"}); got != "permission: Bash" {
		t.Errorf("generic detail with tool = %q", got)
	}
	if got := needsInputText(status.Info{State: status.NeedsInput, Detail: "input needed", Tool: status.ToolAskUserQuestion}); got != "question" {
		t.Errorf("question = %q", got)
	}
	if got := needsInputText(status.Info{State: status.NeedsInput, Detail: "trust"}); got != "trust: claude asks whether to trust this folder" {
		t.Errorf("trust = %q", got)
	}
	// Built when the delay ends, from the newest status.
	if body, ok := pendingBody(notify.KindNeedsInput, status.Info{State: status.NeedsInput, Detail: "permission: Write"}); !ok || body != "permission: Write" {
		t.Errorf("pendingBody = %q %v", body, ok)
	}
	if _, ok := pendingBody(notify.KindNeedsInput, status.Info{State: status.Working}); ok {
		t.Error("answered prompt still notifies")
	}
	if _, ok := pendingBody(notify.KindDone, status.Info{State: status.Done}); ok {
		t.Error("seen done still notifies")
	}
}

// TestStaleSpoolReplayIsSilent: events spooled long ago (daemon down)
// update the state on replay but notify nobody.
func TestStaleSpoolReplayIsSilent(t *testing.T) {
	rec := &noteRecorder{}
	e := newEnv(t)
	e.beforeRun = func(d *Daemon) {
		d.doneGrace, d.needsInputGrace = 50*time.Millisecond, 50*time.Millisecond
		rec.install(d)
	}
	e.startDaemon()
	a := e.newSession("a")
	e.waitReady(a)
	b := e.newSession("b") // shown
	e.waitReady(b)
	e.stopDaemon()

	old := time.Now().Add(-10 * time.Minute)
	for i, ev := range []hook.Event{
		{Event: hook.PermissionRequest, SID: a, ToolName: "Bash"},
		{Event: hook.Stop, SID: a, LastMessage: "long ago"},
	} {
		ev.TS = old.Add(time.Duration(i) * time.Second).UnixNano()
		if err := hook.AppendSpool(e.p.SpoolFile, ev); err != nil {
			t.Fatal(err)
		}
	}
	e.startDaemon()
	if v, _ := view(e.state(), a); v.State != string(status.Done) || v.LastMessage != "long ago" {
		t.Fatalf("after replay: %+v", v)
	}
	time.Sleep(500 * time.Millisecond)
	if got := rec.all(); len(got) != 0 {
		t.Errorf("stale replay notified: %q", got)
	}
}

// TestRestartKeepsToolAndLastMessage: Tool and LastMessage live in memory
// but survive a daemon restart.
func TestRestartKeepsToolAndLastMessage(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	a := e.newSession("a")
	e.waitReady(a)
	b := e.newSession("b") // shown
	e.waitReady(b)
	now := time.Now().UnixNano()
	e.ingest(hook.Event{Event: hook.Stop, TS: now, SID: a, LastMessage: "previous answer"})
	e.ingest(hook.Event{Event: hook.UserPromptSubmit, TS: now + 1, SID: a, PromptHead: hook.TaskNotificationPrefix})
	e.ingest(hook.Event{Event: hook.PreToolUse, TS: now + 2, SID: a, ToolName: "Bash"})
	e.waitState("a working with Bash", 3*time.Second, func(s rpc.Snapshot) bool {
		v, _ := view(s, a)
		return v.State == string(status.Working) && v.Tool == "Bash" && v.LastMessage == "previous answer"
	})
	e.stopDaemon()
	e.startDaemon()
	if v, _ := view(e.state(), a); v.Tool != "Bash" || v.LastMessage != "previous answer" {
		t.Errorf("after restart: %+v", v)
	}
}

// TestInternalSubagentEventsNotRecorded: claude's internal agent ends
// nearly every turn; its SubagentStop is not worth an event log row.
func TestInternalSubagentEventsNotRecorded(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	a := e.newSession("a")
	e.waitReady(a)
	now := time.Now().UnixNano()
	e.ingest(hook.Event{Event: hook.SubagentStop, TS: now, SID: a, AgentID: "internal1"})
	e.ingest(hook.Event{Event: hook.SubagentStart, TS: now + 1, SID: a, AgentID: "x1", AgentType: "Explore"})
	waitFor(t, 3*time.Second, "SubagentStart recorded", func() bool {
		return slices.Contains(hookKinds(e.events(a, 0)), hook.SubagentStart)
	})
	if slices.Contains(hookKinds(e.events(a, 0)), hook.SubagentStop) {
		t.Errorf("internal SubagentStop recorded: %v", hookKinds(e.events(a, 0)))
	}
}

// TestTrustClaimOnlyBeforeClaude: once claude is past the trust dialog (a
// hook heard, a sessions json, a later state), a trust-looking screen is
// another dialog quoting the phrase and must never be answered with keys.
func TestTrustClaimOnlyBeforeClaude(t *testing.T) {
	mk := func(mut func(s *session)) *Daemon {
		s := &session{rec: &store.Session{ID: "s1", PaneID: "%1", LaunchCount: 2}, trust: true, trustLaunch: 1,
			info: status.Info{State: status.Starting}}
		mut(s)
		return &Daemon{sessions: []*session{s}, log: log.New(io.Discard, "", 0)}
	}
	tg := screenTarget{sid: "s1", pane: "%1", launch: 2}
	for name, mut := range map[string]func(s *session){
		"hook heard":    func(s *session) { s.info.HookAt = time.Now() },
		"sessions json": func(s *session) { s.proc = &claude.ProcStatus{PID: 1, Status: "waiting"} },
		"needs input":   func(s *session) { s.info = status.Info{State: status.NeedsInput, Detail: "permission: Edit"} },
		"claude pid":    func(s *session) { s.rec.ClaudePID = 1234 },
		"answered":      func(s *session) { s.trustLaunch = 2 },
		"not trusted":   func(s *session) { s.trust = false },
	} {
		if mk(mut).claimTrust(context.Background(), tg) {
			t.Errorf("%s: trust claimed", name)
		}
	}

	// The finding's capture: an Edit permission dialog whose diff quotes
	// the trust option. Neither a trust match nor a Yes selection.
	capture := strings.Join([]string{
		"────────────────────────────────────────",
		" Edit file",
		" cmd/fakeclaude/hooks_test.go",
		" 750   ",
		" 751 - \tscreenHas(\"❯ Yes, I trust this folder\")",
		" 751 + \tscreenHas(\"❯ Yes, trust\")",
		"",
		" Do you want to make this edit to hooks_test.go?",
		" ❯ 1. Yes",
		"   2. Yes, allow all edits during this session (shift+tab)",
		"   3. No",
		"",
		" Esc to cancel · Tab to amend",
	}, "\n")
	if m, ok := screen.Detect(capture); ok && m.Kind == screen.KindTrust {
		t.Errorf("permission preview detected as trust: %+v", m)
	}
	if yesSelected(capture) {
		t.Error("permission preview read as Yes selected")
	}
}

// TestEnqueueBusyAndShutdownSpool: a full ingest queue answers BusyAnswer
// (the hook spools) instead of blocking past the hook's deadline, and
// events still queued at shutdown are spooled, not lost.
func TestEnqueueBusyAndShutdownSpool(t *testing.T) {
	spool := filepath.Join(t.TempDir(), "spool.jsonl")
	d := &Daemon{
		p:          paths.Paths{SpoolFile: spool},
		ingest:     make(chan hook.Event, 1),
		ingestStop: make(chan struct{}),
		log:        log.New(io.Discard, "", 0),
	}
	ctx := context.Background()
	if err := d.enqueueHook(ctx, []byte(`{"event":"Stop","ts":1}`)); err != nil {
		t.Fatalf("first enqueue: %v", err)
	}
	start := time.Now()
	err := d.enqueueHook(ctx, []byte(`{"event":"Stop","ts":2}`))
	if err == nil || err.Error() != hook.BusyAnswer {
		t.Fatalf("enqueue on a full queue = %v, want %q", err, hook.BusyAnswer)
	}
	if el := time.Since(start); el > 250*time.Millisecond {
		t.Errorf("busy answer took %v (the hook gives up after 300 ms)", el)
	}

	d.closeIngest()
	evs, err := hook.ReadSpool(spool)
	if err != nil || len(evs) != 1 || evs[0].TS != 1 {
		t.Fatalf("spooled at shutdown: %+v, %v", evs, err)
	}
	if err := d.enqueueHook(ctx, []byte(`{"event":"Stop","ts":3}`)); !errors.Is(err, errIngestBusy) {
		t.Errorf("enqueue after shutdown = %v", err)
	}
}
