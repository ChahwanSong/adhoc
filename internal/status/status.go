// Package status holds the session status model (spec §6.4) and pure
// reducers that fold observations (claude sessions json, pane death, the user
// viewing a session) into a status.Info.
package status

import (
	"fmt"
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
)

// Info is the derived status of one session. Since is the time State last
// changed; it is left untouched when a reducer keeps the same State.
type Info struct {
	State  State
	Detail string
	Unread bool
	Since  time.Time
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
// signal != 0, "signal <signal>".
func ApplyDeath(prev Info, exitStatus, signal int, now time.Time) Info {
	detail := fmt.Sprintf("exit %d", exitStatus)
	if signal != 0 {
		detail = fmt.Sprintf("signal %d", signal)
	}
	return transition(prev, Exited, detail, prev.Unread, now)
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
// state actually changes.
func transition(prev Info, state State, detail string, unread bool, now time.Time) Info {
	since := prev.Since
	if prev.State != state {
		since = now
	}
	return Info{State: state, Detail: detail, Unread: unread, Since: since}
}
