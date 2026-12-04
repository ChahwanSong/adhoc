package sidebar

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/ChahwanSong/adhoc/internal/paths"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/tmux"
	"github.com/ChahwanSong/adhoc/internal/ui/form"
)

// popupSpec is one tmux display-popup running adhoc subcommands.
type popupSpec struct {
	title  string     // a tmux format: escape user text with tmux.FormatLiteral
	width  int        // preferred size in cells (percent of the client with pct), clamped to the client
	height int        //
	pct    bool       // width and height are percentages of the client, like the key-bound popups
	steps  [][]string // adhoc invocations (args after the binary) joined with &&
	// hold keeps the popup open after the command exits (no -E), for
	// commands that print and exit; Esc or C-c closes it.
	hold bool
}

func popupNew() popupSpec {
	return popupSpec{title: " new session ", width: 72, height: 20, steps: [][]string{{"form", "new"}}}
}

// popupHelp opens the help overlay (`adhoc help --popup`) at the size the
// help key opens it (80% x 80% of the client).
func popupHelp() popupSpec {
	return popupSpec{title: " help ", width: 80, height: 80, pct: true, steps: [][]string{{"help", "--popup"}}}
}

// popupWindow opens the maintenance-window popup of v (v0.11): the hosts,
// the duration and a code only the popup shows.
func popupWindow(v rpc.SessionView) popupSpec {
	return popupSpec{title: " maintenance window ", width: 76, height: 26, steps: [][]string{{"form", "window", v.ID}}}
}

func popupRename(v rpc.SessionView) popupSpec {
	return popupSpec{title: " rename ", width: 56, height: 9, steps: [][]string{{"form", "rename", v.ID}}}
}

// popupKill asks first; `form confirm` exits non-zero on "no", so the kill
// only runs after a yes. A worktree session gets the kill form instead
// (`form kill`: keep, remove if safe, or delete the worktree after typing
// "delete").
func popupKill(v rpc.SessionView) popupSpec {
	if v.Worktree != "" {
		return popupSpec{title: " kill session ", width: 76, height: 22, steps: [][]string{{"form", "kill", v.ID}}}
	}
	q := killQuestion(v)
	// The popup's border takes 2 rows and 2 columns; a long name wraps
	// the question, so the height follows the text.
	h := max(form.ConfirmHeight(q[0], q[1], killPopupWidth-2)+2, 9)
	return popupSpec{title: " kill session ", width: killPopupWidth, height: h, steps: [][]string{
		append([]string{"form", "confirm"}, q...),
		{"kill", v.ID, "--yes"},
	}}
}

// killPopupWidth is the kill confirmation popup's width.
const killPopupWidth = 56

// killQuestion is the question and the details (`form confirm` draws them
// muted) of killing v: which session it is (its short id and folder, so
// two sessions of similar names differ), what a kill does and how to
// restore it (form.KillDetails, shared with the palette).
func killQuestion(v rpc.SessionView) []string {
	id := v.ID
	if len(id) > 8 {
		id = id[:8]
	}
	return []string{"Kill " + cleanLine(v.Name) + "?",
		form.KillDetails(id, truncateLeft(shortPath(cleanLine(v.Cwd)), 40, "…"), form.KillRestoreOf(v))}
}

// popupEvents shows the session's recent events (`adhoc events <id>`),
// newest at the bottom. On the popup's terminal the command is a
// refreshing, scrollable view that exits on q or Esc, which closes the
// popup (-E). The id (not the name) selects the session.
func popupEvents(v rpc.SessionView) popupSpec {
	title := " events " + truncate(cleanLine(v.Name), 32, "…") + " "
	return popupSpec{
		title:  tmux.FormatLiteral(title),
		width:  100,
		height: 30,
		steps:  [][]string{{"events", v.ID}},
	}
}

// popupGit opens the git view of the session's cwd (`adhoc git <id>`:
// status, diff, log, commit, push) at the size of the key-bound git popup.
// The view is interactive and exits on q, which closes the popup (-E).
func popupGit(v rpc.SessionView) popupSpec {
	title := " git " + truncate(cleanLine(v.Name), 32, "…") + " "
	return popupSpec{
		title:  tmux.FormatLiteral(title),
		width:  90,
		height: 85,
		pct:    true,
		steps:  [][]string{{"git", v.ID}},
	}
}

// popupEnv opens popups on adhoc's tmux server.
type popupEnv struct {
	socket string
	bin    string
	pane   string                                  // $TMUX_PANE: popup anchor
	start  func(argv []string) error               // non-blocking exec
	run    func(argv []string) error               // blocking exec with a timeout (nil = runTmux)
	size   func(socket string) (w, h int, e error) // attached client size
}

func newPopupEnv(socket string) popupEnv {
	if socket == "" {
		socket = paths.DefaultSocket
	}
	bin, _ := os.Executable()
	return popupEnv{
		socket: socket,
		bin:    bin,
		pane:   os.Getenv("TMUX_PANE"),
		start:  startDetached,
		size:   clientSize,
	}
}

func (e popupEnv) open(s popupSpec) tea.Cmd {
	return func() tea.Msg {
		if e.bin == "" {
			return actionErrMsg{errors.New("popup: cannot locate the adhoc binary")}
		}
		cw, ch, err := e.size(e.socket)
		if err != nil {
			cw, ch = 0, 0
		}
		if err := e.start(e.argv(s, cw, ch)); err != nil {
			return actionErrMsg{fmt.Errorf("popup: %w", err)}
		}
		return nil
	}
}

// argv builds the display-popup command line. Fixed -w/-h larger than the
// client make tmux refuse the popup, so sizes are clamped to the client
// (cw x ch) and fall back to percentages when it is unknown.
func (e popupEnv) argv(s popupSpec, cw, ch int) []string {
	w, h := "60%", "50%"
	switch {
	case s.pct:
		// tmux clamps percentages to the client itself.
		w, h = strconv.Itoa(s.width)+"%", strconv.Itoa(s.height)+"%"
	case cw > 0 && ch > 0:
		w = strconv.Itoa(max(min(s.width, cw-2), 1))
		h = strconv.Itoa(max(min(s.height, ch-2), 1))
	}
	steps := make([]string, len(s.steps))
	for i, st := range s.steps {
		steps[i] = shellQuote(append([]string{e.bin}, st...))
	}
	argv := []string{"tmux", "-L", e.socket, "display-popup"}
	if !s.hold {
		argv = append(argv, "-E")
	}
	argv = append(argv, "-w", w, "-h", h, "-T", s.title)
	if e.pane != "" {
		argv = append(argv, "-t", e.pane)
	}
	// tmux format-expands the popup's shell command, so a '#' in a session
	// name ("#(cmd)") or the binary path would run commands or be mangled.
	// ArgLiteral escapes it so expansion yields the command exactly.
	return append(argv, tmux.ArgLiteral(strings.Join(steps, " && ")))
}

// startDetached starts argv without waiting: display-popup blocks until the
// popup closes, so the sidebar must not. The child is reaped in the
// background.
//
// This is the one tmux call without a timeout (an exception to the "every
// tmux CLI call has a timeout" rule): it lasts as long as the user keeps
// the popup open, and killing it would close a form mid-edit. A wedged
// server only leaks this child and goroutine until the sidebar exits.
func startDetached(argv []string) error {
	cmd := exec.Command(argv[0], argv[1:]...)
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait()
	return nil
}

// clientSize asks tmux for the size of the client the popup will open on.
func clientSize(socket string) (int, int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "tmux", "-L", socket,
		"display-message", "-p", "#{client_width}|#{client_height}").Output()
	if err != nil {
		return 0, 0, err
	}
	ws, hs, ok := strings.Cut(strings.TrimSpace(string(out)), "|")
	w, err1 := strconv.Atoi(ws)
	h, err2 := strconv.Atoi(hs)
	if !ok || err1 != nil || err2 != nil {
		return 0, 0, fmt.Errorf("unexpected client size %q", out)
	}
	return w, h, nil
}

// nudgeTmux runs a no-op job in the tmux server. tmux 3.4 sometimes fails
// to reap a pane process that died (pane_dead=1, no status) until another
// child of the server exits, so the pane-died hook that would respawn the
// daemon never fires. The sidebar is the process that notices the daemon
// is gone; a finished job makes tmux reap the zombie and run the hook.
func nudgeTmux(socket string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = exec.CommandContext(ctx, "tmux", "-L", socket, "run-shell", "-b", "true").Run()
		return nil
	}
}

// shellQuote joins argv into a POSIX shell command line.
func shellQuote(argv []string) string {
	q := make([]string, len(argv))
	for i, a := range argv {
		if a != "" && strings.Trim(a, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_./=:@%+,") == "" {
			q[i] = a
		} else {
			q[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
		}
	}
	return strings.Join(q, " ")
}
