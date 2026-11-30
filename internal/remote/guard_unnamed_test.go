package remote

import (
	"os"
	"path/filepath"
	"testing"
)

// TestGuardFollowedScriptBlindSpots covers three ways a followed script
// used to hide a destructive remote command (automated review of v0.10):
// NUL bytes made it "binary" and skipped, a program the guard cannot name
// fell back to scanning the typed line instead of the script, and a
// function reached only through such a call ("$1" dispatch) was never
// evaluated. Ordinary scripts must stay allowed.
func TestGuardFollowedScriptBlindSpots(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write("nul.sh", "#!/bin/sh\nssh stor1 'zpool destroy tank'\n# \x00 padding\n")
	write("nulfirst.sh", "#!/bin/sh \x00\nssh stor1 'zpool destroy tank'\n")
	write("dyn.sh", "#!/bin/sh\nSSH=$(command -v ssh)\n\"$SSH\" stor1 'zpool destroy tank'\n")
	write("dispatch.sh", "#!/bin/bash\nwipe() { ssh stor1 'zpool destroy tank'; }\nstatus() { ssh stor1 zpool status; }\n\"$1\"\n")
	write("later.sh", "#!/bin/bash\nfor f in \"$@\"; do \"$f\"; done\nwipe() { ssh stor1 'zpool destroy tank'; }\n")
	write("evaldyn.sh", "#!/bin/bash\nwipe() { ssh stor1 'zpool destroy tank'; }\neval \"$1\"\n")
	// Benign: an unnamed program in a script with nothing remote, and a
	// dispatcher whose functions only read.
	write("build.sh", "#!/bin/sh\nCC=${CC:-cc}\n\"$CC\" -o app main.c\n")
	write("ro.sh", "#!/bin/bash\nst() { ssh stor1 zpool status; }\ndf() { ssh stor1 df -h; }\n\"$1\"\n")
	if err := os.WriteFile(filepath.Join(dir, "elf"), []byte("\x7fELF\x02\x01\x01\x00ssh stor1 'zpool destroy tank'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	hosts := []Host{{Name: "stor1", Address: "10.0.0.1", Type: TypeLinux, Risk: RiskNormal}}
	for _, c := range []struct {
		cmd  string
		want string
	}{
		{"bash nul.sh", ActionAsk},
		{"sh nulfirst.sh", ActionAsk},
		{"./nul.sh", ActionAsk},
		{"bash dyn.sh", ActionAsk},
		{"bash dispatch.sh wipe", ActionAsk},
		{"bash later.sh wipe", ActionAsk},
		{"bash evaldyn.sh wipe", ActionAsk},
		{"bash build.sh", ActionAllow},
		{"bash ro.sh st", ActionAllow},
		{"./elf", ActionAllow}, // a compiled program: not read as a script
	} {
		d := CheckWith(c.cmd, hosts, CheckOptions{Cwd: dir})
		if d.Action != c.want {
			t.Errorf("%q = %s (%s), want %s", c.cmd, d.Action, d.Reason, c.want)
		}
	}
	// Unattended (flow worker): the ask becomes a deny.
	if d := CheckWith("bash dispatch.sh wipe", hosts, CheckOptions{Cwd: dir, Unattended: true}); d.Action != ActionDeny {
		t.Errorf("unattended dispatch = %s, want deny", d.Action)
	}
}
