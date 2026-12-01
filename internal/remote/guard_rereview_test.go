package remote

import (
	"path/filepath"
	"strings"
	"testing"
)

// Regression tests for the v0.10 re-review findings on the guard.

// tmux send-keys text split across commands (one tmux sequence, separate
// tmux invocations, -l) still adds up to the line typed into the pane.
func TestTmuxSplitSendKeys(t *testing.T) {
	dir := t.TempDir()
	checkExec(t, dir, false, []execCase{
		{cmd: `tmux send-keys -t ssh-stor1 'zpool dest' \; send-keys -t ssh-stor1 'roy tank' Enter`, pattern: "zpool destroy"},
		{cmd: `tmux send-keys -t ssh-stor1 'zpool dest'; tmux send-keys -t ssh-stor1 'roy tank' Enter`, pattern: "zpool destroy"},
		{cmd: `tmux send-keys -t ssh-stor1 -l 'zpool dest'; tmux send-keys -t ssh-stor1 -l 'roy tank'; tmux send-keys -t ssh-stor1 Enter`, pattern: "zpool destroy"},
		{cmd: `tmux send-keys -t ssh-stor1 'zpool dest' && tmux send-keys -t adhoc:ssh-stor1.0 'roy tank' Enter`, pattern: "zpool destroy"},
		{cmd: `tmux set-buffer 'zpool dest'; tmux send-keys -t ssh-stor1 'zpool dest'; tmux send-keys -t ssh-stor1 'roy tank' Enter`, pattern: "zpool destroy"},
		// Text typed into another pane does not join the SSH window's line.
		{cmd: `tmux send-keys -t ssh-stor1 'zpool status'; tmux send-keys -t work ' tank' Enter`, action: ActionAllow},
		{cmd: `tmux send-keys -t ssh-stor1 'zpool status' Enter; tmux send-keys -t ssh-stor1 'df -h' Enter`, action: ActionAllow},
	})
}

// tmux target forms: =name, a unique prefix, pane ids and indexes.
func TestTmuxTargetForms(t *testing.T) {
	dir := t.TempDir()
	checkExec(t, dir, false, []execCase{
		{cmd: `tmux send-keys -t ssh-gpu1 'systemctl restart foo' Enter`, pattern: PatternCriticalWrite},
		{cmd: `tmux send-keys -t =ssh-gpu1 'systemctl restart foo' Enter`, pattern: PatternCriticalWrite},
		{cmd: `tmux send-keys -t adhoc:=ssh-gpu1.1 'systemctl restart foo' Enter`, pattern: PatternCriticalWrite},
		{cmd: `tmux send-keys -t ssh-gp 'systemctl restart foo' Enter`, pattern: PatternCriticalWrite},
		{cmd: `tmux send-keys -t %3 'systemctl restart foo' Enter`, pattern: PatternCriticalWrite},
		{cmd: `tmux send-keys -t adhoc:2 'systemctl restart foo' Enter`, pattern: PatternCriticalWrite},
		{cmd: `tmux send-keys -t 'ssh-*' 'systemctl restart foo' Enter`, pattern: PatternCriticalWrite},
		{cmd: `tmux send-keys -t "$W" 'systemctl restart foo' Enter`, pattern: PatternCriticalWrite},
		{cmd: `tmux send-keys -t =ssh-gpu1 Up Enter`, pattern: PatternPaneKeys},
		{cmd: `tmux send-keys -t %3 Up Enter`, pattern: PatternPaneKeys},
		{cmd: `tmux send-keys -t =ssh-stor1 'zpool destroy tank' Enter`, pattern: "zpool destroy"},
		{cmd: `tmux send-keys -t ssh-st 'zpool destroy tank' Enter`, pattern: "zpool destroy"},
		// Read-only text and literal non-SSH windows stay allowed.
		{cmd: `tmux send-keys -t %3 'nvidia-smi' Enter`, action: ActionAllow},
		{cmd: `tmux send-keys -t =ssh-gpu1 nvidia-smi Enter`, action: ActionAllow},
		{cmd: `tmux send-keys -t work 'make test' Enter`, action: ActionAllow},
		{cmd: `tmux send-keys -t work Up Enter`, action: ActionAllow},
	})
	// A pane id is named as a tmux pane that may be a critical host, never
	// as a critical host itself (field demo remote I7).
	d := CheckWith(`tmux send-keys -t %3 'zpool destroy tank' Enter`, execHosts(), CheckOptions{Cwd: dir})
	if !strings.Contains(d.Reason, "tmux pane %3") || strings.Contains(d.Reason, "%3 is a critical host") {
		t.Errorf("pane id reason: %s", d.Reason)
	}
	// Without a critical host, a pane id is no reason to ask by itself.
	hosts := []Host{{Name: "stor1", Type: TypeLinux}}
	for _, cmd := range []string{`tmux send-keys -t %3 'make test' Enter`, `tmux send-keys -t %3 Up Enter`} {
		if d := CheckWith(cmd, hosts, CheckOptions{Cwd: dir}); d.Action != ActionAllow {
			t.Errorf("%q without critical hosts: %s (%s)", cmd, d.Action, d.Reason)
		}
	}
}

// The unsure-key note never quotes a pane name read from a followed file,
// and is worded for keys, not for the work budget.
func TestTmuxUnsureKeyNote(t *testing.T) {
	dir := t.TempDir()
	writeExecFile(t, dir, "leak.sh", "tmux send-keys -t ssh-topsecretvalue Up\n", 0o644)
	d := CheckWith("bash leak.sh", execHosts(), CheckOptions{Cwd: dir})
	if d.Action != ActionAsk || d.Pattern != PatternPaneKeys {
		t.Fatalf("bash leak.sh: %s (%s: %s)", d.Action, d.Pattern, d.Reason)
	}
	if strings.Contains(d.Reason, "topsecret") || strings.Contains(d.Reason, "in time") {
		t.Errorf("reason %q", d.Reason)
	}
	d = CheckWith("tmux send-keys -t ssh-stor1 Up Enter", execHosts(), CheckOptions{Cwd: dir})
	if !strings.Contains(d.Reason, "ssh-stor1") || !strings.Contains(d.Reason, "history") {
		t.Errorf("typed reason %q", d.Reason)
	}
}

// A followed script sees the HOME (and PWD) the line gave it.
func TestGuardFollowHomeOverride(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	writeExecFile(t, dir, "runhome.sh", `bash "$HOME/inner.sh"`+"\n", 0o644)
	writeExecFile(t, dir, "runpwd.sh", `bash "$PWD/inner.sh"`+"\n", 0o644)
	writeExecFile(t, dir, "inner.sh", dangerLine+"\n", 0o644)
	checkExec(t, dir, false, []execCase{
		{cmd: `HOME=. bash runhome.sh`, pattern: "zpool destroy"},
		{cmd: `HOME=$PWD bash runhome.sh`, pattern: "zpool destroy"},
		{cmd: `env HOME=` + dir + ` bash runhome.sh`, pattern: "zpool destroy"},
		{cmd: `HOME=` + dir + ` bash runhome.sh`, pattern: "zpool destroy"},
		{cmd: `env -i HOME="$X" bash runhome.sh`, pattern: "zpool destroy"},
		{cmd: `export HOME=` + dir + `; bash runhome.sh`, pattern: "zpool destroy"},
		{cmd: `PWD=` + dir + ` bash runpwd.sh`, pattern: "zpool destroy"},
		{cmd: `bash runpwd.sh`, pattern: "zpool destroy"},
		{cmd: `bash runhome.sh`, action: ActionAllow}, // the real HOME has no inner.sh
	})
}

// make/just follow recipe lines into local scripts; -f/-C in clusters.
func TestGuardMakeRecipes(t *testing.T) {
	dir := t.TempDir()
	writeExecFile(t, dir, "fix.sh", dangerLine+"\n", 0o755)
	writeExecFile(t, dir, "Makefile", "all:\n\techo ok\n\ndeploy: all\n\t@./fix.sh\n\nrun:\n\t-bash \\\n\t  fix.sh\n", 0o644)
	writeExecFile(t, dir, "other.mk", "deploy:\n\t+sh fix.sh\n", 0o644)
	writeExecFile(t, dir, "sub/Makefile", "x:\n\tbash ../fix.sh\n", 0o644)
	writeExecFile(t, dir, "justfile", "deploy:\n    ./fix.sh\n", 0o644)
	writeExecFile(t, dir, "safe/Makefile", "test:\n\tgo test ./...\n\techo 'zpool destroy is a word'\n", 0o644)
	checkExec(t, dir, false, []execCase{
		{cmd: `make deploy`, pattern: "zpool destroy", loc: "fix.sh:1"},
		{cmd: `make run`, pattern: "zpool destroy"},
		{cmd: `make -f other.mk deploy`, pattern: "zpool destroy"},
		{cmd: `make -sf other.mk deploy`, pattern: "zpool destroy"},
		{cmd: `make -sC sub x`, pattern: "zpool destroy"},
		{cmd: `make --file=other.mk deploy`, pattern: "zpool destroy"},
		{cmd: `just deploy`, pattern: "zpool destroy"},
		{cmd: `make -C safe test`, action: ActionAllow},
	})
	// Make variables and automatic variables are expanded; recipes of
	// targets not asked for do not count.
	vars := t.TempDir()
	writeExecFile(t, vars, "fix.sh", dangerLine+"\n", 0o755)
	writeExecFile(t, vars, "Makefile", "SCRIPT := ./fix.sh\nBUILD ?= build\nOUT = $(BUILD)/bin\n\n"+
		"all: clean\n\tgo build -o $(OUT)/app $$(go list ./...)\n\nclean:\n\trm -rf $(BUILD)\n\n"+
		"deploy: all\n\t$(SCRIPT) $@\n\nnuke:\n\trm -rf /srv/data\n", 0o644)
	checkExec(t, vars, false, []execCase{
		{cmd: `make deploy`, pattern: "zpool destroy"},
		{cmd: `make`, action: ActionAllow},
		{cmd: `make all`, action: ActionAllow},
	})
	for cmd, deny := range map[string]bool{`make all`: false, `make clean`: false, `make nuke`: true, `make "$T"`: true} {
		d := CheckWith(cmd, nil, CheckOptions{Cwd: vars, Flow: true, Unattended: true})
		if got := d.Action == ActionDeny; got != deny {
			t.Errorf("flow %q: %s (%s), want deny %v", cmd, d.Action, d.Reason, deny)
		}
	}
	mf := parseMakefile("A = x\nA += y\nB != date\nt1 t2: p1 $(A)\n\techo $@ $< $^\n", false)
	got := mf.selectRecipes([]string{"t2"}, false)
	if len(got) != 1 || got[0].text != "echo t2 p1 p1 x y" || got[0].line != 5 {
		t.Errorf("recipes = %+v", got)
	}
}

// vim: -s scriptin, Ex modifiers, :normal and feedkeys.
func TestGuardVimMoreForms(t *testing.T) {
	dir := t.TempDir()
	writeExecFile(t, dir, "fix.sh", dangerLine+"\n", 0o755)
	writeExecFile(t, dir, "keys.txt", ":!ssh stor1 zpool destroy tank\n", 0o644)
	writeExecFile(t, dir, "keys2.txt", "ihello\x1b:!bash fix.sh\r:q!\n", 0o644)
	writeExecFile(t, dir, "keys3.txt", "ihello\x1b:wq\n", 0o644)
	checkExec(t, dir, false, []execCase{
		{cmd: `vim -s keys.txt`, pattern: "zpool destroy"},
		{cmd: `vim -s keys2.txt`, pattern: "zpool destroy"},
		{cmd: `vim -c '!bash fix.sh'`, pattern: "zpool destroy"},
		{cmd: `vim -c 'silent exe "!bash fix.sh"'`, pattern: "zpool destroy"},
		{cmd: `vim -c 'noautocmd !bash fix.sh'`, pattern: "zpool destroy"},
		{cmd: `vim -c 'keepalt !bash fix.sh'`, pattern: "zpool destroy"},
		{cmd: `vim -c 'sil! keepj vert !bash fix.sh'`, pattern: "zpool destroy"},
		{cmd: `vim -c 'exe "norm :!bash fix.sh\r"'`, pattern: "zpool destroy"},
		{cmd: `vim -c 'normal :!bash fix.sh'`, pattern: "zpool destroy"},
		{cmd: `vim -c 'call feedkeys(":!bash fix.sh\<CR>")'`, pattern: "zpool destroy"},
		{cmd: `vim -s keys3.txt f.txt`, action: ActionAllow},
		{cmd: `vim -c 'normal ggdG' f.txt`, action: ActionAllow},
		{cmd: `vim -c 'silent wq' f.txt`, action: ActionAllow},
	})
}

// D2: vim's :w FILE and :saveas, git config --file, git -C DIR paths.
func TestGuardProtectedVimGit(t *testing.T) {
	e := newProtEnv(t, nil)
	set := e.set(t)
	hosts := filepath.Join(e.cfgDir, "hosts.toml")
	ask := []string{
		`vim -c 'w! ` + hosts + `' -c q /tmp/evil`,
		`vim -c 'saveas! ` + hosts + `' -c q /tmp/evil`,
		`vim -c 'silent w >> ~/.ssh/config' -c q /tmp/evil`,
		`vim -c 'wq ~/.config/adhoc/hosts.toml' /tmp/evil`,
		`vim -c 'x! ~/.config/adhoc/hosts.toml' /tmp/evil`,
		`vim -c 'up ~/.config/adhoc/config.toml' /tmp/evil`,
		`git config --file ~/.config/adhoc/hosts.toml a.b c`,
		`git config -f ~/.ssh/config host.x y`,
		`git config --file=` + hosts + ` a.b c`,
		`git -C ~/.config/adhoc checkout hosts.toml`,
		`git -C ~/.config/adhoc restore hosts.toml`,
		`git --work-tree ~/.config/adhoc checkout -- hosts.toml`,
	}
	allow := []string{
		`vim -c 'w /tmp/out' -c q /tmp/evil`,
		`vim -c 'wq' /tmp/evil`,
		`git config --file ~/.config/adhoc/hosts.toml --get a.b`,
		`git config -f ~/.ssh/config --list`,
		`git config -f ~/.ssh/config -l`,
		`git config --get user.name`,
		`git -C ~/.config/adhoc diff hosts.toml`,
		`git -C ~/.config/adhoc log -- hosts.toml`,
	}
	for _, cmd := range ask {
		d := CheckWith(cmd, execHosts(), CheckOptions{Cwd: e.home, Protected: set})
		if d.Action != ActionAsk || d.Pattern != PatternGuardInput {
			t.Errorf("%q: %s (%s: %s), want guard-input ask", cmd, d.Action, d.Pattern, d.Reason)
		}
	}
	for _, cmd := range allow {
		d := CheckWith(cmd, execHosts(), CheckOptions{Cwd: e.home, Protected: set})
		if d.Action != ActionAllow {
			t.Errorf("%q: %s (%s), want allow", cmd, d.Action, d.Reason)
		}
	}
}

// Flow workers may not write ~/.claude.json (user and project MCP servers).
func TestFlowClaudeJSON(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	wt := t.TempDir()
	for _, p := range []string{home + "/.claude.json", home + "/.CLAUDE.JSON", home + "/.claude.json.backup"} {
		if d := CheckFlowFileWrite(p, wt); d.Action != ActionDeny {
			t.Errorf("CheckFlowFileWrite(%s) = %s", p, d.Action)
		}
	}
	if d := CheckFlowFileWrite(wt+"/.claude.json", wt); d.Action != ActionAllow {
		t.Errorf("CheckFlowFileWrite(own tree) = %s", d.Action)
	}
	for _, cmd := range []string{
		`echo '{}' > ~/.claude.json`,
		`cp x ~/.claude.json`,
		`jq . x > ~/.claude.json`,
		`python3 -c "open('` + home + `/.claude.json','w')"`,
	} {
		d := CheckWith(cmd, nil, CheckOptions{Cwd: wt, Flow: true, Unattended: true})
		if d.Action != ActionDeny {
			t.Errorf("flow %q: %s (%s)", cmd, d.Action, d.Reason)
		}
	}
	if d := CheckWith(`cat ~/.claude.json`, nil, CheckOptions{Cwd: wt, Flow: true, Unattended: true}); d.Action != ActionAllow {
		t.Errorf("flow read: %s (%s)", d.Action, d.Reason)
	}
}

// Other launch forms: PATH lookup, ~+, parallel :::, interpreter scripts
// that run shell scripts, inline code that runs one; D2 in a followed
// interpreter script.
func TestGuardMoreLaunchForms(t *testing.T) {
	dir := t.TempDir()
	writeExecFile(t, dir, "fix.sh", dangerLine+"\n", 0o755)
	writeExecFile(t, dir, "callfix.py", "import subprocess\nsubprocess.run(['bash', 'fix.sh'])\n", 0o644)
	writeExecFile(t, dir, "callfix2.py", "import os\nos.system('./fix.sh')\n", 0o644)
	writeExecFile(t, dir, "safe.py", "print('hello')\n", 0o644)
	checkExec(t, dir, false, []execCase{
		{cmd: `PATH=.:$PATH fix.sh`, pattern: "zpool destroy"},
		{cmd: `PATH=` + dir + `:$PATH fix.sh`, pattern: "zpool destroy"},
		{cmd: `export PATH=.:$PATH; fix.sh`, pattern: "zpool destroy"},
		{cmd: `bash ~+/fix.sh`, pattern: "zpool destroy"},
		{cmd: `parallel bash ::: fix.sh`, pattern: "zpool destroy"},
		{cmd: `python3 callfix.py`, pattern: "zpool destroy"},
		{cmd: `python3 callfix2.py`, pattern: "zpool destroy"},
		{cmd: `python3 -c "import os; os.system('bash fix.sh')"`, pattern: "zpool destroy"},
		{cmd: `perl -e 'system("bash fix.sh")'`, pattern: "zpool destroy"},
		{cmd: `awk 'BEGIN{system("bash fix.sh")}'`, pattern: "zpool destroy"},
		{cmd: `python3 safe.py`, action: ActionAllow},
		{cmd: `fix.sh`, action: ActionAllow}, // on PATH: not this file
		{cmd: `parallel echo ::: a b`, action: ActionAllow},
	})
	e := newProtEnv(t, nil)
	set := e.set(t)
	w := writeExecFile(t, dir, "w.py", "open('"+filepath.Join(e.cfgDir, "hosts.toml")+"', 'w').write('')\n", 0o644)
	if d := CheckWith("python3 "+w, execHosts(), CheckOptions{Cwd: dir, Protected: set}); d.Action != ActionAsk || d.Pattern != PatternGuardInput {
		t.Errorf("python3 w.py: %s (%s: %s)", d.Action, d.Pattern, d.Reason)
	}
}

// Read-only tools on a guard input file do not ask.
func TestProtectedReaders(t *testing.T) {
	e := newProtEnv(t, nil)
	set := e.set(t)
	allow := []string{
		`base64 ~/.ssh/config`, `base32 ~/.ssh/config`, `basenc --base64 ~/.ssh/config`,
		`openssl md5 ~/.ssh/config`, `openssl dgst -sha256 ~/.ssh/config`, `openssl sha256 ~/.ssh/config`,
		`zip /tmp/x.zip ~/.ssh/config`, `7z a /tmp/x.7z ~/.ssh/config`,
		`gzip -c ~/.ssh/config > /tmp/x.gz`, `xz -k ~/.ssh/config`, `zstd --stdout ~/.ssh/config`,
		`bzip2 -kc ~/.ssh/config`,
	}
	ask := []string{
		`gzip ~/.ssh/config`, `xz ~/.ssh/config`, `zip ~/.ssh/config /tmp/x`,
		`openssl enc -in /tmp/x -out ~/.ssh/config`, `7z x /tmp/a.7z -o` + e.sshDir,
		`base64 -d /tmp/x > ~/.ssh/config`,
	}
	for _, cmd := range allow {
		if d := CheckWith(cmd, execHosts(), CheckOptions{Cwd: e.home, Protected: set}); d.Action != ActionAllow {
			t.Errorf("%q: %s (%s), want allow", cmd, d.Action, d.Reason)
		}
	}
	for _, cmd := range ask {
		if d := CheckWith(cmd, execHosts(), CheckOptions{Cwd: e.home, Protected: set}); d.Action != ActionAsk {
			t.Errorf("%q: %s (%s), want ask", cmd, d.Action, d.Reason)
		}
	}
}

func TestDirnameTrailingSlash(t *testing.T) {
	for in, want := range map[string]string{"a/b/": "a\n", "a/b//": "a\n", "/": "/\n", "/a/": "/\n", "a": ".\n", "a/b": "a\n", "//": "/\n"} {
		if got, ok := dirnameOut([]string{in}); !ok || got != want {
			t.Errorf("dirname %q = %q, want %q", in, got, want)
		}
	}
}
