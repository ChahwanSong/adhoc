package daemon

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/hook"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/status"
	"github.com/ChahwanSong/adhoc/internal/store"
)

// TestNoRestoreForClosedWindowsOnDaemonRespawn: windows the user closed
// while the server lived (a working session's window, and the pane of the
// last shown session) are not relaunched when only the daemon restarts, and
// keep "exited (not running)" instead of becoming suspended.
func TestNoRestoreForClosedWindowsOnDaemonRespawn(t *testing.T) {
	e := newEnv(t)
	e.cfg.Claude.StaggerRestoreSeconds = testStagger
	e.startDaemon()
	busy, idle, fresh := e.threeSessions()
	ctx := context.Background()
	// busy is shown (last_shown) and working; idle is hidden.
	if _, err := e.tm.Run(ctx, "kill-pane", "-t", e.paneOf(busy).ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.tm.Run(ctx, "kill-window", "-t", e.homeWindow(idle)); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{busy, idle} {
		e.waitState(id[:8]+" not running", 5*time.Second, func(s rpc.Snapshot) bool {
			v, _ := view(s, id)
			return v.State == string(status.Exited) && v.Detail == detailNotRunning
		})
	}

	e.stopDaemon()
	e.startDaemon()
	if st := e.waitRestored(); st.Total != 0 {
		t.Fatalf("restore status after a daemon respawn = %+v, want nothing", st)
	}
	time.Sleep(600 * time.Millisecond) // a few ticks
	for _, id := range []string{busy, idle, fresh} {
		if l := e.starts(id); len(l) != 1 {
			t.Errorf("%s started again after a daemon respawn: %+v", id[:8], l)
		}
	}
	for _, id := range []string{busy, idle} {
		if v := e.stateOf(id); v.State != string(status.Exited) || v.Detail != detailNotRunning {
			t.Errorf("%s after a daemon respawn: %s/%s, want exited/not running", id[:8], v.State, v.Detail)
		}
	}
	if _, err := e.d.st.GetKV(ctx, kvInterruptedPrefix+busy); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("closing a working session's window recorded it as interrupted (%v)", err)
	}

	// show still refuses them; resume starts them.
	if err := e.call(rpc.MethodSessionShow, rpc.IDParams{ID: idle}, nil); err == nil {
		t.Error("show of a closed session succeeded")
	}
	e.mustCall(rpc.MethodSessionResume, rpc.IDParams{ID: idle}, nil)
	e.waitReady(idle)
	if l := e.starts(idle); len(l) != 2 || lastArg(l[1]) == config.DefaultResumePrompt {
		t.Errorf("starts of idle after resume: %+v", l)
	}
}

// claudeWrapper is a replaceable claude binary for restore tests: a shell
// script that runs fakeclaude, or another program, or is missing.
type claudeWrapper string

func newClaudeWrapper(t *testing.T) claudeWrapper {
	w := claudeWrapper(filepath.Join(t.TempDir(), "claude"))
	w.set(t, "exec "+fakeBin+" \"$@\"")
	return w
}

func (w claudeWrapper) set(t *testing.T, body string) {
	t.Helper()
	tmp := string(w) + ".tmp"
	if err := os.WriteFile(tmp, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, string(w)); err != nil {
		t.Fatal(err)
	}
}

func (w claudeWrapper) fake(t *testing.T) { w.set(t, "exec "+fakeBin+" \"$@\"") }

func (w claudeWrapper) remove(t *testing.T) {
	t.Helper()
	if err := os.Remove(string(w)); err != nil {
		t.Fatal(err)
	}
}

// TestFailedRestoreKeepsResumePrompt: a restore launch that fails (claude
// missing at daemon start) leaves the session exited/restore failed, and a
// later manual resume still passes the resume prompt.
func TestFailedRestoreKeepsResumePrompt(t *testing.T) {
	w := newClaudeWrapper(t)
	e := newEnv(t, withClaude(string(w)))
	e.cfg.Claude.StaggerRestoreSeconds = testStagger
	e.startDaemon()
	busy, _, fresh := e.threeSessions()
	e.mustCall(rpc.MethodSessionShow, rpc.IDParams{ID: fresh}, nil)

	e.reboot()
	w.remove(t)
	e.startDaemon()
	e.waitRestored()
	if v := e.stateOf(busy); v.State != string(status.Exited) || v.Detail != detailRestoreFailed {
		t.Fatalf("busy with claude missing: %s/%s, want exited/restore failed", v.State, v.Detail)
	}
	w.fake(t)
	e.mustCall(rpc.MethodSessionResume, rpc.IDParams{ID: busy}, nil)
	waitFor(t, 10*time.Second, "busy relaunched", func() bool { return len(e.starts(busy)) == 2 })
	if l := e.starts(busy); lastArg(l[1]) != config.DefaultResumePrompt {
		t.Fatalf("resume of a failed restore: %q, want the resume prompt", l[1].Argv)
	}
	// Once claude reports in, the pending prompt is gone.
	e.waitState("busy's resumed turn", 10*time.Second, func(s rpc.Snapshot) bool {
		v, _ := view(s, busy)
		return v.State == string(status.Idle) || v.State == string(status.Done) || v.State == string(status.Working)
	})
	waitFor(t, 5*time.Second, "pending resume prompt cleared", func() bool {
		e.d.mu.Lock()
		defer e.d.mu.Unlock()
		_, err := e.d.st.GetKV(context.Background(), kvInterruptedPrefix+busy)
		return errors.Is(err, store.ErrNotFound)
	})
}

// TestRestorePromptSurvivesSecondReboot: a session relaunched with the
// resume prompt whose claude never reports in (here a stand-in that only
// sleeps) is still interrupted at the next reboot and gets the prompt again.
func TestRestorePromptSurvivesSecondReboot(t *testing.T) {
	w := newClaudeWrapper(t)
	e := newEnv(t, withClaude(string(w)))
	e.cfg.Claude.StaggerRestoreSeconds = testStagger
	e.startDaemon()
	busy, _, fresh := e.threeSessions()
	e.mustCall(rpc.MethodSessionShow, rpc.IDParams{ID: fresh}, nil)

	e.reboot()
	w.set(t, "exec sleep 60") // starts, never reports in
	e.startDaemon()
	e.waitRestored()
	if v := e.stateOf(busy); v.State != string(status.Restoring) {
		t.Fatalf("busy after the first restore: %s/%s, want restoring", v.State, v.Detail)
	}

	w.fake(t)
	e.reboot()
	e.startDaemon()
	e.waitRestored()
	l := e.starts(busy)
	if len(l) != 2 || lastArg(l[1]) != config.DefaultResumePrompt {
		t.Fatalf("starts of busy after the second reboot: %+v, want a relaunch with the resume prompt", l)
	}
}

// TestRestoreFoldsSpooledHooks: a turn started while no daemon ran (its
// UserPromptSubmit only reached the spool) makes the session interrupted at
// the next reboot, although its stored status says idle and its transcript
// ends in a plain prompt or a complete turn.
func TestRestoreFoldsSpooledHooks(t *testing.T) {
	e := newEnv(t)
	e.cfg.Claude.StaggerRestoreSeconds = testStagger
	e.startDaemon()
	a := e.newSession("a")
	e.prompted(a)
	b := e.newSession("b")
	e.prompted(b)
	e.mustCall(rpc.MethodSessionShow, rpc.IDParams{ID: b}, nil)
	e.stopDaemon()

	time.Sleep(10 * time.Millisecond) // after a's stored updated_at
	ev := hook.Event{Event: hook.UserPromptSubmit, TS: time.Now().UnixNano(), SID: a, SessionID: a, PromptHead: "more"}
	if err := hook.AppendSpool(e.p.SpoolFile, ev); err != nil {
		t.Fatal(err)
	}
	e.reboot()
	e.startDaemon()
	if st := e.waitRestored(); st.Total != 2 {
		t.Fatalf("restore status = %+v, want a (spooled turn) and b (shown last)", st)
	}
	if l := e.starts(a); len(l) != 2 || lastArg(l[1]) != config.DefaultResumePrompt {
		t.Fatalf("starts of a: %+v, want a relaunch with the resume prompt", l)
	}
}

// TestResumePromptPassedLiterally: tmux does not format-expand the shell
// command of new-window, so a resume prompt with '#' sequences reaches
// claude unchanged (and nothing in it runs).
func TestResumePromptPassedLiterally(t *testing.T) {
	e := newEnv(t)
	e.cfg.Claude.StaggerRestoreSeconds = testStagger
	e.cfg.Claude.ResumePrompt = "continue #{session_name} #(echo INJ) ## #[bold] 'quoted' $HOME"
	e.startDaemon()
	busy, _, _ := e.threeSessions()
	e.reboot()
	e.startDaemon()
	e.waitRestored()
	l := e.starts(busy)
	if len(l) != 2 || lastArg(l[1]) != e.cfg.Claude.ResumePrompt {
		t.Fatalf("starts of busy: %+v, want the prompt verbatim", l)
	}
}

func TestStatDirsBounded(t *testing.T) {
	dir := t.TempDir()
	hung := filepath.Join(dir, "hung")
	release := make(chan struct{})
	defer close(release)
	old := statFn
	statFn = func(p string) (fs.FileInfo, error) {
		if p == hung {
			<-release
		}
		return os.Stat(p)
	}
	defer func() { statFn = old }()

	start := time.Now()
	got := statDirs([]string{dir, hung, filepath.Join(dir, "gone"), dir}, 200*time.Millisecond)
	if el := time.Since(start); el > 2*time.Second {
		t.Errorf("statDirs took %v", el)
	}
	want := map[string]dirState{dir: dirOK, hung: dirUnavailable, filepath.Join(dir, "gone"): dirMissing}
	for p, w := range want {
		if got[p] != w {
			t.Errorf("statDirs[%s] = %v, want %v", p, got[p], w)
		}
	}
}

func TestReportedIn(t *testing.T) {
	for _, c := range []struct {
		info status.Info
		want bool
	}{
		{status.Info{State: status.Idle}, true},
		{status.Info{State: status.Working}, true},
		{status.Info{State: status.NeedsInput, Detail: "permission: Bash"}, true},
		{status.Info{State: status.NeedsInput, Detail: "trust"}, false},
		{status.Info{State: status.Exited, Detail: "exit 1"}, false},
		{status.Info{State: status.Restoring}, false},
		{status.Info{State: status.Starting}, false},
	} {
		if got := reportedIn(c.info); got != c.want {
			t.Errorf("reportedIn(%s/%s) = %v, want %v", c.info.State, c.info.Detail, got, c.want)
		}
	}
}

func TestInterruptedExit(t *testing.T) {
	for detail, want := range map[string]bool{
		"signal 9": true, hook.ReasonOther: true,
		detailNotRunning: false, "exit 0": false, hook.ReasonPromptInputExit: false,
	} {
		if got := interruptedExit(detail); got != want {
			t.Errorf("interruptedExit(%q) = %v, want %v", detail, got, want)
		}
	}
}
