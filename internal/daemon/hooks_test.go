package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/hook"
	"github.com/ChahwanSong/adhoc/internal/notify"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/status"
	"github.com/ChahwanSong/adhoc/internal/store"
	"github.com/ChahwanSong/adhoc/internal/tmux"
)

// ingest sends one hook event over RPC like `adhoc hook` does.
func (e *testEnv) ingest(ev hook.Event) {
	e.t.Helper()
	e.mustCall(rpc.MethodHookIngest, ev, nil)
}

// events returns session id's recorded events (oldest first).
func (e *testEnv) events(id string, limit int) []rpc.EventView {
	e.t.Helper()
	var res rpc.EventsResult
	e.mustCall(rpc.MethodSessionEvents, rpc.EventsParams{ID: id, Limit: limit}, &res)
	return res.Events
}

// hookKinds lists the hook event names among evs, in order.
func hookKinds(evs []rpc.EventView) []string {
	var out []string
	for _, ev := range evs {
		switch ev.Kind {
		case eventKindStatus, eventKindTrust, eventKindRekey:
		default:
			out = append(out, ev.Kind)
		}
	}
	return out
}

// label is a pane's whole border label: @adhoc_label + @adhoc_label_state.
func (e *testEnv) label(pane string) string {
	e.t.Helper()
	return e.paneOption(pane, tmux.OptLabel) + e.paneOption(pane, tmux.OptLabelState)
}

func (e *testEnv) paneOption(pane, name string) string {
	e.t.Helper()
	out, err := e.tm.Run(context.Background(), "show-options", "-pqv", "-t", pane, name)
	if err != nil {
		e.t.Fatal(err)
	}
	return out
}

func TestHookIngestUpdatesSnapshot(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	a := e.newSession("a")
	e.waitReady(a)
	b := e.newSession("b") // shown; a is hidden
	e.waitReady(b)

	base := time.Now()
	at := func(ms int) int64 { return base.Add(time.Duration(ms) * time.Millisecond).UnixNano() }
	stateOf := func(what string, cond func(v rpc.SessionView) bool) rpc.SessionView {
		t.Helper()
		s := e.waitState(what, 3*time.Second, func(s rpc.Snapshot) bool {
			v, ok := view(s, a)
			return ok && cond(v)
		})
		v, _ := view(s, a)
		return v
	}

	// Mapped by ADHOC_SID.
	e.ingest(hook.Event{Event: hook.UserPromptSubmit, TS: at(0), SID: a, PromptHead: "fix it"})
	e.ingest(hook.Event{Event: hook.PreToolUse, TS: at(10), SID: a, ToolName: "Bash"})
	stateOf("a working with Bash", func(v rpc.SessionView) bool {
		return v.State == string(status.Working) && v.Tool == "Bash"
	})
	// Mapped by TMUX_PANE (@adhoc_sid of the pane).
	e.ingest(hook.Event{Event: hook.SubagentStart, TS: at(20), Pane: e.paneOf(a).ID, AgentID: "ag1", AgentType: "Explore"})
	stateOf("a with one subagent", func(v rpc.SessionView) bool { return v.Subagents == 1 })
	// Mapped by the claude session id (equal to the adhoc id at creation).
	e.ingest(hook.Event{Event: hook.PermissionRequest, TS: at(30), SessionID: a, ToolName: "Bash"})
	v := stateOf("a needs input", func(v rpc.SessionView) bool { return v.State == string(status.NeedsInput) })
	if v.Detail != "permission: Bash" || !v.Attention {
		t.Errorf("after PermissionRequest: %+v", v)
	}
	// A late async event (older TS) does not undo the newer state.
	e.ingest(hook.Event{Event: hook.PostToolUse, TS: at(25), SID: a, ToolName: "Bash"})
	// Events matching no session are dropped without an error.
	e.ingest(hook.Event{Event: hook.Stop, TS: at(40), SID: "nope", Pane: "%9999", SessionID: "zzz"})
	time.Sleep(3 * tickInterval)
	if v, _ := view(e.state(), a); v.State != string(status.NeedsInput) {
		t.Fatalf("late PostToolUse changed the state: %+v", v)
	}
	if got := e.label(e.paneOf(a).ID); got != "a · needs input · ↯1" {
		t.Errorf("@adhoc_label = %q", got)
	}

	e.ingest(hook.Event{Event: hook.Stop, TS: at(50), SID: a, LastMessage: "all done"})
	v = stateOf("a done", func(v rpc.SessionView) bool { return v.State == string(status.Done) })
	if !v.Unread || !v.Attention || v.LastMessage != "all done" || v.Subagents != 0 {
		t.Errorf("after Stop: %+v", v)
	}
	s := e.state()
	if s.Counts[string(status.Done)] != 1 {
		t.Errorf("counts %v", s.Counts)
	}
	waitFor(t, 2*time.Second, "@adhoc_status ✓1", func() bool { return e.global(tmux.OptStatus) == "✓1" })
	waitFor(t, 2*time.Second, "label a · done", func() bool { return e.label(e.paneOf(a).ID) == "a · done" })
	if got := e.label(e.paneOf(b).ID); got != "b · idle" {
		t.Errorf("label of b = %q", got)
	}
	mainW := e.global(tmux.OptMainWindow)
	if out, _ := e.tm.Run(context.Background(), "show-options", "-wqv", "-t", mainW, "pane-border-status"); out != "top" {
		t.Errorf("main window pane-border-status = %q, want top", out)
	}

	// Stored in TS order: the late PostToolUse sits before PermissionRequest.
	want := []string{hook.UserPromptSubmit, hook.PreToolUse, hook.SubagentStart, hook.PostToolUse, hook.PermissionRequest, hook.Stop}
	if got := hookKinds(e.events(a, 0)); !slices.Equal(got, want) {
		t.Errorf("events = %v, want %v", got, want)
	}
	if got := e.events(a, 2); len(got) != 2 || got[1].Kind != hook.Stop || got[1].Detail != "all done" {
		t.Errorf("events limit 2 = %+v", got)
	}
	if got := hookKinds(e.events(b, 0)); len(got) != 0 {
		t.Errorf("b got events %v", got)
	}
	if err := e.call(rpc.MethodSessionEvents, rpc.EventsParams{ID: "no-such-session"}, nil); err == nil {
		t.Error("session.events for an unknown session succeeded")
	}

	// Showing a reads the finished turn.
	e.mustCall(rpc.MethodSessionShow, rpc.IDParams{ID: a}, nil)
	if v, _ := view(e.state(), a); v.State != string(status.Idle) || v.Unread || v.Attention {
		t.Errorf("after show: %+v", v)
	}
}

// TestHookEventsFromFakeclaude runs the real plugin hooks end to end:
// fakeclaude -> bin/adhoc (this test binary) -> hook.ingest.
func TestHookEventsFromFakeclaude(t *testing.T) {
	e := newEnv(t, withHooks())
	e.startDaemon()
	a := e.newSession("a")
	e.waitReady(a)
	waitFor(t, 5*time.Second, "SessionStart recorded", func() bool {
		return slices.Contains(hookKinds(e.events(a, 0)), hook.SessionStart)
	})
	e.typeLine(a, "/fake tool Bash 2")
	e.waitState("a working with Bash", 3*time.Second, func(s rpc.Snapshot) bool {
		v, _ := view(s, a)
		return v.State == string(status.Working) && v.Tool == "Bash"
	})
	// a is shown, so its finished turn is read at once.
	e.waitState("a idle", 5*time.Second, func(s rpc.Snapshot) bool {
		v, _ := view(s, a)
		return v.State == string(status.Idle) && !v.Unread
	})
	e.typeLine(a, "/fake perm Write")
	e.waitState("a needs input from the hook", 3*time.Second, func(s rpc.Snapshot) bool {
		v, _ := view(s, a)
		return v.State == string(status.NeedsInput) && v.Detail == "permission: Write"
	})
	// Esc deny fires no hook: the sessions json idle takes over.
	e.typeLine(a, "n")
	e.waitState("a idle after deny", 4*time.Second, func(s rpc.Snapshot) bool {
		v, _ := view(s, a)
		return v.State == string(status.Idle)
	})
}

func TestSpoolReplay(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	a := e.newSession("a")
	e.waitReady(a)
	b := e.newSession("b") // shown
	e.waitReady(b)
	paneA := e.paneOf(a).ID
	e.stopDaemon()

	// Hooks fired while no daemon answered, appended in arrival order
	// (async hooks finish out of order).
	// In the past: the live event below must be newer than the spooled Stop,
	// or it is folded in as a late (reordered) hook.
	base := time.Now().Add(-time.Second)
	at := func(ms int) int64 { return base.Add(time.Duration(ms) * time.Millisecond).UnixNano() }
	for _, ev := range []hook.Event{
		{Event: hook.PreToolUse, TS: at(10), SID: a, ToolName: "Agent"},
		{Event: hook.UserPromptSubmit, TS: at(0), SID: a, PromptHead: "go"},
		{Event: hook.SubagentStart, TS: at(20), Pane: paneA, AgentID: "x1", AgentType: "Explore"},
		{Event: hook.Stop, TS: at(40), SID: a, LastMessage: "spooled reply"},
		{Event: hook.PostToolUse, TS: at(30), SID: a, ToolName: "Agent"},
		{Event: hook.Stop, TS: at(5), SID: "gone-session"},
	} {
		if err := hook.AppendSpool(e.p.SpoolFile, ev); err != nil {
			t.Fatal(err)
		}
	}
	f, err := os.OpenFile(e.p.SpoolFile, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("{not json\n")
	f.Close()

	e.startDaemon()
	s := e.state() // startup replayed the spool before answering
	v, _ := view(s, a)
	if v.State != string(status.Done) || !v.Unread || v.LastMessage != "spooled reply" || v.Subagents != 0 || v.Tool != "Agent" {
		t.Errorf("after replay: %+v", v)
	}
	if !v.Since.Equal(time.Unix(0, at(40))) {
		t.Errorf("Since = %v, want the Stop's TS", v.Since)
	}
	if fi, err := os.Stat(e.p.SpoolFile); err != nil || fi.Size() != 0 {
		t.Errorf("spool not truncated: %v %v", fi, err)
	}
	want := []string{hook.UserPromptSubmit, hook.PreToolUse, hook.SubagentStart, hook.PostToolUse, hook.Stop}
	if got := hookKinds(e.events(a, 0)); !slices.Equal(got, want) {
		t.Errorf("events = %v, want %v", got, want)
	}

	// A spool written while this daemon runs (a hook that could not reach
	// it in time) is drained by the status loop.
	if err := hook.AppendSpool(e.p.SpoolFile, hook.Event{Event: hook.PermissionRequest, TS: time.Now().UnixNano(), SID: a, ToolName: "Bash"}); err != nil {
		t.Fatal(err)
	}
	e.waitState("a needs input from the live spool", 3*time.Second, func(s rpc.Snapshot) bool {
		v, _ := view(s, a)
		return v.State == string(status.NeedsInput) && v.Detail == "permission: Bash"
	})
}

// TestRestartKeepsBackgroundWork: a Stop with background tasks keeps the
// session working across a daemon restart even though the sessions json
// says idle (HookAt is not persisted).
func TestRestartKeepsBackgroundWork(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	a := e.newSession("a")
	e.waitReady(a)
	b := e.newSession("b") // shown
	e.waitReady(b)
	now := time.Now().UnixNano()
	e.ingest(hook.Event{Event: hook.UserPromptSubmit, TS: now, SID: a})
	e.ingest(hook.Event{Event: hook.Stop, TS: now + 1, SID: a, BackgroundTasks: 2})
	isBackground := func(s rpc.Snapshot) bool {
		v, _ := view(s, a)
		return v.State == string(status.Working) && v.Detail == status.DetailBackground
	}
	e.waitState("a working in the background", 3*time.Second, isBackground)
	e.stopDaemon()
	e.startDaemon()
	time.Sleep(status.SourceGrace + 3*tickInterval)
	if s := e.state(); !isBackground(s) {
		v, _ := view(s, a)
		t.Fatalf("after restart: %+v", v)
	}
}

// TestHookWithoutStoredChangeSkipsSave: a hook that changes only in-memory
// status (Tool, HookAt) during a turn must not rewrite the session row;
// every write is an fsync while d.mu is held, and a busy turn sends a
// PreToolUse/PostToolUse pair per tool call.
func TestHookWithoutStoredChangeSkipsSave(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	a := e.newSession("a")
	e.waitReady(a)
	b := e.newSession("b") // shown; a is hidden
	e.waitReady(b)
	st, err := store.Open(e.p.DBFile)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	updatedAt := func() (time.Time, string) {
		t.Helper()
		rec, err := st.GetSession(context.Background(), a)
		if err != nil {
			t.Fatal(err)
		}
		return rec.UpdatedAt, rec.Status
	}
	toolIs := func(tool string) {
		t.Helper()
		e.waitState("a working with "+tool, 3*time.Second, func(s rpc.Snapshot) bool {
			v, ok := view(s, a)
			return ok && v.State == string(status.Working) && v.Tool == tool
		})
	}

	now := time.Now()
	ts := func(ms int) int64 { return now.Add(time.Duration(ms) * time.Millisecond).UnixNano() }
	e.ingest(hook.Event{Event: hook.UserPromptSubmit, TS: ts(0), SID: a})
	e.ingest(hook.Event{Event: hook.PreToolUse, TS: ts(1), SID: a, ToolName: "Bash"})
	toolIs("Bash")
	before, st0 := updatedAt()
	if st0 != string(status.Working) {
		t.Fatalf("stored status %q, want working", st0)
	}
	// UpdatedAt has millisecond resolution: let the clock move on.
	time.Sleep(20 * time.Millisecond)
	e.ingest(hook.Event{Event: hook.PostToolUse, TS: ts(2), SID: a, ToolName: "Bash"})
	e.ingest(hook.Event{Event: hook.PreToolUse, TS: ts(3), SID: a, ToolName: "Read"})
	toolIs("Read")
	if after, _ := updatedAt(); !after.Equal(before) {
		t.Errorf("session row rewritten by in-memory-only hooks: UpdatedAt %v -> %v", before, after)
	}

	e.ingest(hook.Event{Event: hook.Stop, TS: ts(4), SID: a, LastMessage: "ok"})
	e.waitState("a done", 3*time.Second, func(s rpc.Snapshot) bool {
		v, ok := view(s, a)
		return ok && v.State == string(status.Done)
	})
	waitFor(t, 2*time.Second, "stored status done", func() bool {
		after, st1 := updatedAt()
		return st1 == string(status.Done) && after.After(before)
	})
}

func TestClearRekeysSession(t *testing.T) {
	e := newEnv(t, withHooks())
	e.startDaemon()
	a := e.newSession("a")
	e.waitReady(a)
	waitFor(t, 5*time.Second, "SessionStart recorded", func() bool {
		return slices.Contains(hookKinds(e.events(a, 0)), hook.SessionStart)
	})
	claudeID := func() string {
		t.Helper()
		rec, err := e.d.st.GetSession(context.Background(), a)
		if err != nil {
			t.Fatal(err)
		}
		return rec.ClaudeSessionID
	}
	if got := claudeID(); got != a {
		t.Fatalf("claude session id = %s, want %s", got, a)
	}

	e.typeLine(a, "/fake clear")
	var newID string
	waitFor(t, 5*time.Second, "claude session id re-keyed", func() bool {
		newID = claudeID()
		return newID != a
	})
	s := e.waitState("a idle after /clear", 3*time.Second, func(s rpc.Snapshot) bool {
		v, _ := view(s, a)
		return v.State == string(status.Idle)
	})
	if len(s.Sessions) != 1 || s.Sessions[0].ID != a {
		t.Fatalf("/clear changed the session list: %+v", s.Sessions)
	}
	evs := e.events(a, 0)
	if !slices.ContainsFunc(evs, func(ev rpc.EventView) bool { return ev.Kind == eventKindRekey }) {
		t.Errorf("no rekey event in %+v", evs)
	}

	// The new conversation gets a transcript; a resume continues it.
	e.typeLine(a, "hello")
	waitFor(t, 5*time.Second, "transcript of the new conversation", func() bool {
		m, _ := filepath.Glob(filepath.Join(e.p.ClaudeHome, "projects", "*", newID+".jsonl"))
		return len(m) == 1
	})
	e.waitState("a idle after the prompt", 5*time.Second, func(s rpc.Snapshot) bool {
		v, _ := view(s, a)
		return v.State == string(status.Idle)
	})
	e.typeLine(a, "/fake exit 0")
	e.waitState("a exited", 5*time.Second, func(s rpc.Snapshot) bool {
		v, _ := view(s, a)
		return v.State == string(status.Exited) && v.Dead // SessionEnd comes before the pane dies
	})
	e.mustCall(rpc.MethodSessionResume, rpc.IDParams{ID: a}, nil)
	waitFor(t, 5*time.Second, "second start", func() bool { return len(e.starts(a)) == 2 })
	argv := e.starts(a)[1].Argv
	if i := slices.Index(argv, "--resume"); i < 0 || i+1 >= len(argv) || argv[i+1] != newID {
		t.Errorf("resume argv %v, want --resume %s", argv, newID)
	}
}

// keyLine is one fakeclaude trust-dialog key record ($FAKECLAUDE_LOG.keys).
type keyLine struct {
	PID      int    `json:"pid"`
	AdhocSid string `json:"adhocSid"`
	Mode     string `json:"mode"`
	Key      string `json:"key"`
}

func (e *testEnv) trustKeys(id string) []string {
	e.t.Helper()
	f, err := os.Open(e.logPath + ".keys")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		e.t.Fatal(err)
	}
	defer f.Close()
	var keys []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var l keyLine
		if json.Unmarshal(sc.Bytes(), &l) == nil && l.AdhocSid == id {
			keys = append(keys, l.Key)
		}
	}
	return keys
}

func TestTrustAutoAnswerOnce(t *testing.T) {
	wrapper := filepath.Join(t.TempDir(), "claude-trust")
	script := "#!/bin/sh\nexec " + fakeBin + " --fake-trust-dialog \"$@\"\n"
	if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	e := newEnv(t, withClaude(wrapper))
	e.startDaemon()

	// Not trusted by the user: adhoc never answers; the dialog is surfaced.
	var res rpc.NewResult
	e.mustCall(rpc.MethodSessionNew, rpc.NewParams{Name: "ask", Cwd: e.cwd}, &res)
	ask := res.ID
	// Trusted in the form: adhoc answers Down, Enter once.
	e.mustCall(rpc.MethodSessionNew, rpc.NewParams{Name: "yes", Cwd: e.cwd, Trust: true}, &res)
	yes := res.ID

	e.waitReady(yes)
	if got := e.trustKeys(yes); !slices.Equal(got, []string{"Down", "Enter"}) {
		t.Fatalf("keys sent to the trusted session: %v", got)
	}
	e.waitState("untrusted session needs input (trust)", 5*time.Second, func(s rpc.Snapshot) bool {
		v, _ := view(s, ask)
		return v.State == string(status.NeedsInput) && v.Detail == "trust"
	})
	// Give the poller more passes: nothing more is sent to either.
	time.Sleep(screenInterval + 500*time.Millisecond)
	if got := e.trustKeys(yes); len(got) != 2 {
		t.Errorf("trusted session got keys %v after it started", got)
	}
	if got := e.trustKeys(ask); len(got) != 0 {
		t.Errorf("untrusted session got keys %v", got)
	}
	evs := e.events(yes, 0)
	if !slices.ContainsFunc(evs, func(ev rpc.EventView) bool {
		return ev.Kind == eventKindTrust && strings.HasPrefix(ev.Detail, "accepted")
	}) {
		t.Errorf("no trust event in %+v", evs)
	}

	// Each launch is answered (once): a resume shows the dialog again.
	e.typeLine(yes, "/fake exit 0")
	e.waitState("yes exited", 5*time.Second, func(s rpc.Snapshot) bool {
		v, _ := view(s, yes)
		return v.State == string(status.Exited) && v.Dead
	})
	e.mustCall(rpc.MethodSessionResume, rpc.IDParams{ID: yes}, nil)
	e.waitReady(yes)
	if got := e.trustKeys(yes); !slices.Equal(got, []string{"Down", "Enter", "Down", "Enter"}) {
		t.Errorf("keys after the second launch: %v", got)
	}
	if v, err := e.d.st.GetKV(context.Background(), kvTrustPrefix+yes); err != nil || v != "2" {
		t.Errorf("trust kv = %q, %v; want 2", v, err)
	}
}

func TestNoteFor(t *testing.T) {
	idle := status.Info{State: status.Idle}
	for _, c := range []struct {
		name       string
		prev, next status.Info
		kind       string
	}{
		{"needs input", idle, status.Info{State: status.NeedsInput, Detail: "permission: Bash"}, notify.KindNeedsInput},
		{"still needs input", status.Info{State: status.NeedsInput}, status.Info{State: status.NeedsInput, Detail: "x"}, ""},
		{"done unread", status.Info{State: status.Working}, status.Info{State: status.Done, Unread: true}, notify.KindDone},
		{"done read", status.Info{State: status.Working}, status.Info{State: status.Done}, ""},
		{"error", status.Info{State: status.Working}, status.Info{State: status.Error, Detail: "api_error"}, notify.KindError},
		{"crash", idle, status.Info{State: status.Exited, Detail: "signal 9"}, notify.KindCrashed},
		{"exit 1", idle, status.Info{State: status.Exited, Detail: "exit 1"}, notify.KindCrashed},
		{"clean exit", idle, status.Info{State: status.Exited, Detail: "exit 0"}, ""},
		{"hook exit then status", status.Info{State: status.Exited, Detail: "prompt_input_exit"}, status.Info{State: status.Exited, Detail: "exit 0"}, ""},
		{"not running", idle, status.Info{State: status.Exited, Detail: detailNotRunning}, ""},
	} {
		kind, _, ok := noteFor(c.prev, c.next)
		if ok != (c.kind != "") || kind != c.kind {
			t.Errorf("%s: noteFor = %q %v, want %q", c.name, kind, ok, c.kind)
		}
	}
}

func TestHookDetailAndClip(t *testing.T) {
	if got := hookDetail(hook.Event{Event: hook.Notification, NotificationType: "permission_prompt", Message: "Claude needs\nyour permission"}); got != "permission_prompt · Claude needs your permission" {
		t.Errorf("notification detail %q", got)
	}
	if got := hookDetail(hook.Event{Event: hook.SubagentStop, AgentID: "abcdef0123456789"}); got != "internal · abcdef01" {
		t.Errorf("internal subagent detail %q", got)
	}
	if got := hookDetail(hook.Event{Event: hook.SubagentStop, AgentID: "abcdef0123456789", AgentType: "adhoc:reviewer",
		LastMessage: "PASS:\n  no findings"}); got != "adhoc:reviewer · abcdef01 · PASS: no findings" {
		t.Errorf("hookDetail(SubagentStop) = %q", got)
	}
	if got := hookDetail(hook.Event{Event: hook.SubagentStart, AgentID: "abcdef0123456789", AgentType: "adhoc:implementer"}); got != "adhoc:implementer · abcdef01" {
		t.Errorf("hookDetail(SubagentStart) = %q", got)
	}
	if got := hookDetail(hook.Event{Event: hook.UserPromptSubmit, PromptHead: hook.TaskNotificationPrefix + "x"}); got != "automatic turn" {
		t.Errorf("automatic turn detail %q", got)
	}
	s := strings.Repeat("가", 100) // 3 bytes each
	got := clipBytes(s, 10)
	if len(got) > 10 || !strings.HasSuffix(got, "…") || !strings.HasPrefix(got, "가") {
		t.Errorf("clipBytes = %q", got)
	}
	if got := clipBytes("short", 10); got != "short" {
		t.Errorf("clipBytes(short) = %q", got)
	}
}

func TestYesSelected(t *testing.T) {
	if yesSelected(" ❯ No, exit\n   Yes, I trust this folder\n") {
		t.Error("default selection read as Yes")
	}
	if !yesSelected("   No, exit\n ❯ Yes, I trust this folder\n") {
		t.Error("Yes selection not recognised")
	}
}

// TestNotifyOnTransitions: needs_input, done of a hidden session, error and
// a crash notify; a turn finishing in the shown session does not.
func TestNotifyOnTransitions(t *testing.T) {
	var mu sync.Mutex
	var msgs []string
	e := newEnv(t)
	e.beforeRun = func(d *Daemon) {
		d.doneGrace = 200 * time.Millisecond
		d.notifier = &notify.Notifier{TmuxMessage: func(m string) error {
			mu.Lock()
			defer mu.Unlock()
			msgs = append(msgs, m)
			return nil
		}}
	}
	e.startDaemon()
	a := e.newSession("a")
	e.waitReady(a)
	b := e.newSession("b") // shown
	e.waitReady(b)
	got := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(msgs)
	}
	expect := func(want string) {
		t.Helper()
		waitFor(t, 3*time.Second, "notification "+want, func() bool { return slices.Contains(got(), want) })
	}

	now := time.Now().UnixNano()
	e.ingest(hook.Event{Event: hook.PermissionRequest, TS: now, SID: a, ToolName: "Bash"})
	expect("adhoc: a: permission: Bash")
	e.ingest(hook.Event{Event: hook.Stop, TS: now + 1, SID: b, LastMessage: "seen"})
	e.ingest(hook.Event{Event: hook.Stop, TS: now + 2, SID: a, LastMessage: "all\ndone"})
	expect("adhoc: a: all done")
	e.ingest(hook.Event{Event: hook.StopFailure, TS: now + 3, SID: b, Error: "rate_limit"})
	expect("adhoc: b: rate_limit")
	if slices.ContainsFunc(got(), func(m string) bool { return strings.Contains(m, "seen") }) {
		t.Errorf("done of the shown session notified: %q", got())
	}

	if err := syscall.Kill(e.paneOf(a).PID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	expect("adhoc: a: exited: signal 9")
}
