package remote

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/guardwin"
)

// TestDefaultNamesExist: every name guardwin lists is a pattern name the
// guard reports, so a renamed pattern cannot silently fall out of (or
// into) the window's lists.
func TestDefaultNamesExist(t *testing.T) {
	names := map[string]bool{}
	for _, p := range DangerousFor(Host{Type: TypeSwitch}) {
		names[p.Name] = true
	}
	for _, p := range guardExtraLinux {
		names[p.Name] = true
	}
	names[servicePattern([]string{"x"}).Name] = true
	for _, p := range systemctlPatterns([]string{"x"}) {
		names[p.Name] = true
	}
	for _, n := range []string{PatternDiskRedirect, PatternSysrq, "rsync --delete", "rsync --remove-source-files", "file state=absent"} {
		names[n] = true
	}
	lists := map[string][]string{}
	for n := range guardwin.Never {
		lists["Never"] = append(lists["Never"], n)
	}
	for list, ns := range lists {
		for _, n := range ns {
			if !names[n] {
				t.Errorf("guardwin.%s names %q, which no guard pattern reports", list, n)
			}
		}
	}
}

func refsOf(t *testing.T, cmd string, o CheckOptions) []guardwin.Ref {
	t.Helper()
	d := CheckWith(cmd, r2Hosts(), o)
	if d.Action == ActionAllow {
		t.Fatalf("%q: allowed", cmd)
	}
	return d.Refs
}

func TestRefsCanonical(t *testing.T) {
	for _, cmd := range []string{"ssh 10.1.0.11 reboot", "ssh GPU1. reboot", "ssh root@gpu1 sudo reboot"} {
		refs := refsOf(t, cmd, CheckOptions{})
		if len(refs) != 1 || refs[0].Host != "gpu1" || !refs[0].Known || refs[0].Critical || refs[0].Kind != guardwin.KindDanger ||
			refs[0].Pattern != "reboot" || refs[0].Indirect || refs[0].Fallback {
			t.Errorf("%q: %+v", cmd, refs)
		}
	}
	hosts := append(r2Hosts(), Host{Name: "s1", Address: "10.1.0.5", Type: TypeLinux, Risk: RiskNormal})
	d := CheckWith("ssh s1 reboot", hosts, CheckOptions{})
	found := false
	for _, r := range d.Refs {
		if r.Kind == guardwin.KindDanger && r.Host == "s1" {
			found = true
			if !r.Critical {
				t.Errorf("alias of a critical address: %+v", r)
			}
		}
	}
	if !found {
		t.Errorf("no danger ref: %+v", d.Refs)
	}
}

func TestRefsNeverCoverable(t *testing.T) {
	set := config.Guard{}.CoverableSet()
	all := guardwin.Scope{Hosts: []string{"gpu1", "gpu2", "stor1"}, Coverable: set}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "fix.sh"), []byte("ssh gpu1 reboot\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ cmd, why string }{
		{`ssh "$h" reboot`, "unresolved"},
		{"ssh unknown reboot", "unknown"},
		{"echo cmVib290 | base64 -d | ssh gpu1 bash", ""},
		{"bash fix.sh", "indirect"},
		{"tmux send-keys -t ssh-gpu1 reboot Enter", "indirect"},
		{"ssh gpu1 'reboot", "fallback"},
		{"ssh stor1 reboot", "critical"},
		{"ssh gpu1 'reboot; rm -rf /x'", "never"},
		{"ssh gpu1 'rm -rf /x'", "never"},
		{"ssh sw1 configure", "does not name"}, // sw1 is not in this window
	} {
		refs := refsOf(t, c.cmd, CheckOptions{Cwd: dir})
		if ok, why := guardwin.Covers(refs, all); ok {
			t.Errorf("%q covered: %+v", c.cmd, refs)
		} else if c.why != "" && !strings.Contains(why, c.why) && !strings.Contains(why, "finding") {
			t.Logf("%q: %s", c.cmd, why)
		}
	}
	for _, cmd := range []string{"ssh gpu1 sudo reboot", "ssh gpu1 'systemctl restart sshd'", "ssh gpu2 nvidia-smi -r -i 0",
		"ssh gpu1 reboot && ssh gpu2 shutdown -h now"} {
		refs := refsOf(t, cmd, CheckOptions{Cwd: dir})
		if ok, why := guardwin.Covers(refs, all); !ok {
			t.Errorf("%q not covered: %s %+v", cmd, why, refs)
		}
	}
	// With sw1 in the window, a switch configuration command is covered
	// (every dangerous pattern but the never list); a config wipe is not.
	withSw := guardwin.Scope{Hosts: []string{"gpu1", "sw1"}, Coverable: set}
	if ok, why := guardwin.Covers(refsOf(t, "ssh sw1 configure", CheckOptions{}), withSw); !ok {
		t.Errorf("ssh sw1 configure with sw1 ticked: not covered: %s", why)
	}
	for _, cmd := range []string{"ssh sw1 'write erase'", "ssh sw1 'wr er'", "ssh sw1 erase startup-config"} {
		if ok, _ := guardwin.Covers(refsOf(t, cmd, CheckOptions{}), withSw); ok {
			t.Errorf("%q with sw1 ticked: covered", cmd)
		}
	}
}

func TestRefsNotEncoded(t *testing.T) {
	d := CheckWith("ssh gpu1 reboot", r2Hosts(), CheckOptions{})
	b, _ := json.Marshal(d)
	if len(d.Refs) == 0 || strings.Contains(string(b), "refs") || strings.Contains(string(b), "Refs") {
		t.Errorf("%s / %+v", b, d.Refs)
	}
}
