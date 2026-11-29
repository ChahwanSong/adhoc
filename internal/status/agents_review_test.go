package status

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/hook"
)

// TestDeathEndsRunningAgents: a claude that crashes (pane died, no Stop or
// SessionEnd) ends its turn; its agents must not stay running for ever.
func TestDeathEndsRunningAgents(t *testing.T) {
	info := apply(Info{State: Idle},
		ev(hook.UserPromptSubmit, 0, prompt("go")),
		ev(hook.SubagentStart, sec, agent("imp1", "adhoc:implementer")),
		ev(hook.Stop, 2*sec, bg(1)),
	)
	died := t0.Add(5 * sec)
	info = ApplyDeath(info, 0, 9, died)
	if info.State != Exited || len(info.Subagents) != 0 {
		t.Fatalf("after the death: %s, running %+v", info.State, info.Subagents)
	}
	team := info.Team(died.Add(sec))
	if len(team) != 1 || team[0].Running() || !team[0].Ended.Equal(died) {
		t.Fatalf("team after the death = %+v", team)
	}
	if got := info.Team(died.Add(time.Hour)); got != nil {
		t.Errorf("an hour after the death: team = %+v, want none", got)
	}
}

// TestSubagentResumeShowsRunning: an agent continued with SendMessage
// fires SubagentStart again with its agent id after its SubagentStop; it
// runs again. A start older than the stop is still a reordered pair.
func TestSubagentResumeShowsRunning(t *testing.T) {
	info := apply(Info{State: Idle},
		ev(hook.UserPromptSubmit, 0, prompt("go")),
		ev(hook.SubagentStart, sec, agent("x", "adhoc:implementer")),
		ev(hook.SubagentStop, 5*sec, agent("x", "adhoc:implementer"), lastMsg("done")),
		ev(hook.SubagentStart, 25*sec, agent("x", "adhoc:implementer")),
	)
	team := info.Team(t0.Add(26 * sec))
	if len(info.Subagents) != 1 || len(team) != 1 || !team[0].Running() || !team[0].Started.Equal(t0.Add(25*sec)) {
		t.Fatalf("resumed agent: running %d, team %+v", len(info.Subagents), team)
	}
	info = apply(info, ev(hook.SubagentStop, 40*sec, agent("x", "adhoc:implementer"), lastMsg("fixed")))
	if team := info.Team(t0.Add(41 * sec)); len(info.Subagents) != 0 || len(team) != 1 || team[0].LastMessage != "fixed" {
		t.Fatalf("after the second stop: %+v", team)
	}
	// Reordered: the stop (at 50 s) lands before its start (at 45 s).
	info = apply(info,
		ev(hook.SubagentStop, 50*sec, agent("y", "adhoc:tester")),
		ev(hook.SubagentStart, 45*sec, agent("y", "adhoc:tester")),
	)
	if len(info.Subagents) != 0 {
		t.Errorf("reordered start pinned a running agent: %+v", info.Subagents)
	}
}

// TestLateStopAfterClear: the async SubagentStop of the previous
// conversation's agent lands after /clear; it stays out of the new team.
func TestLateStopAfterClear(t *testing.T) {
	info := apply(Info{State: Idle},
		ev(hook.UserPromptSubmit, 0, prompt("go")),
		ev(hook.SubagentStart, sec, agent("x", "adhoc:explorer")),
		ev(hook.SessionStart, 3*sec, source(hook.SourceClear)),
		ev(hook.SubagentStop, 2*sec, agent("x", "adhoc:explorer"), lastMsg("old")),
		ev(hook.SubagentStart, 2500*time.Millisecond, agent("z", "adhoc:explorer")),
	)
	if got := info.Team(t0.Add(4 * sec)); got != nil {
		t.Fatalf("team after /clear = %+v, want none", got)
	}
	// The new conversation's agents are shown.
	info = apply(info, ev(hook.UserPromptSubmit, 5*sec, prompt("again")), ev(hook.SubagentStart, 6*sec, agent("n", "adhoc:explorer")))
	if got := teamIDs(info, t0.Add(7*sec)); !slices.Equal(got, []string{"n"}) {
		t.Errorf("new conversation's team = %v", got)
	}
}

// TestEvictedStopPhantom (review focus 4): more agents than the team shows
// stop between a stop and its reordered start; the start must still find
// the stop.
func TestEvictedStopPhantom(t *testing.T) {
	info := apply(Info{State: Idle}, ev(hook.UserPromptSubmit, 0, prompt("go")))
	info = apply(info, ev(hook.SubagentStop, 10*sec, agent("x", "adhoc:explorer")))
	for i := range 2 * MaxRecent {
		info = apply(info, ev(hook.SubagentStop, 10*sec+time.Duration(i+1)*time.Millisecond, agent(fmt.Sprintf("o%d", i), "adhoc:explorer")))
	}
	info = apply(info, ev(hook.SubagentStart, 9*sec, agent("x", "adhoc:explorer")))
	if len(info.Subagents) != 0 {
		t.Fatalf("late start after the stop left a phantom running agent: %+v", info.Subagents)
	}
}

// TestTurnTeamStays: the agents that finished in the running turn stay in
// the team until the turn ends (however long ago they finished), then for
// RecentTTL; an earlier turn's agents age out with RecentTTL as before.
func TestTurnTeamStays(t *testing.T) {
	info := apply(Info{State: Idle},
		ev(hook.UserPromptSubmit, 0, prompt("first")),
		ev(hook.SubagentStart, sec, agent("old", "adhoc:explorer")),
		ev(hook.SubagentStop, 2*sec, agent("old", "adhoc:explorer")),
		ev(hook.Stop, 3*sec),
		ev(hook.UserPromptSubmit, 10*time.Minute, prompt("second")),
		ev(hook.SubagentStart, 10*time.Minute+sec, agent("imp", "adhoc:implementer")),
		ev(hook.SubagentStop, 11*time.Minute, agent("imp", "adhoc:implementer"), lastMsg("fixed")),
		ev(hook.SubagentStart, 11*time.Minute+sec, agent("rev", "adhoc:reviewer")),
	)
	// Three minutes after the implementer finished, the turn still runs.
	if got := teamIDs(info, t0.Add(14*time.Minute)); !slices.Equal(got, []string{"rev", "imp"}) {
		t.Fatalf("mid-turn team = %v, want [rev imp]", got)
	}
	end := t0.Add(15 * time.Minute)
	info = apply(info, ev(hook.SubagentStop, 15*time.Minute-sec, agent("rev", "adhoc:reviewer")), ev(hook.Stop, 15*time.Minute))
	if got := teamIDs(info, end.Add(RecentTTL-sec)); !slices.Equal(got, []string{"rev", "imp"}) {
		t.Errorf("just after the turn: team = %v, want [rev imp]", got)
	}
	if got := teamIDs(info, end.Add(RecentTTL)); got != nil {
		t.Errorf("RecentTTL after the turn: team = %v, want none", got)
	}
}
