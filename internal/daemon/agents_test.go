package daemon

import (
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/hook"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/status"
)

// TestSnapshotAgentTeam: SubagentStart/Stop reach the snapshot as the
// session's agent team (running first, then finished with their result),
// internal agents never do, an earlier turn that ended more than
// status.RecentTTL ago is not shown, and the event log names each agent's role.
func TestSnapshotAgentTeam(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	a := e.newSession("a")
	e.waitReady(a)

	now := time.Now()
	ts := func(d time.Duration) int64 { return now.Add(d).UnixNano() }
	// An agent of an earlier turn that ended past the TTL is not shown.
	e.ingest(hook.Event{Event: hook.UserPromptSubmit, TS: ts(-5 * time.Minute), SID: a, PromptHead: "구조를 설명해"})
	e.ingest(hook.Event{Event: hook.SubagentStart, TS: ts(-4 * time.Minute), SID: a, AgentID: "old1", AgentType: "adhoc:explorer"})
	e.ingest(hook.Event{Event: hook.SubagentStop, TS: ts(-3 * time.Minute), SID: a, AgentID: "old1",
		AgentType: "adhoc:explorer", LastMessage: "mapped"})
	e.ingest(hook.Event{Event: hook.Stop, TS: ts(-status.RecentTTL - 10*time.Second), SID: a, LastMessage: "설명"})
	e.ingest(hook.Event{Event: hook.UserPromptSubmit, TS: ts(-125 * time.Second), SID: a, PromptHead: "이 기능 검토하고 구현해"})
	e.ingest(hook.Event{Event: hook.SubagentStart, TS: ts(-2 * time.Minute), SID: a, AgentID: "imp1", AgentType: "adhoc:implementer"})
	e.ingest(hook.Event{Event: hook.SubagentStart, TS: ts(-90 * time.Second), SID: a, AgentID: "rev1", AgentType: "adhoc:reviewer"})
	e.ingest(hook.Event{Event: hook.SubagentStop, TS: ts(-time.Second), SID: a, AgentID: "rev1", AgentType: "adhoc:reviewer",
		LastMessage: "PASS: " + strings.Repeat("근거 ", 200)})
	// Claude's internal agent: ignored.
	e.ingest(hook.Event{Event: hook.SubagentStop, TS: ts(0), SID: a, AgentID: "int1", LastMessage: "suggestion"})

	snap := e.waitState("team of two", 3*time.Second, func(s rpc.Snapshot) bool {
		v, ok := view(s, a)
		return ok && len(v.Agents) == 2 && v.Agents[1].State == rpc.AgentDone
	})
	v, _ := view(snap, a)
	if v.Subagents != 1 {
		t.Errorf("Subagents = %d, want 1 running", v.Subagents)
	}
	run, done := v.Agents[0], v.Agents[1]
	if run.ID != "imp1" || run.Type != "adhoc:implementer" || run.State != rpc.AgentRunning ||
		!run.Since.Equal(time.Unix(0, ts(-2*time.Minute))) || run.Summary != "" {
		t.Errorf("running agent = %+v", run)
	}
	if done.ID != "rev1" || done.State != rpc.AgentDone || !done.Since.Equal(time.Unix(0, ts(-time.Second))) ||
		!strings.HasPrefix(done.Summary, "PASS: 근거") || len(done.Summary) > status.MaxAgentMessage {
		t.Errorf("done agent = %+v (summary %d bytes)", done, len(done.Summary))
	}

	evs := e.events(a, 0)
	var details []string
	for _, ev := range evs {
		if ev.Kind == hook.SubagentStart || ev.Kind == hook.SubagentStop {
			details = append(details, ev.Kind+" "+ev.Detail)
		}
	}
	want := []string{ // in TS order
		"SubagentStart adhoc:explorer · old1",
		"SubagentStop adhoc:explorer · old1 · mapped",
		"SubagentStart adhoc:implementer · imp1",
		"SubagentStart adhoc:reviewer · rev1",
	}
	if len(details) != 5 || !slices.Equal(details[:4], want) || !strings.HasPrefix(details[4], "SubagentStop adhoc:reviewer · rev1 · PASS: 근거") {
		t.Errorf("subagent events:\n%s", strings.Join(details, "\n"))
	}

	// The turn ends: the implementer's stop is still in flight, so it shows
	// as done; the team then ages out with the TTL (not waited for here:
	// status.TestRecentAgesOut covers it).
	e.ingest(hook.Event{Event: hook.Stop, TS: ts(time.Second), SID: a, LastMessage: "끝"})
	snap = e.waitState("turn over", 3*time.Second, func(s rpc.Snapshot) bool {
		v, ok := view(s, a)
		// a is shown, so its Done turn is seen at once (Idle).
		return ok && v.State != string(status.Working) && len(v.Agents) == 2 && v.Agents[0].State == rpc.AgentDone
	})
	v, _ = view(snap, a)
	if v.Subagents != 0 || v.Agents[0].ID != "imp1" || v.Agents[1].ID != "rev1" {
		t.Errorf("after Stop: %+v", v.Agents)
	}
}

// TestAgentViews: the snapshot conversion keeps the team order and states.
func TestAgentViews(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	info := status.Info{
		Subagents: map[string]status.Subagent{"b": {ID: "b", Type: "adhoc:tester", Started: t0.Add(time.Second)},
			"a": {ID: "a", Type: "adhoc:planner", Started: t0}},
		Recent: []status.Subagent{{ID: "c", Type: "adhoc:reporter", Started: t0, Ended: t0.Add(5 * time.Second), LastMessage: "보고서 작성"}},
	}
	got := agentViews(info, t0.Add(10*time.Second))
	want := []rpc.AgentView{
		{ID: "a", Type: "adhoc:planner", State: rpc.AgentRunning, Since: t0},
		{ID: "b", Type: "adhoc:tester", State: rpc.AgentRunning, Since: t0.Add(time.Second)},
		{ID: "c", Type: "adhoc:reporter", State: rpc.AgentDone, Since: t0.Add(5 * time.Second), Summary: "보고서 작성"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("agentViews = %+v\nwant %+v", got, want)
	}
	if got := agentViews(info, t0.Add(5*time.Second+status.RecentTTL)); len(got) != 2 {
		t.Errorf("after the TTL: %+v", got)
	}
	if got := agentViews(status.Info{}, t0); got != nil {
		t.Errorf("no team: %+v, want nil (omitted from the snapshot)", got)
	}
}

// TestCrashEndsAgentTeam: a claude killed while its background agents run
// (pane died, no SessionEnd or Stop) shows its team as done, not as
// running agents that spin (and animate the sidebar) until a resume.
func TestCrashEndsAgentTeam(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	a := e.newSession("a")
	e.waitReady(a)
	now := time.Now()
	e.ingest(hook.Event{Event: hook.UserPromptSubmit, TS: now.UnixNano(), SID: a, PromptHead: "go"})
	e.ingest(hook.Event{Event: hook.SubagentStart, TS: now.Add(time.Millisecond).UnixNano(), SID: a, AgentID: "imp1", AgentType: "adhoc:implementer"})
	e.ingest(hook.Event{Event: hook.Stop, TS: now.Add(2 * time.Millisecond).UnixNano(), SID: a, BackgroundTasks: 1})
	e.waitState("an agent running", 3*time.Second, func(s rpc.Snapshot) bool {
		v, _ := view(s, a)
		return v.Subagents == 1
	})
	if err := syscall.Kill(e.paneOf(a).PID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	snap := e.waitState("a killed", 5*time.Second, func(s rpc.Snapshot) bool {
		v, _ := view(s, a)
		return v.State == string(status.Exited) && v.Detail == "signal 9"
	})
	v, _ := view(snap, a)
	if v.Subagents != 0 || len(v.Agents) != 1 || v.Agents[0].State != rpc.AgentDone {
		t.Errorf("team of the crashed session: subagents %d, agents %+v", v.Subagents, v.Agents)
	}
}
