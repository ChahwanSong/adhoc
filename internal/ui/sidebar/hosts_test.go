package sidebar

import (
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

func hostsSnapshot() rpc.Snapshot {
	s := sampleSnapshot()
	s.Hosts = []rpc.HostView{
		{Name: "gpu1", Group: "gpu", Type: "linux", Risk: "normal", Address: "10.0.0.1", User: "ops",
			Reach: &rpc.HostReach{OK: true, Latency: 12 * time.Millisecond, At: t0.Add(-5 * time.Second)}, SSH: rpc.SSHConnected},
		{Name: "gpu2", Group: "gpu", Type: "linux", Risk: "normal", Address: "10.0.0.2",
			Reach: &rpc.HostReach{Err: "timeout", At: t0}},
		{Name: "stor1", Group: "storage", Type: "linux", Risk: "critical", Address: "10.0.1.1", Port: 2222,
			Tags: []string{"ceph", "prod"}, Notes: "primary \x1b[31mmon\x1b[0m",
			Reach: &rpc.HostReach{OK: true, Latency: 300 * time.Microsecond, At: t0}},
		{Name: "sw1", Group: "switch", Type: "switch", Vendor: "arista", Risk: "normal",
			Reach: &rpc.HostReach{Skipped: true, Err: "proxied", At: t0}, Proxy: "bastion", SSH: rpc.SSHDisconnected},
		{Name: "new1", Group: "switch", Type: "switch", Vendor: "cisco", Risk: "normal"},
	}
	s.HostGroups = []rpc.HostGroup{{Name: "gpu", Description: "GPU nodes"}, {Name: "storage"}, {Name: "switch"}}
	return s
}

func hostsModel(t *testing.T, c *rpc.Client, w, h int) (*model, *[][]string) {
	t.Helper()
	m := newModel(t, c, w, h)
	var started [][]string
	m.pop = popupEnv{
		socket: "adhoc-test-x",
		bin:    "/usr/bin/adhoc",
		start:  func(argv []string) error { started = append(started, argv); return nil },
		size:   func(string) (int, int, error) { return 120, 40, nil },
	}
	m.apply(hostsSnapshot())
	return m, &started
}

func lineWith(t *testing.T, lines []string, sub string) string {
	t.Helper()
	for _, l := range lines {
		if strings.Contains(plain(l), sub) {
			return plain(l)
		}
	}
	t.Fatalf("no line contains %q in:\n%s", sub, plain(strings.Join(lines, "\n")))
	return ""
}

// TestHostsTabRender: Tab shows the inventory grouped with reachability
// dots, latency, type icons, the critical marker and SSH window marks;
// every line fits the width and remote text is cleaned.
func TestHostsTabRender(t *testing.T) {
	m, _ := hostsModel(t, nil, 36, 40)
	// The Sessions tab's tab line gains Hosts once the inventory has hosts
	// (Flows is always there); at 36 cells the labels are short.
	lines := checkBox(t, m.View().Content, 36, 40)
	if l := plain(lines[3]); !strings.Contains(l, "Sess 4") || !strings.Contains(l, "Hosts 2/5") || !strings.Contains(l, "Flows") {
		t.Errorf("tab line = %q", l)
	}
	m.width = 50
	if l := plain(lines[len(lines)-1]); strings.Contains(l, "tab hosts") {
		t.Errorf("the tab hint pushed out '? keys' at 36 cells: %q", l)
	}
	lines = checkBox(t, m.View().Content, 50, 40)
	if !strings.Contains(plain(lines[len(lines)-1]), "tab hosts") {
		t.Errorf("sessions footer lacks the tab hint: %q", plain(lines[len(lines)-1]))
	}
	m.width = 36

	m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if m.tab != rpc.TabHosts {
		t.Fatalf("tab = %q after Tab", m.tab)
	}
	out := m.View().Content
	lines = checkBox(t, out, 36, 40)
	text := plain(out)
	for _, want := range []string{"▾ gpu 1/2", "▾ storage 1/1", "▾ switch 0/2", "12ms", "<1ms", "timeout", "proxy"} {
		if !strings.Contains(text, want) {
			t.Errorf("hosts tab lacks %q:\n%s", want, text)
		}
	}
	if l := lineWith(t, lines, "gpu1"); !strings.Contains(l, "● ▣ gpu1 ▸") {
		t.Errorf("gpu1 row = %q", l)
	}
	if l := lineWith(t, lines, "stor1"); !strings.Contains(l, "stor1 !") {
		t.Errorf("critical marker missing: %q", l)
	}
	if l := lineWith(t, lines, "sw1"); !strings.Contains(l, "⇄ sw1 ◦") {
		t.Errorf("sw1 row = %q", l)
	}
	if strings.Contains(out, "\x1b[31mmon") {
		t.Error("remote notes drawn with their escape sequence")
	}
	// The cursor starts on the first row (the gpu header): its panel.
	if !strings.Contains(text, "GPU nodes") || !strings.Contains(text, "enter fold") {
		t.Errorf("group panel/footer missing:\n%s", text)
	}
	m.hostStep(1) // gpu1
	text = plain(m.View().Content)
	for _, want := range []string{"ops@10.0.0.1", "up 12ms", "ssh window: connected", "enter ssh", "x exec"} {
		if !strings.Contains(text, want) {
			t.Errorf("gpu1 panel lacks %q:\n%s", want, text)
		}
	}

	// ASCII icons and a narrow sidebar still fit.
	m.icons = theme.IconSet("ascii")
	m.width = 22
	lines = checkBox(t, m.View().Content, 22, 40)
	if l := lineWith(t, lines, "gpu1"); !strings.Contains(l, "* L gpu1") {
		t.Errorf("ascii gpu1 row = %q", l)
	}
}

// TestHostsTabKeys: Enter opens the SSH window (ssh.open) or folds a
// group, x opens the quick-exec popup for the host or the group, c closes
// an SSH window, r re-probes, '/' filters, Tab goes back.
func TestHostsTabKeys(t *testing.T) {
	c, h := paramsDaemon(t)
	m, started := hostsModel(t, c, 36, 40)
	m.setTab(rpc.TabHosts)

	run(press(m, "j", "enter")) // gpu1
	if got := h.taken(); len(got) != 1 || got[0].method != rpc.MethodSSHOpen || !strings.Contains(got[0].params, `"gpu1"`) {
		t.Errorf("enter sent %+v", got)
	}
	run(press(m, "x"))
	if len(*started) != 1 || !strings.HasSuffix((*started)[0][len((*started)[0])-1], "/usr/bin/adhoc exec-popup -H gpu1") {
		t.Fatalf("x popup = %v", *started)
	}
	// gpu1's window is connected: c asks first (popup), then closes.
	run(press(m, "c"))
	if got := h.taken(); len(got) != 0 {
		t.Errorf("c on a connected window sent %+v without asking", got)
	}
	if len(*started) != 2 || !strings.Contains((*started)[1][len((*started)[1])-1], "form confirm 'Close the SSH window to gpu1?") ||
		!strings.HasSuffix((*started)[1][len((*started)[1])-1], "adhoc ssh --close gpu1") {
		t.Fatalf("c popup = %v", *started)
	}
	run(press(m, "j", "c")) // gpu2 has no window: nothing
	if got := h.taken(); len(got) != 0 {
		t.Errorf("c without a window sent %+v", got)
	}
	run(press(m, "r"))
	if got := h.taken(); len(got) != 1 || got[0].method != rpc.MethodHostsRefresh {
		t.Errorf("r sent %+v", got)
	}

	// Group: x targets the group, Enter folds it.
	m.hostStepTo(false)
	run(press(m, "x"))
	if last := (*started)[2]; !strings.HasSuffix(last[len(last)-1], "exec-popup -g gpu") {
		t.Errorf("group x popup = %v", last)
	}
	press(m, "enter")
	if !m.folded["gpu"] {
		t.Fatal("enter did not fold the group")
	}
	if strings.Contains(plain(m.View().Content), "gpu1") {
		t.Error("folded group still lists its hosts")
	}
	press(m, "enter")
	if m.folded["gpu"] {
		t.Fatal("enter did not unfold the group")
	}
	// h/ㅗ folds from a host row and moves the cursor to the header.
	m.hostStep(2)
	press(m, "ㅗ")
	if !m.folded["gpu"] || m.hostCursor != "g:gpu" {
		t.Errorf("ㅗ: folded %v cursor %q", m.folded, m.hostCursor)
	}
	press(m, "l")

	// Filter: by name, then by tag; folded groups do not hide matches.
	m.fold("storage", true)
	press(m, "/")
	typeText(m, "ceph")
	text := plain(m.View().Content)
	if !strings.Contains(text, "stor1") || strings.Contains(text, "gpu1") || !strings.Contains(text, "1/5") {
		t.Errorf("filter ceph:\n%s", text)
	}
	if m.hostCursor != "h:stor1" {
		t.Errorf("filter cursor = %q", m.hostCursor)
	}
	press(m, "esc")
	if m.query() != "" {
		t.Error("esc kept the filter")
	}

	// Tab goes on to the (empty) Flows tab, then back to Sessions.
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if m.tab != rpc.TabFlows {
		t.Errorf("Tab from hosts -> %q, want flows", m.tab)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if m.tab != rpc.TabSessions {
		t.Errorf("Tab from flows -> %q", m.tab)
	}
}

// TestHostsTabFollowsDaemon: a focus request for the Hosts tab (M-h: a
// new TabSeq) switches the tab; the host cursor follows the SSH window put
// in the slot.
func TestHostsTabFollowsDaemon(t *testing.T) {
	m, _ := hostsModel(t, nil, 36, 40)
	s := hostsSnapshot()
	s.Tab, s.TabSeq = rpc.TabHosts, 1
	m.apply(s)
	if m.tab != rpc.TabHosts {
		t.Fatalf("tab = %q after a hosts focus request", m.tab)
	}
	m.setTab(rpc.TabSessions)
	m.apply(s) // same request: no switch
	if m.tab != rpc.TabSessions {
		t.Error("an old focus request switched the tab again")
	}
	s.ShownSSH = "sw1"
	m.apply(s)
	if m.hostCursor != "h:sw1" {
		t.Errorf("host cursor = %q, want the shown SSH window", m.hostCursor)
	}

	// A sidebar whose first snapshot already carries the request (M-h
	// pressed while it was still dialing the daemon) opens that tab; one
	// with no request ever made stays on Sessions.
	fresh := newModel(t, nil, 36, 40)
	fresh.apply(s)
	if fresh.tab != rpc.TabHosts {
		t.Errorf("fresh sidebar: tab = %q, want the requested hosts tab", fresh.tab)
	}
	never := newModel(t, nil, 36, 40)
	never.apply(hostsSnapshot())
	if never.tab != rpc.TabSessions {
		t.Errorf("fresh sidebar without a request: tab = %q", never.tab)
	}
}

// TestHostsTabEmptyAndError: no hosts gives the empty state, and an
// inventory error is shown; clicks on the tab line switch tabs; a double
// click on a host opens it.
func TestHostsTabEmptyAndError(t *testing.T) {
	m := newModel(t, nil, 34, 30)
	s := sampleSnapshot()
	s.HostsErr = "hosts.toml: line 3: risk \"critcal\"\x1b[2J"
	m.apply(s)
	if strings.Contains(plain(m.View().Content), "Hosts") {
		t.Error("tab line drawn without hosts")
	}
	m.setTab(rpc.TabHosts)
	out := m.View().Content
	checkBox(t, out, 34, 30)
	text := plain(out)
	if !strings.Contains(text, "no hosts") || !strings.Contains(text, `! hosts.toml: line 3`) {
		t.Errorf("empty hosts tab:\n%s", text)
	}
	if strings.Contains(out, "\x1b[2J") {
		t.Error("error drawn with its escape sequence")
	}

	c, h := paramsDaemon(t)
	m2, _ := hostsModel(t, c, 36, 40)
	lines := strings.Split(plain(m2.View().Content), "\n")
	x := strings.Index(lines[3], "Hosts")
	m2.Update(tea.MouseClickMsg{X: x + 1, Y: 3, Button: tea.MouseLeft})
	if m2.tab != rpc.TabHosts {
		t.Fatalf("click on the Hosts label: tab %q", m2.tab)
	}
	lines = strings.Split(plain(m2.View().Content), "\n")
	y := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, "gpu2") })
	m2.Update(tea.MouseClickMsg{X: 5, Y: y, Button: tea.MouseLeft})
	_, cmd := m2.Update(tea.MouseClickMsg{X: 5, Y: y, Button: tea.MouseLeft})
	run(cmd)
	if got := h.taken(); len(got) != 1 || got[0].method != rpc.MethodSSHOpen || !strings.Contains(got[0].params, "gpu2") {
		t.Errorf("double click sent %+v", got)
	}
}

func TestFmtLatency(t *testing.T) {
	for d, want := range map[time.Duration]string{
		0: "<1ms", 999 * time.Microsecond: "<1ms", 12 * time.Millisecond: "12ms", 1500 * time.Millisecond: "1.5s",
	} {
		if got := fmtLatency(d); got != want {
			t.Errorf("fmtLatency(%v) = %q, want %q", d, got, want)
		}
	}
}
