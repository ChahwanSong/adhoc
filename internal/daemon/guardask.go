package daemon

import (
	"context"
	"time"

	"github.com/ChahwanSong/adhoc/internal/hook"
)

// eventKindGuardAsk is the event of a guard ask in an interactive session
// (v0.11): the guard hook spools a hook.GuardAsk after it prints the ask,
// and the daemon drains it on its tick. The events show which asks users
// hit, so false positives and repeated maintenance asks can be measured.
const eventKindGuardAsk = "guard-ask"

// Rate limits of guard-ask events: one per session and summary per
// guardAskRepeat, at most guardAskPerHour per session per hour.
const (
	guardAskRepeat  = time.Minute
	guardAskPerHour = 120
	guardAskSeenMax = 512
)

// guardAskLimit is the rate limiter's state.
type guardAskLimit struct {
	seen map[string]time.Time  // session id + summary -> last recorded
	hour map[string]*askBucket // session id -> this hour's count
}

type askBucket struct {
	start time.Time
	n     int
}

// allow reports whether an ask of session sid with summary at ts is
// recorded, and counts it.
func (l *guardAskLimit) allow(sid, summary string, ts time.Time) bool {
	if l.seen == nil {
		l.seen, l.hour = map[string]time.Time{}, map[string]*askBucket{}
	}
	key := sid + "\x00" + summary
	if last, ok := l.seen[key]; ok && ts.Sub(last) < guardAskRepeat && ts.Sub(last) > -guardAskRepeat {
		return false
	}
	b := l.hour[sid]
	if b == nil || ts.Sub(b.start) >= time.Hour || ts.Before(b.start) {
		b = &askBucket{start: ts}
		l.hour[sid] = b
	}
	if b.n >= guardAskPerHour {
		return false
	}
	b.n++
	if len(l.seen) >= guardAskSeenMax {
		for k, t := range l.seen {
			if ts.Sub(t) >= guardAskRepeat {
				delete(l.seen, k)
			}
		}
		if len(l.seen) >= guardAskSeenMax {
			clear(l.seen)
		}
	}
	l.seen[key] = ts
	return true
}

// guardAskDetail is the event detail of a GuardAsk: "asked: <summary>",
// the subagent that asked and Claude's permission mode.
func guardAskDetail(ev hook.Event) string {
	d := "asked: " + oneLine(ev.Message)
	if ev.AgentID != "" {
		t := oneLine(ev.AgentType)
		if t == "" {
			t = short(ev.AgentID)
		}
		d += " (subagent " + t + ")"
	}
	mode := oneLine(ev.PermissionMode)
	if mode == "" {
		mode = "unknown"
	}
	return d + " [mode " + mode + "]"
}

// ingestGuardAsk records the GuardAsk ev of session s (its own claude):
// an event, rate-limited; no status change, nothing else. Callers hold
// d.mu.
func (d *Daemon) ingestGuardAsk(ctx context.Context, s *session, ev hook.Event) {
	if !d.asks.allow(s.rec.ID, ev.Message, ev.Time()) {
		return
	}
	d.addEvent(ctx, s, ev.Time(), eventKindGuardAsk, guardAskDetail(ev))
}
