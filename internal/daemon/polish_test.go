package daemon

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/claude"
	"github.com/ChahwanSong/adhoc/internal/reports"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/store"
	"github.com/ChahwanSong/adhoc/internal/usage"
)

func reportByPath(s rpc.Snapshot, path string) (rpc.ReportView, bool) {
	for _, r := range s.Reports {
		if r.Path == path {
			return r, true
		}
	}
	return rpc.ReportView{}, false
}

// TestReportsRegisterServeOpen: a session's Write of an .html file
// (PostToolUse, hook FilePath) registers it for that session; reports of
// the configured directory and of <cwd>/reports are scanned; reports.open
// runs the opener on a known report only; reports.serve starts the
// 127.0.0.1 server whose URLs reach the snapshot; registrations and the
// server survive a daemon restart.
func TestReportsRegisterServeOpen(t *testing.T) {
	e := newEnv(t, withHooks())
	dir := filepath.Join(e.root, "myreports")
	other := filepath.Join(e.root, "elsewhere")
	for _, d := range []string{dir, filepath.Join(e.cwd, "reports"), other} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	scanned := filepath.Join(dir, "scanned.html")
	inCwd := filepath.Join(e.cwd, "reports", "cwd.html")
	for p, title := range map[string]string{scanned: "Scanned", inCwd: "In cwd"} {
		if err := os.WriteFile(p, []byte("<title>"+title+"</title>"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	e.cfg.Reports.Dirs = []string{dir}
	e.cfg.Reports.Port = 0
	opened := filepath.Join(e.root, "opened.log")
	opener := filepath.Join(e.root, "opener.sh")
	if err := os.WriteFile(opener, []byte("#!/bin/sh\nprintf '%s\\n' \"$1\" >> "+opened+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	e.beforeRun = func(d *Daemon) { d.reports.opener = &reports.Opener{Override: opener} }
	e.startDaemon()

	id := e.newSession("writer")
	e.waitReady(id)
	written := filepath.Join(other, "out.html")
	e.typeLine(id, "/fake write "+written+" GPU 보고서")
	s := e.waitState("written report registered", 15*time.Second, func(s rpc.Snapshot) bool {
		r, ok := reportByPath(s, written)
		return ok && r.Registered && r.Session == id && r.Title == "GPU 보고서"
	})
	if r, ok := reportByPath(s, scanned); !ok || r.Session != "" || r.Registered {
		t.Errorf("configured dir report = %+v, %v", r, ok)
	}
	s = e.waitState("cwd report tagged", 10*time.Second, func(s rpc.Snapshot) bool {
		r, ok := reportByPath(s, inCwd)
		return ok && r.Session == id
	})
	if s.ReportsURL != "" {
		t.Errorf("server running before reports.serve: %q", s.ReportsURL)
	}

	var list rpc.ReportsResult
	e.mustCall(rpc.MethodReportsList, nil, &list)
	if len(list.Reports) != 3 || !slices.Equal(list.Dirs, []string{dir}) {
		t.Errorf("reports.list = %+v", list)
	}

	var res rpc.ReportsOpenResult
	e.mustCall(rpc.MethodReportsOpen, rpc.ReportsOpenParams{Path: written}, &res)
	if !slices.Equal(res.Command, []string{opener, written}) || res.URL != "" {
		t.Errorf("reports.open = %+v", res)
	}
	if b, _ := os.ReadFile(opened); strings.TrimSpace(string(b)) != written {
		t.Errorf("opener saw %q", b)
	}
	for _, bad := range []string{filepath.Join(other, "nope.html"), "/etc/passwd", "relative.html", written + "/../out.html"} {
		if err := e.call(rpc.MethodReportsOpen, rpc.ReportsOpenParams{Path: bad}, nil); err == nil {
			t.Errorf("reports.open %q accepted", bad)
		}
	}

	on := true
	var srv rpc.ReportsServeResult
	e.mustCall(rpc.MethodReportsServe, rpc.ReportsServeParams{On: &on}, &srv)
	if !srv.Running || !strings.HasPrefix(srv.URL, "http://127.0.0.1:") {
		t.Fatalf("reports.serve = %+v", srv)
	}
	s = e.waitState("report URLs", 10*time.Second, func(s rpc.Snapshot) bool {
		r, _ := reportByPath(s, written)
		return s.ReportsURL == srv.URL && r.URL != ""
	})
	r, _ := reportByPath(s, written)
	resp, err := http.Get(r.URL)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(body), "GPU 보고서") {
		t.Errorf("GET %s = %d %q", r.URL, resp.StatusCode, body)
	}
	e.mustCall(rpc.MethodReportsOpen, rpc.ReportsOpenParams{Path: written}, &res)
	if res.URL != r.URL {
		t.Errorf("open URL = %q, want %q", res.URL, r.URL)
	}

	// Restart: the written report (outside every root) is still listed
	// and the server comes back.
	e.stopDaemon()
	if _, err := http.Get(srv.URL + "/"); err == nil {
		t.Error("report server still answers after the daemon stopped")
	}
	e.beforeRun = nil
	e.startDaemon()
	e.waitState("registration and server restored", 15*time.Second, func(s rpc.Snapshot) bool {
		r, ok := reportByPath(s, written)
		return ok && r.Registered && r.Session == id && s.ReportsURL != ""
	})
	off := false
	e.mustCall(rpc.MethodReportsServe, rpc.ReportsServeParams{On: &off}, &srv)
	if srv.Running {
		t.Error("server still running after reports.serve off")
	}
	e.waitState("server URL gone", 10*time.Second, func(s rpc.Snapshot) bool { return s.ReportsURL == "" })
}

// TestUsageFromTranscripts: a turn's Stop makes the daemon read the
// session's transcript; the snapshot carries the session's usage and
// today's total, usage.get adds the window, and the offset cache lives in
// KV (dropped with the session).
func TestUsageFromTranscripts(t *testing.T) {
	e := newEnv(t, withHooks())
	e.startDaemon()
	id := e.newSession("tokens")
	e.waitReady(id)
	e.typeLine(id, "hello")
	one := rpc.Usage{Input: 1200, Output: 300, CacheRead: 5000, CacheWrite: 800}
	s := e.waitState("usage of one turn", 15*time.Second, func(s rpc.Snapshot) bool {
		v, _ := view(s, id)
		return v.Usage != nil && *v.Usage == one
	})
	if s.UsageToday == nil || *s.UsageToday != one {
		t.Errorf("today = %+v, want %+v", s.UsageToday, one)
	}
	e.waitReady(id)
	e.typeLine(id, "again")
	two := rpc.Usage{Input: 2400, Output: 600, CacheRead: 10000, CacheWrite: 1600}
	e.waitState("usage of two turns", 15*time.Second, func(s rpc.Snapshot) bool {
		v, _ := view(s, id)
		return v.Usage != nil && *v.Usage == two
	})
	var res rpc.UsageResult
	e.mustCall(rpc.MethodUsageGet, rpc.UsageParams{Since: time.Now().Add(-time.Hour)}, &res)
	if len(res.Sessions) != 1 || res.Sessions[0].Total != two || res.Sessions[0].Since != two ||
		res.Sessions[0].Messages != 2 || res.Total != two || res.Today != two || res.Sessions[0].Name != "tokens" {
		t.Errorf("usage.get = %+v", res)
	}
	if _, ok := res.Sessions[0].Models["claude-fake"]; !ok {
		t.Errorf("models = %v", res.Sessions[0].Models)
	}
	ctx := context.Background()
	if v, err := e.d.st.GetKV(ctx, usage.KVPrefix+id); err != nil || !strings.Contains(v, `"offset"`) {
		t.Errorf("usage cache in KV = %q, %v", v, err)
	}
	e.mustCall(rpc.MethodSessionKill, rpc.IDParams{ID: id}, nil)
	waitFor(t, 5*time.Second, "usage cache dropped", func() bool {
		_, err := e.d.st.GetKV(ctx, usage.KVPrefix+id)
		return errors.Is(err, store.ErrNotFound)
	})
}

// TestBGSessions: `claude agents --json` (fakeclaude, $FAKECLAUDE_AGENTS)
// fills Snapshot.BG with the background sessions only; bg.attach creates
// an adhoc session of kind bg running `claude attach <id>`, shown, and
// attaching again shows the same session; killing it runs nothing but
// the pane's SIGHUP.
func TestBGSessions(t *testing.T) {
	e := newEnv(t)
	fixture := filepath.Join(e.root, "agents.json")
	body := `[{"id":"bg-1","sessionId":"0d6e8a5c-3f0e-4a59-9a39-5a1d2b7c9e11","name":"nightly","kind":"background","state":"working","cwd":"` + e.cwd + `"},` +
		`{"id":"int-1","name":"interactive","kind":"interactive","state":"idle"}]`
	if err := os.WriteFile(fixture, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKECLAUDE_AGENTS", fixture)
	t.Setenv("FAKECLAUDE_LOG", e.logPath)
	e.startDaemon()
	s := e.waitState("background sessions listed", 15*time.Second, func(s rpc.Snapshot) bool { return len(s.BG) == 1 })
	if b := s.BG[0]; b.ID != "bg-1" || b.Name != "nightly" || !b.Attachable || b.Attached != "" || b.Cwd != e.cwd {
		t.Errorf("bg view = %+v", b)
	}
	var list rpc.BGListResult
	e.mustCall(rpc.MethodBGList, rpc.BGListParams{Refresh: true}, &list)
	if len(list.Sessions) != 1 || list.Reason != "" {
		t.Errorf("bg.list = %+v", list)
	}

	var res rpc.NewResult
	e.mustCall(rpc.MethodBGAttach, rpc.BGAttachParams{ID: "bg-1"}, &res)
	s = e.waitState("bg session shown", 10*time.Second, func(s rpc.Snapshot) bool {
		v, ok := view(s, res.ID)
		return ok && s.Shown == res.ID && v.Kind == rpc.KindBG && len(s.BG) == 1 && s.BG[0].Attached == res.ID
	})
	if v, _ := view(s, res.ID); v.Name != "nightly" || v.Cwd != e.cwd {
		t.Errorf("bg session view = %+v", v)
	}
	waitFor(t, 10*time.Second, "attach started", func() bool { return len(e.starts(res.ID)) == 1 })
	if argv := e.starts(res.ID)[0].Argv; !slices.Equal(argv, []string{"attach", "bg-1"}) {
		t.Errorf("bg session argv = %q", argv)
	}
	var again rpc.NewResult
	e.mustCall(rpc.MethodBGAttach, rpc.BGAttachParams{ID: "bg-1"}, &again)
	if again.ID != res.ID || len(e.state().Sessions) != 1 {
		t.Errorf("second attach = %q (first %q), %d sessions", again.ID, res.ID, len(e.state().Sessions))
	}
	for _, bad := range []string{"-rf", "int-1", "nope"} {
		if err := e.call(rpc.MethodBGAttach, rpc.BGAttachParams{ID: bad}, nil); err == nil {
			t.Errorf("bg.attach %q accepted", bad)
		}
	}
	e.mustCall(rpc.MethodSessionKill, rpc.IDParams{ID: res.ID}, nil)
	for _, l := range e.starts(res.ID) {
		if !slices.Equal(l.Argv, []string{"attach", "bg-1"}) {
			t.Errorf("unexpected claude run for the bg session: %q", l.Argv)
		}
	}
	// The agents command never got a state-changing subcommand.
	calls, _ := os.ReadFile(e.logPath + ".agents")
	for _, l := range strings.Split(strings.TrimSpace(string(calls)), "\n") {
		if !strings.Contains(l, `"argv":["agents","--json"]`) {
			t.Errorf("agents call %s", l)
		}
	}
}

// TestBGSessionsUnsupported: an old claude (agents fails) hides the
// section; bg.list says why.
func TestBGSessionsUnsupported(t *testing.T) {
	e := newEnv(t)
	t.Setenv("FAKECLAUDE_AGENTS_EXIT", "1")
	e.startDaemon()
	var list rpc.BGListResult
	e.mustCall(rpc.MethodBGList, rpc.BGListParams{Refresh: true}, &list)
	if len(list.Sessions) != 0 || !strings.HasPrefix(list.Reason, claude.BGReasonUnsupported) {
		t.Errorf("bg.list = %+v", list)
	}
	if s := e.state(); len(s.BG) != 0 {
		t.Errorf("snapshot BG = %+v", s.BG)
	}
}

// TestReportsOpenFlowReport: reports.open accepts a flow's report
// (<FlowsDir>/<id>/report/report.html), which no scan lists; other files
// under FlowsDir and a symlinked report.html are refused (field demo flow
// I1: `adhoc report open <flow report>` said "no report").
func TestReportsOpenFlowReport(t *testing.T) {
	e := newEnv(t)
	opened := filepath.Join(e.root, "opened.log")
	opener := filepath.Join(e.root, "opener.sh")
	if err := os.WriteFile(opener, []byte("#!/bin/sh\nprintf '%s\\n' \"$1\" >> "+opened+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	e.beforeRun = func(d *Daemon) { d.reports.opener = &reports.Opener{Override: opener} }
	e.startDaemon()
	flows := e.d.p.FlowsDir
	write := func(p string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("<title>flow</title>"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	good := filepath.Join(flows, "4eb3c581", "report", "report.html")
	write(good)
	var res rpc.ReportsOpenResult
	e.mustCall(rpc.MethodReportsOpen, rpc.ReportsOpenParams{Path: good}, &res)
	if !slices.Equal(res.Command, []string{opener, good}) {
		t.Errorf("reports.open flow report = %+v", res)
	}
	if b, _ := os.ReadFile(opened); strings.TrimSpace(string(b)) != good {
		t.Errorf("opener saw %q", b)
	}
	other := filepath.Join(flows, "4eb3c581", "logs", "x.html")
	write(other)
	elsewhere := filepath.Join(e.root, "x.html")
	write(elsewhere)
	link := filepath.Join(flows, "deadbeef", "report", "report.html")
	if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, link); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{other, link, filepath.Join(flows, "nope", "report", "report.html")} {
		if err := e.call(rpc.MethodReportsOpen, rpc.ReportsOpenParams{Path: bad}, nil); err == nil {
			t.Errorf("reports.open %q accepted", bad)
		}
	}
}
