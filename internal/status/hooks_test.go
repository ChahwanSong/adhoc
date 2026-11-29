package status

import (
	"bufio"
	"cmp"
	"encoding/json"
	"math/rand/v2"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/claude"
	"github.com/ChahwanSong/adhoc/internal/hook"
	"github.com/ChahwanSong/adhoc/internal/screen"
)

// ev builds a hook event at t0 + offset.
func ev(name string, offset time.Duration, mods ...func(*hook.Event)) hook.Event {
	e := hook.Event{Event: name, TS: t0.Add(offset).UnixNano()}
	for _, m := range mods {
		m(&e)
	}
	return e
}

func tool(name string) func(*hook.Event)   { return func(e *hook.Event) { e.ToolName = name } }
func notif(typ string) func(*hook.Event)   { return func(e *hook.Event) { e.NotificationType = typ } }
func lastMsg(msg string) func(*hook.Event) { return func(e *hook.Event) { e.LastMessage = msg } }
func bg(n int) func(*hook.Event)           { return func(e *hook.Event) { e.BackgroundTasks = n } }
func source(s string) func(*hook.Event)    { return func(e *hook.Event) { e.Source = s } }
func agent(id, typ string) func(*hook.Event) {
	return func(e *hook.Event) { e.AgentID, e.AgentType = id, typ }
}
func prompt(p string) func(*hook.Event) { return func(e *hook.Event) { e.PromptHead = p } }

var (
	sec  = time.Second
	at1s = t0.Add(sec)
)

func TestApplyHookMapping(t *testing.T) {
	sa := Subagent{ID: "a1", Type: "adhoc:researcher", Started: t0}
	agents := map[string]Subagent{"a1": sa}
	tests := []struct {
		name  string
		prev  Info
		ev    hook.Event
		shown bool
		want  Info
	}{
		{"prompt starts work",
			Info{State: Idle, Since: t0, Tool: "Bash"},
			ev(hook.UserPromptSubmit, sec, prompt("hi")), false,
			Info{State: Working, Since: at1s, HookAt: at1s, TurnAt: at1s}},
		{"automatic turn is working",
			Info{State: Done, Unread: true, Since: t0},
			ev(hook.UserPromptSubmit, sec, prompt(hook.TaskNotificationPrefix+"\n<task-id>x")), false,
			Info{State: Working, Unread: true, Since: at1s, HookAt: at1s}},
		{"pre tool use records tool",
			Info{State: Working, Since: t0},
			ev(hook.PreToolUse, sec, tool("Bash")), false,
			Info{State: Working, Since: t0, Tool: "Bash", HookAt: at1s}},
		{"post tool use after approval",
			Info{State: NeedsInput, Detail: "permission: Bash", Since: t0, Tool: "Bash"},
			ev(hook.PostToolUse, sec, tool("Bash")), false,
			Info{State: Working, Since: at1s, Tool: "Bash", HookAt: at1s}},
		{"post tool use failure is working",
			Info{State: Working, Since: t0, Tool: "Bash"},
			ev(hook.PostToolUseFailure, sec, tool("Bash"), func(e *hook.Event) { e.Error = "Exit code 1" }), false,
			Info{State: Working, Since: t0, Tool: "Bash", HookAt: at1s}},
		{"other tool finishing keeps permission prompt",
			Info{State: NeedsInput, Detail: "permission: Bash", Since: t0, Tool: "Bash"},
			ev(hook.PostToolUse, sec, tool("Read")), false,
			Info{State: NeedsInput, Detail: "permission: Bash", Since: t0, Tool: "Bash", HookAt: at1s}},
		{"permission request",
			Info{State: Working, Since: t0, Tool: "Bash"},
			ev(hook.PermissionRequest, sec, tool("Write")), false,
			Info{State: NeedsInput, Detail: "permission: Write", Since: at1s, Tool: "Write", HookAt: at1s}},
		{"permission prompt notification when working",
			Info{State: Working, Since: t0, Tool: "Bash"},
			ev(hook.Notification, sec, notif(hook.NotifyPermissionPrompt)), false,
			Info{State: NeedsInput, Detail: "permission: Bash", Since: at1s, Tool: "Bash", HookAt: at1s}},
		{"permission prompt notification keeps existing needs input",
			Info{State: NeedsInput, Detail: "permission: Write", Since: t0, Tool: "Write"},
			ev(hook.Notification, sec, notif(hook.NotifyPermissionPrompt)), false,
			Info{State: NeedsInput, Detail: "permission: Write", Since: t0, Tool: "Write", HookAt: at1s}},
		{"idle prompt",
			Info{State: Working, Since: t0},
			ev(hook.Notification, sec, notif(hook.NotifyIdlePrompt)), false,
			Info{State: Idle, Since: at1s, HookAt: at1s}},
		{"idle prompt keeps unread done",
			Info{State: Done, Unread: true, Since: t0},
			ev(hook.Notification, sec, notif(hook.NotifyIdlePrompt)), false,
			Info{State: Done, Unread: true, Since: t0, HookAt: at1s}},
		{"idle prompt keeps error",
			Info{State: Error, Detail: "model_not_found", Since: t0},
			ev(hook.Notification, sec, notif(hook.NotifyIdlePrompt)), false,
			Info{State: Error, Detail: "model_not_found", Since: t0, HookAt: at1s}},
		{"idle prompt keeps background work",
			Info{State: Working, Detail: DetailBackground, Since: t0},
			ev(hook.Notification, sec, notif(hook.NotifyIdlePrompt)), false,
			Info{State: Working, Detail: DetailBackground, Since: t0, HookAt: at1s}},
		{"other notification ignored",
			Info{State: Working, Since: t0, HookAt: t0},
			ev(hook.Notification, sec, notif("auth_success")), false,
			Info{State: Working, Since: t0, HookAt: t0}},
		{"stop not shown is unread done",
			Info{State: Working, Since: t0, Tool: "Bash", Subagents: agents},
			ev(hook.Stop, sec, lastMsg("끝났습니다")), false,
			Info{State: Done, Unread: true, Since: at1s, Tool: "Bash", LastMessage: "끝났습니다", HookAt: at1s,
				Recent: []Subagent{{ID: "a1", Type: "adhoc:researcher", Started: t0, Ended: at1s, Held: at1s}}}},
		{"stop shown is read done",
			Info{State: Working, Since: t0},
			ev(hook.Stop, sec, lastMsg("ok")), true,
			Info{State: Done, Since: at1s, LastMessage: "ok", HookAt: at1s}},
		{"stop without message keeps last message",
			Info{State: Working, Since: t0, LastMessage: "earlier"},
			ev(hook.Stop, sec), false,
			Info{State: Done, Unread: true, Since: at1s, LastMessage: "earlier", HookAt: at1s}},
		{"stop with background tasks",
			Info{State: Working, Since: t0, Subagents: agents},
			ev(hook.Stop, sec, bg(1), lastMsg("launched")), false,
			Info{State: Working, Detail: DetailBackground, Since: t0, Subagents: agents, LastMessage: "launched", HookAt: at1s}},
		{"stop failure",
			Info{State: Working, Since: t0},
			ev(hook.StopFailure, sec, lastMsg("There's an issue"), func(e *hook.Event) { e.Error = "model_not_found" }), false,
			Info{State: Error, Detail: "model_not_found", Since: at1s, LastMessage: "There's an issue", HookAt: at1s}},
		{"session start",
			Info{State: Starting, Since: t0},
			ev(hook.SessionStart, sec, source(hook.SourceStartup)), false,
			Info{State: Idle, Since: at1s, HookAt: at1s, ConvAt: at1s}},
		{"session start after clear resets agents and tool",
			Info{State: Exited, Detail: "clear", Since: t0, Tool: "Bash", Subagents: agents, LastMessage: "m"},
			ev(hook.SessionStart, sec, source(hook.SourceClear)), false,
			Info{State: Idle, Since: at1s, LastMessage: "m", HookAt: at1s, ConvAt: at1s}},
		{"session start after compact keeps agents",
			Info{State: Working, Detail: DetailCompacting, Since: t0, Tool: "Bash", Subagents: agents},
			ev(hook.SessionStart, sec, source(hook.SourceCompact)), false,
			Info{State: Idle, Since: at1s, Tool: "Bash", Subagents: agents, HookAt: at1s}},
		{"session end",
			Info{State: Idle, Since: t0, Subagents: agents},
			ev(hook.SessionEnd, sec, func(e *hook.Event) { e.Reason = "prompt_input_exit" }), false,
			Info{State: Exited, Detail: "prompt_input_exit", Since: at1s, HookAt: at1s, ConvAt: at1s}},
		{"pre compact",
			Info{State: Idle, Since: t0},
			ev(hook.PreCompact, sec), false,
			Info{State: Working, Detail: DetailCompacting, Since: at1s, HookAt: at1s}},
		{"post compact ignored",
			Info{State: Idle, Since: t0, HookAt: t0},
			ev(hook.PostCompact, sec), false,
			Info{State: Idle, Since: t0, HookAt: t0}},
		{"subagent start",
			Info{State: Working, Since: t0, HookAt: t0},
			ev(hook.SubagentStart, sec, agent("a2", "adhoc:reviewer")), false,
			Info{State: Working, Since: t0, HookAt: t0, Subagents: map[string]Subagent{
				"a2": {ID: "a2", Type: "adhoc:reviewer", Started: at1s}}}},
		{"subagent stop",
			Info{State: Working, Since: t0, Subagents: agents},
			ev(hook.SubagentStop, sec, agent("a1", "adhoc:researcher"), lastMsg("found it")), false,
			Info{State: Working, Since: t0, Recent: []Subagent{
				{ID: "a1", Type: "adhoc:researcher", Started: t0, Ended: at1s, LastMessage: "found it"}}}},
		{"internal subagent start ignored",
			Info{State: Working, Since: t0},
			ev(hook.SubagentStart, sec, agent("x", "")), false,
			Info{State: Working, Since: t0}},
		{"unknown event ignored",
			Info{State: Working, Since: t0},
			ev("MessageDisplay", sec), false,
			Info{State: Working, Since: t0}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ApplyHook(tc.prev, tc.ev, tc.shown); !got.Equal(tc.want) {
				t.Fatalf("ApplyHook(%+v, %+v, %v)\n got %+v\nwant %+v", tc.prev, tc.ev, tc.shown, got, tc.want)
			}
		})
	}
}

func TestApplyHookDoesNotMutatePrevSubagents(t *testing.T) {
	agents := map[string]Subagent{"a1": {ID: "a1", Type: "adhoc:r", Started: t0}}
	prev := Info{State: Working, Subagents: agents}
	ApplyHook(prev, ev(hook.SubagentStart, sec, agent("a2", "adhoc:r")), false)
	ApplyHook(prev, ev(hook.SubagentStop, sec, agent("a1", "adhoc:r")), false)
	ApplyHook(prev, ev(hook.Stop, sec), false)
	if len(agents) != 1 || agents["a1"].ID != "a1" {
		t.Fatalf("prev.Subagents modified: %+v", agents)
	}
}

// Review focus 2: background subagents keep running after Stop; the session
// stays Working (background) and only becomes Done when truly idle.
func TestApplyHookStopWithBackgroundTasks(t *testing.T) {
	info := Info{State: Idle, Since: t0}
	steps := []struct {
		ev        hook.Event
		state     State
		detail    string
		subagents int
	}{
		{ev(hook.UserPromptSubmit, 1*sec, prompt("research it")), Working, "", 0},
		{ev(hook.PreToolUse, 2*sec, tool("Agent")), Working, "", 0},
		{ev(hook.SubagentStart, 3*sec, agent("r1", "adhoc:researcher")), Working, "", 1},
		{ev(hook.PostToolUse, 3*sec, tool("Agent")), Working, "", 1},
		{ev(hook.Stop, 4*sec, bg(1), lastMsg("launched the researcher")), Working, DetailBackground, 1},
		// Claude idles at the prompt while the agent works.
		{ev(hook.Notification, 64*sec, notif(hook.NotifyIdlePrompt)), Working, DetailBackground, 1},
		{ev(hook.SubagentStop, 70*sec, agent("r1", "adhoc:researcher"), bg(1)), Working, DetailBackground, 0},
		{ev(hook.UserPromptSubmit, 71*sec, prompt(hook.TaskNotificationPrefix+"\n<task-id>r1")), Working, "", 0},
		{ev(hook.Stop, 75*sec, lastMsg("all done")), Done, "", 0},
	}
	for i, s := range steps {
		info = ApplyHook(info, s.ev, false)
		if info.State != s.state || info.Detail != s.detail || len(info.Subagents) != s.subagents {
			t.Fatalf("step %d (%s): got %s/%q/%d agents, want %s/%q/%d",
				i, s.ev.Event, info.State, info.Detail, len(info.Subagents), s.state, s.detail, s.subagents)
		}
		if i < len(steps)-1 && info.Attention() {
			t.Fatalf("step %d (%s): needs attention before the work is done: %+v", i, s.ev.Event, info)
		}
		if s.detail == DetailBackground {
			// A settled sessions-json "idle" must not end background work.
			ps := &claude.ProcStatus{Status: "idle", UpdatedAt: s.ev.Time().Add(10 * time.Millisecond)}
			if m := Merge(info, info.HookAt, ps, nil, s.ev.Time().Add(30*sec)); m.State != Working || m.Attention() {
				t.Fatalf("step %d: Merge with idle proc = %+v, want Working background", i, m)
			}
		}
	}
	if !info.Unread || info.LastMessage != "all done" || !info.Attention() {
		t.Fatalf("final = %+v, want unread Done with last message", info)
	}
}

func TestApplyHookIgnoresInternalSubagentStop(t *testing.T) {
	agents := map[string]Subagent{"a1": {ID: "a1", Type: "adhoc:researcher", Started: t0}}
	for _, prev := range []Info{
		{State: Done, Unread: true, Since: t0, LastMessage: "done", HookAt: t0},
		{State: Working, Detail: DetailBackground, Since: t0, Subagents: agents, HookAt: t0},
	} {
		// Internal agents (prompt suggestions, /compact summarizer) report
		// after Stop with agent_type "" and no SubagentStart.
		for _, id := range []string{"a99016a7964420baa", "a1"} {
			e := ev(hook.SubagentStop, 2*sec, agent(id, ""), lastMsg("show me the subagent results"))
			if got := ApplyHook(prev, e, false); !got.Equal(prev) {
				t.Errorf("ApplyHook(%+v, internal SubagentStop %s) = %+v, want unchanged", prev, id, got)
			}
		}
	}
}

// Review focus 5: async hooks finish out of order. Replaying sorts by TS,
// and a late event applied live does not undo newer state.
func TestApplyHookOutOfOrder(t *testing.T) {
	ordered := []hook.Event{
		ev(hook.SessionStart, 0, source(hook.SourceStartup)),
		ev(hook.UserPromptSubmit, 1*sec, prompt("go")),
		ev(hook.PreToolUse, 2*sec, tool("Agent")),
		ev(hook.SubagentStart, 2*sec+33*time.Millisecond, agent("r1", "adhoc:researcher")),
		ev(hook.PostToolUse, 2*sec+34*time.Millisecond, tool("Agent")),
		ev(hook.PreToolUse, 3*sec, tool("Bash")),
		ev(hook.PostToolUse, 5*sec, tool("Bash")),
		ev(hook.SubagentStop, 6*sec, agent("r1", "adhoc:researcher")),
		ev(hook.Stop, 7*sec, lastMsg("finished")),
		ev(hook.SubagentStop, 9*sec, agent("int", "")),
	}
	want := Info{}
	for _, e := range ordered {
		want = ApplyHook(want, e, false)
	}
	if want.State != Done || len(want.Subagents) != 0 || want.LastMessage != "finished" || want.Tool != "Bash" {
		t.Fatalf("ordered replay = %+v", want)
	}

	rng := rand.New(rand.NewPCG(1, 2))
	for i := range 50 {
		shuffled := slices.Clone(ordered)
		rng.Shuffle(len(shuffled), func(a, b int) { shuffled[a], shuffled[b] = shuffled[b], shuffled[a] })
		before := slices.Clone(shuffled)
		if got := ReplayHooks(Info{}, shuffled, false); !got.Equal(want) {
			t.Fatalf("shuffle %d: ReplayHooks = %+v, want %+v", i, got, want)
		}
		if !reflect.DeepEqual(before, shuffled) {
			t.Fatalf("shuffle %d: ReplayHooks modified its input", i)
		}
	}

	// Live arrival order with late events, as seen in the plugin spike:
	// PostToolUse(Agent) lands before the SubagentStart spawned 1 ms
	// earlier, and a PostToolUse lands only after the Stop.
	live := []hook.Event{
		ordered[0], ordered[1], ordered[2],
		ordered[4], ordered[3], // PostToolUse(Agent) before SubagentStart
		ordered[5], ordered[7], ordered[8],
		ordered[6], // stale PostToolUse(Bash) after Stop
		ordered[9],
	}
	got := Info{}
	for _, e := range live {
		got = ApplyHook(got, e, false)
	}
	if !got.Equal(want) {
		t.Fatalf("live out-of-order = %+v, want %+v", got, want)
	}

	// A SubagentStart that only arrives after the turn finished is stale:
	// the agent already ended, so it must not linger in the set.
	late := ApplyHook(want, ev(hook.SubagentStart, 4*sec, agent("r2", "adhoc:reviewer")), false)
	if len(late.Subagents) != 0 {
		t.Fatalf("stale SubagentStart after Stop added an agent: %+v", late.Subagents)
	}
	// Equal TS is not late.
	same := ApplyHook(want, ev(hook.UserPromptSubmit, 7*sec), false)
	if same.State != Working {
		t.Fatalf("event at HookAt not applied: %+v", same)
	}
}

func TestReplayHooksStableForEqualTS(t *testing.T) {
	evs := []hook.Event{
		ev(hook.Stop, sec, lastMsg("first")),
		ev(hook.Stop, sec, lastMsg("second")),
	}
	if got := ReplayHooks(Info{State: Working}, evs, false); got.LastMessage != "second" {
		t.Fatalf("LastMessage = %q, want the later of two equal-TS events", got.LastMessage)
	}
}

// fixtureLine is one line of testdata/fixtures/plugin/events.redacted.jsonl
// (written by the spike's log-hook.sh, not by adhoc hook).
type fixtureLine struct {
	Event string          `json:"event"`
	TS    json.Number     `json:"ts"` // Unix seconds with a fraction
	Stdin json.RawMessage `json:"stdin"`
	Env   struct {
		SID  string `json:"ADHOC_SID"`
		Pane string `json:"TMUX_PANE"`
	} `json:"env"`
}

type fixtureStdin struct {
	SessionID        string            `json:"session_id"`
	ToolName         string            `json:"tool_name"`
	NotificationType string            `json:"notification_type"`
	AgentID          string            `json:"agent_id"`
	AgentType        string            `json:"agent_type"`
	LastMessage      string            `json:"last_assistant_message"`
	Prompt           string            `json:"prompt"`
	Reason           string            `json:"reason"`
	Source           string            `json:"source"`
	Error            string            `json:"error"`
	BackgroundTasks  []json.RawMessage `json:"background_tasks"`
}

// unixNanos parses "1795876578.155719214" exactly.
func unixNanos(t *testing.T, s string) int64 {
	t.Helper()
	whole, frac, _ := strings.Cut(s, ".")
	secs, err := strconv.ParseInt(whole, 10, 64)
	if err != nil {
		t.Fatalf("ts %q: %v", s, err)
	}
	frac = (frac + "000000000")[:9]
	ns, err := strconv.ParseInt(frac, 10, 64)
	if err != nil {
		t.Fatalf("ts %q: %v", s, err)
	}
	return secs*1e9 + ns
}

// loadFixtureEvents converts the spike log into hook.Events in file
// (arrival) order. The logged event label plays the role of the
// `adhoc hook <Event>` argument, so the spike's extra labels
// (MessageDisplay, SettingsStop, AsyncUPS, ...) are unknown events.
func loadFixtureEvents(t *testing.T) []hook.Event {
	t.Helper()
	f, err := os.Open("../../testdata/fixtures/plugin/events.redacted.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []hook.Event
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var l fixtureLine
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			t.Fatalf("fixture line %d: %v", len(out)+1, err)
		}
		var in fixtureStdin
		_ = json.Unmarshal(l.Stdin, &in) // non-JSON stdin stays empty
		head := in.Prompt
		if len(head) > hook.MaxPromptHead {
			head = head[:hook.MaxPromptHead]
		}
		out = append(out, hook.Event{
			Event: l.Event, TS: unixNanos(t, l.TS.String()), SID: l.Env.SID, Pane: l.Env.Pane,
			SessionID: in.SessionID, ToolName: in.ToolName, NotificationType: in.NotificationType,
			AgentID: in.AgentID, AgentType: in.AgentType, LastMessage: in.LastMessage,
			PromptHead: head, Reason: in.Reason, Source: in.Source, Error: in.Error,
			BackgroundTasks: len(in.BackgroundTasks),
		})
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if len(out) != 121 {
		t.Fatalf("fixture has %d events, want 121", len(out))
	}
	return out
}

func TestReplayFixtureSession(t *testing.T) {
	all := loadFixtureEvents(t)
	bySID := map[string][]hook.Event{}
	var sids []string
	for _, e := range all {
		if _, ok := bySID[e.SID]; !ok {
			sids = append(sids, e.SID)
		}
		bySID[e.SID] = append(bySID[e.SID], e)
	}

	wantEnd := map[string]string{
		"spike-main": "prompt_input_exit", "spike-run2": "other", "spike-run3": "prompt_input_exit",
		"spike-run4": "prompt_input_exit", "spike-run5": "prompt_input_exit",
	}
	if len(sids) != len(wantEnd) {
		t.Fatalf("fixture sessions = %v", sids)
	}
	for _, sid := range sids {
		evs := bySID[sid]
		start := Info{State: Starting, Since: evs[0].Time()}
		final := ReplayHooks(start, evs, false)
		if final.State != Exited || final.Detail != wantEnd[sid] || len(final.Subagents) != 0 {
			t.Errorf("%s: final = %s/%q with %d subagents, want exited/%q with none",
				sid, final.State, final.Detail, len(final.Subagents), wantEnd[sid])
		}
		// Applying in arrival order must reach the same state.
		live := start
		for _, e := range evs {
			live = ApplyHook(live, e, false)
		}
		if !live.Equal(final) {
			t.Errorf("%s: arrival-order replay = %+v, want %+v", sid, live, final)
		}
	}

	// The main session, step by step in TS order.
	sorted := slices.Clone(bySID["spike-main"])
	slices.SortStableFunc(sorted, func(a, b hook.Event) int { return cmp.Compare(a.TS, b.TS) })
	info := Info{State: Starting}
	var states []State
	maxAgents := 0
	sawDone := false
	for _, e := range sorted {
		info = ApplyHook(info, e, false)
		if n := len(states); n == 0 || states[n-1] != info.State {
			states = append(states, info.State)
		}
		maxAgents = max(maxAgents, len(info.Subagents))
		if info.State == Done && info.LastMessage == "Hi! What can I help you with today?\n\nZEBRA" {
			sawDone = info.Unread && info.Attention()
		}
	}
	wantStates := []State{
		Idle,          // SessionStart
		Working, Done, // Say hi.
		Working, Done, // two background subagents launched
		Working, Done, // <task-notification> turns
		Working, NeedsInput, // touch x.txt: permission prompt
		Working, Done, // approved
		Working, NeedsInput, // touch y.txt: denied with Esc (no hook)
		Working, Done, // /adhoc-spike:ping
		Working, Done, // Say ok.
		Working, Done, Exited, // echo hello, /exit
	}
	if !slices.Equal(states, wantStates) {
		t.Errorf("spike-main states\n got %v\nwant %v", states, wantStates)
	}
	if maxAgents != 2 {
		t.Errorf("spike-main peak subagents = %d, want 2", maxAgents)
	}
	if !sawDone {
		t.Error("spike-main never reached an unread Done with the first reply")
	}

	// The failed-model session passes through Error.
	run4 := Info{State: Starting}
	sawError := false
	for _, e := range bySID["spike-run4"] {
		run4 = ApplyHook(run4, e, false)
		if run4.State == Error {
			sawError = run4.Detail == "model_not_found" && strings.HasPrefix(run4.LastMessage, "There's an issue")
		}
	}
	if !sawError {
		t.Error("spike-run4 never reached Error model_not_found")
	}

	// The whole file as one stream also ends Exited with no subagents.
	if got := ReplayHooks(Info{}, all, false); got.State != Exited || len(got.Subagents) != 0 {
		t.Errorf("whole fixture replay = %+v", got)
	}
}

// Review focus 1: permission denied with Esc fires no hook; the sessions
// json (or the screen) must take the session out of NeedsInput.
func TestMergeEscDenyFallsBackToProc(t *testing.T) {
	perm := ApplyHook(Info{State: Working, Since: t0, HookAt: t0}, ev(hook.PermissionRequest, sec, tool("Bash")), false)
	if perm.State != NeedsInput {
		t.Fatalf("setup: %+v", perm)
	}
	hookTS := perm.HookAt
	waiting := &claude.ProcStatus{Status: "waiting", WaitingFor: "permission prompt", UpdatedAt: hookTS.Add(15 * time.Millisecond)}

	// While the prompt is open the proc file agrees; the hook detail stays.
	if got := Merge(perm, hookTS, waiting, nil, hookTS.Add(5*sec)); got.State != NeedsInput || got.Detail != "permission: Bash" {
		t.Fatalf("waiting: %+v", got)
	}

	// User presses Esc 4 s later: the file goes idle, no hook fires.
	denyAt := hookTS.Add(4 * sec)
	idle := &claude.ProcStatus{Status: "idle", UpdatedAt: denyAt}
	got := Merge(perm, hookTS, idle, nil, denyAt.Add(20*time.Millisecond))
	if got.State != Idle || got.Detail != "" || !got.Since.Equal(denyAt) || !got.ProcAt.Equal(denyAt) {
		t.Fatalf("Esc deny: Merge = %+v, want Idle since %v", got, denyAt)
	}
	if got.Tool != "Bash" || !got.HookAt.Equal(hookTS) {
		t.Fatalf("Merge dropped hook fields: %+v", got)
	}
	// Idempotent when fed back in.
	if again := Merge(got, hookTS, idle, nil, denyAt.Add(3*sec)); !again.Equal(got) {
		t.Fatalf("Merge not idempotent: %+v then %+v", got, again)
	}

	// A quick Esc (< SourceGrace after the hook) is applied once it has
	// stood for SourceGrace.
	quick := &claude.ProcStatus{Status: "idle", UpdatedAt: hookTS.Add(500 * time.Millisecond)}
	if got := Merge(perm, hookTS, quick, nil, hookTS.Add(600*time.Millisecond)); got.State != NeedsInput {
		t.Fatalf("quick Esc before grace: %+v, want still NeedsInput", got)
	}
	if got := Merge(perm, hookTS, quick, nil, hookTS.Add(2100*time.Millisecond)); got.State != Idle {
		t.Fatalf("quick Esc after grace: %+v, want Idle", got)
	}

	// An idle file older than the hook says nothing about the prompt.
	stale := &claude.ProcStatus{Status: "idle", UpdatedAt: hookTS.Add(-sec)}
	if got := Merge(perm, hookTS, stale, nil, hookTS.Add(10*sec)); got.State != NeedsInput {
		t.Fatalf("stale idle: %+v, want NeedsInput", got)
	}

	// Without a sessions file the screen fallback does the same.
	scr := &screen.Match{Kind: screen.KindInterrupted, Text: "⎿  Interrupted · What should Claude do instead?"}
	now := hookTS.Add(4 * sec)
	if got := Merge(perm, hookTS, nil, scr, now); got.State != Idle || !got.ScreenAt.Equal(now) {
		t.Fatalf("screen interrupted: %+v, want Idle", got)
	}
	if got := Merge(perm, hookTS, nil, scr, hookTS.Add(sec)); got.State != NeedsInput {
		t.Fatalf("screen interrupted within grace: %+v, want NeedsInput", got)
	}
}

func TestMergeTrustScreenWhenNoProc(t *testing.T) {
	start := Info{State: Starting, Since: t0}
	trust := &screen.Match{Kind: screen.KindTrust, Text: "Yes, I trust this folder"}
	got := Merge(start, time.Time{}, nil, trust, at1s)
	if got.State != NeedsInput || got.Detail != screen.KindTrust || !got.Since.Equal(at1s) || !got.Attention() {
		t.Fatalf("trust: Merge = %+v, want NeedsInput trust", got)
	}

	// The auto mode nudge is surfaced the same way, even over a hook state.
	idle := Info{State: Idle, Since: t0, HookAt: t0}
	dialog := &screen.Match{Kind: screen.KindDialog, Text: "auto mode"}
	if got := Merge(idle, t0, nil, dialog, t0.Add(5*sec)); got.State != NeedsInput || got.Detail != screen.KindDialog {
		t.Fatalf("dialog: %+v", got)
	}

	// With a live sessions file the screen is not consulted.
	ps := &claude.ProcStatus{Status: "idle", UpdatedAt: t0.Add(-sec)}
	if got := Merge(start, time.Time{}, ps, trust, at1s); got.State == NeedsInput {
		t.Fatalf("trust screen used despite proc: %+v", got)
	}
	// A dead pane keeps showing its last screen.
	exited := Info{State: Exited, Detail: "exit 1", Since: t0}
	if got := Merge(exited, time.Time{}, nil, trust, at1s); got.State != Exited {
		t.Fatalf("exited: %+v", got)
	}
}

func TestMergeTable(t *testing.T) {
	hookTS := t0
	working := Info{State: Working, Since: t0, HookAt: t0, Tool: "Bash"}
	done := Info{State: Done, Unread: true, Since: t0, HookAt: t0}
	needs := Info{State: NeedsInput, Detail: "permission: Bash", Since: t0, HookAt: t0, Tool: "Bash"}
	proc := func(status, waitingFor string, after time.Duration) *claude.ProcStatus {
		return &claude.ProcStatus{Status: status, WaitingFor: waitingFor, UpdatedAt: t0.Add(after)}
	}
	scr := func(kind string) *screen.Match { return &screen.Match{Kind: kind} }
	tests := []struct {
		name   string
		in     Info
		proc   *claude.ProcStatus
		scr    *screen.Match
		now    time.Duration
		state  State
		detail string
		unread bool
	}{
		{"no sources", working, nil, nil, 10 * sec, Working, "", false},
		{"busy after approval", needs, proc("busy", "", 3*sec), nil, 3 * sec, Working, "", false},
		{"busy keeps working detail", Info{State: Working, Detail: DetailCompacting, HookAt: t0}, proc("busy", "", sec), nil, sec, Working, DetailCompacting, false},
		{"busy older than hook", done, proc("busy", "", -sec), nil, sec, Done, "", true},
		{"waiting for question", working, proc("waiting", "input needed", 50*time.Millisecond), nil, sec, NeedsInput, "input needed", false},
		{"waiting keeps hook detail", needs, proc("waiting", "permission prompt", 10*time.Millisecond), nil, sec, NeedsInput, "permission: Bash", false},
		{"idle keeps unread done", done, proc("idle", "", 30*sec), nil, 40 * sec, Done, "", true},
		{"idle keeps error", Info{State: Error, Detail: "x", HookAt: t0}, proc("idle", "", sec), nil, 9 * sec, Error, "x", false},
		{"idle before grace keeps working", working, proc("idle", "", 10*sec), nil, 10*sec + 100*time.Millisecond, Working, "", false},
		{"settled idle ends turn without stop", working, proc("idle", "", 10*sec), nil, 12 * sec, Done, "", true},
		{"idle revives exited", Info{State: Exited, Detail: "clear", HookAt: t0}, proc("idle", "", sec), nil, sec, Idle, "", false},
		{"idle after starting", Info{State: Starting}, proc("idle", "", sec), nil, sec, Idle, "", false},
		{"unknown proc status", working, proc("compacting", "", sec), nil, 9 * sec, Working, "", false},
		{"screen permission when no proc", working, nil, scr(screen.KindPermission), 5 * sec, NeedsInput, screen.KindPermission, false},
		{"screen question keeps hook needs input", needs, nil, scr(screen.KindQuestion), 5 * sec, NeedsInput, "permission: Bash", false},
		{"screen busy over idle", Info{State: Idle, HookAt: t0}, nil, scr(screen.KindBusy), 5 * sec, Working, "", false},
		{"screen busy within grace", Info{State: Idle, HookAt: t0}, nil, scr(screen.KindBusy), sec, Idle, "", false},
		{"screen interrupted ignored when working", working, nil, scr(screen.KindInterrupted), 5 * sec, Working, "", false},
		{"screen ignored with proc", working, proc("busy", "", -sec), scr(screen.KindPermission), 5 * sec, Working, "", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Merge(tc.in, hookTS, tc.proc, tc.scr, t0.Add(tc.now))
			if got.State != tc.state || got.Detail != tc.detail || got.Unread != tc.unread {
				t.Fatalf("Merge = %s/%q unread=%v, want %s/%q unread=%v (%+v)",
					got.State, got.Detail, got.Unread, tc.state, tc.detail, tc.unread, got)
			}
			if got.Tool != tc.in.Tool || !got.HookAt.Equal(tc.in.HookAt) {
				t.Fatalf("Merge changed hook fields: %+v", got)
			}
			if tc.proc != nil && !got.ProcAt.Equal(tc.proc.UpdatedAt) {
				t.Fatalf("ProcAt = %v, want %v", got.ProcAt, tc.proc.UpdatedAt)
			}
			if again := Merge(got, hookTS, tc.proc, tc.scr, t0.Add(tc.now)); !again.Equal(got) {
				t.Fatalf("not idempotent: %+v then %+v", got, again)
			}
		})
	}
}
