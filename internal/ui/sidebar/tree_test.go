package sidebar

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"charm.land/lipgloss/v2"

	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

// treeSnapshot is sampleSnapshot with a Korean-named orchestrator session
// (index 0) running a team: two running agents, one finished.
func treeSnapshot() rpc.Snapshot {
	s := sampleSnapshot()
	v := &s.Sessions[0]
	v.Name, v.Orchestrate, v.Subagents = "결제 모듈 리팩터링", true, 2
	v.Agents = []rpc.AgentView{
		{ID: "a1", Type: "adhoc:implementer", State: rpc.AgentRunning, Since: t0.Add(-2 * time.Minute)},
		{ID: "a2", Type: "adhoc:tester", State: rpc.AgentRunning, Since: t0.Add(-10 * time.Second)},
		{ID: "a3", Type: "adhoc:reviewer", State: rpc.AgentDone, Since: t0.Add(-5 * time.Second),
			Summary: "검토 결과: 치명적 문제 없음. 경계값 테스트 2건 추가 권장."},
	}
	return s
}

// block returns the plain lines of the list block that starts at the line
// containing name: the row's two lines and what follows.
func block(t *testing.T, out, name string, n int) []string {
	t.Helper()
	lines := strings.Split(plain(out), "\n")
	i, _ := listLine(t, lines, name)
	if i+n > len(lines) {
		t.Fatalf("block of %q runs past the end:\n%s", name, plain(out))
	}
	return lines[i : i+n]
}

// TestAgentTreeRender: the team hangs under its session row, running
// agents with the spinner and their age, finished ones with the done mark;
// roles lose the adhoc namespace and keep their role colour; every line is
// exactly the sidebar width with Korean names, at every width.
func TestAgentTreeRender(t *testing.T) {
	th, ic := theme.ByName("tokyonight"), theme.IconSet("unicode")
	s := treeSnapshot()
	for _, w := range []int{40, 34, 27, 20, 14} {
		out := Render(s, 1, w, 0, th, ic, 2)
		lines := checkBox(t, out, w, 0)
		for i, l := range lines {
			if got := lipgloss.Width(l); got != w {
				t.Errorf("width %d: line %d is %d cells: %q", w, i, got, plain(l))
			}
			if strings.ContainsRune(plain(l), '�') {
				t.Errorf("width %d: a Hangul syllable was split: %q", w, plain(l))
			}
		}
		b := block(t, out, "결", 5)
		if w >= 27 {
			want := []string{"   ├ " + ic.Working[2] + " implementer", "   ├ " + ic.Working[2] + " tester", "   └ ✓ reviewer"}
			for i, prefix := range want {
				if !strings.HasPrefix(b[2+i], prefix) {
					t.Errorf("width %d: tree line %d = %q, want prefix %q", w, i, b[2+i], prefix)
				}
			}
			if !strings.HasSuffix(strings.TrimRight(b[2], " "), "2m") || !strings.HasSuffix(strings.TrimRight(b[3], " "), "10s") {
				t.Errorf("width %d: running agents lack their age:\n%s", w, strings.Join(b, "\n"))
			}
			if strings.HasSuffix(strings.TrimRight(b[4], " "), "now") || strings.HasSuffix(strings.TrimRight(b[4], " "), "s") {
				t.Errorf("width %d: a done agent shows an age in the tree: %q", w, b[4])
			}
			if strings.Contains(strings.Join(b, "\n"), "adhoc:") {
				t.Errorf("width %d: namespace drawn:\n%s", w, strings.Join(b, "\n"))
			}
		}
		// The next session follows the tree.
		if !strings.Contains(plain(out), "inf") {
			t.Errorf("width %d: rows after the tree missing", w)
		}
	}

	// Role colours: the reviewer's name is painted in its role colour.
	out := Render(s, 1, 34, 0, th, ic, 0)
	if want := paint("reviewer", th.Role("adhoc:reviewer"), nil, false, false); !strings.Contains(out, want) {
		t.Errorf("reviewer not drawn in its role colour")
	}
	if th.Role("adhoc:reviewer") == th.Role("adhoc:implementer") {
		t.Fatal("test needs distinct role colours")
	}

	// The selected row's tree carries the selection bar and background.
	sel := strings.Split(Render(s, 0, 34, 0, th, ic, 0), "\n")
	i, _ := listLine(t, sel, "결제")
	for _, l := range sel[i : i+5] {
		if !strings.HasPrefix(plain(l), ic.Bar) {
			t.Errorf("selected tree line without the bar: %q", plain(l))
		}
	}

	// ASCII icons: pure 7-bit tree.
	out = Render(s, 1, 34, 0, th, theme.IconSet("ascii"), 0)
	b := block(t, out, "결제", 5)
	if !strings.HasPrefix(b[2], "   | | implementer") || !strings.HasPrefix(b[4], "   ` v reviewer") {
		t.Errorf("ascii tree:\n%s", strings.Join(b, "\n"))
	}

	// Compact mode collapses the tree into the row's subagent chip.
	out = Render(s, 1, 34, 12, th, ic, 0)
	if strings.Contains(plain(out), "implementer") || !strings.Contains(plain(out), ic.Subagent+"2") {
		t.Errorf("compact mode did not collapse the tree:\n%s", plain(out))
	}
	checkBox(t, out, 34, 12)

	// Hostile agent types cannot draw escapes, and an empty one says agent.
	s.Sessions[0].Agents[0].Type = "adhoc:\x1b[31m구현\x1b[0m"
	s.Sessions[0].Agents[1].Type = ""
	out = Render(s, 1, 34, 0, th, ic, 0)
	if strings.Contains(out, "\x1b[31m") {
		t.Error("escape from the agent type leaked")
	}
	b = block(t, out, "결제", 5)
	if !strings.Contains(b[2], "구현") || !strings.Contains(b[3], "agent") {
		t.Errorf("sanitised roles:\n%s", strings.Join(b, "\n"))
	}
}

// TestAgentTreeManyAgents (review focus 4): a dozen running agents plus
// finished ones show at most maxTreeLines lines ending in "+n more" with
// the right count; the window still fits the height and keeps the
// selected row, and the detail panel lists the team with summaries.
func TestAgentTreeManyAgents(t *testing.T) {
	th, ic := theme.ByName(""), theme.IconSet("unicode")
	s := sampleSnapshot()
	v := &s.Sessions[0]
	for i := range 12 {
		v.Agents = append(v.Agents, rpc.AgentView{ID: fmt.Sprintf("r%02d", i), Type: "adhoc:implementer",
			State: rpc.AgentRunning, Since: t0.Add(-time.Duration(12-i) * time.Minute)})
	}
	for i := range 3 {
		v.Agents = append(v.Agents, rpc.AgentView{ID: fmt.Sprintf("d%d", i), Type: "adhoc:reviewer",
			State: rpc.AgentDone, Since: t0.Add(-time.Duration(i) * time.Second), Summary: fmt.Sprintf("리뷰 %d 통과", i)})
	}
	v.Subagents = 12

	out := Render(s, 1, 34, 0, th, ic, 0)
	b := block(t, out, "api-refactor", 2+maxTreeLines+1)
	for i := 2; i < 2+maxTreeLines-1; i++ {
		if !strings.Contains(b[i], "├") || !strings.Contains(b[i], "implementer") {
			t.Errorf("tree line %d = %q", i-2, b[i])
		}
	}
	if got := strings.TrimRight(b[2+maxTreeLines-1], " "); got != "   └ +12 more" {
		t.Errorf("last tree line = %q, want \"   └ +12 more\"", got)
	}
	if !strings.Contains(b[2+maxTreeLines], "infra-check") {
		t.Errorf("tree is longer than %d lines:\n%s", maxTreeLines, strings.Join(b, "\n"))
	}
	// Exactly maxTreeLines agents: no "+n more".
	four := s
	four.Sessions = append([]rpc.SessionView(nil), s.Sessions...)
	four.Sessions[0].Agents = v.Agents[:maxTreeLines]
	b = block(t, Render(four, 1, 34, 0, th, ic, 0), "api-refactor", 2+maxTreeLines)
	if strings.Contains(strings.Join(b, "\n"), "more") || !strings.Contains(b[len(b)-1], "└") {
		t.Errorf("four agents:\n%s", strings.Join(b, "\n"))
	}

	// Every height: the frame fits, and the selected row stays visible.
	for h := 4; h <= 40; h++ {
		for _, cur := range []int{0, 3} {
			out := Render(s, cur, 34, h, th, ic, 0)
			checkBox(t, out, 34, h)
			name := s.Sessions[cur].Name
			if h >= compactHeight && !strings.Contains(plain(out), name) {
				t.Errorf("height %d: selected %q not visible:\n%s", h, name, plain(out))
			}
		}
	}

	// The detail panel of the selected session lists the team: running
	// agents first, then the finished ones with their summaries, and says
	// how many did not fit.
	out = Render(s, 0, 34, 0, th, ic, 0)
	lines := strings.Split(plain(out), "\n")
	start := -1
	for i, l := range lines {
		if strings.HasPrefix(l, "── agents 15 ") {
			start = i
		}
	}
	if start < 0 {
		t.Fatalf("no agents panel:\n%s", plain(out))
	}
	panel := lines[start : start+panelAgentsMaxLines]
	if !strings.Contains(panel[1], "implementer") || !strings.HasSuffix(strings.TrimRight(panel[1], " "), "12m") {
		t.Errorf("panel first agent = %q", panel[1])
	}
	if got := strings.TrimSpace(panel[len(panel)-1]); got != fmt.Sprintf("+%d more", 15-(panelAgentsMaxLines-2)) {
		t.Errorf("panel last line = %q\n%s", got, strings.Join(panel, "\n"))
	}

	// A team of finished agents only: each with its summary under it.
	s.Sessions[0].Agents = v.Agents[12:]
	s.Sessions[0].LastMessage = "세 리뷰 모두 반영했습니다."
	out = Render(s, 0, 34, 0, th, ic, 0)
	text := plain(out)
	for i := range 3 {
		if !strings.Contains(text, fmt.Sprintf("   리뷰 %d 통과", i)) {
			t.Errorf("summary %d missing:\n%s", i, text)
		}
	}
	if !strings.Contains(text, "── last message") || !strings.Contains(text, "세 리뷰 모두") {
		t.Errorf("last message dropped beside the agents panel:\n%s", text)
	}
}

// TestAgentPanelFitsRoom: the detail panel never exceeds its room and
// keeps the session list's minimum, at every height.
func TestAgentPanelFitsRoom(t *testing.T) {
	th, ic := theme.ByName(""), theme.IconSet("unicode")
	s := treeSnapshot()
	s.Sessions[0].LastMessage = koreanMessage
	p := painter{th: th, ic: ic, w: 30}
	for room := 0; room <= 20; room++ {
		got := p.panel(s.Sessions[0], room)
		if len(got) > room || len(got) > panelAgentsMaxLines {
			t.Errorf("room %d: panel has %d lines", room, len(got))
		}
		for _, l := range got {
			if w := lipgloss.Width(l); w != 30 {
				t.Errorf("room %d: line %d cells: %q", room, w, plain(l))
			}
		}
	}
	for h := 1; h <= 40; h++ {
		out := Render(s, 0, 34, h, th, ic, 0)
		checkBox(t, out, 34, h)
		text := plain(out)
		if !strings.Contains(text, "── agents") {
			continue
		}
		// The list keeps its minimum (minListLines) and the selected row
		// with its whole tree; the section shows at least one agent.
		if !strings.Contains(text, "결제") || !strings.Contains(text, "└ ✓ reviewer") || !strings.Contains(text, "infra-check") {
			t.Errorf("height %d: agents panel squeezed the list:\n%s", h, text)
		}
		lines := strings.Split(text, "\n")
		for i, l := range lines {
			if strings.HasPrefix(l, "── agents") && (i+1 >= len(lines) || !strings.Contains(lines[i+1], "implementer")) {
				t.Errorf("height %d: agents section without an agent:\n%s", h, text)
			}
		}
	}
}

// TestAnimationForRunningAgents: a running agent keeps the spinner turning
// even when its session waits for input (a subagent's permission prompt).
func TestAnimationForRunningAgents(t *testing.T) {
	s := rpc.Snapshot{Sessions: []rpc.SessionView{{ID: "a", State: "idle"}}}
	if got := animSteps(s); got != 0 {
		t.Fatalf("idle: %d", got)
	}
	s.Sessions[0].Agents = []rpc.AgentView{{ID: "x", State: rpc.AgentDone}}
	if got := animSteps(s); got != 0 {
		t.Fatalf("done agent animates: %d", got)
	}
	s.Sessions[0].State = "needs_input"
	s.Sessions[0].Agents = append(s.Sessions[0].Agents, rpc.AgentView{ID: "y", State: rpc.AgentRunning})
	if got := animSteps(s); got != 1 {
		t.Fatalf("running agent: %d, want 1", got)
	}
}

// TestSummaryLine: the panel shows the first content line of an agent's
// result, not the "## Summary" heading every role report opens with.
func TestSummaryLine(t *testing.T) {
	for in, want := range map[string]string{
		"## Summary\nStatus: done. I fixed six bugs": "Status: done. I fixed six bugs",
		"\n\n## Summary\n\n**FAIL.** two bugs":       "FAIL. two bugs",
		"plain result":                               "plain result",
		"## Summary\n**  **\n":                       "",
		"":                                           "",
	} {
		if got := summaryLine(in); got != want {
			t.Errorf("summaryLine(%q) = %q, want %q", in, got, want)
		}
	}
}
