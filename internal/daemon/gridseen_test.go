package daemon

import (
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/hook"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/status"
)

// TestGridMarksTilesSeen: a tiled session is on screen, so entering the
// grid clears its unread result and a turn that finishes in a tile is not
// unread either (no ✓ in the status line, no attention chip).
func TestGridMarksTilesSeen(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	a := e.newSession("a")
	e.waitReady(a)
	b := e.newSession("b") // shown; a is hidden
	e.waitReady(b)

	base := time.Now()
	at := func(ms int) int64 { return base.Add(time.Duration(ms) * time.Millisecond).UnixNano() }
	// A seen result reads as idle (status.MarkSeen), like in the slot.
	done := func(what string, unread bool) {
		t.Helper()
		e.waitState(what, 3*time.Second, func(s rpc.Snapshot) bool {
			v, ok := view(s, a)
			if unread {
				return ok && v.State == string(status.Done) && v.Unread
			}
			return ok && v.State == string(status.Idle) && !v.Unread && s.Counts[string(status.Done)] == 0
		})
	}
	e.ingest(hook.Event{Event: hook.UserPromptSubmit, TS: at(0), SID: a, PromptHead: "one"})
	e.ingest(hook.Event{Event: hook.Stop, TS: at(10), SID: a, LastMessage: "first"})
	done("a done and unread while hidden", true)

	e.mustCall(rpc.MethodGridToggle, rpc.GridParams{IDs: []string{a, b}}, nil)
	done("a seen once tiled", false)

	e.ingest(hook.Event{Event: hook.UserPromptSubmit, TS: at(20), SID: a, PromptHead: "two"})
	e.waitState("a working in its tile", 3*time.Second, func(s rpc.Snapshot) bool {
		v, ok := view(s, a)
		return ok && v.State == string(status.Working)
	})
	e.ingest(hook.Event{Event: hook.Stop, TS: at(30), SID: a, LastMessage: "second"})
	done("a's turn in its tile is seen", false)
}
