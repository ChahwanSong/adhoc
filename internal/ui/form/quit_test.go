package form

import (
	"strings"
	"testing"

	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// TestQuitCopy (v0.10.5 review): the quit question counts running
// sessions as running ones, says nothing it cannot count before the
// first snapshot, names what else stops, and the result counts every
// listed session (all of them come back).
func TestQuitCopy(t *testing.T) {
	snap := rpc.Snapshot{Sessions: []rpc.SessionView{
		{ID: "a", State: "working"}, {ID: "b", State: "idle"}, {ID: "c", State: "suspended", Dead: true},
		{ID: "d", State: "exited", Dead: true}, {ID: "e", State: "suspended", Dead: true},
	}}
	n := RunningSessions(snap)
	for _, c := range []struct{ got, want string }{
		{QuitQuestion(n), "Quit adhoc and stop its 2 running sessions?"},
		{QuitQuestion(1), "Quit adhoc and stop its 1 running session?"},
		{QuitQuestion(0), "Quit adhoc?"},
		{QuitQuestion(QuitUnknown), "Quit adhoc and stop all its sessions?"},
		{QuitDone(len(snap.Sessions)), "adhoc stopped; its 5 sessions come back with adhoc"},
		{QuitDone(1), "adhoc stopped; its 1 session comes back with adhoc"},
		{QuitDone(0), "adhoc stopped"},
		{QuitDone(-1), "adhoc stopped; run adhoc to resume its sessions"},
	} {
		if c.got != c.want {
			t.Errorf("got %q, want %q", c.got, c.want)
		}
	}
	for _, k := range []int{QuitUnknown, 0, 1, 7} {
		d := QuitDetails(k)
		if !strings.Contains(d, "Flows and SSH windows stop too.") {
			t.Errorf("QuitDetails(%d) = %q lacks what else stops", k, d)
		}
		if (k == 0) == strings.Contains(d, "Conversations are kept") {
			t.Errorf("QuitDetails(%d) = %q", k, d)
		}
		if h := QuitPopupHeight(k); h < ConfirmHeight(QuitQuestion(k), d, QuitPopupWidth-2)+2 {
			t.Errorf("QuitPopupHeight(%d) = %d is too short", k, h)
		}
	}
}
