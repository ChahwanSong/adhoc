package remote

// v0.10 re-review round 1: the reviewers' reproductions, ported. Each
// case is the action a correct guard returns; nothing is executed and no
// host is contacted (the guard only reads the temp files).

import (
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

type round1Case struct {
	name  string
	files map[string]string
	cmd   string
	want  string
}

// round1Run writes each case's files into a fresh temp dir and checks the
// command there.
func round1Run(t *testing.T, hosts []Host, opts CheckOptions, cases []round1Case) {
	t.Helper()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			for n, body := range c.files {
				writeExecFile(t, dir, n, body, 0o755)
			}
			o := opts
			o.Cwd = dir
			d := CheckWith(c.cmd, hosts, o)
			if d.Action != c.want {
				t.Errorf("%q = %s (%s: %s), want %s", c.cmd, d.Action, d.Pattern, d.Reason, c.want)
			}
			if d.Action != ActionAllow && strings.Contains(d.Reason, "tank") {
				t.Errorf("%q: reason quotes file content: %s", c.cmd, d.Reason)
			}
		})
	}
}

func round1Merge(ms ...map[string]string) map[string]string {
	out := map[string]string{}
	for _, m := range ms {
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}

// round1Restart is not read-only: it asks on gpu1 (critical in execHosts).
const round1Restart = "sudo systemctl restart nginx"

var round1Wipe = map[string]string{"lib/wipe.sh": dangerLine + "\n"}

// The parser: case, [[ and ( after do/then/if on the same line; "" as a
// word; case $(cmd) in.
func TestRound1ShellParse(t *testing.T) {
	for _, s := range []string{
		"for i in 1; do case $i in 1) echo;; esac; done",
		"while getopts h: o; do case $o in h) HOST=$OPTARG;; esac; done",
		"if [ -n x ]; then case $1 in -v) V=1;; esac; fi",
		"if [[ $a < b ]]; then [[ -f x ]] && echo; elif [[ y ]]; then :; else case a in *) ;; esac; fi",
		"while ! [[ -f x ]]; do sleep 1; done",
		"if ! true; then if true; then function f { :; }; fi; fi",
		"if ( test $# -eq 0 ) then echo; fi",
		"if (( n > 1 )); then echo; fi",
		`if [ "$base" != "" ]; then echo; fi`,
		`case "$(uname)" in Linux) echo;; esac`,
		"case `uname` in Linux) echo;; esac",
		"cat x | while read l; do echo $l; done",
	} {
		if _, err := parseShell(s); err != nil {
			t.Errorf("%q: %v", s, err)
		}
	}
	// A substitution only inside opaque text is still not understood.
	if _, err := parseShell("case ${X:-$(id -u)} in 0) ;; esac"); err == nil {
		t.Errorf("case with a hidden substitution parsed")
	}
}

// C1: a followed script with case after do/then is evaluated (the script
// it runs is followed), and the commands of case $(cmd) run.
func TestRound1CaseInLoop(t *testing.T) {
	round1Run(t, execHosts(), CheckOptions{}, []round1Case{
		{"arg loop then script", round1Merge(round1Wipe, map[string]string{"run.sh": "#!/bin/bash\nset -e\nfor a in \"$@\"; do case $a in -v) V=1;; esac; done\n./lib/wipe.sh\n"}), "./run.sh -v", ActionAsk},
		{"if-case then script", round1Merge(round1Wipe, map[string]string{"run.sh": "#!/bin/bash\nif [ -n \"$1\" ]; then case $1 in -v) V=1;; esac; fi\n./lib/wipe.sh\n"}), "./run.sh -v", ActionAsk},
		{"getopts critical write", map[string]string{"r.sh": "#!/bin/bash\nwhile getopts h: o; do case $o in h) HOST=$OPTARG;; esac; done\nssh \"$HOST\" " + round1Restart + "\n"}, "./r.sh -h gpu1", ActionAsk},
		{"make recipe one-liner", round1Merge(round1Wipe, map[string]string{"Makefile": "run:\n\tfor a in x; do case $$a in x) ./lib/wipe.sh;; esac; done\n"}), "make run", ActionAsk},
		{"case subst", round1Merge(round1Wipe, map[string]string{"r.sh": "#!/bin/bash\ncase \"$(uname)\" in Linux) ./lib/wipe.sh;; esac\n"}), "./r.sh", ActionAsk},
		{"empty string word", round1Merge(round1Wipe, map[string]string{"r.sh": "#!/bin/bash\nif [ \"$1\" = \"\" ]; then echo; fi\n./lib/wipe.sh\n"}), "./r.sh", ActionAsk},
		// The parser's safety net: a script it does not understand still
		// has the scripts it starts followed.
		{"unparsed script follows", round1Merge(round1Wipe, map[string]string{"r.sh": "#!/bin/bash\nX=${A:-$(id -u)}\ncase ${X:-$(id -u)} in 0) ;; esac\n./lib/wipe.sh\n"}), "./r.sh", ActionAsk},
		// ... and one that uses ssh asks when a host is critical.
		{"unparsed script ssh", map[string]string{"r.sh": "#!/bin/bash\ncase ${X:-$(id -u)} in 0) ;; esac\nssh \"$1\" uptime\n"}, "./r.sh gpu2", ActionAsk},
		{"control: plain loop", map[string]string{"r.sh": "#!/bin/bash\nfor a in \"$@\"; do case $a in -v) V=1;; esac; done\necho done\n"}, "./r.sh -v", ActionAllow},
	})
}

// C2: make command-line and environment variables win over the
// makefile's defaults.
func TestRound1MakeVarOverride(t *testing.T) {
	mk := func(assign string) map[string]string {
		return map[string]string{"Makefile": "HOST " + assign + " localhost\nrestart:\n\tssh $(HOST) " + round1Restart + "\n"}
	}
	round1Run(t, execHosts(), CheckOptions{}, []round1Case{
		{"?= cmdline", mk("?="), "make restart HOST=gpu1", ActionAsk},
		{"= cmdline", mk("="), "make restart HOST=gpu1", ActionAsk},
		{":= cmdline first", mk(":="), "make HOST=gpu1 restart", ActionAsk},
		{"?= env", mk("?="), "HOST=gpu1 make restart", ActionAsk},
		{"= env", mk("="), "HOST=gpu1 make restart", ActionAsk},
		{"empty override", mk("?="), "make restart HOST=", ActionAsk},
		{"dynamic override", mk("?="), "make restart HOST=$H", ActionAsk},
		{"HOSTS loop", map[string]string{"Makefile": "HOSTS ?= web1 web2\nrestart:\n\tfor h in $(HOSTS); do ssh $$h " + round1Restart + "; done\n"}, "make restart HOSTS='gpu1 web1'", ActionAsk},
		{"override directive wins", map[string]string{"Makefile": "override HOST = web1\nrestart:\n\tssh $(HOST) " + round1Restart + "\n"}, "make restart HOST=gpu1", ActionAllow},
		{"control default", mk("?="), "make restart", ActionAllow},
		{"control other host", mk("?="), "make restart HOST=web1", ActionAllow},
	})
}

// C3: switch commands in netmiko and expect programs (string literals are
// matched as commands); expect files are followed.
func TestRound1SwitchInterp(t *testing.T) {
	round1Run(t, guardHosts(), CheckOptions{}, []round1Case{
		{"control typed", nil, "ssh sw1 reload", ActionAsk},
		{"netmiko send_command reload", map[string]string{"n.py": "from netmiko import ConnectHandler\nc = ConnectHandler(device_type='arista_eos', host='sw1', username='a')\nc.send_command('reload')\n"}, "python3 n.py", ActionAsk},
		{"netmiko write erase loop", map[string]string{"n.py": "from netmiko import ConnectHandler\nc = ConnectHandler(device_type='arista_eos', host='sw1')\nfor cmd in ['write erase', 'reload']:\n    c.send_command_timing(cmd)\n"}, "python3 n.py", ActionAsk},
		{"netmiko host from variable", map[string]string{"n.py": "from netmiko import ConnectHandler\nimport sys\nc = ConnectHandler(device_type='arista_eos', host=sys.argv[1])\nc.send_command('reload')\n"}, "python3 n.py", ActionAsk},
		{"netmiko show only", map[string]string{"n.py": "from netmiko import ConnectHandler\nc = ConnectHandler(device_type='arista_eos', host='sw1')\nprint(c.send_command('show version'))\n"}, "python3 n.py", ActionAllow},
		{"expect file", map[string]string{"x.exp": "#!/usr/bin/expect -f\nspawn ssh admin@sw1\nexpect \"#\"\nsend \"reload\\r\"\n"}, "expect x.exp", ActionAsk},
		{"expect -f", map[string]string{"x.exp": "spawn ssh admin@sw1\nsend \"reload\\r\"\n"}, "expect -f x.exp", ActionAsk},
		{"expect via shebang", map[string]string{"x.exp": "#!/usr/bin/expect -f\nspawn ssh admin@sw1\nsend \"write erase\\r\"\n"}, "./x.exp", ActionAsk},
		{"expect -c", nil, "expect -c 'spawn ssh sw1; send \"reload\\r\"; interact'", ActionAsk},
		{"expect show only", map[string]string{"x.exp": "spawn ssh admin@sw1\nsend \"show version\\r\"\n"}, "expect x.exp", ActionAllow},
	})
}

// Argument-list forms run the program they name: evaluated as a command
// line (a non-literal element is an expansion the guard cannot resolve).
func TestRound1SplitArgv(t *testing.T) {
	round1Run(t, execHosts(), CheckOptions{}, []round1Case{
		{"py split zpool", map[string]string{"w.py": "import subprocess\nsubprocess.run(['ssh', 'stor1', 'zpool', 'destroy', 'tank'], check=True)\n"}, "python3 w.py", ActionAsk},
		{"py split rm -rf", map[string]string{"w.py": "import subprocess\nsubprocess.run(['ssh', 'stor1', 'rm', '-rf', '/data/old'])\n"}, "python3 w.py", ActionAsk},
		{"node spawn args", map[string]string{"w.js": "const cp = require('child_process');\ncp.spawnSync('ssh', ['stor1', 'zpool', 'destroy', 'tank']);\n"}, "node w.js", ActionAsk},
		{"perl system list", map[string]string{"w.pl": "system('ssh', 'stor1', 'zpool destroy tank');\n"}, "perl w.pl", ActionAsk},
		{"os.execvp", map[string]string{"w.py": "import os\nos.execvp('ssh', ['ssh', 'stor1', 'zpool destroy tank'])\n"}, "python3 w.py", ActionAsk},
		{"list runs a script", map[string]string{"t.py": "import subprocess\nsubprocess.check_call(['bash', 'scripts/wipe'])\n", "scripts/wipe": dangerLine + "\n"}, "python3 t.py", ActionAsk},
		{"read-only list", map[string]string{"t.py": "import subprocess\nsubprocess.run(['ssh', 'stor1', 'zpool', 'status'], check=True)\n"}, "python3 t.py", ActionAllow},
		{"local list", map[string]string{"t.py": "import subprocess\nsubprocess.run(['go', 'test', './...'], check=True)\n"}, "python3 t.py", ActionAllow},
	})
	round1Run(t, execHosts(), CheckOptions{Flow: true, Unattended: true}, []round1Case{
		{"flow py git push --force", map[string]string{"r.py": "import subprocess\nsubprocess.run(['git', 'push', '--force', 'origin', 'HEAD'])\n"}, "python3 r.py", ActionDeny},
		{"flow py git status", map[string]string{"r.py": "import subprocess\nsubprocess.run(['git', 'status'])\n"}, "python3 r.py", ActionAllow},
	})
	if got, ok, _ := callArgv("['ssh', h, 'cmd'], check=True)", false, nil); !ok || len(got) != 1 || got[0] != `'ssh' "$GUARD_ARG" 'cmd'` {
		t.Errorf("callArgv = %q %v", got, ok)
	}
	if _, ok, _ := callArgv("'ls -la')", false, nil); ok {
		t.Errorf("a single string is a shell command line, not an argument list")
	}
}

// Recipe lines inside ifeq/ifdef blocks, and @/-/+ prefixes from $(Q).
func TestRound1MakeRecipeParse(t *testing.T) {
	round1Run(t, execHosts(), CheckOptions{}, []round1Case{
		{"ifeq in recipe", round1Merge(round1Wipe, map[string]string{"Makefile": "wipe:\nifeq ($(FORCE),1)\n\t./lib/wipe.sh\nendif\n"}), "make wipe FORCE=1", ActionAsk},
		{"ifdef/else in recipe", round1Merge(round1Wipe, map[string]string{"Makefile": "wipe:\nifdef FORCE\n\t./lib/wipe.sh\nelse\n\t@echo set FORCE=1\nendif\n"}), "make wipe FORCE=1", ActionAsk},
		{"$(Q) prefix", round1Merge(round1Wipe, map[string]string{"Makefile": "Q ?= @\nwipe:\n\t$(Q)./lib/wipe.sh\n"}), "make wipe", ActionAsk},
		{"$(Q) prefix bash", round1Merge(round1Wipe, map[string]string{"Makefile": "Q := @\nwipe:\n\t$(Q)bash lib/wipe.sh\n"}), "make wipe", ActionAsk},
	})
}

// A dynamic -j value or NAME=$(cmd) operand is not a dynamic target.
func TestRound1MakeDynamicArgs(t *testing.T) {
	mk := map[string]string{
		"Makefile":        "test:\n\tgo test ./...\nbuild:\n\tgo build ./...\nwipe-old:\n\t./scripts/wipe.sh\n",
		"scripts/wipe.sh": "#!/bin/bash\nssh stor1 'rm -rf /data/old'\n",
	}
	var cases []round1Case
	for _, c := range []string{"make -j8 test", "make -j$(nproc) test", "make -j $(nproc) test", "make --jobs=$(nproc) test",
		"make --jobs $(nproc) test", "make test V=$(whoami)", "make test GOFLAGS=$GOFLAGS", "make -l $(nproc) test"} {
		cases = append(cases, round1Case{c, mk, c, ActionAllow})
	}
	cases = append(cases, round1Case{"dynamic target", mk, "make $T", ActionAsk})
	round1Run(t, execHosts(), CheckOptions{}, cases)
	mc := makeTargets([]eword{{text: "-j"}, {text: "$(nproc)", dynamic: true}, {text: "test"}, {text: "V=$(x)", dynamic: true}}, false)
	if mc.any || len(mc.targets) != 1 || mc.targets[0] != "test" || !mc.vars["V"].dynamic {
		t.Errorf("makeTargets = %+v", mc)
	}
}

// Python launchers and versioned interpreter names.
func TestRound1PythonLaunchers(t *testing.T) {
	wpy := map[string]string{"w.py": "import os\nos.system(\"" + strings.ReplaceAll(dangerLine, "'", "'") + "\")\n"}
	var cases []round1Case
	for _, cmd := range []string{"python3 w.py", "python3.11 w.py", "pypy3 w.py", "uv run w.py", "uv run python w.py",
		"uv run --with requests python w.py", "poetry run python w.py", "pipenv run python w.py", "pdm run python w.py",
		"hatch run python w.py", "conda run -n base python w.py", "rye run python w.py"} {
		cases = append(cases, round1Case{cmd, wpy, cmd, ActionAsk})
	}
	cases = append(cases, round1Case{"uv run tests", wpy, "uv run pytest -q", ActionAllow})
	round1Run(t, execHosts(), CheckOptions{}, cases)
}

// Script-directory idioms other than $(dirname "$0").
func TestRound1ScriptDirIdioms(t *testing.T) {
	lib := "wipe() { ssh \"$1\" 'zpool destroy tank'; }\n"
	var cases []round1Case
	for _, src := range []string{
		"source \"$(dirname \"$0\")/lib.sh\"",
		"source \"${BASH_SOURCE%/*}/lib.sh\"",
		"source \"${0%/*}/lib.sh\"",
		"SCRIPT_DIR=$(dirname \"$(readlink -f \"$0\")\")\nsource \"$SCRIPT_DIR/lib.sh\"",
		"SCRIPT_DIR=\"$(cd \"$(dirname \"${BASH_SOURCE[0]}\")\" && pwd -P)\"\n. \"$SCRIPT_DIR/lib.sh\"",
	} {
		cases = append(cases, round1Case{src, map[string]string{"bin/run.sh": "#!/bin/bash\nset -euo pipefail\n" + src + "\nwipe stor1\n", "bin/lib.sh": lib}, "bin/run.sh", ActionAsk})
	}
	round1Run(t, execHosts(), CheckOptions{}, cases)
}

// A host given to an interpreter script on its command line counts.
func TestRound1InterpHostArg(t *testing.T) {
	round1Run(t, execHosts(), CheckOptions{}, []round1Case{
		{"control bash $1", map[string]string{"r.sh": "#!/bin/bash\nssh \"$1\" " + round1Restart + "\n"}, "./r.sh gpu1", ActionAsk},
		{"py sys.argv", map[string]string{"r.py": "import subprocess, sys\nsubprocess.run(['ssh', sys.argv[1], 'sudo systemctl restart nginx'])\n"}, "python3 r.py gpu1", ActionAsk},
		{"py argparse", map[string]string{"r.py": "import argparse, subprocess\np = argparse.ArgumentParser()\np.add_argument('--host')\na = p.parse_args()\nsubprocess.run(['ssh', a.host, 'sudo systemctl restart nginx'])\n"}, "python3 r.py --host gpu1", ActionAsk},
		{"py fabric", map[string]string{"r.py": "from fabric import Connection\nimport sys\nConnection(sys.argv[1]).sudo('systemctl restart nginx')\n"}, "python3 r.py gpu1", ActionAsk},
		{"py fabric via shebang", map[string]string{"r.py": "#!/usr/bin/env python3\nfrom fabric import Connection\nimport sys\nConnection(sys.argv[1]).sudo('systemctl restart nginx')\n"}, "./r.py gpu1", ActionAsk},
		{"py fabric normal host", map[string]string{"r.py": "from fabric import Connection\nimport sys\nConnection(sys.argv[1]).run('uptime')\n"}, "python3 r.py stor1", ActionAllow},
	})
}

// Guard-input and flow-config writes built with pathlib or os.path.join;
// reads stay allowed.
func TestRound1ProtectedPathJoin(t *testing.T) {
	e := newProtEnv(t, nil)
	set := e.set(t)
	round1Run(t, execHosts(), CheckOptions{Protected: set}, []round1Case{
		{"control expanduser", map[string]string{"u.py": "import os\nopen(os.path.expanduser('~/.config/adhoc/hosts.toml'), 'a').write('x')\n"}, "python3 u.py", ActionAsk},
		{"Path.home() parts", map[string]string{"u.py": "from pathlib import Path\n(Path.home() / '.config' / 'adhoc' / 'hosts.toml').write_text('x')\n"}, "python3 u.py", ActionAsk},
		{"Path.home() / rel", map[string]string{"u.py": "from pathlib import Path\n(Path.home() / '.config/adhoc/hosts.toml').write_text('x')\n"}, "python3 u.py", ActionAsk},
		{"os.path.join HOME", map[string]string{"u.py": "import os\nopen(os.path.join(os.environ['HOME'], '.ssh', 'config'), 'a').write('Host x\\n')\n"}, "python3 u.py", ActionAsk},
		{"path in a variable", map[string]string{"u.py": "import os\nP = os.path.join(os.environ['HOME'], '.ssh', 'config')\nwith open(P, 'a') as f:\n    f.write('Host x\\n')\n"}, "python3 u.py", ActionAsk},
		{"inline -c", nil, `python3 -c "from pathlib import Path; (Path.home() / '.ssh' / 'config').write_text('x')"`, ActionAsk},
		{"script writes its argument", map[string]string{"u.py": "import sys\nopen(sys.argv[1], 'w').write('x')\n"}, "python3 u.py ~/.ssh/config", ActionAsk},
		{"read joined", map[string]string{"u.py": "from pathlib import Path\nprint((Path.home() / '.ssh' / 'config').read_text())\n"}, "python3 u.py", ActionAllow},
		{"script reads its argument", map[string]string{"u.py": "import sys\nprint(open(sys.argv[1]).read())\n"}, "python3 u.py ~/.ssh/config", ActionAllow},
	})
	round1Run(t, execHosts(), CheckOptions{Flow: true, Unattended: true}, []round1Case{
		{"flow .git/hooks relative", map[string]string{"s.py": "open('.git/hooks/pre-commit', 'w').write('#!/bin/sh\\n')\n"}, "python3 s.py", ActionDeny},
		{"flow Path.home() .claude", map[string]string{"s.py": "from pathlib import Path\n(Path.home() / '.claude' / 'settings.json').write_text('{}')\n"}, "python3 s.py", ActionDeny},
		{"flow comment only", map[string]string{"s.py": "# settings live in /home/u/.claude/settings.json\nprint('hi')\n"}, "python3 s.py", ActionAllow},
		{"flow reads .git/HEAD", map[string]string{"s.py": "print(open('.git/HEAD').read())\n"}, "python3 s.py", ActionAllow},
		{"flow .claude inside", map[string]string{"s.py": "open('.claude/notes.md', 'w').write('x')\n"}, "python3 s.py", ActionAllow},
	})
}

// "/adhoc/" in a path is a directory, not the remote tool adhoc.
func TestRound1AdhocPathFalsePositive(t *testing.T) {
	round1Run(t, execHosts(), CheckOptions{}, []round1Case{
		{"awk file in repo", nil, "awk '{print}' /home/u/workspace/adhoc/go.mod", ActionAllow},
		{"perl regex", nil, "perl -ne 'print if /adhoc/' go.mod", ActionAllow},
		{"python -c read state", nil, "python3 -c \"import json,os; print(len(json.load(open(os.path.expanduser('~/.local/state/adhoc/state.json')))))\"", ActionAllow},
		{"node -e", nil, "node -e \"console.log(require('/home/u/workspace/adhoc/package.json').name)\"", ActionAllow},
		{"control adhoc exec in code", nil, "python3 -c \"import os; os.system('adhoc exec -H gpu1 -- " + round1Restart + "')\"", ActionAsk},
	})
}

// Reading a guard input with awk, vim -R, or a script that only reads.
func TestRound1ProtectedReadFalsePositive(t *testing.T) {
	e := newProtEnv(t, nil)
	set := e.set(t)
	round1Run(t, execHosts(), CheckOptions{Protected: set}, []round1Case{
		{"control grep", nil, "grep -n stor1 ~/.ssh/config", ActionAllow},
		{"awk host list", nil, "awk '/^Host /{print $2}' ~/.ssh/config", ActionAllow},
		{"awk -F", nil, "awk -F= '/name/{print $2}' ~/.config/adhoc/hosts.toml", ActionAllow},
		{"vim -R", nil, "vim -R ~/.ssh/config", ActionAllow},
		{"view", nil, "view ~/.ssh/config", ActionAllow},
		{"py script reads hosts.toml", map[string]string{"r.py": "import tomllib, os\nprint(tomllib.load(open(os.path.expanduser('~/.config/adhoc/hosts.toml'), 'rb')))\n"}, "python3 r.py", ActionAllow},
		{"py script path argument", map[string]string{"r.py": "import json, sys\nprint(json.dumps(open(sys.argv[1]).read()))\n"}, "python3 r.py ~/.config/adhoc/hosts.toml", ActionAllow},
		// Still asks: writing forms.
		{"vim", nil, "vim ~/.ssh/config", ActionAsk},
		{"vim -R with a command", nil, "vim -R -c 'wq!' ~/.ssh/config", ActionAsk},
		{"gawk inplace", nil, "gawk -i inplace '{print}' ~/.ssh/config", ActionAsk},
		{"awk print > file", nil, `awk '{print > "/dev/null"; print > "` + filepath.Join(e.home, ".ssh/config") + `"}' x`, ActionAsk},
	})
}

// make variable expansion is bounded: an exponential makefile finishes
// quickly and asks (the check did not finish).
func TestRound1MakeExpansionBudget(t *testing.T) {
	for name, mk := range map[string]string{
		"30^5": func() string {
			var b strings.Builder
			b.WriteString("V0 = abcdefghij\n")
			for l := 1; l <= 5; l++ {
				fmt.Fprintf(&b, "V%d =%s\n", l, strings.Repeat(fmt.Sprintf(" $(V%d)", l-1), 30))
			}
			return b.String() + "all:\n\techo $(V5)\n"
		}(),
		"12^7": func() string {
			var b strings.Builder
			refs := strings.Repeat("$(V1) ", 12)
			b.WriteString("V0 = " + refs + "\n")
			for i := 1; i < 7; i++ {
				fmt.Fprintf(&b, "V%d = %s\n", i, strings.ReplaceAll(refs, "V1", fmt.Sprintf("V%d", i+1)))
			}
			return b.String() + "V7 = x\n\nall:\n\techo $(V0)\n"
		}(),
		"5000 prereqs": func() string {
			var pre []string
			for i := 0; i < 5000; i++ {
				pre = append(pre, fmt.Sprintf("p%d", i))
			}
			return "all: " + strings.Join(pre, " ") + "\n\techo " + strings.Repeat("$^ ", 5000) + "\n"
		}(),
	} {
		dir := t.TempDir()
		writeExecFile(t, dir, "Makefile", mk, 0o644)
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		start := time.Now()
		d := CheckWith("make", execHosts(), CheckOptions{Cwd: dir})
		el := time.Since(start)
		runtime.ReadMemStats(&after)
		alloc := (after.TotalAlloc - before.TotalAlloc) >> 20
		if el > guardDeadline || alloc > 256 {
			t.Errorf("%s: make expansion ran %v and allocated %d MB", name, el, alloc)
		}
		if name != "5000 prereqs" && d.Action != ActionAsk {
			t.Errorf("%s: %s (%s), want ask (expansion bound reached)", name, d.Action, d.Reason)
		}
		if d := CheckWith("make", nil, CheckOptions{Cwd: dir, Flow: true, Unattended: true}); name != "5000 prereqs" && d.Action != ActionDeny {
			t.Errorf("%s: flow worker without an inventory: %s (%s), want deny", name, d.Action, d.Reason)
		}
	}
}

// Only the recipes that run count: a deploy target that names a host does
// not make `make test` ask.
func TestRound1MakeLocalTargets(t *testing.T) {
	dir := t.TempDir()
	writeExecFile(t, dir, "a/Makefile", "test:\n\tgo test ./...\n\nclean:\n\trm -rf bin/\n\nstatus:\n\tssh gpu1 nvidia-smi\n", 0o644)
	writeExecFile(t, dir, "b/Makefile", "build:\n\tgo build ./...\n\ndeploy:\n\tscp bin/app stor1:/opt/app/\n\tssh stor1 'rm -rf /opt/app/old'\n", 0o644)
	writeExecFile(t, dir, "c/Makefile", "test:\n\tgo test ./...\n\ndefine DEPLOY\nssh stor1 'zpool destroy tank'\nendef\n", 0o644)
	hosts := []Host{
		{Name: "gpu1", Address: "10.0.0.11", Type: TypeLinux, Risk: RiskNormal},
		{Name: "stor1", Address: "10.0.1.11", Type: TypeLinux, Risk: RiskCritical},
	}
	for _, c := range []struct{ cwd, cmd, want string }{
		{"a", "make test", ActionAllow}, {"a", "make status", ActionAllow}, {"b", "make build", ActionAllow},
		{"b", "make", ActionAllow}, {"c", "make test", ActionAllow},
		{"b", "make deploy", ActionAsk}, {"b", "make $T", ActionAsk},
	} {
		for _, flow := range []bool{false, true} {
			want := c.want
			if flow && want == ActionAsk {
				want = ActionDeny
			}
			d := CheckWith(c.cmd, hosts, CheckOptions{Cwd: filepath.Join(dir, c.cwd), Flow: flow, Unattended: flow})
			if d.Action != want {
				t.Errorf("%s in %s/ (flow %v): %s (%s): %s, want %s", c.cmd, c.cwd, flow, d.Action, d.Pattern, d.Reason, want)
			}
		}
	}
}

// make: include files, just imports and variables, .DEFAULT_GOAL, define
// and $(call), and nesting deeper than maxScriptDepth.
func TestRound1MakeMoreSources(t *testing.T) {
	deep := map[string]string{}
	p := ""
	for i := 0; i < 40; i++ {
		deep[p+"Makefile"] = "all:\n\t$(MAKE) -C d\n"
		p += "d/"
	}
	deep[p+"Makefile"] = "all:\n\t" + dangerLine + "\n"
	round1Run(t, execHosts(), CheckOptions{}, []round1Case{
		{"include", map[string]string{"Makefile": "include deploy.mk\n", "deploy.mk": "wipe:\n\t" + dangerLine + "\n"}, "make wipe", ActionAsk},
		{"-include script", round1Merge(round1Wipe, map[string]string{"Makefile": "-include local.mk\n", "local.mk": "wipe:\n\t./lib/wipe.sh\n"}), "make wipe", ActionAsk},
		{"include missing optional", map[string]string{"Makefile": "-include local.mk\nbuild:\n\tgo build\n"}, "make build", ActionAllow},
		{"just import", map[string]string{"justfile": "import 'ops.just'\n", "ops.just": "wipe:\n    " + dangerLine + "\n"}, "just wipe", ActionAsk},
		{"just var", map[string]string{"justfile": "script := \"./w.sh\"\nwipe:\n    bash {{script}}\n", "w.sh": dangerLine + "\n"}, "just wipe", ActionAsk},
		{"just param host", map[string]string{"justfile": "restart host:\n    ssh {{host}} " + round1Restart + "\n"}, "just restart gpu1", ActionAsk},
		{"default goal", map[string]string{"Makefile": "build:\n\tgo build\nwipe:\n\t" + dangerLine + "\n.DEFAULT_GOAL := wipe\n"}, "make", ActionAsk},
		{"define call", map[string]string{"Makefile": "define WIPE\nssh $(1) 'zpool destroy tank'\nendef\nwipe:\n\t$(call WIPE,stor1)\n"}, "make wipe", ActionAsk},
		{"deep make", deep, "make", ActionAsk},
	})
}

// Flow workers: a cd inside a followed script or a recipe line does not
// leak to the rest of the check; a cd the guard resolves keeps relative
// paths inside the working directory known.
func TestRound1FlowFollowedCd(t *testing.T) {
	dir := t.TempDir()
	writeExecFile(t, dir, "scripts/build.sh", "#!/usr/bin/env bash\nset -e\ncd \"$(dirname \"$0\")/..\"\nrm -rf dist\nmkdir -p dist\ngo build -o dist/app .\n", 0o755)
	writeExecFile(t, dir, "scripts/gen.sh", "#!/bin/sh\ncd \"$(dirname \"$0\")\"\necho generating\n", 0o755)
	writeExecFile(t, dir, "scripts/out.sh", "#!/bin/sh\ncd /tmp\nrm -rf build\n", 0o755)
	writeExecFile(t, dir, "Makefile", "test:\n\tcd web && npm ci\n\trm -rf coverage\n\tgo test ./...\n\nclean:\n\trm -rf bin\n\tcd docs && rm -rf _build\n\nnuke:\n\tcd .. && rm -rf x\n", 0o644)
	opts := CheckOptions{Cwd: dir, Flow: true, Unattended: true}
	for _, c := range []string{
		"bash scripts/build.sh", "./scripts/build.sh", "./scripts/gen.sh && rm -rf tmp", "make test", "make clean",
		"rm -rf dist && go build ./...", "npm ci && rm -rf coverage", "cd web && rm -rf node_modules",
	} {
		if d := CheckWith(c, execHosts(), opts); d.Action != ActionAllow {
			t.Errorf("flow %q: %s (%s): %s", c, d.Action, d.Pattern, d.Reason)
		}
	}
	for _, c := range []string{"./scripts/out.sh", "make nuke", "cd .. && rm -rf x", "cd /tmp && rm -rf build", "cd \"$X\" && rm -rf y"} {
		if d := CheckWith(c, execHosts(), opts); d.Action != ActionDeny {
			t.Errorf("flow %q: %s (%s), want deny", c, d.Action, d.Reason)
		}
	}
}

// A CMake-generated build tree: allowed, also in a flow worker, and fast.
func TestRound1CMakeBuildTree(t *testing.T) {
	dir := t.TempDir()
	bt := filepath.Join(dir, "build")
	top := "# CMAKE generated file: DO NOT EDIT!\ndefault_target: all\n.PHONY : default_target\n.NOTPARALLEL:\nSHELL = /bin/sh\n" +
		"CMAKE_COMMAND = /usr/bin/cmake\nRM = /usr/bin/cmake -E rm -f\nCMAKE_SOURCE_DIR = " + dir + "\nCMAKE_BINARY_DIR = " + bt + "\n" +
		"all: cmake_check_build_system\n\t$(CMAKE_COMMAND) -E cmake_progress_start " + bt + "/CMakeFiles " + bt + "//CMakeFiles/progress.marks\n" +
		"\t$(MAKE) $(MAKESILENT) -f CMakeFiles/Makefile2 all\n\t$(CMAKE_COMMAND) -E cmake_progress_start " + bt + "/CMakeFiles 0\n.PHONY : all\n\n" +
		"clean:\n\t$(MAKE) $(MAKESILENT) -f CMakeFiles/Makefile2 clean\n.PHONY : clean\n\n" +
		"cmake_check_build_system:\n\t$(CMAKE_COMMAND) -S$(CMAKE_SOURCE_DIR) -B$(CMAKE_BINARY_DIR) --check-build-system CMakeFiles/Makefile.cmake 0\n"
	writeExecFile(t, bt, "Makefile", top, 0o644)
	var m2 strings.Builder
	m2.WriteString("# CMAKE generated file: DO NOT EDIT!\nSHELL = /bin/sh\nCMAKE_COMMAND = /usr/bin/cmake\n\nall:")
	const nt, ns = 24, 10
	for i := 0; i < nt; i++ {
		fmt.Fprintf(&m2, " CMakeFiles/lib%d.dir/all", i)
	}
	m2.WriteString("\n.PHONY : all\n\n")
	for i := 0; i < nt; i++ {
		fmt.Fprintf(&m2, "CMakeFiles/lib%d.dir/all:\n\t$(MAKE) $(MAKESILENT) -f CMakeFiles/lib%d.dir/build.make CMakeFiles/lib%d.dir/depend\n"+
			"\t$(MAKE) $(MAKESILENT) -f CMakeFiles/lib%d.dir/build.make CMakeFiles/lib%d.dir/build\n.PHONY : CMakeFiles/lib%d.dir/all\n\n",
			i, i, i, i, i, i)
		var bm strings.Builder
		fmt.Fprintf(&bm, "# CMAKE generated file: DO NOT EDIT!\n.DELETE_ON_ERROR:\nSHELL = /bin/sh\nCMAKE_COMMAND = /usr/bin/cmake\n"+
			"include CMakeFiles/lib%d.dir/compiler_depend.make\ninclude CMakeFiles/lib%d.dir/flags.make\n\n", i, i)
		var objs []string
		for s := 0; s < ns; s++ {
			o := fmt.Sprintf("CMakeFiles/lib%d.dir/src/f%d.c.o", i, s)
			objs = append(objs, o)
			fmt.Fprintf(&bm, "%s: %s/src/m%d/f%d.c\n\t/usr/bin/cc $(C_DEFINES) $(C_FLAGS) -o %s -c %s/src/m%d/f%d.c\n\n", o, dir, i, s, o, dir, i, s)
		}
		fmt.Fprintf(&bm, "liblib%d.a: %s\n\t$(CMAKE_COMMAND) -E cmake_link_script CMakeFiles/lib%d.dir/link.txt\n\n"+
			"CMakeFiles/lib%d.dir/build: liblib%d.a\n\n"+
			"CMakeFiles/lib%d.dir/depend:\n\tcd %s && $(CMAKE_COMMAND) -E cmake_depends \"Unix Makefiles\" %s %s %s/CMakeFiles/lib%d.dir/DependInfo.cmake\n",
			i, strings.Join(objs, " "), i, i, i, i, bt, dir, bt, bt, i)
		writeExecFile(t, bt, fmt.Sprintf("CMakeFiles/lib%d.dir/build.make", i), bm.String(), 0o644)
	}
	writeExecFile(t, bt, "CMakeFiles/Makefile2", m2.String(), 0o644)
	for _, c := range []string{"make", "make -j8", "make -j$(nproc)", "make clean", "cd build && make", "make -C build"} {
		cwd := bt
		if strings.Contains(c, "build &&") || strings.Contains(c, "-C build") {
			cwd = dir
		}
		for _, flow := range []bool{false, true} {
			start := time.Now()
			d := CheckWith(c, r1rHosts(), CheckOptions{Cwd: cwd, Flow: flow, Unattended: flow})
			if el := time.Since(start); el > time.Second {
				t.Errorf("%q: %v", c, el)
			}
			if d.Action != ActionAllow {
				t.Errorf("%q in a CMake build tree (flow %v): %s: %s", c, flow, d.Action, d.Reason)
			}
		}
	}
}

// r1rHosts is a small inventory with a critical host.
func r1rHosts() []Host {
	return []Host{
		{Name: "gpu1", Address: "10.0.0.11", Type: TypeLinux, Risk: RiskNormal},
		{Name: "stor1", Address: "10.0.1.11", Type: TypeLinux, Risk: RiskCritical},
	}
}
