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

func flowsSnapshot() rpc.Snapshot {
	s := sampleSnapshot()
	s.Flows = []rpc.FlowView{
		{ID: "3f2a9c1b", Goal: "README에 사용법을 추가하고 add 함수와 테스트를 작성해\x1b[2J", Cwd: "/home/u/src/calc",
			State: "running", Detail: "level 2", Done: 2, Total: 5, Running: true,
			Created: t0.Add(-2 * time.Minute), Updated: t0,
			Tasks: []rpc.FlowTaskView{
				{ID: "scan-readme", Title: "Read the README", Role: "explorer", Kind: "read", State: "done", Attempt: 1, Detail: "found 3 sections", Session: true},
				{ID: "plan-tests", Role: "planner", Kind: "read", State: "done", Attempt: 1, Session: true},
				{ID: "add-func", Title: "Write add()", Role: "implementer", Kind: "write", State: "running", Attempt: 2,
					Detail: "tool Edit \x1b]0;pwn\a", Started: t0.Add(-30 * time.Second), Session: true},
				{ID: "rm-build", Role: "implementer", Kind: "write", State: "needs_approval", Attempt: 1,
					Detail: "denied Bash: rm -rf build", Approve: []string{"Bash(rm -rf build)"}, Session: true},
				{ID: "docs", Role: "reporter", Kind: "write", State: "pending"},
			}},
		{ID: "77aa00bb", Goal: "fix the flaky test", Cwd: "/home/u/src/api", State: "done", Done: 3, Total: 3,
			Created: t0.Add(-3 * time.Hour), Updated: t0.Add(-3*time.Hour + 4*time.Minute),
			Tasks: []rpc.FlowTaskView{{ID: "hidden-task", Role: "tester", State: "done"}}},
		{ID: "cc11", Goal: "migrate configs", Cwd: "/home/u", State: "failed", Error: "task merge failed: conflict",
			Done: 0, Total: 1, Created: t0.Add(-time.Hour), Updated: t0.Add(-50 * time.Minute),
			Tasks: []rpc.FlowTaskView{{ID: "merge", Role: "implementer", State: "failed", Attempt: 2, Session: true,
				Started: t0.Add(-55 * time.Minute), Ended: t0.Add(-50 * time.Minute)}}},
	}
	return s
}

func flowsModel(t *testing.T, w, h int) (*model, *[][]string) {
	t.Helper()
	m := newModel(t, nil, w, h)
	var started [][]string
	m.pop = popupEnv{
		socket: "adhoc-test-x",
		bin:    "/usr/bin/adhoc",
		start:  func(argv []string) error { started = append(started, argv); return nil },
		size:   func(string) (int, int, error) { return 120, 40, nil },
	}
	m.apply(flowsSnapshot())
	return m, &started
}

// lastPopup is the shell command of the last popup started.
func lastPopup(t *testing.T, started *[][]string) string {
	t.Helper()
	if len(*started) == 0 {
		t.Fatal("no popup started")
	}
	argv := (*started)[len(*started)-1]
	return argv[len(argv)-1]
}

// TestRenderFlows: the Flows tab lists the flows newest first with their
// state icon, progress bar, counts, state and age; unfinished flows show
// their tasks (role, attempt, the approval highlight), done ones are
// folded; the panel describes the selection; model text is cleaned;
// every line fits, with unicode or ascii icons and in the compact layout.
func TestRenderFlows(t *testing.T) {
	m, _ := flowsModel(t, 36, 44)
	lines := checkBox(t, m.View().Content, 36, 44)
	if l := plain(lines[3]); !strings.Contains(l, "Sessions") || !strings.Contains(l, "Flows") || strings.Contains(l, "Hosts") {
		t.Errorf("sessions tab line = %q", l)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if m.tab != rpc.TabFlows {
		t.Fatalf("Tab without hosts -> %q, want flows", m.tab)
	}
	out := m.View().Content
	lines = checkBox(t, out, 36, 44)
	text := plain(out)
	if l := plain(lines[3]); !strings.Contains(l, "Flows 3!") {
		t.Errorf("flows tab line = %q", l)
	}
	if strings.Contains(out, "\x1b[2J") || strings.Contains(out, "\x1b]0;pwn") {
		t.Error("model text drawn with its escape sequences")
	}
	goal := lineWith(t, lines, "README")
	if !strings.Contains(goal, "▾") || !strings.HasPrefix(strings.TrimSpace(goal), "▌") {
		t.Errorf("running flow row = %q (want unfolded and selected)", goal)
	}
	if l := lineWith(t, lines, "2/5"); !strings.Contains(l, "▰▰▱▱▱ 2/5 · running · 2m") {
		t.Errorf("progress line = %q", l)
	}
	if l := lineWith(t, lines, "rm-build"); !strings.Contains(l, "! rm-build") || !strings.Contains(l, "approve") {
		t.Errorf("approval task row = %q", l)
	}
	if l := lineWith(t, lines, "add-func"); !strings.Contains(l, "×2") || !strings.Contains(l, "implementer") {
		t.Errorf("retried task row = %q", l)
	}
	if l := lineWith(t, lines, "scan-readme"); !strings.Contains(l, "✓ scan-readme") || !strings.Contains(l, "explorer") {
		t.Errorf("done task row = %q", l)
	}
	if l := lineWith(t, lines, "docs"); !strings.Contains(l, "○ docs") {
		t.Errorf("pending task row = %q", l)
	}
	// The done flow is folded: its tasks are hidden; it ran 4 minutes.
	if l := lineWith(t, lines, "fix the flaky"); !strings.Contains(l, "▸ ✓") {
		t.Errorf("done flow row = %q", l)
	}
	if strings.Contains(text, "hidden-task") {
		t.Error("a done flow's tasks are shown")
	}
	if l := lineWith(t, lines, "3/3"); !strings.Contains(l, "▰▰▰▰▰ 3/3 · done · 4m") {
		t.Errorf("done progress = %q", l)
	}
	if l := lineWith(t, lines, "0/1"); !strings.Contains(l, "failed") {
		t.Errorf("failed flow = %q", l)
	}
	// Panel of the selected flow, footer.
	for _, want := range []string{"flow 3f2a9c1b", "~/src/calc", "running · 2/5 tasks · 2m", "level 2", "enter follow", "a approve"} {
		if !strings.Contains(text, want) {
			t.Errorf("flows tab lacks %q:\n%s", want, text)
		}
	}

	// A task waiting for approval: the panel names the rule 'a' adds.
	m.flowCursor = "t:3f2a9c1b/rm-build"
	text = plain(m.View().Content)
	for _, want := range []string{"implementer · write · try 1", "needs approval", "a allows Bash(rm -rf build)", "P promote"} {
		if !strings.Contains(text, want) {
			t.Errorf("rm-build panel lacks %q:\n%s", want, text)
		}
	}
	// A running task's live activity, cleaned.
	m.flowCursor = "t:3f2a9c1b/add-func"
	text = plain(m.View().Content)
	if !strings.Contains(text, "tool Edit") || !strings.Contains(text, "running · 30s") {
		t.Errorf("add-func panel:\n%s", text)
	}
	// The failed flow's error.
	m.flowCursor = "f:cc11"
	if text = plain(m.View().Content); !strings.Contains(text, "task merge failed: conflict") {
		t.Errorf("failed flow panel:\n%s", text)
	}

	// ASCII icons, a narrow sidebar, the compact layout.
	m.icons = theme.IconSet("ascii")
	m.width = 22
	lines = checkBox(t, m.View().Content, 22, 44)
	if l := lineWith(t, lines, "2/5"); !strings.Contains(l, "##--- 2/5") {
		t.Errorf("ascii progress = %q", l)
	}
	m.icons = theme.IconSet("unicode")
	m.width, m.height = 36, 14
	lines = checkBox(t, m.View().Content, 36, 14)
	if l := lineWith(t, lines, "flaky"); !strings.HasSuffix(strings.TrimRight(l, " "), "3/3") {
		t.Errorf("compact flow row = %q", l)
	}

	// No flows: the empty state says how to start one.
	e := newModel(t, nil, 36, 30)
	e.apply(sampleSnapshot())
	e.setTab(rpc.TabFlows)
	out = e.View().Content
	checkBox(t, out, 36, 30)
	if text := plain(out); !strings.Contains(text, "no flows yet") || !strings.Contains(text, "N for a new flow") {
		t.Errorf("empty flows tab:\n%s", text)
	}
}

// TestFlowsTabKeys: Enter follows the flow (or the selected task) in a
// popup; a approves through the approve form (the flow row: its first
// waiting task), c cancels (asks first) only an unfinished flow, P
// promotes a stopped task's worker, R resumes a stopped flow, N opens
// the new-flow form, Space and h/l fold, '/' filters, Tab cycles.
func TestFlowsTabKeys(t *testing.T) {
	m, started := flowsModel(t, 40, 44)
	m.setTab(rpc.TabFlows)

	run(press(m, "enter"))
	if p := lastPopup(t, started); !strings.Contains(p, "flow show 3f2a9c1b --follow") || strings.Contains(p, "--task") {
		t.Errorf("enter on a flow = %q", p)
	}
	press(m, "j", "j", "j") // add-func
	if m.flowCursor != "t:3f2a9c1b/add-func" {
		t.Fatalf("cursor = %q", m.flowCursor)
	}
	run(press(m, "enter"))
	if p := lastPopup(t, started); !strings.Contains(p, "flow show 3f2a9c1b --follow --task add-func") {
		t.Errorf("enter on a task = %q", p)
	}
	n := len(*started)
	press(m, "P")
	if len(*started) != n || !strings.Contains(m.flash, "is running") {
		t.Errorf("P on a running task: popups %d, flash %q", len(*started)-n, m.flash)
	}
	press(m, "a")
	if len(*started) != n || !strings.Contains(m.flash, "nothing waits") {
		t.Errorf("a on a running task: flash %q", m.flash)
	}

	// a on the flow row approves its waiting task.
	m.flowCursor = "f:3f2a9c1b"
	run(press(m, "a"))
	if p := lastPopup(t, started); !strings.Contains(p, "form flow approve 3f2a9c1b rm-build") {
		t.Errorf("a on the flow = %q", p)
	}
	// A denial without a default rule: the flash names the CLI.
	s := flowsSnapshot()
	s.Flows[0].Tasks[3].NeedsRule, s.Flows[0].Tasks[3].Approve = true, nil
	m.apply(s)
	n = len(*started)
	press(m, "a")
	if len(*started) != n || !strings.Contains(m.flash, "--rule") {
		t.Errorf("a with NeedsRule: flash %q", m.flash)
	}
	m.apply(flowsSnapshot())

	run(press(m, "c"))
	if p := lastPopup(t, started); !strings.Contains(p, "form flow cancel 3f2a9c1b") {
		t.Errorf("c = %q", p)
	}
	n = len(*started)
	press(m, "R")
	if len(*started) != n || !strings.Contains(m.flash, "running") {
		t.Errorf("R on a running flow: flash %q", m.flash)
	}
	run(press(m, "N"))
	if p := lastPopup(t, started); !strings.Contains(p, "form flow-new") {
		t.Errorf("N = %q", p)
	}

	// The done flow: c says so; the failed one resumes, its task promotes.
	m.flowCursor = "f:77aa00bb"
	n = len(*started)
	press(m, "c")
	if len(*started) != n || !strings.Contains(m.flash, "is done") {
		t.Errorf("c on a done flow: flash %q", m.flash)
	}
	press(m, "l") // unfold the done flow
	if text := plain(m.View().Content); !strings.Contains(text, "hidden-task") {
		t.Error("l did not unfold the done flow")
	}
	press(m, "j")
	if m.flowCursor != "t:77aa00bb/hidden-task" {
		t.Errorf("cursor after unfold = %q", m.flowCursor)
	}
	press(m, "h") // fold: the cursor goes back to the flow
	if m.flowCursor != "f:77aa00bb" {
		t.Errorf("cursor after fold = %q", m.flowCursor)
	}
	m.flowCursor = "f:cc11"
	run(press(m, "R"))
	if p := lastPopup(t, started); !strings.Contains(p, "form flow resume cc11") {
		t.Errorf("R = %q", p)
	}
	run(press(m, "j", "P"))
	if p := lastPopup(t, started); !strings.Contains(p, "form flow promote cc11 merge") {
		t.Errorf("P = %q", p)
	}
	press(m, " ") // Space on a task folds its flow
	if m.flowCursor != "f:cc11" || slices.ContainsFunc(m.flowRows(), func(r flowRow) bool { return r.flow == 2 && r.task >= 0 }) {
		t.Errorf("space did not fold cc11 (cursor %q)", m.flowCursor)
	}

	// Filter by goal, then by task id.
	press(m, "/")
	typeText(m, "flaky")
	if rows := m.flowRows(); len(rows) != 1 || m.snap.Flows[rows[0].flow].ID != "77aa00bb" {
		t.Errorf("filter flaky rows = %+v", rows)
	}
	press(m, "esc")
	press(m, "/")
	typeText(m, "rm-build")
	if rows := m.flowRows(); len(rows) == 0 || m.snap.Flows[rows[0].flow].ID != "3f2a9c1b" {
		t.Errorf("filter by task rows = %+v", rows)
	}
	press(m, "esc", "esc")

	// Popup titles and commands are escaped for tmux.
	evil := flowsSnapshot()
	evil.Flows[0].Goal = "#(touch /tmp/pwn) goal"
	m.apply(evil)
	m.flowCursor = "f:3f2a9c1b"
	run(press(m, "enter"))
	argv := (*started)[len(*started)-1]
	if title := argv[slices.Index(argv, "-T")+1]; strings.Contains(title, "#(") && !strings.Contains(title, "##(") {
		t.Errorf("unescaped popup title %q", title)
	}

	// Tab cycles Sessions -> Flows -> Sessions without hosts, and through
	// Hosts with them; Shift+Tab goes back.
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if m.tab != rpc.TabSessions {
		t.Errorf("Tab from flows -> %q", m.tab)
	}
	hs := hostsSnapshot()
	hs.Flows = flowsSnapshot().Flows
	m.apply(hs)
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if m.tab != rpc.TabFlows {
		t.Errorf("Tab Tab with hosts -> %q", m.tab)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	if m.tab != rpc.TabHosts {
		t.Errorf("Shift+Tab from flows -> %q", m.tab)
	}
}

// TestFlowsTabFollowsDaemon: a focus request for the Flows tab (the
// palette's "Flows", `adhoc focus flows`) switches to it; a click on the
// tab label too; a double click on a flow follows it.
func TestFlowsTabFollowsDaemon(t *testing.T) {
	m, started := flowsModel(t, 36, 40)
	s := flowsSnapshot()
	s.Tab, s.TabSeq = rpc.TabFlows, 3
	m.apply(s)
	if m.tab != rpc.TabFlows {
		t.Fatalf("tab = %q after a flows focus request", m.tab)
	}
	m.setTab(rpc.TabSessions)
	lines := strings.Split(plain(m.View().Content), "\n")
	x := strings.Index(lines[3], "Flows")
	m.Update(tea.MouseClickMsg{X: x + 1, Y: 3, Button: tea.MouseLeft})
	if m.tab != rpc.TabFlows {
		t.Fatalf("click on the Flows label: tab %q", m.tab)
	}
	lines = strings.Split(plain(m.View().Content), "\n")
	y := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, "flaky") })
	m.Update(tea.MouseClickMsg{X: 5, Y: y, Button: tea.MouseLeft})
	_, cmd := m.Update(tea.MouseClickMsg{X: 5, Y: y, Button: tea.MouseLeft})
	run(cmd)
	if p := lastPopup(t, started); !strings.Contains(p, "flow show 77aa00bb --follow") {
		t.Errorf("double click = %q", p)
	}
}

func TestProgressBar(t *testing.T) {
	p := painter{th: theme.ByName(""), ic: theme.IconSet("unicode")}
	for _, c := range []struct {
		done, total int
		want        string
	}{{0, 0, "▱▱▱▱▱"}, {0, 4, "▱▱▱▱▱"}, {1, 30, "▰▱▱▱▱"}, {3, 5, "▰▰▰▱▱"}, {29, 30, "▰▰▰▰▱"}, {5, 5, "▰▰▰▰▰"}} {
		var b strings.Builder
		for _, sg := range p.progressBar(c.done, c.total) {
			b.WriteString(sg.text)
		}
		if b.String() != c.want {
			t.Errorf("progressBar(%d, %d) = %q, want %q", c.done, c.total, b.String(), c.want)
		}
	}
}
