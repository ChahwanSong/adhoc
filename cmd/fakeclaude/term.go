package main

import (
	"bufio"
	"fmt"
	"os"
	"strings"
	"unicode/utf8"

	"golang.org/x/term"
)

type evKind int

const (
	evRune evKind = iota
	evEnter
	evBackspace
	evClear // Ctrl-C or Ctrl-U: discard the current input
	evCtrlD
	evLine // a whole line from a non-tty stdin
	evKey  // a named key without a line-editing meaning (arrows, Escape, ...)
)

// inputEvent is one key (tty) or line (pipe). name is the key in tmux
// send-keys spelling ("Down", "Enter", "Escape", "C-c", "a", ...); for
// evLine it is the line itself.
type inputEvent struct {
	kind evKind
	r    rune
	line string
	name string
}

// terminal is a minimal line editor and screen. On a tty it runs in raw
// mode on the alternate screen and redraws everything on each change; on a
// pipe it reads lines and prints output append-only.
type terminal struct {
	tty        bool
	fd         int
	saved      *term.State
	buf        []rune
	lines      []string
	printed    int
	headerDone bool
	lastBlock  string
	closed     bool
}

const maxLines = 500

func newTerminal() (*terminal, error) {
	t := &terminal{fd: int(os.Stdin.Fd())}
	t.tty = term.IsTerminal(t.fd)
	if t.tty {
		saved, err := term.MakeRaw(t.fd)
		if err != nil {
			return nil, err
		}
		t.saved = saved
		os.Stdout.WriteString("\x1b[?1049h")
	}
	return t, nil
}

// start reads stdin in a goroutine; the channel closes on EOF or error.
func (t *terminal) start() <-chan inputEvent {
	ch := make(chan inputEvent, 64)
	go func() {
		defer close(ch)
		if !t.tty {
			sc := bufio.NewScanner(os.Stdin)
			for sc.Scan() {
				ch <- inputEvent{kind: evLine, line: sc.Text(), name: sc.Text()}
			}
			return
		}
		rd := bufio.NewReader(os.Stdin)
		for {
			ev, err := readKey(rd)
			if err != nil {
				return
			}
			if ev.name != "" {
				ch <- ev
			}
		}
	}()
	return ch
}

// readKey decodes one key from a raw-mode tty. Unprintable keys without a
// name come back with an empty name and are dropped by the caller.
func readKey(rd *bufio.Reader) (inputEvent, error) {
	r, _, err := rd.ReadRune()
	if err != nil {
		return inputEvent{}, err
	}
	switch {
	case r == '\r' || r == '\n':
		return inputEvent{kind: evEnter, name: "Enter"}, nil
	case r == 0x7f || r == 0x08:
		return inputEvent{kind: evBackspace, name: "BSpace"}, nil
	case r == 0x03:
		return inputEvent{kind: evClear, name: "C-c"}, nil
	case r == 0x15:
		return inputEvent{kind: evClear, name: "C-u"}, nil
	case r == 0x04:
		return inputEvent{kind: evCtrlD, name: "C-d"}, nil
	case r == 0x1b:
		return inputEvent{kind: evKey, name: readEscape(rd)}, nil
	case r >= 0x20 && r != utf8.RuneError:
		return inputEvent{kind: evRune, r: r, name: string(r)}, nil
	}
	return inputEvent{}, nil
}

// readEscape names the key whose escape sequence started with ESC. A lone
// ESC arrives with nothing buffered after it, because terminals and tmux
// write whole sequences at once. Arrow keys come as CSI (ESC [ A) or, in
// application cursor mode, SS3 (ESC O A); other sequences are "Unknown".
func readEscape(rd *bufio.Reader) string {
	if rd.Buffered() == 0 {
		return "Escape"
	}
	next, err := rd.ReadByte()
	if err != nil {
		return "Escape"
	}
	arrow := func(c byte) string {
		switch c {
		case 'A':
			return "Up"
		case 'B':
			return "Down"
		case 'C':
			return "Right"
		case 'D':
			return "Left"
		}
		return "Unknown"
	}
	switch next {
	case 0x1b: // Escape pressed twice, or Escape then a sequence
		_ = rd.UnreadByte()
		return "Escape"
	case '[':
		for {
			c, err := rd.ReadByte()
			if err != nil {
				return "Unknown"
			}
			if c >= 0x40 && c <= 0x7e {
				return arrow(c)
			}
		}
	case 'O':
		c, err := rd.ReadByte()
		if err != nil {
			return "Unknown"
		}
		return arrow(c)
	}
	return "M-" + string(rune(next))
}

// handle applies an input event to the line buffer and returns a completed
// line.
func (t *terminal) handle(ev inputEvent) (string, bool) {
	switch ev.kind {
	case evLine:
		return ev.line, true
	case evRune:
		t.buf = append(t.buf, ev.r)
	case evBackspace:
		if len(t.buf) > 0 {
			t.buf = t.buf[:len(t.buf)-1]
		}
	case evClear:
		t.buf = nil
	case evEnter:
		line := string(t.buf)
		t.buf = nil
		return line, true
	}
	return "", false
}

func (t *terminal) empty() bool { return len(t.buf) == 0 }

func (t *terminal) echo(line string) {
	t.lines = append(t.lines, line)
	if over := len(t.lines) - maxLines; over > 0 {
		t.lines = t.lines[over:]
		t.printed = max(0, t.printed-over)
	}
}

func header(s *session) string {
	name := s.name
	if name == "" {
		name = "(unnamed)"
	}
	short := s.id
	if len(short) > 8 {
		short = short[:8]
	}
	return fmt.Sprintf("fakeclaude %s %s", name, short)
}

// view is what the app wants on screen.
type view struct {
	header string
	status []string // lines under the header (claude's spinner, dialogs)
	// dialog, when non-nil, replaces the whole screen (the trust dialog
	// comes before claude's normal UI).
	dialog []string
}

func (t *terminal) clearLines() {
	t.lines, t.printed = nil, 0
}

func (t *terminal) render(v view) {
	if t.closed {
		return
	}
	block := v.status
	if v.dialog != nil {
		block = v.dialog
	}
	if !t.tty {
		var b strings.Builder
		if !t.headerDone && v.dialog == nil {
			b.WriteString(v.header + "\n")
			t.headerDone = true
		}
		for _, l := range t.lines[t.printed:] {
			b.WriteString(l + "\n")
		}
		t.printed = len(t.lines)
		if key := strings.Join(block, "\n"); key != t.lastBlock {
			for _, l := range block {
				b.WriteString(l + "\n")
			}
			t.lastBlock = key
		}
		os.Stdout.WriteString(b.String())
		return
	}
	w, h, err := term.GetSize(int(os.Stdout.Fd()))
	if err != nil || w <= 0 || h <= 0 {
		w, h = 80, 24
	}
	var b strings.Builder
	b.WriteString("\x1b[H\x1b[2J")
	if v.dialog != nil {
		for i, l := range v.dialog {
			if i > 0 {
				b.WriteString("\r\n")
			}
			b.WriteString(clip(l, w))
		}
		os.Stdout.WriteString(b.String())
		return
	}
	b.WriteString(clip(v.header, w) + "\r\n")
	for _, l := range v.status {
		b.WriteString(clip(l, w) + "\r\n")
	}
	b.WriteString(strings.Repeat("─", min(w, 60)) + "\r\n")
	room := max(0, h-4-len(v.status))
	start := max(0, len(t.lines)-room)
	for _, l := range t.lines[start:] {
		b.WriteString(clip(l, w) + "\r\n")
	}
	b.WriteString("\r\n❯ " + string(t.buf))
	os.Stdout.WriteString(b.String())
}

func clip(s string, w int) string {
	r := []rune(s)
	if len(r) <= w {
		return s
	}
	return string(r[:w])
}

// close leaves the alternate screen and restores the tty mode.
func (t *terminal) close() {
	if t.tty && !t.closed {
		os.Stdout.WriteString("\x1b[?1049l")
	}
	t.restore()
}

func (t *terminal) restore() {
	if t.tty && !t.closed {
		_ = term.Restore(t.fd, t.saved)
	}
	t.closed = true
}
