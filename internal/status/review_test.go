package status

import (
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/claude"
	"github.com/ChahwanSong/adhoc/internal/hook"
	"github.com/ChahwanSong/adhoc/internal/screen"
)

func trigger(s string) func(*hook.Event) { return func(e *hook.Event) { e.Trigger = s } }

func apply(prev Info, evs ...hook.Event) Info {
	for _, e := range evs {
		prev = ApplyHook(prev, e, false)
	}
	return prev
}

// TestAskUserQuestionIsNeedsInput: running AskUserQuestion waits for the
// user, so the session needs input even when the sessions-json "waiting"
// is older than the async PreToolUse hook (it would be ignored then).
func TestAskUserQuestionIsNeedsInput(t *testing.T) {
	got := apply(Info{State: Idle}, ev(hook.UserPromptSubmit, 0), ev(hook.PreToolUse, time.Second+20*time.Millisecond, tool(ToolAskUserQuestion)))
	waiting := claude.ProcStatus{Status: "waiting", WaitingFor: "input needed", UpdatedAt: t0.Add(time.Second + 5*time.Millisecond)}
	for _, at := range []time.Duration{2 * time.Second, 10 * time.Minute} {
		m := Merge(got, got.HookAt, &waiting, nil, t0.Add(at))
		if m.State != NeedsInput || m.Detail != DetailQuestion {
			t.Errorf("at +%v: %s %q, want needs_input question", at, m.State, m.Detail)
		}
	}
	// claude also fires PermissionRequest for it (even when bypassing
	// permissions): still a question, not "permission: AskUserQuestion".
	got = apply(got, ev(hook.PermissionRequest, 1100*time.Millisecond, tool(ToolAskUserQuestion)))
	if got.State != NeedsInput || got.Detail != DetailQuestion {
		t.Errorf("after PermissionRequest: %s %q", got.State, got.Detail)
	}
	if d := permissionDetail(ToolAskUserQuestion); d != DetailQuestion {
		t.Errorf("permissionDetail = %q", d)
	}
	got = apply(got, ev(hook.PostToolUse, 5*time.Second, tool(ToolAskUserQuestion)))
	if got.State != Working {
		t.Errorf("after the answer: %s", got.State)
	}
}

// TestSubagentToolsKeepParent: tool hooks fired inside a subagent do not
// change the main session, and background subagent tools after Stop keep
// the background detail (a json idle must not turn it into Done).
func TestSubagentToolsKeepParent(t *testing.T) {
	got := apply(Info{State: Idle},
		ev(hook.UserPromptSubmit, 0),
		ev(hook.PreToolUse, 10*time.Millisecond, tool("Agent")),
		ev(hook.PreToolUse, 20*time.Millisecond, tool("Bash"), agent("a1", "")),
	)
	if got.Tool != "Agent" {
		t.Errorf("subagent tool overwrote the parent's: %q", got.Tool)
	}
	got = apply(got, ev(hook.Stop, time.Second, bg(2)))
	got = apply(got, ev(hook.PreToolUse, 2*time.Second, tool("Bash")), ev(hook.PostToolUse, 3*time.Second, tool("Bash")))
	if got.State != Working || got.Detail != DetailBackground || got.Tool != "Agent" {
		t.Errorf("background tools changed the session: %s %q tool %q", got.State, got.Detail, got.Tool)
	}
	idle := claude.ProcStatus{Status: "idle", UpdatedAt: t0.Add(4 * time.Second)}
	if m := Merge(got, got.HookAt, &idle, nil, t0.Add(time.Minute)); m.State != Working {
		t.Errorf("json idle during background work: %s", m.State)
	}
	// A background subagent's permission prompt still needs the user.
	got = apply(got, ev(hook.PermissionRequest, 5*time.Second, tool("Write"), agent("a2", "")))
	if got.State != NeedsInput {
		t.Errorf("subagent permission: %s", got.State)
	}
}

func TestAutoCompactKeepsTurnWorking(t *testing.T) {
	got := apply(Info{State: Idle},
		ev(hook.UserPromptSubmit, 0),
		ev(hook.PreCompact, time.Second, trigger(hook.TriggerAuto)),
	)
	if got.Detail != DetailAutoCompacting {
		t.Errorf("auto PreCompact detail %q", got.Detail)
	}
	got = apply(got, ev(hook.SessionStart, 2*time.Second, source(hook.SourceCompact)))
	busy := claude.ProcStatus{Status: "busy", UpdatedAt: t0.Add(500 * time.Millisecond)}
	if m := Merge(got, got.HookAt, &busy, nil, t0.Add(3*time.Second)); m.State != Working || m.Detail != "" {
		t.Errorf("after auto compact: %s %q, want working", m.State, m.Detail)
	}
	// A manual /compact is its own action: idle afterwards.
	got = apply(Info{State: Done},
		ev(hook.PreCompact, time.Second, trigger(hook.TriggerManual)),
		ev(hook.SessionStart, 2*time.Second, source(hook.SourceCompact)),
	)
	if got.State != Idle {
		t.Errorf("after manual compact: %s", got.State)
	}
}

// TestClockStepBack: after the wall clock steps back (WSL2 resync), newer
// events carry older timestamps; they must not be ignored as late.
func TestClockStepBack(t *testing.T) {
	got := apply(Info{State: Idle}, ev(hook.PermissionRequest, 0, tool("Bash")))
	got = apply(got,
		ev(hook.PostToolUse, -5*time.Minute, tool("Bash")),
		ev(hook.Stop, -5*time.Minute+time.Second, lastMsg("ok")),
	)
	if got.State != Done || got.LastMessage != "ok" {
		t.Fatalf("after clock step: %s %q", got.State, got.LastMessage)
	}
	// Ordinary reordering within MaxReorder is still late.
	late := apply(got, ev(hook.PreToolUse, -5*time.Minute+500*time.Millisecond, tool("Read")))
	if late.State != Done {
		t.Errorf("late PreToolUse applied: %s", late.State)
	}
	// The screen is consulted though hookTS lies in the future.
	scr := screen.Match{Kind: screen.KindBusy}
	if m := Merge(Info{State: Idle, HookAt: t0}, t0, nil, &scr, t0.Add(-time.Minute)); m.State != Working {
		t.Errorf("screen ignored after a clock step: %s", m.State)
	}
}

func TestUserPromptClearsLastMessage(t *testing.T) {
	got := apply(Info{State: Idle}, ev(hook.Stop, 0, lastMsg("DONE: touch a.txt")))
	auto := apply(got, ev(hook.UserPromptSubmit, time.Second, prompt(hook.TaskNotificationPrefix+"x")))
	if auto.LastMessage == "" {
		t.Error("automatic turn cleared the last message")
	}
	got = apply(got, ev(hook.UserPromptSubmit, time.Second, prompt("touch b.txt")))
	if got.LastMessage != "" {
		t.Errorf("user prompt kept the previous answer %q", got.LastMessage)
	}
}

// TestScreenTrustKeepsPermissionDetail: a screen "trust" match never
// replaces a permission or question prompt the hooks reported.
func TestScreenTrustKeepsPermissionDetail(t *testing.T) {
	in := Info{State: NeedsInput, Detail: "permission: Bash", HookAt: t0}
	for _, kind := range []string{screen.KindTrust, screen.KindDialog} {
		m := Merge(in, t0, nil, &screen.Match{Kind: kind}, t0.Add(time.Minute))
		if m.Detail != "permission: Bash" {
			t.Errorf("%s match replaced the detail: %q", kind, m.Detail)
		}
	}
	m := Merge(Info{State: Starting}, time.Time{}, nil, &screen.Match{Kind: screen.KindTrust}, t0)
	if m.State != NeedsInput || m.Detail != screen.KindTrust {
		t.Errorf("trust on a starting session: %s %q", m.State, m.Detail)
	}
}
