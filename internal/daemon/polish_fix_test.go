package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/claude"
	"github.com/ChahwanSong/adhoc/internal/reports"
	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// TestBGPollSchedule: the next poll comes bgPoll after the last result
// was taken (just past the cache's MinInterval, so it is not a cache hit),
// and a claude without `agents --json` is left alone for
// bgUnsupportedBackoff.
func TestBGPollSchedule(t *testing.T) {
	now := time.Now()
	// The result was stamped when a 3 s run ended, 3 s ago.
	r := claude.BGResult{At: now.Add(-3 * time.Second)}
	if got := bgNextPoll(r, now); got != bgPoll-3*time.Second+bgPollSlack {
		t.Errorf("next poll = %v", got)
	}
	if got := bgNextPoll(claude.BGResult{At: now.Add(-time.Hour)}, now); got != bgPollSlack {
		t.Errorf("next poll after an old result = %v, want %v", got, bgPollSlack)
	}
	if got := bgNextPoll(claude.BGResult{}, now); got != bgPoll {
		t.Errorf("next poll without a stamp = %v", got)
	}
	// The cache really runs again at that point.
	runs := 0
	clock := now
	c := &claude.BGCache{Now: func() time.Time { return clock }, Lister: claude.BGLister{
		Run: func(context.Context, string, ...string) ([]byte, error) { runs++; return []byte("[]"), nil },
	}}
	r = c.Get(t.Context())
	clock = clock.Add(bgNextPoll(r, clock))
	c.Get(t.Context())
	if runs != 2 {
		t.Errorf("agents ran %d times over one scheduled period, want 2", runs)
	}

	for _, reason := range []string{claude.BGReasonNotFound, claude.BGReasonUnsupported} {
		r := claude.BGResult{Reason: reason, At: now.Add(-bgPoll)}
		if !bgBackoff(r, now) {
			t.Errorf("%s: no backoff", reason)
		}
		if bgBackoff(r, now.Add(bgUnsupportedBackoff)) {
			t.Errorf("%s: backoff past %v", reason, bgUnsupportedBackoff)
		}
	}
	if bgBackoff(claude.BGResult{Reason: claude.BGReasonTimeout, At: now}, now) {
		t.Error("a timeout (a slow gateway) backs off like an unsupported claude")
	}
}

// TestReportsOpenFailureGivesURL: when no browser can be started, the
// daemon starts the 127.0.0.1 report server on demand (not remembered)
// and reports.open's error names the URL to paste.
func TestReportsOpenFailureGivesURL(t *testing.T) {
	e := newEnv(t)
	dir := filepath.Join(e.root, "myreports")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	rep := filepath.Join(dir, "a.html")
	if err := os.WriteFile(rep, []byte("<title>A</title>"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.cfg.Reports.Dirs = []string{dir}
	e.cfg.Reports.Port = 0
	failing := filepath.Join(e.root, "opener.sh")
	if err := os.WriteFile(failing, []byte("#!/bin/sh\nexit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	e.beforeRun = func(d *Daemon) { d.reports.opener = &reports.Opener{Override: failing} }
	e.startDaemon()
	e.waitState("report listed", 10*time.Second, func(s rpc.Snapshot) bool {
		_, ok := reportByPath(s, rep)
		return ok
	})
	// The served URL (with the server's capability token) comes back in the
	// result for the client to copy or print, never inside an error text.
	var res rpc.ReportsOpenResult
	err := e.call(rpc.MethodReportsOpen, rpc.ReportsOpenParams{Path: rep}, &res)
	if err != nil || res.OpenError == "" || !strings.HasPrefix(res.URL, "http://127.0.0.1:") {
		t.Fatalf("reports.open with a failing opener = %v, %+v; want OpenError and the URL in the result", err, res)
	}
	if strings.Contains(res.OpenError, res.URL) {
		t.Errorf("OpenError repeats the URL: %q", res.OpenError)
	}
	e.waitState("server URL in the snapshot", 10*time.Second, func(s rpc.Snapshot) bool {
		r, _ := reportByPath(s, rep)
		return strings.HasPrefix(s.ReportsURL, "http://127.0.0.1:") && r.URL != ""
	})
	if _, kvErr := e.d.st.GetKV(t.Context(), kvReportsServe); kvErr == nil {
		t.Error("an on-demand server start was remembered for the next daemon")
	}
}

// TestSessionNamesUnique: a typed name another session has is refused
// (with a free name to try), a name derived from the directory gets a
// -2 suffix, and a rename to a taken name is refused.
func TestSessionNamesUnique(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	a := e.newSession("인프라점검")
	err := e.call(rpc.MethodSessionNew, rpc.NewParams{Name: "인프라점검", Cwd: e.cwd}, nil)
	if err == nil || !strings.Contains(err.Error(), "already exists") || !strings.Contains(err.Error(), "인프라점검-2") {
		t.Fatalf("duplicate name = %v", err)
	}
	var r1, r2 rpc.NewResult
	e.mustCall(rpc.MethodSessionNew, rpc.NewParams{Cwd: e.cwd}, &r1)
	e.mustCall(rpc.MethodSessionNew, rpc.NewParams{Cwd: e.cwd}, &r2)
	base := filepath.Base(e.cwd)
	s := e.state()
	v1, _ := view(s, r1.ID)
	v2, _ := view(s, r2.ID)
	if v1.Name != base || v2.Name != base+"-2" {
		t.Errorf("derived names = %q, %q, want %q, %q", v1.Name, v2.Name, base, base+"-2")
	}
	if err := e.call(rpc.MethodSessionRename, rpc.RenameParams{ID: r1.ID, Name: "인프라점검"}, nil); err == nil {
		t.Error("rename to a taken name accepted")
	}
	// Renaming a session to its own name is fine.
	e.mustCall(rpc.MethodSessionRename, rpc.RenameParams{ID: a, Name: "인프라점검"}, nil)
}

// TestSSHShownState: an SSH window whose ssh runs while its host's probe
// fails reads "connecting", never "connected" next to "down".
func TestSSHShownState(t *testing.T) {
	down := &rpc.HostReach{OK: false, Err: "timeout"}
	up := &rpc.HostReach{OK: true}
	skipped := &rpc.HostReach{Skipped: true}
	for _, c := range []struct {
		st    string
		reach *rpc.HostReach
		want  string
	}{
		{rpc.SSHConnected, down, rpc.SSHConnecting},
		{rpc.SSHConnected, up, rpc.SSHConnected},
		{rpc.SSHConnected, skipped, rpc.SSHConnected},
		{rpc.SSHConnected, nil, rpc.SSHConnected},
		{rpc.SSHDisconnected, down, rpc.SSHDisconnected},
	} {
		if got := sshShownState(c.st, c.reach); got != c.want {
			t.Errorf("sshShownState(%q, %+v) = %q, want %q", c.st, c.reach, got, c.want)
		}
	}
}

// TestSSHCloseReturnsToSession: closing an SSH window that replaced a
// session in the slot shows that session again, not the placeholder.
func TestSSHCloseReturnsToSession(t *testing.T) {
	f := newRemoteFixture(t, "Host gpu1\n  HostName 127.0.0.1\n  Port 1\n", "")
	e := newEnv(t, withRemote(f, time.Hour))
	e.startDaemon()
	e.waitState("gpu1 in the inventory", 10*time.Second, func(s rpc.Snapshot) bool { _, ok := hostView(s, "gpu1"); return ok })
	id := e.newSession("work")
	e.waitReady(id)
	e.waitState("session shown", 10*time.Second, func(s rpc.Snapshot) bool { return s.Shown == id })
	e.mustCall(rpc.MethodSSHOpen, rpc.SSHParams{Host: "gpu1"}, nil)
	e.waitState("ssh window shown", 10*time.Second, func(s rpc.Snapshot) bool { return s.ShownSSH == "gpu1" })
	e.mustCall(rpc.MethodSSHClose, rpc.SSHParams{Host: "gpu1"}, nil)
	e.waitState("session shown again", 10*time.Second, func(s rpc.Snapshot) bool { return s.Shown == id && s.ShownSSH == "" })
}

// TestSSHCloseReturnsOnlyFromItsWindow: the session an SSH window replaced
// comes back only when that window closes while shown. A window closed
// while hidden returns nobody, and a window opened from the placeholder
// closes back to the placeholder, never to an old session.
func TestSSHCloseReturnsOnlyFromItsWindow(t *testing.T) {
	f := newRemoteFixture(t, "Host gpu1\n  HostName 127.0.0.1\n  Port 1\nHost gpu2\n  HostName 127.0.0.1\n  Port 1\n", "")
	e := newEnv(t, withRemote(f, time.Hour))
	e.startDaemon()
	e.waitState("hosts in the inventory", 10*time.Second, func(s rpc.Snapshot) bool {
		_, ok1 := hostView(s, "gpu1")
		_, ok2 := hostView(s, "gpu2")
		return ok1 && ok2
	})
	a := e.newSession("a")
	e.waitReady(a)
	b := e.newSession("b")
	e.waitReady(b)
	e.mustCall(rpc.MethodSessionShow, rpc.IDParams{ID: a}, nil)
	e.waitState("a shown", 10*time.Second, func(s rpc.Snapshot) bool { return s.Shown == a })
	e.mustCall(rpc.MethodSSHOpen, rpc.SSHParams{Host: "gpu1"}, nil)
	e.waitState("gpu1 shown", 10*time.Second, func(s rpc.Snapshot) bool { return s.ShownSSH == "gpu1" })
	// Switch away, then close gpu1 while it is hidden.
	e.mustCall(rpc.MethodSessionShow, rpc.IDParams{ID: b}, nil)
	e.waitState("b shown", 10*time.Second, func(s rpc.Snapshot) bool { return s.Shown == b })
	e.mustCall(rpc.MethodSSHClose, rpc.SSHParams{Host: "gpu1"}, nil)
	e.waitState("b still shown", 10*time.Second, func(s rpc.Snapshot) bool { return s.Shown == b && s.ShownSSH == "" })
	// The placeholder takes the slot (as after killing the last session
	// shown; a kill with sessions left shows a neighbour instead).
	e.d.mu.Lock()
	err := e.d.putInSlot(t.Context(), e.d.lay.placeholder, false)
	e.d.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	e.waitState("placeholder", 10*time.Second, func(s rpc.Snapshot) bool { return s.Shown == "" && s.ShownSSH == "" })
	// From the placeholder: gpu2 closes back to the placeholder, not a.
	e.mustCall(rpc.MethodSSHOpen, rpc.SSHParams{Host: "gpu2"}, nil)
	e.waitState("gpu2 shown", 10*time.Second, func(s rpc.Snapshot) bool { return s.ShownSSH == "gpu2" })
	e.mustCall(rpc.MethodSSHClose, rpc.SSHParams{Host: "gpu2"}, nil)
	e.waitState("gpu2 closed", 10*time.Second, func(s rpc.Snapshot) bool { return s.ShownSSH == "" })
	time.Sleep(300 * time.Millisecond)
	if s := e.state(); s.Shown != "" {
		t.Fatalf("closing gpu2 (opened from the placeholder) showed %q, want the placeholder", s.Shown)
	}
}
