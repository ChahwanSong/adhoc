package cli

import (
	"slices"
	"strings"
	"testing"

	"github.com/ChahwanSong/adhoc/internal/remote"
	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// TestSSHCommands: `adhoc ssh <host>` asks the daemon for the SSH window,
// `focus hosts` is a valid target, and the internal commands reject bad
// usage with exit 2.
func TestSSHCommands(t *testing.T) {
	ta := newTestApp(t)
	if code := ta.exec("ssh", "gpu1"); code != 0 {
		t.Fatalf("ssh gpu1 = %d: %s", code, ta.errb)
	}
	if code := ta.exec("focus", "hosts"); code != 0 {
		t.Fatalf("focus hosts = %d: %s", code, ta.errb)
	}
	if code := ta.exec("ssh", "--close", "gpu1"); code != 0 {
		t.Fatalf("ssh --close gpu1 = %d: %s", code, ta.errb)
	}
	got := ta.d.taken()
	if !slices.ContainsFunc(got, func(c string) bool { return strings.Contains(c, rpc.MethodSSHClose) && strings.Contains(c, `"gpu1"`) }) {
		t.Errorf("ssh --close: calls = %q", got)
	}
	if !slices.ContainsFunc(got, func(c string) bool { return strings.Contains(c, rpc.MethodSSHOpen) && strings.Contains(c, `"gpu1"`) }) ||
		!slices.ContainsFunc(got, func(c string) bool { return strings.Contains(c, rpc.MethodUIFocus) && strings.Contains(c, `"hosts"`) }) {
		t.Errorf("calls = %q", got)
	}
	for _, args := range [][]string{
		{"ssh"}, {"ssh", "-oProxyCommand=x"}, {"ssh", "a", "b"}, {"ssh", "--close"}, {"ssh", "--close", "-x"},
		{"exec-popup"}, {"exec-popup", "-g", "gpu", "extra"},
	} {
		if code := ta.exec(args...); code != 2 {
			t.Errorf("%q = %d, want 2 (%s)", args, code, ta.errb)
		}
	}
	if len(ta.d.taken()) != 0 {
		t.Error("a usage error reached the daemon")
	}
}

// TestServerEnvPassesInventoryOverrides: ADHOC_SSH_CONFIG and ADHOC_HOSTS
// reach the tmux server (the daemon, SSH windows and popups read the same
// inventory as the launching shell).
func TestServerEnvPassesInventoryOverrides(t *testing.T) {
	vars := map[string]string{remote.EnvSSHConfig: "/tmp/x/ssh_config", remote.EnvHosts: "/tmp/x/hosts.toml"}
	env := serverEnv(nil, nil, func(k string) string { return vars[k] }, "adhoc-test-env")
	for _, want := range []string{"ADHOC_SSH_CONFIG=/tmp/x/ssh_config", "ADHOC_HOSTS=/tmp/x/hosts.toml"} {
		if !slices.Contains(env, want) {
			t.Errorf("server env lacks %s: %q", want, env)
		}
	}
}

func TestExecTarget(t *testing.T) {
	if got := execTarget([]string{"gpu"}, []string{"a", "b"}, []string{"prod"}); got != "group gpu + a, b + tag prod" {
		t.Errorf("execTarget = %q", got)
	}
	if got := oneLineText("a\n\x1b[2Jb  c "+strings.Repeat("x", 300), 20); strings.ContainsAny(got, "\n\x1b") || len([]rune(got)) != 20 {
		t.Errorf("oneLineText = %q", got)
	}
}
