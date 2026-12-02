package form

import (
	"fmt"

	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/status"
)

// QuitUnknown is the running-session count of a quit question asked
// without a snapshot (the daemon has not answered yet).
const QuitUnknown = -1

// quitAlsoStops is what else stops with adhoc.
const quitAlsoStops = "Flows and SSH windows stop too."

// QuitDetails is what quitting adhoc with n running sessions (QuitUnknown
// = not known) keeps and what else it stops, shown under the question.
func QuitDetails(n int) string {
	if n == 0 {
		return "Run adhoc to start it again. " + quitAlsoStops
	}
	return "Conversations are kept; run adhoc to resume them. " + quitAlsoStops
}

// RunningSessions counts the sessions of s with a running claude: the
// ones quitting adhoc stops (suspended and ended sessions have none).
func RunningSessions(s rpc.Snapshot) int {
	n := 0
	for _, v := range s.Sessions {
		if !v.Dead && v.State != string(status.Suspended) && v.State != string(status.Exited) {
			n++
		}
	}
	return n
}

// QuitQuestion is the confirmation question of quitting adhoc (Ctrl+D in
// the sidebar or the placeholder, `adhoc quit`, the palette) with n
// running sessions (QuitUnknown: not known); QuitDetails goes under it.
func QuitQuestion(n int) string {
	switch {
	case n < 0:
		return "Quit adhoc and stop all its sessions?"
	case n == 0:
		return "Quit adhoc?"
	case n == 1:
		return "Quit adhoc and stop its 1 running session?"
	}
	return fmt.Sprintf("Quit adhoc and stop its %d running sessions?", n)
}

// QuitDone is what `adhoc quit` prints once adhoc is gone: listed is how
// many sessions the sidebar listed (all of them come back with the next
// adhoc, the running ones and the suspended ones), -1 when unknown.
func QuitDone(listed int) string {
	switch {
	case listed < 0:
		return "adhoc stopped; run adhoc to resume its sessions"
	case listed == 0:
		return "adhoc stopped"
	case listed == 1:
		return "adhoc stopped; its 1 session comes back with adhoc"
	}
	return fmt.Sprintf("adhoc stopped; its %d sessions come back with adhoc", listed)
}

// QuitPopupWidth is the width of the quit confirmation popup.
const QuitPopupWidth = 60

// QuitPopupHeight is the height of the quit confirmation popup for n
// running sessions (the border takes two rows and columns).
func QuitPopupHeight(n int) int {
	return max(ConfirmHeight(QuitQuestion(n), QuitDetails(n), QuitPopupWidth-2)+2, 8)
}
