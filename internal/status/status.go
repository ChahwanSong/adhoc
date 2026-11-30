// Package status holds the session status model (spec §6.4) and pure
// reducers that fold observations (claude sessions json, pane death, the user
// viewing a session) into a status.Info.
package status

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ChahwanSong/adhoc/internal/claude"
)

// State is a session status.
type State string

// Session states.
const (
	Starting   State = "starting"
	Idle       State = "idle"
	Working    State = "working"
	NeedsInput State = "needs_input"
	Done       State = "done"
	Error      State = "error"
	Exited     State = "exited"
	Restoring  State = "restoring"
	// Suspended: restored after a restart under the "active" or "none"
	// policy without a process, or suspended on purpose (v0.10, Detail
	// DetailSuspended); claude starts when the session is first shown (or
	// resumed).
	Suspended State = "suspended"
)

// DetailSuspended is the Suspended detail of a session the user (or
// limits.suspend_idle_after) suspended to free memory (v0.10); a restore
// leaves the detail empty.
const DetailSuspended = "suspended — show to resume"

// Info is the derived status of one session. Since is the time State last
// changed; it is left untouched when a reducer keeps the same State.
//
// Info holds a map, so compare values with Equal, not ==. Reducers treat
// Subagents as immutable: a reducer that changes the set copies it first,
// so Infos returned earlier never change underneath their holders.
type Info struct {
	State  State
	Detail string
	Unread bool
	Since  time.Time

	// Tool is the tool of the current or last tool call reported by hooks
	// ("" when none).
	Tool string
	// Subagents are the running user-visible subagents keyed by agent id;
	// nil or empty = none.
	Subagents map[string]Subagent
	// LastMessage is the last assistant message (Stop/StopFailure), at most
	// hook.MaxLastMessage bytes.
	LastMessage string
	// Recent are the last MaxStopped finished user-visible subagents,
	// oldest Ended first (v0.5 agent tree). Team shows at most MaxRecent of
	// them and drops those past RecentTTL; the longer list lets ApplyHook
	// tell a SubagentStart that arrived after its own SubagentStop.
	Recent []Subagent
	// TurnAt is the TS of the newest user prompt (a UserPromptSubmit that is
	// not an automatic turn): the agents that finished since then belong to
	// the current turn and stay in the team while it runs.
	TurnAt time.Time
	// ConvAt is the TS of the newest non-compact SessionStart or SessionEnd:
	// subagent events from before it belong to an earlier conversation.
	ConvAt time.Time

	// Per-source observation times used by Merge to pick the newest source.
	// The v0.1 reducers (ApplyProc, ApplyDeath, MarkSeen) keep them as is.
	HookAt   time.Time // TS of the newest state-setting hook event folded in (ApplyHook)
	ProcAt   time.Time // UpdatedAt of the sessions-json status Merge last used
	ScreenAt time.Time // capture time of the screen match Merge last used
}

// Subagent is one subagent: running (in Info.Subagents: SubagentStart
// without a matching SubagentStop) or finished (in Info.Recent).
type Subagent struct {
	ID      string    // agent_id
	Type    string    // agent_type, e.g. "adhoc:researcher"
	Started time.Time // TS of the SubagentStart event; zero when it was never seen
	// Ended is the TS of the SubagentStop (or of the Stop that ended the
	// turn); zero while running.
	Ended time.Time
	// LastMessage is the SubagentStop's last_assistant_message, at most
	// MaxAgentMessage bytes ("" while running or when not reported).
	LastMessage string
	// Held is when the turn the agent finished in ended (zero while it
	// runs): RecentTTL counts from the later of Ended and Held, so the
	// whole team of a finished turn stays visible for RecentTTL.
	Held time.Time
}

// Agent tree limits (v0.5).
const (
	// MaxRecent is how many finished subagents Team shows.
	MaxRecent = 5
	// MaxStopped is how many finished subagents Info.Recent keeps (only the
	// newest MaxRecent keep their LastMessage).
	MaxStopped = 64
	// RecentTTL is how long a finished subagent stays in the team after it
	// finished or, when later, after its turn ended.
	RecentTTL = 60 * time.Second
	// MaxAgentMessage bounds Subagent.LastMessage in bytes.
	MaxAgentMessage = 300
)

func (s Subagent) equal(o Subagent) bool {
	return s.ID == o.ID && s.Type == o.Type && s.LastMessage == o.LastMessage &&
		s.Started.Equal(o.Started) && s.Ended.Equal(o.Ended) && s.Held.Equal(o.Held)
}

// Running reports whether the subagent has not finished.
func (s Subagent) Running() bool { return s.Ended.IsZero() }

// Equal reports whether a and b hold the same status. Times are compared
// with time.Time.Equal; a nil and an empty Subagents map are equal.
func (a Info) Equal(b Info) bool {
	if a.State != b.State || a.Detail != b.Detail || a.Unread != b.Unread ||
		a.Tool != b.Tool || a.LastMessage != b.LastMessage ||
		!a.Since.Equal(b.Since) || !a.HookAt.Equal(b.HookAt) ||
		!a.ProcAt.Equal(b.ProcAt) || !a.ScreenAt.Equal(b.ScreenAt) ||
		!a.TurnAt.Equal(b.TurnAt) || !a.ConvAt.Equal(b.ConvAt) ||
		len(a.Subagents) != len(b.Subagents) || len(a.Recent) != len(b.Recent) {
		return false
	}
	for id, sa := range a.Subagents {
		sb, ok := b.Subagents[id]
		if !ok || !sa.equal(sb) {
			return false
		}
	}
	for i := range a.Recent {
		if !a.Recent[i].equal(b.Recent[i]) {
			return false
		}
	}
	return true
}

// Team is the agent tree of the session at now: the running subagents
// (oldest Started first), then at most MaxRecent finished ones of Recent,
// newest Ended first. A finished agent is shown while the session is
// still working on the turn it finished in (it ended at or after TurnAt),
// and otherwise for RecentTTL after the later of its Ended and Held. A
// finished agent whose time lies more than RecentTTL after now (the wall
// clock stepped back) is dropped too, so a clock step cannot pin it. nil
// when empty.
func (a Info) Team(now time.Time) []Subagent {
	var out []Subagent
	for _, sa := range a.Subagents {
		out = append(out, sa)
	}
	slices.SortFunc(out, func(x, y Subagent) int {
		if c := x.Started.Compare(y.Started); c != 0 {
			return c
		}
		return strings.Compare(x.ID, y.ID)
	})
	shown := 0
	for i := len(a.Recent) - 1; i >= 0 && shown < MaxRecent; i-- {
		if sa := a.Recent[i]; a.showFinished(sa, now) {
			out = append(out, sa)
			shown++
		}
	}
	return out
}

// showFinished reports whether the finished agent sa is in the team at now.
func (a Info) showFinished(sa Subagent, now time.Time) bool {
	if working(a.State) && !a.TurnAt.IsZero() && !sa.Ended.Before(a.TurnAt) {
		return true // the turn it finished in is still running
	}
	from := sa.Ended
	if sa.Held.After(from) {
		from = sa.Held
	}
	age := now.Sub(from)
	return age < RecentTTL && age > -RecentTTL
}

// Attention reports whether the session needs the user: NeedsInput, or a
// result not yet seen: a Done turn, or one a restore suspended before the
// user looked (the M-u / attention strip set, spec §6.8).
func (a Info) Attention() bool {
	return a.State == NeedsInput || (a.Unread && (a.State == Done || a.State == Suspended))
}

// ApplyProc folds a sessions-json observation into prev: "busy" -> Working;
// "waiting" -> NeedsInput with Detail = ps.WaitingFor; "idle" after Working
// -> Done with Unread = true; "idle" otherwise -> Idle (Unread kept).
// Unknown statuses leave prev unchanged.
//
// A repeated "idle" while prev is Done keeps Done: claude rewrites the file
// without a state change (e.g. updatedAt), and that must not mark the
// finished turn as seen.
func ApplyProc(prev Info, ps claude.ProcStatus, now time.Time) Info {
	switch ps.Status {
	case "busy":
		return transition(prev, Working, "", prev.Unread, now)
	case "waiting":
		return transition(prev, NeedsInput, ps.WaitingFor, prev.Unread, now)
	case "idle":
		switch prev.State {
		case Working:
			return transition(prev, Done, "", true, now)
		case Done:
			return prev
		default:
			return transition(prev, Idle, "", prev.Unread, now)
		}
	default:
		return prev
	}
}

// ApplyDeath marks the session Exited with Detail "exit <status>" or, when
// signal != 0, "signal <signal>". The process is gone, so its turn is
// over: the subagents still running finish at now (a crash fires no
// SessionEnd or Stop that would end them).
func ApplyDeath(prev Info, exitStatus, signal int, now time.Time) Info {
	detail := fmt.Sprintf("exit %d", exitStatus)
	if signal != 0 {
		detail = fmt.Sprintf("signal %d", signal)
	}
	next := prev
	if prev.State != Exited || len(prev.Subagents) > 0 {
		next.Recent, next.Subagents = endTurn(prev, now), nil
	}
	return transition(next, Exited, detail, prev.Unread, now)
}

// MarkSeen records that the user viewed the session: Done -> Idle and
// Unread = false. Since is left unchanged (the signature has no clock), so
// an Idle reached this way reports when the turn finished.
func MarkSeen(prev Info) Info {
	next := prev
	if next.State == Done {
		next.State = Idle
		next.Detail = ""
	}
	next.Unread = false
	return next
}

// Counts returns how many infos are in each State (absent states omitted).
func Counts(infos []Info) map[State]int {
	out := make(map[State]int)
	for _, in := range infos {
		out[in.State]++
	}
	return out
}

// transition returns prev moved to state, resetting Since only when the
// state actually changes. Every other field of prev is kept.
func transition(prev Info, state State, detail string, unread bool, now time.Time) Info {
	next := prev
	if prev.State != state {
		next.Since = now
	}
	next.State, next.Detail, next.Unread = state, detail, unread
	return next
}
