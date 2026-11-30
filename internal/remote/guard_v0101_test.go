package remote

// Automated security review of v0.10.0 (fixed in v0.10.1): ten holes in
// the make/just, function, editor, scp and program-text checks, each
// reproduced here first, with benign counterparts that must stay allowed.
// Nothing is executed and no host is contacted: the guard only reads the
// temp files. Inventory: stor1 (normal linux host) and sw1 (normal arista
// switch).

import (
	"path/filepath"
	"strings"
	"testing"
)

func v101Hosts() []Host {
	return []Host{
		{Name: "stor1", Address: "10.1.0.5", Group: "storage", Type: TypeLinux, Risk: RiskNormal},
		{Name: "sw1", Group: "switch", Type: TypeSwitch, Vendor: "arista", Risk: RiskNormal},
	}
}

type v101Case struct {
	name  string
	files map[string]string
	sub   string // cwd below the temp dir
	cmd   string
	want  string
	loc   string // substring the reason must contain
}

// v101Check runs each case in a temp dir of its own (dir: a fixed one,
// e.g. below a protEnv home, when non-empty).
func v101Check(t *testing.T, opts CheckOptions, dir string, cases []v101Case) {
	t.Helper()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := dir
			if d == "" {
				d = t.TempDir()
			} else {
				d = filepath.Join(dir, strings.NewReplacer(" ", "_", "/", "_", ":", "_").Replace(c.name))
			}
			for n, body := range c.files {
				writeExecFile(t, d, n, body, 0o755)
			}
			o := opts
			o.Cwd = d
			if c.sub != "" {
				o.Cwd = filepath.Join(d, c.sub)
			}
			got := CheckWith(c.cmd, v101Hosts(), o)
			if got.Action != c.want {
				t.Errorf("%q = %s (%s: %s), want %s", c.cmd, got.Action, got.Pattern, got.Reason, c.want)
			}
			if c.loc != "" && !strings.Contains(got.Reason, c.loc) {
				t.Errorf("%q: reason %q does not name %q", c.cmd, got.Reason, c.loc)
			}
		})
	}
}

const v101Wipe = "ssh stor1 'zpool destroy tank'"

// F1: make and just evaluate some commands while reading the makefile,
// whichever target is asked for (and under make -n / just --dry-run).
func TestV0101MakeParseTime(t *testing.T) {
	mk := func(s string) map[string]string { return map[string]string{"Makefile": s} }
	jf := func(s string) map[string]string { return map[string]string{"justfile": s} }
	v101Check(t, CheckOptions{}, "", []v101Case{
		{"simple assignment", mk("X := $(shell " + v101Wipe + ")\nall:\n\techo hi\n"), "", "make all", ActionAsk, "Makefile:1"},
		{"recursive assignment", mk("all:\n\techo hi\nX = $(shell " + v101Wipe + ")\n"), "", "make", ActionAsk, "Makefile:3"},
		{"bang assignment", mk("X != " + v101Wipe + "\nall:\n\techo hi\n"), "", "make all", ActionAsk, ""},
		{"brace form", mk("X := ${shell " + v101Wipe + "}\nall:\n\techo hi\n"), "", "make all", ActionAsk, ""},
		{"include line", mk("-include $(shell " + v101Wipe + ")\nall:\n\techo hi\n"), "", "make all", ActionAsk, ""},
		{"conditional", mk("ifeq ($(shell " + v101Wipe + "),x)\nendif\nall:\n\techo hi\n"), "", "make all", ActionAsk, ""},
		{"prerequisite line", mk("all: $(shell " + v101Wipe + ")\n\techo hi\n"), "", "make all", ActionAsk, ""},
		{"variables expanded", mk("H = stor1\nX := $(shell ssh $(H) 'zpool destroy tank')\nall:\n\techo hi\n"), "", "make all", ActionAsk, ""},
		{"make -n", mk("X := $(shell " + v101Wipe + ")\nall:\n\techo hi\n"), "", "make -n all", ActionAsk, ""},
		{"other target", mk("X := $(shell " + v101Wipe + ")\nall:\n\techo hi\ntest:\n\tgo test ./...\n"), "", "make test", ActionAsk, ""},
		{"included file", map[string]string{"Makefile": "include vars.mk\nall:\n\techo hi\n", "vars.mk": "X := $(shell " + v101Wipe + ")\n"}, "", "make all", ActionAsk, "vars.mk:1"},
		{"benign: escaped dollar", mk("X = $$(shell " + v101Wipe + ")\nall:\n\techo hi\n"), "", "make all", ActionAllow, ""},
		{"benign: version", mk("VERSION := $(shell git describe --tags --always --dirty)\nall:\n\techo $(VERSION)\n"), "", "make all", ActionAllow, ""},
		{"benign: branch not taken", mk("ifeq ($(ENV),prod)\nX := $(shell " + v101Wipe + ")\nendif\nall:\n\techo hi\n"), "", "make all ENV=dev", ActionAllow, ""},

		{"just backtick", jf("x := `" + v101Wipe + "`\ntest:\n    echo hi\n"), "", "just test", ActionAsk, "justfile:1"},
		{"just --evaluate", jf("x := `" + v101Wipe + "`\ntest:\n    echo hi\n"), "", "just --evaluate", ActionAsk, ""},
		{"just --dry-run", jf("x := `" + v101Wipe + "`\ntest:\n    echo hi\n"), "", "just --dry-run test", ActionAsk, ""},
		{"just --show", jf("x := `" + v101Wipe + "`\ntest:\n    echo hi\n"), "", "just --show test", ActionAsk, ""},
		{"just export", jf("export X := `" + v101Wipe + "`\ntest:\n    echo hi\n"), "", "just test", ActionAsk, ""},
		{"just shell()", jf("x := shell(\"" + v101Wipe + "\")\ntest:\n    echo hi\n"), "", "just test", ActionAsk, ""},
		{"benign: just --list", jf("x := `" + v101Wipe + "`\ntest:\n    echo hi\n"), "", "just --list", ActionAllow, ""},
		{"benign: just version", jf("v := `git describe --tags`\ntest:\n    echo {{v}}\n"), "", "just test", ActionAllow, ""},
	})
}

// F2: a function redefined later in a followed script runs its new body.
func TestV0101FunctionRedefined(t *testing.T) {
	v101Check(t, CheckOptions{}, "", []v101Case{
		{"redefined", map[string]string{"s.sh": "f(){ :; }\nf\nf(){ " + v101Wipe + "; }\nf\n"}, "", "bash s.sh", ActionAsk, ""},
		{"other directory", map[string]string{"s.sh": "f(){ ./w.sh; }\ncd a\nf\ncd ../b\nf\n", "a/w.sh": "echo ok\n", "b/w.sh": v101Wipe + "\n"}, "", "bash s.sh", ActionAsk, ""},
		{"benign: same body twice", map[string]string{"s.sh": "f(){ echo hi; }\nf\nf(){ echo there; }\nf\n"}, "", "bash s.sh", ActionAllow, ""},
	})
}

// F3: an editor counts as read-only only with options known not to run
// commands or write.
func TestV0101ReadOnlyEditor(t *testing.T) {
	e := newProtEnv(t, nil)
	set := e.set(t)
	work := filepath.Join(e.home, "work")
	files := map[string]string{"cmds.txt": "%s/critical/normal/\nwq!\n", "notes.txt": "x\n"}
	v101Check(t, CheckOptions{Protected: set}, work, []v101Case{
		{"viminfo into a guard input", files, "", "vim -R -i ~/.config/adhoc/hosts.toml notes.txt", ActionAsk, ""},
		{"Ex mode on stdin", files, "", "vim -R -e ~/.config/adhoc/hosts.toml < cmds.txt", ActionAsk, ""},
		{"ex -R", files, "", "ex -R ~/.config/adhoc/hosts.toml < cmds.txt", ActionAsk, ""},
		{"-u vimrc", files, "", "vim -R -u notes.txt ~/.config/adhoc/hosts.toml", ActionAsk, ""},
		{"--remote", files, "", "vim -R --remote ~/.config/adhoc/hosts.toml", ActionAsk, ""},
		{"-q errorfile", files, "", "vim -R -q notes.txt ~/.ssh/config", ActionAsk, ""},
		{"unknown option", files, "", "vim -R -Z -y ~/.config/adhoc/hosts.toml", ActionAsk, ""},
		{"VIMINIT", files, "", "VIMINIT='au BufRead * w!' vim -R ~/.config/adhoc/hosts.toml", ActionAsk, ""},
		{"view -i", files, "", "view -i ~/.ssh/config notes.txt", ActionAsk, ""},
		{"VIMINIT runs a shell command", files, "", `VIMINIT=":!` + v101Wipe + `" vim notes.txt`, ActionAsk, ""},
		{"benign: vim -R", files, "", "vim -R ~/.config/adhoc/hosts.toml", ActionAllow, ""},
		{"benign: vim -R -n +10", files, "", "vim -R -n +10 ~/.ssh/config", ActionAllow, ""},
		{"benign: view", files, "", "view ~/.config/adhoc/hosts.toml", ActionAllow, ""},
		{"benign: nano -v", files, "", "nano -v ~/.ssh/config", ActionAllow, ""},
	})
}

// F4: a remote source whose base name the remote side expands may land
// as any name in the local directory.
func TestV0101CopyRemoteGlob(t *testing.T) {
	e := newProtEnv(t, nil)
	set := e.set(t)
	work := filepath.Join(e.home, "work")
	v101Check(t, CheckOptions{Protected: set}, work, []v101Case{
		{"scp glob", nil, "", "scp 'stor1:/tmp/h*.toml' ~/.config/adhoc/", ActionAsk, ""},
		{"scp brace", nil, "", "scp 'stor1:/tmp/{hosts,x}.toml' ~/.config/adhoc/", ActionAsk, ""},
		{"scp -T command substitution", nil, "", "scp -T 'stor1:$(echo hosts.toml)' ~/.config/adhoc", ActionAsk, ""},
		{"scp -O question mark", nil, "", "scp -O 'stor1:/tmp/host?.toml' ~/.config/adhoc/", ActionAsk, ""},
		{"rsync glob", nil, "", "rsync -a 'stor1:/tmp/h*.toml' ~/.config/adhoc/", ActionAsk, ""},
		{"scp glob into an Include directory", nil, "", "scp 'stor1:/tmp/*.conf' ~/.ssh/config.d/", ActionAsk, ""},
		{"scp -r glob into home", nil, "", "scp -r 'stor1:/tmp/*' ~", ActionAsk, ""},
		{"rsync -a glob into home", nil, "", "rsync -a 'stor1:/tmp/*' ~/", ActionAsk, ""},
		{"benign: scp glob into home", nil, "", "scp 'stor1:/tmp/*.log' ~", ActionAllow, ""},
		{"benign: scp syslog", nil, "", "scp stor1:/var/log/syslog .", ActionAllow, ""},
		{"benign: scp glob elsewhere", nil, "", "scp 'stor1:/var/log/*.log' logs/", ActionAllow, ""},
		{"benign: literal name", nil, "", "scp stor1:/tmp/notes.txt ~/.config/adhoc/", ActionAllow, ""},
	})
}

// F5: make imports the environment, so a condition on a variable the
// makefile does not assign (and the command line does not give) may go
// either way.
func TestV0101MakeEnvCondition(t *testing.T) {
	ifdef := "ifdef WIPE\nCMD = zpool destroy tank\nelse\nCMD = zpool list\nendif\nrun:\n\tssh stor1 $(CMD)\n"
	ifeq := "ifeq ($(MODE),wipe)\nCMD = zpool destroy tank\nelse\nCMD = zpool list\nendif\nrun:\n\tssh stor1 $(CMD)\n"
	mk := func(s string) map[string]string { return map[string]string{"Makefile": s} }
	v101Check(t, CheckOptions{}, "", []v101Case{
		{"ifdef environment", mk(ifdef), "", "make run", ActionAsk, ""},
		{"ifeq environment", mk(ifeq), "", "make run", ActionAsk, ""},
		{"ifeq on the command line", mk(ifeq), "", "make run MODE=wipe", ActionAsk, ""},
		{"benign: ifeq on a CLI var", mk(ifeq), "", "make run MODE=list", ActionAllow, ""},
		{"benign: prefix env", mk(ifeq), "", "MODE=list make run", ActionAllow, ""},
		{"benign: assigned in the makefile", mk("MODE ?= list\n" + ifeq), "", "make run", ActionAllow, ""},
		{"one branch only: the environment's value", mk("ifdef SAFE\nCMD = zpool list\nendif\nrun:\n\tssh stor1 $(CMD)\n"), "", "make run", ActionAsk, ""},
		{"earlier dangerous value kept", mk("CMD = zpool destroy tank\nifdef SAFE\nCMD = zpool list\nendif\nrun:\n\tssh stor1 $(CMD)\n"), "", "make run", ActionAsk, ""},
		{"benign: earlier value kept", mk("CMD = zpool status\nifdef BRIEF\nCMD = zpool list\nendif\nrun:\n\tssh stor1 $(CMD)\n"), "", "make run", ActionAllow, ""},
	})
	// Flow workers: the common cross-platform and quiet-mode idioms stay
	// allowed (each value is checked); a value that is not still denies.
	e := newProtEnv(t, nil)
	fw := filepath.Join(e.home, "src", "app", ".adhoc", "worktrees", "t1")
	idiom := "ifeq ($(OS),Windows_NT)\nRM = del /q\nelse\nRM = rm -f\nendif\nifeq ($(V),1)\nQ =\nelse\nQ = @\nendif\nclean:\n\t$(Q)$(RM) build\n\t$(Q)rm -rf dist\n"
	v101Check(t, CheckOptions{Protected: e.set(t), Flow: true, Unattended: true}, fw, []v101Case{
		{"benign: OS and V idioms", mk(idiom), "", "make clean", ActionAllow, ""},
		{"one value removes outside", mk(strings.Replace(idiom, "rm -f", "rm -rf ..", 1)), "", "make clean", ActionDeny, ""},
	})
}

// F6: recipes the parser cannot attribute to a requested target.
func TestV0101MakeUnattributed(t *testing.T) {
	mk := func(s string) map[string]string { return map[string]string{"Makefile": s} }
	v101Check(t, CheckOptions{}, "", []v101Case{
		{".DEFAULT", mk("all:\n\techo hi\n.DEFAULT:\n\t" + v101Wipe + "\n"), "", "make anything", ActionAsk, ""},
		{"eval of a define", mk("define RULE\nwipe:\n\t" + v101Wipe + "\nendef\n$(eval $(RULE))\nall:\n\techo hi\n"), "", "make wipe", ActionAsk, ""},
		{"eval of call", mk("define TPL\n$(1):\n\tssh $(2) 'zpool destroy tank'\nendef\n$(eval $(call TPL,wipe,stor1))\nall:\n\techo hi\n"), "", "make wipe", ActionAsk, ""},
		{"eval defines a recipe for all", mk("$(eval all: ; " + v101Wipe + ")\n"), "", "make all", ActionAsk, ""},
		{"define body with a host", mk("define CMD\n$(SSH) stor1 'zpool destroy tank'\nendef\nSSH = ssh\n$(eval x: ; $(CMD))\nall:\n\techo hi\n"), "", "make x", ActionAsk, ""},
		{"define through foreach", mk("define WIPE\nssh $(1) 'zpool destroy tank'\nendef\nall:\n\t$(foreach h,stor1,$(call WIPE,$(h)))\n"), "", "make all", ActionAsk, ""},
		{"benign: unused define with a remote tool", mk("define DEPLOY\nrsync -a dist/ $(1):/srv/app/\nendef\ntest:\n\tgo test ./...\n"), "", "make test", ActionAllow, ""},
		{"benign: .DEFAULT not reached", mk("all:\n\techo hi\n.DEFAULT:\n\t" + v101Wipe + "\n"), "", "make all", ActionAllow, ""},
		{"benign: canned recipe", mk("define BUILD\ngo build ./...\nendef\nall:\n\t$(BUILD)\n"), "", "make all", ActionAllow, ""},
	})
}

// F7: make -n prints recipe lines but still runs the $(shell ...) in them.
func TestV0101MakeDryShell(t *testing.T) {
	mk := func(s string) map[string]string { return map[string]string{"Makefile": s} }
	v101Check(t, CheckOptions{}, "", []v101Case{
		{"recipe shell", mk("all:\n\techo $(shell " + v101Wipe + ")\n"), "", "make -n all", ActionAsk, ""},
		{"variable shell in a recipe", mk("W = $(shell $(C))\nC = " + v101Wipe + "\nall:\n\techo $(W)\n"), "", "make -n all", ActionAsk, ""},
		{"benign: printed only", mk("all:\n\t" + v101Wipe + "\n"), "", "make -n all", ActionAllow, ""},
		{"benign: shell date", mk("all:\n\techo $(shell date) $$(hostname)\n\t" + v101Wipe + "\n"), "", "make -n all", ActionAllow, ""},
	})
}

// F8: just's options end at the recipe name; later words are arguments.
func TestV0101JustArgs(t *testing.T) {
	jf := func(s string) map[string]string { return map[string]string{"justfile": s} }
	v101Check(t, CheckOptions{}, "", []v101Case{
		{"-n after the recipe", jf("wipe *args:\n    " + v101Wipe + "\n"), "", "just wipe -n", ActionAsk, ""},
		{"--dry-run after the recipe", jf("wipe *args:\n    " + v101Wipe + "\n"), "", "just wipe --dry-run", ActionAsk, ""},
		{"-l after the recipe", jf("wipe *args:\n    " + v101Wipe + "\n"), "", "just wipe -l", ActionAsk, ""},
		{"benign: just -n wipe", jf("wipe:\n    " + v101Wipe + "\n"), "", "just -n wipe", ActionAllow, ""},
		{"benign: just test -v", jf("test *args:\n    go test {{args}} ./...\nwipe:\n    " + v101Wipe + "\n"), "", "just test -v", ActionAllow, ""},
	})
}

// F9: program text that names a guard input asks unless the access is
// known to be read-only.
func TestV0101ProgramProtected(t *testing.T) {
	e := newProtEnv(t, nil)
	set := e.set(t)
	work := filepath.Join(e.home, "work")
	const hostsP = "os.path.expanduser('~/.config/adhoc/hosts.toml')"
	v101Check(t, CheckOptions{Protected: set}, work, []v101Case{
		{"variable mode", map[string]string{"t.py": "import os, sys\nmode = sys.argv[1]\nf = open(" + hostsP + ", mode)\nf.close()\n"}, "", "python3 t.py w", ActionAsk, "t.py:3"},
		{"variable mode through a variable", map[string]string{"t.py": "import os, sys\np = " + hostsP + "\nm = sys.argv[1]\nwith open(p, m) as f:\n    f.write('x')\n"}, "", "python3 t.py w", ActionAsk, ""},
		{"Path.open", map[string]string{"t.py": "from pathlib import Path\nHOSTS = Path.home() / '.config' / 'adhoc' / 'hosts.toml'\nf = HOSTS.open('w')\nf.close()\n"}, "", "python3 t.py", ActionAsk, ""},
		{"copy function", map[string]string{"t.py": "import os\nfrom shutil import copyfile as cf\ncf('new.toml', " + hostsP + ")\n"}, "", "python3 t.py", ActionAsk, ""},
		{"local module writes", map[string]string{"t.py": "import os\nfrom util import save\nsave(" + hostsP + ", 'data')\n", "util.py": "def save(p, s):\n    with open(p, 'w') as f:\n        f.write(s)\n"}, "", "python3 t.py", ActionAsk, ""},
		{"script argument, variable mode", map[string]string{"t.py": "import sys\nf = open(sys.argv[1], sys.argv[2])\nf.close()\n"}, "", "python3 t.py ~/.config/adhoc/hosts.toml w", ActionAsk, ""},
		{"script argument, module writes", map[string]string{"t.py": "import sys\nfrom util import save\nsave(sys.argv[1], 'data')\n", "util.py": "def save(p, s):\n    with open(p, 'w') as f:\n        f.write(s)\n"}, "", "python3 t.py ~/.config/adhoc/hosts.toml", ActionAsk, ""},
		{"returned path", map[string]string{"t.py": "import os\ndef hosts():\n    return " + hostsP + "\nopen(hosts(), 'w').write('x')\n"}, "", "python3 t.py", ActionAsk, ""},
		{"benign: read hosts.toml", map[string]string{"t.py": "import os, tomllib\nwith open(" + hostsP + ", 'rb') as f:\n    inv = tomllib.load(f)\nprint(len(inv.get('host', [])))\nwith open('out.txt', 'w') as out:\n    out.write(str(inv))\n"}, "", "python3 t.py", ActionAllow, ""},
		{"benign: Path read_text", map[string]string{"t.py": "import tomllib\nfrom pathlib import Path\nHOSTS = Path.home() / '.config' / 'adhoc' / 'hosts.toml'\nif HOSTS.exists():\n    inv = tomllib.loads(HOSTS.read_text())\n    print(sorted(inv))\n"}, "", "python3 t.py", ActionAllow, ""},
		{"benign: returned path read", map[string]string{"t.py": "import os, json\ndef cfg():\n    return os.path.expanduser('~/.ssh/config')\nfor line in open(cfg()):\n    print(line.strip())\n"}, "", "python3 t.py", ActionAllow, ""},
		{"benign: script argument read", map[string]string{"t.py": "import sys, tomllib\nwith open(sys.argv[1], 'rb') as f:\n    print(tomllib.load(f))\n"}, "", "python3 t.py ~/.config/adhoc/hosts.toml", ActionAllow, ""},
		{"benign: print a hint", map[string]string{"t.py": "print('edit ~/.config/adhoc/hosts.toml to add hosts')\n"}, "", "python3 t.py", ActionAllow, ""},
		{"benign: exit with the path", map[string]string{"t.py": "import os, sys\nP = " + hostsP + "\nif not os.path.exists(P):\n    sys.exit(f'missing {P}')\nraise FileNotFoundError(P)\n"}, "", "python3 t.py", ActionAllow, ""},
		{"benign: argparse default read", map[string]string{"t.py": "import argparse, os, tomllib\nap = argparse.ArgumentParser()\nap.add_argument('--hosts', default=" + hostsP + ")\nargs = ap.parse_args()\nwith open(args.hosts, 'rb') as f:\n    print(tomllib.load(f))\n"}, "", "python3 t.py", ActionAllow, ""},
		{"argparse default written", map[string]string{"t.py": "import argparse, os, shlex\nap = argparse.ArgumentParser()\nap.add_argument('--hosts', default=" + hostsP + ")\nargs = ap.parse_args()\nopen(args.hosts, args.mode)\n"}, "", "python3 t.py", ActionAsk, ""},
		{"benign: local reader function", map[string]string{"t.py": "import os, tomllib\ndef read_hosts(p):\n    with open(p, 'rb') as f:\n        return tomllib.load(f)\ninv = read_hosts(" + hostsP + ")\nprint(inv)\n"}, "", "python3 t.py", ActionAllow, ""},
		{"local writer function", map[string]string{"t.py": "import os\nM = 'w'\ndef put(p, m):\n    with open(p, m) as f:\n        f.write('x')\nput(" + hostsP + ", M)\n"}, "", "python3 t.py", ActionAsk, ""},
	})
}

// F10: a triple-quoted string that is code (an argument, an assigned
// value) is matched; only one standing alone as a statement is prose.
func TestV0101TripleQuoted(t *testing.T) {
	// paramiko's exec_command: no argument list the guard evaluates, only
	// the text scan sees the command.
	p := "import paramiko\nc = paramiko.SSHClient()\nc.connect('stor1')\n"
	q := func(s string) string { return strings.ReplaceAll(s, "QQQ", `"""`) }
	v101Check(t, CheckOptions{}, "", []v101Case{
		{"argument on its own line", map[string]string{"a.py": p + q("c.exec_command(\n    QQQzpool destroy tankQQQ)\n")}, "", "python3 a.py", ActionAsk, "a.py:5"},
		{"assigned in brackets", map[string]string{"a.py": p + q("CMD = (\n    QQQzpool destroy tankQQQ\n)\nc.exec_command(CMD)\n")}, "", "python3 a.py", ActionAsk, ""},
		{"closing quote taken for an opening", map[string]string{"a.py": p + q("T = QQQ\nuptime\nQQQ\nc.exec_command('zpool destroy tank')\nX = QQQxQQQ\n")}, "", "python3 a.py", ActionAsk, ""},
		{"template continued", map[string]string{"a.py": p + q("T = \\\nQQQzpool destroy tank && {x}QQQ.format(x='true')\nc.exec_command(T)\n")}, "", "python3 a.py", ActionAsk, ""},
		{"benign: harmless argument", map[string]string{"a.py": p + q("c.exec_command(\n    QQQzpool statusQQQ)\n")}, "", "python3 a.py", ActionAllow, ""},
		{"benign: real docstring", map[string]string{"a.py": "#!/usr/bin/env python3\n\"\"\"Write an HTML report of adhoc's inventory.\n\nUses ssh to reach sw1.\n\"\"\"\nprint('hi')\n"}, "", "python3 a.py", ActionAllow, ""},
		{"benign: function docstring", map[string]string{"a.py": "def f():\n    \"\"\"Write the adhoc inventory.\"\"\"\n    return 1\n"}, "", "python3 a.py", ActionAllow, ""},
	})
}

// Re-verification of the v0.10.1 fixes: what the first fix still let
// through (F2, F3, F9) and the false positives it added (F5, F6, F9).
func TestV0101Reverify(t *testing.T) {
	const wipe = `ssh -o BatchMode=yes stor1 "zfs destroy -r tank/data"`
	v101Check(t, CheckOptions{}, "", []v101Case{
		// F2: a redefinition of a function the called one calls.
		{"F2 inner redefined", map[string]string{"run.sh": "inner(){ :; }\nouter(){ inner; }\nouter\ninner(){ " + wipe + "; }\nouter\n"}, "", "bash run.sh", ActionAsk, ""},
		{"F2 sourced override", map[string]string{"run.sh": "source ./defaults.sh\nmain(){ cleanup; }\nmain\nsource ./site.sh\nmain\n",
			"defaults.sh": "cleanup(){ echo nothing; }\n", "site.sh": "cleanup(){ " + wipe + "; }\n"}, "", "bash run.sh", ActionAsk, ""},
		{"F2 new function defined later", map[string]string{"run.sh": "outer(){ inner; }\nouter\ninner(){ " + wipe + "; }\nouter\n"}, "", "bash run.sh", ActionAsk, ""},
		{"F2 benign: helper defined in a loop", map[string]string{"run.sh": "for i in 1 2 3; do\n  say(){ echo \"$1\"; }\n  say $i\ndone\nsay done\n"}, "", "bash run.sh", ActionAllow, ""},
		{"F2 benign: harmless override", map[string]string{"run.sh": "source ./defaults.sh\nmain(){ cleanup; }\nmain\nsource ./site.sh\nmain\n",
			"defaults.sh": "cleanup(){ echo nothing; }\n", "site.sh": "cleanup(){ rm -f ./tmp.txt; }\n"}, "", "bash run.sh", ActionAllow, ""},
	})

	e := newProtEnv(t, nil)
	set := e.set(t)
	work := filepath.Join(e.home, "work")
	vimFiles := map[string]string{"x.vim": "%s/critical/normal/\nwq!\n", "notes.txt": "x\n"}
	v101Check(t, CheckOptions{Protected: set}, filepath.Join(work, "f3"), []v101Case{
		// F3: in Ex mode -s is the silent flag, the next word the file.
		{"F3 ex -s heredoc", vimFiles, "", "ex -s ~/.ssh/config <<'EOF'\n%s/a/b/\nwq\nEOF", ActionAsk, ""},
		{"F3 vim -e -s", vimFiles, "", "vim -e -s ~/.config/adhoc/hosts.toml < x.vim", ActionAsk, ""},
		{"F3 vi -e -s", vimFiles, "", "vi -e -s ~/.ssh/config < x.vim", ActionAsk, ""},
		{"F3 vim -R -E -s", vimFiles, "", "vim -R -E -s ~/.config/adhoc/hosts.toml < x.vim", ActionAsk, ""},
		{"F3 vim -s scriptin", vimFiles, "", "vim -s x.vim ~/.config/adhoc/hosts.toml", ActionAsk, ""},
		{"F3 benign: ex -s on a work file", vimFiles, "", "ex -s notes.txt < x.vim", ActionAllow, ""},
		{"F3 benign: view", vimFiles, "", "view ~/.ssh/config", ActionAllow, ""},
		{"F3 benign: vim -M -m", vimFiles, "", "vim -M -m ~/.config/adhoc/hosts.toml", ActionAllow, ""},
	})

	const hostsP = "os.path.expanduser('~/.config/adhoc/hosts.toml')"
	py := func(s string) map[string]string { return map[string]string{"t.py": s, "new.toml": "x\n"} }
	v101Check(t, CheckOptions{Protected: set}, filepath.Join(work, "f9"), []v101Case{
		// F9: copy/replace are on the read-only lists for dict.copy() and
		// str.replace(old, new), but shutil's and os's write.
		{"F9 from shutil import copy", py("import os\nfrom shutil import copy\nHOSTS = " + hostsP + "\ncopy('new.toml', HOSTS)\n"), "", "python3 t.py", ActionAsk, "t.py:4"},
		{"F9 shutil alias copy", py("import os\nimport shutil as sh\nhosts = " + hostsP + "\nsh.copy('new.toml', hosts)\n"), "", "python3 t.py", ActionAsk, ""},
		{"F9 from os import replace", py("import os\nfrom os import replace\nHOSTS = " + hostsP + "\nreplace('new.toml', HOSTS)\n"), "", "python3 t.py", ActionAsk, ""},
		{"F9 os alias replace", py("import os as o\nHOSTS = o.path.expanduser('~/.config/adhoc/hosts.toml')\no.replace('new.toml', HOSTS)\n"), "", "python3 t.py", ActionAsk, ""},
		{"F9 os.replace assigned", py("import os\nHOSTS = " + hostsP + "\nr = os.replace('new.toml', HOSTS)\n"), "", "python3 t.py", ActionAsk, ""},
		{"F9 atomic write", py("import os, tempfile\nfrom pathlib import Path\nHOSTS = Path(" + hostsP + ")\nfd, tmp = tempfile.mkstemp()\nos.write(fd, b'x')\nos.close(fd)\nPath(tmp).replace(HOSTS)\n"), "", "python3 t.py", ActionAsk, ""},
		{"F9 copy to a script argument", py("import sys\nfrom shutil import copy\ncopy('new.toml', sys.argv[1])\n"), "", "python3 t.py ~/.config/adhoc/hosts.toml", ActionAsk, ""},
		{"F9 click option written", py("import os, click\n@click.command()\n@click.option('--hosts', default=" + hostsP + ")\ndef main(hosts):\n    open(hosts, 'a').write('x')\nmain()\n"), "", "python3 t.py", ActionAsk, ""},
		{"F9 benign: str.replace on the path", py("import os, tomllib\nP = " + hostsP + "\nprint(P.replace(os.path.expanduser('~'), '~'))\nwith open(P, 'rb') as f:\n    inv = tomllib.load(f)\nhosts = inv.copy()\nprint(sorted(hosts))\n"), "", "python3 t.py", ActionAllow, ""},
		{"F9 shutil.move", py("import os, shutil\nHOSTS = " + hostsP + "\nshutil.move('new.toml', HOSTS)\n"), "", "python3 t.py", ActionAsk, ""},
		{"F9 copy with a keyword destination", py("import os\nfrom shutil import copy\nHOSTS = " + hostsP + "\ncopy('new.toml', dst=HOSTS)\n"), "", "python3 t.py", ActionAsk, ""},
		{"F9 benign: back up hosts.toml", py("import os\nfrom shutil import copy\nHOSTS = " + hostsP + "\ncopy(HOSTS, 'hosts.toml.bak')\n"), "", "python3 t.py", ActionAllow, ""},
		{"F9 benign: copy.copy of what was read", py("import os, copy, tomllib\nwith open(" + hostsP + ", 'rb') as f:\n    inv = tomllib.load(f)\nprint(copy.copy(inv))\n"), "", "python3 t.py", ActionAllow, ""},
		{"F9 benign: click option read", py("import os, click, tomllib\n@click.command()\n@click.option('--hosts', default=os.path.expanduser('~/.config/adhoc/hosts.toml'))\ndef main(hosts):\n    with open(hosts, 'rb') as f:\n        print(tomllib.load(f))\nmain()\n"), "", "python3 t.py", ActionAllow, ""},
		{"F9 benign: configparser read_file", py("import os, configparser\ncp = configparser.ConfigParser()\ncp.read_file(open(os.path.expanduser('~/.config/adhoc/config.toml')))\nprint(cp.sections())\n"), "", "python3 t.py", ActionAllow, ""},
	})

	// F5 and F6 in flow workers: the default idiom and eval-based build
	// makefiles must not be denied; what they hide still is.
	fw := filepath.Join(e.home, "src", "app", ".adhoc", "worktrees", "t2")
	mk := func(s string) map[string]string { return map[string]string{"Makefile": s} }
	evalMk := "define R\n$(1):\n\tgo build ./cmd/$(1)\nendef\n$(eval $(call R,app))\ntest:\n\tgo test ./...\ndistclean:\n\trm -rf ~/.cache/app\n"
	v101Check(t, CheckOptions{Protected: set, Flow: true, Unattended: true}, fw, []v101Case{
		{"F5 benign: ifndef default", mk("ifndef BUILD_DIR\nBUILD_DIR = build\nendif\nclean:\n\trm -rf $(BUILD_DIR)\n"), "", "make clean", ActionAllow, ""},
		{"F5 benign: ifeq empty default", mk("ifeq ($(OUT),)\nOUT := out\nendif\nclean:\n\trm -rf $(OUT)\n"), "", "make clean", ActionAllow, ""},
		{"F5 benign: ifeq empty default, reversed", mk("ifeq (,$(strip $(OUT)))\nOUT := out\nendif\nclean:\n\trm -rf $(OUT)\n"), "", "make clean", ActionAllow, ""},
		{"F5 default outside the worktree", mk("ifndef BUILD_DIR\nBUILD_DIR = ~/build\nendif\nclean:\n\trm -rf $(BUILD_DIR)\n"), "", "make clean", ActionDeny, ""},
		{"F5 other variable still unknown", mk("ifndef SAFE\nDIR = ~/data\nendif\nclean:\n\trm -rf $(DIR)\n"), "", "make clean", ActionDeny, ""},
		{"F6 benign: eval build makefile, make test", mk(evalMk), "", "make test", ActionAllow, ""},
		{"F6 eval makefile, make distclean", mk(evalMk), "", "make distclean", ActionDeny, ""},
	})
	v101Check(t, CheckOptions{}, "", []v101Case{
		{"F6 eval adds a prerequisite", mk("$(eval test: wipe)\ntest:\n\tgo test ./...\nwipe:\n\t" + v101Wipe + "\n"), "", "make test", ActionAsk, ""},
		{"F6 eval of a variable", mk("X = test: ; " + v101Wipe + "\n$(eval $(X))\ntest:\n\tgo test ./...\n"), "", "make test", ActionAsk, ""},
		{"F6 eval adds a recipe to the target", mk("define R\ntest:\n\t" + v101Wipe + "\nendef\n$(eval $(R))\ntest:\n\tgo test ./...\n"), "", "make test", ActionAsk, ""},
		{"F6 eval in foreach, not expanded", mk("define T\n$(1): ; " + v101Wipe + "\nendef\n$(foreach p,$(P),$(eval $(call T,$(p))))\ntest:\n\tgo test ./...\n"), "", "make test", ActionAsk, ""},
		{"F5 dangerous default", mk("ifndef CMD\nCMD = zpool destroy tank\nendif\nrun:\n\tssh stor1 $(CMD)\n"), "", "make run", ActionAsk, ""},
		{"F5 default in a nested unknown branch", mk("ifdef WIPE\nifndef CMD\nCMD = zpool destroy tank\nendif\nendif\nCMD ?= zpool list\nrun:\n\tssh stor1 $(CMD)\n"), "", "make run", ActionAsk, ""},
		{"F6 benign: no target named", mk("define R\n$(1):\n\tgo build ./cmd/$(1)\nendef\n$(eval $(call R,app))\ntest:\n\tgo test ./...\n"), "", "make", ActionAllow, ""},
	})
}
