package sidebar

import (
	"strings"
	"testing"

	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// Quick exec on a group header with a filter active runs on the visible
// hosts only; the open-windows group (not a hosts.toml group) as well.
func TestHostsExecGroupHonoursFilter(t *testing.T) {
	s := hostsSnapshot()
	rows := hostRowsOf(s, "gpu1", nil)
	var hdr hostRow
	for _, r := range rows {
		if r.host < 0 && r.group == "gpu" {
			hdr = r
		}
	}
	spec := popupExec(s, hdr, rows, true)
	if got := strings.Join(spec.steps[0], " "); got != "exec-popup -title gpu (1 shown) -H gpu1" {
		t.Errorf("filtered group exec = %q", got)
	}
	if got := strings.Join(popupExec(s, hdr, hostRowsOf(s, "", nil), false).steps[0], " "); got != "exec-popup -g gpu" {
		t.Errorf("unfiltered group exec = %q", got)
	}
	s.Hosts = append(s.Hosts, rpc.HostView{Name: "typo-host", Group: rpc.GroupOpenWindows, Type: "linux", SSH: rpc.SSHConnected})
	rows = hostRowsOf(s, "", nil)
	if got := strings.Join(popupExec(s, hostRow{group: rpc.GroupOpenWindows, host: -1}, rows, false).steps[0], " "); got != "exec-popup -title (open windows) -H typo-host" {
		t.Errorf("open-windows group exec = %q", got)
	}
	// Folded, the group shows no host rows, but it still runs on its hosts
	// (it is not an inventory group exec -g could name).
	rows = hostRowsOf(s, "", map[string]bool{rpc.GroupOpenWindows: true})
	if got := strings.Join(popupExec(s, hostRow{group: rpc.GroupOpenWindows, host: -1}, rows, false).steps[0], " "); got != "exec-popup -title (open windows) -H typo-host" {
		t.Errorf("folded open-windows group exec = %q", got)
	}
}

// Hosts tab texts: "no host matches", the error banner leads with the
// cause, the empty state names the files actually read, and the panel
// shows "critical" on a line of its own.
func TestHostsTabTexts(t *testing.T) {
	c, _ := paramsDaemon(t)
	m, _ := hostsModel(t, c, 36, 40)
	m.setTab(rpc.TabHosts)
	m.filter.SetValue("nosuchhost")
	text := plain(m.View().Content)
	if !strings.Contains(text, "no host matches") || strings.Contains(text, "no session matches") {
		t.Errorf("no-match text:\n%s", text)
	}

	if got := hostsErrText(`/home/u/.config/adhoc/hosts.toml: host "gpu9": risk "critcal" must be "normal" or "critical"`); !strings.HasPrefix(got, `hosts.toml: host "gpu9": risk "critcal"`) {
		t.Errorf("hostsErrText = %q", got)
	}

	s := hostsSnapshot()
	s.Hosts, s.HostGroups = nil, nil
	s.HostsSources = []string{"/tmp/iso/ssh_config", "/tmp/iso/hosts.toml"}
	m.apply(s)
	m.filter.SetValue("")
	text = plain(m.View().Content)
	if !strings.Contains(text, "/tmp/iso/ssh_config") || strings.Contains(text, "~/.ssh/config") {
		t.Errorf("empty state does not name the files read:\n%s", text)
	}

	m.apply(hostsSnapshot())
	rows := m.hostRows()
	for i, r := range rows {
		if r.host >= 0 && m.snap.Hosts[r.host].Name == "stor1" {
			m.hostMove(rows, i)
		}
	}
	text = plain(m.View().Content)
	if l := lineWith(t, strings.Split(text, "\n"), "linux"); !strings.Contains(l, "critical") {
		t.Errorf("critical not shown next to the kind: %q\n%s", l, text)
	}
}
