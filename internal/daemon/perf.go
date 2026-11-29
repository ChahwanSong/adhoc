package daemon

// Load shaping for many sessions (v0.9, plan Task 4; measured by
// TestPerf20Sessions in internal/e2e, build tag perf):
//
//   - Snapshot coalescing: subscribers (the sidebar, `adhoc watch`-style
//     clients) get at most one push per snapshotGap (20/s). The first
//     change after a quiet spell goes out at once; changes inside the gap
//     are folded into one trailing push of the newest snapshot, so the
//     latest state is never lost and never later than snapshotGap.
//     state.get always answers the newest snapshot.
//   - Hook bursts publish at most once per snapshotGap too (publishSoon):
//     building the snapshot, syncing border labels and the status line
//     cost more than applying the events. The session.context index is
//     still refreshed after every batch, since the sync hooks read it.
//   - The pane list every status tick and RPC reads (list-panes) comes
//     over the control-mode client instead of a tmux process each time.
//     Writes stay on Client.Batch: one process runs a whole batch in one
//     server loop pass, so tmux redraws the clients once (set-option
//     redraws every client, which over control mode would happen once per
//     command), and swap chains need the batch to be atomic.
//   - The event log is buffered and written in one transaction per flush
//     (every status tick, before session.events reads it, at shutdown),
//     instead of one WAL commit per hook event.

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/ChahwanSong/adhoc/internal/store"
	"github.com/ChahwanSong/adhoc/internal/tmux"
)

const (
	// snapshotGap is the shortest time between two snapshot pushes to
	// subscribers, and between two publishes caused by hook events: at
	// most 20 per second.
	snapshotGap = 50 * time.Millisecond
	// ctlTimeout bounds one command over the control-mode client; past it
	// the client is dropped (controlLoop reattaches) and the call falls
	// back to a tmux process.
	ctlTimeout = 2 * time.Second
	// eventFlushMax flushes the event buffer from addEvent once this many
	// rows wait (a burst between two ticks).
	eventFlushMax = 256
)

// pushLocked hands the published d.snap to the subscribers, at most once
// per d.pushGap. Callers hold d.subMu.
func (d *Daemon) pushLocked() {
	if d.pushArmed {
		return // the trailing push sends the newest snapshot
	}
	if wait := d.pushGap - time.Since(d.lastPush); wait > 0 {
		d.pushArmed = true
		time.AfterFunc(wait, d.trailingPush)
		return
	}
	d.sendLocked()
}

// trailingPush sends the snapshots published during the gap (the newest).
func (d *Daemon) trailingPush() {
	d.subMu.Lock()
	defer d.subMu.Unlock()
	d.pushArmed = false
	if d.subsClosed || d.snap.Seq == d.pushedSeq {
		return
	}
	d.sendLocked()
}

// sendLocked pushes d.snap to every subscriber (latest wins for slow
// readers). Callers hold d.subMu, which serialises every sender.
func (d *Daemon) sendLocked() {
	d.lastPush, d.pushedSeq = time.Now(), d.snap.Seq
	snap := d.snap
	for _, ch := range d.subs {
		select {
		case ch <- snap:
		default:
			// Drop the stale pending snapshot; senders hold d.subMu, so
			// the second send cannot block.
			select {
			case <-ch:
			default:
			}
			ch <- snap
		}
	}
}

// publishSoon publishes after hook events: at once when the last publish
// and the last push are at least d.pushGap old, else once at the end of
// the gap, when the push can go out with it (so a hook reaches the
// subscribers within one gap). Callers hold d.mu.
func (d *Daemon) publishSoon(ctx context.Context) {
	// The sync hooks (session.context) must see a re-keyed session now.
	d.publishCtxIndex()
	d.subMu.Lock()
	last := d.lastPush
	d.subMu.Unlock()
	if d.lastPublish.After(last) {
		last = d.lastPublish
	}
	wait := d.pushGap - time.Since(last)
	if wait <= 0 {
		d.publishLocked(ctx)
		return
	}
	d.publishDue = true
	if d.publishArmed {
		return
	}
	d.publishArmed = true
	time.AfterFunc(wait, func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.publishArmed = false
		if d.publishDue && d.ready && !d.closed && ctx.Err() == nil {
			d.publishLocked(ctx)
		}
	})
}

// livePanePID is the pid of s's live pane process, 0 when the pane is dead
// or missing. Callers hold d.mu.
func (d *Daemon) livePanePID(s *session) int {
	if s.dead || s.missing || s.rec.PaneID == "" {
		return 0
	}
	if p, ok := paneByID(d.panes, s.rec.PaneID); ok && !p.Dead {
		return p.PID
	}
	return 0
}

// control returns the attached control-mode client, or nil.
func (d *Daemon) control() *tmux.Control { return d.ctl.Load() }

// dropControl forgets ctl after a failed command and closes it, so
// controlLoop attaches a fresh one.
func (d *Daemon) dropControl(ctl *tmux.Control, err error) {
	if d.ctl.CompareAndSwap(ctl, nil) {
		d.log.Printf("control client: %v; using tmux processes until it reattaches", err)
		go ctl.Close()
	}
}

// queryPanes lists every pane, over the control-mode client when one is
// attached.
func (d *Daemon) queryPanes(ctx context.Context) ([]tmux.Pane, error) {
	if ctl := d.control(); ctl != nil {
		cctx, cancel := context.WithTimeout(ctx, ctlTimeout)
		panes, err := ctl.ListPanes(cctx)
		cancel()
		if err == nil {
			return panes, nil
		}
		if ctx.Err() != nil {
			return nil, err
		}
		d.dropControl(ctl, err)
	}
	return d.tm.ListPanes(ctx)
}

// addEvent appends one row to s's event log (best effort): it is buffered
// and written by flushEvents. Callers hold d.mu.
func (d *Daemon) addEvent(ctx context.Context, s *session, ts time.Time, kind, detail string) {
	row := &store.Event{SessionID: s.rec.ID, TS: ts, Kind: kind, Detail: clipBytes(detail, maxEventDetail)}
	d.evMu.Lock()
	d.evBuf = append(d.evBuf, row)
	if d.evTouched == nil {
		d.evTouched = map[string]bool{}
	}
	d.evTouched[s.rec.ID] = true
	full := len(d.evBuf) >= eventFlushMax
	d.evMu.Unlock()
	if full {
		d.flushEvents(ctx)
	}
}

// flushEvents writes the buffered event rows in one transaction and prunes
// the log now and then. It holds d.evMu while writing, so a reader that
// flushes first (session.events) sees every row added before. It never
// takes d.mu.
func (d *Daemon) flushEvents(ctx context.Context) {
	d.evMu.Lock()
	defer d.evMu.Unlock()
	if len(d.evBuf) == 0 {
		return
	}
	rows := d.evBuf
	d.evBuf = nil
	// Rows are written even while the daemon stops (close flushes last).
	ctx = context.WithoutCancel(ctx)
	n, err := d.st.AddEvents(ctx, rows)
	d.evErr(err)
	before := d.eventsAdded
	d.eventsAdded += n
	if d.eventsAdded/pruneEvery != before/pruneEvery {
		// Only the sessions that got rows since the last prune can be
		// over the cap (startup prunes them all).
		ids := slices.Sorted(maps.Keys(d.evTouched))
		clear(d.evTouched)
		_, err := d.st.PruneSessionEvents(ctx, ids, store.MaxEventsPerSession)
		d.evErr(err)
	}
}

// evErr logs an event log error once until a different one occurs.
// Callers hold d.evMu.
func (d *Daemon) evErr(err error) {
	if err == nil || err.Error() == d.evLastErr {
		return
	}
	d.evLastErr = err.Error()
	d.log.Printf("event log: %v", err)
}
