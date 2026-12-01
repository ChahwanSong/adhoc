package daemon

import (
	"context"
	"strings"
	"time"
)

// A session on screen (shown in the slot or tiled in the grid) is only
// seen when someone looks at the screen: a turn that finishes there while
// no terminal is attached (M-q, the terminal closed) is a result the user
// has not seen, so it stays unread (✓, the chip, M-u) and notifies like a
// hidden session's (field demo core I2: such a turn counted as read, with
// no notification in exactly the "closed the terminal" case).

const (
	// viewerCacheTTL is how long a viewerAttached answer is reused: commit
	// asks for every change of a shown Done session.
	viewerCacheTTL = 2 * time.Second
	// viewerListTimeout bounds the list-clients call behind it.
	viewerListTimeout = 500 * time.Millisecond
)

// viewerState caches the last attached-client check (guarded by d.mu).
type viewerState struct {
	at       time.Time
	attached bool
}

// seenOnScreen reports whether s is on screen and someone can see it: an
// attached terminal client (control-mode clients have no /dev tty and do
// not count). Callers hold d.mu.
func (d *Daemon) seenOnScreen(ctx context.Context, s *session) bool {
	if !d.onScreen(s) {
		return false
	}
	if d.viewerAttached != nil {
		return d.viewerAttached(ctx)
	}
	return d.terminalAttached(ctx)
}

// terminalAttached is viewerAttached's default: whether tmux lists a
// client with a tty, cached for viewerCacheTTL. When tmux cannot answer it
// says yes (the behaviour before the check). Callers hold d.mu.
func (d *Daemon) terminalAttached(ctx context.Context) bool {
	now := time.Now()
	if !d.viewer.at.IsZero() && now.Sub(d.viewer.at) < viewerCacheTTL {
		return d.viewer.attached
	}
	if d.tm == nil {
		return true
	}
	ctx, cancel := context.WithTimeout(ctx, viewerListTimeout)
	defer cancel()
	cs, err := d.tm.ListClients(ctx)
	if err != nil {
		return true
	}
	attached := false
	for _, c := range cs {
		if strings.HasPrefix(c.TTY, "/dev/") {
			attached = true
			break
		}
	}
	d.viewer = viewerState{at: now, attached: attached}
	return attached
}
