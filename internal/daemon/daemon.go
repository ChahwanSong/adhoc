// Package daemon implements `adhoc daemon`, the single owner of adhoc state:
// it runs in the hidden "adhocd" tmux window, owns the SQLite store and every
// tmux mutation, keeps the main-window layout (sidebar + slot) intact, runs
// the session lifecycle and status loop, and serves the RPC socket
// (spec §5.1, §6.2–§6.4).
//
// Files: daemon.go (New/Run, wiring, loops, rpc.Handler), layout.go (main
// window build/repair, placeholder swap chain, resize sync), sessions.go
// (session lifecycle operations).
//
// Concurrency: d.mu serialises every tmux mutation and all in-memory state;
// RPC handlers and the status loop hold it for the whole operation, so tmux
// never sees interleaved swap chains. Subscribers are guarded by d.subMu,
// which is always taken after d.mu.
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/ChahwanSong/adhoc/internal/claude"
	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/paths"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/status"
	"github.com/ChahwanSong/adhoc/internal/store"
	"github.com/ChahwanSong/adhoc/internal/tmux"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

const (
	// tickInterval is the status loop period (plan Task 8). fsnotify events
	// on the sessions dir and control-mode events trigger extra ticks.
	tickInterval = 500 * time.Millisecond
	// minTickGap rate-limits ticks triggered by event storms (a terminal
	// resize produces a burst of %layout-change notifications).
	minTickGap = 20 * time.Millisecond
	// minSlotWidth: slot sizes narrower than this are never propagated to
	// the hidden session windows (spec §6.2).
	minSlotWidth = 20
)

var errServerGone = errors.New("daemon: tmux server is gone")

// Daemon is the adhoc state owner. It implements rpc.Handler.
type Daemon struct {
	p         paths.Paths
	cfg       config.Config
	version   string
	adhocBin  string
	claudeBin string
	st        *store.Store
	tm        *tmux.Client
	icons     theme.Icons
	log       *log.Logger
	logFile   io.Closer

	kick chan struct{} // cap 1: run the status loop now

	mu       sync.Mutex
	started  bool
	ready    bool // startup finished; handlers may act
	closed   bool
	stop     context.CancelCauseFunc
	sessions []*session // stable order: pinned, sort_order, created_at
	lay      layout
	panes    []tmux.Pane // last list-panes result
	focus    string
	respawns map[string]*backoff // role pane id -> respawn backoff
	nudged   map[string]bool     // dead panes already nudged with run-shell
	resizes  []time.Time         // recent resize batches (loop guard)
	globals  map[string]string   // last values written to tmux global options
	lastErr  string              // last logged tick error (deduplicated)

	subMu      sync.Mutex
	subs       map[int]chan rpc.Snapshot
	nextSub    int
	snap       rpc.Snapshot // last published
	subsClosed bool
}

// session is the in-memory view of one non-archived store row.
type session struct {
	rec     *store.Session
	info    status.Info
	dead    bool // pane dead (remain-on-exit) or missing
	missing bool // no pane carries this session's @adhoc_sid
}

var _ rpc.Handler = (*Daemon)(nil)

// New prepares a Daemon: it opens the store at p.DBFile and creates a tmux
// client for p.Socket, but touches neither tmux nor the RPC socket until Run.
// adhocBin is the absolute path of the adhoc binary used for pane commands
// (`<adhocBin> placeholder`, `<adhocBin> sidebar`). Claude is launched as
// p.ClaudeBinary(cfg.Claude.Binary).
func New(p paths.Paths, cfg config.Config, version string, adhocBin string) (*Daemon, error) {
	if p.Socket == "" {
		return nil, errors.New("daemon: empty tmux socket name")
	}
	if adhocBin == "" {
		exe, err := os.Executable()
		if err != nil {
			return nil, fmt.Errorf("daemon: adhoc binary: %w", err)
		}
		adhocBin = exe
	}
	if cfg.UI.SidebarWidth < config.MinSidebarWidth {
		cfg.UI.SidebarWidth = config.MinSidebarWidth
	}
	st, err := store.Open(p.DBFile)
	if err != nil {
		return nil, err
	}
	logger, closer := openLog(p.LogDir)
	return &Daemon{
		p:         p,
		cfg:       cfg,
		version:   version,
		adhocBin:  adhocBin,
		claudeBin: p.ClaudeBinary(cfg.Claude.Binary),
		st:        st,
		tm:        tmux.New(p.Socket),
		icons:     theme.IconSet(cfg.UI.Icons),
		log:       logger,
		logFile:   closer,
		kick:      make(chan struct{}, 1),
		focus:     rpc.FocusSidebar,
		respawns:  map[string]*backoff{},
		nudged:    map[string]bool{},
		globals:   map[string]string{},
		subs:      map[int]chan rpc.Snapshot{},
	}, nil
}

// openLog appends to <logDir>/daemon.log, falling back to stderr.
func openLog(dir string) (*log.Logger, io.Closer) {
	if dir != "" {
		if err := os.MkdirAll(dir, 0o700); err == nil {
			f, err := os.OpenFile(filepath.Join(dir, "daemon.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
			if err == nil {
				return log.New(f, "", log.LstdFlags|log.Lmicroseconds), f
			}
		}
	}
	return log.New(os.Stderr, "adhoc daemon: ", log.LstdFlags), io.NopCloser(nil)
}

// Run ensures/repairs the layout, reconciles sessions with live panes,
// starts the control client, the status loop and the RPC server on
// p.CtlSocket, and blocks until ctx is done or daemon.shutdown is called.
// It closes the store before returning.
func (d *Daemon) Run(ctx context.Context) error {
	d.mu.Lock()
	if d.started {
		d.mu.Unlock()
		return errors.New("daemon: Run called twice")
	}
	d.started = true
	ctx, cancel := context.WithCancelCause(ctx)
	d.stop = cancel
	d.mu.Unlock()
	defer d.close()
	defer cancel(nil)

	if err := d.startup(ctx); err != nil {
		return err
	}
	d.log.Printf("daemon %s started (pid %d, socket %s)", d.version, os.Getpid(), d.p.Socket)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); d.statusLoop(ctx) }()
	go func() { defer wg.Done(); d.controlLoop(ctx, cancel) }()

	serveErr := rpc.Serve(ctx, d.p.CtlSocket, d)
	if serveErr != nil {
		cancel(serveErr)
	}
	<-ctx.Done()
	wg.Wait()

	switch cause := context.Cause(ctx); {
	case serveErr != nil:
		return serveErr
	case errors.Is(cause, errServerGone):
		return cause
	}
	d.log.Printf("daemon stopped")
	return nil
}

// startup loads the store, repairs the layout and reconciles every session
// with the live panes (spec §5.1: the mapping is rebuilt from @adhoc_sid).
func (d *Daemon) startup(ctx context.Context) error {
	recs, err := d.st.ListSessions(ctx, false)
	if err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, rec := range recs {
		info := status.Info{
			State:  status.State(rec.Status),
			Detail: rec.StatusDetail,
			Unread: rec.Unread,
			Since:  rec.LastActiveAt,
		}
		if info.State == "" {
			info.State = status.Starting
		}
		if info.Since.IsZero() {
			info.Since = rec.UpdatedAt
		}
		d.sessions = append(d.sessions, &session{rec: rec, info: info})
	}
	d.sortSessions()
	if err := d.ensureLayout(ctx); err != nil {
		return err
	}
	procs, _ := claude.ReadSessionsDir(d.sessionsDir())
	d.observe(ctx, procs)
	d.syncSizes(ctx)
	d.ready = true
	d.publishLocked(ctx)
	return nil
}

// close releases the store, the log and every subscriber. It waits for any
// handler still holding d.mu.
func (d *Daemon) close() {
	d.mu.Lock()
	d.closed = true
	d.ready = false
	if err := d.st.Close(); err != nil {
		d.log.Printf("close store: %v", err)
	}
	d.mu.Unlock()
	d.subMu.Lock()
	for id, ch := range d.subs {
		close(ch)
		delete(d.subs, id)
	}
	d.subsClosed = true
	d.subMu.Unlock()
	_ = d.logFile.Close()
}

func (d *Daemon) sessionsDir() string { return filepath.Join(d.p.ClaudeHome, "sessions") }

// kickTick asks the status loop to run as soon as possible.
func (d *Daemon) kickTick() {
	select {
	case d.kick <- struct{}{}:
	default:
	}
}

// statusLoop runs tick every tickInterval and whenever the sessions dir
// changes or a tmux event kicks it.
func (d *Daemon) statusLoop(ctx context.Context) {
	w := newDirWatcher(d.sessionsDir())
	defer w.close()
	ticker := time.NewTicker(tickInterval)
	defer ticker.Stop()
	var last time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-d.kick:
		case ev := <-w.events():
			w.handle(ev)
		}
		if gap := time.Since(last); gap < minTickGap {
			select {
			case <-ctx.Done():
				return
			case <-time.After(minTickGap - gap):
			}
		}
		last = time.Now()
		w.ensure()
		d.tick(ctx)
	}
}

// tick is one status-loop pass: read the sessions dir, list panes, fold
// observations into each session, keep sizes in sync and publish.
func (d *Daemon) tick(ctx context.Context) {
	procs, err := claude.ReadSessionsDir(d.sessionsDir())
	if err != nil {
		d.logOnce("read sessions dir: %v", err)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.ready || ctx.Err() != nil {
		return
	}
	if err := d.refresh(ctx); err != nil {
		d.logOnce("refresh: %v", err)
		return
	}
	d.observe(ctx, procs)
	d.syncSizes(ctx)
	d.publishLocked(ctx)
}

func (d *Daemon) logOnce(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	if msg != d.lastErr {
		d.lastErr = msg
		d.log.Print(msg)
	}
}

// controlLoop keeps a control-mode client attached and turns its
// notifications into status-loop kicks. A %layout-change of the main
// window triggers the resize sync (never a shell hook: spec §6.2). When the
// tmux server disappears it stops the daemon.
func (d *Daemon) controlLoop(ctx context.Context, fail context.CancelCauseFunc) {
	for ctx.Err() == nil {
		d.mu.Lock()
		target := d.lay.session
		d.mu.Unlock()
		if target == "" {
			target = tmux.DefaultSession
		}
		ctl, err := d.tm.Control(ctx, target)
		if err == nil {
			d.consumeEvents(ctx, ctl)
			_ = ctl.Close()
		}
		if ctx.Err() != nil {
			return
		}
		if !d.tm.HasServer(ctx) {
			if ctx.Err() == nil {
				d.log.Printf("tmux server is gone; stopping")
				fail(errServerGone)
			}
			return
		}
		if err != nil {
			d.logOnce("control client: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

func (d *Daemon) consumeEvents(ctx context.Context, ctl *tmux.Control) {
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-ctl.Events():
			if !ok {
				return
			}
			switch ev.Kind {
			case tmux.EventLayoutChange:
				d.mu.Lock()
				main := d.lay.mainW
				d.mu.Unlock()
				if len(ev.Args) > 0 && ev.Args[0] == main {
					d.kickTick()
				}
			case tmux.EventWindowPaneChanged, tmux.EventWindowAdd, tmux.EventWindowClose,
				tmux.EventUnlinkedWindowClose:
				d.kickTick()
			}
		}
	}
}

// Handle implements rpc.Handler.
func (d *Daemon) Handle(ctx context.Context, method string, params json.RawMessage) (any, error) {
	switch method {
	case rpc.MethodPing:
		return rpc.PingResult{Version: d.version, PID: os.Getpid()}, nil
	case rpc.MethodStateGet:
		return d.snapshot(), nil
	case rpc.MethodDaemonShutdown:
		d.mu.Lock()
		stop := d.stop
		d.mu.Unlock()
		if stop != nil {
			d.log.Printf("shutdown requested")
			stop(nil)
		}
		return nil, nil
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.ready {
		return nil, errors.New("daemon is not running")
	}
	if err := d.refresh(ctx); err != nil {
		return nil, err
	}
	defer d.publishLocked(ctx)

	switch method {
	case rpc.MethodSessionNew:
		p, err := decode[rpc.NewParams](params)
		if err != nil {
			return nil, err
		}
		return d.newSession(ctx, p)
	case rpc.MethodSessionShow:
		p, err := decode[rpc.IDParams](params)
		if err != nil {
			return nil, err
		}
		s, err := d.resolve(p.ID)
		if err != nil {
			return nil, err
		}
		return nil, d.show(ctx, s)
	case rpc.MethodSessionNext:
		return nil, d.step(ctx, 1)
	case rpc.MethodSessionPrev:
		return nil, d.step(ctx, -1)
	case rpc.MethodSessionJump:
		p, err := decode[rpc.JumpParams](params)
		if err != nil {
			return nil, err
		}
		return nil, d.jump(ctx, p.Index)
	case rpc.MethodSessionAttention:
		return nil, d.attention(ctx)
	case rpc.MethodSessionKill:
		p, err := decode[rpc.IDParams](params)
		if err != nil {
			return nil, err
		}
		return nil, d.kill(ctx, p.ID)
	case rpc.MethodSessionResume:
		p, err := decode[rpc.IDParams](params)
		if err != nil {
			return nil, err
		}
		return nil, d.resumeByID(ctx, p.ID)
	case rpc.MethodSessionRename:
		p, err := decode[rpc.RenameParams](params)
		if err != nil {
			return nil, err
		}
		return nil, d.rename(ctx, p.ID, p.Name)
	case rpc.MethodUIFocus:
		p, err := decode[rpc.FocusParams](params)
		if err != nil {
			return nil, err
		}
		return nil, d.setFocus(ctx, p.Target)
	case rpc.MethodTmuxEvent:
		p, err := decode[rpc.TmuxEventParams](params)
		if err != nil {
			return nil, err
		}
		return nil, d.tmuxEvent(ctx, p)
	}
	return nil, fmt.Errorf("unknown method %q", method)
}

func decode[T any](raw json.RawMessage) (T, error) {
	var v T
	if len(raw) == 0 || string(raw) == "null" {
		return v, nil
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return v, fmt.Errorf("invalid params: %w", err)
	}
	return v, nil
}

// Subscribe implements rpc.Handler.
func (d *Daemon) Subscribe() (<-chan rpc.Snapshot, func()) {
	ch := make(chan rpc.Snapshot, 1)
	d.subMu.Lock()
	defer d.subMu.Unlock()
	if d.subsClosed {
		close(ch)
		return ch, func() {}
	}
	id := d.nextSub
	d.nextSub++
	d.subs[id] = ch
	ch <- d.snap
	var once sync.Once
	return ch, func() {
		once.Do(func() {
			d.subMu.Lock()
			defer d.subMu.Unlock()
			if c, ok := d.subs[id]; ok {
				delete(d.subs, id)
				close(c)
			}
		})
	}
}

// snapshot returns the last published snapshot.
func (d *Daemon) snapshot() rpc.Snapshot {
	d.subMu.Lock()
	defer d.subMu.Unlock()
	return d.snap
}

// publishLocked rebuilds the snapshot, updates the tmux status globals and,
// if anything changed, pushes it to every subscriber (latest wins for slow
// readers). Callers hold d.mu.
func (d *Daemon) publishLocked(ctx context.Context) {
	snap := d.buildSnapshot()
	d.syncGlobals(ctx, snap)

	d.subMu.Lock()
	defer d.subMu.Unlock()
	prev := d.snap
	prev.Seq, snap.Seq = 0, 0
	if d.snap.Seq != 0 && reflect.DeepEqual(prev, snap) {
		return
	}
	snap.Seq = d.snap.Seq + 1
	d.snap = snap
	for _, ch := range d.subs {
		select {
		case ch <- snap:
		default:
			// Drop the stale pending snapshot; only this goroutine sends,
			// so the second send cannot block.
			select {
			case <-ch:
			default:
			}
			ch <- snap
		}
	}
}

func (d *Daemon) buildSnapshot() rpc.Snapshot {
	views := make([]rpc.SessionView, 0, len(d.sessions))
	infos := make([]status.Info, 0, len(d.sessions))
	shown := ""
	for i, s := range d.sessions {
		if d.isShown(s) {
			shown = s.rec.ID
		}
		views = append(views, rpc.SessionView{
			ID:      s.rec.ID,
			Short:   short(s.rec.ID),
			Name:    s.rec.Name,
			Cwd:     s.rec.Cwd,
			State:   string(s.info.State),
			Detail:  s.info.Detail,
			Profile: s.rec.Profile,
			Unread:  s.info.Unread,
			Pinned:  s.rec.Pinned,
			Dead:    s.dead,
			Index:   i + 1,
			Since:   s.info.Since,
		})
		infos = append(infos, s.info)
	}
	counts := map[string]int{}
	for st, n := range status.Counts(infos) {
		counts[string(st)] = n
	}
	return rpc.Snapshot{
		Version:  d.version,
		Shown:    shown,
		Focus:    d.focus,
		Sessions: views,
		Counts:   counts,
	}
}

// syncGlobals writes @adhoc_status (status-right counters) and
// @adhoc_title (shown session name) when they change.
func (d *Daemon) syncGlobals(ctx context.Context, snap rpc.Snapshot) {
	title := ""
	for _, v := range snap.Sessions {
		if v.ID == snap.Shown {
			// The status line interprets "#[...]" after expanding the
			// option; "##" keeps a '#' in a name literal.
			title = strings.ReplaceAll(v.Name, "#", "##")
		}
	}
	want := map[string]string{
		tmux.OptStatus: d.statusText(snap.Counts),
		tmux.OptTitle:  title,
	}
	var cmds [][]string
	for _, k := range []string{tmux.OptStatus, tmux.OptTitle} {
		if v, ok := d.globals[k]; !ok || v != want[k] {
			cmds = append(cmds, []string{"set-option", "-g", k, want[k]})
		}
	}
	if len(cmds) == 0 {
		return
	}
	if _, err := d.tm.Batch(ctx, cmds...); err != nil {
		d.logOnce("set status globals: %v", err)
		return
	}
	for k, v := range want {
		d.globals[k] = v
	}
}

// statusText renders the counters shown in tmux's status-right, e.g.
// "⚡1 ⚠2 ✓3"; states with a zero count are omitted.
func (d *Daemon) statusText(counts map[string]int) string {
	var parts []string
	for _, c := range []struct {
		state status.State
		icon  string
	}{
		{status.Working, d.icons.Busy},
		{status.NeedsInput, d.icons.NeedsInput},
		{status.Done, d.icons.Done},
		{status.Error, d.icons.Error},
	} {
		if n := counts[string(c.state)]; n > 0 {
			parts = append(parts, fmt.Sprintf("%s%d", c.icon, n))
		}
	}
	return strings.Join(parts, " ")
}

func (d *Daemon) sortSessions() {
	sort.SliceStable(d.sessions, func(i, j int) bool {
		a, b := d.sessions[i].rec, d.sessions[j].rec
		if a.Pinned != b.Pinned {
			return a.Pinned
		}
		if a.SortOrder != b.SortOrder {
			return a.SortOrder < b.SortOrder
		}
		if !a.CreatedAt.Equal(b.CreatedAt) {
			return a.CreatedAt.Before(b.CreatedAt)
		}
		return a.ID < b.ID
	})
}

func short(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// dirWatcher wraps an fsnotify watch on the claude sessions dir. The dir
// may not exist yet (claude creates it on first start), so ensure retries
// the watch on every tick. Failures only cost latency: the ticker still
// polls.
type dirWatcher struct {
	dir string
	w   *fsnotify.Watcher
	on  bool
}

func newDirWatcher(dir string) *dirWatcher {
	dw := &dirWatcher{dir: dir}
	if w, err := fsnotify.NewWatcher(); err == nil {
		dw.w = w
		go func() {
			for range w.Errors {
			}
		}()
	}
	dw.ensure()
	return dw
}

func (dw *dirWatcher) ensure() {
	if dw.w == nil || dw.on {
		return
	}
	if err := dw.w.Add(dw.dir); err == nil {
		dw.on = true
	}
}

// handle notices the watched dir itself going away so ensure re-adds it.
func (dw *dirWatcher) handle(ev fsnotify.Event) {
	if filepath.Clean(ev.Name) == filepath.Clean(dw.dir) && ev.Has(fsnotify.Remove|fsnotify.Rename) {
		dw.on = false
	}
}

func (dw *dirWatcher) events() <-chan fsnotify.Event {
	if dw.w == nil {
		return nil
	}
	return dw.w.Events
}

func (dw *dirWatcher) close() {
	if dw.w != nil {
		_ = dw.w.Close()
	}
}
