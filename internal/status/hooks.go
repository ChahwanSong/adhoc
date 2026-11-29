package status

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ChahwanSong/adhoc/internal/claude"
	"github.com/ChahwanSong/adhoc/internal/hook"
	"github.com/ChahwanSong/adhoc/internal/screen"
)

// Details set by ApplyHook on a Working session.
const (
	DetailBackground     = "background"      // Stop with background tasks still running
	DetailCompacting     = "compacting"      // PreCompact (manual) until the compacted SessionStart
	DetailAutoCompacting = "auto-compacting" // PreCompact (auto, inside a turn) until the compacted SessionStart
)

// DetailQuestion is the NeedsInput detail of an AskUserQuestion prompt.
const DetailQuestion = "question"

// ToolAskUserQuestion is the tool that asks the user a question; running it
// means the session waits for an answer.
const ToolAskUserQuestion = "AskUserQuestion"

// MaxReorder bounds how much older than the newest state-setting hook an
// event may be and still count as late (async hooks finishing out of
// order). An event older than that is taken as a wall-clock step back
// (e.g. a WSL2 time resync) and applied, so a clock step cannot freeze the
// status until the clock catches up.
const MaxReorder = 30 * time.Second

// SourceGrace is how long a sessions-json "idle" or a screen match must lead
// the hook-derived state before Merge lets it override that state. It covers
// the delivery delay of async hooks (a Stop with background tasks must land
// before the "idle" that accompanies it is believed) and screen redraw lag.
// Callers should Merge again at least SourceGrace after a new observation so
// a settled "idle" is applied (permission denied with Esc fires no hook).
const SourceGrace = 1500 * time.Millisecond

// ApplyHook folds one hook event into prev (spec §6.4 source 1). shown
// reports whether the session is in the slot (a Done turn of a shown
// session is not Unread). Mapping:
//
//   - UserPromptSubmit, PreToolUse, PostToolUse, PostToolUseFailure ->
//     Working (Tool from ToolName; UserPromptSubmit starts a turn with no
//     tool and, unless it is an automatic turn (Event.IsAutomaticTurn),
//     clears LastMessage); an automatic turn is still Working. A
//     PostToolUse(Failure) of a different tool than the pending permission
//     leaves NeedsInput alone (parallel tool calls). Tool events fired
//     inside a subagent (AgentID set) do not change the session, and tool
//     events while the session is Working DetailBackground (background
//     subagents running after Stop) keep that detail and Tool.
//   - PreToolUse of ToolAskUserQuestion -> NeedsInput, Detail
//     DetailQuestion (the tool waits for the user's answer)
//   - PermissionRequest -> NeedsInput, Detail "permission: <Tool>"
//     (DetailQuestion for ToolAskUserQuestion)
//   - Notification permission_prompt -> NeedsInput unless already;
//     idle_prompt -> Idle, except that Done, Error, Exited and a Working
//     DetailBackground session keep their state (the reminder fires 60 s
//     after Stop and must not mark a finished turn as seen)
//   - Stop -> Working Detail DetailBackground when BackgroundTasks > 0, else
//     Done (Unread = !shown) and the subagent set is emptied into Recent;
//     LastMessage is recorded either way
//   - StopFailure -> Error, Detail = Error (LastMessage recorded)
//   - SessionStart -> Idle; the subagent set and Tool are cleared unless
//     Source is compact. A compact SessionStart that ends an auto
//     compaction (Working DetailAutoCompacting) -> Working with no detail,
//     since the turn goes on. SessionEnd -> Exited, Detail = Reason,
//     subagent set cleared
//   - SubagentStart -> add to Subagents; SubagentStop -> move from
//     Subagents to Recent (Ended, LastMessage clipped to MaxAgentMessage
//     bytes; an agent whose start was never seen is added to Recent as
//     is). A SubagentStart of an agent already in Recent is dropped when
//     that stop is not older than the start (the stop arrived first);
//     otherwise the agent was continued (SendMessage) and runs again.
//     Recent keeps the last MaxStopped by Ended. Both are ignored when
//     AgentType == "" (claude-internal agents) and when they are older
//     than the newest non-compact SessionStart or SessionEnd (ConvAt, by
//     at most MaxReorder: late events of the previous conversation). A
//     Stop that ends the turn moves the agents still running to Recent
//     (their stops are in flight) and holds the turn's finished agents
//     (Subagent.Held); a non-compact SessionStart and SessionEnd clear
//     Recent with the running set
//   - a UserPromptSubmit that is not an automatic turn sets TurnAt
//   - PreCompact -> Working, Detail DetailCompacting (DetailAutoCompacting
//     when Trigger is auto)
//
// State changes are ordered by event time: Since moves to ev.Time() on a
// state change and HookAt becomes ev.Time(). An event older than prev.HookAt
// (by at most MaxReorder) arrived late (async hooks finish out of order) and
// does not change State,
// Detail, Tool or LastMessage; its subagent change still applies, except
// that a late SubagentStart is dropped when the session is no longer
// working (the agent already finished). Subagent events, PostCompact and
// unknown events never move HookAt, so it is the time of the newest event
// that determined the state, the one Merge weighs other sources against.
//
// prev.Subagents and prev.Recent are never modified; a changed set is a
// new map or slice.
func ApplyHook(prev Info, ev hook.Event, shown bool) Info {
	at := ev.Time()
	late := !prev.HookAt.IsZero() && at.Before(prev.HookAt) && prev.HookAt.Sub(at) <= MaxReorder

	switch ev.Event {
	case hook.SubagentStart:
		if ev.AgentType == "" || ev.AgentID == "" || prev.earlierConv(at) {
			return prev
		}
		if late && !working(prev.State) {
			return prev
		}
		next := prev
		if i := slices.IndexFunc(prev.Recent, func(sa Subagent) bool { return sa.ID == ev.AgentID }); i >= 0 {
			if !prev.Recent[i].Ended.Before(at) {
				return prev // its SubagentStop arrived first: it already finished
			}
			// Finished earlier and started again (continued with
			// SendMessage): it runs under the same agent id.
			next.Recent = slices.Delete(slices.Clone(prev.Recent), i, i+1)
		}
		next.Subagents = withSubagent(prev.Subagents, Subagent{ID: ev.AgentID, Type: ev.AgentType, Started: at})
		return next
	case hook.SubagentStop:
		if ev.AgentType == "" || ev.AgentID == "" {
			return prev
		}
		sa, ok := prev.Subagents[ev.AgentID]
		if !ok {
			if prev.earlierConv(at) {
				return prev // a late stop from before /clear
			}
			sa = Subagent{ID: ev.AgentID, Type: ev.AgentType}
		}
		sa.Ended, sa.LastMessage = at, clipBytes(ev.LastMessage, MaxAgentMessage)
		next := prev
		if ok {
			next.Subagents = withoutSubagent(prev.Subagents, ev.AgentID)
		}
		next.Recent = withRecent(prev.Recent, sa)
		return next
	}

	if !statefulEvent(ev) || late {
		return prev
	}
	next := prev
	next.HookAt = at

	background := prev.State == Working && prev.Detail == DetailBackground
	switch ev.Event {
	case hook.UserPromptSubmit:
		next.Tool = ""
		if !ev.IsAutomaticTurn() {
			// A new user turn: the previous answer no longer describes
			// the session (this turn may be denied or interrupted, which
			// fires no Stop).
			next.LastMessage = ""
			next.TurnAt = at
		}
		return transition(next, Working, "", next.Unread, at)
	case hook.PreToolUse:
		if ev.ToolName == ToolAskUserQuestion {
			next.Tool = ev.ToolName
			return transition(next, NeedsInput, DetailQuestion, next.Unread, at)
		}
		if background {
			// A background subagent's tool: the main turn has ended.
			return next
		}
		next.Tool = ev.ToolName
		return transition(next, Working, "", next.Unread, at)
	case hook.PostToolUse, hook.PostToolUseFailure:
		if background {
			return next
		}
		if prev.State == NeedsInput && ev.ToolName != "" && prev.Tool != "" && ev.ToolName != prev.Tool {
			// Another tool of the same batch finished; the permission
			// prompt is still open.
			return next
		}
		next.Tool = ev.ToolName
		return transition(next, Working, "", next.Unread, at)
	case hook.PermissionRequest:
		next.Tool = ev.ToolName
		return transition(next, NeedsInput, permissionDetail(ev.ToolName), next.Unread, at)
	case hook.Notification:
		switch ev.NotificationType {
		case hook.NotifyPermissionPrompt:
			if prev.State == NeedsInput {
				return next
			}
			return transition(next, NeedsInput, permissionDetail(prev.Tool), next.Unread, at)
		default: // hook.NotifyIdlePrompt
			switch {
			case prev.State == Done, prev.State == Error, prev.State == Exited,
				prev.State == Working && prev.Detail == DetailBackground:
				return next
			}
			return transition(next, Idle, "", next.Unread, at)
		}
	case hook.Stop:
		if ev.LastMessage != "" {
			next.LastMessage = ev.LastMessage
		}
		if ev.BackgroundTasks > 0 {
			return transition(next, Working, DetailBackground, next.Unread, at)
		}
		next.Recent, next.Subagents = endTurn(prev, at), nil
		return transition(next, Done, "", !shown, at)
	case hook.StopFailure:
		if ev.LastMessage != "" {
			next.LastMessage = ev.LastMessage
		}
		return transition(next, Error, ev.Error, next.Unread, at)
	case hook.SessionStart:
		if ev.Source != hook.SourceCompact {
			next.Subagents, next.Recent = nil, nil
			next.Tool = ""
			next.ConvAt = at
		} else if prev.State == Working && prev.Detail == DetailAutoCompacting {
			return transition(next, Working, "", next.Unread, at)
		}
		return transition(next, Idle, "", next.Unread, at)
	case hook.SessionEnd:
		next.Subagents, next.Recent = nil, nil
		next.ConvAt = at
		return transition(next, Exited, ev.Reason, next.Unread, at)
	case hook.PreCompact:
		detail := DetailCompacting
		if ev.Trigger == hook.TriggerAuto {
			detail = DetailAutoCompacting
		}
		return transition(next, Working, detail, next.Unread, at)
	}
	return prev // unreachable: statefulEvent lists exactly the cases above
}

// ReplayHooks applies evs to prev in TS order (stable for equal TS) with
// ApplyHook. evs is not modified. It is how out-of-order async hooks and
// spooled events are folded in.
func ReplayHooks(prev Info, evs []hook.Event, shown bool) Info {
	sorted := slices.Clone(evs)
	slices.SortStableFunc(sorted, func(a, b hook.Event) int { return cmp.Compare(a.TS, b.TS) })
	next := prev
	for _, ev := range sorted {
		next = ApplyHook(next, ev, shown)
	}
	return next
}

// Merge combines the hook-derived status (hookInfo, newest state-setting
// hook at hookTS, normally hookInfo.HookAt) with the sessions-json status
// proc (nil = no live file) and a screen match scr (nil = none, captured at
// now). It is pure, so the daemon may feed its result back in as hookInfo
// (Merge is idempotent for unchanged inputs).
//
// proc is used only when proc.UpdatedAt is after hookTS (the newest source
// wins):
//
//   - "busy" -> Working (a Working hookInfo is kept as is, with its detail)
//   - "waiting" -> NeedsInput, Detail = WaitingFor (a NeedsInput hookInfo
//     keeps its more precise detail)
//   - "idle" over NeedsInput -> Idle once the idle leads hookTS by
//     SourceGrace or has stood for SourceGrace at now (permission denied
//     with Esc fires no hook); over a plain Working (no detail) -> Done,
//     Unread, once it has stood for SourceGrace (a turn that ended without
//     Stop); over Starting, Restoring or Exited -> Idle; Done, Error, Idle
//     and Working background/compacting are kept
//
// scr is used only when proc is nil (spec: the screen is the fallback for
// panes without a sessions file), hookInfo is not Exited (a dead pane shows
// its last screen) and now is at least SourceGrace after hookTS (or before
// hookTS: the wall clock stepped back):
//
//   - trust, dialog -> NeedsInput, Detail = the kind, unless hookInfo
//     already is NeedsInput for a permission or question (its detail is
//     kept: a dialog's text may quote the trust phrase); permission,
//     question -> the same unless hookInfo already is NeedsInput (its detail
//     is kept)
//   - busy -> Working unless already
//   - interrupted over NeedsInput -> Idle
//
// A state change moves Since to the deciding observation (proc.UpdatedAt
// or now). Subagents, Tool, LastMessage and HookAt always come from
// hookInfo; ProcAt (= proc.UpdatedAt) and ScreenAt (= now) record the
// observations Merge was given and considered.
func Merge(hookInfo Info, hookTS time.Time, proc *claude.ProcStatus, scr *screen.Match, now time.Time) Info {
	out := hookInfo
	switch {
	case proc != nil:
		out.ProcAt = proc.UpdatedAt
		return mergeProc(out, hookTS, *proc, now)
	case scr != nil:
		out.ScreenAt = now
		return mergeScreen(out, hookTS, *scr, now)
	}
	return out
}

func mergeProc(in Info, hookTS time.Time, ps claude.ProcStatus, now time.Time) Info {
	at := ps.UpdatedAt
	if !at.After(hookTS) {
		return in
	}
	switch ps.Status {
	case "busy":
		if in.State == Working {
			return in
		}
		return transition(in, Working, "", in.Unread, at)
	case "waiting":
		if in.State == NeedsInput {
			return in
		}
		return transition(in, NeedsInput, ps.WaitingFor, in.Unread, at)
	case "idle":
		settled := now.Sub(at) >= SourceGrace
		switch in.State {
		case NeedsInput:
			if at.Sub(hookTS) >= SourceGrace || settled {
				return transition(in, Idle, "", in.Unread, at)
			}
		case Working:
			if in.Detail == "" && settled {
				return transition(in, Done, "", true, at)
			}
		case Starting, Restoring, Exited:
			return transition(in, Idle, "", in.Unread, at)
		}
	}
	return in
}

func mergeScreen(in Info, hookTS time.Time, m screen.Match, now time.Time) Info {
	if lead := now.Sub(hookTS); in.State == Exited || (lead >= 0 && lead < SourceGrace) {
		return in
	}
	switch m.Kind {
	case screen.KindTrust, screen.KindDialog:
		if in.State == NeedsInput && (strings.HasPrefix(in.Detail, "permission") || in.Detail == DetailQuestion) {
			return in
		}
		return transition(in, NeedsInput, m.Kind, in.Unread, now)
	case screen.KindPermission, screen.KindQuestion:
		if in.State == NeedsInput {
			return in
		}
		return transition(in, NeedsInput, m.Kind, in.Unread, now)
	case screen.KindBusy:
		if in.State == Working {
			return in
		}
		return transition(in, Working, "", in.Unread, now)
	case screen.KindInterrupted:
		if in.State == NeedsInput {
			return transition(in, Idle, "", in.Unread, now)
		}
	}
	return in
}

// statefulEvent reports whether ev determines the session state (and so
// moves HookAt). Subagent events are handled separately; tool events fired
// inside a subagent (AgentID set) are not stateful: a subagent's tools say
// nothing about the main turn. A subagent's PermissionRequest is (the
// prompt waits for the user all the same).
func statefulEvent(ev hook.Event) bool {
	switch ev.Event {
	case hook.PreToolUse, hook.PostToolUse, hook.PostToolUseFailure:
		return ev.AgentID == ""
	case hook.UserPromptSubmit,
		hook.PermissionRequest, hook.Stop, hook.StopFailure, hook.SessionStart,
		hook.SessionEnd, hook.PreCompact:
		return true
	case hook.Notification:
		return ev.NotificationType == hook.NotifyPermissionPrompt || ev.NotificationType == hook.NotifyIdlePrompt
	}
	return false
}

// working reports whether a session in state s may have running subagents.
func working(s State) bool {
	return s == Working || s == NeedsInput
}

// permissionDetail is the NeedsInput detail of a permission prompt for
// tool: "permission: <tool>", "permission" when unknown, DetailQuestion for
// ToolAskUserQuestion (claude asks permission for it even when bypassing
// permissions; the prompt is the question).
func permissionDetail(tool string) string {
	switch tool {
	case "":
		return "permission"
	case ToolAskUserQuestion:
		return DetailQuestion
	}
	return "permission: " + tool
}

func withSubagent(m map[string]Subagent, sa Subagent) map[string]Subagent {
	out := make(map[string]Subagent, len(m)+1)
	maps.Copy(out, m)
	out[sa.ID] = sa
	return out
}

// withRecent returns recent with sa (replacing an entry of the same ID; a
// repeated stop keeps the earlier message, start and hold times when it
// reports none), ordered by Ended and cut to the newest MaxStopped; only
// the newest MaxRecent keep their LastMessage.
func withRecent(recent []Subagent, sa Subagent) []Subagent {
	out := make([]Subagent, 0, len(recent)+1)
	for _, r := range recent {
		if r.ID != sa.ID {
			out = append(out, r)
			continue
		}
		if sa.LastMessage == "" {
			sa.LastMessage = r.LastMessage
		}
		if sa.Started.IsZero() {
			sa.Started = r.Started
		}
		if sa.Held.Before(r.Held) {
			sa.Held = r.Held
		}
	}
	out = append(out, sa)
	slices.SortStableFunc(out, func(a, b Subagent) int { return a.Ended.Compare(b.Ended) })
	if len(out) > MaxStopped {
		out = out[len(out)-MaxStopped:]
	}
	for i := 0; i < len(out)-MaxRecent; i++ {
		out[i].LastMessage = "" // only the shown ones need their result
	}
	return out
}

// endTurn returns prev.Recent for the end of the turn at at: every agent
// still running finishes at at (its stop may be in flight), and the agents
// that finished during the turn (at or after prev.TurnAt) are held at at,
// so the turn's team stays for RecentTTL after the turn.
func endTurn(prev Info, at time.Time) []Subagent {
	recent := prev.Recent
	if !prev.TurnAt.IsZero() && slices.ContainsFunc(recent, func(sa Subagent) bool { return !sa.Ended.Before(prev.TurnAt) }) {
		recent = slices.Clone(recent)
		for i := range recent {
			if !recent[i].Ended.Before(prev.TurnAt) && recent[i].Held.Before(at) {
				recent[i].Held = at
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(prev.Subagents)) {
		sa := prev.Subagents[id]
		sa.Ended, sa.Held = at, at
		recent = withRecent(recent, sa)
	}
	return recent
}

// earlierConv reports whether an event at at belongs to the conversation
// before the newest /clear or session end (within MaxReorder of it; an
// older time is taken as a wall-clock step and not judged).
func (a Info) earlierConv(at time.Time) bool {
	return !a.ConvAt.IsZero() && at.Before(a.ConvAt) && a.ConvAt.Sub(at) <= MaxReorder
}

// clipBytes cuts s to at most n bytes on a rune boundary.
func clipBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func withoutSubagent(m map[string]Subagent, id string) map[string]Subagent {
	if len(m) == 1 {
		return nil
	}
	out := maps.Clone(m)
	delete(out, id)
	return out
}
