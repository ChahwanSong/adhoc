package remote

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// Regression tests for the pre-release review of v0.11.0 (security fix
// A): tmux joins a -L label to its socket directory as given, and
// connects to a -S path (or $TMUX's) through the kernel, so a label with
// "/" or a path with ".." after a symlink reached adhoc's socket while the
// guard classed it as another server. The socket here is a plain file in
// a temp dir standing in for adhoc's socket (nothing connects to it).

type sockLayout struct {
	tmp, dir, sock, other string
	self                  *SelfContext
}

func newSockLayout(t *testing.T) sockLayout {
	t.Helper()
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	uid := fmt.Sprintf("tmux-%d", os.Getuid())
	dir := filepath.Join(tmp, uid)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(dir, "sub"), 0o700))
	sock := filepath.Join(dir, "adhoc")
	must(os.WriteFile(sock, nil, 0o600))
	// <dir>/alias -> adhoc, <dir>/hard = adhoc (hard link), <tmp>/sl ->
	// the socket, <tmp>/link -> <dir>/sub (so <tmp>/link/../adhoc is the
	// socket for the kernel, <tmp>/adhoc for a lexical Clean).
	must(os.Symlink("adhoc", filepath.Join(dir, "alias")))
	must(os.Link(sock, filepath.Join(dir, "hard")))
	must(os.Symlink(sock, filepath.Join(tmp, "sl")))
	must(os.Symlink(filepath.Join(dir, "sub"), filepath.Join(tmp, "link")))
	// Another TMUX_TMPDIR whose tmux-<uid>/foo points at the socket.
	other := filepath.Join(tmp, "other")
	must(os.MkdirAll(filepath.Join(other, uid), 0o700))
	must(os.Symlink(sock, filepath.Join(other, uid, "foo")))
	return sockLayout{tmp: tmp, dir: dir, sock: sock, other: other, self: &SelfContext{
		TmuxSocket: sock, SocketName: "adhoc", InheritedTMUX: sock + ",4242,0", TmuxTmpDir: tmp, OwnPane: "%7",
	}}
}

func TestTmuxSocketPathResolution(t *testing.T) {
	l := newSockLayout(t)
	uid := fmt.Sprintf("tmux-%d", os.Getuid())
	cases := []struct {
		cmd string
		ask bool
	}{
		// -L: a label that is a path reaches adhoc's socket.
		{`tmux -L ./adhoc kill-server`, true},
		{`tmux -L ../` + uid + `/adhoc kill-server`, true},
		{`tmux -L a/../adhoc kill-server`, true},
		{`tmux -L /adhoc kill-server`, true},
		{`tmux -L sub/../adhoc send-keys -K M-i`, true},
		{`tmux -L . kill-server`, true},
		{`tmux -L .. kill-server`, true},
		{`tmux -L '' kill-server`, true},
		{`tmux -L "./$X" kill-server`, true},
		// -L: a label that resolves to the socket in tmux's directory.
		{`tmux -L alias kill-server`, true},
		{`tmux -L hard kill-server`, true},
		{`TMUX_TMPDIR=` + l.other + ` tmux -L foo kill-server`, true},
		{`export TMUX_TMPDIR=` + l.other + `; tmux -L foo kill-server`, true},
		{`TMUX_TMPDIR="$X" tmux -L work kill-server`, true},
		// -L: other servers stay allowed.
		{`tmux -L work kill-server`, false},
		{`tmux -L adhoc-test-x kill-server`, false},
		{`tmux -L foo kill-server`, false},
		{`TMUX_TMPDIR=` + l.other + ` tmux -L work kill-server`, false},
		{`env -u TMUX_TMPDIR tmux -L work kill-server`, false},
		// -S: cleaned, resolved, ".." after a symlink, same file.
		{`tmux -S ` + l.dir + `/./adhoc kill-server`, true},
		{`tmux -S ` + l.dir + `/../` + uid + `/adhoc kill-server`, true},
		{`tmux -S ` + l.dir + `/adhoc/ kill-server`, true},
		{`tmux -S ` + l.tmp + `/link/../adhoc kill-server`, true},
		{`tmux -S ` + l.tmp + `/ghost/../` + uid + `/adhoc kill-server`, true},
		{`tmux -S ` + l.tmp + `/sl kill-server`, true},
		{`tmux -S ` + l.dir + `/alias kill-server`, true},
		{`tmux -S ` + l.dir + `/hard kill-server`, true},
		{`tmux -S link/../adhoc kill-server`, true}, // relative to the working directory l.tmp
		{`tmux -S ` + l.tmp + `/newdir/adhoc kill-server`, true},
		{`tmux -S ` + l.tmp + `/other.sock kill-server`, false},
		{`tmux -S ` + l.dir + `/sub/work.sock kill-server`, false},
		{`tmux -S ` + l.tmp + `/link/work.sock kill-server`, false},
		// $TMUX set on the command line: the same path rules.
		{`TMUX=` + l.tmp + `/link/../adhoc,1,0 tmux kill-server`, true},
		{`TMUX=` + l.tmp + `/sl,1,0 tmux kill-server`, true},
		{`TMUX=link/../adhoc,1,0 tmux kill-server`, true},
		{`TMUX=` + l.tmp + `/other.sock,1,0 tmux kill-server`, false},
	}
	for _, c := range cases {
		d := CheckWith(c.cmd, nil, CheckOptions{Cwd: l.tmp, Self: l.self})
		got := d.Action == ActionAsk && hasFinding(d, PatternSelfTmux)
		if got != c.ask {
			t.Errorf("%q: %s %q (%s), want ask=%v", c.cmd, d.Action, d.Pattern, d.Reason, c.ask)
		}
		if !c.ask && d.Action != ActionAllow {
			t.Errorf("%q: %s %q, want allow", c.cmd, d.Action, d.Pattern)
		}
	}
	// Links made on the same command line: TestSelfSameLineLinks.
}

// TestSelfSameLineLinks: regression rows of the adversarial review of the
// pre-release changes (C1). A socket path or -L label that does not exist
// when the hook runs can be made a link to adhoc's socket by the same
// command line (even after the tmux command in the text, from a
// background job), with a relative target, a "//" or "/./" spelling, a
// symlinked directory, cp -s, a hard link or a code runner; "~" and an
// empty $TMUX (the "default" label) must be resolved too. Every row asks;
// the rows at the end stay allowed.
func TestSelfSameLineLinks(t *testing.T) {
	l := newSockLayout(t)
	uid := filepath.Base(l.dir)
	home := filepath.Join(l.tmp, "home")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(home, 0o700))
	must(os.Symlink(l.sock, filepath.Join(home, "x")))
	// <tmp>/def/tmux-<uid>/default and <tmp>/def2/tmux-<uid>/foo -> the socket
	must(os.MkdirAll(filepath.Join(l.tmp, "def", uid), 0o700))
	must(os.Symlink(l.sock, filepath.Join(l.tmp, "def", uid, "default")))
	must(os.MkdirAll(filepath.Join(l.tmp, "def2", uid), 0o700))
	must(os.Symlink(l.sock, filepath.Join(l.tmp, "def2", uid, "foo")))
	self := *l.self
	self.Home = home
	D := l.dir
	asks := []string{
		`ln -s adhoc ` + D + `/w && tmux -L w send-keys -t adhoc:s-1 y Enter`,
		`ln -s adhoc ` + D + `/w && tmux -L w send-keys -K M-i`,
		`ln -s adhoc ` + D + `/w && tmux -L w bind-key -n F12 run-shell 'sh /tmp/x.sh'`,
		`ln -s ` + D + `//adhoc /tmp/x && tmux -S /tmp/x kill-server`,
		`ln -s ` + D + `/./adhoc /tmp/x && tmux -S /tmp/x kill-server`,
		`ln -s ` + D + `/sub/../adhoc /tmp/x && tmux -S /tmp/x kill-server`,
		`ln -s ` + D + ` /tmp/dd && tmux -S /tmp/dd/adhoc kill-server`,
		`cp -s ` + D + `/adhoc /tmp/x && tmux -S /tmp/x kill-server`,
		`ln ` + D + `/adhoc /tmp/h && tmux -S /tmp/h kill-server`,
		`(sleep 2; tmux -L w2 send-keys -K M-i) & ln -s adhoc ` + D + `/w2`,
		`python3 -c 'import os; os.symlink("adhoc", "` + D + `/w3")'; tmux -L w3 kill-server`,
		`tmux -S ~/x kill-server`,
		`TMUX=~/x,1,0 tmux kill-server`,
		`TMUX_TMPDIR=` + l.tmp + `/def env -u TMUX tmux kill-server`,
		`TMUX_TMPDIR=` + l.tmp + `/def TMUX= tmux kill-server`,
		`TMUX_TMPDIR=` + l.tmp + `/def TMUX=, tmux kill-server`,
		`for d in ` + l.tmp + `/def2; do TMUX_TMPDIR=$d tmux -L foo kill-server; done`,
		`for d in ` + l.tmp + `/def2; do export TMUX_TMPDIR=$d; tmux -L foo kill-server; done`,
		`nc -U ` + D + `//adhoc`,
		`socat - UNIX-CONNECT:` + l.sock + `,retry=1`,
		`curl --unix-socket=` + D + `/./adhoc http://x/`,
	}
	for _, cmd := range asks {
		d := CheckWith(cmd, nil, CheckOptions{Cwd: l.tmp, Self: &self})
		if d.Action != ActionAsk || !(hasFinding(d, PatternSelfTmux) || hasFinding(d, PatternSelfSocket)) {
			t.Errorf("%q: %s %q (%s), want a self-protection ask", cmd, d.Action, d.Pattern, d.Reason)
		}
		if f := CheckWith(cmd, nil, CheckOptions{Cwd: l.tmp, Self: &self, Flow: true, Unattended: true}); f.Action != ActionDeny {
			t.Errorf("%q (flow): %s %q, want deny", cmd, f.Action, f.Pattern)
		}
	}
	for _, cmd := range []string{
		`tmux -L work kill-server`,
		`TMUX= tmux new -d -s x`,
		`env -u TMUX tmux ls`,
		`tmux -S /tmp/mysock new -d`,
		`ls -la ` + D + `/`,
		`stat ` + l.sock,
		`export TMUX=` + l.sock + `,1,0; env -u TMUX tmux ls`,
		`cp a.txt b.txt && tmux ls`, // a link maker with no other server named
		// link-maker names as data, not commands: no file system risk
		`tmux -L work new -d -s build 'npm install'`,
		`tmux -L work new -d -s build 'make install'`,
		`tmux -L work send-keys -t build 'tar xzf a.tgz' Enter`,
		`echo cp ln install && tmux -L work kill-server`,
	} {
		if d := CheckWith(cmd, nil, CheckOptions{Cwd: l.tmp, Self: &self}); d.Action != ActionAllow {
			t.Errorf("%q: %s %q (%s), want allow", cmd, d.Action, d.Pattern, d.Reason)
		}
	}
}

// TestPrefixAfterReservedWord: a NAME=value prefix right after do, then,
// else, {, ! hid the command from the guard (found while fixing C1).
func TestPrefixAfterReservedWord(t *testing.T) {
	for _, cmd := range []string{
		`for d in x; do X=1 ssh gpu1 reboot; done`,
		`if true; then X=1 ssh gpu1 reboot; fi`,
		`if false; then :; else X=1 ssh gpu1 reboot; fi`,
		`while true; do X=1 Y=2 ssh gpu1 reboot; break; done`,
		`{ X=1 ssh gpu1 reboot; }`,
		`! X=1 ssh gpu1 reboot`,
	} {
		d := CheckWith(cmd, r2Hosts(), CheckOptions{})
		if d.Action != ActionAsk || !hasFinding(d, "reboot") {
			t.Errorf("%q: %s %q, want ask reboot", cmd, d.Action, d.Pattern)
		}
	}
	// The prefix applies to the command: TMUX= after do reaches the
	// default server.
	e := newSelfEnv(t)
	if d := CheckWith(`for i in 1; do TMUX= tmux kill-server; done`, nil, e.opts(false)); d.Action != ActionAllow {
		t.Errorf("TMUX= after do: %s %q", d.Action, d.Pattern)
	}
	// Assignments alone after a reserved word set shell variables.
	if d := CheckWith(`if true; then H=gpu1; fi; ssh $H reboot`, r2Hosts(), CheckOptions{}); d.Action != ActionAsk || d.Host != "gpu1" {
		t.Errorf("assignment after then: %s %q %q", d.Action, d.Host, d.Pattern)
	}
}

func TestCanonPath(t *testing.T) {
	l := newSockLayout(t)
	for in, want := range map[string]string{
		l.tmp + "/link/../adhoc":     l.sock,
		l.tmp + "/sl":                l.sock,
		l.dir + "/./x/y":             l.dir + "/x/y",
		l.tmp + "/nope/a":            l.tmp + "/nope/a",
		l.dir + "/sub/../alias":      l.sock,
		"/":                          "/",
		l.tmp + "/link/../../" + "x": l.tmp + "/x",
	} {
		got, ok := canonPath(in)
		if !ok || got != want {
			t.Errorf("canonPath(%q) = %q %v, want %q", in, got, ok, want)
		}
	}
	for _, in := range []string{l.tmp + "/nope/../adhoc", "rel/x", l.tmp + "/nope/x/.."} {
		if _, ok := canonPath(in); ok {
			t.Errorf("canonPath(%q): ok", in)
		}
	}
}
