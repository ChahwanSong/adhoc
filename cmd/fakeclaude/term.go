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
)

type inputEvent struct {
	kind evKind
	r    rune
	line string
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
	lastStatus string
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
				ch <- inputEvent{kind: evLine, line: sc.Text()}
			}
			return
		}
		rd := bufio.NewReader(os.Stdin)
		for {
			r, _, err := rd.ReadRune()
			if err != nil {
				return
			}
			switch {
			case r == '\r' || r == '\n':
				ch <- inputEvent{kind: evEnter}
			case r == 0x7f || r == 0x08:
				ch <- inputEvent{kind: evBackspace}
			case r == 0x03 || r == 0x15:
				ch <- inputEvent{kind: evClear}
			case r == 0x04:
				ch <- inputEvent{kind: evCtrlD}
			case r == 0x1b:
				skipEscape(rd)
			case r >= 0x20 && r != utf8.RuneError:
				ch <- inputEvent{kind: evRune, r: r}
			}
		}
	}()
	return ch
}

// skipEscape drops an escape sequence (arrow keys, Alt+key, ...). A lone
// ESC arrives with nothing buffered after it, because terminals and tmux
// write whole sequences at once.
func skipEscape(rd *bufio.Reader) {
	if rd.Buffered() == 0 {
		return
	}
	next, err := rd.ReadByte()
	if err != nil {
		return
	}
	switch next {
	case '[':
		for {
			c, err := rd.ReadByte()
			if err != nil || (c >= 0x40 && c <= 0x7e) {
				return
			}
		}
	case 'O':
		_, _ = rd.ReadByte()
	}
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

// statusLine borrows real claude's wording so screen-pattern code can be
// exercised against the fake.
func statusLine(s *session) string {
	switch {
	case s.status == "busy":
		return "✻ Working… (esc to interrupt)"
	case s.status == "waiting" && s.waitingFor == "permission prompt":
		return "Do you want to proceed? ❯ 1. Yes  3. No  (y/n)"
	case s.status == "waiting":
		return "waiting: " + s.waitingFor
	default:
		return "status: " + s.status
	}
}

func (t *terminal) render(s *session) {
	if t.closed {
		return
	}
	if !t.tty {
		var b strings.Builder
		if t.lastStatus == "" {
			b.WriteString(header(s) + "\n")
		}
		for _, l := range t.lines[t.printed:] {
			b.WriteString(l + "\n")
		}
		t.printed = len(t.lines)
		if st := statusLine(s); st != t.lastStatus {
			b.WriteString(st + "\n")
			t.lastStatus = st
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
	b.WriteString(clip(header(s), w) + "\r\n")
	b.WriteString(clip(statusLine(s), w) + "\r\n")
	b.WriteString(strings.Repeat("─", min(w, 60)) + "\r\n")
	room := max(0, h-5)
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
