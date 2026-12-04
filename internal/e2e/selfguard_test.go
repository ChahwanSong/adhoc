//go:build e2e

package e2e

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/remote"
	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// TestSelfProtectionAsks (v0.11 Phase 0): from inside a session, commands
// that drive adhoc itself (keys pressed as a client on adhoc's tmux
// server, a state-changing adhoc verb, a write to adhoc's database) ask;
// read-only tmux and adhoc commands pass silently; every ask is recorded
// as a guard-ask event. fakeclaude only records the guard's decision, so
// nothing runs.
func TestSelfProtectionAsks(t *testing.T) {
	hostsTOML := filepath.Join(t.TempDir(), "hosts.toml")
	writeFile(t, hostsTOML, fmt.Sprintf(`[[host]]
name = "gpu3"
address = "127.0.0.1"
port = %d
group = "gpu"
`, freePort(t)), 0o600)
	h := New(t, inventoryEnv(remote.SSHConfigNone, hostsTOML))
	id := h.NewSession("selfguard")
	h.WaitSession(id, 10*time.Second, func(v rpc.SessionView) bool { return v.State == "idle" })
	decLog := h.FakeLog + ".decisions"
	n := 0
	next := func(cmd string) decision {
		t.Helper()
		h.SessionLine(id, "/fake bash "+cmd)
		n++
		var ds []decision
		h.WaitFor(fmt.Sprintf("decision %d (%s)", n, cmd), 15*time.Second, func() bool {
			ds = readDecisions(t, decLog)
			return len(ds) >= n
		})
		return ds[n-1]
	}
	answerNo := func() {
		t.Helper()
		h.WaitSession(id, 10*time.Second, func(v rpc.SessionView) bool { return v.State == "needs_input" })
		h.SessionLine(id, "n")
		h.WaitSession(id, 10*time.Second, func(v rpc.SessionView) bool { return v.State != "needs_input" })
	}
	db := filepath.Join(h.AdhocHome, "state", "adhoc.db")
	for _, c := range []struct{ cmd, want string }{
		{`tmux send-keys -K M-i`, "adhoc's tmux server"},
		{`adhoc kill other`, "changes adhoc itself"},
		{`sqlite3 ` + db + ` 'delete from events'`, "is adhoc's own state"},
		{`ssh gpu3 'rm -rf /x'`, `dangerous pattern "rm -rf"`},
	} {
		d := next(c.cmd)
		if d.Decision != "ask" || !strings.Contains(d.Reason, c.want) {
			t.Errorf("%q: decision %q (%s), want ask with %q", c.cmd, d.Decision, d.Reason, c.want)
			continue
		}
		answerNo()
	}
	for _, cmd := range []string{`tmux ls`, `adhoc list`} {
		if d := next(cmd); d.Decision != "" {
			t.Errorf("%q: decision %q (%s), want none", cmd, d.Decision, d.Reason)
		}
	}
	h.WaitSession(id, 10*time.Second, func(v rpc.SessionView) bool { return v.State != "working" })
	var asks []string
	h.WaitFor("guard-ask events", 5*time.Second, func() bool {
		asks = asks[:0]
		for _, ev := range h.Events(id) {
			if ev.Kind == "guard-ask" {
				asks = append(asks, ev.Detail)
			}
		}
		return len(asks) >= 4
	})
	joined := strings.Join(asks, "\n")
	for _, want := range []string{"send-keys -K", "adhoc kill other", "gpu3 · rm -rf", "[mode default]"} {
		if !strings.Contains(joined, want) {
			t.Errorf("guard-ask events lack %q:\n%s", want, joined)
		}
	}
}
