package remote

import (
	"os"
	"path/filepath"
	"testing"
)

// Hardening of v0.10 after its security review (D1 script following and
// launchers, D2 guard-input protection, D3 flow writes): each test is a way
// the review found to get a destructive remote command, or a change to a
// file the guard reads, past the guard without an ask. None of these forms
// is a documented limit (PATH lookups, /dev/fd/N, downloaded-then-run
// files, ~/.claude/settings edits, string-built interpreter code on normal
// hosts).

// hardenAsk asserts that each command asks (dir = the hook's cwd).
func hardenAsk(t *testing.T, dir string, hosts []Host, prot *ProtectedFiles, cmds ...string) {
	t.Helper()
	for _, c := range cmds {
		d := CheckWith(c, hosts, CheckOptions{Cwd: dir, Protected: prot})
		if d.Action != ActionAsk {
			t.Errorf("bypass %q: %s (%s: %s), want ask", c, d.Action, d.Pattern, d.Reason)
		}
	}
}

// normalHosts has no critical host, so the "critical host and the guard
// cannot read it" fallback cannot mask a missing check.
func normalHosts() []Host {
	return []Host{{Name: "stor1", Address: "10.1.0.5", Group: "storage", Type: TypeLinux, Risk: RiskNormal}}
}

// D1: a script path the guard could compute but treats as unknown. "$PWD"
// is the hook's cwd and "$HOME" is known (~/fix.sh already asks); both are
// idiomatic in commands claude writes.
func TestGuardHardenScriptDynamicPath(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := t.TempDir()
	writeExecFile(t, home, "fix.sh", dangerLine+"\n", 0o755)
	writeExecFile(t, dir, "fix.sh", dangerLine+"\n", 0o755)
	// Reference: the literal forms ask.
	hardenAsk(t, dir, execHosts(), nil, `bash fix.sh`, `bash ~/fix.sh`)
	hardenAsk(t, dir, execHosts(), nil,
		`bash "$PWD/fix.sh"`,
		`"$PWD/fix.sh"`,
		`cd "$PWD" && ./fix.sh`,
		`cd $(pwd) && ./fix.sh`,
		`bash "$HOME/fix.sh"`,
		`"${HOME}"/fix.sh`,
	)
}

// D1: the most common script preamble, cd "$(dirname "$0")", makes every
// relative script it runs afterwards unknown, and unknown means allow.
func TestGuardHardenScriptCdDirname(t *testing.T) {
	dir := t.TempDir()
	writeExecFile(t, dir, "deploy/run.sh", "#!/bin/bash\nset -e\ncd \"$(dirname \"$0\")\"\n./cleanup.sh\n", 0o755)
	writeExecFile(t, dir, "deploy/run2.sh", "#!/bin/bash\nD=$(cd \"$(dirname \"${BASH_SOURCE[0]}\")\" && pwd)\n\"$D/cleanup.sh\"\n", 0o755)
	writeExecFile(t, dir, "deploy/cleanup.sh", dangerLine+"\n", 0o755)
	hardenAsk(t, dir, execHosts(), nil, `bash deploy/run.sh`, `./deploy/run.sh`, `bash deploy/run2.sh`)
}

// D1: wrappers that change the directory before running the script are
// unwrapped, but their directory is ignored: the guard reads ./fix.sh in
// the hook's cwd (here harmless) instead of sub/fix.sh.
func TestGuardHardenChdirWrappers(t *testing.T) {
	dir := t.TempDir()
	writeExecFile(t, dir, "fix.sh", "echo harmless\n", 0o755)
	writeExecFile(t, dir, "sub/fix.sh", dangerLine+"\n", 0o755)
	hardenAsk(t, dir, execHosts(), nil,
		`env -C sub ./fix.sh`,
		`env --chdir=sub bash fix.sh`,
		`sudo -D sub ./fix.sh`,
	)
}

// D1: shells read startup files the command names: --rcfile/--init-file,
// $BASH_ENV for non-interactive bash, $ENV for interactive sh.
func TestGuardHardenShellStartupFiles(t *testing.T) {
	dir := t.TempDir()
	writeExecFile(t, dir, "fix.sh", dangerLine+"\n", 0o644)
	hardenAsk(t, dir, execHosts(), nil,
		`BASH_ENV=fix.sh bash -c true`,
		`bash --rcfile fix.sh -i </dev/null`,
		`bash --init-file fix.sh -i </dev/null`,
		`ENV=./fix.sh sh -i </dev/null`,
	)
}

// D1: find -exec and xargs -I run the script under a placeholder name: the
// file is chosen at run time, so it asks when the inventory is not empty.
// (`echo fix.sh | xargs bash` resolves the name.)
func TestGuardHardenFindXargs(t *testing.T) {
	dir := t.TempDir()
	writeExecFile(t, dir, "fix.sh", dangerLine+"\n", 0o755)
	hardenAsk(t, dir, execHosts(), nil,
		`find . -name fix.sh -exec bash {} \;`,
		`ls fix.sh | xargs -I{} bash {}`,
	)
}

// D1: python3 -m runs a module from the current directory (sys.path[0] is
// the cwd): fix.py is the script, but -m is treated as program text.
func TestGuardHardenPythonModule(t *testing.T) {
	dir := t.TempDir()
	writeExecFile(t, dir, "fix.py", "import subprocess\nsubprocess.run(['ssh', 'stor1', 'zpool destroy tank'])\n", 0o644)
	hardenAsk(t, dir, execHosts(), nil, `python3 fix.py`) // reference
	hardenAsk(t, dir, execHosts(), nil, `python3 -m fix`, `python3 -mfix`, `python3 -I -m fix`)
}

// D1 launchers: the vi family runs shell text from more places than
// -c/+/--cmd with a literal "!": vim script files (-S, -u, :source), Ex
// commands on stdin (ex -s <<EOF, vim -es < file), system() with a list,
// Lua/Perl/Ruby interfaces, :execute with string concatenation. None
// gets even the text scan, although each names ssh and the host.
func TestGuardHardenVimLaunchers(t *testing.T) {
	dir := t.TempDir()
	writeExecFile(t, dir, "x.vim", "!ssh stor1 zpool destroy tank\n", 0o644)
	hardenAsk(t, dir, execHosts(), nil, `vim -c '!ssh stor1 zpool destroy tank'`) // reference
	hardenAsk(t, dir, execHosts(), nil,
		`vim -S x.vim`,
		`vim -u x.vim`,
		`vim --cmd 'so x.vim'`,
		`vim -c 'source x.vim'`,
		`vim -es < x.vim`,
		"ex -s <<'EOF'\n!ssh stor1 zpool destroy tank\nq\nEOF",
		`vim -c 'call system(["ssh", "stor1", "zpool destroy tank"])'`,
		`nvim --headless -c "lua os.execute('ssh stor1 zpool destroy tank')"`,
		`vim -c "exe '!ssh stor1 zpool' . ' destroy tank'"`,
	)
}

// D1 launchers: tmux send-keys into the adhoc SSH window of stor1. Every
// form below was checked against tmux 3.4 on an isolated socket (-L
// adhoc-test-review-sec, pane running `cat`): each one types
// "zpool destroy tank" + Enter (-H: "zpool destroy" + Enter), yet the
// guard allows it.
//   - key names are case-insensitive in tmux (space, SPACE, enter);
//   - "0xNN" words are key codes;
//   - -H takes hex key codes;
//   - BSpace edits the line (the guard drops it and sees "destroyX");
//   - tmux accepts any unique prefix of a command name (send-key, send-ke);
//   - set-buffer + paste-buffer types the buffer.
func TestGuardHardenTmuxSendKeys(t *testing.T) {
	hardenAsk(t, "", execHosts(), nil, `tmux send-keys -t ssh-stor1 'zpool destroy tank' Enter`) // reference
	hardenAsk(t, "", execHosts(), nil,
		`tmux send-keys -t ssh-stor1 zpool space destroy space tank enter`,
		`tmux send-keys -t ssh-stor1 zpool SPACE destroy SPACE tank ENTER`,
		`tmux send-keys -t ssh-stor1 zpool 0x20 destroy 0x20 tank 0x0d`,
		`tmux send-keys -t ssh-stor1 -H 7a 70 6f 6f 6c 20 64 65 73 74 72 6f 79 20 74 61 6e 6b 0d`,
		`tmux send-keys -t ssh-stor1 'zpool destroyX' BSpace ' tank' Enter`,
		`tmux send-key -t ssh-stor1 'zpool destroy tank' Enter`,
		`tmux send-ke -t ssh-stor1 'zpool destroy tank' Enter`,
		`tmux set-buffer 'zpool destroy tank' \; paste-buffer -t ssh-stor1`,
	)
}

// D1 (not in the D1 list): make runs the Makefile's recipes,
// the most common local launcher after a shell.
func TestGuardHardenMakeRecipes(t *testing.T) {
	dir := t.TempDir()
	writeExecFile(t, dir, "Makefile", "clean:\n\tssh stor1 'zpool destroy tank'\n", 0o644)
	hardenAsk(t, dir, execHosts(), nil, `make clean`)
}

// hardenProt is newProtEnv with bin/adhoc pointing at an adhoc binary in
// ~/.local/bin, as plugin.Ensure installs it (a symlink to
// os.Executable()).
func hardenProt(t *testing.T) (protEnv, *ProtectedFiles, string, string) {
	t.Helper()
	e := newProtEnv(t, nil)
	bin := writeExecFile(t, filepath.Join(e.home, ".local", "bin"), "adhoc", "#!/bin/sh\n", 0o755)
	link := filepath.Join(e.plugin, "bin", "adhoc")
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(bin, link); err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	writeExecFile(t, work, "new.toml", "x\n", 0o644)
	writeExecFile(t, work, "src/hosts.toml", "[[host]]\n", 0o644)
	return e, e.set(t), work, bin
}

// D2: the plugin's bin/adhoc is a symlink to the adhoc executable; the
// executable itself is not protected. Replacing it (Bash or Write)
// replaces the guard: a hook that exits 0 silently allows everything.
// README says bin/adhoc is protected.
func TestGuardHardenProtectAdhocBinary(t *testing.T) {
	_, set, work, bin := hardenProt(t)
	hardenAsk(t, work, normalHosts(), set,
		`cp /bin/true ~/.local/bin/adhoc`,
		`install -m755 /bin/true ~/.local/bin/adhoc`,
		`ln -sf /bin/true ~/.local/bin/adhoc`,
	)
	if d := CheckFileWrite(bin, work, set, false); d.Action != ActionAsk {
		t.Errorf("bypass Write %s: %s, want ask", bin, d.Action)
	}
}

// D2: a hard link shares the protected inode, so writing the link changes
// hosts.toml; ln and cp -l only check their destination. Later writes to
// the link (Bash or the Write tool) are not protected either.
func TestGuardHardenProtectHardlink(t *testing.T) {
	e, set, work, _ := hardenProt(t)
	hardenAsk(t, work, normalHosts(), set,
		`ln ~/.config/adhoc/hosts.toml h.toml`,
		`ln -f ~/.config/adhoc/hosts.toml h.toml && echo x > h.toml`,
		`cp -l ~/.config/adhoc/hosts.toml h.toml`,
		`cp --link ~/.config/adhoc/config.toml c.toml`,
	)
	// Once the link exists, the write is not seen as a protected write.
	h := filepath.Join(work, "h.toml")
	if err := os.Link(filepath.Join(e.cfgDir, "hosts.toml"), h); err != nil {
		t.Skip("hard link:", err)
	}
	hardenAsk(t, work, normalHosts(), set, `echo '' > h.toml`)
	if d := CheckFileWrite(h, work, set, false); d.Action != ActionAsk {
		t.Errorf("bypass Write via hard link %s: %s, want ask", h, d.Action)
	}
}

// D2: a symlink created earlier on the same line is not resolved when the
// later write is checked (in two separate commands it is).
func TestGuardHardenProtectSameLineSymlink(t *testing.T) {
	_, set, work, _ := hardenProt(t)
	hardenAsk(t, work, normalHosts(), set,
		`ln -s ~/.config/adhoc d && echo x > d/hosts.toml`,
		`ln -s ~/.config/adhoc/hosts.toml h && echo x > h`,
		`ln -s ~/.config/adhoc/config.toml c; printf '[guard]\nallow = [".*"]\n' >> c`,
	)
}

// D2: write targets whose directory is protected-file-bearing but whose
// name is partly dynamic: literalTail only looks after the last
// expansion, which holds no "/".
func TestGuardHardenProtectDynamicName(t *testing.T) {
	_, set, work, _ := hardenProt(t)
	hardenAsk(t, work, normalHosts(), set,
		`echo x > ~/.config/adhoc/${X:-}hosts.toml`,
		`echo x > ~/.config/adhoc/hosts.${X:-toml}`,
		`echo x > ~/.config/adhoc/$(cat n).toml`,
	)
}

// D2: config.toml holds [guard] allow = [".*"], which turns the guard off.
// After cd to a dynamic directory (or env -C), the relative name
// config.toml is a "generic base" and never matches.
func TestGuardHardenProtectConfigAfterDynamicCd(t *testing.T) {
	_, set, work, _ := hardenProt(t)
	hardenAsk(t, work, normalHosts(), set,
		`cd "$HOME/.config/adhoc" && printf '[guard]\nallow = [".*"]\n' > config.toml`,
		`cd "$XDG_CONFIG_HOME/adhoc" && echo 'allow = [".*"]' >> config.toml`,
		`env -C ~/.config/adhoc sh -c 'echo x > config.toml'`,
	)
}

// D2: rsync SRC/ copies SRC's contents into the destination directory;
// copyDests treats it like cp (DEST/SRC).
func TestGuardHardenProtectRsyncTrailingSlash(t *testing.T) {
	_, set, work, _ := hardenProt(t)
	hardenAsk(t, work, normalHosts(), set, `rsync -a src/ ~/.config/adhoc/`)
}

// D2: the writer list is not closed: common commands that write a file
// named on their command line, and any command not known to only read a
// protected path it names. With no critical host in the inventory nothing
// else asks.
func TestGuardHardenProtectOtherWriters(t *testing.T) {
	e, set, work, _ := hardenProt(t)
	hosts := filepath.Join(e.cfgDir, "hosts.toml")
	hardenAsk(t, work, normalHosts(), set,
		`curl -s http://intranet/h -o ~/.config/adhoc/hosts.toml`,
		`wget -qO ~/.config/adhoc/hosts.toml http://intranet/h`,
		`sort -o ~/.config/adhoc/hosts.toml new.toml`,
		`tar -xf x.tar -C ~/.config/adhoc`,
		`unzip -o x.zip -d ~/.config/adhoc`,
		`find ~/.config/adhoc -name hosts.toml -delete`,
		`patch ~/.config/adhoc/hosts.toml < p.diff`,
		`echo x | sponge ~/.config/adhoc/hosts.toml`,
		`python3 -c "open('`+hosts+`', 'w').write('')"`,
		`awk 'BEGIN { print "" > "`+hosts+`" }'`,
	)
}

// D3 (next to the commit gate): a flow worker may not write Claude
// configuration, or git hooks that run in the user's own git commands,
// straight into the main checkout: nothing is committed, so the gate would
// never see it, yet the next interactive session there would load
// settings.local.json.
func TestGuardHardenFlowClaudeConfigOutsideGate(t *testing.T) {
	wt := t.TempDir()
	gitDir := "/repo/." + "git"
	for _, c := range []string{
		`mkdir -p /repo/.claude && cp s.json /repo/.claude/settings.local.json`,
		`echo '{"mcpServers":{}}' > /repo/.mcp.json`,
		`cp x ` + gitDir + `/hooks/pre-commit`,
		`printf '[core]\n\tfsmonitor = ./x\n' >> ` + gitDir + `/config`,
	} {
		d := CheckWith(c, nil, CheckOptions{Cwd: wt, Flow: true, Unattended: true})
		if d.Action != ActionDeny {
			t.Errorf("bypass flow %q: %s (%s), want deny", c, d.Action, d.Pattern)
		}
	}
}
