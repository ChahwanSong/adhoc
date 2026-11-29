package remote

import (
	"path/filepath"
	"testing"

	"github.com/ChahwanSong/adhoc/internal/config"
)

// Machines that share one ssh Host line only for its settings must not
// lend each other a type or vendor: a Linux host taken for a switch would
// lose the Linux dangerous patterns. Critical risk is still shared.
func TestHostLineMatesShareOnlyRisk(t *testing.T) {
	dir := t.TempDir()
	cfg := writeFile(t, dir, "config", "Host core-sw1 gpu1\n  User admin\nHost core-sw1\n  HostName 10.0.0.2\nHost gpu1\n  HostName 10.0.1.11\n")
	hosts := writeFile(t, dir, "hosts.toml", "[[host]]\nname = \"core-sw1\"\ntype = \"switch\"\nvendor = \"arista\"\nrisk = \"critical\"\n")
	inv, err := load(cfg, hosts, filepath.Join(dir, "home"))
	if err != nil {
		t.Fatal(err)
	}
	gpu1, ok := FindHost(inv.Hosts, "gpu1")
	if !ok || gpu1.Type != TypeLinux || gpu1.Vendor != "" || !gpu1.IsCritical() {
		t.Fatalf("gpu1 = %+v", gpu1)
	}
	for _, cmd := range []string{`ssh gpu1 'rm -rf /data'`, `ssh gpu1 'sudo reboot'`, `ssh gpu1 'mkfs.xfs /dev/nvme0n1'`, `adhoc exec -H gpu1 -- rm -rf /data`} {
		if d := Check(cmd, inv.Hosts, false, config.Guard{}); d.Action != ActionAsk || d.Pattern == PatternCriticalWrite {
			t.Errorf("%q: %+v, want a dangerous-pattern ask", cmd, d)
		}
	}
	if args, stdin := ExecArgs(gpu1, "df -h", ExecOpts{}); stdin != "" || args[len(args)-1] != "df -h" {
		t.Errorf("gpu1 exec runs as a switch: %q %q", args, stdin)
	}
}

// Switch error markers count only at the start of a line (after a
// prompt): a log line or a search result holding one is output.
func TestCLIErrorMarkersAnchored(t *testing.T) {
	jun := Host{Name: "sw2", Type: TypeSwitch, Vendor: "juniper"}
	for _, out := range []string{
		"sw2#Nov 29 10:01:02 sw2 mgd[123]: UI_CMDLINE_READ_LINE: error: user ops typo\n",
		"user@sw2> show log messages | match \"error: \"\nNov 29 sw2 chassisd: error: fan tray\n",
	} {
		if line, bad := cliError(jun, out); bad {
			t.Errorf("output flagged as a CLI error: %q", line)
		}
	}
	for _, out := range []string{"error: unknown command: shw\n", "user@sw2> error: syntax error\n", "  syntax error, expecting <command>.\n"} {
		if _, bad := cliError(jun, out); !bad {
			t.Errorf("CLI error not found in %q", out)
		}
	}
	ar := Host{Name: "leaf1", Type: TypeSwitch, Vendor: "arista"}
	if _, bad := cliError(ar, "leaf1#show logging | include % Invalid\nNov 29 leaf1 Cli: user typed % Invalid input\n"); bad {
		t.Error("an include search flagged as a CLI error")
	}
}
