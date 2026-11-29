// Package notify delivers session notifications (spec §6.5): a tmux
// message, BEL and OSC 777/9 written straight to every client tty, and an
// optional Windows toast under WSL. Notifications are debounced per
// (session, kind).
package notify

import (
	"os"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
)

// Notification kinds.
const (
	KindNeedsInput = "needs_input" // the session entered needs_input
	KindDone       = "done"        // a turn finished in a session that is not shown
	KindError      = "error"       // StopFailure and similar
	KindCrashed    = "crashed"     // the session exited abnormally

	// Flow engine kinds (v0.8); their "session" is "flow:<id>".
	KindFlowDone     = "flow_done"             // every task of the flow is done
	KindFlowFailed   = "flow_failed"           // a task failed or the flow stopped with an error
	KindFlowApproval = "flow_needs_approval"   // a task waits for a permission approval
	KindFlowBudget   = "flow_budget_exhausted" // the flow's budget ran out before every task ran
	KindFlowStalled  = "flow_stalled"          // a worker was stopped for printing nothing (or running too long)
)

// DebounceWindow is the minimum gap between two notifications of the same
// kind for the same session.
const DebounceWindow = 10 * time.Second

// ToastTimeout bounds one powershell.exe toast invocation.
const ToastTimeout = 10 * time.Second

// Length caps (in runes) applied after sanitising. Terminals and toasts
// show a line or two; longer text only costs bytes on every tty.
const (
	maxTitle = 80
	maxBody  = 240
)

// Notifier sends notifications. Configure the exported fields before the
// first Notify; the zero value of the unexported state is ready to use and
// Notify is safe for concurrent use.
type Notifier struct {
	// Bell writes BEL ("\a") to every client tty.
	Bell bool
	// OSC777 writes both OSC 777 ("\x1b]777;notify;<title>;<body>\a") and
	// OSC 9 ("\x1b]9;<title>: <body>\a") to every client tty.
	OSC777 bool
	// Toast shows a Windows toast via powershell.exe (only effective when
	// WSLToastAvailable).
	Toast bool
	// TTYs returns the client tty paths (e.g. from tmux list-clients
	// #{client_tty}); nil = no tty output.
	TTYs func() []string
	// TmuxMessage shows a message on the tmux clients (display-message);
	// nil = none. The text is plain (control characters removed) but NOT
	// format-escaped: display-message expands formats, so the
	// implementation must pass it through tmux.FormatLiteral.
	TmuxMessage func(string) error
	// Now is the clock; nil = time.Now.
	Now func() time.Time

	mu     sync.Mutex
	last   map[[2]string]time.Time // (sessionID, kind) -> last sent
	toasts sync.WaitGroup          // background toasts (Wait)
}

// Notify sends one notification through every enabled path. Control
// characters are stripped from title and body, ';' in the title becomes
// ',' (it separates the OSC 777 fields, and "9;<n>;" is an OSC 9
// sub-command), and both are length-capped. It returns false, sending nothing, when the same
// (sessionID, kind) was notified less than DebounceWindow ago. Delivery
// errors are not reported: notifications are best effort.
//
// The tmux message and tty writes happen synchronously (tty writes are
// non-blocking); the toast runs in the background.
func (n *Notifier) Notify(sessionID, kind, title, body string) bool {
	if !n.admit(sessionID, kind) {
		return false
	}
	title = clip(strings.ReplaceAll(sanitize(title), ";", ","), maxTitle)
	body = clip(sanitize(body), maxBody)

	if n.TmuxMessage != nil {
		msg := title
		if body != "" {
			msg += ": " + body
		}
		_ = n.TmuxMessage(msg)
	}
	if payload := n.ttyPayload(title, body); payload != "" && n.TTYs != nil {
		for _, tty := range n.TTYs() {
			writeTTY(tty, payload)
		}
	}
	if n.Toast && toastAvailable() {
		n.toasts.Go(func() { showToast(title, body) })
	}
	return true
}

// Wait blocks until the toasts started by Notify have finished (each is
// bounded by ToastTimeout). A short-lived caller such as `adhoc notify
// test` calls it before exiting; a daemon never needs to.
func (n *Notifier) Wait() { n.toasts.Wait() }

// admit applies the debounce: it records now for (sessionID, kind) and
// reports true, or reports false when the previous notification is less
// than DebounceWindow old. A clock that went backwards admits (and
// restarts the window) rather than suppressing forever.
func (n *Notifier) admit(sessionID, kind string) bool {
	now := time.Now()
	if n.Now != nil {
		now = n.Now()
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.last == nil {
		n.last = make(map[[2]string]time.Time)
	}
	key := [2]string{sessionID, kind}
	if t, ok := n.last[key]; ok {
		if d := now.Sub(t); d >= 0 && d < DebounceWindow {
			return false
		}
	}
	n.last[key] = now
	// Forget expired entries so sessions that come and go do not grow the
	// map without bound. Cheap: one entry per live (session, kind).
	if len(n.last) > 64 {
		for k, t := range n.last {
			if now.Sub(t) >= DebounceWindow {
				delete(n.last, k)
			}
		}
	}
	return true
}

// ttyPayload is the byte string written to each client tty ("" = none).
func (n *Notifier) ttyPayload(title, body string) string {
	var b strings.Builder
	if n.OSC777 {
		b.WriteString("\x1b]777;notify;" + title + ";" + body + "\a")
		osc9 := title
		if body != "" {
			osc9 += ": " + body
		}
		b.WriteString("\x1b]9;" + osc9 + "\a")
	}
	if n.Bell {
		b.WriteString("\a")
	}
	return b.String()
}

// writeTTY writes payload to an existing tty (never creating a file). The
// descriptor is non-blocking so a stuck terminal cannot stall the daemon:
// a full output queue simply drops the notification.
func writeTTY(path, payload string) {
	if path == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|syscall.O_NOCTTY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return
	}
	_, _ = f.WriteString(payload)
	_ = f.Close()
}

// sanitize makes s safe to embed in a terminal escape sequence, a tmux
// message or a toast: invalid UTF-8 is replaced, tabs and newlines become
// spaces, every other control character (C0, DEL, C1) and Unicode format
// character that could reorder text is dropped, and runs of spaces are
// collapsed. The result is trimmed.
func sanitize(s string) string {
	s = strings.ToValidUTF8(s, string(utf8.RuneError))
	var b strings.Builder
	b.Grow(len(s))
	space := false
	for _, r := range s {
		switch {
		case r == '\t' || r == '\n' || r == '\r' || r == ' ':
			if !space && b.Len() > 0 {
				b.WriteByte(' ')
			}
			space = true
			continue
		case unicode.IsControl(r), isBidiControl(r):
			continue
		}
		b.WriteRune(r)
		space = false
	}
	return strings.TrimRight(b.String(), " ")
}

// isBidiControl reports the explicit directional formatting characters
// (they can visually reorder a notification).
func isBidiControl(r rune) bool {
	return (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) || r == 0x200e || r == 0x200f || r == 0x061c
}

// clip cuts s to at most n runes, ending with "…" when it was cut.
func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	rs := []rune(s)
	return strings.TrimRight(string(rs[:n-1]), " ") + "…"
}
