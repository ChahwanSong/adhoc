// Package tmux talks to adhoc's private tmux server: a CLI runner (always
// `tmux -L <socket>`, SIGKILLed on timeout), pane/client listing, a
// persistent control-mode client, and rendering of the generated tmux.conf.
//
// tmux 3.4 pitfalls this package must respect (docs/research/spikes/tmux.md):
// never `set -g window-size manual` (crashes the server on the next
// new-window; only per-window `set -w -t @W window-size manual`), target
// objects only by id (%N, @N, $N) because name targets fuzzy-match, and use
// '|' as the -F field delimiter because empty options break whitespace
// splitting.
package tmux

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"
)

// DefaultTimeout bounds every CLI call when Client.Timeout is zero.
const DefaultTimeout = 5 * time.Second

// Names of the objects adhoc creates in its tmux server.
const (
	DefaultSession   = "adhoc"  // the single tmux session
	MainWindowName   = "main"   // sidebar + slot
	DaemonWindowName = "adhocd" // hidden window running `adhoc daemon`
	GridWindowName   = "grid"   // grid view of up to 4 sessions (v0.4)
)

// User options adhoc stores in tmux. Pane options travel with the pane
// through swap-pane, which is how the daemon rebuilds its mapping after a
// restart.
const (
	OptRole        = "@adhoc_role"        // pane: RoleSidebar | RolePlaceholder | RoleDaemon | RoleTile
	OptSID         = "@adhoc_sid"         // pane: adhoc session id of a claude pane
	OptMainWindow  = "@adhoc_mainw"       // global: main window id
	OptSidebar     = "@adhoc_sidebar"     // global: sidebar pane id
	OptPlaceholder = "@adhoc_placeholder" // global: placeholder pane id
	OptShown       = "@adhoc_shown"       // global: pane currently in the slot
	OptStatus      = "@adhoc_status"      // global: status-bar counters text
	// OptTitle is the display name of the shown session, read by the
	// generated status-left and pane-border-format. Set it globally; a pane
	// value overrides it for that pane's border.
	OptTitle = "@adhoc_title"
	// OptLabel is a session pane's border label name and OptLabelState
	// the rest of it (" · <state>[ · ↯n]"), kept up to date by the daemon
	// and shown by pane-border-format on the main window and the grid
	// tiles, so a border names its session and state. The format cuts
	// only the name to the pane width, so the state always shows. Like
	// OptTitle, '#' in them is doubled.
	OptLabel      = "@adhoc_label"
	OptLabelState = "@adhoc_label_state"
	// OptKeys (global) lists the root-table keys the last sourced
	// tmux.conf bound, space separated. The next conf unbinds them first:
	// source-file only ever adds bindings, so a key dropped from [keys]
	// would otherwise stay bound until the server restarts.
	OptKeys = "@adhoc_keys"
	// OptDrags (window) counts the mouse drags of a pane border in the
	// window: the generated tmux.conf binds MouseDrag1Border to
	// resize-pane -M plus an increment of it. The daemon adopts a new
	// sidebar width only when it moved (a border drag), never after a
	// terminal resize that happens to leave the window as wide as before.
	OptDrags = "@adhoc_drags"
	// OptRestored (global) is set once a daemon has reconciled the stored
	// sessions with this server (the restore plan). Server options die with
	// the server, so a daemon that finds it set is a respawn on a live server
	// (crash, upgrade) and must not relaunch claude for sessions without a
	// pane: their window was closed while the server lived.
	OptRestored = "@adhoc_restored"
	// OptGridWindow (global) is the grid view's window id while the grid is
	// up, "" otherwise. A restarted daemon adopts the grid from it, and the
	// zoom binding zooms the active tile instead of the slot there.
	OptGridWindow = "@adhoc_gridw"
	// OptTileSID (pane) is the session a grid tile stands in for after the
	// session exited in it (its dead pane went home): resume and the
	// palette act on that session while the tile is active.
	OptTileSID = "@adhoc_tile_sid"
	// OptGrid (global) is the status-line grid indicator ("▦ grid"), ""
	// when no grid is up. Like OptTitle, '#' in it is doubled.
	OptGrid = "@adhoc_grid"
)

// Values of OptRole.
const (
	RoleSidebar     = "sidebar"
	RolePlaceholder = "placeholder"
	RoleDaemon      = "daemon"
	// RoleTile marks a grid tile placeholder (`adhoc placeholder --tile`).
	// While a session pane is borrowed into a tile, the tile stands in for
	// it in the session's home window, the way the slot placeholder does.
	RoleTile = "tile"
	// RoleFlow marks the pane of a hidden flow window running `adhoc flow
	// run <id>` (v0.8); the window is named "flow-<id>".
	RoleFlow = "flow"
)

// waitDelay bounds how long Wait keeps reading pipes after the tmux client
// exits or is killed (a forked server must never hold our pipes open).
const waitDelay = time.Second

// Client runs tmux commands against one server socket.
type Client struct {
	Socket     string        // -L name; required
	Bin        string        // tmux executable (default "tmux")
	ConfigFile string        // -f file used by StartServer ("" = tmux default lookup)
	Timeout    time.Duration // per call; 0 = DefaultTimeout
	// Env is the complete environment of the tmux server process started by
	// StartServer (nil = inherit os.Environ()). Other calls run with the
	// caller's environment; it does not affect the server.
	Env []string
}

// New returns a Client for socket with Bin "tmux" and DefaultTimeout.
func New(socket string) *Client {
	return &Client{Socket: socket, Bin: "tmux", Timeout: DefaultTimeout}
}

func (c *Client) bin() string {
	if c.Bin == "" {
		return "tmux"
	}
	return c.Bin
}

func (c *Client) timeout() time.Duration {
	if c.Timeout <= 0 {
		return DefaultTimeout
	}
	return c.Timeout
}

// Run executes `tmux -L Socket args...` and returns stdout without its final
// newline. On failure the error includes stderr. The process is SIGKILLed
// when the timeout or ctx expires.
//
// An argument ending in ';' would be taken by tmux as a command separator
// with the ';' dropped, so it is escaped; only an argument that is exactly
// ";" separates commands.
func (c *Client) Run(ctx context.Context, args ...string) (string, error) {
	esc := make([]string, len(args))
	for i, a := range args {
		if a == ";" {
			esc[i] = a
		} else {
			esc[i] = escapeArg(a)
		}
	}
	return c.exec(ctx, nil, esc)
}

// Batch runs several commands in one tmux invocation, passing ";" as a
// separate argument between them so tmux executes them in order atomically.
func (c *Client) Batch(ctx context.Context, cmds ...[]string) (string, error) {
	var args []string
	for _, cmd := range cmds {
		if len(cmd) == 0 {
			continue
		}
		if len(args) > 0 {
			args = append(args, ";")
		}
		for _, a := range cmd {
			args = append(args, escapeArg(a))
		}
	}
	if len(args) == 0 {
		return "", nil
	}
	return c.exec(ctx, nil, args)
}

// FormatLiteral escapes s for tmux text that is format-expanded AND then
// drawn (display-message text, popup -T titles, border labels): doubling every
// '#' stops "#S", "#{...}" and "#(...)" from expanding, and the draw stage
// shows "##[" as a literal "#[" instead of applying a style.
//
// For values that are expanded but never drawn (the display-popup shell
// command, -c start directories) use ArgLiteral: tmux keeps a '#' run before
// '[' unchanged during expansion, so FormatLiteral would turn "a#[b" into
// "a##[b" there.
func FormatLiteral(s string) string { return strings.ReplaceAll(s, "#", "##") }

// ArgLiteral escapes s for a tmux argument that tmux format-expands but does
// not draw: the shell command of display-popup and the -c start directory.
// Expansion of the result yields s exactly, and no "#(...)" in s is ever run
// (verified against tmux 3.4: "##" -> "#", while a run of '#' followed by
// '[' is passed through unchanged).
//
// The shell command of new-window and respawn-pane is NOT format-expanded
// (verified on tmux 3.4: "#{session_name}", "#(echo x)" and "##" reach the
// shell literally), so it must be passed as is: ArgLiteral there would
// double every '#' in a session name or the resume prompt.
func ArgLiteral(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 8)
	for i := 0; i < len(s); {
		if s[i] != '#' {
			b.WriteByte(s[i])
			i++
			continue
		}
		j := i
		for j < len(s) && s[j] == '#' {
			j++
		}
		run := s[i:j]
		if j < len(s) && s[j] == '[' {
			b.WriteString(run) // "#[", "##[", … survive expansion as-is
		} else {
			b.WriteString(run)
			b.WriteString(run) // each '#' doubled -> collapses back to one
		}
		i = j
	}
	return b.String()
}

// escapeArg protects a trailing ';' from tmux's argument parser, which
// treats "foo;" as "foo" followed by a separator but "foo\;" as "foo;".
func escapeArg(a string) string {
	if strings.HasSuffix(a, ";") {
		return a[:len(a)-1] + `\;`
	}
	return a
}

// exec runs tmux with env (nil = caller's environment) and the given
// already-escaped arguments.
func (c *Client) exec(ctx context.Context, env []string, args []string) (string, error) {
	if c.Socket == "" {
		return "", errors.New("tmux: Client.Socket is empty (refusing to use the default server)")
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout())
	defer cancel()

	cmd := exec.CommandContext(ctx, c.bin(), append([]string{"-L", c.Socket}, args...)...)
	cmd.Env = env
	cmd.WaitDelay = waitDelay
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	out := strings.TrimSuffix(stdout.String(), "\n")
	if err != nil {
		if ctx.Err() != nil {
			err = fmt.Errorf("%w (%v)", ctx.Err(), err)
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(out)
		}
		if msg == "" {
			return out, fmt.Errorf("tmux %s: %w", describe(args), err)
		}
		return out, fmt.Errorf("tmux %s: %w: %s", describe(args), err, msg)
	}
	return out, nil
}

// describe names a failed call by its first command word(s) for errors.
// The values of the global options -f/-L/-S are not command names.
func describe(args []string) string {
	var cmds []string
	next := true
	skip := false
	for _, a := range args {
		switch {
		case skip:
			skip = false
		case a == ";":
			next = true
		case a == "-f" || a == "-L" || a == "-S":
			skip = next
		case next && !strings.HasPrefix(a, "-"):
			cmds = append(cmds, a)
			next = false
		}
	}
	return strings.Join(cmds, ";")
}

// MinVersion is the oldest tmux adhoc runs on: the generated tmux.conf and
// the popups use options and flags added in tmux 3.3. adhoc is tested with
// 3.4 (Ubuntu 24.04).
var MinVersion = [2]int{3, 3}

// ParseVersion extracts major and minor from `tmux -V` output such as
// "tmux 3.4", "tmux 3.3a" or "tmux next-3.5". ok is false for builds
// without a number (e.g. "tmux master").
func ParseVersion(s string) (major, minor int, ok bool) {
	s = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(s), "tmux"))
	s = strings.TrimPrefix(strings.TrimSpace(s), "next-")
	maj, rest, found := strings.Cut(s, ".")
	if !found {
		return 0, 0, false
	}
	end := 0
	for end < len(rest) && rest[end] >= '0' && rest[end] <= '9' {
		end++
	}
	var err1, err2 error
	major, err1 = strconv.Atoi(maj)
	minor, err2 = strconv.Atoi(rest[:end])
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	return major, minor, true
}

// CheckVersion runs `tmux -V` (no server involved) and returns an error
// when tmux is missing or older than MinVersion. Unnumbered builds pass.
func (c *Client) CheckVersion(ctx context.Context) (string, error) {
	if _, err := exec.LookPath(c.bin()); err != nil {
		return "", errors.New("tmux is not installed (on Ubuntu: sudo apt-get install -y tmux)")
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout())
	defer cancel()
	cmd := exec.CommandContext(ctx, c.bin(), "-V")
	cmd.WaitDelay = waitDelay
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("tmux -V: %w", err)
	}
	v := strings.TrimSpace(string(out))
	if major, minor, ok := ParseVersion(v); ok && (major < MinVersion[0] || major == MinVersion[0] && minor < MinVersion[1]) {
		return v, fmt.Errorf("%s is too old: adhoc needs tmux %d.%d or newer (tested with 3.4)", v, MinVersion[0], MinVersion[1])
	}
	return v, nil
}

// HasServer reports whether a server is listening on Socket.
func (c *Client) HasServer(ctx context.Context) bool {
	// list-clients succeeds (possibly with no output) whenever a server
	// answers, even one with no sessions or clients.
	_, err := c.Run(ctx, "list-clients", "-F", "#{client_name}")
	return err == nil
}

// ServerOpts describes the first session of a new server.
type ServerOpts struct {
	Session string // session name (normally DefaultSession)
	Window  string // first window name (normally MainWindowName)
	Cwd     string
	Command string // shell command of the first pane
	Width   int    // initial size (new-session -x/-y); <=0 lets tmux decide
	Height  int
}

// StartServer starts the server detached (`-f ConfigFile new-session -d`)
// with cmd.Env = c.Env.
func (c *Client) StartServer(ctx context.Context, o ServerOpts) error {
	var args []string
	if c.ConfigFile != "" {
		args = append(args, "-f", c.ConfigFile)
	}
	args = append(args, "new-session", "-d")
	if o.Session != "" {
		args = append(args, "-s", o.Session)
	}
	if o.Window != "" {
		args = append(args, "-n", o.Window)
	}
	if o.Cwd != "" {
		args = append(args, "-c", ArgLiteral(o.Cwd))
	}
	if o.Width > 0 {
		args = append(args, "-x", strconv.Itoa(o.Width))
	}
	if o.Height > 0 {
		args = append(args, "-y", strconv.Itoa(o.Height))
	}
	if o.Command != "" {
		args = append(args, o.Command)
	}
	for i, a := range args {
		args[i] = escapeArg(a)
	}
	env := c.Env
	if env == nil {
		env = os.Environ()
	}
	_, err := c.exec(ctx, env, args)
	return err
}

// Pane is one row of `list-panes -a`.
type Pane struct {
	ID         string // %N
	WindowID   string // @N
	WindowName string
	SessionID  string // $N
	PID        int
	Dead       bool
	DeadStatus int
	DeadSignal int
	Width      int
	Height     int
	Active     bool
	Zoomed     bool // the pane's window is zoomed (window_zoomed_flag)
	// Drags counts the mouse drags of a pane border in the pane's window
	// (OptDrags, set by the MouseDrag1Border binding; "" = none yet).
	Drags          string
	CurrentCommand string
	Role           string // OptRole pane option
	SID            string // OptSID pane option
}

// paneFormat lists pane fields separated by '|'. The free-text window name
// comes last so a '|' inside it cannot shift the other fields.
var paneFormat = strings.Join([]string{
	"#{pane_id}", "#{window_id}", "#{session_id}", "#{pane_pid}",
	"#{pane_dead}", "#{pane_dead_status}", "#{pane_dead_signal}",
	"#{pane_width}", "#{pane_height}", "#{pane_active}", "#{window_zoomed_flag}",
	"#{" + OptRole + "}", "#{" + OptSID + "}", "#{" + OptDrags + "}",
	"#{pane_current_command}", "#{window_name}",
}, "|")

const paneFields = 16

// ListPanes lists every pane on the server.
func (c *Client) ListPanes(ctx context.Context) ([]Pane, error) {
	out, err := c.Run(ctx, "list-panes", "-a", "-F", paneFormat)
	if err != nil {
		return nil, err
	}
	return parsePanes(out)
}

func parsePanes(out string) ([]Pane, error) {
	var panes []Pane
	for _, line := range strings.Split(out, "\n") {
		if line == "" {
			continue
		}
		f := strings.SplitN(line, "|", paneFields)
		if len(f) != paneFields {
			return nil, fmt.Errorf("tmux list-panes: malformed line %q", line)
		}
		panes = append(panes, Pane{
			ID:             f[0],
			WindowID:       f[1],
			SessionID:      f[2],
			PID:            atoi(f[3]),
			Dead:           f[4] == "1",
			DeadStatus:     atoi(f[5]),
			DeadSignal:     atoi(f[6]),
			Width:          atoi(f[7]),
			Height:         atoi(f[8]),
			Active:         f[9] == "1",
			Zoomed:         f[10] == "1",
			Role:           f[11],
			SID:            f[12],
			Drags:          f[13],
			CurrentCommand: f[14],
			WindowName:     f[15],
		})
	}
	return panes, nil
}

// atoi parses a tmux numeric field; empty (e.g. pane_dead_signal of a pane
// that exited normally) is 0.
func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

// ClientInfo is one attached tmux client.
type ClientInfo struct {
	Name   string
	TTY    string
	Width  int
	Height int
}

// ListClients lists attached clients (control-mode clients included).
func (c *Client) ListClients(ctx context.Context) ([]ClientInfo, error) {
	out, err := c.Run(ctx, "list-clients", "-F", "#{client_width}|#{client_height}|#{client_tty}|#{client_name}")
	if err != nil {
		return nil, err
	}
	var clients []ClientInfo
	for _, line := range strings.Split(out, "\n") {
		if line == "" {
			continue
		}
		f := strings.SplitN(line, "|", 4)
		if len(f) != 4 {
			return nil, fmt.Errorf("tmux list-clients: malformed line %q", line)
		}
		clients = append(clients, ClientInfo{Width: atoi(f[0]), Height: atoi(f[1]), TTY: f[2], Name: f[3]})
	}
	return clients, nil
}

// CapturePane returns the visible contents of pane; escapes keeps colour
// escape sequences (-e).
func (c *Client) CapturePane(ctx context.Context, pane string, escapes bool) (string, error) {
	args := []string{"capture-pane", "-p", "-t", pane}
	if escapes {
		args = append(args, "-e")
	}
	return c.Run(ctx, args...)
}

// SetPaneOption sets a pane user option (`set -p -t pane name value`).
func (c *Client) SetPaneOption(ctx context.Context, pane, name, value string) error {
	if pane == "" {
		// Without -t tmux silently picks the "current" pane.
		return errors.New("tmux: SetPaneOption needs a pane id")
	}
	_, err := c.Run(ctx, "set-option", "-p", "-t", pane, name, value)
	return err
}

// SetGlobalOption sets a global session option (`set -g name value`).
// window-size is refused: setting it globally to manual crashes tmux 3.4 on
// the next new-window.
func (c *Client) SetGlobalOption(ctx context.Context, name, value string) error {
	if name == "window-size" {
		return errors.New("tmux: refusing to set window-size globally (crashes tmux 3.4); use set -w -t @W")
	}
	_, err := c.Run(ctx, "set-option", "-g", name, value)
	return err
}

// WindowOpts describes a window created by NewWindow.
type WindowOpts struct {
	// Session is the target session for `new-window -t` ("" = the server's
	// current session). adhoc passes DefaultSession.
	Session  string
	Name     string
	Cwd      string
	Command  string            // shell command of the pane
	Env      map[string]string // per-window -e KEY=VALUE
	Detached bool              // -d
}

// NewWindow creates a window and returns its pane and window ids.
func (c *Client) NewWindow(ctx context.Context, o WindowOpts) (paneID, windowID string, err error) {
	args := []string{"new-window", "-P", "-F", "#{pane_id}|#{window_id}"}
	if o.Detached {
		args = append(args, "-d")
	}
	if o.Session != "" {
		// "<session>:" makes tmux pick the next free index in that session.
		args = append(args, "-t", sessionTarget(o.Session)+":")
	}
	if o.Name != "" {
		args = append(args, "-n", o.Name)
	}
	if o.Cwd != "" {
		args = append(args, "-c", ArgLiteral(o.Cwd))
	}
	keys := make([]string, 0, len(o.Env))
	for k := range o.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		args = append(args, "-e", k+"="+o.Env[k])
	}
	if o.Command != "" {
		args = append(args, o.Command)
	}
	out, err := c.Run(ctx, args...)
	if err != nil {
		return "", "", err
	}
	p, w, ok := strings.Cut(strings.TrimSpace(out), "|")
	if !ok || !strings.HasPrefix(p, "%") || !strings.HasPrefix(w, "@") {
		return "", "", fmt.Errorf("tmux new-window: unexpected output %q", out)
	}
	return p, w, nil
}

// sessionTarget turns a session name into an exact-match target ("=name"),
// because plain names prefix/fuzzy-match other sessions. Ids ($N) and
// already-exact targets pass through.
func sessionTarget(s string) string {
	if s == "" || strings.HasPrefix(s, "$") || strings.HasPrefix(s, "=") {
		return s
	}
	return "=" + s
}
