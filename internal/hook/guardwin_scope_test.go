package hook

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/ChahwanSong/adhoc/internal/guardwin"
	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// Tests for the v0.11.0 pre-release scope on the hook side: every
// dangerous pattern but the never list may be covered, and a subagent's
// call only by a window that includes subagent commands.

// agentPayload is bashPayload with agent_id and agent_type set.
func agentPayload(command string) string {
	m := map[string]any{}
	_ = json.Unmarshal([]byte(bashPayload("Bash", command)), &m)
	m["agent_id"], m["agent_type"] = "a1", "fake:worker"
	b, _ := json.Marshal(m)
	return string(b)
}

// TestHookWindowCoverageB: a switch configuration command and a
// systemctl stop of an important unit on a ticked normal host are skipped
// when the daemon covers them; never patterns, a critical host, an
// unknown host and an unreadable command ask without asking the daemon.
func TestHookWindowCoverageB(t *testing.T) {
	noLog(t)
	ge := newGuardEnv(t, guardHostsTOML)
	var got rpc.GuardWindowCheckParams
	n := fakeWindow(t, func(p rpc.GuardWindowCheckParams) (rpc.GuardWindowCheckResult, error) {
		got = p
		return rpc.GuardWindowCheckResult{Covered: true, Hosts: []string{"gpu1", "leaf1"}, Logged: true}, nil
	})
	for _, cmd := range []string{
		"ssh leaf1 configure",
		"ssh leaf1 write memory",
		"ssh gpu1 sudo systemctl stop docker",
		"ssh gpu1 sudo systemctl restart sshd",
		"ssh gpu1 sudo reboot",
	} {
		before := n.Load()
		if out := runGuardHook(t, ge.vars, bashPayload("Bash", cmd)); out != "" || n.Load() != before+1 {
			t.Errorf("%q: %q (%d dials)", cmd, out, n.Load()-before)
		}
		if len(got.Refs) == 0 || got.Refs[0].Kind != guardwin.KindDanger {
			t.Errorf("%q: refs %+v", cmd, got.Refs)
		}
	}
	for _, cmd := range []string{
		"ssh gpu1 'rm -rf /x'",
		"ssh leaf1 erase startup-config",
		"ssh gpu1 sudo systemctl disable sshd",
		"ssh gpu1 mkfs.ext4 /dev/sdb",
		"ssh stor1 sudo reboot",
		"ssh unknown9 sudo reboot",
		`ssh "$H" sudo reboot`,
		"echo cmVib290 | base64 -d | ssh gpu1 bash",
		"ssh gpu1 'reboot; mkfs /dev/sdb'",
	} {
		before := n.Load()
		out := runGuardHook(t, ge.vars, bashPayload("Bash", cmd))
		if out == "" || decodeGuard(t, out).HookSpecificOutput.PermissionDecision != "ask" {
			t.Errorf("%q: %q", cmd, out)
		}
		if n.Load() != before {
			t.Errorf("%q: asked the daemon", cmd)
		}
	}
}

// TestHookWindowUserNever: a [[guard.patterns]] entry with never = true
// (or a name in [guard.window] never) still asks inside a window, and the
// hook does not even ask the daemon; the same pattern without never is
// coverable (review M2).
func TestHookWindowUserNever(t *testing.T) {
	noLog(t)
	ge := newGuardEnv(t, guardHostsTOML)
	n := fakeWindow(t, coveredGPU1)
	if err := os.MkdirAll(filepath.Dir(ge.p.ConfigFile), 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(cfg string) {
		t.Helper()
		if err := os.WriteFile(ge.p.ConfigFile, []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	pats := "[[guard.patterns]]\nname = \"drop database\"\nregexp = '(?i)drop\\s+database'\n%s\n" +
		"[[guard.patterns]]\nname = \"restart app\"\nregexp = 'appctl\\s+restart'\n"
	write(fmt.Sprintf(pats, ""))
	if out := runGuardHook(t, ge.vars, bashPayload("Bash", "ssh gpu1 mysql -e drop database x")); out != "" || n.Load() != 1 {
		t.Fatalf("user pattern without never: %q (%d dials)", out, n.Load())
	}
	write(fmt.Sprintf(pats, "never = true"))
	if out := runGuardHook(t, ge.vars, bashPayload("Bash", "ssh gpu1 mysql -e drop database x")); out == "" || n.Load() != 1 {
		t.Errorf("never = true: %q (%d dials)", out, n.Load())
	}
	if out := runGuardHook(t, ge.vars, bashPayload("Bash", "ssh gpu1 appctl restart")); out != "" || n.Load() != 2 {
		t.Errorf("another user pattern: %q (%d dials)", out, n.Load())
	}
	write(fmt.Sprintf(pats, "") + "\n[guard.window]\nnever = [\"restart app\", \"reboot\"]\n")
	for _, cmd := range []string{"ssh gpu1 appctl restart", "ssh gpu1 sudo reboot"} {
		before := n.Load()
		if out := runGuardHook(t, ge.vars, bashPayload("Bash", cmd)); out == "" || n.Load() != before {
			t.Errorf("[guard.window] never, %q: %q", cmd, out)
		}
	}
}

// TestHookWindowSubagents: a subagent's call reaches the daemon and is
// covered only when the daemon says the window includes subagent
// commands; a main-agent call needs no such flag.
func TestHookWindowSubagents(t *testing.T) {
	noLog(t)
	ge := newGuardEnv(t, guardHostsTOML)
	var got rpc.GuardWindowCheckParams
	sub := false
	n := fakeWindow(t, func(p rpc.GuardWindowCheckParams) (rpc.GuardWindowCheckResult, error) {
		got = p
		return rpc.GuardWindowCheckResult{Covered: true, Hosts: []string{"gpu1"}, Subagents: sub, Logged: true}, nil
	})
	out := runGuardHook(t, ge.vars, agentPayload("ssh gpu1 sudo reboot"))
	if decodeGuard(t, out).HookSpecificOutput.PermissionDecision != "ask" || n.Load() != 1 {
		t.Fatalf("checkbox off: %q (%d dials)", out, n.Load())
	}
	if got.AgentID != "a1" || got.AgentType != "fake:worker" {
		t.Errorf("params %+v", got)
	}
	sub = true
	if out := runGuardHook(t, ge.vars, agentPayload("ssh gpu1 sudo reboot")); out != "" {
		t.Errorf("checkbox on: %q", out)
	}
	// The same rules for a subagent: a never pattern asks without a dial.
	before := n.Load()
	if out := runGuardHook(t, ge.vars, agentPayload("ssh gpu1 'rm -rf /x'")); out == "" || n.Load() != before {
		t.Errorf("subagent never pattern: %q (%d dials)", out, n.Load()-before)
	}
	sub = false
	if out := runGuardHook(t, ge.vars, bashPayload("Bash", "ssh gpu1 sudo reboot")); out != "" {
		t.Errorf("main agent, checkbox off: %q", out)
	}
}
