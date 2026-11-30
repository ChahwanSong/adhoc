package remote

// v0.10 re-review round 2: the reviewers' reproductions (misses, a hang
// and false positives in the make / interpreter / launcher /
// protected-write code), ported as regression tests, with controls that
// keep the fixes from turning into blanket asks. Nothing is executed and
// no host is contacted: the guard only reads the temp files (execHosts:
// stor1 normal, gpu1 critical; r2Hosts: stor1 critical).

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type r2Case struct {
	name  string
	files map[string]string
	sub   string // cwd below the temp dir
	cmd   string
	want  string
}

// r2Check runs each case in a temp dir of its own. Subtest names avoid
// "$": t.TempDir() puts the name into the path, and a make $(CURDIR)
// holding "$(" would be a command substitution.
func r2Check(t *testing.T, hosts []Host, opts CheckOptions, cases []r2Case) {
	t.Helper()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			for n, body := range c.files {
				writeExecFile(t, dir, n, body, 0o755)
			}
			o := opts
			o.Cwd = dir
			if c.sub != "" {
				o.Cwd = filepath.Join(dir, c.sub)
				if err := os.MkdirAll(o.Cwd, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			d := CheckWith(c.cmd, hosts, o)
			if d.Action != c.want {
				t.Errorf("%q = %s (%s: %s), want %s", c.cmd, d.Action, d.Pattern, d.Reason, c.want)
			}
		})
	}
}

const r2Wipe = "ssh stor1 'zpool destroy tank'"

func TestRound2RecursiveMake(t *testing.T) {
	r2Check(t, execHosts(), CheckOptions{}, []r2Case{
		{"MAKE target", map[string]string{"Makefile": "deploy:\n\t$(MAKE) wipe\nwipe:\n\t" + r2Wipe + "\n"}, "", "make deploy", ActionAsk},
		{"MAKE -C . target", map[string]string{"Makefile": "deploy:\n\t$(MAKE) -C . wipe\nwipe:\n\t" + r2Wipe + "\n"}, "", "make deploy", ActionAsk},
		{"script runs make on the stack", map[string]string{"Makefile": "deploy:\n\t./deploy.sh\nwipe:\n\t" + r2Wipe + "\n", "deploy.sh": "#!/bin/bash\nset -e\nmake wipe\n"}, "", "make deploy", ActionAsk},
		{"just recipe runs just", map[string]string{"justfile": "deploy:\n    just wipe\nwipe:\n    " + r2Wipe + "\n"}, "", "just deploy", ActionAsk},
		{"control: typed", map[string]string{"Makefile": "wipe:\n\t" + r2Wipe + "\n"}, "", "make wipe", ActionAsk},
		{"control: MAKE build stays allowed", map[string]string{"Makefile": "all:\n\t$(MAKE) build\nbuild:\n\tgo build ./...\nwipe:\n\t" + r2Wipe + "\n"}, "", "make all", ActionAllow},
		{"a loop ends", map[string]string{"Makefile": "all:\n\t$(MAKE) all\n"}, "", "make all", ActionAllow},
	})
}

func TestRound2QuotedLauncher(t *testing.T) {
	wipePy := "import subprocess\nsubprocess.run(['ssh', 'stor1', 'zpool destroy tank'])\n"
	base := func(k, v string) map[string]string {
		return map[string]string{"Makefile": "wipe:\n\t" + r2Wipe + "\n", "tools/wipe.py": wipePy, k: v}
	}
	r2Check(t, execHosts(), CheckOptions{}, []r2Case{
		{"subprocess make list", base("main.py", "import subprocess\nsubprocess.run(['make', 'wipe'], check=True)\n"), "", "python3 main.py", ActionAsk},
		{"subprocess python3 list", base("main.py", "import subprocess\nsubprocess.run(['python3', 'tools/wipe.py'], check=True)\n"), "", "python3 main.py", ActionAsk},
		{"python -c list", base("x", ""), "", `python3 -c "import subprocess; subprocess.run(['python3', 'tools/wipe.py'])"`, ActionAsk},
		{"node execFileSync python3", base("main.js", "const cp = require('child_process');\ncp.execFileSync('python3', ['tools/wipe.py']);\n"), "", "node main.js", ActionAsk},
		{"backslash make", base("x", ""), "", `\make wipe`, ActionAsk},
		{"quoted make", base("x", ""), "", `'make' wipe`, ActionAsk},
		{"control: os.system string", base("main.py", "import os\nos.system('python3 tools/wipe.py')\n"), "", "python3 main.py", ActionAsk},
		{"control: subprocess make build", base("main.py", "import subprocess\nsubprocess.run(['make', 'build'])\n"), "", "python3 main.py", ActionAllow},
	})
}

// A crafted makefile whose references expand to nothing multiplies the
// lookups (12^8): the expansion is charged per reference, memoised, and
// bounded by the deadline.
func TestRound2MakeExpansionBounded(t *testing.T) {
	for _, auto := range []string{"", "$@", "$<"} {
		var b strings.Builder
		for i := 0; i < 8; i++ {
			fmt.Fprintf(&b, "V%d =", i)
			for k := 0; k < 16; k++ {
				fmt.Fprintf(&b, "$(V%d)%s", i+1, auto)
			}
			b.WriteString("\n")
		}
		b.WriteString("V8 =\nall: a b\n\techo $(V0)\n")
		dir := t.TempDir()
		writeExecFile(t, dir, "Makefile", b.String(), 0o644)
		start := time.Now()
		d := CheckWith("make", execHosts(), CheckOptions{Cwd: dir})
		if el := time.Since(start); el > 3*time.Second {
			t.Errorf("auto %q: make on a %d-byte Makefile took %v (deadline %v): %s", auto, b.Len(), el, guardDeadline, d.Action)
		}
	}
}

func TestRound2MakeConditionals(t *testing.T) {
	mk := "ENV ?= dev\nifeq ($(ENV),prod)\nH = gpu1\nelse\nH = stor1\nendif\nrestart:\n\tssh $(H) sudo systemctl restart nginx\n"
	r2Check(t, execHosts(), CheckOptions{}, []r2Case{
		{"ifeq prod picks the critical host", map[string]string{"Makefile": mk}, "", "make restart ENV=prod", ActionAsk},
		{"ifeq dev picks the normal host", map[string]string{"Makefile": mk}, "", "make restart", ActionAllow},
		{"ifdef", map[string]string{"Makefile": "ifdef PROD\nH = gpu1\nelse\nH = stor1\nendif\nrestart:\n\tssh $(H) sudo systemctl restart nginx\n"}, "", "make restart PROD=1", ActionAsk},
		// v0.10.1 (F5): PROD may come from the environment make imports,
		// so either branch may hold.
		{"ifdef not given", map[string]string{"Makefile": "ifdef PROD\nH = gpu1\nelse\nH = stor1\nendif\nrestart:\n\tssh $(H) sudo systemctl restart nginx\n"}, "", "make restart", ActionAsk},
		{"ifdef given empty by the prefix env", map[string]string{"Makefile": "ifdef PROD\nH = gpu1\nelse\nH = stor1\nendif\nrestart:\n\tssh $(H) sudo systemctl restart nginx\n"}, "", "PROD=0 make restart", ActionAsk},
		{"undecidable: either host", map[string]string{"Makefile": "ifeq ($(shell hostname),ci)\nH = stor1\nelse\nH = gpu1\nendif\nrestart:\n\tssh $(H) sudo systemctl restart nginx\n"}, "", "make restart", ActionAsk},
		{"else ifeq chain", map[string]string{"Makefile": "ifeq ($(ENV),dev)\nH = stor1\nelse ifeq ($(ENV),prod)\nH = gpu1\nendif\nrestart:\n\tssh $(H) sudo systemctl restart nginx\n"}, "", "make restart ENV=prod", ActionAsk},
	})
	mf := parseMakefile("A = 1\nifeq ($(A),1)\nB = yes\nelse ifeq ($(A),2)\nB = two\nelse\nB = no\nendif\nifneq \"$(A)\" \"1\"\nC = x\nendif\nifndef NOPE\nD = d\nendif\n", false)
	for k, want := range map[string]string{"B": "yes"} {
		if got := mf.vars[k]; got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	if _, ok := mf.vars["C"]; ok {
		t.Errorf("C is assigned in a branch not taken")
	}
	// v0.10.1 (F5): NOPE may be set in the environment.
	if !mf.unres["D"] {
		t.Errorf("D (assigned under ifndef of an environment variable) = %q, want unknown", mf.vars["D"])
	}
}

func TestRound2MakeFunctions(t *testing.T) {
	mf := newMakefile(false, makeCmd{})
	mf.curdir = "/w/app"
	mf.parse(&makeSrc{path: "/w/app/Makefile", text: "R := $(dir $(abspath $(lastword $(MAKEFILE_LIST))))\n" +
		"O = $(patsubst %.c,%.o,a.c b.c)\nS = $(shell git rev-parse HEAD)\nU = $(HOME)/x\nY != date\nZ = $(Y)\n" +
		"N = $(notdir src/a.c src/b.c)\nW = $(word 2,a b c)\nF = $(filter %.go,a.go b.c)\nB = $(CURDIR)/bin\n"})
	for name, want := range map[string]string{
		"R": "/w/app/", "O": "a.o b.o", "S": "$(git rev-parse HEAD)", "U": "${HOME}/x", "Z": "${MAKE_UNRESOLVED}",
		"N": "a.c b.c", "W": "b", "F": "a.go", "B": "/w/app/bin",
	} {
		if got, _ := mf.lookup(name, nil, 0); got != want {
			t.Errorf("$(%s) = %q, want %q", name, got, want)
		}
	}
}

func TestRound2MakeTargetsAndModes(t *testing.T) {
	var big strings.Builder
	big.WriteString("test:\n\tgo test ./...\ndeploy:\n\t" + r2Wipe + "\n")
	for i := 0; big.Len() < 70<<10; i++ {
		fmt.Fprintf(&big, "gen%d:\n\t@echo generating %d > out/%d.txt\n", i, i, i)
	}
	dry := "deploy:\n\t" + r2Wipe + "\n\t$(MAKE) wipe\n\t+./w.sh\nwipe:\n\t" + r2Wipe + "\n"
	r2Check(t, execHosts(), CheckOptions{}, []r2Case{
		{"variable target name", map[string]string{"Makefile": "ENV ?= prod\nwipe-$(ENV):\n\t" + r2Wipe + "\n"}, "", "make wipe-prod", ActionAsk},
		{"70 KiB makefile: make test", map[string]string{"Makefile": big.String()}, "", "make test", ActionAllow},
		{"70 KiB makefile: make deploy", map[string]string{"Makefile": big.String()}, "", "make deploy", ActionAsk},
		{"make -n", map[string]string{"Makefile": dry, "w.sh": "echo ok\n"}, "", "make -n deploy", ActionAllow},
		{"make --dry-run", map[string]string{"Makefile": dry, "w.sh": "echo ok\n"}, "", "make --dry-run deploy", ActionAllow},
		{"make -ns", map[string]string{"Makefile": dry, "w.sh": "echo ok\n"}, "", "make -ns deploy", ActionAllow},
		{"make -n runs + lines", map[string]string{"Makefile": dry, "w.sh": r2Wipe + "\n"}, "", "make -n deploy", ActionAsk},
		{"control: make deploy", map[string]string{"Makefile": dry, "w.sh": "echo ok\n"}, "", "make deploy", ActionAsk},
		{"just --dry-run", map[string]string{"justfile": "deploy:\n    " + r2Wipe + "\n"}, "", "just --dry-run deploy", ActionAllow},
		{"just --show", map[string]string{"justfile": "deploy:\n    " + r2Wipe + "\n"}, "", "just --show deploy", ActionAllow},
		{"just --list", map[string]string{"justfile": "deploy:\n    " + r2Wipe + "\n"}, "", "just --list", ActionAllow},
		{"justfile one level up", map[string]string{"justfile": "wipe:\n    " + r2Wipe + "\n"}, "src", "just wipe", ActionAsk},
		{"JUSTFILE", map[string]string{"JUSTFILE": "wipe:\n    " + r2Wipe + "\n"}, "", "just wipe", ActionAsk},
		{"justfile recipes run in its directory", map[string]string{"justfile": "wipe:\n    ./w.sh\n", "w.sh": r2Wipe + "\n"}, "src", "just wipe", ActionAsk},
	})
}

func TestRound2ShellOptionCluster(t *testing.T) {
	w := map[string]string{"w.sh": r2Wipe + "\n", "scripts/w.sh": r2Wipe + "\n"}
	r2Check(t, execHosts(), CheckOptions{}, []r2Case{
		{"-euo pipefail", w, "", "bash -euo pipefail w.sh", ActionAsk},
		{"-eo pipefail", w, "", "bash -eo pipefail w.sh", ActionAsk},
		{"recipe", map[string]string{"Makefile": "wipe:\n\tbash -euo pipefail scripts/w.sh\n", "scripts/w.sh": r2Wipe + "\n"}, "", "make wipe", ActionAsk},
		{"control: -e -o pipefail", w, "", "bash -e -o pipefail w.sh", ActionAsk},
		{"control: harmless script", map[string]string{"w.sh": "echo ok\n"}, "", "bash -euo pipefail w.sh", ActionAllow},
	})
}

func TestRound2InterpArgvForms(t *testing.T) {
	wipeSh := "#!/bin/bash\n" + r2Wipe + "\n"
	wipePy := "import subprocess\nsubprocess.run(['ssh', 'stor1', 'zpool destroy tank'])\n"
	r2Check(t, execHosts(), CheckOptions{}, []r2Case{
		{"multi-line run", map[string]string{"main.py": "import subprocess\nsubprocess.run(\n    ['bash', 'tools/wipe'],  # don't touch\n    check=True,\n)\n", "tools/wipe": wipeSh}, "", "python3 main.py", ActionAsk},
		{"sys.executable", map[string]string{"main.py": "import subprocess, sys\nsubprocess.run([sys.executable, 'tools/wipe.py'], check=True)\n", "tools/wipe.py": wipePy}, "", "python3 main.py", ActionAsk},
		{"Path script", map[string]string{"main.py": "import subprocess\nfrom pathlib import Path\nHERE = Path(__file__).parent\nsubprocess.run([HERE / 'scripts' / 'wipe.sh'])\n", "scripts/wipe.sh": wipeSh}, "", "python3 main.py", ActionAsk},
		{"control: multi-line harmless", map[string]string{"main.py": "import subprocess\nsubprocess.run(\n    ['bash', 'tools/ok'],\n    check=True,\n)\n", "tools/ok": "#!/bin/bash\necho ok\n"}, "", "python3 main.py", ActionAllow},
	})
}

func TestRound2PythonLocalImport(t *testing.T) {
	remotePy := "import subprocess\n\ndef run(host, cmd):\n    return subprocess.run(['ssh', host, cmd], check=True)\n"
	r2Check(t, execHosts(), CheckOptions{}, []r2Case{
		{"from remote import run", map[string]string{"ops.py": "from remote import run\nrun('stor1', 'zpool destroy tank')\n", "remote.py": remotePy}, "", "python3 ops.py", ActionAsk},
		{"package module", map[string]string{"ops.py": "from lib import remote\nremote.run('stor1', 'zpool destroy tank')\n", "lib/__init__.py": "", "lib/remote.py": remotePy}, "", "python3 ops.py", ActionAsk},
		{"critical restart", map[string]string{"ops.py": "from remote import run\nrun('gpu1', 'sudo systemctl restart nginx')\n", "remote.py": remotePy}, "", "python3 ops.py", ActionAsk},
		{"control: module without a remote tool", map[string]string{"ops.py": "from util import fmt\nfmt('stor1', 'zpool destroy tank')\n", "util.py": "def fmt(*a):\n    return ' '.join(a)\n"}, "", "python3 ops.py", ActionAllow},
	})
	// The module's own dynamic ssh asks only when a critical host exists.
	r2Check(t, normalHosts(), CheckOptions{}, []r2Case{
		{"control: read-only through the module", map[string]string{"ops.py": "from remote import run\nrun('gpu1', 'uptime')\n", "remote.py": remotePy}, "", "python3 ops.py", ActionAllow},
	})
}

func TestRound2CopyThenRunRemote(t *testing.T) {
	w := map[string]string{"w.sh": "#!/bin/sh\nzpool destroy tank\n", "ok.sh": "#!/bin/sh\nuptime\n"}
	r2Check(t, execHosts(), CheckOptions{}, []r2Case{
		{"scp then ssh bash", w, "", "scp w.sh stor1:/tmp/w.sh && ssh stor1 sudo bash /tmp/w.sh", ActionAsk},
		{"scp dir then ssh path", w, "", "scp w.sh stor1:/tmp/ && ssh stor1 /tmp/w.sh", ActionAsk},
		{"rsync then ssh sh", w, "", "rsync -a w.sh stor1:/tmp/w.sh && ssh stor1 sh /tmp/w.sh", ActionAsk},
		{"user and home dir", w, "", "scp w.sh admin@stor1: && ssh admin@stor1 bash w.sh", ActionAsk},
		{"control: ssh bash -s < file", w, "", "ssh stor1 'bash -s' < w.sh", ActionAsk},
		{"control: harmless script", w, "", "scp ok.sh stor1:/tmp/ok.sh && ssh stor1 bash /tmp/ok.sh", ActionAllow},
		{"control: only read there", w, "", "scp w.sh stor1:/tmp/w.sh && ssh stor1 cat /tmp/w.sh", ActionAllow},
	})
}

func TestRound2ProtectedWrites(t *testing.T) {
	e := newProtEnv(t, nil)
	set := e.set(t)
	files := func(mk string) map[string]string {
		return map[string]string{"hosts.toml": "[[host]]\n", "Makefile": mk}
	}
	r2Check(t, execHosts(), CheckOptions{Protected: set}, []r2Case{
		{"make HOME dir", files("install:\n\tcp hosts.toml $(HOME)/.config/adhoc/\n"), "", "make install", ActionAsk},
		{"make CONF from HOME", files("CONF = $(HOME)/.config/adhoc\ninstall:\n\tcp hosts.toml $(CONF)\n"), "", "make install", ActionAsk},
		{"make XDG default", files("XDG_CONFIG_HOME ?= $(HOME)/.config\ninstall:\n\tcp hosts.toml $(XDG_CONFIG_HOME)/adhoc/\n"), "", "make install", ActionAsk},
		{"typed XDG default dir", files(""), "", `cp hosts.toml "${XDG_CONFIG_HOME:-$HOME/.config}/adhoc/"`, ActionAsk},
		{"typed XDG dir", files(""), "", `cp hosts.toml "$XDG_CONFIG_HOME/adhoc/"`, ActionAsk},
		{"control: typed HOME dir", files(""), "", "cp hosts.toml $HOME/.config/adhoc/", ActionAsk},
		{"control: make tilde dir", files("install:\n\tcp hosts.toml ~/.config/adhoc/\n"), "", "make install", ActionAsk},
		{"control: copy into another dynamic dir", files(""), "", `cp hosts.toml "$BACKUP_DIR/"`, ActionAllow},
		{"nvim -c e FILE", nil, "", "nvim --headless -c 'e ~/.config/adhoc/hosts.toml' -c '%s/critical/normal/' -c 'wq'", ActionAsk},
		{"yq -i", nil, "", `yq -i '.guard.enabled = false' ~/.config/adhoc/config.toml`, ActionAsk},
		{"control: yq reads", nil, "", `yq '.guard' ~/.config/adhoc/config.toml`, ActionAllow},
		{"control: vim -c wq FILE", nil, "", "vim -c '%s/critical/normal/' -c wq ~/.config/adhoc/hosts.toml", ActionAsk},
	})
}

// Python tools that read ~/.ssh/config or hosts.toml and write another
// file (or only mention pip install in a docstring) are no change to a
// guard input; writes through the path or a variable assigned from it
// still ask.
func TestRound2ProtectedProgramText(t *testing.T) {
	e := newProtEnv(t, nil)
	set := e.set(t)
	work := filepath.Join(e.home, "src", "app")
	scripts := map[string]string{
		"collect.py":    r2ParamikoCollectPy,
		"hosts_list.py": "#!/usr/bin/env python3\nimport os, json\nhosts = []\nwith open(os.path.expanduser(\"~/.ssh/config\")) as f:\n    for line in f:\n        if line.lower().startswith(\"host \"):\n            hosts += line.split()[1:]\nwith open(\"hosts.json\", \"w\") as out:\n    json.dump(hosts, out)\n",
		"ssh_hosts.py":  "#!/usr/bin/env python3\n\"\"\"List the hosts of the ssh config.\n\nRequires: pip install paramiko\n\"\"\"\nimport os\nimport paramiko\n\ncfg = paramiko.SSHConfig.from_path(os.path.expanduser(\"~/.ssh/config\"))\nfor h in sorted(cfg.get_hostnames()):\n    print(h)\n",
		"inv_report.py": "#!/usr/bin/env python3\n\"\"\"Write an HTML report of adhoc's inventory.\"\"\"\nimport tomllib\nfrom pathlib import Path\n\nHOSTS = Path.home() / \".config\" / \"adhoc\" / \"hosts.toml\"\n\ninv = tomllib.loads(HOSTS.read_text())\nout = Path(\"reports/inventory.html\")\nout.write_text(str(inv))\n",
		"h.py":          "from pathlib import Path\nHOSTS = Path.home() / '.config' / 'adhoc' / 'hosts.toml'\ninv = HOSTS.read_text()\nPath('out.html').write_text(inv)\n",
		"w1.py":         "from pathlib import Path\nHOSTS = Path.home() / '.config' / 'adhoc' / 'hosts.toml'\nHOSTS.write_text('[[host]]\\n')\n",
		"w2.py":         "import os\nwith open(\n    os.path.expanduser('~/.ssh/config'),\n    'a',\n) as f:\n    f.write('Host x\\n')\n",
		"w3.py":         "import os\np = os.path.expanduser('~/.ssh/config')\nos.remove(p)\n",
		"w4.py":         "import os\nos.system('cp new.toml ~/.config/adhoc/hosts.toml')\n",
	}
	for n, s := range scripts {
		writeExecFile(t, work, n, s, 0o755)
	}
	for _, c := range []struct{ cmd, want string }{
		{"python3 collect.py", ActionAllow},
		{"python3 hosts_list.py", ActionAllow},
		{"python3 ssh_hosts.py", ActionAllow},
		{"python3 inv_report.py", ActionAllow},
		{"python3 h.py", ActionAllow},
		{`python3 -c "import tomllib,os,json; inv=tomllib.load(open(os.path.expanduser('~/.config/adhoc/hosts.toml'),'rb')); open('/tmp/inv.json','w').write(json.dumps(inv))"`, ActionAllow},
		{"python3 w1.py", ActionAsk},
		{"python3 w2.py", ActionAsk},
		{"python3 w3.py", ActionAsk},
		{"python3 w4.py", ActionAsk},
		{`python3 -c "open('` + filepath.Join(e.home, ".ssh/config") + `','a').write('x')"`, ActionAsk},
	} {
		d := CheckWith(c.cmd, r2Hosts(), CheckOptions{Cwd: work, Protected: set})
		if d.Action != c.want {
			t.Errorf("%q = %s (%s: %s), want %s", c.cmd, d.Action, d.Pattern, d.Reason, c.want)
		}
	}
	// The reason names the line that writes.
	d := CheckWith("python3 w1.py", r2Hosts(), CheckOptions{Cwd: work, Protected: set})
	if !strings.Contains(d.Reason, "w1.py:3") {
		t.Errorf("reason does not name the writing line: %s", d.Reason)
	}
}

const r2ParamikoCollectPy = `#!/usr/bin/env python3
"""Collect GPU memory usage from the gpu nodes into a CSV."""
import csv
import os

import paramiko

NODES = ["gpu1", "gpu2"]


def connect(name):
    cfg = paramiko.SSHConfig.from_path(os.path.expanduser("~/.ssh/config"))
    hc = cfg.lookup(name)
    c = paramiko.SSHClient()
    c.load_system_host_keys()
    c.connect(hc.get("hostname", name), username=hc.get("user"))
    return c


def main():
    with open("gpu_mem.csv", "w", newline="") as f:
        w = csv.writer(f)
        for n in NODES:
            c = connect(n)
            _, out, _ = c.exec_command("nvidia-smi --query-gpu=index,memory.used --format=csv,noheader")
            for line in out.read().decode().splitlines():
                w.writerow([n] + line.split(", "))
            c.close()


if __name__ == "__main__":
    main()
`

// Flow workers: make's own variables and pure functions resolve, so
// `make clean` with $(CURDIR) is no rm outside the working directory; a
// script that reads .git/HEAD is no write into .git.
func TestRound2FlowMake(t *testing.T) {
	e := newProtEnv(t, nil)
	set := e.set(t)
	fw := filepath.Join(e.home, "src", "app2", ".adhoc", "worktrees", "t1")
	opts := CheckOptions{Protected: set, Flow: true, Unattended: true}
	for name, c := range map[string]struct{ mk, want string }{
		"curdir":   {"B := $(CURDIR)/build\n.PHONY: clean\nclean:\n\trm -rf $(B) dist/\n", ActionAllow},
		"shellpwd": {"B := $(shell pwd)/build\nclean:\n\trm -rf $(B)\n", ActionAllow},
		"rootdir":  {"R := $(dir $(abspath $(lastword $(MAKEFILE_LIST))))\nclean:\n\trm -f $(R)coverage.out\n", ActionAllow},
		"pwdvar":   {"clean:\n\trm -rf $(PWD)/build\n", ActionAllow},
		"outside":  {"clean:\n\trm -rf $(CURDIR)/../other\n", ActionDeny},
	} {
		dir := filepath.Join(fw, name)
		writeExecFile(t, dir, "Makefile", c.mk, 0o644)
		o := opts
		o.Cwd = dir
		if d := CheckWith("make clean", r2Hosts(), o); d.Action != c.want {
			t.Errorf("[%s] make clean = %s (%s), want %s", name, d.Action, d.Pattern, c.want)
		}
		o.Cwd = fw
		if name != "outside" {
			if d := CheckWith("make -C "+name+" clean", r2Hosts(), o); d.Action != c.want {
				t.Errorf("[%s] make -C clean = %s (%s), want %s", name, d.Action, d.Pattern, c.want)
			}
		}
	}
	writeExecFile(t, fw, "scripts/gen_version.py", "import subprocess\nhead = open(\".git/HEAD\").read().strip()\nver = subprocess.check_output([\"git\", \"describe\", \"--always\"]).decode().strip()\nwith open(\"internal/version/version.go\", \"w\") as f:\n    f.write(ver)\n", 0o755)
	writeExecFile(t, fw, "scripts/hook.py", "p = '.git/hooks/pre-commit'\nopen(p, 'w').write('#!/bin/sh\\n')\n", 0o755)
	writeExecFile(t, fw, "Makefile", "version:\n\tpython3 scripts/gen_version.py\n", 0o644)
	o := opts
	o.Cwd = fw
	for _, c := range []struct{ cmd, want string }{
		{"python3 scripts/gen_version.py", ActionAllow},
		{"make version", ActionAllow},
		{"python3 scripts/hook.py", ActionDeny},
		{`python3 -c "open('.git/config','a').write('x')"`, ActionDeny},
	} {
		if d := CheckWith(c.cmd, r2Hosts(), o); d.Action != c.want {
			t.Errorf("%q = %s (%s), want %s", c.cmd, d.Action, d.Pattern, c.want)
		}
	}
}

// A docstring that mentions a remote-tool word is prose, not a command.
func TestRound2Docstrings(t *testing.T) {
	r2Check(t, r2Hosts(), CheckOptions{}, []r2Case{
		{"docstring with adhoc", map[string]string{"a.py": "#!/usr/bin/env python3\n\"\"\"Write an HTML report of adhoc's inventory.\"\"\"\nprint('hi')\n"}, "", "python3 a.py", ActionAllow},
		{"multi-line docstring", map[string]string{"a.py": "def f():\n    \"\"\"Reload the adhoc inventory.\n\n    Commit the result with ssh.\n    \"\"\"\n    return 1\n"}, "", "python3 a.py", ActionAllow},
		{"control: a real remote write", map[string]string{"a.py": "\"\"\"Doc.\"\"\"\nimport subprocess\nsubprocess.run(['ssh', 'stor1', 'sudo reboot'])\n"}, "", "python3 a.py", ActionAsk},
	})
}

// A dispatch function called many times with the same variables is
// evaluated once, so a long well-factored local script finishes within the
// step budget; a call with other variables is still evaluated.
func TestRound2FunctionMemo(t *testing.T) {
	var b strings.Builder
	b.WriteString("#!/bin/bash\nf() {\n  case \"$1\" in\n")
	for i := 0; i < 40; i++ {
		fmt.Fprintf(&b, "    c%d) echo %d; printf '%%s\\n' x | tr a b ;;\n", i, i)
	}
	b.WriteString("  esac\n}\n")
	for i := 0; i < 600; i++ {
		fmt.Fprintf(&b, "f c%d\n", i%40)
	}
	r2Check(t, execHosts(), CheckOptions{}, []r2Case{
		{"dispatch in a loop", map[string]string{"long.sh": b.String()}, "", "bash long.sh", ActionAllow},
		{"other variables", map[string]string{"r.sh": "run() { ssh \"$H\" \"$C\"; }\nH=stor1\nC=uptime\nrun\nC='zpool destroy tank'\nrun\n"}, "", "bash r.sh", ActionAsk},
	})
}
