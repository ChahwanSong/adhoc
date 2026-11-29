package tmux

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Event.Kind values (control-mode notification names without the leading
// '%'). Unknown notifications are delivered with their raw name.
const (
	EventLayoutChange        = "layout-change"
	EventWindowAdd           = "window-add"
	EventWindowClose         = "window-close"
	EventUnlinkedWindowClose = "unlinked-window-close"
	EventWindowPaneChanged   = "window-pane-changed"
	EventSubscriptionChanged = "subscription-changed"
	EventExit                = "exit" // control client detached or server gone; Events closes after it
)

// Event is one asynchronous control-mode notification, e.g. the line
// "%layout-change @1 b25d,80x24,0,0,2 b25d,80x24,0,0,2 *" becomes
// Event{Kind: "layout-change", Args: ["@1", "b25d,...", "b25d,...", "*"]}.
//
// For subscription-changed the value after " : " may contain spaces, so it
// is kept whole as the last Arg and the ":" is dropped:
// "%subscription-changed st $0 @3 3 %4 : ✳ Claude Code|0|" becomes
// Args ["st", "$0", "@3", "3", "%4", "✳ Claude Code|0|"].
type Event struct {
	Kind string
	Args []string
}

// eventBuffer is the Events channel capacity; events beyond it are dropped.
const eventBuffer = 256

// Control is a persistent control-mode client
// (`tmux -L socket -C attach -t session -f ignore-size,no-output`).
// ignore-size is essential: without it the 80x24 control client shrinks
// windows. Command and Events are safe for concurrent use.
type Control struct {
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	stderr  *bytes.Buffer // read only after done is closed
	timeout time.Duration
	events  chan Event
	ready   chan error    // result of the initial attach block
	done    chan struct{} // closed when the reader has finished

	mu      sync.Mutex
	pending []chan reply // FIFO: tmux answers commands in order
	closed  bool
	err     error // why the client stopped (valid once done is closed)

	closeOnce sync.Once
}

type reply struct {
	out string
	err error
}

// Control starts a control-mode client attached to session. The initial
// %begin…%end attach block is drained before it returns.
func (c *Client) Control(ctx context.Context, session string) (*Control, error) {
	if c.Socket == "" {
		return nil, errors.New("tmux: Client.Socket is empty (refusing to use the default server)")
	}
	cmd := exec.Command(c.bin(), "-L", c.Socket, "-C", "attach-session",
		"-t", sessionTarget(session), "-f", "ignore-size,no-output")
	// A TMUX inherited from a surrounding pane must not make tmux think the
	// control client is nested.
	cmd.Env = withoutVars(os.Environ(), "TMUX", "TMUX_PANE")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	ctl := &Control{
		cmd:     cmd,
		stdin:   stdin,
		stderr:  &bytes.Buffer{},
		timeout: c.timeout(),
		events:  make(chan Event, eventBuffer),
		ready:   make(chan error, 1),
		done:    make(chan struct{}),
	}
	cmd.Stderr = ctl.stderr
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("tmux control: %w", err)
	}
	go ctl.read(stdout)

	timer := time.NewTimer(ctl.timeout)
	defer timer.Stop()
	select {
	case err = <-ctl.ready:
	case <-ctl.done:
		err = ctl.err
	case <-ctx.Done():
		err = ctx.Err()
	case <-timer.C:
		err = errors.New("timed out waiting for attach")
	}
	if err != nil {
		ctl.Close()
		return nil, fmt.Errorf("tmux control attach %s: %w", session, err)
	}
	return ctl, nil
}

func withoutVars(env []string, names ...string) []string {
	out := make([]string, 0, len(env))
outer:
	for _, kv := range env {
		for _, n := range names {
			if strings.HasPrefix(kv, n+"=") {
				continue outer
			}
		}
		out = append(out, kv)
	}
	return out
}

// Command sends one tmux command and returns its output (lines between
// %begin and %end, joined with "\n"). A %error reply becomes an error.
// Replies are paired with commands in FIFO order, since tmux answers in
// order. tmux answers each command of a ';'-separated list with its own
// block, which would shift that pairing, so a line containing ';' (other
// than an escaped "\;") is refused.
//
// If ctx has no deadline the Client timeout applies.
func (ctl *Control) Command(ctx context.Context, cmd string) (string, error) {
	if strings.ContainsAny(cmd, "\r\n") {
		return "", errors.New("tmux control: command must be a single line")
	}
	if strings.Contains(strings.ReplaceAll(cmd, `\;`, ""), ";") {
		return "", errors.New("tmux control: command lists (';') are not supported; send one command per call")
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, ctl.timeout)
		defer cancel()
	}
	ch := make(chan reply, 1)
	ctl.mu.Lock()
	if ctl.closed {
		ctl.mu.Unlock()
		return "", errors.New("tmux control: client closed")
	}
	ctl.pending = append(ctl.pending, ch)
	if _, err := io.WriteString(ctl.stdin, cmd+"\n"); err != nil {
		ctl.pending = ctl.pending[:len(ctl.pending)-1]
		ctl.mu.Unlock()
		return "", fmt.Errorf("tmux control: write: %w", err)
	}
	ctl.mu.Unlock()

	select {
	case r := <-ch:
		return r.out, r.err
	case <-ctx.Done():
		// The reply, when it arrives, is consumed by this abandoned slot.
		return "", fmt.Errorf("tmux control %q: %w", cmd, ctx.Err())
	}
}

// Run sends one command given as separate arguments, like Client.Run, and
// returns its output. Each argument is single-quoted for tmux's command
// parser, so it reaches the command as the same literal word an argv
// argument would (no ~, $VAR, #{} or {} processing at parse time). An
// argument containing a newline, a carriage return or ';' is refused (see
// Command): callers fall back to Client.Run for those.
func (ctl *Control) Run(ctx context.Context, args ...string) (string, error) {
	if len(args) == 0 {
		return "", errors.New("tmux control: empty command")
	}
	var b strings.Builder
	for i, a := range args {
		if strings.ContainsAny(a, "\r\n;") {
			return "", fmt.Errorf("tmux control: argument %d of %s cannot be sent over control mode", i, args[0])
		}
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(controlQuote(a))
	}
	return ctl.Command(ctx, b.String())
}

// controlQuote single-quotes s for tmux's command parser: inside single
// quotes nothing is special, and a single quote itself is written as
// '"'"' (close, a double-quoted quote, reopen), which the parser joins
// into one word.
func controlQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

// ListPanes is Client.ListPanes over the control connection: no tmux
// process is started, which is what makes the daemon's periodic refresh
// (every status tick and RPC) cheap for both sides.
func (ctl *Control) ListPanes(ctx context.Context) ([]Pane, error) {
	out, err := ctl.Run(ctx, "list-panes", "-a", "-F", paneFormat)
	if err != nil {
		return nil, err
	}
	return parsePanes(out)
}

// Events returns the notification stream. It is closed when the client
// exits (after an EventExit if tmux sent one) or Close is called. Events are
// dropped rather than blocking the reader if the consumer falls behind.
func (ctl *Control) Events() <-chan Event {
	return ctl.events
}

// Close detaches the control client and waits for the process to exit.
func (ctl *Control) Close() error {
	ctl.closeOnce.Do(func() {
		ctl.mu.Lock()
		ctl.closed = true
		// EOF on stdin detaches a control client.
		ctl.stdin.Close()
		ctl.mu.Unlock()
		timer := time.NewTimer(ctl.timeout)
		defer timer.Stop()
		select {
		case <-ctl.done:
		case <-timer.C:
			_ = ctl.cmd.Process.Kill()
			<-ctl.done
		}
	})
	return nil
}

// block is a %begin…%end reply being collected.
type block struct {
	num   string
	flags int
	lines []string
}

func (ctl *Control) read(stdout io.Reader) {
	r := bufio.NewReader(stdout)
	attached := false
	var cur *block
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			break
		}
		line = strings.TrimSuffix(line, "\n")

		if cur != nil {
			// Notifications never interleave with a reply, so every line up
			// to the matching %end/%error is output (it may start with '%',
			// e.g. pane ids).
			kind, ok := blockEnd(line, cur.num)
			if !ok {
				cur.lines = append(cur.lines, line)
				continue
			}
			var rerr error
			if kind == "%error" {
				msg := strings.Join(cur.lines, "\n")
				if msg == "" {
					msg = "command failed"
				}
				rerr = errors.New(msg)
			}
			switch {
			case cur.flags&1 != 0:
				ctl.deliver(reply{out: strings.Join(cur.lines, "\n"), err: rerr})
			case !attached:
				attached = true
				ctl.ready <- rerr
			}
			cur = nil
			continue
		}

		if !strings.HasPrefix(line, "%") {
			continue
		}
		name, rest, _ := strings.Cut(line, " ")
		if name == "%begin" {
			f := strings.Fields(rest)
			if len(f) == 3 {
				flags, _ := strconv.Atoi(f[2])
				cur = &block{num: f[1], flags: flags}
			}
			continue
		}
		ctl.emit(parseEvent(name[1:], rest))
	}

	waitErr := ctl.cmd.Wait()
	ctl.mu.Lock()
	ctl.closed = true
	ctl.err = errors.New("control client exited")
	if msg := strings.TrimSpace(ctl.stderr.String()); msg != "" {
		ctl.err = fmt.Errorf("control client exited: %s", msg)
	} else if waitErr != nil {
		ctl.err = fmt.Errorf("control client exited: %w", waitErr)
	}
	for _, ch := range ctl.pending {
		ch <- reply{err: ctl.err}
	}
	ctl.pending = nil
	ctl.mu.Unlock()
	close(ctl.events)
	close(ctl.done)
}

// blockEnd reports whether line is the "%end|%error <ts> <num> <flags>"
// terminating the block numbered num.
func blockEnd(line, num string) (string, bool) {
	f := strings.Fields(line)
	if len(f) != 4 || (f[0] != "%end" && f[0] != "%error") || f[2] != num {
		return "", false
	}
	return f[0], true
}

func (ctl *Control) deliver(r reply) {
	ctl.mu.Lock()
	defer ctl.mu.Unlock()
	if len(ctl.pending) == 0 {
		return
	}
	ch := ctl.pending[0]
	ctl.pending = ctl.pending[1:]
	ch <- r
}

func (ctl *Control) emit(ev Event) {
	select {
	case ctl.events <- ev:
	default:
	}
}

func parseEvent(kind, rest string) Event {
	if kind == EventSubscriptionChanged {
		head, value, ok := strings.Cut(rest, " : ")
		if !ok {
			// An empty value leaves "... :" with nothing after it.
			head, ok = strings.CutSuffix(rest, " :")
		}
		if ok {
			return Event{Kind: kind, Args: append(strings.Fields(head), value)}
		}
	}
	return Event{Kind: kind, Args: strings.Fields(rest)}
}
