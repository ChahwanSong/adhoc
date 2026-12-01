package palette

import (
	"slices"
	"strings"
	"testing"

	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// TestPolishItems: the v0.9 actions open the Reports tab, toggle the
// report server, open the newest reports, attach Claude background
// sessions with a usable id, and run usage, bg list and self-update
// (the update asks first); report titles are cleaned.
func TestPolishItems(t *testing.T) {
	rec := &recorder{}
	s := sampleSnapshot()
	s.Reports = []rpc.ReportView{{Path: "/home/u/reports/gpu.html", Title: "GPU\x1b[2J 보고서"}, {Path: "/home/u/reports/untitled.html"}}
	s.BG = []rpc.BGView{{ID: "bg-1", Name: "nightly", State: "working", Attachable: true}, {ID: "bad id", Name: "odd"}}
	s.UsageToday = &rpc.Usage{Input: 46_000_000}
	items := Items(s, rec.env())

	run := func(title string) {
		t.Helper()
		if err := find(t, items, KindAction, title).Run(); err != nil {
			t.Fatal(err)
		}
	}
	if it := find(t, items, KindAction, "Reports"); it.Key != "M-e" {
		t.Errorf("Reports key = %q", it.Key)
	}
	run("Reports")
	run("Start report server")
	run("Open report GPU 보고서")
	run("Open report untitled.html")
	run("Attach Claude BG nightly")
	run("Token usage")
	run("Claude background sessions")
	run("Update: check for a new release")
	run("Update: install the latest release")
	want := []string{
		`call ui.focus {"target":"reports"}`,
		`call reports.serve {"on":true}`,
		`call reports.open {"path":"/home/u/reports/gpu.html"}`,
		`call reports.open {"path":"/home/u/reports/untitled.html"}`,
		`call bg.attach {"id":"bg-1"}`,
		"exec true usage",
		"exec true bg list --refresh",
		"exec true self-update --check",
		"confirm Install the latest adhoc release over the running binary?",
		"exec true self-update",
	}
	if !slices.Equal(rec.calls, want) {
		t.Errorf("calls =\n%s\nwant\n%s", strings.Join(rec.calls, "\n"), strings.Join(want, "\n"))
	}
	if it := find(t, items, KindAction, "Token usage"); !strings.Contains(it.Subtitle, "46M tokens today") {
		t.Errorf("usage subtitle = %q", it.Subtitle)
	}
	for _, it := range items {
		if strings.Contains(it.Title, "odd") {
			t.Errorf("unattachable bg session offered: %q", it.Title)
		}
	}
	s.ReportsURL = "http://127.0.0.1:7337"
	items = Items(s, rec.env())
	rec.calls = nil
	run("Stop report server")
	if !slices.Equal(rec.calls, []string{`call reports.serve {"on":false}`}) {
		t.Errorf("stop calls = %q", rec.calls)
	}
}

// TestUpdateQueryPrefersCheck: the query "update" puts the check above
// the install (field demo orch I3: Enter on the first hit installed).
func TestUpdateQueryPrefersCheck(t *testing.T) {
	items := Items(sampleSnapshot(), (&recorder{}).env())
	best, bestScore := "", -1
	for _, it := range items {
		if !strings.HasPrefix(it.Title, "Update:") {
			continue
		}
		h, ok := matchItem([]string{"update"}, it)
		if ok && h.score > bestScore {
			best, bestScore = it.Title, h.score
		}
	}
	if best != "Update: check for a new release" {
		t.Errorf("best hit for \"update\" = %q", best)
	}
}
