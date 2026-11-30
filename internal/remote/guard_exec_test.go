package remote

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/config"
)

// Tests for plan v0.10 Task 1 (D1): the guard follows local scripts.

// execHosts: stor1 is a normal storage host, gpu1 a critical one.
func execHosts() []Host {
	return []Host{
		{Name: "stor1", Address: "10.1.0.5", Group: "storage", Type: TypeLinux, Risk: RiskNormal},
		{Name: "gpu1", Address: "10.1.0.11", Group: "gpu", Type: TypeLinux, Risk: RiskCritical},
	}
}

// dangerLine is the line of the original hole: asked for when typed,
// allowed inside a script before v0.10.
const dangerLine = "ssh stor1 'zpool destroy tank'"

type execCase struct {
	cmd     string
	action  string // ActionAsk unless set
	pattern string // substring of Decision.Pattern
	loc     string // substring the reason must contain
}

// checkExec runs the cases with dir as the hook's cwd and asserts that an
// ask never quotes the script content ("tank" only appears in files).
func checkExec(t *testing.T, dir string, unattended bool, cases []execCase) {
	t.Helper()
	for _, c := range cases {
		want := c.action
		if want == "" {
			want = ActionAsk
			if unattended {
				want = ActionDeny
			}
		}
		d := CheckWith(c.cmd, execHosts(), CheckOptions{Cwd: dir, Unattended: unattended})
		if d.Action != want {
			t.Errorf("%q: %s (%s: %s), want %s", c.cmd, d.Action, d.Pattern, d.Reason, want)
			continue
		}
		if c.pattern != "" && !strings.Contains(d.Pattern, c.pattern) {
			t.Errorf("%q: pattern %q, want %q (%s)", c.cmd, d.Pattern, c.pattern, d.Reason)
		}
		if c.loc != "" && !strings.Contains(d.Reason, c.loc) {
			t.Errorf("%q: reason lacks location %q: %s", c.cmd, c.loc, d.Reason)
		}
		if want != ActionAllow && !strings.Contains(c.cmd, "tank") {
			for _, s := range append([]string{d.Reason, d.Host}, d.Findings...) {
				if strings.Contains(s, "tank") {
					t.Errorf("%q quotes the script content: %s", c.cmd, s)
				}
			}
		}
	}
}

// TestGuardFollowsLocalScripts reproduces the v0.9 hole exactly: the line
// that asks when typed was allowed inside fix.sh run via bash, ./, source
// or a wrapper. Now every form asks and names fix.sh:1.
func TestGuardFollowsLocalScripts(t *testing.T) {
	dir := t.TempDir()
	writeExecFile(t, dir, "fix.sh", dangerLine+"\n", 0o755)
	writeExecFile(t, dir, "fixb.sh", "#!/bin/bash\nset -e\n"+dangerLine+"\n", 0o755)

	// The typed line asks (the reference behaviour).
	if d := CheckWith(dangerLine, execHosts(), CheckOptions{Cwd: dir}); d.Action != ActionAsk || d.Pattern != "zpool destroy" {
		t.Fatalf("typed line: %+v", d)
	}
	var cases []execCase
	for _, cmd := range []string{
		`bash fix.sh`, `./fix.sh`, `source fix.sh`, `. fix.sh`, `sh -e fix.sh`, `bash -o pipefail fix.sh`,
		`bash -- fix.sh`, `sudo ./fix.sh`, `env A=1 bash fix.sh`, `nohup ./fix.sh &`, `timeout 10 ./fix.sh`,
		`exec ./fix.sh`, `nice -n 5 bash fix.sh`, `setsid -f ./fix.sh`, `echo fix.sh | xargs bash`,
		`watch -n1 ./fix.sh`, `script -c ./fix.sh`, `flock /tmp/l ./fix.sh`, `stdbuf -oL ./fix.sh`,
		`ionice -c3 ./fix.sh`, `chrt -i 0 ./fix.sh`, `unbuffer ./fix.sh`, filepath.Join(dir, "fix.sh"),
		`/usr/bin/env bash fix.sh`, `dash fix.sh`, `zsh fix.sh`, `ksh fix.sh`,
	} {
		cases = append(cases, execCase{cmd: cmd, pattern: "zpool destroy", loc: "fix.sh:1"})
	}
	cases = append(cases, execCase{cmd: `./fixb.sh`, pattern: "zpool destroy", loc: "fixb.sh:3"})
	checkExec(t, dir, false, cases)

	// Unattended (flow workers, claude -p): deny with the usual prefix.
	for _, cmd := range []string{`bash fix.sh`, `./fix.sh`, `source fix.sh`} {
		d := CheckWith(cmd, execHosts(), CheckOptions{Cwd: dir, Unattended: true})
		if d.Action != ActionDeny || !strings.HasPrefix(d.Reason, "adhoc guard: unattended session, so not run:") {
			t.Errorf("unattended %q: %+v", cmd, d)
		}
	}
	// The original vim form.
	checkExec(t, dir, false, []execCase{{cmd: `vim -c '!ssh stor1 zpool destroy tank'`, pattern: "zpool destroy"}})
}

func writeExecFile(t *testing.T, dir, name, content string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestGuardScriptAdversarial: quoting, relative paths, cd, symlinks,
// nesting, cycles, padding and budget tricks, interpreters.
func TestGuardScriptAdversarial(t *testing.T) {
	dir := t.TempDir()
	writeExecFile(t, dir, "fix.sh", dangerLine+"\n", 0o755)
	writeExecFile(t, dir, "f ix.sh", dangerLine+"\n", 0o755)
	writeExecFile(t, dir, "scripts/fix.sh", "echo start\n"+dangerLine+"\n", 0o755)
	writeExecFile(t, dir, "d/fix.sh", dangerLine+"\n", 0o755)
	if err := os.Symlink("fix.sh", filepath.Join(dir, "link.sh")); err != nil {
		t.Fatal(err)
	}
	// Nested three deep: a.sh:2 runs b.sh, whose line 1 runs c.sh, whose
	// line 3 holds the danger.
	writeExecFile(t, dir, "a.sh", "echo a\nbash b.sh\n", 0o755)
	writeExecFile(t, dir, "b.sh", "./c.sh\n", 0o755)
	writeExecFile(t, dir, "c.sh", "echo c\necho c\n"+dangerLine+"\n", 0o755)
	// Four deep: the fourth file gets the text scan.
	writeExecFile(t, dir, "d1.sh", "bash d2.sh\n", 0o755)
	writeExecFile(t, dir, "d2.sh", "bash d3.sh\n", 0o755)
	writeExecFile(t, dir, "d3.sh", "bash d4.sh\n", 0o755)
	writeExecFile(t, dir, "d4.sh", "echo x\n"+dangerLine+"\n", 0o755)
	// Cycles: harmless and dangerous.
	writeExecFile(t, dir, "cy1.sh", "source cy2.sh\n", 0o755)
	writeExecFile(t, dir, "cy2.sh", "echo hi\nsource cy1.sh\n", 0o755)
	writeExecFile(t, dir, "cz1.sh", "source cz2.sh\n", 0o755)
	writeExecFile(t, dir, "cz2.sh", "source cz1.sh\n"+dangerLine+"\n", 0o755)
	// Padding past 64 KiB: text scan.
	writeExecFile(t, dir, "big.sh", strings.Repeat("# padding line\n", 70<<10/15)+dangerLine+"\n", 0o755)
	// Three nested 60 KiB scripts exhaust the local byte budget.
	pad := strings.Repeat("echo "+strings.Repeat("p", 200)+"\n", 60<<10/206)
	writeExecFile(t, dir, "n1.sh", pad+"bash n2.sh\n", 0o755)
	writeExecFile(t, dir, "n2.sh", pad+"bash n3.sh\n", 0o755)
	writeExecFile(t, dir, "n3.sh", pad+"echo harmless\n", 0o755)
	// 17,000 harmless commands before the danger (step budget), and before
	// running another script that holds it.
	writeExecFile(t, dir, "steps.sh", strings.Repeat(":\n", 17000)+dangerLine+"\n", 0o755)
	writeExecFile(t, dir, "steps2.sh", strings.Repeat(":\n", 17000)+"bash fix.sh\n", 0o755)
	// Interpreters.
	writeExecFile(t, dir, "fix.py", "import subprocess\n\nsubprocess.run([\"ssh\", \"stor1\", \"zpool destroy tank\"])\n", 0o644)
	writeExecFile(t, dir, "envpy", "#!/usr/bin/env python3\nimport os\nos.system(\"ssh stor1 'zpool destroy tank'\")\n", 0o755)
	writeExecFile(t, dir, "para.py", "import paramiko\nc = paramiko.SSHClient()\nc.connect('gpu1')\nc.exec_command('uptime')\n", 0o644)
	writeExecFile(t, dir, "split.py", "cmd = 'zpool destroy tank'\nimport subprocess\nsubprocess.run(['ssh', 'stor1', cmd])\n", 0o644)
	writeExecFile(t, dir, "envS", "#!/usr/bin/env -S bash -e\necho x\n"+dangerLine+"\n", 0o755)

	checkExec(t, dir, false, []execCase{
		{cmd: `"./fix.sh"`, pattern: "zpool destroy", loc: "fix.sh:1"},
		{cmd: `'./fix.sh'`, pattern: "zpool destroy"},
		{cmd: `./"fix.sh"`, pattern: "zpool destroy"},
		{cmd: `bash ./f\ ix.sh`, pattern: "zpool destroy"},
		{cmd: `scripts/fix.sh`, pattern: "zpool destroy", loc: "fix.sh:2"},
		{cmd: `cd scripts && ./fix.sh`, pattern: "zpool destroy"},
		{cmd: `{ cd scripts; }; ./fix.sh`, pattern: "zpool destroy"},
		{cmd: `cd d && ../d/fix.sh`, pattern: "zpool destroy"},
		{cmd: `./link.sh`, pattern: "zpool destroy"},
		{cmd: `bash a.sh`, pattern: "zpool destroy", loc: "a.sh:2 → b.sh:1 → c.sh:3"},
		{cmd: `bash d1.sh`, pattern: "zpool destroy", loc: "d4.sh:2"},
		{cmd: `bash cy1.sh`, action: ActionAllow},
		{cmd: `bash cz1.sh`, pattern: "zpool destroy"},
		{cmd: `bash big.sh`, pattern: "zpool destroy", loc: "big.sh:"},
		{cmd: `bash n1.sh`, pattern: PatternTooComplex},
		{cmd: `bash steps.sh`, pattern: "zpool destroy", loc: "steps.sh:17001"},
		{cmd: `bash steps2.sh`, pattern: PatternTooComplex},
		{cmd: "printf 'ssh stor1 zpool destroy tank\\n' > f.sh; bash f.sh", pattern: "zpool destroy"},
		{cmd: `python3 fix.py`, pattern: "zpool destroy", loc: "fix.py:3"},
		{cmd: `python3 -u fix.py arg`, pattern: "zpool destroy", loc: "fix.py:3"},
		{cmd: `./envpy`, pattern: "zpool destroy", loc: "envpy:3"},
		{cmd: `python3 para.py`, pattern: PatternOpaque, loc: "para.py:"},
		{cmd: `python3 split.py`, pattern: "zpool destroy", loc: "split.py:1"},
		{cmd: `./envS`, pattern: "zpool destroy", loc: "envS:3"},
		{cmd: `cp fix.sh run.sh && bash run.sh`, pattern: "zpool destroy"},
		{cmd: `cp fix.sh scripts/ && scripts/fix.sh`, pattern: "zpool destroy"},
		{cmd: `ln -s fix.sh l2.sh; ./l2.sh`, pattern: "zpool destroy"},
		{cmd: `install -m755 fix.sh run2.sh && ./run2.sh`, pattern: "zpool destroy"},
		{cmd: `bash <(cat fix.sh)`, pattern: "zpool destroy"},
		{cmd: `source <(cat fix.sh)`, pattern: "zpool destroy"},
		{cmd: `"$SHELL" fix.sh`, pattern: "zpool destroy"},
		{cmd: `bash <(cat cy2.sh)`, action: ActionAllow},
	})
	// (cd scripts); ./fix.sh with a harmless ./fix.sh: the subshell's cd
	// adds scripts/ as a candidate, which can only add a prompt.
	dir2 := t.TempDir()
	writeExecFile(t, dir2, "fix.sh", "echo harmless\n", 0o755)
	writeExecFile(t, dir2, "scripts/fix.sh", dangerLine+"\n", 0o755)
	checkExec(t, dir2, false, []execCase{
		{cmd: `(cd scripts); ./fix.sh`, pattern: "zpool destroy"},
		{cmd: `./fix.sh`, action: ActionAllow},
	})
	// A wrapper script named after a remote tool is followed and still
	// counts as that tool (its "$@" hides the remote command).
	writeExecFile(t, dir2, "bin/ssh", "#!/bin/sh\nexec /usr/bin/ssh \"$@\"\n", 0o755)
	checkExec(t, dir2, false, []execCase{
		{cmd: `bin/ssh stor1 'zpool destroy tank'`, pattern: "zpool destroy"},
		{cmd: `bin/ssh stor1 'zpool status'`, action: ActionAllow},
	})
}

// TestGuardScriptFunctions: a function a followed script defines runs only
// when called (source ~/.bashrc stays quiet); the typed command line keeps
// analysing function bodies as if they ran.
func TestGuardScriptFunctions(t *testing.T) {
	dir := t.TempDir()
	writeExecFile(t, dir, "rc.sh", "export X=1\nwipe() {\n  "+dangerLine+"\n}\nfunction loop { loop; }\nalias s='ssh stor1'\n", 0o644)
	writeExecFile(t, dir, "calls.sh", "source rc.sh\necho start\nwipe\n", 0o755)
	checkExec(t, dir, false, []execCase{
		{cmd: `source rc.sh`, action: ActionAllow},
		{cmd: `source rc.sh && make`, action: ActionAllow},
		{cmd: `source rc.sh && wipe`, pattern: "zpool destroy", loc: "rc.sh"},
		{cmd: `bash calls.sh`, pattern: "zpool destroy", loc: "calls.sh:3"},
		{cmd: `source rc.sh; loop`, action: ActionAllow},
		{cmd: `wipe() { ` + dangerLine + `; }`, pattern: "zpool destroy"},
	})
}

// TestGuardScriptUnreadablePolicy: files the guard cannot read keep the
// policy for programs it cannot read, and never block or loop.
func TestGuardScriptUnreadablePolicy(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "fifo.sh"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/dev/zero", filepath.Join(dir, "zero.sh")); err != nil {
		t.Fatal(err)
	}
	writeExecFile(t, dir, "huge.sh", strings.Repeat("echo padding padding\n", (2<<20)/21+1)+dangerLine+"\n", 0o755)
	writeExecFile(t, dir, "elf", "\x7fELF\x02\x01\x01"+dangerLine+"\n", 0o755)
	writeExecFile(t, dir, "nul.sh", "echo\x00"+dangerLine+"\n", 0o755)
	writeExecFile(t, dir, "locked.sh", dangerLine+"\n", 0o000)
	writeExecFile(t, dir, "fix.sh", dangerLine+"\n", 0o755)

	start := time.Now()
	checkExec(t, dir, false, []execCase{
		{cmd: `bash missing.sh`, action: ActionAllow},
		{cmd: `./missing.sh`, action: ActionAllow},
		{cmd: `source missing.sh`, action: ActionAllow},
		{cmd: `bash fifo.sh`, action: ActionAllow},
		{cmd: `./fifo.sh`, action: ActionAllow},
		{cmd: `bash zero.sh`, action: ActionAllow},
		{cmd: `bash huge.sh`, action: ActionAllow},
		{cmd: `bash huge.sh; ssh stor1 'zpool destroy tank'`, pattern: "zpool destroy"},
		{cmd: `bash huge.sh # ssh stor1 'zpool destroy tank'`, pattern: "zpool destroy"},
		{cmd: `./elf`, action: ActionAllow},
		{cmd: `bash elf`, action: ActionAllow},
		{cmd: `./nul.sh`, action: ActionAllow},
		// After a cd the guard cannot follow, the directories it knows stay
		// candidates (v0.10 review): a dangerous ./fix.sh there asks.
		{cmd: `cd "$D" && ./fix.sh`, pattern: "zpool destroy"},
		{cmd: `cd "$D" && ./missing.sh`, action: ActionAllow},
	})
	if os.Geteuid() != 0 {
		checkExec(t, dir, false, []execCase{{cmd: `bash locked.sh`, action: ActionAllow}})
	}
	if el := time.Since(start); el > 2*time.Second {
		t.Errorf("unreadable policy cases took %s", el)
	}
	// A FIFO never blocks: one check returns at once.
	start = time.Now()
	CheckWith(`./fifo.sh; source fifo.sh; bash fifo.sh`, execHosts(), CheckOptions{Cwd: dir})
	if el := time.Since(start); el > 100*time.Millisecond {
		t.Errorf("FIFO check took %s", el)
	}
	// A binary the guard declines to parse keeps the rules for its name.
	if d := CheckWith(`/usr/bin/env ssh stor1 'zpool destroy tank'`, execHosts(), CheckOptions{Cwd: dir}); d.Action != ActionAsk {
		t.Errorf("/usr/bin/env ssh: %+v", d)
	}
}

// TestGuardLocalNoFalseAsk: ordinary commands stay silent.
func TestGuardLocalNoFalseAsk(t *testing.T) {
	dir := t.TempDir()
	writeExecFile(t, dir, "configure", "#!/bin/sh\nrm -rf conftest*\necho checking\n", 0o755)
	writeExecFile(t, dir, "build/tool", "#!/bin/sh\necho tool \"$@\"\n", 0o755)
	writeExecFile(t, dir, "tool.py", "import os\nprint(os.getcwd())\n", 0o644)
	writeExecFile(t, dir, "deploy.sh", "rsync -a build/ stor1:/srv/app/\nssh stor1 systemctl status app\n", 0o755)
	writeExecFile(t, dir, "Makefile", "all:\n\techo hi\n", 0o644)
	var cases []execCase
	for _, cmd := range []string{
		`./configure`, `./configure && make`, `make`, `./build/tool --flag`, `bash -c 'echo hi'`,
		`python3 tool.py`, `vim -c wq f`, `vim +10 f`, `tmux send-keys -t work 'make test' Enter`,
		`tmux send-keys -t ssh-gpu1 ls Enter`, `./deploy.sh`, `source ~/.bashrc-missing`,
		`. ./missing-env.sh`, `/usr/bin/git status`, `/bin/ls -la`, `bash -n deploy.sh`,
	} {
		cases = append(cases, execCase{cmd: cmd, action: ActionAllow})
	}
	checkExec(t, dir, false, cases)
}

// TestGuardExecWrappersRegression: the wrappers D1 lists were already
// unwrapped; they stay so for typed commands.
func TestGuardExecWrappersRegression(t *testing.T) {
	var cases []guardCase
	for _, cmd := range []string{
		`watch -n1 "ssh gpu1 reboot"`, `script -c "ssh gpu1 reboot" /dev/null`, `flock /tmp/l ssh gpu1 reboot`,
		`flock -c "ssh gpu1 reboot" /tmp/l`, `setsid ssh gpu1 reboot`, `stdbuf -oL ssh gpu1 reboot`,
		`ionice -c3 ssh gpu1 reboot`, `chrt -i 0 ssh gpu1 reboot`, `unbuffer ssh gpu1 reboot`,
	} {
		cases = append(cases, guardCase{cmd: cmd, pattern: "reboot"})
	}
	runGuardCases(t, guardHosts(), config.Guard{}, false, cases)
}

func TestParseShebang(t *testing.T) {
	cases := map[string]string{
		"#!/bin/bash -e":                   "/bin/bash",
		"#! /bin/sh":                       "/bin/sh",
		"#!/usr/bin/env python3":           "python3",
		"#!/usr/bin/env -S bash -e":        "bash",
		"#!/usr/bin/env -Sbash":            "bash",
		"#!/usr/bin/env -i A=1 perl -w":    "perl",
		"#!/usr/bin/env -u X node":         "node",
		"#!":                               "",
		"#!/usr/bin/env":                   "",
		"#!/usr/bin/python3.12\nimport os": "/usr/bin/python3.12",
	}
	for line, want := range cases {
		if got, _ := parseShebang(line); got != want {
			t.Errorf("parseShebang(%q) = %q, want %q", line, got, want)
		}
	}
	kinds := map[string]scriptKind{
		"#!/bin/bash\nx":          scriptShell,
		"#!/usr/bin/env zsh\n":    scriptShell,
		"#!/usr/bin/python3\n":    scriptInterp,
		"#!/usr/bin/env -S perl ": scriptInterp,
		"echo hi\n":               scriptShell,
		"\x7fELF...":              scriptBinary,
		"a\x00b":                  scriptShell, // NUL bytes alone do not make a binary: shells still run it
	}
	for text, want := range kinds {
		if got := classifyScript(text); got != want {
			t.Errorf("classifyScript(%q) = %d, want %d", text, got, want)
		}
	}
}

func TestInterpScriptArg(t *testing.T) {
	words := func(s string) []eword {
		var out []eword
		for _, f := range strings.Fields(s) {
			out = append(out, eword{text: f})
		}
		return out
	}
	cases := []struct {
		name, args string
		want       int
	}{
		{"python3", "fix.py a b", 0},
		{"python3", "-u fix.py", 1},
		{"python3", "-W ignore fix.py", 2},
		{"python3", "-uW ignore fix.py", 2},
		{"python3", "-c code", -1},
		{"python3", "-uc code", -1},
		{"python3", "-m pip install x", -1},
		{"python3", "-", -1},
		{"python3", "", -1},
		{"python3.12", "-B x.py", 1},
		{"perl", "-e code", -1},
		{"perl", "-pi.bak -e s/a/b/ f", -1},
		{"perl", "-w x.pl", 1},
		{"perl", "-I lib x.pl", 2},
		{"ruby", "-e code", -1},
		{"ruby", "-r json x.rb", 2},
		{"node", "-e code", -1},
		{"node", "--require x app.js", 2},
		{"php", "-f x.php", 1},
		{"php", "-r code", -1},
		{"lua", "-e x=1 s.lua", 2},
		{"python3", "-- -weird.py", 1},
	}
	for _, c := range cases {
		if got := interpScriptArg(c.name, words(c.args)); got != c.want {
			t.Errorf("interpScriptArg(%s %s) = %d, want %d", c.name, c.args, got, c.want)
		}
	}
}

// BenchmarkGuardLocalScript: a 64 KiB local script with about 2,000
// commands.
func BenchmarkGuardLocalScript(b *testing.B) {
	dir := b.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "s.sh"), []byte(bigScript()), 0o755); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		CheckWith(`bash s.sh`, execHosts(), CheckOptions{Cwd: dir})
	}
}

// bigScript is about 64 KiB of ordinary shell, with ssh in it.
func bigScript() string {
	var s strings.Builder
	for i := 0; s.Len() < maxLocalScript-200; i++ {
		switch i % 4 {
		case 0:
			fmt.Fprintf(&s, "echo step %d >> /tmp/log.txt\n", i)
		case 1:
			fmt.Fprintf(&s, "if [ -f x%d ]; then cp x%d y%d; fi\n", i, i, i)
		case 2:
			fmt.Fprintf(&s, "ssh stor1 df -h /data%d\n", i)
		default:
			fmt.Fprintf(&s, "for f in a b; do grep -c x \"$f\"; done\n")
		}
	}
	return s.String()
}

// TestGuardLocalScriptBudget: a 64 KiB, 2,000-command script finishes well
// inside guardDeadline, and the ordinary-command p95 stays within budget
// with script following in place.
func TestGuardLocalScriptBudget(t *testing.T) {
	dir := t.TempDir()
	writeExecFile(t, dir, "s.sh", bigScript(), 0o755)
	start := time.Now()
	d := CheckWith(`bash s.sh`, execHosts(), CheckOptions{Cwd: dir})
	if el := time.Since(start); el > guardDeadline/2 {
		t.Errorf("64 KiB script took %s", el)
	}
	if d.Action != ActionAllow {
		t.Errorf("64 KiB script: %+v", d)
	}
}

// TestGuardLocalP95 keeps the p95 of ordinary commands (with a cwd, so
// local paths are looked at) within the hook's budget.
func TestGuardLocalP95(t *testing.T) {
	dir := t.TempDir()
	writeExecFile(t, dir, "build.sh", "#!/bin/sh\nset -e\ngo build ./...\ngo test ./...\n", 0o755)
	hosts := execHosts()
	for i := 0; i < 300; i++ {
		hosts = append(hosts, Host{Name: fmt.Sprintf("node%03d", i), Group: "gpu", Type: TypeLinux, Risk: RiskNormal})
	}
	cmds := []string{
		`go test ./... 2>&1 | tail -20`, `./build.sh`, `bash build.sh && echo ok`, `ls -la && git status`,
		`ssh stor1 'df -h'`, `make -j8 > /tmp/build.log`, `python3 -c 'print(1)'`, `vim -c wq notes.md`,
		`tmux send-keys -t work 'make test' Enter`, `cd sub && ./build.sh`,
	}
	var times []time.Duration
	for i := 0; i < 30; i++ {
		for _, c := range cmds {
			start := time.Now()
			CheckWith(c, hosts, CheckOptions{Cwd: dir})
			times = append(times, time.Since(start))
		}
	}
	sort.Slice(times, func(i, j int) bool { return times[i] < times[j] })
	p95 := times[len(times)*95/100]
	t.Logf("p95 = %s over %d checks (max %s)", p95, len(times), times[len(times)-1])
	limit := 20 * time.Millisecond
	if raceEnabled {
		limit *= 10
	}
	if p95 > limit {
		t.Errorf("p95 = %s, want < %s", p95, limit)
	}
}
