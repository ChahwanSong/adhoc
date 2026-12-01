package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/hook"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/status"
)

// TestShownTurnUnseenWithoutTerminal: with no terminal attached (the test
// server has none; the real list-clients check runs), a turn that finishes
// in the shown session stays done and unread, so it notifies and shows
// the ✓ (field demo core I2); once a terminal is attached, the next change
// of that session marks it seen.
func TestShownTurnUnseenWithoutTerminal(t *testing.T) {
	e := newEnv(t)
	e.noViewer = true
	e.startDaemon()
	a := e.newSession("a") // shown
	e.waitReady(a)
	base := time.Now()
	at := func(ms int) int64 { return base.Add(time.Duration(ms) * time.Millisecond).UnixNano() }

	e.ingest(hook.Event{Event: hook.UserPromptSubmit, TS: at(0), SID: a, PromptHead: "one"})
	e.ingest(hook.Event{Event: hook.Stop, TS: at(10), SID: a, LastMessage: "first"})
	e.waitState("shown a done and unread with no terminal", 3*time.Second, func(s rpc.Snapshot) bool {
		v, ok := view(s, a)
		return ok && s.Shown == a && v.State == string(status.Done) && v.Unread
	})

	e.d.mu.Lock()
	e.d.viewerAttached = func(context.Context) bool { return true }
	e.d.mu.Unlock()
	e.ingest(hook.Event{Event: hook.Notification, TS: at(20), SID: a, NotificationType: "idle_prompt"})
	e.waitState("a seen once a terminal is attached", 3*time.Second, func(s rpc.Snapshot) bool {
		v, ok := view(s, a)
		return ok && !v.Unread
	})
}
