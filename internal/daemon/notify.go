package daemon

// This file holds what follows a status change (spec §6.5, §6.9): commit
// (auto-seen, persist, record non-hook state changes, notifications), the
// notification worker and the per-pane @adhoc_label border labels.

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/notify"
	"github.com/ChahwanSong/adhoc/internal/screen"
	"github.com/ChahwanSong/adhoc/internal/status"
	"github.com/ChahwanSong/adhoc/internal/tmux"
)

const (
	// noteQueue bounds pending notifications; when full, new ones are
	// dropped (notifications are best effort and debounced anyway).
	noteQueue = 64
	// clientListTimeout bounds the list-clients call made per notification.
	clientListTimeout = 2 * time.Second
	// messageDuration is how long the tmux message stays (ms).
	messageDuration = "4000"
	// maxNoteBody caps the LastMessage excerpt of a "done" notification.
	maxNoteBody = 120
	// defaultDoneGrace delays a "done" notification: a Stop whose
	// subagents already finished is followed within a second or two by the
	// automatic <task-notification> turns, which cancel it (Review Focus
	// 2); only the final Stop then notifies.
	defaultDoneGrace = 3 * time.Second
	// defaultNeedsInputGrace delays a needs_input notification so the async
	// PermissionRequest hook, which names the tool, can land after a
	// sessions-json "waiting" that only says "permission prompt".
	defaultNeedsInputGrace = 400 * time.Millisecond
)

// note is one pending notification.
type note struct {
	session, kind, title, body string
}

// NewNotifier returns a Notifier for the [notify] config that writes to the
// ttys of tm's attached clients and shows a tmux message on each of them.
// Control-mode clients (no tty) are skipped.
func NewNotifier(cfg config.NotifyConfig, tm *tmux.Client) *notify.Notifier {
	clients := func() []tmux.ClientInfo {
		ctx, cancel := context.WithTimeout(context.Background(), clientListTimeout)
		defer cancel()
		cs, err := tm.ListClients(ctx)
		if err != nil {
			return nil
		}
		out := cs[:0]
		for _, c := range cs {
			if strings.HasPrefix(c.TTY, "/dev/") {
				out = append(out, c)
			}
		}
		return out
	}
	return &notify.Notifier{
		Bell:   cfg.Bell,
		OSC777: cfg.OSC777,
		Toast:  cfg.WindowsToast,
		TTYs: func() []string {
			var ttys []string
			for _, c := range clients() {
				ttys = append(ttys, c.TTY)
			}
			return ttys
		},
		TmuxMessage: func(msg string) error {
			cs := clients()
			if len(cs) == 0 {
				return nil
			}
			cmds := make([][]string, 0, len(cs))
			for _, c := range cs {
				// display-message expands formats: escape the text.
				cmds = append(cmds, []string{"display-message", "-c", c.Name, "-d", messageDuration, tmux.FormatLiteral(msg)})
			}
			ctx, cancel := context.WithTimeout(context.Background(), clientListTimeout)
			defer cancel()
			_, err := tm.Batch(ctx, cmds...)
			return err
		},
	}
}

// notifyLoop delivers queued notifications outside d.mu (Notify lists
// clients and runs tmux) until ctx is done.
func (d *Daemon) notifyLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case n := <-d.notes:
			if d.notifier != nil {
				d.notifier.Notify(n.session, n.kind, n.title, n.body)
			}
		}
	}
}

// commit finishes a status change of s from source: a Done turn of a
// session on screen (shown, or tiled in the grid) is marked seen, a session
// whose stored row changed is saved, a state change that did not come from
// a hook is recorded in the event log, and notification-worthy transitions
// are queued (needs_input and done after a short delay, see deferNote; none
// while d.muteNotes). before is snapshotOf(s) taken before the change.
// Callers hold d.mu.
func (d *Daemon) commit(ctx context.Context, s *session, before persisted, source string) {
	if s.info.State == status.Done && d.seenOnScreen(ctx, s) {
		// The user is looking at it: a finished turn needs no attention
		// (not while no terminal is attached: viewer.go).
		s.info = status.MarkSeen(s.info)
	}
	if !snapshotOf(s).storedEqual(before) {
		d.save(ctx, s)
	}
	d.saveLastMessage(ctx, s, before.info.LastMessage)
	prev, next := before.info, s.info
	if prev.State == next.State && prev.Detail == next.Detail {
		return
	}
	d.noteInterrupted(ctx, s, prev, next)
	if prev.State == status.Working && next.State != status.Working {
		// A turn ended, possibly without a Stop (interrupted with Esc):
		// read its usage now rather than at the next Stop.
		d.requestUsage(s, "")
	}
	if source != sourceHook && source != sourceRestore && source != sourceSuspend {
		detail := string(next.State)
		if next.Detail != "" {
			detail += ": " + next.Detail
		}
		d.addEvent(ctx, s, time.Now(), eventKindStatus, detail+" ("+source+")")
	}
	if d.muteNotes {
		return
	}
	if kind, body, ok := noteFor(prev, next); ok {
		switch kind {
		case notify.KindDone:
			d.deferNote(s.rec.ID, kind, next.Since, d.doneGrace)
		case notify.KindNeedsInput:
			d.deferNote(s.rec.ID, kind, next.Since, d.needsInputGrace)
		default:
			d.queueNote(s, kind, body)
		}
	}
}

// queueNote hands a notification to notifyLoop (dropped when its queue is
// full). Callers hold d.mu.
func (d *Daemon) queueNote(s *session, kind, body string) {
	select {
	case d.notes <- note{session: s.rec.ID, kind: kind, title: "adhoc: " + s.rec.Name, body: body}:
	default:
	}
}

// deferNote queues the kind notification for session id after delay if
// the session is still in the state it entered at since (Since unchanged:
// no state change in between) and the state still warrants it; the body
// is built then, from the newest status. A "done" followed by an automatic
// turn, or a needs_input answered at once, is thus never announced.
func (d *Daemon) deferNote(id, kind string, since time.Time, delay time.Duration) {
	time.AfterFunc(delay, func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		if !d.ready || d.closed {
			return
		}
		for _, s := range d.sessions {
			if s.rec.ID != id {
				continue
			}
			if !s.info.Since.Equal(since) {
				return
			}
			if body, ok := pendingBody(kind, s.info); ok {
				d.queueNote(s, kind, body)
			}
			return
		}
	})
}

// pendingBody is the body of a deferred kind notification for info, or
// false when info no longer warrants it.
func pendingBody(kind string, info status.Info) (string, bool) {
	switch {
	case kind == notify.KindNeedsInput && info.State == status.NeedsInput:
		return needsInputText(info), true
	case kind == notify.KindDone && info.State == status.Done && info.Unread:
		return doneText(info), true
	}
	return "", false
}

// genericNeedsInput are needs_input details that do not say what the
// session waits for (sessions-json waitingFor, screen patterns).
var genericNeedsInput = map[string]bool{"": true, "permission": true, "permission prompt": true}

// needsInputText describes a needs_input status: its detail, naming the
// tool when the detail is generic and hooks reported one (as the sidebar
// does).
func needsInputText(info status.Info) string {
	switch {
	case info.Tool == status.ToolAskUserQuestion && (genericNeedsInput[info.Detail] || info.Detail == "input needed"):
		return status.DetailQuestion
	case info.Tool != "" && genericNeedsInput[info.Detail]:
		return "permission: " + info.Tool
	}
	if info.Detail == screen.KindTrust {
		// Field demo core I6: a bare "trust" said nothing.
		return "trust: claude asks whether to trust this folder"
	}
	return orDefault(info.Detail, "needs input")
}

func doneText(info status.Info) string {
	return orDefault(clipBytes(oneLine(info.LastMessage), maxNoteBody), "finished")
}

// noteFor decides whether the transition prev -> next notifies (spec §6.5):
// entering needs_input, an unread done (Unread implies the session is not
// shown), entering error, or an abnormal exit.
func noteFor(prev, next status.Info) (kind, body string, ok bool) {
	switch next.State {
	case status.NeedsInput:
		if prev.State != status.NeedsInput {
			return notify.KindNeedsInput, needsInputText(next), true
		}
	case status.Done:
		if next.Unread && !(prev.State == status.Done && prev.Unread) {
			return notify.KindDone, doneText(next), true
		}
	case status.Error:
		if prev.State != status.Error {
			return notify.KindError, orDefault(next.Detail, "error"), true
		}
	case status.Exited:
		if crashed(next.Detail) && !(prev.State == status.Exited && crashed(prev.Detail)) {
			return notify.KindCrashed, "exited: " + next.Detail, true
		}
	}
	return "", "", false
}

// crashed reports whether an Exited detail written by status.ApplyDeath
// ("exit N", "signal N") is abnormal. Hook reasons (SessionEnd) and "not
// running" are not crashes.
func crashed(detail string) bool {
	var n int
	if _, err := fmt.Sscanf(detail, "exit %d", &n); err == nil {
		return n != 0
	}
	if _, err := fmt.Sscanf(detail, "signal %d", &n); err == nil {
		return n != 0
	}
	return false
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// label is the border label of s in two parts, the name with its git
// branch ("<name>[ · ⎇ main* ↑1]") and the rest (" · <state>[ · ↯n]"),
// with '#' doubled (pane-border-format interprets "#[...]" in the expanded
// value). The border cuts only the first part to fit, branch first. The
// branch is not in the rest: the border colours the label by matching
// state words there, which a branch named "fix-error" would match.
func (d *Daemon) label(s *session) (name, rest string) {
	rest = " · " + strings.ReplaceAll(string(s.info.State), "_", " ")
	if n := len(s.info.Subagents); n > 0 {
		rest += fmt.Sprintf(" · %s%d", d.icons.Subagent, n)
	}
	rest += d.windowLabel(s)
	name = oneLine(s.rec.Name)
	if b := gitLabel(d.icons, d.gitView(s)); b != "" {
		name += " · " + b
	}
	return tmux.FormatLiteral(name), tmux.FormatLiteral(rest)
}

// syncLabels sets @adhoc_label and @adhoc_label_state on every live
// session pane whose label changed. Callers hold d.mu.
func (d *Daemon) syncLabels(ctx context.Context) {
	var cmds [][]string
	want := map[string]string{}
	for _, s := range d.sessions {
		if s.missing || s.rec.PaneID == "" {
			continue
		}
		name, rest := d.label(s)
		l := name + "\x00" + rest
		want[s.rec.PaneID] = l
		if d.labels[s.rec.PaneID] != l {
			cmds = append(cmds, setPaneCmd(s.rec.PaneID, tmux.OptLabel, name),
				setPaneCmd(s.rec.PaneID, tmux.OptLabelState, rest))
		}
	}
	cmds = append(cmds, d.sshLabels(want)...)
	for pane := range d.labels {
		if _, ok := want[pane]; !ok {
			delete(d.labels, pane)
		}
	}
	if len(cmds) == 0 {
		return
	}
	if _, err := d.tm.Batch(ctx, cmds...); err != nil {
		// A pane vanished between listing and now; retry next publish.
		d.logOnce("set pane labels: %v", err)
		return
	}
	for pane, l := range want {
		d.labels[pane] = l
	}
}
