// Package daemon implements `adhoc daemon`, the single owner of adhoc state:
// it runs in the hidden "adhocd" tmux window, owns the SQLite store and every
// tmux mutation, keeps the main-window layout (sidebar + slot) intact, runs
// the session lifecycle and status loop, and serves the RPC socket
// (spec §5.1, §6.2–§6.4).
//
// Files: daemon.go (New/Run, wiring, loops, rpc.Handler), layout.go (main
// window build/repair, placeholder swap chain, resize sync), sessions.go
// (session lifecycle operations), restore.go (restore reconciler after a
// restart, ensureRunning, last shown session), hooks.go (hook.ingest,
// spool replay, /clear re-key, event log), screen.go (screen fallback,
// trust auto-answer), notify.go (commit of status changes, notifications,
// border labels), ux.go (pin, reorder, theme switch), grid.go (grid view),
// orchestrate.go (session.context for the sync hooks, the orchestrate
// flag, the subagent cap in the launch environment), git.go (the git
// poller behind the branch badges), remote.go (v0.7: the host inventory,
// reachability probes and the guard's hosts cache), remote_ssh.go (SSH
// windows), flows.go (v0.8: flow runner windows, flow.update, restarting
// running flows), perf.go (v0.9: snapshot coalescing, list-panes over the
// control-mode client, the buffered event log), suspend.go (v0.10: the
// idle-session suspend and suspend_idle_after).
//
// Concurrency: d.mu serialises every tmux mutation and all in-memory state;
// RPC handlers, the status loop, the hook ingest worker and the screen
// poller hold it for the whole operation, so tmux never sees interleaved
// swap chains. hook.ingest itself only queues the event, and notifications
// are delivered by their own goroutine outside d.mu. Subscribers are
// guarded by d.subMu, which is always taken after d.mu. The git poller runs
// git outside d.mu under its own lock (taken after d.mu, never before), and
// so does the hosts loop (hostsState.mu) with its probes. The event log
// buffer (d.evMu) is likewise taken after d.mu and written without it.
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
	"sync/atomic"
	"syscall"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/ChahwanSong/adhoc/internal/claude"
	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/doctor"
	"github.com/ChahwanSong/adhoc/internal/hook"
	"github.com/ChahwanSong/adhoc/internal/notify"
	"github.com/ChahwanSong/adhoc/internal/paths"
	"github.com/ChahwanSong/adhoc/internal/reports"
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
	// bindings is the root key table from [keys] (tmux.Bindings): the
	// theme switch names its resume key in the exited-pane text. problems
	// are the config problems logged at startup.
	bindings []tmux.Binding
	problems []string
	log      *log.Logger
	logFile  io.Closer

	kick     chan struct{}   // cap 1: run the status loop now
	ingest   chan hook.Event // hook.ingest -> ingestLoop
	notes    chan note       // commit -> notifyLoop
	notifier *notify.Notifier

	// ingestMu guards ingestClosed; enqueueHook holds it shared while it
	// sends, so closeIngest (exclusive) knows no send is in flight when it
	// spools what is left. ingestStop is closed when ingestLoop exits.
	ingestMu     sync.RWMutex
	ingestClosed bool
	ingestStop   chan struct{}

	// Notification delays (deferNote): a "done" waits doneGrace so the
	// automatic turns that follow subagents can cancel it; a needs_input
	// waits needsInputGrace for the async hook naming the tool.
	doneGrace, needsInputGrace time.Duration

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
	labels   map[string]string   // pane id -> last @adhoc_label written

	// lastErr is the last message logOnce logged (deduplicated). It has
	// its own leaf lock: logOnce runs under d.mu (tick) and under
	// usageState.io (usageLoop) alike.
	logMu   sync.Mutex
	lastErr string

	// sessReader caches the parsed sessions json files between ticks; only
	// the status loop goroutine (tick) uses it.
	sessReader claude.SessionsReader

	rs        restoreState // restore reconciler (restore.go)
	lastShown string       // id of the session last put in the slot (kvLastShown)
	theme     string       // active theme name (ActiveTheme, ui.theme)
	// userSidebarWidth is the sidebar width the user chose (0 = [ui]
	// sidebar_width; sidebarwidth.go) and sbSeen what the last resize
	// sync left, to tell a border drag from a terminal resize.
	userSidebarWidth int
	sbSeen           sbSeen
	// quitting is set by daemon.quit (quit.go): the daemon records
	// nothing more and the tmux server is about to be killed.
	quitting atomic.Bool
	grid     gridState // grid view (grid.go)

	unmatched int  // hook events that matched no session (debug log)
	foreign   int  // hook events of a claude running inside a session (dropped)
	serverPID int  // tmux server pid (tmuxServerPID), 0 = not known yet
	muteNotes bool // drainSpool: replaying stale events, commit queues no notification

	// Recently ingested hook events (duplicate): a set and its ring.
	recent     map[hookKey]struct{}
	recentRing []hookKey
	recentPos  int

	// Guard asks recorded (guardask.go), for the rate limit. Under d.mu.
	asks guardAskLimit
	// wins is the maintenance-window state (window.go, v0.11).
	wins *windowState

	subMu      sync.Mutex
	subs       map[int]chan rpc.Snapshot
	nextSub    int
	snap       rpc.Snapshot // last published
	subsClosed bool
	// Snapshot coalescing (perf.go), guarded by subMu: pushes go out at
	// most once per pushGap; lastPush/pushedSeq are the last push and
	// pushArmed a pending trailing push.
	pushGap   time.Duration
	lastPush  time.Time
	pushedSeq uint64
	pushArmed bool
	// lastPublish is the last publishLocked; publishSoon defers a hook
	// publish inside pushGap (publishDue, publishArmed). Guarded by d.mu.
	lastPublish  time.Time
	publishDue   bool
	publishArmed bool

	// ctl is the attached control-mode client (controlLoop), used for
	// list-panes and option writes (perf.go); nil while none is attached.
	ctl atomic.Pointer[tmux.Control]

	// The buffered event log (perf.go): rows wait in evBuf until
	// flushEvents. evMu is taken after d.mu, never before; eventsAdded
	// (prune cadence) and evLastErr are guarded by it too.
	evMu        sync.Mutex
	evBuf       []*store.Event
	evTouched   map[string]bool // sessions with rows since the last prune
	eventsAdded int
	evLastErr   string

	// In-session orchestration (orchestrate.go). protocols (the protocol
	// text per {{max_parallel}}) is guarded by d.mu; session.context reads
	// the ctxIndex publishLocked stores in ctxIx without d.mu. injected
	// (guarded by ctxMu) maps a session id to the claude session id that
	// last received the protocol.
	protocols map[int]string
	ctxIx     atomic.Pointer[ctxIndex]
	ctxMu     sync.Mutex
	injected  map[string]string

	// git polls the git state of the sessions' cwds (git.go); it never
	// takes d.mu.
	git *gitPoller

	// Remote nodes (remote.go, remote_ssh.go; v0.7): hosts is the
	// inventory and its reachability, kept by hostsLoop without d.mu.
	// getenv resolves the inventory overrides (ADHOC_SSH_CONFIG,
	// ADHOC_HOSTS). tab/tabSeq are the sidebar tab of the last
	// focus request (Snapshot.Tab/TabSeq), guarded by d.mu.
	hosts  *hostsState
	getenv func(string) string
	tab    string
	tabSeq uint64
	// sshSeen is each SSH window's last state, to probe again when one
	// connects or disconnects (guarded by d.mu).
	sshSeen map[string]string
	// sshReturn is the session that was in the slot when the SSH window
	// sshReturnPane took it; closing that window while it is shown shows
	// the session again (guarded by d.mu).
	sshReturn, sshReturnPane string

	// flowsLive is the latest progress of the flow runners (flows.go,
	// v0.8), kept without d.mu; flows is the journal side of the
	// published flows (flowviews.go), read by flowsLoop every
	// flowPollActive (an unfinished flow) or flowPollIdle.
	flowsLive      flowLive
	flows          *flowViews
	flowPollActive time.Duration
	flowPollIdle   time.Duration

	// v0.9 (reports.go, usage.go, bg.go): the report index and server,
	// the token usage of the sessions and Claude's background sessions,
	// each kept by its own loop without d.mu.
	reports *reportsState
	usage   *usageState
	bg      *bgState

	// v0.10 idle-session suspend (suspend.go). now, after, signal and
	// procAlive are the clock, the timers, the signal sender and the
	// /proc liveness check (time.Now, time.After, syscall.Kill,
	// procRunning; tests replace them before Run). runCtx is Run's
	// context, which a suspend's wait outlives the RPC by; suspendWG
	// tracks those waits. lastIdleCheck is the last suspend_idle_after
	// pass (guarded by d.mu). runSince is when Run began (d.now): which
	// session was on screen before is not known after a daemon restart,
	// so an auto-suspend counts idle time from then at the earliest.
	now           func() time.Time
	after         func(time.Duration) <-chan time.Time
	signal        func(pid int, sig syscall.Signal) error
	procAlive     func(pid int, procStart string) bool
	runCtx        context.Context
	suspendWG     sync.WaitGroup
	lastIdleCheck time.Time
	runSince      time.Time
	// viewerAttached replaces the attached-terminal check of seenOnScreen
	// (viewer.go) in tests; nil = terminalAttached. viewer caches the
	// latter (guarded by d.mu).
	viewerAttached func(context.Context) bool
	viewer         viewerState
	// dying holds, per claude session UUID, the processes of a killed
	// session's claude as they were at the kill (archive.go): restore
	// waits for them to exit before claude --resume opens the same
	// conversation. Guarded by d.mu.
	dying map[string][]procRef
	// dyingSaved is the kvDying value last written (persistDying).
	dyingSaved string
	// stillClaude reports whether a dying process is still the program
	// it was when recorded (its executable, procRef.exe), checked before
	// adhoc sends it SIGTERM; tests replace it. nil = sameProgram.
	stillClaude func(r procRef) bool
	// onFlash, if set (tests), sees every status-line message flash
	// shows. It is called with d.mu held.
	onFlash func(msg string)
}

// session is the in-memory view of one non-archived store row.
type session struct {
	rec     *store.Session
	info    status.Info
	dead    bool // pane dead (remain-on-exit) or missing
	missing bool // no pane carries this session's @adhoc_sid
	// proc is the live sessions json of the pane's claude at the last tick
	// (nil = none), the input status.Merge weighs hooks against.
	proc *claude.ProcStatus
	// claudeStart is the start time (pidStart) of rec.ClaudePID when this
	// daemon learned it ("" = unknown, e.g. loaded from the store):
	// rememberDying never records a process that reused that pid.
	claudeStart string
	// trust: created with trust=true, so adhoc answers claude's trust
	// dialog; trustLaunch is the launch (LaunchCount) last answered.
	trust       bool
	trustLaunch int
	// queued: planned for a restore launch that has not happened yet;
	// pendingPrompt is the resume prompt that launch passes (also when the
	// user shows the session first).
	queued        bool
	pendingPrompt string
	// offOwed: the orchestration off notice of this session is stored
	// (kvOrchOffPrefix) and not yet delivered.
	offOwed bool
	// suspending: a suspend stopped claude and waits to kill the pane
	// (suspend.go); the process's death is not an exit.
	suspending bool
	// lastOnScreen is when the status loop last saw the session in the
	// slot or the grid (zero: not since the daemon started): an
	// auto-suspend counts idle time from when it left the screen.
	lastOnScreen time.Time
	// Maintenance-window inputs (window.go): liveAgents counts running
	// subagents (SubagentStart minus SubagentStop, internal ones
	// included; no window covers a call while one runs); lastMode is the
	// last permission_mode an own-claude event carried.
	liveAgents   int
	lastMode     string
	lastModeAt   time.Time
	lastModeSeen bool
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
	tm := tmux.New(p.Socket)
	bindings, keyErrs := tmux.Bindings(cfg.Keys, adhocBin)
	d := &Daemon{
		p:         p,
		cfg:       cfg,
		version:   version,
		adhocBin:  adhocBin,
		claudeBin: p.ClaudeBinary(cfg.Claude.Binary),
		st:        st,
		tm:        tm,
		icons:     theme.IconSet(cfg.UI.Icons),
		bindings:  bindings,
		problems:  doctor.ConfigProblems(cfg, keyErrs),
		theme:     theme.ByName(cfg.UI.Theme).Name,
		log:       logger,
		logFile:   closer,
		kick:      make(chan struct{}, 1),
		ingest:    make(chan hook.Event, ingestQueue),
		notes:     make(chan note, noteQueue),

		ingestStop:      make(chan struct{}),
		doneGrace:       defaultDoneGrace,
		needsInputGrace: defaultNeedsInputGrace,
		notifier:        NewNotifier(cfg.Notify, tm),
		labels:          map[string]string{},
		focus:           rpc.FocusSidebar,
		respawns:        map[string]*backoff{},
		nudged:          map[string]bool{},
		globals:         map[string]string{},
		subs:            map[int]chan rpc.Snapshot{},
		pushGap:         snapshotGap,
		injected:        map[string]string{},
		hosts:           newHostsState(),
		getenv:          os.Getenv,
		flows:           newFlowViews(time.Now()),
		flowPollActive:  flowPollActive,
		flowPollIdle:    flowPollIdle,
		reports:         newReportsState(reports.ExpandDirs(cfg.Reports.Dirs, p.Home), cfg.Reports.Port),
		usage:           newUsageState(),
		now:             time.Now,
		after:           time.After,
		signal:          syscall.Kill,
		procAlive:       procRunning,
	}
	d.wins = newWindowState()
	d.wins.proc = procWin{d: d}
	d.bg = newBGState(d.claudeBin)
	d.git = newGitPoller(d.kickTick, d.log.Printf)
	d.loadProtocol()
	return d, nil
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
	if d.now != nil {
		d.runSince = d.now()
	}
	ctx, cancel := context.WithCancelCause(ctx)
	d.stop = cancel
	d.runCtx = ctx
	d.mu.Unlock()
	defer d.close()
	defer d.suspendWG.Wait() // after cancel: a cancelled wait returns at once
	defer cancel(nil)

	if err := d.startup(ctx); err != nil {
		return err
	}
	d.log.Printf("daemon %s started (pid %d, socket %s)", d.version, os.Getpid(), d.p.Socket)
	d.logConfigProblems(d.problems)

	var wg sync.WaitGroup
	wg.Go(func() { d.statusLoop(ctx) })
	wg.Go(func() { d.controlLoop(ctx, cancel) })
	wg.Go(func() { d.ingestLoop(ctx) })
	wg.Go(func() { d.screenLoop(ctx) })
	wg.Go(func() { d.notifyLoop(ctx) })
	wg.Go(func() { d.git.run(ctx) })
	wg.Go(func() { d.hostsLoop(ctx) })
	wg.Go(func() { d.restoreFlows(ctx) })
	wg.Go(func() { d.flowsLoop(ctx) })
	wg.Go(func() { d.reportsLoop(ctx) })
	wg.Go(func() { d.usageLoop(ctx) })
	wg.Go(func() { d.bgLoop(ctx) })
	wg.Go(func() {
		if _, err := d.restore(ctx); err != nil && ctx.Err() == nil {
			d.log.Printf("restore: %v", err)
		}
	})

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

// startup loads the store, repairs the layout, plans the restore of
// sessions that lost their pane (restore.go; before observe, which would
// overwrite the stored status the plan classifies by), reconciles every
// session with the live panes (spec §5.1: the mapping is rebuilt from
// @adhoc_sid) and replays the hook spool (events `adhoc hook` could not
// deliver while no daemon answered) in TS order. The planned launches run
// later, from restore.
func (d *Daemon) startup(ctx context.Context) error {
	recs, err := d.st.ListSessions(ctx, false)
	if err != nil {
		return err
	}
	d.installPlugin()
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
		if info.State == status.Working && (info.Detail == status.DetailBackground || info.Detail == status.DetailCompacting ||
			info.Detail == status.DetailAutoCompacting) {
			// Only hooks produce these; HookAt is not persisted, and without
			// it the sessions json reducer would take the "idle" that
			// accompanies background work for a finished turn.
			info.HookAt = info.Since
		}
		// An exited session whose pane turns out alive was respawned while
		// no daemon ran: observe restarts its status from Starting.
		s := &session{rec: rec, info: info, dead: info.State == status.Exited}
		d.loadTrust(ctx, s)
		d.restoreHookInfo(ctx, s)
		d.loadOffNotice(ctx, s)
		d.sessions = append(d.sessions, s)
	}
	d.sortSessions()
	d.loadLastShown(ctx)
	d.loadSidebarWidth(ctx)
	d.loadDying(ctx)
	if err := d.ensureLayout(ctx); err != nil {
		return err
	}
	d.loadGrid(ctx)
	d.loadTheme(ctx)
	d.planRestore(ctx)
	procs, _ := claude.ReadSessionsDir(d.sessionsDir())
	d.observe(ctx, procs)
	d.reconcileGrid(ctx)
	d.syncSizes(ctx)
	d.drainSpool(ctx)
	d.pruneEvents(ctx)
	d.pruneArchived(ctx)
	d.ready = true
	d.publishLocked(ctx)
	return nil
}

// close releases the store, the log and every subscriber. It waits for any
// handler still holding d.mu.
func (d *Daemon) close() {
	d.mu.Lock()
	// Windows live only in memory: a stopping daemon ends them.
	d.closeAllWindows(context.Background(), whyStopping, true)
	d.closed = true
	d.ready = false
	d.flushEvents(context.Background())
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
	procs, err := d.sessReader.Read(d.sessionsDir(), time.Now())
	d.flushEvents(ctx)
	d.mu.Lock()
	defer d.mu.Unlock()
	if err != nil {
		d.logOnce("read sessions dir: %v", err)
	}
	if !d.ready || ctx.Err() != nil {
		return
	}
	if err := d.refresh(ctx); err != nil {
		d.logOnce("refresh: %v", err)
		return
	}
	d.observe(ctx, procs)
	d.windowTick(ctx)
	d.autoSuspend(ctx)
	d.reapSSH(ctx)
	d.reapFlows(ctx)
	d.reconcileGrid(ctx)
	d.syncSizes(ctx)
	// Events spooled while this daemon was briefly unreachable (startup
	// before the socket listened, a hook that timed out under load).
	d.drainSpool(ctx)
	d.publishLocked(ctx)
}

func (d *Daemon) logOnce(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	d.logMu.Lock()
	defer d.logMu.Unlock()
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
			d.ctl.Store(ctl)
			d.consumeEvents(ctx, ctl)
			d.ctl.CompareAndSwap(ctl, nil)
			_ = ctl.Close()
		}
		if ctx.Err() != nil {
			return
		}
		if !d.tm.HasServer(ctx) {
			if d.quitting.Load() {
				fail(nil) // daemon.quit killed it: a clean stop
				return
			}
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
	case rpc.MethodHookIngest:
		return nil, d.enqueueHook(ctx, params)
	case rpc.MethodSessionContext:
		return d.sessionContext(params)
	case rpc.MethodGuardWindowCheck:
		// On the path of a tool call: never takes d.mu.
		p, err := decode[rpc.GuardWindowCheckParams](params)
		if err != nil {
			return nil, err
		}
		return d.windowCheck(ctx, p), nil
	case rpc.MethodGuardWindowStatus:
		return d.windowStatus(), nil
	case rpc.MethodGuardWindowPrepare:
		p, err := decode[rpc.GuardWindowPrepareParams](params)
		if err != nil {
			return nil, err
		}
		// The peer checks read /proc and run two tmux list calls: not
		// under d.mu.
		pi, refusal := d.checkOpenPeer(ctx)
		return d.locked(ctx, func() (any, error) { return d.windowPrepare(ctx, p, pi, refusal) })
	case rpc.MethodGuardWindowOpen:
		p, err := decode[rpc.GuardWindowOpenParams](params)
		if err != nil {
			return nil, err
		}
		pi, refusal := d.checkOpenPeer(ctx)
		return d.locked(ctx, func() (any, error) { return d.windowOpen(ctx, p, pi, refusal) })
	case rpc.MethodSessionEvents:
		return d.sessionEvents(ctx, params)
	case rpc.MethodSessionRecentDirs:
		return d.recentDirs(ctx, params)
	case rpc.MethodDaemonRestoreStatus:
		d.mu.Lock()
		defer d.mu.Unlock()
		return d.rs.status(), nil
	case rpc.MethodDaemonShutdown:
		d.mu.Lock()
		stop := d.stop
		d.mu.Unlock()
		if stop != nil {
			d.log.Printf("shutdown requested")
			stop(nil)
		}
		return nil, nil
	case rpc.MethodGitRefresh:
		p, err := decode[rpc.GitRefreshParams](params)
		if err != nil {
			return nil, err
		}
		if d.git != nil {
			d.git.refreshUnder(time.Now(), p.Cwd, p.Repo)
		}
		return nil, nil
	case rpc.MethodSessionNew:
		p, err := decode[rpc.NewParams](params)
		if err != nil {
			return nil, err
		}
		return d.newSessionRPC(ctx, p)
	case rpc.MethodHostsRefresh:
		d.hostsRefresh()
		return nil, nil
	case rpc.MethodFlowUpdate:
		p, err := decode[rpc.FlowUpdateParams](params)
		if err != nil {
			return nil, err
		}
		return nil, d.flowUpdate(p)
	case rpc.MethodReportsList, rpc.MethodReportsOpen, rpc.MethodReportsServe, rpc.MethodUsageGet, rpc.MethodBGList,
		rpc.MethodSessionArchived:
		if err := d.readyErr(); err != nil {
			return nil, err
		}
		return d.handleIO(ctx, method, params)
	case rpc.MethodSessionRestore:
		p, err := decode[rpc.IDParams](params)
		if err != nil {
			return nil, err
		}
		// The killed session's claude may still be shutting down: wait
		// for it without d.mu, then restore (which checks again).
		d.awaitArchivedExit(ctx, p.ID)
		return d.locked(ctx, func() (any, error) { return d.restoreArchived(ctx, p.ID) })
	}
	return d.locked(ctx, func() (any, error) { return d.handleLocked(ctx, method, params) })
}

// readyErr is the error of a handler called before startup finished (or
// after shutdown began).
func (d *Daemon) readyErr() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.ready {
		return errors.New("daemon is not running")
	}
	return nil
}

// handleIO handles the v0.9 methods that do file or process I/O; they run
// without d.mu (reports.go, usage.go, bg.go).
func (d *Daemon) handleIO(ctx context.Context, method string, params json.RawMessage) (any, error) {
	switch method {
	case rpc.MethodReportsList:
		return d.reportsList(), nil
	case rpc.MethodReportsOpen:
		p, err := decode[rpc.ReportsOpenParams](params)
		if err != nil {
			return nil, err
		}
		return d.reportsOpen(ctx, p)
	case rpc.MethodReportsServe:
		p, err := decode[rpc.ReportsServeParams](params)
		if err != nil {
			return nil, err
		}
		return d.reportsServe(ctx, p)
	case rpc.MethodUsageGet:
		p, err := decode[rpc.UsageParams](params)
		if err != nil {
			return nil, err
		}
		return d.usageGet(ctx, p), nil
	case rpc.MethodBGList:
		p, err := decode[rpc.BGListParams](params)
		if err != nil {
			return nil, err
		}
		return d.bgList(ctx, p), nil
	case rpc.MethodSessionArchived:
		p, err := decode[rpc.ArchivedParams](params)
		if err != nil {
			return nil, err
		}
		return d.archivedList(ctx, p)
	}
	return nil, fmt.Errorf("unknown method %q", method)
}

// locked runs fn as an RPC handler: under d.mu, once the daemon is ready,
// after refreshing the panes and followed by a publish.
func (d *Daemon) locked(ctx context.Context, fn func() (any, error)) (any, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.ready {
		return nil, errors.New("daemon is not running")
	}
	if err := d.refresh(ctx); err != nil {
		return nil, err
	}
	defer d.publishLocked(ctx)
	return fn()
}

// handleLocked handles the methods that run under d.mu (see locked).
func (d *Daemon) handleLocked(ctx context.Context, method string, params json.RawMessage) (any, error) {
	switch method {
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
		return d.kill(ctx, p.ID)
	case rpc.MethodSessionKillEnded:
		p, err := decode[rpc.KillEndedParams](params)
		if err != nil {
			return nil, err
		}
		return d.killEnded(ctx, p)
	case rpc.MethodSessionResume:
		p, err := decode[rpc.IDParams](params)
		if err != nil {
			return nil, err
		}
		return nil, d.resumeByID(ctx, p.ID)
	case rpc.MethodSessionSuspend:
		p, err := decode[rpc.SuspendParams](params)
		if err != nil {
			return nil, err
		}
		return d.suspendRPC(ctx, p)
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
		if p.Target == rpc.FocusHosts || p.Target == rpc.FocusSessions || p.Target == rpc.FocusFlows || p.Target == rpc.FocusReports {
			return nil, d.focusTab(ctx, p.Target)
		}
		return nil, d.setFocus(ctx, p.Target)
	case rpc.MethodSessionPin:
		p, err := decode[rpc.PinParams](params)
		if err != nil {
			return nil, err
		}
		return nil, d.pin(ctx, p.ID, p.Pinned)
	case rpc.MethodSessionOrchestrate:
		p, err := decode[rpc.OrchestrateParams](params)
		if err != nil {
			return nil, err
		}
		return d.setOrchestrate(ctx, p)
	case rpc.MethodSessionMove:
		p, err := decode[rpc.MoveParams](params)
		if err != nil {
			return nil, err
		}
		return nil, d.move(ctx, p.ID, p.Delta)
	case rpc.MethodGridToggle:
		p, err := decode[rpc.GridParams](params)
		if err != nil {
			return nil, err
		}
		return nil, d.gridToggle(ctx, p.IDs)
	case rpc.MethodUITheme:
		p, err := decode[rpc.ThemeParams](params)
		if err != nil {
			return nil, err
		}
		return nil, d.setTheme(ctx, p.Name)
	case rpc.MethodUISidebarWidth:
		p, err := decode[rpc.SidebarWidthParams](params)
		if err != nil {
			return nil, err
		}
		return d.sidebarWidthRPC(ctx, p)
	case rpc.MethodDaemonQuit:
		return d.quit(ctx)
	case rpc.MethodDaemonReload:
		return nil, d.reload(ctx)
	case rpc.MethodSSHOpen:
		p, err := decode[rpc.SSHParams](params)
		if err != nil {
			return nil, err
		}
		return nil, d.openSSH(ctx, p.Host)
	case rpc.MethodSSHClose:
		p, err := decode[rpc.SSHParams](params)
		if err != nil {
			return nil, err
		}
		return nil, d.closeSSH(ctx, p.Host)
	case rpc.MethodTmuxEvent:
		p, err := decode[rpc.TmuxEventParams](params)
		if err != nil {
			return nil, err
		}
		return nil, d.tmuxEvent(ctx, p)
	case rpc.MethodFlowStart:
		p, err := decode[rpc.FlowStartParams](params)
		if err != nil {
			return nil, err
		}
		return d.startFlow(ctx, p.ID)
	case rpc.MethodBGAttach:
		p, err := decode[rpc.BGAttachParams](params)
		if err != nil {
			return nil, err
		}
		return d.bgAttach(ctx, p.ID)
	case rpc.MethodGuardWindowClose:
		p, err := decode[rpc.GuardWindowCloseParams](params)
		if err != nil {
			return nil, err
		}
		return d.windowClose(ctx, p)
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
// if anything changed, makes it the answer of state.get and pushes it to
// every subscriber (latest wins for slow readers; at most one push per
// snapshotGap, see pushLocked). Callers hold d.mu.
func (d *Daemon) publishLocked(ctx context.Context) {
	if d.git != nil {
		d.git.track(time.Now(), d.gitTargets())
	}
	if d.reports != nil {
		cwds := make(map[string]string, len(d.sessions))
		for _, s := range d.sessions {
			cwds[s.rec.ID] = s.rec.Cwd
		}
		d.reports.setSessionDirs(cwds)
	}
	snap := d.buildSnapshot()
	d.publishCtxIndex()
	d.publishWinIndex()
	d.syncGlobals(ctx, snap)
	d.syncLabels(ctx)

	d.lastPublish, d.publishDue = time.Now(), false

	d.subMu.Lock()
	defer d.subMu.Unlock()
	prev := d.snap
	prev.Seq, snap.Seq = 0, 0
	if d.snap.Seq != 0 && reflect.DeepEqual(prev, snap) {
		return
	}
	snap.Seq = d.snap.Seq + 1
	d.snap = snap
	d.pushLocked()
}

func (d *Daemon) buildSnapshot() rpc.Snapshot {
	views := make([]rpc.SessionView, 0, len(d.sessions))
	infos := make([]status.Info, 0, len(d.sessions))
	shown := ""
	now := time.Now()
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

			Tool:        s.info.Tool,
			Subagents:   len(s.info.Subagents),
			LastMessage: s.info.LastMessage,
			Attention:   s.info.Attention(),
			Orchestrate: s.rec.Orchestrate,
			Agents:      agentViews(s.info, now),
			Git:         d.gitView(s),
			Worktree:    s.rec.Worktree,
			Branch:      s.rec.Branch,
			Kind:        s.rec.Kind,
			PanePID:     d.livePanePID(s),
			Model:       s.rec.Model,
			Window:      d.windowViewOf(s),
		})
		if d.usage != nil {
			views[len(views)-1].Usage = d.usage.sessionView(s.rec.ID)
		}
		infos = append(infos, s.info)
	}
	counts := map[string]int{}
	for st, n := range status.Counts(infos) {
		counts[string(st)] = n
	}
	snap := rpc.Snapshot{
		Version:  d.version,
		Shown:    shown,
		Focus:    d.focus,
		Sessions: views,
		Counts:   counts,
		Theme:    d.theme,
		Grid:     d.tiledIDs(),
		Keys:     tmux.PrimaryKeys(d.bindings),
	}
	if d.rs.running {
		rst := d.rs.status()
		snap.Restore = &rst
	}
	snap.Hosts, snap.HostGroups, snap.HostsErr = d.hostViews()
	snap.HostsSources = d.hosts.sourceList()
	snap.ShownSSH = d.shownSSH()
	snap.Tab, snap.TabSeq = d.tab, d.tabSeq
	snap.Flows = d.flowSnapshot()
	if d.reports != nil {
		snap.Reports, snap.ReportsURL = d.reports.snapshotViews()
	}
	if d.usage != nil {
		ids := make([]string, len(d.sessions))
		for i, s := range d.sessions {
			ids[i] = s.rec.ID
		}
		snap.UsageToday = d.usage.todayOf(ids)
	}
	if d.bg != nil {
		views, _, _ := d.bg.get()
		snap.BG = d.markAttached(views)
	}
	return snap
}

// agentViews is info's agent team at now for the snapshot. The status loop
// publishes every tickInterval, so a finished agent leaves the snapshot
// within a tick of its status.RecentTTL.
func agentViews(info status.Info, now time.Time) []rpc.AgentView {
	team := info.Team(now)
	if len(team) == 0 {
		return nil
	}
	out := make([]rpc.AgentView, len(team))
	for i, sa := range team {
		v := rpc.AgentView{ID: sa.ID, Type: sa.Type, State: rpc.AgentRunning, Since: sa.Started}
		if !sa.Running() {
			v.State, v.Since, v.Summary = rpc.AgentDone, sa.Ended, sa.LastMessage
		}
		out[i] = v
	}
	return out
}

// syncGlobals writes @adhoc_status (status-right counters), @adhoc_title
// (shown session name) and @adhoc_grid (grid indicator) when they change.
func (d *Daemon) syncGlobals(ctx context.Context, snap rpc.Snapshot) {
	title := ""
	for _, v := range snap.Sessions {
		if v.ID == snap.Shown {
			// The status line interprets "#[...]" after expanding the
			// option; "##" keeps a '#' in a name literal.
			title = strings.ReplaceAll(v.Name, "#", "##")
		}
	}
	if snap.ShownSSH != "" {
		title = "ssh " + strings.ReplaceAll(snap.ShownSSH, "#", "##")
	}
	want := map[string]string{
		tmux.OptStatus: d.statusText(snap.Counts),
		tmux.OptTitle:  title,
		tmux.OptGrid:   d.gridIndicator(),
	}
	var cmds [][]string
	for _, k := range []string{tmux.OptStatus, tmux.OptTitle, tmux.OptGrid} {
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
	if n := d.openWindows(); n > 0 {
		parts = append(parts, fmt.Sprintf("%s maint %d", d.icons.Window, n))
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
