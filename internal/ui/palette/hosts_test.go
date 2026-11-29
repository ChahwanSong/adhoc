package palette

import (
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// TestPaletteHostItems (v0.7): with an inventory the palette offers the
// Hosts tab, one "Exec on group" per group and "SSH to <host>" per host
// (after the actions, before the folders); without one, none of them.
func TestPaletteHostItems(t *testing.T) {
	r := &recorder{}
	s := sampleSnapshot()
	s.Keys = map[string]string{"hosts": "M-h"}
	s.Hosts = []rpc.HostView{
		{Name: "gpu1", Group: "gpu", Type: "linux", Address: "10.0.0.1", Reach: &rpc.HostReach{OK: true, Latency: 12 * time.Millisecond}},
		{Name: "gpu2", Group: "gpu", Type: "linux", Risk: "critical", Reach: &rpc.HostReach{Err: "timeout"}},
		{Name: "sw1", Group: "switch", Type: "switch", SSH: rpc.SSHConnected},
	}
	items := Items(s, r.env())
	byTitle := map[string]Item{}
	order := map[string]int{}
	for i, it := range items {
		byTitle[it.Title] = it
		order[it.Title] = i
	}
	hosts, ok := byTitle["Hosts"]
	if !ok || hosts.Key != "M-h" || hosts.Kind != KindAction {
		t.Fatalf("Hosts action = %+v (%v)", hosts, ok)
	}
	for _, title := range []string{"Exec on group gpu", "Exec on group switch", "SSH to gpu1", "SSH to gpu2", "SSH to sw1"} {
		if _, ok := byTitle[title]; !ok {
			t.Errorf("no %q item", title)
		}
	}
	g := byTitle["SSH to gpu1"]
	if g.Kind != KindHost || g.State != "linux" || !strings.Contains(g.Subtitle, "up 12ms") || !strings.Contains(g.Subtitle, "10.0.0.1") {
		t.Errorf("gpu1 item = %+v", g)
	}
	if sub := byTitle["SSH to gpu2"].Subtitle; !strings.Contains(sub, "down (timeout)") || !strings.Contains(sub, "critical") {
		t.Errorf("gpu2 subtitle = %q", sub)
	}
	if sub := byTitle["SSH to sw1"].Subtitle; !strings.Contains(sub, "window connected") {
		t.Errorf("sw1 subtitle = %q", sub)
	}
	if order["SSH to gpu1"] < order["Doctor"] || order["SSH to gpu1"] > order["/srv/reports"] {
		t.Errorf("host items out of place: %v", order)
	}

	for _, title := range []string{"Hosts", "Exec on group gpu", "SSH to gpu1"} {
		if err := byTitle[title].Run(); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{
		`call ui.focus {"target":"hosts"}`,
		"exec false exec-popup -g gpu",
		`call ssh.open {"host":"gpu1"}`,
	}
	if strings.Join(r.calls, "\n") != strings.Join(want, "\n") {
		t.Errorf("runs:\n%s\nwant:\n%s", strings.Join(r.calls, "\n"), strings.Join(want, "\n"))
	}

	for _, it := range Items(sampleSnapshot(), r.env()) {
		if it.Kind == KindHost || it.Title == "Hosts" || strings.HasPrefix(it.Title, "Exec on group") {
			t.Errorf("item %q without an inventory", it.Title)
		}
	}
}
