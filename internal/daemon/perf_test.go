package daemon

import (
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/hook"
	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// pushRecorder collects the snapshots a subscriber receives, with their
// arrival times.
type pushRecorder struct {
	mu    sync.Mutex
	snaps []rpc.Snapshot
	at    []time.Time
	done  chan struct{}
}

func record(ch <-chan rpc.Snapshot) *pushRecorder {
	r := &pushRecorder{done: make(chan struct{})}
	go func() {
		defer close(r.done)
		for s := range ch {
			r.mu.Lock()
			r.snaps = append(r.snaps, s)
			r.at = append(r.at, time.Now())
			r.mu.Unlock()
		}
	}()
	return r
}

func (r *pushRecorder) get() ([]rpc.Snapshot, []time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]rpc.Snapshot(nil), r.snaps...), append([]time.Time(nil), r.at...)
}

// TestSnapshotCoalescing (plan Task 4): a burst of published snapshots
// reaches a subscriber at most once per snapshotGap (20/s), the newest is
// never lost, state.get answers the newest at once, and a change after a
// quiet spell goes out immediately.
func TestSnapshotCoalescing(t *testing.T) {
	t.Run("limiter", func(t *testing.T) {
		d := &Daemon{subs: map[int]chan rpc.Snapshot{}, pushGap: snapshotGap}
		ch, cancel := d.Subscribe()
		<-ch // the current snapshot, sent on subscribe
		r := record(ch)

		publish := func(seq uint64) {
			d.subMu.Lock()
			d.snap = rpc.Snapshot{Seq: seq, Version: strconv.FormatUint(seq, 10)}
			d.pushLocked()
			d.subMu.Unlock()
			if got := d.snapshot().Seq; got != seq {
				t.Fatalf("state.get answers Seq %d right after publishing %d", got, seq)
			}
		}
		const n = 200
		start := time.Now()
		for i := 1; i <= n; i++ {
			publish(uint64(i))
			time.Sleep(5 * time.Millisecond)
		}
		burst := time.Since(start)
		waitFor(t, time.Second, "the trailing push of the last snapshot", func() bool {
			snaps, _ := r.get()
			return len(snaps) > 0 && snaps[len(snaps)-1].Seq == n
		})
		snaps, at := r.get()
		if maxPushes := int(burst/snapshotGap) + 2; len(snaps) > maxPushes {
			t.Errorf("%d pushes for %d snapshots in %s, want at most %d (one per %s)", len(snaps), n, burst, maxPushes, snapshotGap)
		}
		if len(snaps) < 5 {
			t.Errorf("only %d pushes during a %s burst: the subscriber is starved", len(snaps), burst)
		}
		if snaps[0].Seq != 1 {
			t.Errorf("first push carries Seq %d, want 1 (leading edge)", snaps[0].Seq)
		}
		for i := 1; i < len(snaps); i++ {
			if snaps[i].Seq <= snaps[i-1].Seq {
				t.Errorf("push %d: Seq %d after %d", i, snaps[i].Seq, snaps[i-1].Seq)
			}
			// Arrival times carry the reader's scheduling jitter.
			if gap := at[i].Sub(at[i-1]); gap < snapshotGap-15*time.Millisecond {
				t.Errorf("pushes %d and %d only %s apart", i-1, i, gap)
			}
		}

		// Quiet, then one change: pushed at once, not after a gap.
		time.Sleep(2 * snapshotGap)
		before := len(snaps)
		t0 := time.Now()
		publish(n + 1)
		waitFor(t, time.Second, "the push after a quiet spell", func() bool {
			s, _ := r.get()
			return len(s) == before+1 && s[len(s)-1].Seq == n+1
		})
		_, at = r.get()
		if d := at[len(at)-1].Sub(t0); d > snapshotGap/2 {
			t.Errorf("a change after a quiet spell took %s to be pushed", d)
		}
		// No trailing push repeats it.
		time.Sleep(2 * snapshotGap)
		if s, _ := r.get(); len(s) != before+1 {
			t.Errorf("%d pushes after the single change, want %d", len(s), before+1)
		}

		// A pending trailing push after close sends nothing.
		publish(n + 2)
		publish(n + 3)
		d.subMu.Lock()
		for id, c := range d.subs {
			close(c)
			delete(d.subs, id)
		}
		d.subsClosed = true
		d.subMu.Unlock()
		<-r.done
		time.Sleep(2 * snapshotGap) // the trailing push must not panic on a closed channel
		cancel()
	})

	t.Run("hook burst", func(t *testing.T) {
		e := newEnv(t)
		e.startDaemon()
		id := e.newSession("burst")
		e.waitReady(id)
		sub, err := rpcDial(e)
		if err != nil {
			t.Fatal(err)
		}
		defer sub.Close()
		ch, err := sub.Subscribe(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		<-ch
		r := record(ch)

		// 400 hook events as fast as hook.ingest takes them, each naming a
		// new tool, so every one changes the snapshot.
		const n = 400
		start := time.Now()
		for i := range n {
			e.ingest(hook.Event{Event: hook.PreToolUse, TS: time.Now().UnixNano(), SID: id, ToolName: fmt.Sprintf("T%d", i)})
		}
		last := fmt.Sprintf("T%d", n-1)
		waitFor(t, 5*time.Second, "the last tool in a pushed snapshot", func() bool {
			snaps, _ := r.get()
			if len(snaps) == 0 {
				return false
			}
			v, ok := view(snaps[len(snaps)-1], id)
			return ok && v.Tool == last
		})
		elapsed := time.Since(start)
		if v, _ := view(e.state(), id); v.Tool != last {
			t.Errorf("state.get Tool = %q, want %q", v.Tool, last)
		}
		snaps, _ := r.get()
		// Status ticks publish too (every 500 ms), all within the limit.
		if maxPushes := int(elapsed/snapshotGap) + 2; len(snaps) > maxPushes {
			t.Errorf("%d pushes for %d hook events in %s, want at most %d", len(snaps), n, elapsed, maxPushes)
		}
		t.Logf("%d hook events in %s: %d pushes", n, elapsed.Round(time.Millisecond), len(snaps))
	})
}

func rpcDial(e *testEnv) (*rpc.Client, error) { return rpc.Dial(e.p.CtlSocket, 2*time.Second) }

// TestSessionsWarnAndPanePID: a session past limits.max_sessions_warn is
// created with a warning; the snapshot carries each live pane's pid (for
// doctor's live RSS estimate); the control-mode client serves the pane
// list, and the buffered event log is complete when session.events reads
// it and after a daemon restart.
func TestSessionsWarnAndPanePID(t *testing.T) {
	e := newEnv(t)
	e.cfg.Limits.MaxSessionsWarn = 1
	e.startDaemon()
	var first, second rpc.NewResult
	e.mustCall(rpc.MethodSessionNew, rpc.NewParams{Name: "one", Cwd: e.cwd}, &first)
	if first.Warning != "" {
		t.Errorf("first session warned: %q", first.Warning)
	}
	e.mustCall(rpc.MethodSessionNew, rpc.NewParams{Name: "two", Cwd: e.cwd}, &second)
	if !strings.Contains(second.Warning, "2 sessions open (limits.max_sessions_warn = 1)") {
		t.Errorf("second session warning = %q", second.Warning)
	}
	e.waitReady(second.ID)
	pane := e.paneOf(second.ID)
	if v, _ := view(e.state(), second.ID); v.PanePID == 0 || v.PanePID != pane.PID {
		t.Errorf("PanePID = %d, pane pid %d", v.PanePID, pane.PID)
	}
	waitFor(t, 5*time.Second, "the control-mode client", func() bool { return e.d.control() != nil })

	for i := range 5 {
		e.ingest(hook.Event{Event: hook.PreToolUse, TS: time.Now().UnixNano(), SID: second.ID, ToolName: fmt.Sprintf("Buffered%d", i)})
	}
	has := func(evs []rpc.EventView, detail string) bool {
		for _, ev := range evs {
			if strings.Contains(ev.Detail, detail) {
				return true
			}
		}
		return false
	}
	waitFor(t, 5*time.Second, "the buffered events in session.events", func() bool {
		return has(e.events(second.ID, 50), "Buffered4")
	})
	e.ingest(hook.Event{Event: hook.PreToolUse, TS: time.Now().UnixNano(), SID: second.ID, ToolName: "BeforeStop"})
	e.waitState("the last tool", 5*time.Second, func(s rpc.Snapshot) bool {
		v, _ := view(s, second.ID)
		return v.Tool == "BeforeStop"
	})
	e.stopDaemon() // flushes the buffer
	e.startDaemon()
	if !has(e.events(second.ID, 50), "BeforeStop") {
		t.Errorf("event buffered at shutdown lost: %+v", e.events(second.ID, 50))
	}
}
