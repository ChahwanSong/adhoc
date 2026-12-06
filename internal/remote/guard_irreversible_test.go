package remote

import (
	"slices"
	"testing"

	"github.com/ChahwanSong/adhoc/internal/guardwin"
)

// Regression rows of the adversarial review of the pre-release changes
// (C2): switch commands that wipe the configuration matched only a
// coverable name ("write", "request system reboot"), forced reboots that
// skip the disk sync matched only "reboot", and several data-destroying
// storage commands asked nothing at all. Each now reports a pattern on
// guardwin.Never, so no maintenance window covers it.

func irreversibleHosts() []Host {
	return append(r2Hosts(),
		Host{Name: "sw2", Group: "switch", Type: TypeSwitch, Vendor: "juniper", Risk: RiskNormal},
		Host{Name: "sw3", Group: "switch", Type: TypeSwitch, Vendor: "cisco", Risk: RiskNormal})
}

func TestIrreversiblePatterns(t *testing.T) {
	hosts := irreversibleHosts()
	all := guardwin.Scope{Hosts: []string{"gpu1", "sw1", "sw2", "sw3"}, Coverable: guardwin.AllPatterns}
	for cmd, want := range map[string]string{
		`ssh sw3 'write erase'`:                                           "write erase",
		`ssh sw3 'wr er'`:                                                 "write erase",
		`ssh sw3 'write erase all'`:                                       "write erase",
		`ssh sw1 'write erase'`:                                           "write erase",
		`ssh sw3 'write erase; reload'`:                                   "write erase",
		`ssh sw2 'request system zeroize media'`:                          "request system zeroize",
		`ssh sw2 'req sys zer'`:                                           "request system zeroize",
		`ssh sw3 'format flash:'`:                                         "format <file system>:",
		`ssh sw1 'format bootflash:'`:                                     "format <file system>:",
		`ssh sw1 'delete /force flash:x'`:                                 "delete",
		`ssh gpu1 reboot -f -f`:                                           PatternForcedReboot,
		`ssh gpu1 reboot -ff`:                                             PatternForcedReboot,
		`ssh gpu1 halt -ff`:                                               PatternForcedReboot,
		`ssh gpu1 poweroff -ff`:                                           PatternForcedReboot,
		`ssh gpu1 systemctl reboot --force --force`:                       PatternForcedReboot,
		`ssh gpu1 'echo b > /proc/sysrq-trigger'`:                         PatternSysrq,
		`ssh gpu1 ceph-volume lvm zap /dev/sdb --destroy`:                 "ceph-volume lvm zap",
		`ssh gpu1 sg_format --format /dev/sg1`:                            "sg_format --format",
		`ssh gpu1 hdparm --security-erase p /dev/sda`:                     "hdparm --security-erase",
		`ssh gpu1 hdparm --security-erase-enhanced p /dev/sda`:            "hdparm --security-erase",
		`ssh gpu1 cryptsetup luksErase /dev/sdb`:                          "cryptsetup luksErase|erase",
		`ssh gpu1 cryptsetup erase /dev/sdb`:                              "cryptsetup luksErase|erase",
		`ssh gpu1 zpool labelclear /dev/sdb`:                              "zpool labelclear",
		`ssh gpu1 rbd rm pool/img`:                                        "rbd rm|remove",
		`ssh gpu1 rbd remove pool/img`:                                    "rbd rm|remove",
		`ssh gpu1 rados -p pool purge pool --yes-i-really-really-mean-it`: "rados purge",
		`ssh gpu1 xfs_repair -L /dev/sdb`:                                 "xfs_repair -L",
		// v0.11.1 (automated review): the device resolves "wr e" to write
		// erase; copy /erase wipes the destination; force flags in any
		// position or spelling.
		`ssh sw3 'wr e'`:    "write erase",
		`ssh sw3 'write e'`: "write erase",
		`ssh sw1 'wri era'`: "write erase",
		`ssh sw3 'copy /erase tftp://10.0.0.1/ios.bin flash:'`: "copy /erase",
		`ssh sw1 'copy /erase run start'`:                      "copy /erase",
		`ssh gpu1 systemctl -ff reboot`:                        PatternForcedReboot,
		`ssh gpu1 systemctl --force --force poweroff`:          PatternForcedReboot,
		`ssh gpu1 systemctl -f reboot -f`:                      PatternForcedReboot,
		`ssh gpu1 systemctl --force halt --force`:              PatternForcedReboot,
		`ssh gpu1 sudo systemctl -q --force --force reboot`:    PatternForcedReboot,
		`ssh gpu1 reboot -f --force`:                           PatternForcedReboot,
		`ssh gpu1 reboot -dff`:                                 PatternForcedReboot,
		`ssh gpu1 halt -fdf`:                                   PatternForcedReboot,
		`ssh gpu1 poweroff --force -f`:                         PatternForcedReboot,
	} {
		d := CheckWith(cmd, hosts, CheckOptions{})
		var pats []string
		for _, r := range d.Refs {
			pats = append(pats, r.Pattern)
		}
		if d.Action != ActionAsk || !slices.Contains(pats, want) {
			t.Errorf("%q: %s %v, want ask with %q", cmd, d.Action, pats, want)
			continue
		}
		if !guardwin.Never[want] {
			t.Errorf("%q: %q is not on guardwin.Never", cmd, want)
		}
		for _, np := range []bool{false, true} {
			sc := all
			sc.NoPrompt = np
			if ok, _ := guardwin.Covers(d.Refs, sc); ok {
				t.Errorf("%q: covered (no prompt %v)", cmd, np)
			}
		}
	}
	// Still coverable, or still allowed.
	for cmd, cover := range map[string]bool{
		`ssh sw3 'write memory'`:   true,
		`ssh sw1 wr`:               true,
		`ssh sw2 'req sys reboot'`: true,
		`ssh gpu1 reboot -f`:       true,
		`ssh gpu1 reboot`:          true,
		// One force flag is not the no-sync reboot.
		`ssh gpu1 systemctl -f reboot`:      true,
		`ssh gpu1 systemctl reboot --force`: true,
		`ssh gpu1 reboot -d`:                true,
		`ssh gpu1 systemctl reboot`:         true,
		`ssh sw3 'copy run start'`:          true,
	} {
		d := CheckWith(cmd, hosts, CheckOptions{})
		if ok, why := guardwin.Covers(d.Refs, all); ok != cover {
			t.Errorf("%q: covered %v (%s), want %v", cmd, ok, why, cover)
		}
	}
	for _, cmd := range []string{`ssh gpu1 xfs_repair -n /dev/sdb`, `ssh gpu1 rbd ls`, `ssh gpu1 hdparm -I /dev/sda`,
		`ssh gpu1 rbd info pool/img`, `ssh gpu1 cryptsetup status x`, `ssh gpu1 zpool status`, `ssh sw3 'show flash:'`} {
		if d := CheckWith(cmd, hosts, CheckOptions{}); d.Action != ActionAllow {
			t.Errorf("%q: %s %q, want allow", cmd, d.Action, d.Pattern)
		}
	}
}
