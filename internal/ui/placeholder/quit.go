package placeholder

// Ctrl+C and Ctrl+D on the placeholder (v0.10.5), as in the sidebar:
// Ctrl+C detaches the client (like M-q), Ctrl+D asks to quit adhoc
// (every session stops; the next adhoc restores them). The keys reach the
// placeholder only while the slot shows it: in a session pane they stay
// claude's.

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/ChahwanSong/adhoc/internal/claude"
	"github.com/ChahwanSong/adhoc/internal/tmux"
	"github.com/ChahwanSong/adhoc/internal/ui/form"
)

// tmuxSocket is adhoc's tmux socket name (UseTmux); "" leaves Ctrl+C and
// Ctrl+D without effect.
var tmuxSocket string

// UseTmux names adhoc's tmux socket, which Ctrl+C (detach) and Ctrl+D
// (the quit confirmation popup) act on.
func UseTmux(socket string) { tmuxSocket = socket }

// runTmux runs a tmux command line: blocking with a timeout for detach,
// started in the background for the popup (display-popup blocks until it
// closes). Tests replace it.
var runTmux = func(argv []string, wait bool) error {
	if !wait {
		cmd := exec.Command(argv[0], argv[1:]...)
		if err := cmd.Start(); err != nil {
			return err
		}
		go cmd.Wait()
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, argv[0], argv[1:]...).Run()
}

// clientSize is the size of the client the popup opens on (0, 0 when
// unknown). Tests replace it.
var clientSize = func(socket string) (int, int) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "tmux", "-L", socket,
		"display-message", "-p", "#{client_width}|#{client_height}").Output()
	if err != nil {
		return 0, 0
	}
	ws, hs, _ := strings.Cut(strings.TrimSpace(string(out)), "|")
	w, _ := strconv.Atoi(ws)
	h, _ := strconv.Atoi(hs)
	return w, h
}

// key handles a key press on the placeholder or a tile.
func (m model) key(k tea.KeyPressMsg) tea.Cmd {
	socket := tmuxSocket
	if socket == "" {
		return nil
	}
	switch k.String() {
	case "ctrl+c":
		return func() tea.Msg {
			_ = runTmux([]string{"tmux", "-L", socket, "detach-client"}, true)
			return nil
		}
	case "ctrl+d":
		n := form.QuitUnknown
		if m.snapped {
			n = m.running
		}
		return func() tea.Msg {
			bin, err := os.Executable()
			if err != nil {
				return nil
			}
			cw, ch := clientSize(socket)
			_ = runTmux(quitPopupArgv(socket, bin, os.Getenv("TMUX_PANE"), n, cw, ch), false)
			return nil
		}
	}
	return nil
}

// quitPopupArgv is the display-popup command line of the quit
// confirmation for n running sessions (form.QuitUnknown before the first
// snapshot) on a cw x ch client (0 = unknown):
// `adhoc form confirm` exits non-zero on "no" (the default), so `adhoc
// quit --yes` runs only after a yes.
func quitPopupArgv(socket, bin, pane string, n, cw, ch int) []string {
	w, h := strconv.Itoa(form.QuitPopupWidth), strconv.Itoa(form.QuitPopupHeight(n))
	if cw > 0 && ch > 0 {
		w = strconv.Itoa(max(min(form.QuitPopupWidth, cw-2), 1))
		h = strconv.Itoa(max(min(form.QuitPopupHeight(n), ch-2), 1))
	}
	cmd := claude.ShellQuote([]string{bin, "form", "confirm", form.QuitQuestion(n), form.QuitDetails(n)}) +
		" && " + claude.ShellQuote([]string{bin, "quit", "--yes", "--hold"})
	argv := []string{"tmux", "-L", socket, "display-popup", "-E", "-w", w, "-h", h, "-T", " quit adhoc "}
	if pane != "" {
		argv = append(argv, "-t", pane)
	}
	return append(argv, tmux.ArgLiteral(cmd))
}
