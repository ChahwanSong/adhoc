package remote

import (
	"slices"
	"testing"
)

// matchAny reports which pattern (by Name) in pats matches cmd, or "".
func matchAny(t *testing.T, pats []Pattern, cmd string) string {
	t.Helper()
	for _, p := range pats {
		re, err := p.Compile()
		if err != nil {
			t.Fatalf("pattern %q: %v", p.Name, err)
		}
		if re.MatchString(cmd) {
			return p.Name
		}
	}
	return ""
}

func TestPatternsCompile(t *testing.T) {
	all := LinuxDangerous()
	for _, v := range Vendors() {
		all = append(all, v.Dangerous...)
	}
	for _, p := range all {
		if p.Name == "" {
			t.Errorf("pattern without name: %q", p.Regexp)
		}
		if _, err := p.Compile(); err != nil {
			t.Errorf("%s: %v", p.Name, err)
		}
	}
}

func TestLinuxDangerous(t *testing.T) {
	pats := LinuxDangerous()
	dangerous := map[string]string{
		"rm -rf /data":                             "rm -rf",
		"sudo rm -fr /data":                        "rm -rf",
		"rm -R /data":                              "rm -rf",
		"rm --recursive --force x":                 "rm -rf",
		"cd / && rm -v -r tmp":                     "rm -rf",
		"mkfs.xfs /dev/sdb":                        "mkfs",
		"mke2fs /dev/sdb1":                         "mkfs",
		"dd if=/dev/zero of=/dev/nvme0n1":          "dd of=/dev/",
		"wipefs -a /dev/sdc":                       "wipefs",
		"parted /dev/sda mklabel gpt":              "parted",
		"reboot":                                   "reboot",
		"/sbin/reboot now":                         "reboot",
		"systemctl reboot":                         "reboot",
		"shutdown -h now":                          "shutdown",
		"poweroff":                                 "poweroff",
		"init 6":                                   "init 0/6",
		"systemctl stop sshd":                      "systemctl stop|restart|disable <critical>",
		"systemctl --now disable ceph-osd@3":       "systemctl stop|restart|disable <critical>",
		"systemctl restart NetworkManager.service": "systemctl stop|restart|disable <critical>",
		"kill -9 1":                                "kill -9 1",
		"kill -KILL -1":                            "kill -9 1",
		"iptables -F":                              "iptables -F",
		"ip6tables -t nat --flush":                 "iptables -F",
		"nft flush ruleset":                        "nft flush ruleset",
		"zpool destroy tank":                       "zpool destroy",
		"zfs destroy -r tank/data":                 "zfs destroy",
		"ceph osd out 12":                          "ceph osd out|purge|destroy",
		"ceph --cluster c1 osd purge 3 --yes-i-really-mean-it":   "ceph osd out|purge|destroy",
		"ceph osd pool delete p p --yes-i-really-really-mean-it": "ceph osd pool delete",
	}
	for cmd, want := range dangerous {
		if got := matchAny(t, pats, cmd); got != want {
			t.Errorf("%q matched %q, want %q", cmd, got, want)
		}
	}
	safe := []string{
		"ls -la /data", "df -h", "rm file.txt", "rm -f old.log", "cat /var/log/reboot.log",
		"systemctl status sshd", "systemctl restart myapp", "kill -9 1234", "kill 1",
		"dd if=/dev/sda of=/tmp/mbr bs=512 count=1", "iptables -L -n", "zpool status",
		"ceph osd tree", "ceph -s", "nvidia-smi", "uptime", "grep -r foo /etc",
		"journalctl -b -1",
	}
	for _, cmd := range safe {
		if got := matchAny(t, pats, cmd); got != "" {
			t.Errorf("safe %q matched %q", cmd, got)
		}
	}
}

func TestVendorTable(t *testing.T) {
	want := map[string]string{
		"arista":  "terminal length 0",
		"cisco":   "terminal length 0",
		"juniper": "set cli screen-length 0",
		"sonic":   "",
		"cumulus": "",
	}
	vs := Vendors()
	if len(vs) != len(want) {
		t.Fatalf("vendors = %d", len(vs))
	}
	for name, np := range want {
		v, ok := LookupVendor(name)
		if !ok || v.NoPaging != np {
			t.Errorf("%s: ok=%v NoPaging=%q, want %q", name, ok, v.NoPaging, np)
		}
	}
	if v, _ := LookupVendor("SONiC"); !v.LinuxShell {
		t.Error("sonic should be a Linux shell (lookup is case-insensitive)")
	}
	if _, ok := LookupVendor("nokia"); ok {
		t.Error("unknown vendor found")
	}
	// Returned entries are copies.
	v, _ := LookupVendor("cisco")
	v.Dangerous[0].Name = "mutated"
	if again, _ := LookupVendor("cisco"); again.Dangerous[0].Name == "mutated" {
		t.Error("LookupVendor exposes the shared table")
	}
}

func TestVendorDangerous(t *testing.T) {
	cases := []struct {
		vendor, cmd, want string
	}{
		{"arista", "write memory", "write"},
		{"arista", "wr", "write"},
		{"arista", "copy running-config startup-config", "copy run start"},
		{"arista", "copy run start", "copy run start"},
		{"arista", "reload now", "reload"},
		{"arista", "conf t", "configure"},
		{"arista", "configure terminal", "configure"},
		{"arista", "show version", ""},
		{"arista", "terminal length 0\nshow interfaces status", ""},
		{"arista", "copy flash:a.log usb:", ""},
		{"cisco", "copy tftp: flash:", "copy"},
		{"cisco", "delete flash:old.bin", "delete"},
		{"cisco", "erase startup-config", "erase"},
		{"cisco", "show running-config", ""},
		{"cisco", "terminal length 0; reload", "reload"},
		{"juniper", "commit and-quit", "commit"},
		{"juniper", "request system reboot", "request system reboot"},
		{"juniper", "req sys reb", "request system reboot"},
		{"juniper", "configure exclusive", "configure"},
		{"juniper", "show configuration | display set", ""},
		{"juniper", "show system commit", ""},
		{"sonic", "config save -y", "config save|reload"},
		{"sonic", "config reload", "config save|reload"},
		{"sonic", "show interfaces status", ""},
		{"cumulus", "nv config apply", "nv config apply"},
		{"cumulus", "net commit", "net commit"},
		{"cumulus", "nv show interface", ""},
	}
	for _, c := range cases {
		v, ok := LookupVendor(c.vendor)
		if !ok {
			t.Fatalf("vendor %s missing", c.vendor)
		}
		if got := matchAny(t, v.Dangerous, c.cmd); got != c.want {
			t.Errorf("%s %q matched %q, want %q", c.vendor, c.cmd, got, c.want)
		}
	}
}

func TestDangerousFor(t *testing.T) {
	linux := DangerousFor(Host{Type: TypeLinux})
	if !slices.Equal(linux, LinuxDangerous()) {
		t.Error("linux host should get LinuxDangerous")
	}
	arista := DangerousFor(Host{Type: TypeSwitch, Vendor: "arista"})
	if matchAny(t, arista, "rm -rf /") != "" {
		t.Error("arista CLI should not get Linux patterns")
	}
	sonic := DangerousFor(Host{Type: TypeSwitch, Vendor: "sonic"})
	if matchAny(t, sonic, "rm -rf /") == "" || matchAny(t, sonic, "config reload") == "" {
		t.Error("sonic should get Linux and vendor patterns")
	}
	unknown := DangerousFor(Host{Type: TypeSwitch, Vendor: "mystery"})
	for _, cmd := range []string{"rm -rf /", "write mem", "commit", "nv config apply", "delete x"} {
		if matchAny(t, unknown, cmd) == "" {
			t.Errorf("unknown-vendor switch should guard %q", cmd)
		}
	}
	if got := NoPagingCommand(Host{Type: TypeSwitch, Vendor: "juniper"}); got != "set cli screen-length 0" {
		t.Errorf("juniper no-paging = %q", got)
	}
	if got := NoPagingCommand(Host{Type: TypeLinux, Vendor: "arista"}); got != "" {
		t.Errorf("linux host no-paging = %q", got)
	}
	if len(CriticalServices()) == 0 {
		t.Error("no critical services")
	}
}
