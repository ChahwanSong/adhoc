package hook

import (
	"bufio"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/guardwin"
	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// Tests for the hook's maintenance-window path (v0.11 Phase 1).

// fakeWindow replaces windowCheck for a test: every call is counted and
// answered by answer.
func fakeWindow(t *testing.T, answer func(rpc.GuardWindowCheckParams) (rpc.GuardWindowCheckResult, error)) *atomic.Int32 {
	t.Helper()
	var n atomic.Int32
	prev := windowCheck
	windowCheck = func(getenv func(string) string, p rpc.GuardWindowCheckParams) (rpc.GuardWindowCheckResult, error) {
		n.Add(1)
		return answer(p)
	}
	t.Cleanup(func() { windowCheck = prev })
	return &n
}

func coveredGPU1(p rpc.GuardWindowCheckParams) (rpc.GuardWindowCheckResult, error) {
	return rpc.GuardWindowCheckResult{Covered: true, Hosts: []string{"gpu1"}, Logged: true}, nil
}

func noLog(t *testing.T) {
	prev := logGuardAsk
	logGuardAsk = func(func(string) string, Event) {}
	t.Cleanup(func() { logGuardAsk = prev })
}

func TestGuardNoDialOnAllowDeny(t *testing.T) {
	noLog(t)
	ge := newGuardEnv(t, guardHostsTOML)
	n := fakeWindow(t, coveredGPU1)
	if out := runGuardHook(t, ge.vars, bashPayload("Bash", "ssh gpu1 uptime")); out != "" || n.Load() != 0 {
		t.Fatalf("allow: %q, %d dials", out, n.Load())
	}
	for _, mod := range []func(map[string]string){
		func(v map[string]string) { v[EnvFlow] = "f1" },
		func(v map[string]string) { v[EnvEntrypoint] = "sdk-cli" },
		func(v map[string]string) { delete(v, EnvPane); delete(v, EnvSID) },
	} {
		v := maps(ge.vars)
		mod(v)
		out := runGuardHook(t, v, bashPayload("Bash", "ssh gpu1 sudo reboot"))
		if decodeGuard(t, out).HookSpecificOutput.PermissionDecision != "deny" || n.Load() != 0 {
			t.Errorf("unattended: %q, %d dials", out, n.Load())
		}
	}
}

func TestHookWindowANDDaemon(t *testing.T) {
	noLog(t)
	ge := newGuardEnv(t, guardHostsTOML)
	cmd := bashPayload("Bash", "ssh gpu1 sudo reboot")
	n := fakeWindow(t, coveredGPU1)
	if out := runGuardHook(t, ge.vars, cmd); out != "" || n.Load() != 1 {
		t.Fatalf("covered: %q (%d dials)", out, n.Load())
	}
	fakeWindow(t, func(rpc.GuardWindowCheckParams) (rpc.GuardWindowCheckResult, error) {
		return rpc.GuardWindowCheckResult{Covered: true, Hosts: []string{"gpu2"}}, nil
	})
	if out := runGuardHook(t, ge.vars, cmd); decodeGuard(t, out).HookSpecificOutput.PermissionDecision != "ask" {
		t.Errorf("daemon hosts lack gpu1: %q", out)
	}
	fakeWindow(t, func(rpc.GuardWindowCheckParams) (rpc.GuardWindowCheckResult, error) {
		return rpc.GuardWindowCheckResult{}, nil
	})
	if out := runGuardHook(t, ge.vars, cmd); decodeGuard(t, out).HookSpecificOutput.PermissionDecision != "ask" {
		t.Errorf("daemon says no: %q", out)
	}
}

func TestMixedFindingsByteIdentical(t *testing.T) {
	noLog(t)
	ge := newGuardEnv(t, guardHostsTOML)
	cmd := bashPayload("Bash", "ssh gpu1 'reboot; rm -rf /x'")
	fakeWindow(t, func(rpc.GuardWindowCheckParams) (rpc.GuardWindowCheckResult, error) {
		return rpc.GuardWindowCheckResult{}, errors.New("no daemon")
	})
	without := runGuardHook(t, ge.vars, cmd)
	n := fakeWindow(t, coveredGPU1)
	with := runGuardHook(t, ge.vars, cmd)
	if with != without || without == "" || n.Load() != 0 {
		t.Fatalf("with a window %q, without %q, %d dials", with, without, n.Load())
	}
	if strings.Contains(strings.ToLower(with), "window") || strings.Contains(with, "maint") {
		t.Errorf("reason mentions windows: %s", with)
	}
}

// fakeWinDaemon serves guard.window.check on a unix socket with handle.
func fakeWinDaemon(t *testing.T, sock string, handle func(line []byte) string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				sc := bufio.NewScanner(c)
				for sc.Scan() {
					if out := handle(sc.Bytes()); out != "" {
						_, _ = c.Write([]byte(out + "\n"))
					}
				}
			}()
		}
	}()
}

func TestWindowFailClosed(t *testing.T) {
	noLog(t)
	ge := newGuardEnv(t, guardHostsTOML)
	cmd := bashPayload("Bash", "ssh gpu1 sudo reboot")
	ask := func(what string) {
		t.Helper()
		start := time.Now()
		out := runGuardHook(t, ge.vars, cmd)
		if decodeGuard(t, out).HookSpecificOutput.PermissionDecision != "ask" {
			t.Errorf("%s: %q", what, out)
		}
		if took := time.Since(start); took > 2*time.Second {
			t.Errorf("%s: took %v", what, took)
		}
	}
	ask("no daemon")
	idOf := func(line []byte) int64 {
		var r rpc.Request
		_ = json.Unmarshal(line, &r)
		return r.ID
	}
	sock := ge.p.CtlSocket
	var mode atomic.Value
	mode.Store("slow")
	fakeWinDaemon(t, sock, func(line []byte) string {
		id := idOf(line)
		switch mode.Load().(string) {
		case "slow":
			time.Sleep(200 * time.Millisecond)
			b, _ := json.Marshal(rpc.Response{ID: id, Result: json.RawMessage(`{"covered":true,"hosts":["gpu1"]}`)})
			return string(b)
		case "garbage":
			return "{not json"
		case "unknown":
			b, _ := json.Marshal(rpc.Response{ID: id, Error: `unknown method "guard.window.check"`})
			return string(b)
		}
		b, _ := json.Marshal(rpc.Response{ID: id, Result: json.RawMessage(`{"covered":true,"hosts":["gpu1"],"logged":true}`)})
		return string(b)
	})
	start := time.Now()
	res, err := callWindowCheck(envFunc(ge.vars), rpc.GuardWindowCheckParams{SID: "x"})
	if err == nil || res.Covered || time.Since(start) > 180*time.Millisecond {
		t.Errorf("slow daemon: %+v %v after %v", res, err, time.Since(start))
	}
	ask("slow daemon")
	mode.Store("garbage")
	ask("garbage reply")
	mode.Store("unknown")
	ask("old daemon")
	mode.Store("ok")
	if out := runGuardHook(t, ge.vars, cmd); out != "" {
		t.Errorf("a real covered answer: %q", out)
	}
}

func TestWindowSkipsWhen(t *testing.T) {
	noLog(t)
	ge := newGuardEnv(t, guardHostsTOML)
	n := fakeWindow(t, coveredGPU1)
	cases := map[string]struct {
		vars    map[string]string
		payload string
	}{}
	agent := map[string]any{}
	_ = json.Unmarshal([]byte(bashPayload("Bash", "ssh gpu1 sudo reboot")), &agent)
	agent["agent_id"] = "a1"
	b, _ := json.Marshal(agent)
	cases["subagent"] = struct {
		vars    map[string]string
		payload string
	}{ge.vars, string(b)}
	noSID := maps(ge.vars)
	delete(noSID, EnvSID)
	cases["no ADHOC_SID"] = struct {
		vars    map[string]string
		payload string
	}{noSID, bashPayload("Bash", "ssh gpu1 sudo reboot")}
	cfgDir := filepath.Dir(ge.p.ConfigFile)
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, c := range cases {
		out := runGuardHook(t, c.vars, c.payload)
		if decodeGuard(t, out).HookSpecificOutput.PermissionDecision != "ask" {
			t.Errorf("%s: %q", name, out)
		}
	}
	if n.Load() != 0 {
		t.Errorf("%d dials", n.Load())
	}
	// Disabled in config.
	if err := os.WriteFile(ge.p.ConfigFile, []byte("[guard.window]\nenable = false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := runGuardHook(t, ge.vars, bashPayload("Bash", "ssh gpu1 sudo reboot")); out == "" || n.Load() != 0 {
		t.Errorf("disabled: %q, %d dials", out, n.Load())
	}
	os.Remove(ge.p.ConfigFile)
	// A file tool, a malformed payload, the guard timeout: no dial.
	pl, _ := json.Marshal(map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Write", "cwd": "/w",
		"tool_input": map[string]any{"file_path": ge.p.ConfigFile, "content": "x"}})
	runGuardHook(t, ge.vars, string(pl))
	runGuardHook(t, ge.vars, `{"tool_name": "Bash", "tool_input": {"command": 7}, "x": "ssh gpu1 reboot"}`)
	prev := guardTimeout
	guardTimeout = time.Nanosecond
	runGuardHook(t, ge.vars, bashPayload("Bash", "ssh gpu1 sudo reboot"))
	guardTimeout = prev
	// The timed-out check goroutine may still be reading (and caching) the
	// inventory under the temp dir: let it finish before cleanup.
	time.Sleep(300 * time.Millisecond)
	if n.Load() != 0 {
		t.Errorf("%d dials for file tool, malformed payload or timeout", n.Load())
	}
}

func TestWindowNeverCoversSelf(t *testing.T) {
	noLog(t)
	ge := newGuardEnv(t, guardHostsTOML)
	vars := inPane(ge.vars)
	fakeWindow(t, func(p rpc.GuardWindowCheckParams) (rpc.GuardWindowCheckResult, error) {
		return rpc.GuardWindowCheckResult{Covered: true, Hosts: guardwin.RefHosts(p.Refs)}, nil
	})
	for _, cmd := range []string{
		"tmux send-keys -K M-i",
		"tmux -L adhoc-test-guardself run-shell 'adhoc form window x'",
		"tmux send-keys 1 Enter",
		"adhoc form window x",
		"adhoc guard window open",
		"socat - UNIX-CONNECT:" + ge.p.CtlSocket,
		"sqlite3 " + ge.p.DBFile,
		"echo '{}' > " + filepath.Join(ge.vars["HOME"], ".claude", "settings.json"),
		"ssh stor1 sudo reboot",
		"ssh gpu1 'rm -rf /x'",
		"ssh gpu1 reboot; tmux send-keys -K M-i",
	} {
		out := runGuardHook(t, vars, bashPayload("Bash", cmd))
		if out == "" || decodeGuard(t, out).HookSpecificOutput.PermissionDecision != "ask" {
			t.Errorf("%q: %q", cmd, out)
		}
	}
}

func TestPayloadModeMissing(t *testing.T) {
	noLog(t)
	ge := newGuardEnv(t, guardHostsTOML)
	var got rpc.GuardWindowCheckParams
	fakeWindow(t, func(p rpc.GuardWindowCheckParams) (rpc.GuardWindowCheckResult, error) {
		got = p
		return rpc.GuardWindowCheckResult{}, nil
	})
	runGuardHook(t, ge.vars, strings.Replace(bashPayload("Bash", "ssh gpu1 sudo reboot"), `"permission_mode":"default",`, "", 1))
	if got.ModeKnown || got.PermissionMode != "" || got.SID != "sid-guard" || len(got.Refs) != 1 || got.ToolUseID != "toolu_01" {
		t.Errorf("params %+v", got)
	}
	runGuardHook(t, ge.vars, bashPayload("Bash", "ssh gpu1 sudo reboot"))
	if !got.ModeKnown || got.PermissionMode != "default" || got.Summary == "" {
		t.Errorf("params %+v", got)
	}
}

func TestWindowLoggedSkipsSpool(t *testing.T) {
	ge := newGuardEnv(t, guardHostsTOML)
	if err := os.MkdirAll(filepath.Dir(ge.p.SpoolFile), 0o700); err != nil {
		t.Fatal(err)
	}
	fakeWindow(t, func(rpc.GuardWindowCheckParams) (rpc.GuardWindowCheckResult, error) {
		return rpc.GuardWindowCheckResult{Logged: true}, nil
	})
	runGuardHook(t, ge.vars, bashPayload("Bash", "ssh gpu1 sudo reboot"))
	if evs := spooled(t, ge.p.SpoolFile); len(evs) != 0 {
		t.Errorf("logged ask spooled: %+v", evs)
	}
	fakeWindow(t, func(rpc.GuardWindowCheckParams) (rpc.GuardWindowCheckResult, error) {
		return rpc.GuardWindowCheckResult{}, errors.New("down")
	})
	runGuardHook(t, ge.vars, bashPayload("Bash", "ssh gpu1 sudo reboot"))
	if evs := spooled(t, ge.p.SpoolFile); len(evs) != 1 {
		t.Errorf("unlogged ask not spooled: %+v", evs)
	}
}

// TestHookWindowBundled: a tool call that runs another remote command next
// to the covered one is covered only while Claude can prompt; the hook
// does not even ask the daemon otherwise (a missing mode counts as unable
// to prompt).
func TestHookWindowBundled(t *testing.T) {
	noLog(t)
	ge := newGuardEnv(t, guardHostsTOML)
	n := fakeWindow(t, coveredGPU1)
	cmd := bashPayload("Bash", "ssh gpu1 'sudo reboot; mv /etc /etc.bak'")
	if out := runGuardHook(t, ge.vars, cmd); out != "" || n.Load() != 1 {
		t.Fatalf("default mode: %q (%d dials)", out, n.Load())
	}
	for _, p := range []string{
		strings.Replace(cmd, `"permission_mode":"default"`, `"permission_mode":"bypassPermissions"`, 1),
		strings.Replace(cmd, `"permission_mode":"default",`, "", 1),
	} {
		if out := runGuardHook(t, ge.vars, p); decodeGuard(t, out).HookSpecificOutput.PermissionDecision != "ask" || n.Load() != 1 {
			t.Errorf("cannot prompt: %q (%d dials)", out, n.Load())
		}
	}
	// A single remote statement stays coverable in bypassPermissions.
	single := strings.Replace(bashPayload("Bash", "ssh gpu1 sudo reboot"), `"permission_mode":"default"`, `"permission_mode":"bypassPermissions"`, 1)
	if out := runGuardHook(t, ge.vars, single); out != "" {
		t.Errorf("single statement, bypassPermissions: %q", out)
	}
}
