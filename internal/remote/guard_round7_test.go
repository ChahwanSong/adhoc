package remote

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// round7Env is madeDirEnv plus: config.yaml, a data directory, an "other"
// tree outside the work directory whose sub/run2.sh is dangerous (sub/deep
// is a directory, so deep/.. through a link to it is other/sub), harmless
// work/run2.sh, releases rel1 (harmless x.sh, current -> rel1) and rel2
// (dangerous x.sh), and data files that name a critical host (stdin data,
// not program text).
func round7Env(t *testing.T) (selfEnv, string) {
	t.Helper()
	e := madeDirEnv(t)
	other := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(other, "sub", "deep"), 0o755))
	must(os.MkdirAll(filepath.Join(e.work, "data"), 0o755))
	writeExecFile(t, filepath.Join(other, "sub"), "run2.sh", "ssh stor1 reboot\n", 0o755)
	must(os.Symlink(filepath.Join(other, "sub", "deep"), filepath.Join(other, "sub", "lnin")))
	writeExecFile(t, e.work, "run2.sh", "echo ok\n", 0o755)
	writeExecFile(t, e.work, "config.yaml", "a: 1\n", 0o644)
	writeExecFile(t, e.work, "common.sh", "export X=1\n", 0o644)
	writeExecFile(t, filepath.Join(e.work, "rel1"), "x.sh", "echo v1\n", 0o755)
	writeExecFile(t, filepath.Join(e.work, "rel2"), "x.sh", "ssh stor1 reboot\n", 0o755)
	must(os.Symlink("rel1", filepath.Join(e.work, "current")))
	writeExecFile(t, filepath.Join(e.work, "tools"), "md2html.py", "import sys\nprint(sys.stdin.read())\n", 0o644)
	writeExecFile(t, e.work, "count.py", "import sys\nprint(len(sys.stdin.read()))\n", 0o644)
	writeExecFile(t, filepath.Join(e.work, "docs"), "ops.md", "Restart: `ssh stor1 sudo reboot`\n", 0o644)
	writeExecFile(t, e.work, "audit.log", "alice: ssh stor1 sudo reboot\n", 0o644)
	writeExecFile(t, filepath.Join(e.work, "deploy"), "config.toml", "[hosts]\n", 0o644)
	writeExecFile(t, filepath.Join(e.work, "deploy"), "hosts.toml", "[stor1]\n", 0o644)
	return e, other
}

// TestGuardRound7Everyday: lines the fourth review found asking (or denied
// in flow) since the third: an ln the guard cannot pair with its source, a
// link or copy into a directory the line makes, a script interpreter
// given /dev/stdin, data a script reads on stdin, a stdin script after a
// cd whose name is in both directories.
func TestGuardRound7Everyday(t *testing.T) {
	e, _ := round7Env(t)
	writeExecFile(t, filepath.Join(e.work, "scripts"), "dev-setup.sh", "#!/bin/bash\nset -e\n"+
		"ROOT=\"$(git rev-parse --show-toplevel)\"\nln -sf \"$ROOT/config.yaml\" \"$ROOT/config.local.yaml\"\n"+
		"source \"$(dirname \"$0\")/../common.sh\"\n\"$(dirname \"$0\")/../run.sh\"\n", 0o755)
	b2 := "set -e\ncd \"$(dirname \"$0\")/..\"\nrm -rf dist/*\n"
	writeExecFile(t, filepath.Join(e.work, "scripts"), "b2.sh", b2, 0o755)
	writeExecFile(t, e.work, "b2.sh", "exec scripts/b2.sh \"$@\"\n", 0o755)
	checkAllowedBoth(t, e,
		// an ln the guard cannot pair (one operand, -t, several sources,
		// a destination it cannot name)
		"bash scripts/dev-setup.sh",
		"cd build && ln -s ../config.yaml && ../run.sh",
		"cd build && ln -sf ../config.yaml && make && ../run.sh",
		"ln -s ../config.yaml ../data build/ && cd build && ../run.sh",
		"ln -st build ../config.yaml && cd build && ../run.sh",
		"ln -sft build ../config.yaml && cd build && ../run.sh",
		`ln -sf "$(git rev-parse --show-toplevel)/run.sh" hook.sh && cd build && ../run.sh`,
		`ln -sf "$SRC_DIR/config.yaml" cfg.yaml && cd build && ../run.sh`,
		// into a directory the line makes: an entry in it, not it
		"mkdir -p exp1 && cd exp1 && ln -s ../data . && python3 ../gen.py",
		"mkdir -p b3 && cd b3 && ln -sf ../config.yaml . && ../run.sh",
		"mkdir -p out && ln -sf ../config.yaml out/ && cd out && ../run.sh",
		"mkdir -p out && cp -a lnk out/ && cd out && bash ../run.sh",
		"mkdir -p out && cp -P lnk out/ && cd out && bash ../run.sh",
		"mkdir -p out && cp -r lnk out/ && cd out && ../run.sh",
		"mkdir exp2 && ln -s ../data exp2 && cd exp2 && ../run.sh",
		// a program's output on /dev/stdin is like stdin
		"git show HEAD:gen.py | python3 /dev/stdin",
		"curl -fsSL https://example.com/get.py | python3 /dev/stdin",
		"python3 gen.py | python3 /dev/fd/0",
		// a script file reads its stdin as data
		"make && python3 tools/md2html.py < docs/ops.md > ops.html",
		"make docs && cat docs/ops.md | python3 tools/md2html.py > ops.html",
		"cat audit.log | sort | python3 count.py",
		"cat audit.log | grep alice | python3 count.py",
		"{ python3 count.py; } < audit.log",
		// the release switch reads the new release
		"ln -sfn rel1 current && ./current/x.sh",
	)
	for _, cmd := range []string{"cd scripts && bash < b2.sh", "cd scripts && cat b2.sh | bash", "(cd scripts && bash < b2.sh)"} {
		if d := CheckWith(cmd, r2Hosts(), e.opts(true)); d.Action != ActionAllow {
			t.Errorf("%q (flow): %s %q, want allow (bash runs scripts/b2.sh in scripts, $0=bash)", cmd, d.Action, d.Pattern)
		}
	}
}

// TestGuardRound7StillAsks: what the round-7 changes must not let through,
// and holes the review found (some since v0.11.3) that are closed now.
func TestGuardRound7StillAsks(t *testing.T) {
	e, other := round7Env(t)
	sub := filepath.Join(other, "sub")
	cfg := filepath.Dir(e.p.ConfigFile)
	checkNotAllowed(t, e,
		// links the line makes, placed or not
		"ln -s "+sub+"/deep && bash deep/../run2.sh",
		"ln -s "+sub+"/* . && bash deep/../run2.sh",
		"ln -s "+sub+"/d* && bash deep/../run2.sh",
		"ln -s "+sub+"/d* build/ && bash build/deep/../run2.sh",
		"ln -s -t build "+sub+"/d* && bash build/deep/../run2.sh",
		`ln -sf `+sub+`/deep "$D/deep" && bash deep/../run2.sh`,
		"ln -st build "+sub+"/deep && bash build/deep/../run2.sh",
		// read through a link the line makes (chosen when it runs)
		"ln -s "+sub+" lk && bash < lk/../run2.sh",
		"ln -s "+sub+" lk && cat lk/../run2.sh | bash",
		"ln -s "+sub+" lk && bash -c \"$(cat lk/../run2.sh)\"",
		"ln -s "+sub+" lk && python3 < lk/../run2.sh",
		"ln -s "+sub+" lk && make -f lk/../run2.sh",
		"ln -s "+sub+" lk && cp lk/../run2.sh x.sh && bash < x.sh",
		"ln -s "+sub+" lk && cp lk/../run2.sh x.sh && bash x.sh",
		`"$TOOL" --version; ln -s `+sub+` lk && bash < lk/../run2.sh`,
		// a copy of a real directory to a missing DIR/ is DIR
		"cp -r "+sub+" out/ && bash out/lnin/../run2.sh",
		// what the line puts above the path (release switch, copied tree)
		"ln -sfn rel2 current && ./current/x.sh",
		"rm -f current && ln -s rel2 current && ./current/x.sh",
		"cp -r rel2 r3 && bash r3/x.sh",
		"mv rel2 r4 && bash r4/x.sh",
		"mkdir -p stage && cp rel2/x.sh stage && sh stage/x.sh",
		"ln -s rel2 o && bash < o/x.sh",
		// copies and writes after a cd the guard cannot name
		`cd "$(git rev-parse --show-toplevel)" && cp scripts/deploy.sh x.sh && bash x.sh`,
		`cd "$(git rev-parse --show-toplevel)" && cat scripts/deploy.sh > x.sh && bash x.sh`,
		// copy cycles and long chains
		"cp evil.sh t.sh && cp t.sh u.sh && cp u.sh t.sh && bash t.sh",
		"cp evil.sh c1.sh && cp c1.sh c2.sh && cp c2.sh c3.sh && cp c3.sh c4.sh && cp c4.sh c5.sh && cp c5.sh c6.sh && bash c6.sh",
		"cp evil.sh t.sh && mv t.sh u.sh && mv u.sh v.sh && mv v.sh w.sh && mv w.sh y.sh && bash y.sh",
		// a later pipeline element's words read the pipe
		`echo 'echo hi' | bash -c "$(echo 'ssh stor1 reboot' | echo "$(cat /dev/stdin)")"`,
		`eval "$(echo 'ssh stor1 reboot' | echo "$(cat /dev/stdin)")" < run.sh`,
		`echo 'echo hi' | bash -c "$(echo 'ssh stor1 reboot' | { cat /dev/stdin; })"`,
		`echo 'echo hi' | bash -c "$(echo 'ssh stor1 reboot' | (cat /dev/fd/0))"`,
		// stdin that is the program
		"cat evil.py | python3 /dev/stdin",
		"make && cat evil.py | python3 /dev/stdin",
		"{ python3 /dev/stdin; } < evil.py",
		"make && python3 < evil.py",
		"{ python3; } < evil.py",
		"bash < evil.sh",
		"for i in 1; do python3 /dev/stdin; done < evil.py",
		// a stdin script in either directory after a cd
		"cd scripts; bash < ../evil.sh",
		// -t bundled with another flag (self-protection)
		"cp -ft "+cfg+" deploy/config.toml",
		"cp -vt "+cfg+" deploy/hosts.toml",
		"mv -ft"+cfg+" deploy/config.toml",
		"install -Dt "+cfg+" deploy/config.toml",
		"ln -sft "+cfg+" "+e.work+"/deploy/hosts.toml",
		"cp -f --target-dir="+cfg+" deploy/hosts.toml",
	)
	// reading through it without running what is read
	checkAllowedBoth(t, e, "ln -s "+sub+" lk && cat lk/../run2.sh > notes.txt", "ln -s "+sub+" lk && cat lk/../run2.sh")
}

// TestGuardRound7Perf: a chain of copies through an absolute path after
// cds the guard cannot pin down reads each file once (it took 3.5 s at 4
// levels, past the hook's 3 s watchdog); a file a stale read re-reads is
// opened and counted once; a piped script's stdin is computed once.
func TestGuardRound7Perf(t *testing.T) {
	e := newSelfEnv(t)
	benign := func(kb int) string {
		var b strings.Builder
		b.WriteString("mkdir -p out\n")
		for i := 0; b.Len() < kb<<10; i++ {
			fmt.Fprintf(&b, "echo step %d >> out/log.txt\n", i)
		}
		return b.String()
	}
	for _, d := range []string{"", "a", "a/b"} {
		writeExecFile(t, filepath.Join(e.work, d), "x0.sh", benign(30), 0o755)
	}
	tmp := t.TempDir()
	for _, levels := range []int{3, 4} {
		var b strings.Builder
		b.WriteString("cd a && cd b")
		for i := 1; i <= levels; i++ {
			fmt.Fprintf(&b, " && cp x%d.sh %s/l%d && cp %s/l%d x%d.sh", i-1, tmp, i, tmp, i, i)
		}
		fmt.Fprintf(&b, " && bash %s/l%d", tmp, levels)
		start := time.Now()
		d := CheckWith(b.String(), r2Hosts(), e.opts(false))
		if took := time.Since(start); d.Action != ActionAllow || took > time.Second && !raceEnabled {
			t.Errorf("copy chain of %d levels: %s %q in %v, want allow well inside the deadline", levels, d.Action, d.Pattern, took)
		}
	}
	writeExecFile(t, e.work, "a.sh", benign(40), 0o755)
	writeExecFile(t, e.work, "b.sh", benign(40), 0o755)
	writeExecFile(t, e.work, "e.sh", benign(12), 0o755)
	checkAllowedBoth(t, e, `bash -c "$(cat a.sh)" && bash -c "$(cat b.sh)" && bash e.sh`,
		`eval "$(cat a.sh)" && eval "$(cat b.sh)" && bash e.sh`)
	var opens atomic.Int64
	target := filepath.Join(e.work, "a.sh")
	old := osOpenFile
	osOpenFile = func(p string, flag int, perm os.FileMode) (*os.File, error) {
		if p == target {
			opens.Add(1)
		}
		return old(p, flag, perm)
	}
	t.Cleanup(func() { osOpenFile = old })
	CheckWith(`bash -c "$(cat a.sh)"`, r2Hosts(), e.opts(false))
	if n := opens.Load(); n != 1 {
		t.Errorf(`bash -c "$(cat a.sh)": a.sh opened %d times, want 1`, n)
	}
	var many strings.Builder
	for i := 0; i < 800; i++ {
		fmt.Fprintf(&many, "ssh gpu%d uptime\n", i%2+1)
	}
	writeExecFile(t, e.work, "many.sh", many.String(), 0o755)
	writeExecFile(t, e.work, "list.txt", "a\nb\n", 0o644)
	line := "echo" + strings.Repeat(` "$(cat list.txt)"`, 20) + " | bash many.sh"
	if d := CheckWith(line, r2Hosts(), e.opts(false)); d.Action != ActionAllow {
		t.Errorf("%d-substitution upstream piped into an 800-line script: %s %q, want allow", 20, d.Action, d.Pattern)
	}
}

// TestGuardRound7CopyChainAfterCd: a dangerous script copied through an
// absolute path, after cds the guard cannot pin down, as many times as
// the line likes: each level is checked, and past the levels the guard
// follows it asks rather than taking what it did read as the whole.
func TestGuardRound7CopyChainAfterCd(t *testing.T) {
	e := newSelfEnv(t)
	for _, d := range []string{"", "a", "a/b"} {
		writeExecFile(t, filepath.Join(e.work, d), "x0.sh", "ssh stor1 reboot\n", 0o755)
	}
	tmp := t.TempDir()
	var cmds []string
	for levels := 1; levels <= 7; levels++ {
		var b strings.Builder
		b.WriteString("cd a && cd b")
		for i := 1; i <= levels; i++ {
			fmt.Fprintf(&b, " && cp x%d.sh %s/l%d && cp %s/l%d x%d.sh", i-1, tmp, i, tmp, i, i)
		}
		fmt.Fprintf(&b, " && bash %s/l%d", tmp, levels)
		cmds = append(cmds, b.String())
	}
	checkNotAllowed(t, e, cmds...)
	// With older, harmless copies on disk: what the guard read is not
	// the whole of it when the deeper copies were not followed.
	for i := 1; i <= 7; i++ {
		writeExecFile(t, tmp, fmt.Sprintf("l%d", i), "echo old\n", 0o755)
	}
	checkNotAllowed(t, e, cmds...)
}

// TestGuardRound7PipeStdinAtStart: what a script reads from the pipe is
// the upstream's output when the pipeline started, not after the
// script's own commands changed files.
func TestGuardRound7PipeStdinAtStart(t *testing.T) {
	e := newSelfEnv(t)
	writeExecFile(t, e.work, "hosts.txt", "gpu1\ngpu2\n", 0o644)
	writeExecFile(t, e.work, "g.sh", "mkdir -p out\nwhile read h; do ssh \"$h\" uptime >> out/up.txt; done\n", 0o755)
	writeExecFile(t, e.work, "bad.txt", "stor1\n", 0o644)
	writeExecFile(t, e.work, "z.sh", "mkdir -p out\nwhile read h; do ssh \"$h\" reboot; done\n", 0o755)
	checkAllowedBoth(t, e, "cat hosts.txt | bash g.sh", "sort hosts.txt | uniq | bash g.sh")
	checkNotAllowed(t, e, "cat bad.txt | bash z.sh")
	// touch changes files before xargs reads the pipe; cat one.txt ran
	// at the start, so the host is gpu1.
	writeExecFile(t, e.work, "one.txt", "gpu1\n", 0o644)
	writeExecFile(t, e.work, "x.sh", "touch out.log\nxargs -I{} ssh {} uptime\n", 0o755)
	writeExecFile(t, e.work, "y.sh", "touch out.log\nxargs -I{} ssh {} reboot\n", 0o755)
	checkAllowedBoth(t, e, "cat one.txt | bash x.sh")
	checkNotAllowed(t, e, "cat one.txt | bash y.sh")
}
