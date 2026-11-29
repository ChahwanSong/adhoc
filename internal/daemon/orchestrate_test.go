package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/hook"
	"github.com/ChahwanSong/adhoc/internal/orchestrate"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/status"
	"github.com/ChahwanSong/adhoc/internal/store"
)

// newSessionWith creates a session with profile prof in e.cwd.
func (e *testEnv) newSessionWith(name, prof string) string {
	e.t.Helper()
	var res rpc.NewResult
	e.mustCall(rpc.MethodSessionNew, rpc.NewParams{Name: name, Cwd: e.cwd, Profile: prof}, &res)
	if res.ID == "" {
		e.t.Fatal("session.new returned no id")
	}
	return res.ID
}

// askContext calls session.context like the hook of session id's own
// claude (the pane's process) does, for a UserPromptSubmit with prompt
// (or, when event is SessionStart, a startup).
func (e *testEnv) askContext(id, event, prompt string) string {
	e.t.Helper()
	p := rpc.ContextParams{SID: id, Pane: e.paneOf(id).ID, ClaudePID: e.paneOf(id).PID, Event: event, SessionID: id}
	if event == hook.UserPromptSubmit {
		p.PromptHead = prompt
	} else {
		p.Source = hook.SourceStartup
	}
	var res rpc.ContextResult
	e.mustCall(rpc.MethodSessionContext, p, &res)
	return res.Context
}

// runHook runs `adhoc hook <event>` in process (hook.Run) with the tmux
// server's environment plus ADHOC_SID=id and returns its stdout. The hook's
// claude pid is this test's parent, so the payload carries the session's
// claude session id to be accepted as its own claude.
func (e *testEnv) runHook(id, event, payload string) string {
	e.t.Helper()
	env := map[string]string{hook.EnvSID: id}
	for _, kv := range e.tm.Env {
		k, v, _ := strings.Cut(kv, "=")
		env[k] = v
	}
	var out bytes.Buffer
	if code := hook.Run([]string{event}, strings.NewReader(payload), &out, func(k string) string { return env[k] }); code != 0 {
		e.t.Fatalf("hook.Run = %d", code)
	}
	return out.String()
}

func promptJSON(sessionID, prompt string) string {
	b, _ := json.Marshal(map[string]string{"session_id": sessionID, "hook_event_name": hook.UserPromptSubmit, "prompt": prompt})
	return string(b)
}

// TestContextInjectedWhenOn: an orchestrated session's own claude gets the
// protocol for user prompts and session starts, and `adhoc hook` prints it
// as the documented hook JSON.
func TestContextInjectedWhenOn(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	a := e.newSessionWith("orch", "orchestrator")
	e.waitReady(a)
	proto := orchestrate.Protocol(config.DefaultMaxParallel, "")
	if got := e.askContext(a, hook.UserPromptSubmit, "이 기능 검토하고 구현해"); got != proto {
		t.Fatalf("session.context = %q, want the protocol", got)
	}
	if got := e.askContext(a, hook.SessionStart, ""); got != proto {
		t.Errorf("SessionStart context = %q, want the protocol", got)
	}

	// The conversation has the protocol: later prompts get the reminder.
	out := e.runHook(a, hook.UserPromptSubmit, promptJSON(a, "이 기능 검토하고 구현해"))
	var o struct {
		HookSpecificOutput struct {
			HookEventName     string `json:"hookEventName"`
			AdditionalContext string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(out), &o); err != nil {
		t.Fatalf("hook stdout %q: %v", out, err)
	}
	if o.HookSpecificOutput.HookEventName != hook.UserPromptSubmit || o.HookSpecificOutput.AdditionalContext != orchestrate.Reminder ||
		!strings.HasPrefix(proto, orchestrate.Marker) {
		t.Errorf("hook output = %+v", o)
	}
	// The event still reached the status pipeline.
	e.waitState("a working after the prompt", 3*time.Second, func(s rpc.Snapshot) bool {
		v, _ := view(s, a)
		return v.State == string(status.Working)
	})
}

// TestContextReminder: the full protocol goes to every SessionStart and to
// the first user prompt of a conversation that has not had it; later
// prompts of that conversation get the one-line reminder.
func TestContextReminder(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	a := e.newSessionWith("orch", "orchestrator")
	e.waitReady(a)
	proto := orchestrate.Protocol(config.DefaultMaxParallel, "")
	pane := e.paneOf(a)
	ask := func(event, conv, source string) string {
		t.Helper()
		p := rpc.ContextParams{SID: a, Pane: pane.ID, ClaudePID: pane.PID, Event: event, SessionID: conv, Source: source}
		if event == hook.UserPromptSubmit {
			p.PromptHead = "next"
		}
		var res rpc.ContextResult
		e.mustCall(rpc.MethodSessionContext, p, &res)
		return res.Context
	}
	for i, c := range []struct {
		event, conv, source, want string
	}{
		{hook.SessionStart, a, hook.SourceStartup, proto},
		{hook.UserPromptSubmit, a, "", orchestrate.Reminder},
		{hook.UserPromptSubmit, a, "", orchestrate.Reminder},
		{hook.SessionStart, a, hook.SourceCompact, proto}, // the summary may have lost it
		{hook.UserPromptSubmit, a, "", orchestrate.Reminder},
		{hook.UserPromptSubmit, "other", "", proto}, // a conversation without it
		{hook.UserPromptSubmit, "other", "", orchestrate.Reminder},
	} {
		if got := ask(c.event, c.conv, c.source); got != c.want {
			t.Errorf("%d: %s %s/%s context = %.60q, want %.60q", i, c.event, c.conv, c.source, got, c.want)
		}
	}
	if !strings.HasPrefix(orchestrate.Reminder, orchestrate.Marker) || len(orchestrate.Reminder) > 200 {
		t.Errorf("Reminder = %q", orchestrate.Reminder)
	}
}

// TestProtocolCappedBySubagents: {{max_parallel}} never exceeds the
// session's subagent limit, so the model is not told to launch more agents
// at once than claude runs.
func TestProtocolCappedBySubagents(t *testing.T) {
	e := newEnv(t)
	e.cfg.Profiles["small"] = config.Profile{Orchestrate: true, MaxSubagents: 3}
	e.startDaemon()
	a := e.newSessionWith("small", "small")
	b := e.newSessionWith("orch", "orchestrator")
	e.waitReady(a)
	e.waitReady(b)
	if got := e.askContext(a, hook.SessionStart, ""); got != orchestrate.Protocol(3, "") {
		t.Errorf("capped session's protocol:\n%s", got)
	}
	if got := e.askContext(b, hook.SessionStart, ""); got != orchestrate.Protocol(config.DefaultMaxParallel, "") {
		t.Errorf("default session's protocol:\n%s", got)
	}
}

// TestOffNoticeSurvivesRestart: the off notice owed to a conversation that
// got the protocol is sent after a daemon restart too, whether the flag
// went off before or after the restart, and only once.
func TestOffNoticeSurvivesRestart(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	a := e.newSessionWith("orch", "orchestrator")
	e.waitReady(a)
	off, on := false, true
	prompt := func(text string) string {
		t.Helper()
		got := e.askContext(a, hook.UserPromptSubmit, text)
		e.ingest(hook.Event{Event: hook.UserPromptSubmit, TS: time.Now().UnixNano(), SID: a, SessionID: a, PromptHead: text})
		// Ingestion is queued: wait until the prompt is in the event log.
		waitFor(t, 3*time.Second, "prompt "+text+" ingested", func() bool {
			return slices.ContainsFunc(e.events(a, 5), func(v rpc.EventView) bool {
				return v.Kind == hook.UserPromptSubmit && strings.Contains(v.Detail, text)
			})
		})
		return got
	}
	if got := prompt("go"); !strings.HasPrefix(got, orchestrate.Marker) {
		t.Fatalf("protocol = %q", got)
	}

	// Restart, then off: the new daemon never injected, but the session's
	// conversation got the protocol from the old one.
	e.stopDaemon()
	e.startDaemon()
	e.mustCall(rpc.MethodSessionOrchestrate, rpc.OrchestrateParams{ID: a, On: &off}, nil)
	if got := prompt("after restart"); got != offNotice {
		t.Errorf("first prompt after restart+off = %q, want the off notice", got)
	}
	if got := prompt("again"); got != "" {
		t.Errorf("second prompt = %q", got)
	}

	// On, a prompt, off, restart: the notice is still owed.
	e.mustCall(rpc.MethodSessionOrchestrate, rpc.OrchestrateParams{ID: a, On: &on}, nil)
	prompt("work")
	e.mustCall(rpc.MethodSessionOrchestrate, rpc.OrchestrateParams{ID: a, On: &off}, nil)
	e.stopDaemon()
	e.startDaemon()
	if got := prompt("after off+restart"); got != offNotice {
		t.Errorf("first prompt after off+restart = %q, want the off notice", got)
	}
	e.stopDaemon()
	e.startDaemon()
	if got := prompt("later"); got != "" {
		t.Errorf("notice sent again after another restart: %q", got)
	}
}

// TestContextAnswersWhileBusy: session.context answers from the published
// index while d.mu is held (a session launch can hold it far longer than
// the hook's 150 ms budget), well inside rpc.ContextTimeout.
func TestContextAnswersWhileBusy(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	a := e.newSessionWith("orch", "orchestrator")
	e.waitReady(a)
	pane := e.paneOf(a)
	e.d.mu.Lock()
	locked := true
	defer func() {
		if locked {
			e.d.mu.Unlock()
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), rpc.ContextTimeout)
	defer cancel()
	var res rpc.ContextResult
	start := time.Now()
	err := e.c.Call(ctx, rpc.MethodSessionContext, rpc.ContextParams{SID: a, Pane: pane.ID, ClaudePID: pane.PID,
		Event: hook.UserPromptSubmit, PromptHead: "go", SessionID: a}, &res)
	el := time.Since(start)
	e.d.mu.Unlock()
	locked = false
	if err != nil || !strings.HasPrefix(res.Context, orchestrate.Marker) {
		t.Fatalf("session.context with d.mu held = %.40q, %v (after %v)", res.Context, err, el)
	}
	t.Logf("session.context with d.mu held answered in %v", el)
}

// TestContextSkipsAutomaticTurns (review focus 1): the automatic turn
// claude takes when a background agent reports back never gets the
// protocol again, neither from the daemon nor through the hook.
func TestContextSkipsAutomaticTurns(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	a := e.newSessionWith("orch", "orchestrator")
	e.waitReady(a)
	auto := "<task-notification>\n<task-id>a6417e544a5827c9f</task-id>\n<status>completed</status>"
	if got := e.askContext(a, hook.UserPromptSubmit, auto); got != "" {
		t.Errorf("automatic turn got %q", got)
	}
	if out := e.runHook(a, hook.UserPromptSubmit, promptJSON(a, auto)); out != "" {
		t.Errorf("hook printed %q for an automatic turn", out)
	}
	// Other events never get context.
	var res rpc.ContextResult
	e.mustCall(rpc.MethodSessionContext, rpc.ContextParams{SID: a, ClaudePID: e.paneOf(a).PID, Event: hook.Stop}, &res)
	if res.Context != "" {
		t.Errorf("Stop got %q", res.Context)
	}
	// A user prompt right after still gets it.
	if got := e.askContext(a, hook.UserPromptSubmit, "next step"); got == "" {
		t.Error("user prompt after an automatic turn got no protocol")
	}
}

// TestContextOffPrintsNothing: sessions with the flag off (the default
// profile) and unknown sessions get no context.
func TestContextOffPrintsNothing(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	a := e.newSession("plain")
	e.waitReady(a)
	if v, _ := view(e.state(), a); v.Orchestrate {
		t.Fatalf("default profile session is orchestrated: %+v", v)
	}
	if got := e.askContext(a, hook.UserPromptSubmit, "hello"); got != "" {
		t.Errorf("orchestrate off: context %q", got)
	}
	if got := e.askContext(a, hook.SessionStart, ""); got != "" {
		t.Errorf("orchestrate off: SessionStart context %q", got)
	}
	if out := e.runHook(a, hook.UserPromptSubmit, promptJSON(a, "hello")); out != "" {
		t.Errorf("hook printed %q with orchestrate off", out)
	}
	var res rpc.ContextResult
	e.mustCall(rpc.MethodSessionContext, rpc.ContextParams{SID: "nope", Pane: "%9999", Event: hook.UserPromptSubmit, PromptHead: "x"}, &res)
	if res.Context != "" {
		t.Errorf("unknown session got %q", res.Context)
	}
}

// TestNestedClaudeNoContext: a claude started inside an orchestrated
// session (it inherits ADHOC_SID and TMUX_PANE) is not the session's own
// claude and gets no protocol (the v0.2 fromOwnClaude filter).
func TestNestedClaudeNoContext(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	a := e.newSessionWith("orch", "orchestrator")
	e.waitReady(a)
	// A process whose parent is neither the pane's process nor the tmux
	// server, like `claude -p` run by the Bash tool.
	nested := exec.Command("sleep", "30")
	if err := nested.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = nested.Process.Kill(); _ = nested.Wait() })
	p := rpc.ContextParams{SID: a, Pane: e.paneOf(a).ID, ClaudePID: nested.Process.Pid,
		Event: hook.UserPromptSubmit, PromptHead: "summarise", SessionID: "nested-conversation"}
	var res rpc.ContextResult
	e.mustCall(rpc.MethodSessionContext, p, &res)
	if res.Context != "" {
		t.Errorf("nested claude got %q", res.Context)
	}
	p.Event, p.PromptHead, p.Source = hook.SessionStart, "", hook.SourceStartup
	e.mustCall(rpc.MethodSessionContext, p, &res)
	if res.Context != "" {
		t.Errorf("nested claude SessionStart got %q", res.Context)
	}
	// The session's own claude still gets it.
	if got := e.askContext(a, hook.UserPromptSubmit, "summarise"); got == "" {
		t.Error("own claude got no protocol")
	}
}

// TestToggleLive (review focus 3): session.orchestrate flips the flag of a
// running session; the snapshot shows it at once, the next prompt gets the
// protocol, a switch-off sends the off notice once, and the flag survives a
// daemon restart.
func TestToggleLive(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	a := e.newSession("a")
	e.waitReady(a)
	b := e.newSession("b") // shown
	e.waitReady(b)
	e.typeLine(a, "/fake busy 3") // a turn runs while the flag changes
	e.waitState("a working", 3*time.Second, func(s rpc.Snapshot) bool {
		v, _ := view(s, a)
		return v.State == string(status.Working)
	})

	var res rpc.OrchestrateResult
	e.mustCall(rpc.MethodSessionOrchestrate, rpc.OrchestrateParams{ID: "a"}, &res) // toggle by name
	if res.ID != a || !res.On {
		t.Fatalf("toggle = %+v", res)
	}
	if v, _ := view(e.state(), a); !v.Orchestrate || v.State != string(status.Working) {
		t.Errorf("snapshot right after the toggle: %+v", v)
	}
	if v, _ := view(e.state(), b); v.Orchestrate {
		t.Errorf("b changed too: %+v", v)
	}
	if got := e.askContext(a, hook.UserPromptSubmit, "go"); !strings.HasPrefix(got, orchestrate.Marker) {
		t.Errorf("next prompt context = %q", got)
	}

	off := false
	e.mustCall(rpc.MethodSessionOrchestrate, rpc.OrchestrateParams{ID: a, On: &off}, &res)
	if res.On {
		t.Fatalf("set off = %+v", res)
	}
	if v, _ := view(e.state(), a); v.Orchestrate {
		t.Errorf("snapshot after off: %+v", v)
	}
	got := e.askContext(a, hook.UserPromptSubmit, "go on")
	if got != offNotice || strings.Contains(got, orchestrate.Marker) {
		t.Errorf("first prompt after off = %q, want the off notice", got)
	}
	if got := e.askContext(a, hook.UserPromptSubmit, "and again"); got != "" {
		t.Errorf("second prompt after off = %q, want nothing", got)
	}
	// Setting the current value changes nothing; "" is the shown session.
	e.mustCall(rpc.MethodSessionOrchestrate, rpc.OrchestrateParams{ID: a, On: &off}, &res)
	e.mustCall(rpc.MethodSessionOrchestrate, rpc.OrchestrateParams{}, &res)
	if res.ID != b || !res.On {
		t.Errorf("toggle of the shown session = %+v", res)
	}
	if err := e.call(rpc.MethodSessionOrchestrate, rpc.OrchestrateParams{ID: "no-such"}, nil); err == nil {
		t.Error("toggle of an unknown session succeeded")
	}
	var kinds []string
	for _, ev := range e.events(a, 0) {
		if ev.Kind == eventKindOrchestrate {
			kinds = append(kinds, ev.Detail)
		}
	}
	if !slices.Equal(kinds, []string{"on", "off"}) {
		t.Errorf("orchestrate events of a = %q", kinds)
	}

	e.stopDaemon()
	e.startDaemon()
	s := e.state()
	if v, _ := view(s, b); !v.Orchestrate {
		t.Errorf("b's flag lost across a restart: %+v", v)
	}
	if v, _ := view(s, a); v.Orchestrate {
		t.Errorf("a's flag came back: %+v", v)
	}
}

// TestProfileDefaultsOrchestrate: the profile's orchestrate field is a new
// session's default, recorded in the store with the subagent cap.
func TestProfileDefaultsOrchestrate(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	a := e.newSessionWith("o", "orchestrator")
	b := e.newSessionWith("d", "default")
	c := e.newSessionWith("x", "no-such-profile") // falls back to default
	s := e.state()
	for id, want := range map[string]bool{a: true, b: false, c: false} {
		if v, _ := view(s, id); v.Orchestrate != want {
			t.Errorf("session %s (%s): Orchestrate = %v, want %v", v.Name, v.Profile, v.Orchestrate, want)
		}
	}
	rec, err := e.d.st.GetSession(t.Context(), a)
	if err != nil {
		t.Fatal(err)
	}
	if !rec.Orchestrate || rec.Profile != "orchestrator" || rec.MaxSubagents != config.DefaultMaxSubagents {
		t.Errorf("stored row = %+v", rec)
	}
}

// TestMaxSubagentsEnv: the profile's max_subagents reaches claude as
// CLAUDE_CODE_MAX_CONCURRENT_SUBAGENTS on launch and on resume (default
// 10; negative = unset) without counting as a leaked Claude variable.
func TestMaxSubagentsEnv(t *testing.T) {
	e := newEnv(t)
	e.cfg.Profiles["capped"] = config.Profile{MaxSubagents: 3}
	e.cfg.Profiles["unset"] = config.Profile{MaxSubagents: -1}
	e.startDaemon()
	a := e.newSessionWith("capped", "capped")
	e.waitReady(a)
	b := e.newSessionWith("plain", "default")
	e.waitReady(b)
	c := e.newSessionWith("unset", "unset")
	e.waitReady(c)
	for id, want := range map[string]string{a: "3", b: "10", c: ""} {
		l := e.starts(id)
		if len(l) != 1 || l[0].MaxSubagents != want {
			t.Errorf("starts of %s = %+v, want maxSubagents %q", id[:8], l, want)
		}
	}

	// Resume (respawn-pane in place) keeps it.
	e.mustCall(rpc.MethodSessionShow, rpc.IDParams{ID: a}, nil)
	e.typeLine(a, "/fake exit 0")
	e.waitState("a exited", 5*time.Second, func(s rpc.Snapshot) bool {
		v, _ := view(s, a)
		return v.State == string(status.Exited) && v.Dead
	})
	e.mustCall(rpc.MethodSessionResume, rpc.IDParams{ID: a}, nil)
	e.waitReady(a)
	if l := e.starts(a); len(l) != 2 || l[1].MaxSubagents != "3" {
		t.Errorf("starts of a after resume = %+v", l)
	}
}

// TestSubagentLimit: the recorded value wins; a row from before v0.5 (0)
// asks the profile.
func TestSubagentLimit(t *testing.T) {
	cfg := config.Default()
	cfg.Profiles["capped"] = config.Profile{MaxSubagents: 4}
	d := &Daemon{cfg: cfg}
	for _, c := range []struct {
		rec  store.Session
		want int
	}{
		{store.Session{Profile: "capped", MaxSubagents: 7}, 7},
		{store.Session{Profile: "capped"}, 4},
		{store.Session{Profile: "default"}, config.DefaultMaxSubagents},
		{store.Session{Profile: "capped", MaxSubagents: -1}, -1},
	} {
		s := &session{rec: &c.rec}
		if got := d.subagentLimit(s); got != c.want {
			t.Errorf("subagentLimit(%+v) = %d, want %d", c.rec, got, c.want)
		}
		env := d.launchEnv(s)
		if _, set := env[EnvMaxSubagents]; set != (c.want > 0) {
			t.Errorf("launchEnv(%+v) = %v", c.rec, env)
		}
	}
	if got := envArgs(map[string]string{"B": "2", "A": "1"}); !slices.Equal(got, []string{"-e", "A=1", "-e", "B=2"}) {
		t.Errorf("envArgs = %q", got)
	}
}
