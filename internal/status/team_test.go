package status

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/hook"
)

// teamIDs lists the agent ids of info's team at now, in team order.
func teamIDs(info Info, now time.Time) []string {
	var ids []string
	for _, sa := range info.Team(now) {
		ids = append(ids, sa.ID)
	}
	return ids
}

// TestRecentAgesOut: finished agents stay in the team for RecentTTL after
// their SubagentStop, and only the newest MaxRecent are kept.
func TestRecentAgesOut(t *testing.T) {
	info := Info{State: Working, Since: t0}
	for i := range 7 {
		id := fmt.Sprintf("a%d", i)
		info = ApplyHook(info, ev(hook.SubagentStart, time.Duration(i)*sec, agent(id, "adhoc:implementer")), false)
	}
	for i := range 7 {
		id := fmt.Sprintf("a%d", i)
		info = ApplyHook(info, ev(hook.SubagentStop, time.Duration(10+i)*sec, agent(id, "adhoc:implementer"),
			lastMsg("result "+id)), false)
	}
	if len(info.Subagents) != 0 {
		t.Fatalf("running after all stops: %+v", info.Subagents)
	}
	if len(info.Recent) != 7 || info.Recent[0].LastMessage != "" || info.Recent[2].LastMessage != "result a2" {
		t.Fatalf("Recent = %+v, want all 7, only the newest MaxRecent with their result", info.Recent)
	}
	// Newest first; a0 and a1 (the oldest) fell out.
	end := t0.Add(16 * sec) // a6's stop
	if got, want := teamIDs(info, end), []string{"a6", "a5", "a4", "a3", "a2"}; !slices.Equal(got, want) {
		t.Fatalf("team = %v, want %v", got, want)
	}
	if sa := info.Team(end)[0]; sa.Running() || sa.LastMessage != "result a6" || !sa.Started.Equal(t0.Add(6*sec)) {
		t.Errorf("team[0] = %+v", sa)
	}
	// a2 stopped at 12 s: gone at 12 s + RecentTTL, the others not yet.
	if got, want := teamIDs(info, t0.Add(12*sec+RecentTTL-time.Millisecond)), []string{"a6", "a5", "a4", "a3", "a2"}; !slices.Equal(got, want) {
		t.Errorf("just before a2's TTL: team = %v, want %v", got, want)
	}
	if got, want := teamIDs(info, t0.Add(12*sec+RecentTTL)), []string{"a6", "a5", "a4", "a3"}; !slices.Equal(got, want) {
		t.Errorf("at a2's TTL: team = %v, want %v", got, want)
	}
	if got := teamIDs(info, end.Add(RecentTTL)); got != nil {
		t.Errorf("after every TTL: team = %v, want none", got)
	}
	// A wall clock stepped far back does not pin finished agents.
	if got := teamIDs(info, t0.Add(-time.Hour)); got != nil {
		t.Errorf("clock stepped back: team = %v, want none", got)
	}
	// A running agent never ages out.
	info = ApplyHook(info, ev(hook.SubagentStart, 20*sec, agent("r", "adhoc:reviewer")), false)
	if got := teamIDs(info, t0.Add(24*time.Hour)); !slices.Equal(got, []string{"r"}) {
		t.Errorf("running agent a day later: team = %v", got)
	}
}

// TestRecentSummary: the SubagentStop message is kept clipped to
// MaxAgentMessage bytes on a rune boundary.
func TestRecentSummary(t *testing.T) {
	long := strings.Repeat("검토 완료 ", 60) // 3 bytes per Hangul syllable
	info := ApplyHook(Info{State: Working}, ev(hook.SubagentStart, 0, agent("r", "adhoc:reviewer")), false)
	info = ApplyHook(info, ev(hook.SubagentStop, sec, agent("r", "adhoc:reviewer"), lastMsg(long)), false)
	got := info.Recent[0].LastMessage
	if len(got) > MaxAgentMessage || !strings.HasPrefix(long, got) || !strings.HasPrefix(got, "검토 완료") {
		t.Fatalf("summary = %q (%d bytes)", got, len(got))
	}
	if !utf8Valid(got) {
		t.Fatalf("summary cut inside a rune: %q", got)
	}
}

func utf8Valid(s string) bool { return strings.ToValidUTF8(s, "�") == s }

// TestRecentOutOfOrder: async hooks deliver a SubagentStop before its
// SubagentStart, or after the Stop that ended the turn; neither leaves a
// phantom running agent, and the late stop still brings its summary.
func TestRecentOutOfOrder(t *testing.T) {
	info := Info{State: Working, Since: t0}
	info = ApplyHook(info, ev(hook.SubagentStop, 2*sec, agent("x", "adhoc:explorer"), lastMsg("mapped")), false)
	info = ApplyHook(info, ev(hook.SubagentStart, sec, agent("x", "adhoc:explorer")), false)
	if len(info.Subagents) != 0 || len(info.Recent) != 1 || info.Recent[0].LastMessage != "mapped" {
		t.Fatalf("stop before start: %+v", info)
	}

	info = ApplyHook(info, ev(hook.SubagentStart, 3*sec, agent("y", "adhoc:tester")), false)
	info = ApplyHook(info, ev(hook.Stop, 5*sec, lastMsg("turn over")), false)
	if info.State != Done || len(info.Subagents) != 0 {
		t.Fatalf("after Stop: %+v", info)
	}
	team := info.Team(t0.Add(6 * sec))
	if len(team) != 2 || team[0].ID != "y" || team[0].Running() || !team[0].Ended.Equal(t0.Add(5*sec)) {
		t.Fatalf("Stop did not finish the running agent: %+v", team)
	}
	// Its SubagentStop lands after the Stop: summary and end time update.
	info = ApplyHook(info, ev(hook.SubagentStop, 4*sec, agent("y", "adhoc:tester"), lastMsg("3 tests pass")), false)
	team = info.Team(t0.Add(6 * sec))
	if len(team) != 2 || team[0].ID != "y" || team[0].LastMessage != "3 tests pass" ||
		!team[0].Started.Equal(t0.Add(3*sec)) || !team[0].Ended.Equal(t0.Add(4*sec)) {
		t.Fatalf("late SubagentStop: %+v", team)
	}

	// /clear starts over.
	info = ApplyHook(info, ev(hook.SessionStart, 7*sec, source(hook.SourceClear)), false)
	if len(info.Recent) != 0 || info.Team(t0.Add(8*sec)) != nil {
		t.Fatalf("SessionStart(clear) kept the team: %+v", info.Recent)
	}
}

// TestManyAgentsInternalStops (review focus 4): a dozen background agents
// and claude's internal agent_type "" stops: the count stays right, the
// session stays Working (background) until the last result turn, and the
// internal stops never reach the team.
func TestManyAgentsInternalStops(t *testing.T) {
	info := ApplyHook(Info{}, ev(hook.UserPromptSubmit, 0, prompt("이 기능 검토하고 구현해")), false)
	const n = 12
	for i := range n {
		info = ApplyHook(info, ev(hook.SubagentStart, sec+time.Duration(i)*time.Millisecond,
			agent(fmt.Sprintf("a%02d", i), "adhoc:implementer")), false)
	}
	info = ApplyHook(info, ev(hook.Stop, 2*sec, bg(n), lastMsg("launched 12")), false)
	info = ApplyHook(info, ev(hook.SubagentStop, 3*sec, agent("int1", "")), false)
	info = ApplyHook(info, ev(hook.SubagentStop, 3*sec, agent("a00", "")), false) // internal, same id shape
	if info.State != Working || info.Detail != DetailBackground || len(info.Subagents) != n || len(info.Recent) != 0 {
		t.Fatalf("after Stop with %d background agents: %s/%q running %d recent %d", n, info.State, info.Detail, len(info.Subagents), len(info.Recent))
	}
	for i := range n {
		id := fmt.Sprintf("a%02d", i)
		at := 10*sec + time.Duration(i)*sec
		info = ApplyHook(info, ev(hook.SubagentStop, at, agent(id, "adhoc:implementer"), bg(n-i)), false)
		info = ApplyHook(info, ev(hook.UserPromptSubmit, at+time.Millisecond, prompt(hook.TaskNotificationPrefix+id)), false)
		left := n - i - 1
		if left > 0 {
			info = ApplyHook(info, ev(hook.Stop, at+500*time.Millisecond, bg(left)), false)
			if info.State != Working || info.Attention() {
				t.Fatalf("agent %s done, %d left: %s/%q", id, left, info.State, info.Detail)
			}
		}
		if len(info.Subagents) != left {
			t.Fatalf("agent %s done: running %d, want %d", id, len(info.Subagents), left)
		}
		info = ApplyHook(info, ev(hook.SubagentStop, at+600*time.Millisecond, agent("int"+id, "")), false)
	}
	info = ApplyHook(info, ev(hook.Stop, 30*sec, lastMsg("all merged")), false)
	if info.State != Done || len(info.Recent) != n || len(info.Team(t0.Add(31*sec))) != MaxRecent {
		t.Fatalf("final: %s, recent %d, team %d", info.State, len(info.Recent), len(info.Team(t0.Add(31*sec))))
	}
	for _, sa := range info.Recent {
		if sa.Type != "adhoc:implementer" {
			t.Errorf("internal agent in Recent: %+v", sa)
		}
	}
}
