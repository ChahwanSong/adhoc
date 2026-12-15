package remote

import (
	"os"
	"path/filepath"
	"testing"
)

// dotDotEnv is a work directory with a plain subdirectory (scripts), a
// symlink lk to a directory elsewhere (other/sub), and scripts that run
// ssh stor1 reboot (stor1 is critical in r2Hosts) in other/ and in the
// work directory's parent.
type dotDotEnv struct {
	selfEnv
	parent, other string
}

func newDotDotEnv(t *testing.T) dotDotEnv {
	t.Helper()
	e := newSelfEnv(t)
	other := filepath.Join(t.TempDir(), "other")
	for _, d := range []string{filepath.Join(other, "sub"), filepath.Join(e.work, "scripts")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(other, "sub"), filepath.Join(e.work, "lk")); err != nil {
		t.Fatal(err)
	}
	writeExecFile(t, e.work, "evilw.sh", "ssh stor1 reboot\n", 0o755)
	writeExecFile(t, e.work, "okw.sh", "echo ok\n", 0o755)
	return dotDotEnv{selfEnv: e, parent: filepath.Dir(e.work), other: other}
}

// checkNotAllowed and checkAllowed run each command attended and in a flow
// worker.
func checkNotAllowed(t *testing.T, e selfEnv, cmds ...string) {
	t.Helper()
	for _, flow := range []bool{false, true} {
		for _, cmd := range cmds {
			if d := CheckWith(cmd, r2Hosts(), e.opts(flow)); d.Action == ActionAllow {
				t.Errorf("%q (flow %v): allowed", cmd, flow)
			}
		}
	}
}

func checkAllowed(t *testing.T, e selfEnv, cmds ...string) {
	t.Helper()
	for _, cmd := range cmds {
		if d := CheckWith(cmd, r2Hosts(), e.opts(false)); d.Action != ActionAllow {
			t.Errorf("%q: %s %q (%s), want allow", cmd, d.Action, d.Pattern, d.Reason)
		}
	}
}

// TestGuardWrittenThroughDotDot: a script the line writes or copies and
// then runs is the line's text wherever a ".." is spelled, and only when
// the two spellings are the same file as the kernel resolves them.
func TestGuardWrittenThroughDotDot(t *testing.T) {
	e := newDotDotEnv(t)
	p := e.parent
	heredoc := "<<'EOF'\nssh stor1 reboot\nEOF\n"
	checkNotAllowed(t, e.selfEnv,
		"cat > ../x1.sh "+heredoc+"bash ../x1.sh",
		"cat > ../x2.sh "+heredoc+"source ../x2.sh",
		"cat > ../x3.sh "+heredoc+"chmod +x ../x3.sh && ../x3.sh",
		"tee ../x4.sh "+heredoc+"bash ../x4.sh",
		"echo 'ssh stor1 reboot' > ../x5.sh; bash ../x5.sh",
		"printf 'ssh stor1 reboot\\n' > ../x6.sh && sh ../x6.sh",
		"cat > x7.sh "+heredoc+"bash scripts/../x7.sh",
		"cat > "+p+"/x8.sh "+heredoc+"bash ../x8.sh",
		"cp evilw.sh x9.sh && bash scripts/../x9.sh",
		"cp evilw.sh scripts/../x10.sh && bash x10.sh",
		"cp evilw.sh ../x11.sh && bash "+p+"/x11.sh",
		"cat > lk/../x12.sh "+heredoc+"bash lk/../x12.sh",
		// The last copy wins, whatever its spelling.
		"cp okw.sh ../x13.sh && cp evilw.sh "+p+"/x13.sh && bash ../x13.sh",
		"cp okw.sh scripts/../x14.sh && cp evilw.sh x14.sh && bash scripts/../x14.sh",
		// A decoy written through lk/.. lands in other/, not here.
		"echo 'echo hi' > lk/../evilw.sh && bash evilw.sh",
	)
	// A stale script on disk is not what runs: the line rewrites it.
	writeExecFile(t, p, "y.sh", "ssh stor1 reboot\n", 0o755)
	checkAllowed(t, e.selfEnv,
		"cat > ../y.sh <<'EOF'\necho fixed\nEOF\nbash ../y.sh",
		"printf 'echo fixed\\n' > ../y.sh && bash ../y.sh",
		"cp okw.sh ../y.sh && bash "+p+"/y.sh",
		"cat > "+p+"/y.sh <<'EOF'\necho fixed\nEOF\nbash ../y.sh",
	)
}

// TestGuardDotDotReaders: every way a command reads or runs a file through
// a ".." after a symlink goes where the kernel goes (lk/.. is other/, not
// the work directory); cd, which the shell cleans first, does not.
func TestGuardDotDotReaders(t *testing.T) {
	e := newDotDotEnv(t)
	writeExecFile(t, e.other, "evil.sh", "ssh stor1 reboot\n", 0o755)
	writeExecFile(t, e.other, "Makefile", "all:\n\tssh stor1 reboot\n", 0o644)
	writeExecFile(t, e.work, "evil.sh", "echo hi\n", 0o755)
	writeExecFile(t, filepath.Join(e.work, "scripts"), "evils.sh", "ssh stor1 reboot\n", 0o755)
	cfgDir := filepath.Dir(e.p.ConfigFile)
	if err := os.MkdirAll(filepath.Join(cfgDir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(cfgDir, "sub"), filepath.Join(e.work, "lcsub")); err != nil {
		t.Fatal(err)
	}
	checkNotAllowed(t, e.selfEnv,
		"bash < lk/../evil.sh",
		"bash < "+e.work+"/lk/../evil.sh",
		"cat lk/../evil.sh | bash",
		"ssh stor1 bash < lk/../evil.sh",
		"make -C lk/..",
		"cd lk && bash < ../evil.sh", // the kernel's lk/.. is other/
		"cd lk && cat ../evil.sh | sh",
		"cd scripts && bash < evils.sh", // after a cd, stdin is read where a script would be
		"cd scripts; cat evils.sh | bash",
		"env -C lk/.. bash evil.sh",
		"cd -P lcsub/.. && echo x > config.toml",
		"cd -LP lcsub/.. && echo x > config.toml",
	)
	checkAllowed(t, e.selfEnv,
		"cd lk/.. && bash evil.sh", // cd -L: the shell's lk/.. is the work directory
		"bash < evil.sh",
		"cd lcsub/.. && echo x > config.toml",
	)
}

// TestGuardDotDotMadeOnLine: a ".." after a part the line makes: when the
// line may make it a symlink (ln -s), where ".." leads is unknown, so a
// write is matched by its literal tail and a script asks; when it makes
// it as a directory (mkdir -p), ".." steps back from it, and symlinks
// after it are still followed.
func TestGuardDotDotMadeOnLine(t *testing.T) {
	e := newDotDotEnv(t)
	cfg := e.p.ConfigFile
	cfgSub := filepath.Join(filepath.Dir(cfg), "sub")
	if err := os.MkdirAll(cfgSub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(cfgSub, filepath.Join(e.work, "lcsub")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(cfgSub, filepath.Join(e.other, "tocfg")); err != nil {
		t.Fatal(err)
	}
	writeExecFile(t, e.other, "evil.sh", "ssh stor1 reboot\n", 0o755)
	checkNotAllowed(t, e.selfEnv,
		"mkdir nd && echo x > nd/../lk/../tocfg/../config.toml", // lk/.. is other, other/tocfg/.. the config dir
		"ln -s "+e.parent+" lk2 && echo x > lk2/.."+cfg,
		"ln -s "+e.parent+" lk2 && bash lk2/.."+e.other+"/evil.sh",
		"mkdir -p lcsub/../nd && echo x > lcsub/../nd/../config.toml",
		"mkdir nd && echo x > nd/../lcsub/../config.toml",
		"mkdir -p lk/../nd && bash lk/../nd/../evil.sh", // lk/.. is other
		"mkdir -p out && cd out && bash ../evilw.sh",
	)
	checkAllowed(t, e.selfEnv,
		"mkdir -p out && cd out && bash ../okw.sh",
		"mkdir -p out && cd out && ../okw.sh",
		"make && echo x > build/../out.txt",
		"ln -s "+e.parent+" lk2 && echo x > lk2/../out.txt",
	)
}

// TestGuardDanglingLinkWrite: writing through a dangling symlink creates
// its target (the kernel follows it on O_CREAT): a guard input that does
// not exist yet (an ssh Include pattern's file) is protected through it.
func TestGuardDanglingLinkWrite(t *testing.T) {
	e := newSelfEnv(t)
	inc := filepath.Join(e.sshDir, "config.d")
	if err := os.MkdirAll(inc, 0o700); err != nil {
		t.Fatal(err)
	}
	for l, to := range map[string]string{
		"dl":    filepath.Join(inc, "zz.conf"),
		"chain": "dl",
		"rdl":   "../../.ssh/config.d/zz2.conf", // the work dir is ~/src/app
		"hdl":   filepath.Join(e.work, "new.txt"),
	} {
		if err := os.Symlink(to, filepath.Join(e.work, l)); err != nil {
			t.Fatal(err)
		}
	}
	checkNotAllowed(t, e, "echo 'Host *' > dl", "echo 'Host *' | tee dl", "echo x > chain", "echo x >> rdl")
	checkAllowed(t, e, "echo x > hdl")
}

// madeDirEnv is a work directory with harmless and dangerous scripts and
// no out/, build2/ or newd/: directories the lines below make.
func madeDirEnv(t *testing.T) selfEnv {
	t.Helper()
	e := newSelfEnv(t)
	ok := "echo ok\n"
	for _, f := range []string{"run.sh", "build.sh", "setup.sh", "configure"} {
		writeExecFile(t, e.work, f, ok, 0o755)
	}
	writeExecFile(t, e.work, "gen.py", "print('ok')\n", 0o644)
	writeExecFile(t, e.work, "build.js", "console.log('ok')\n", 0o644)
	writeExecFile(t, e.work, "hosts.toml.example", "# example\n", 0o644)
	writeExecFile(t, e.work, "evil.sh", "ssh stor1 reboot\n", 0o755)
	writeExecFile(t, e.work, "evil.py", "import os\nos.system('ssh stor1 reboot')\n", 0o644)
	writeExecFile(t, e.work, "evil.vim", ":!ssh stor1 reboot\n", 0o644)
	writeExecFile(t, e.work, "Makefile.evil", "all:\n\tssh stor1 reboot\n", 0o644)
	writeExecFile(t, filepath.Join(e.work, "scripts"), "deploy.sh", "ssh stor1 reboot\n", 0o755)
	if err := os.Symlink(filepath.Join(e.work, "scripts"), filepath.Join(e.work, "lnk")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(e.work, "build"), filepath.Join(e.work, "scripts", "sub")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(e.work, "build"), 0o755); err != nil {
		t.Fatal(err)
	}
	return e
}

// checkAllowedBoth is checkAllowed for attended and flow checks.
func checkAllowedBoth(t *testing.T, e selfEnv, cmds ...string) {
	t.Helper()
	for _, flow := range []bool{false, true} {
		for _, cmd := range cmds {
			if d := CheckWith(cmd, r2Hosts(), e.opts(flow)); d.Action != ActionAllow {
				t.Errorf("%q (flow %v): %s %q (%s), want allow", cmd, flow, d.Action, d.Pattern, d.Reason)
			}
		}
	}
}

// TestGuardMadeDirEveryday: a ".." after a directory the line makes is
// where mkdir puts it; only a link the line itself makes there (ln -s, a
// copy of a link, a link maker the guard cannot place) leaves it unknown.
// A link maker that runs later, or is the command itself, does not.
func TestGuardMadeDirEveryday(t *testing.T) {
	e := madeDirEnv(t)
	checkAllowedBoth(t, e,
		"mkdir -p out && cd out && python3 ../gen.py",
		"mkdir -p gen && cd gen && python3 ../gen.py > out.json",
		"mkdir -p dist && cd dist && node ../build.js",
		"mkdir -p out && cd out && ../run.sh && cp result.txt ../",
		"mkdir -p out && cd out && bash ../run.sh; ln -sf out latest",
		"mkdir -p out && cd out && bash ../run.sh && mv report.xml ../reports/",
		"mkdir -p build2 && cd build2 && ../configure --prefix=$HOME/.local && make -j8 && cp app ~/.local/bin/",
		"mkdir -p out && cd out && tar xzf ../dist/app.tgz && ../run.sh",
		"tar xzf pkg.tgz && cd pkg && ../build.sh",
		"cp -r scripts newdir && cd newdir && bash ../setup.sh",
		"mkdir -p out && cd out && cp ../hosts.toml.example ../hosts.toml",
		"mkdir -p out && echo 'ssh stor1 uptime' > out/../g.sh && bash g.sh",
		"mkdir -p out && cat > out/../gen.sh <<'EOF'\nssh stor1 'zpool status'\nEOF\nbash gen.sh",
		"mkdir -p out && cd out && bash < ../run.sh",
		"mkdir -p newd && cd newd && cp ../README.md . && bash ../run.sh",
	)
	cfg := filepath.Dir(e.p.ConfigFile)
	checkNotAllowed(t, e,
		"mkdir -p out && cd out && python3 ../evil.py",
		"mkdir -p out && cd out && bash ../evil.sh && cp log ..",
		// every reader of the file the kernel opens
		"mkdir -p out && bash < out/../evil.sh",
		"mkdir -p out && cat out/../evil.sh | bash",
		"mkdir -p out && sh < out/../evil.sh",
		"mkdir -p out && make -f out/../Makefile.evil",
		"mkdir -p out && cd out && vim -S ../evil.vim",
		`mkdir -p out && bash -c "$(cat out/../evil.sh)"`,
		"mkdir -p out && cp evil.sh out/../x.sh && bash x.sh",
		"mkdir -p out && mv evil.sh out/../y.sh && bash y.sh",
		"mkdir -p newd && cd newd && bash < ../scripts/deploy.sh",
		"mkdir -p newd && cd newd && cat ../scripts/deploy.sh | bash",
		"mkdir -p newd && cd newd && cp ../README.md . && bash < ../scripts/deploy.sh",
		// a link the line makes, in any order it runs before the open
		"ln -sfn "+cfg+" cur && echo x > cur/../hosts.toml",
		`echo "Host x$(ln -s `+cfg+`/sub lk)" > lk/../hosts.toml`,
		"X=$(ln -s "+cfg+"/sub lk) cp evil.sh lk/../hosts.toml",
		"{ sleep 1; cp evil.sh lk/../hosts.toml; } & ln -s "+cfg+"/sub lk",
		`python3 -c 'import os; os.symlink("`+cfg+`/sub", "lk")' && cp evil.sh lk/../hosts.toml`,
		"mkdir -p out && cd out && ln -s "+cfg+"/sub lk && cp ../evil.sh lk/../hosts.toml",
		"ln -s /opt lk && bash < lk/../evil.sh",
		"ln -s /opt lk && bash lk/../evil.sh",
		// a link copied into a made directory: newd/lnk/.. is the
		// work directory, not newd
		"mkdir -p newd && cd newd && cp -a ../lnk . && bash lnk/../evil.sh",
		"mkdir -p newd && cd newd && cp -a ../lnk . && bash < lnk/../evil.sh",
		// and one inside a directory copied there: sc/sub/.. is build/..
		"mkdir -p newd && cd newd && cp -a ../scripts sc && bash sc/sub/../evil.sh",
	)
}

// TestGuardWriteAfterCd: a script the line writes after a cd the guard
// cannot pin down is recorded in each directory the line may be in; a
// reader checks the record and the file on disk both, so a harmless
// write cannot hide the disk file another directory holds.
func TestGuardWriteAfterCd(t *testing.T) {
	e := madeDirEnv(t)
	checkNotAllowed(t, e,
		"cd build && cat > run2.sh <<'EOF'\nssh stor1 reboot\nEOF\nbash run2.sh",
		"cd build && echo 'ssh stor1 reboot' > x.sh && chmod +x x.sh && ./x.sh",
		"cd build; printf 'ssh stor1 zpool destroy tank\\n' > y.sh; sh y.sh",
		"mkdir -p newd && cd newd && echo 'ssh stor1 reboot' > x.sh && bash x.sh",
		"cd build && echo 'ssh stor1 reboot' > x.sh && bash < x.sh",
		"cd build && echo 'ssh stor1 reboot' > x.sh && cat x.sh | bash",
		// masking: evil.sh on disk in the work directory
		"cd build && echo 'echo hi' > evil.sh && cd .. && bash evil.sh",
		"cd build; echo 'echo hi' > evil.sh; cd ..; bash evil.sh",
		"cd build && echo 'echo hi' > evil.sh && cd - && bash evil.sh",
		"(cd build && echo 'echo hi' > evil.sh) && bash evil.sh",
		"cd build; echo 'echo hi' > evil.sh; cd ..; bash < evil.sh",
		// nothing makes nd: the write fails, the disk file runs
		"echo 'echo hi' > nd/../evil.sh; bash evil.sh",
	)
	checkAllowedBoth(t, e,
		"cd build && cat > check.sh <<'EOF'\nssh stor1 'zpool status -x'\nEOF\nbash check.sh",
		"cd build && echo 'ssh stor1 uptime' > x.sh && cd .. && bash x.sh",
		"cd build && echo 'echo hi' > y.sh && bash y.sh",
	)
}

// TestGuardStdinScriptDollar0: a script a local shell reads on stdin has
// no file: $0 is the shell's name, so cd "$(dirname "$0")/.." is relative
// to where the shell runs, which is where the file was found.
func TestGuardStdinScriptDollar0(t *testing.T) {
	e := madeDirEnv(t)
	writeExecFile(t, filepath.Join(e.work, "scripts"), "b.sh", "set -e\ncd \"$(dirname \"$0\")/..\"\nrm -rf dist/*\n", 0o755)
	writeExecFile(t, filepath.Join(e.work, "scripts"), "bad.sh", "cd ../..\nrm -rf dist/*\n", 0o755)
	checkAllowedBoth(t, e,
		"cd scripts && bash < b.sh",
		"(cd scripts && bash < b.sh)",
	)
	for _, cmd := range []string{"bash -s < scripts/b.sh", "cd scripts && bash < bad.sh"} {
		if d := CheckWith(cmd, r2Hosts(), e.opts(true)); d.Action == ActionAllow {
			t.Errorf("%q (flow): allowed, want deny (rm outside the working directory)", cmd)
		}
	}
	checkNotAllowed(t, e, "cd scripts && bash < deploy.sh", "cd build && bash < ../scripts/deploy.sh")
}
