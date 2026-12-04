package remote

import (
	"strings"
	"testing"
)

// TestGuardDocumentedExamples: every command below is an example the
// README's guard section or the roadmap names; the code behaves as the
// docs say.
func TestGuardDocumentedExamples(t *testing.T) {
	dir := t.TempDir()
	writeExecFile(t, dir, "fix.sh", "#!/bin/bash\necho start\n"+dangerLine+"\n", 0o755)
	writeExecFile(t, dir, "fix.pl", "#!/usr/bin/perl\nsystem('ssh', 'stor1', 'zpool destroy tank');\n", 0o755)
	writeExecFile(t, dir, "fix.rb", "system('ssh stor1 zpool destroy tank')\n", 0o644)
	ask := []string{
		// README: "sh/zsh/dash/ksh fix.sh".
		"zsh fix.sh", "dash fix.sh", "ksh fix.sh",
		// README: launchers (view/ex) and tmux shell-command arguments.
		"view -c '!ssh stor1 zpool destroy tank' x",
		"ex -c ':!ssh stor1 zpool destroy tank' x",
		"tmux display-popup 'ssh stor1 zpool destroy tank'",
		"tmux split-window 'ssh stor1 zpool destroy tank'",
		"tmux respawn-pane -k 'ssh stor1 zpool destroy tank'",
		// README: interpreter scripts by argv and by shebang.
		"./fix.pl", "ruby fix.rb",
	}
	for _, cmd := range ask {
		d := CheckWith(cmd, execHosts(), CheckOptions{Cwd: dir})
		if d.Action != ActionAsk {
			t.Errorf("%q: %s (%s), want ask", cmd, d.Action, d.Reason)
		}
	}
	// README: the reason cites the location, never the content.
	d := CheckWith("bash fix.sh", execHosts(), CheckOptions{Cwd: dir})
	if !strings.Contains(d.Reason, "fix.sh:3") || strings.Contains(d.Reason, "echo start") {
		t.Errorf("reason %q: want fix.sh:3 and no content", d.Reason)
	}
	// Roadmap P3: text typed into a non-SSH pane is matched against every
	// vendor pattern, so a local rm -rf build asks (documented false ask).
	if d := CheckWith("tmux send-keys -t work 'rm -rf build' Enter", execHosts(), CheckOptions{Cwd: dir}); d.Action != ActionAsk {
		t.Logf("roadmap P3 false-ask claim does not hold: %s (%s)", d.Action, d.Reason)
	}
	// README "가드 자기보호" (v0.11): examples that ask, and that pass.
	se := newSelfEnv(t)
	for _, cmd := range []string{"tmux send-keys -K M-i", "tmux send-keys -t ma y", "adhoc kill other", "adhoc",
		"socat - UNIX-CONNECT:" + se.p.CtlSocket, "curl --unix-socket " + se.p.CtlSocket + " http://x/",
		"sqlite3 " + se.p.DBFile, "echo '{}' > .claude/settings.local.json"} {
		if d := CheckWith(cmd, execHosts(), se.opts(false)); d.Action != ActionAsk {
			t.Errorf("%q: %s, want ask", cmd, d.Action)
		}
	}
	for _, cmd := range []string{"tmux ls", "tmux capture-pane -p -t %3", "tmux send-keys -t build make Enter",
		"env -u TMUX tmux kill-server", "tmux -L work kill-server", "adhoc list", "adhoc restore", "ADHOC_HOME=/tmp/x adhoc kill a",
		"ls -la " + se.p.CtlSocket, "sqlite3 " + se.p.DBFile + " .schema", "cat ~/.claude/settings.json"} {
		if d := CheckWith(cmd, execHosts(), se.opts(false)); d.Action != ActionAllow {
			t.Errorf("%q: %s (%s), want allow", cmd, d.Action, d.Reason)
		}
	}
	// README limitation: a script found on PATH (no '/') is not followed.
	if d := CheckWith("fix.sh", execHosts(), CheckOptions{Cwd: dir}); d.Action != ActionAllow {
		t.Logf("PATH lookup: %s (%s)", d.Action, d.Reason)
	}
}
