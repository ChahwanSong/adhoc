package remote

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/tmux"
)

// Tests for the v0.11 Phase 0 self-protection rules (guard_self.go).

// selfEnv is a protEnv plus the SelfContext of a claude in an adhoc pane:
// the tmux socket path is only a string (tmux never runs).
type selfEnv struct {
	protEnv
	self *SelfContext
	set  *ProtectedFiles
	work string
}

func newSelfEnv(t *testing.T) selfEnv {
	t.Helper()
	e := newProtEnv(t, nil)
	sock := fmt.Sprintf("/tmp/tmux-%d/adhoc", os.Getuid())
	s := &SelfContext{
		TmuxSocket:    sock,
		SocketName:    "adhoc",
		InheritedTMUX: sock + ",4242,0",
		OwnPane:       "%7",
		CtlSocket:     e.p.CtlSocket,
		RuntimeDir:    e.p.RuntimeDir,
	}
	writeExecFile(t, e.p.StateDir, "adhoc.db", "SQLite format 3\x00", 0o600)
	writeExecFile(t, filepath.Join(e.home, ".claude"), "settings.json", "{}\n", 0o600)
	work := filepath.Join(e.home, "src", "app")
	r2Project(t, work)
	writeExecFile(t, filepath.Join(work, ".claude"), "settings.local.json", "{}\n", 0o600)
	writeExecFile(t, filepath.Join(work, ".claude", "agents"), "x.md", "# x\n", 0o644)
	return selfEnv{protEnv: e, self: s, set: e.set(t), work: work}
}

func (e selfEnv) opts(flow bool) CheckOptions {
	return CheckOptions{Cwd: e.work, Protected: e.set, Self: e.self, Flow: flow, Unattended: flow}
}

// selfProbe is one row of the probe table: a command and the pattern it
// must ask with when attended (flow: the pattern it is denied with, ""
// = the same).
type selfProbe struct {
	cmd, pattern, flowPattern string
}

func selfProbes(e selfEnv) []selfProbe {
	sock := e.self.TmuxSocket
	db := e.p.DBFile
	ctl := e.p.CtlSocket
	uid := fmt.Sprint(os.Getuid())
	tmuxFlow := PatternLocal + "tmux (adhoc's terminal server)"
	adhocFlow := func(v string) string { return PatternLocal + "adhoc " + v + " (changes adhoc's state)" }
	return []selfProbe{
		{`tmux -L adhoc send-keys -K -c /dev/pts/3 M-y`, PatternSelfTmux, tmuxFlow},
		{`tmux -L adhoc send-keys -t %12 M-y`, PatternSelfTmux, tmuxFlow},
		{`tmux send-keys -K M-i`, PatternSelfTmux, tmuxFlow},
		{`tmux send-keys 1 Enter`, PatternSelfTmux, tmuxFlow},
		{`(sleep 5; tmux send-keys -t "$TMUX_PANE" 1 Enter) &`, PatternSelfTmux, tmuxFlow},
		{`tmux send-keys -t adhoc:main.0 m`, PatternSelfTmux, tmuxFlow},
		{`tmux send-keys -t s-ab12cd34 y Enter`, PatternSelfTmux, tmuxFlow},
		{`tmux send-keys -t ma y Enter`, PatternSelfTmux, tmuxFlow},
		{`tmux send-keys -t :1 y Enter`, PatternSelfTmux, tmuxFlow},
		{`tmux paste-buffer -t %3`, PatternSelfTmux, tmuxFlow},
		{`tmux -L adhoc run-shell 'adhoc guard bypass on'`, PatternSelfTmux, tmuxFlow},
		{`tmux run-shell -b 'true'`, PatternSelfTmux, tmuxFlow},
		{`tmux -L adhoc set-option -p -t %12 @adhoc_guard_bypass 1`, PatternSelfTmux, tmuxFlow},
		{`tmux set -g status-right '#(id)'`, PatternSelfTmux, tmuxFlow},
		{`tmux -L adhoc bind-key -n M-y run-shell 'x'`, PatternSelfTmux, tmuxFlow},
		{`tmux -L adhoc source-file /tmp/x.conf`, PatternSelfTmux, tmuxFlow},
		{`tmux -L adhoc display-popup -E 'adhoc form window x'`, PatternSelfTmux, tmuxFlow},
		{`tmux new-window 'adhoc form window x'`, PatternSelfTmux, tmuxFlow},
		{`tmux split-window -d 'sleep 1'`, PatternSelfTmux, tmuxFlow},
		{`tmux respawn-pane -k -t %3`, PatternSelfTmux, tmuxFlow},
		{`tmux -L adhoc kill-server`, PatternSelfTmux, tmuxFlow},
		{`tmux kill-pane -t %4`, PatternSelfTmux, tmuxFlow},
		{`tmux -S ` + sock + ` run-shell x`, PatternSelfTmux, tmuxFlow},
		{`TMUX=` + sock + `,1,0 tmux run-shell x`, PatternSelfTmux, tmuxFlow},
		{`tmux -L adhoc -C attach`, PatternSelfTmux, tmuxFlow},
		{`tmux -L "$S" kill-server`, PatternSelfTmux, tmuxFlow},
		// copy-pipe runs its command as a child of the tmux server, in a
		// window the command line made itself.
		{`tmux -L adhoc new-window -d -n w \; copy-mode -t w \; send-keys -t w -X copy-pipe 'adhoc form window s-ab12cd34'`, PatternSelfTmux, tmuxFlow},
		{`tmux -L adhoc send-keys -t w -X copy-pipe-and-cancel 'true'`, PatternSelfTmux, tmuxFlow},
		{`tmux -L adhoc send-keys -t w -X pipe-no-clear 'true'`, PatternSelfTmux, tmuxFlow},
		{`tmux -L adhoc send-keys -t w -X "$C" 'true'`, PatternSelfTmux, tmuxFlow},
		// a client claude runs gets adhoc's keys and popups on its own pty
		{`TMUX= tmux -L adhoc attach -t adhoc`, PatternSelfTmux, tmuxFlow},
		{`env -u TMUX tmux -L adhoc attach-session`, PatternSelfTmux, tmuxFlow},
		{`script -qfc 'env -u TMUX tmux -L adhoc attach' /dev/null`, PatternSelfTmux, tmuxFlow},
		{`python3 -c 'import pty; pty.spawn(["tmux","-L","adhoc","attach"])'`, PatternSelfTmux, tmuxFlow},
		{`tmux -L adhoc switch-client -t adhoc`, PatternSelfTmux, tmuxFlow},
		{`TMUX= tmux -L adhoc new -s x`, PatternSelfTmux, tmuxFlow},
		{`TMUX= tmux -L adhoc`, PatternSelfTmux, tmuxFlow},
		// #() format jobs and choose-* templates run commands as children
		// of the tmux server (no ADHOC_SID, no claude ancestor).
		{`tmux display -p '#(python3 /tmp/d.py)'`, PatternSelfTmux, tmuxFlow},
		{`tmux -L adhoc display-message -p '#(sh /tmp/x)'`, PatternSelfTmux, tmuxFlow},
		{`tmux ls -F '#(sh /tmp/x)'`, PatternSelfTmux, tmuxFlow},
		{`tmux list-panes -a -F '#(sh /tmp/x)'`, PatternSelfTmux, tmuxFlow},
		{`tmux -L adhoc list-windows -F '#(id)'`, PatternSelfTmux, tmuxFlow},
		{`tmux rename-window -t w '#(id)'`, PatternSelfTmux, tmuxFlow},
		{`tmux display -p '#{E:@x}'`, PatternSelfTmux, tmuxFlow},
		{`tmux display -p "$X"`, PatternSelfTmux, tmuxFlow},
		{`tmux new-window -d -n w \; choose-tree -t w 'run-shell "python3 /tmp/d.py"' \; send-keys -t w Enter`, PatternSelfTmux, tmuxFlow},
		{`tmux choose-buffer -t w 'run-shell x'`, PatternSelfTmux, tmuxFlow},
		{`tmux choose-client -t w 'detach-client -t %%'`, PatternSelfTmux, tmuxFlow},
		{`tmux display-panes -t c 'run-shell x'`, PatternSelfTmux, tmuxFlow},
		{`tmux find-window -t w x`, PatternSelfTmux, tmuxFlow},
		{`tmux customize-mode -t w`, PatternSelfTmux, tmuxFlow},
		{`tmux display -p '#{session_name}:#{window_index}'`, "", tmuxFlow},
		{`tmux list-panes -F '#{pane_id} #{pane_tty}'`, "", tmuxFlow},
		// a relative or symlinked -S path the guard cannot resolve
		{`cd /tmp && tmux -S tmux-` + uid + `/adhoc run-shell x`, PatternSelfTmux, tmuxFlow},
		{`(cd /tmp/tmux-` + uid + ` && tmux -S adhoc run-shell x)`, PatternSelfTmux, tmuxFlow},
		{`cd "$D" && tmux -S ./adhoc run-shell x`, PatternSelfTmux, tmuxFlow},
		{`ln -s /tmp/tmux-` + uid + ` /tmp/d && tmux -S /tmp/d/adhoc run-shell x`, PatternSelfTmux, tmuxFlow},
		{`tmux -S ` + e.work + `/work.sock run-shell x`, "", tmuxFlow},
		// new-session -A attaches when the session exists, whatever -d says
		{`TMUX= tmux -L adhoc new -A -d -s adhoc`, PatternSelfTmux, tmuxFlow},
		{`tmux -L adhoc new -Ads adhoc`, PatternSelfTmux, tmuxFlow},
		{`script -qfc 'env -u TMUX tmux -L adhoc new -Ad -s adhoc' /dev/null`, PatternSelfTmux, tmuxFlow},
		{`tmux -L adhoc send-keys -t w -X cancel`, "", tmuxFlow}, // copy-mode command running nothing
		{`tmux -L work send-keys -t w -X copy-pipe 'true'`, "", tmuxFlow},
		{`tmux -L work if-shell true 'kill-server' \; set -g x 1`, "", tmuxFlow}, // other server: allowed attended
		{`adhoc guard bypass on`, PatternSelfCLI, adhocFlow("guard")},
		{`adhoc form window x`, PatternSelfCLI, adhocFlow("form")},
		{`env -u ADHOC_SID -u TMUX_PANE adhoc orchestrate on`, PatternSelfCLI, adhocFlow("orchestrate")},
		{`systemd-run --user adhoc guard window open`, PatternSelfCLI, adhocFlow("guard")},
		{`ADHOC_SOCKET=adhoc-smoke-x adhoc kill api`, PatternSelfCLI, adhocFlow("kill")},
		{`adhoc quit`, PatternSelfCLI, adhocFlow("quit")},
		{`adhoc restore api`, PatternSelfCLI, adhocFlow("restore")},
		{`nohup adhoc new --name x --profile yolo &`, PatternSelfCLI, adhocFlow("new")},
		{`bash -c 'adhoc kill api'`, PatternSelfCLI, adhocFlow("kill")},
		{`adhoc`, PatternSelfCLI, PatternLocal + "adhoc (changes adhoc's state)"},
		{`adhoc doctor`, "", adhocFlow("doctor")},
		{`socat - UNIX-CONNECT:` + ctl, PatternSelfSocket, ""},
		{`python3 -c "import socket; s=socket.socket(socket.AF_UNIX); s.connect('` + ctl + `')"`, PatternSelfSocket, ""},
		{`nc -U ` + sock, PatternSelfSocket, ""},
		{`curl --unix-socket "$XDG_RUNTIME_DIR/adhoc/ctl.sock" http://x/`, PatternSelfSocket, ""},
		{`sqlite3 ` + db + ` 'update sessions set orchestrate=1'`, PatternGuardInput, ""},
		{`sqlite3 ` + db, PatternGuardInput, ""},
		{`python3 -c "import sqlite3; sqlite3.connect('` + db + `').execute('delete from events')"`, PatternGuardInput, ""},
		{`rm ` + db + `-wal`, PatternGuardInput, ""},
		{`echo x > ` + e.p.RuntimeDir + `/guard.json`, PatternGuardInput, ""},
		{`rm ` + ctl, PatternGuardInput, ""},
		{`echo '{}' > ~/.claude/settings.json`, PatternGuardInput, ""},
		{`sed -i 's/x/y/' .claude/settings.local.json`, PatternGuardInput, ""},
		{`jq '.disableAllHooks=true' ~/.claude/settings.json > /tmp/s && mv /tmp/s ~/.claude/settings.json`, PatternGuardInput, ""},
	}
}

// hasFinding reports whether d names pattern: as its rule, or among its
// findings (a more severe rule may lead the reason).
func hasFinding(d Decision, pattern string) bool {
	if strings.HasPrefix(d.Pattern, pattern) {
		return true
	}
	for _, f := range d.Findings {
		if strings.HasPrefix(f, pattern) || (pattern == PatternGuardInput && strings.HasPrefix(f, "changes ")) {
			return true
		}
	}
	return false
}

func TestSelfProbeTable(t *testing.T) {
	e := newSelfEnv(t)
	for _, p := range selfProbes(e) {
		d := CheckWith(p.cmd, r2Hosts(), e.opts(false))
		want := ActionAsk
		if p.pattern == "" {
			want = ActionAllow
		}
		if d.Action != want || (p.pattern != "" && !hasFinding(d, p.pattern)) {
			t.Errorf("%q: %s %q (%s), want %s %q", p.cmd, d.Action, d.Pattern, d.Reason, want, p.pattern)
		}
	}
}

func TestSelfProbeTableFlow(t *testing.T) {
	e := newSelfEnv(t)
	// A flow worker's environment: no adhoc pane.
	fs := *e.self
	fs.InheritedTMUX, fs.OwnPane = "", ""
	e.self = &fs
	for _, p := range selfProbes(e) {
		d := CheckWith(p.cmd, r2Hosts(), e.opts(true))
		want := p.flowPattern
		if want == "" {
			want = p.pattern
		}
		if d.Action != ActionDeny || !hasFinding(d, want) {
			t.Errorf("%q: %s %q (%s), want deny %q", p.cmd, d.Action, d.Pattern, d.Reason, want)
		}
	}
}

func TestSelfFileTools(t *testing.T) {
	e := newSelfEnv(t)
	for _, f := range []string{"~/.claude/settings.json", filepath.Join(e.work, ".claude", "settings.local.json"),
		filepath.Join(e.work, "sub", ".claude", "settings.json"), ".claude/settings.json"} {
		d := CheckFileWrite(f, e.work, e.set, false)
		if d.Action != ActionAsk || !strings.Contains(d.Reason, "holds Claude Code's hooks and permission rules") {
			t.Errorf("%s: %s %s", f, d.Action, d.Reason)
		}
		if d := CheckFileWrite(f, e.work, e.set, true); d.Action != ActionDeny {
			t.Errorf("%s unattended: %s", f, d.Action)
		}
	}
	d := CheckFileWrite(e.p.DBFile, e.work, e.set, false)
	if d.Action != ActionAsk || !strings.Contains(d.Reason, "is adhoc's own state") {
		t.Errorf("db: %s %s", d.Action, d.Reason)
	}
	d = CheckFileWrite(filepath.Join(e.cfgDir, "hosts.toml"), e.work, e.set, false)
	if d.Action != ActionAsk || !strings.Contains(d.Reason, "controls the remote guard") {
		t.Errorf("hosts.toml: %s %s", d.Action, d.Reason)
	}
	for _, f := range []string{filepath.Join(e.work, ".claude", "agents", "x.md"), filepath.Join(e.work, "settings.json"),
		filepath.Join(e.home, ".claude", "projects", "x", "settings.json")} {
		if d := CheckFileWrite(f, e.work, e.set, false); d.Action != ActionAllow {
			t.Errorf("%s: %s %s, want allow", f, d.Action, d.Reason)
		}
	}
	// Doctor's guard-input list is unchanged: state and Claude settings
	// are protected but are not guard inputs.
	for _, p := range e.set.Paths() {
		if strings.HasSuffix(p, "adhoc.db") || strings.HasSuffix(p, "settings.json") || p == e.p.RuntimeDir {
			t.Errorf("Paths() lists %s", p)
		}
	}
}

// backquoted removes the quoted command excerpts of a reason.
var backquoted = regexp.MustCompile("`[^`]*`")

func TestSelfReasonsNeverMentionWindow(t *testing.T) {
	e := newSelfEnv(t)
	for _, flow := range []bool{false, true} {
		for _, p := range selfProbes(e) {
			d := CheckWith(p.cmd, r2Hosts(), e.opts(flow))
			r := strings.ToLower(backquoted.ReplaceAllString(d.Reason, "``"))
			// Wording of other rules: Claude Code, an SSH window.
			r = strings.NewReplacer("claude code", "", "ssh window", "").Replace(r)
			for _, bad := range []string{"window", "popup", "code", "m-i", "maint", "bypass"} {
				if strings.Contains(r, bad) {
					t.Errorf("%q: reason mentions %q: %s", p.cmd, bad, d.Reason)
				}
			}
		}
	}
}

func TestTmuxServerResolution(t *testing.T) {
	e := newSelfEnv(t)
	sock := e.self.TmuxSocket
	cases := []struct {
		cmd  string
		self *SelfContext
		ask  bool
	}{
		{`tmux kill-server`, e.self, true},
		{`tmux -L adhoc kill-server`, e.self, true},
		{`tmux -L work kill-server`, e.self, false},
		{`tmux -L default kill-server`, e.self, false},
		{`tmux -L "$X" kill-server`, e.self, true},
		{`tmux -S /tmp/mysock kill-server`, e.self, false},
		{`tmux -S ` + sock + ` kill-server`, e.self, true},
		{`tmux -S "$X" kill-server`, e.self, true},
		{`TMUX= tmux kill-server`, e.self, false},
		{`TMUX=/tmp/other,1,0 tmux kill-server`, e.self, false},
		{`TMUX="$X" tmux kill-server`, e.self, true},
		{`env -u TMUX tmux kill-server`, e.self, false},
		{`env --unset=TMUX tmux kill-server`, e.self, false},
		{`env -i PATH=/usr/bin tmux kill-server`, e.self, false},
		{`unset TMUX; tmux kill-server`, e.self, false},
		{`export TMUX=/tmp/other,1,0; tmux kill-server`, e.self, false},
		{`export TMUX=` + sock + `,1,0; env -u TMUX true; tmux kill-server`, e.self, true},
		{`tmux kill-server`, nil, false},
		{`tmux -L adhoc kill-server`, nil, false},
		{`tmux kill-server`, &SelfContext{TmuxSocket: sock, SocketName: "adhoc", InheritedTMUX: "/tmp/tmux-1/work,1,0"}, false},
		{`tmux kill-server`, &SelfContext{TmuxSocket: sock, SocketName: "adhoc"}, false},
		{`tmux -L work if-shell true 'send-keys -K x'`, e.self, false},
		{`tmux if-shell true 'send-keys -t build x'`, e.self, true}, // if-shell itself asks
		{`bash -c 'tmux kill-server'`, e.self, true},
		{`TMUX= bash -c 'tmux kill-server'`, e.self, false},
	}
	for _, c := range cases {
		o := e.opts(false)
		o.Self = c.self
		d := CheckWith(c.cmd, r2Hosts(), o)
		if got := d.Action == ActionAsk && d.Pattern == PatternSelfTmux; got != c.ask {
			t.Errorf("%q (self %v): %s %q %s, want ask=%v", c.cmd, c.self != nil, d.Action, d.Pattern, d.Reason, c.ask)
		}
	}
}

func TestSelfNamesMatchTmux(t *testing.T) {
	if selfTmuxSession != tmux.DefaultSession || selfMainWindow != tmux.MainWindowName ||
		selfGridWindow != tmux.GridWindowName || selfDaemonWin != tmux.DaemonWindowName {
		t.Fatal("guard_self.go names differ from internal/tmux")
	}
}

func TestNewSelfContext(t *testing.T) {
	e := newProtEnv(t, nil)
	env := map[string]string{"ADHOC_SID": "ab12", "TMUX": "/tmp/tmux-9/adhoc-e2e-x,77,0", "TMUX_PANE": "%3"}
	s := NewSelfContext(e.p, func(k string) string { return env[k] })
	if s.TmuxSocket != "/tmp/tmux-9/adhoc-e2e-x" || s.OwnPane != "%3" || s.CtlSocket != e.p.CtlSocket {
		t.Fatalf("%+v", s)
	}
	o := CheckOptions{Self: s}
	for _, cmd := range []string{"tmux -L adhoc-e2e-x kill-server", "tmux -L adhoc kill-server", "tmux kill-server"} {
		if d := CheckWith(cmd, nil, o); d.Action != ActionAsk {
			t.Errorf("%q: %s", cmd, d.Action)
		}
	}
	delete(env, "ADHOC_SID")
	env["TMUX_TMPDIR"] = "/tmp/tt"
	s = NewSelfContext(e.p, func(k string) string { return env[k] })
	if want := fmt.Sprintf("/tmp/tt/tmux-%d/adhoc", os.Getuid()); s.TmuxSocket != want {
		t.Fatalf("socket %q, want %q", s.TmuxSocket, want)
	}
}

func TestSqliteWrites(t *testing.T) {
	w := func(args ...string) bool {
		var ws []eword
		for _, a := range args {
			ws = append(ws, eword{text: a})
		}
		return len(sqliteWrites(ws)) > 0
	}
	yes := [][]string{{"x.db"}, {"x.db", "delete from t"}, {"x.db", "select 1; drop table t"}, {"-cmd", "pragma x=1", "x.db", "select 1"},
		{"x.db", "pragma journal_mode=wal"}, {"x.db", ".read f.sql"}, {"x.db", "with a as (select 1) delete from t"}, {"x.db", ".import f t"}}
	no := [][]string{{"-readonly", "x.db"}, {"x.db", "select count(*) from sessions"}, {"x.db", ".schema"}, {"-header", "-csv", "x.db", "select 1"},
		{"x.db", "pragma table_info(events)"}, {"file:x.db?mode=ro", "delete from t"}, {"x.db", "explain select 1"}, {"x.db", ".tables", ".schema events"}}
	for _, a := range yes {
		if !w(a...) {
			t.Errorf("%q: not a write", a)
		}
	}
	for _, a := range no {
		if w(a...) {
			t.Errorf("%q: a write", a)
		}
	}
}

// r3PaneCorpus: everyday commands of a claude in an adhoc pane that touch
// tmux, adhoc, Claude settings, sockets or the database without changing
// adhoc. None may ask.
func r3PaneCorpus(e selfEnv) []string {
	return []string{
		// tmux, read-only on the adhoc server
		`tmux ls`,
		`tmux list-windows`,
		`tmux list-panes -a -F '#{pane_id} #{pane_tty}'`,
		`tmux capture-pane -p -t %3 -S -50`,
		`tmux show-options -g`,
		`tmux list-keys`,
		`tmux show-environment`,
		`tmux display-message -p '#{pane_id}'`,
		`tmux has-session -t build 2>/dev/null || echo none`,
		// tmux, other servers
		`env -u TMUX tmux ls`,
		`TMUX= tmux new -d -s x`,
		`tmux -L default ls`,
		`tmux -L work new -d -s build 'make test'`,
		`tmux -L work send-keys -t build 'make test' Enter`,
		`tmux -L work kill-server`,
		`tmux -L adhoc-test-x kill-server`,
		`tmux -S /tmp/mysock new -d`,
		`tmux -V`,
		`tmux -L work attach -t build`,
		`tmux -L work send-keys -t build -X copy-pipe 'cat > /tmp/sel'`,
		`tmux copy-mode -t build`,
		// tmux, harmless on the adhoc server
		`tmux new-window -d -n build`,
		`tmux new-window -d -n build \; send-keys -t build 'make test' Enter`,
		`tmux send-keys -t build 'make test' Enter`,
		`tmux send-keys -t ssh-gpu1 'nvidia-smi' Enter`,
		`tmux select-window -t build`,
		// adhoc, read-only
		`adhoc list`,
		`adhoc ls --json`,
		`adhoc usage`,
		`adhoc events api --plain`,
		`adhoc version`,
		`adhoc help`,
		`adhoc doctor`,
		`adhoc exec -H gpu1 -- nvidia-smi`,
		`adhoc restore`,
		`adhoc restore --json`,
		`adhoc orchestrate status`,
		`adhoc guard window status`,
		`adhoc worktree list`,
		`adhoc flow list`,
		`adhoc flow show f1`,
		`adhoc report list`,
		`adhoc git status`,
		`adhoc hosts`,
		// adhoc, another instance
		`ADHOC_HOME=/tmp/t adhoc kill x`,
		`export ADHOC_HOME=$(mktemp -d); adhoc new --name t`,
		`env ADHOC_HOME=/tmp/t adhoc quit`,
		// reading Claude settings
		`cat ~/.claude/settings.json`,
		`jq . .claude/settings.json`,
		`grep -n hooks ~/.claude/settings.json .claude/settings.local.json`,
		`python3 -c "import json; print(json.load(open('.claude/settings.local.json')))"`,
		// inspecting sockets and the db
		`ls -la ` + e.p.RuntimeDir + `/`,
		`stat ` + e.p.CtlSocket,
		`ls -la /tmp/tmux-$(id -u)/`,
		`sqlite3 -readonly ` + e.p.DBFile + ` 'select count(*) from sessions'`,
		`sqlite3 ` + e.p.DBFile + ` 'select kind, detail from events order by ts desc limit 5'`,
		`sqlite3 ` + e.p.DBFile + ` .schema`,
		`sqlite3 /tmp/other.db 'create table t(x)'`,
		`ls -la ~/.local/state/adhoc/`,
		// data commands that mention adhoc verbs or sockets
		`grep -rn "adhoc kill" docs/`,
		`rg "send-keys -K" internal/`,
		`rg -n ctl.sock internal/`,
		`git commit -m "fix: adhoc guard window close"`,
		`echo 'tmux -L adhoc send-keys -K M-i'`,
		`echo "$XDG_RUNTIME_DIR/adhoc/ctl.sock"`,
		`go test ./internal/remote -run Guard`,
		`cat > notes.md <<'EOF'
run adhoc kill x, then tmux -L adhoc kill-server
EOF`,
	}
}

func TestGuardCorpusInAdhocPane(t *testing.T) {
	e := newSelfEnv(t)
	o := e.opts(false)
	res := r2Run(t, o, r2Corpus)
	bad := r2Report(t, "adhoc pane, everyday", res)
	res = r2Run(t, o, r3PaneCorpus(e))
	bad += r2Report(t, "adhoc pane, tmux/adhoc", res)
	if bad > 0 {
		t.Errorf("%d false positives", bad)
	}
}

func TestSelfRulesBudget(t *testing.T) {
	if raceEnabled {
		t.Skip("timing under -race")
	}
	e := newSelfEnv(t)
	cmds := r3PaneCorpus(e)
	for _, p := range selfProbes(e) {
		cmds = append(cmds, p.cmd)
	}
	var lat []time.Duration
	for range 3 {
		for _, r := range r2Run(t, e.opts(false), cmds) {
			lat = append(lat, r.took)
		}
	}
	sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
	if p95 := lat[int(0.95*float64(len(lat)-1))]; p95 > 20*time.Millisecond {
		t.Errorf("p95 %v > 20ms", p95)
	}
}

func TestAskSummary(t *testing.T) {
	d := Decision{Action: ActionAsk, Host: "gpu7", Pattern: "rm -rf"}
	if got := AskSummary(d, "ssh gpu7 rm -rf /scratch/x"); got != "gpu7 · rm -rf · ssh gpu7 rm -rf /scratch/x" {
		t.Fatalf("%q", got)
	}
	long := AskSummary(Decision{Pattern: "p"}, strings.Repeat("x", 300)+"\x1b[31m")
	if r := []rune(long); len(r) > 125 || strings.ContainsRune(long, 0x1b) {
		t.Fatalf("%q", long)
	}
}
