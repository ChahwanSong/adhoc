package daemon

// This file is the daemon side of the Reports tab (v0.9, spec §6.13):
// the report index (configured directories, the reports/ directory of
// every session's cwd, and the HTML files sessions write, registered from
// PostToolUse of Write/Edit/MultiEdit), the periodic scan, the local
// report server's lifecycle and the reports.* RPC methods.
//
// Concurrency: scans, the server and the browser opener do file and
// process I/O, so none of it runs under d.mu. reportsState.mu guards the
// last scan and the views built from it; it is taken after d.mu (by
// buildSnapshot), never before. reports.Index and reports.Server have
// their own locks (leaves).

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ChahwanSong/adhoc/internal/flow"
	"github.com/ChahwanSong/adhoc/internal/hook"
	"github.com/ChahwanSong/adhoc/internal/reports"
	"github.com/ChahwanSong/adhoc/internal/rpc"
)

const (
	// reportsScanInterval is the periodic rescan of the report roots (a
	// report written by hand, or by a tool the hooks do not report).
	reportsScanInterval = 15 * time.Second
	// reportsKickDelay coalesces the scans a burst of report writes asks
	// for.
	reportsKickDelay = 300 * time.Millisecond
	// kvReportsServe remembers that the report server was left running,
	// so a restarted daemon starts it again.
	kvReportsServe = "reports/serve"
	// kvReportsRegistered holds the registered report files (JSON list of
	// reportReg), so they survive a daemon restart.
	kvReportsRegistered = "reports/registered"
	// reportsStopTimeout bounds the server shutdown when the daemon stops.
	reportsStopTimeout = 2 * time.Second
)

// reportReg is one persisted registration.
type reportReg struct {
	Path    string `json:"path"`
	Session string `json:"session,omitempty"`
}

// reportsState is the daemon's report index, server and last scan.
type reportsState struct {
	ix   *reports.Index
	srv  *reports.Server
	dirs []string // configured roots, expanded
	kick chan struct{}

	// opener opens reports in the browser; nil = reports.NewOpenerEnv
	// with the daemon's environment (tests inject one).
	opener *reports.Opener

	// scanMu serializes scans and view rebuilds (reportsLoop and the
	// reports.* handlers), so an older scan never replaces a newer one.
	scanMu sync.Mutex

	mu       sync.Mutex
	list     []reports.Report // last scan, newest first
	views    []rpc.ReportView // list with server URLs (snapshot form, capped)
	url      string           // server base URL when views were built
	regs     []reportReg      // last persisted registrations
	sessions map[string]string
}

func newReportsState(dirs []string, port int) *reportsState {
	ix := reports.NewIndex(dirs)
	return &reportsState{
		ix:   ix,
		srv:  reports.NewServer(ix, port),
		dirs: dirs,
		kick: make(chan struct{}, 1),
	}
}

// kickScan asks reportsLoop to scan soon.
func (r *reportsState) kickScan() {
	select {
	case r.kick <- struct{}{}:
	default:
	}
}

// setSessionDirs updates the session cwds the index lists <cwd>/reports
// of, scanning again when they changed. Callers hold d.mu.
func (r *reportsState) setSessionDirs(cwds map[string]string) {
	r.mu.Lock()
	same := reflect.DeepEqual(r.sessions, cwds)
	if !same {
		r.sessions = cwds
	}
	r.mu.Unlock()
	if !same {
		r.ix.SetSessionDirs(cwds)
		r.kickScan()
	}
}

// snapshotViews returns the reports for the snapshot and the server URL.
func (r *reportsState) snapshotViews() ([]rpc.ReportView, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.views, r.url
}

// scan rescans the roots and rebuilds the views. It reports whether
// anything a UI shows changed. It does I/O; never call it under d.mu.
func (r *reportsState) scan() bool {
	r.scanMu.Lock()
	defer r.scanMu.Unlock()
	list := r.ix.Scan()
	views, url := r.buildViews(list)
	r.mu.Lock()
	defer r.mu.Unlock()
	changed := !reflect.DeepEqual(views, r.views) || url != r.url
	r.list, r.views, r.url = list, views, url
	return changed
}

// rebuildViews recomputes the views of the last scan (the server started
// or stopped). It reports whether they changed.
func (r *reportsState) rebuildViews() bool {
	r.scanMu.Lock()
	defer r.scanMu.Unlock()
	r.mu.Lock()
	list := r.list
	r.mu.Unlock()
	views, url := r.buildViews(list)
	r.mu.Lock()
	defer r.mu.Unlock()
	changed := !reflect.DeepEqual(views, r.views) || url != r.url
	r.views, r.url = views, url
	return changed
}

// buildViews turns a scan into snapshot views (at most
// rpc.MaxSnapshotReports) with the server's URLs.
func (r *reportsState) buildViews(list []reports.Report) ([]rpc.ReportView, string) {
	url := r.srv.URL()
	n := min(len(list), rpc.MaxSnapshotReports)
	if n == 0 {
		return nil, url
	}
	views := make([]rpc.ReportView, n)
	for i, rep := range list[:n] {
		views[i] = r.view(rep, url != "")
	}
	return views, url
}

func (r *reportsState) view(rep reports.Report, serving bool) rpc.ReportView {
	v := rpc.ReportView{Path: rep.Path, Title: rep.Title, Size: rep.Size, ModTime: rep.ModTime,
		Session: rep.Session, Registered: rep.Registered}
	if serving {
		v.URL, _ = r.srv.URLFor(rep.Path)
	}
	return v
}

// all returns every report of the last scan as views.
func (r *reportsState) all() []rpc.ReportView {
	r.mu.Lock()
	list := r.list
	r.mu.Unlock()
	serving := r.srv.Running()
	out := make([]rpc.ReportView, len(list))
	for i, rep := range list {
		out[i] = r.view(rep, serving)
	}
	return out
}

// known reports whether path is a report of the last scan.
func (r *reportsState) known(path string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.ContainsFunc(r.list, func(rep reports.Report) bool { return rep.Path == path })
}

// registrations are the registered reports of the last scan (the files
// that still exist), for persisting.
func (r *reportsState) registrations() []reportReg {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []reportReg
	for _, rep := range r.list {
		if rep.Registered {
			out = append(out, reportReg{Path: rep.Path, Session: rep.Session})
		}
	}
	slices.SortFunc(out, func(a, b reportReg) int {
		if a.Path < b.Path {
			return -1
		}
		if a.Path > b.Path {
			return 1
		}
		return 0
	})
	return out
}

// registerReport registers the HTML file a PostToolUse of Write, Edit or
// MultiEdit wrote (hook.Event.FilePath, relative paths resolved against
// the event's cwd, else the session's) for session sid. Callers hold
// d.mu; it only touches the index.
func (d *Daemon) registerReport(ev hook.Event, sid, sessionCwd string) {
	if d.reports == nil || ev.Event != hook.PostToolUse || ev.FilePath == "" {
		return
	}
	cwd := ev.Cwd
	if cwd == "" {
		cwd = sessionCwd
	}
	path, ok := reports.PathFromTool(ev.ToolName, ev.FilePath, cwd)
	if !ok {
		return
	}
	if err := d.reports.ix.Register(path, sid); err != nil {
		return
	}
	d.reports.kickScan()
}

// reportsLoop restores the registrations and the server, then scans every
// reportsScanInterval and soon after a kick, publishing when the list
// changed. It stops the server on exit.
func (d *Daemon) reportsLoop(ctx context.Context) {
	r := d.reports
	d.loadReports(ctx)
	defer func() {
		sctx, cancel := context.WithTimeout(context.Background(), reportsStopTimeout)
		defer cancel()
		_ = r.srv.Stop(sctx)
	}()
	t := time.NewTicker(reportsScanInterval)
	defer t.Stop()
	for {
		if r.scan() {
			d.kickTick()
		}
		d.saveRegistrations(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-r.kick:
			select {
			case <-ctx.Done():
				return
			case <-time.After(reportsKickDelay):
			}
		}
	}
}

// loadReports re-registers the persisted report files and starts the
// server when it was left running.
func (d *Daemon) loadReports(ctx context.Context) {
	r := d.reports
	if v, err := d.st.GetKV(ctx, kvReportsRegistered); err == nil {
		var regs []reportReg
		if json.Unmarshal([]byte(v), &regs) == nil {
			for _, reg := range regs {
				_ = r.ix.Register(reg.Path, reg.Session)
			}
			r.mu.Lock()
			r.regs = regs
			r.mu.Unlock()
		}
	}
	if v, err := d.st.GetKV(ctx, kvReportsServe); err == nil && v == "1" {
		if url, err := r.srv.Start(); err != nil {
			d.log.Printf("reports: start server: %v", err)
		} else {
			d.log.Printf("reports: server at %s", reports.DisplayURL(url, "…"))
		}
	}
}

// saveRegistrations persists the registered reports when they changed.
func (d *Daemon) saveRegistrations(ctx context.Context) {
	r := d.reports
	regs := r.registrations()
	r.mu.Lock()
	same := slices.Equal(regs, r.regs) || (len(regs) == 0 && len(r.regs) == 0)
	r.mu.Unlock()
	if same {
		return
	}
	b, err := json.Marshal(regs)
	if err != nil {
		return
	}
	if err := d.st.SetKV(ctx, kvReportsRegistered, string(b)); err != nil {
		d.logOnce("reports: save registrations: %v", err)
		return
	}
	r.mu.Lock()
	r.regs = regs
	r.mu.Unlock()
}

// reportsList is reports.list: a fresh scan, every report.
func (d *Daemon) reportsList() rpc.ReportsResult {
	r := d.reports
	if r.scan() {
		d.kickTick()
	}
	return rpc.ReportsResult{Reports: r.all(), URL: r.srv.URL(), Dirs: slices.Clone(r.dirs)}
}

// flowReport reports whether path is the HTML report of a flow
// (`adhoc flow new --report`): <FlowsDir>/<flow id>/report/report.html,
// a regular file (no symlink). Flow reports are not in the Reports tab,
// but `adhoc flow show` prints the path and the docs open it with
// `adhoc report open <path>`.
func (d *Daemon) flowReport(path string) bool {
	if d.p.FlowsDir == "" || filepath.Base(path) != flow.ReportFile {
		return false
	}
	dir := filepath.Dir(path) // <FlowsDir>/<id>/report
	if filepath.Base(dir) != "report" {
		return false
	}
	id := filepath.Dir(dir)
	if filepath.Dir(id) != filepath.Clean(d.p.FlowsDir) || filepath.Base(id) == "" || strings.HasPrefix(filepath.Base(id), ".") {
		return false
	}
	fi, err := os.Lstat(path)
	return err == nil && fi.Mode().IsRegular()
}

// reportsOpen is reports.open: the path must be a known report (the
// last scan, or a fresh one) or a flow's report (flowReport); the opener
// runs with its own timeout.
func (d *Daemon) reportsOpen(ctx context.Context, p rpc.ReportsOpenParams) (rpc.ReportsOpenResult, error) {
	r := d.reports
	path := p.Path
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || !reports.IsReportPath(path) {
		return rpc.ReportsOpenResult{}, fmt.Errorf("not a report path: %q", reports.Clean(path))
	}
	if !r.known(path) && !d.flowReport(path) {
		if r.scan() {
			d.kickTick()
		}
		if !r.known(path) {
			return rpc.ReportsOpenResult{}, fmt.Errorf("no report %s (it may have been moved or deleted)", reports.Clean(path))
		}
	}
	o := r.opener
	if o == nil {
		op := reports.NewOpenerEnv(d.getenv)
		o = &op
	}
	argv, err := o.OpenArgv(ctx, path)
	res := rpc.ReportsOpenResult{Command: argv}
	if err != nil && !r.srv.Running() {
		// No browser could be started (no wslview, interop off, no
		// xdg-open): start the 127.0.0.1-only server for this daemon's
		// lifetime (not remembered) so there is a URL to paste.
		if url, serr := r.srv.Start(); serr == nil {
			d.log.Printf("reports: server at %s (started because opening failed)", reports.DisplayURL(url, "…"))
			if r.rebuildViews() {
				d.kickTick()
			}
		}
	}
	res.URL, _ = r.srv.URLFor(path)
	if err != nil {
		if res.URL != "" {
			// The URL carries the server's capability token: it travels in
			// the result (clients copy or print it), never in an error text
			// that UIs draw.
			res.OpenError = err.Error()
			return res, nil
		}
		return res, err
	}
	d.log.Printf("reports: opened %s", path)
	return res, nil
}

// reportsServe is reports.serve: start, stop or toggle the server and
// remember the choice for the next daemon.
func (d *Daemon) reportsServe(ctx context.Context, p rpc.ReportsServeParams) (rpc.ReportsServeResult, error) {
	r := d.reports
	on := !r.srv.Running()
	if p.On != nil {
		on = *p.On
	}
	var err error
	if on {
		var url string
		if url, err = r.srv.Start(); err == nil {
			d.log.Printf("reports: server at %s", reports.DisplayURL(url, "…"))
		}
	} else {
		sctx, cancel := context.WithTimeout(ctx, reportsStopTimeout)
		err = r.srv.Stop(sctx)
		cancel()
		d.log.Printf("reports: server stopped")
	}
	if err != nil {
		return rpc.ReportsServeResult{Running: r.srv.Running(), URL: r.srv.URL()}, err
	}
	v := "0"
	if on {
		v = "1"
	}
	if err := d.st.SetKV(ctx, kvReportsServe, v); err != nil {
		d.logOnce("reports: save server state: %v", err)
	}
	if r.rebuildViews() {
		d.kickTick()
	}
	return rpc.ReportsServeResult{Running: r.srv.Running(), URL: r.srv.URL()}, nil
}
