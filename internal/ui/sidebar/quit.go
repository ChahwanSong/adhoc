package sidebar

// This file holds the sidebar keys of v0.10.5 that act in every tab:
// Ctrl+C detaches the client (like M-q), Ctrl+D asks to quit adhoc
// (every session stops and the next adhoc restores it), and < > = make
// the sidebar narrower, wider or the configured width again
// (ui.sidebarWidth; the daemon persists the choice). The keys reach the
// sidebar only while it has the focus: in a session pane Ctrl+C and
// Ctrl+D stay claude's.

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/ui/form"
)

// widthStep is how many columns < and > change the sidebar width.
const widthStep = 2

// commonKey handles the keys that act the same in every tab. ok is false
// for any other key.
func (m *model) commonKey(k tea.KeyPressMsg) (tea.Cmd, bool) {
	switch k.String() {
	case "ctrl+c":
		return m.pop.detach(), true
	case "ctrl+d":
		n := form.QuitUnknown
		if m.haveSnap {
			n = form.RunningSessions(m.snap)
		}
		return m.pop.open(popupQuit(n)), true
	}
	switch keyName(k) {
	case "<":
		return m.sidebarWidth(rpc.SidebarWidthParams{Delta: -widthStep}), true
	case ">":
		return m.sidebarWidth(rpc.SidebarWidthParams{Delta: widthStep}), true
	case "=":
		return m.sidebarWidth(rpc.SidebarWidthParams{Reset: true}), true
	}
	return nil, false
}

// popupQuit asks before quitting adhoc; `form confirm` exits non-zero on
// "no" (the default), so `adhoc quit --yes` only runs after a yes. On
// success the popup goes with the tmux server; --hold keeps it open on a
// failure so the error can be read.
func popupQuit(running int) popupSpec {
	return popupSpec{title: " quit adhoc ", width: form.QuitPopupWidth, height: form.QuitPopupHeight(running),
		steps: [][]string{
			{"form", "confirm", form.QuitQuestion(running), form.QuitDetails(running)},
			{"quit", "--yes", "--hold"},
		}}
}

// sidebarWidth sends ui.sidebarWidth and flashes the width in effect, or
// that it cannot go further.
func (m *model) sidebarWidth(p rpc.SidebarWidthParams) tea.Cmd {
	c := m.client
	before := m.width
	return func() tea.Msg {
		if c == nil {
			return actionErrMsg{errors.New("daemon not connected")}
		}
		ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
		defer cancel()
		var res rpc.SidebarWidthResult
		if err := c.Call(ctx, rpc.MethodUISidebarWidth, p, &res); err != nil {
			return actionErrMsg{form.OldDaemonErr(rpc.MethodUISidebarWidth, err)}
		}
		return infoMsg{widthFlash(p, res, before)}
	}
}

// widthFlash is the footer message after a width change: the width in
// effect, or why it did not change (rpc.SidebarWidthResult.Message).
func widthFlash(p rpc.SidebarWidthParams, r rpc.SidebarWidthResult, before int) string {
	return r.Message(p, before)
}

// detach detaches the tmux client this sidebar is shown on, like M-q:
// tmux picks the client attached to this pane's session that was active
// last (the one the key came from).
func (e popupEnv) detach() tea.Cmd {
	return func() tea.Msg {
		run := e.run
		if run == nil {
			run = runTmux
		}
		if err := run([]string{"tmux", "-L", e.socket, "detach-client"}); err != nil {
			return actionErrMsg{fmt.Errorf("detach: %w", err)}
		}
		return nil
	}
}

// runTmux runs one tmux command line with a timeout.
func runTmux(argv []string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, argv[0], argv[1:]...).Run()
}
