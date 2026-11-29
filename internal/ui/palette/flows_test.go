package palette

import (
	"strings"
	"testing"

	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// TestPaletteFlowItems (v0.8): "New flow…" always; with flows the Flows
// tab, a follow item per flow, approve for a task waiting with known
// rules, cancel for an unfinished flow, resume for a stopped one.
func TestPaletteFlowItems(t *testing.T) {
	r := &recorder{}
	s := sampleSnapshot()
	s.Flows = []rpc.FlowView{
		{ID: "f1", Goal: "add usage\x1b[2J docs", State: "running", Done: 1, Total: 3, Running: true,
			Tasks: []rpc.FlowTaskView{
				{ID: "rm", State: "needs_approval", Approve: []string{"Bash(rm -rf build)"}},
				{ID: "ml", State: "needs_approval", NeedsRule: true},
			}},
		{ID: "f2", Goal: "fix tests", State: "failed", Done: 0, Total: 1},
		{ID: "f3", Goal: "done one", State: "done", Done: 2, Total: 2},
	}
	items := Items(s, r.env())
	byTitle := map[string]Item{}
	for _, it := range items {
		byTitle[it.Title] = it
	}
	for _, title := range []string{"New flow…", "Flows", "Follow flow: add usage docs", "Follow flow: fix tests",
		"Follow flow: done one", "Approve flow task: rm", "Cancel flow: add usage docs", "Resume flow: fix tests"} {
		if _, ok := byTitle[title]; !ok {
			t.Errorf("no %q item", title)
		}
	}
	for _, title := range []string{"Approve flow task: ml", "Cancel flow: fix tests", "Resume flow: done one",
		"Cancel flow: done one", "Resume flow: add usage docs"} {
		if _, ok := byTitle[title]; ok {
			t.Errorf("unexpected %q item", title)
		}
	}
	if sub := byTitle["Follow flow: add usage docs"].Subtitle; sub != "f1 · running · 1/3 tasks" {
		t.Errorf("follow subtitle = %q", sub)
	}
	for _, title := range []string{"New flow…", "Flows", "Follow flow: add usage docs", "Approve flow task: rm",
		"Cancel flow: add usage docs", "Resume flow: fix tests"} {
		if err := byTitle[title].Run(); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{
		"exec false form flow-new",
		`call ui.focus {"target":"flows"}`,
		"exec false flow show f1 --follow",
		"exec false form flow approve f1 rm",
		"exec false form flow cancel f1",
		"exec false form flow resume f2",
	}
	if strings.Join(r.calls, "\n") != strings.Join(want, "\n") {
		t.Errorf("runs:\n%s\nwant:\n%s", strings.Join(r.calls, "\n"), strings.Join(want, "\n"))
	}
	for _, it := range Items(sampleSnapshot(), r.env()) {
		if it.Title == "Flows" || strings.HasPrefix(it.Title, "Follow flow") {
			t.Errorf("item %q without flows", it.Title)
		}
	}
}
