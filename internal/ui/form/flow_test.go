package form

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

// feed sends msg to m and follows its commands synchronously (ticks
// excepted), returning whether the model quit.
func feed(m tea.Model, msgs ...tea.Msg) bool {
	quit := false
	for len(msgs) > 0 {
		var cmd tea.Cmd
		m, cmd = m.Update(msgs[0])
		msgs = msgs[1:]
		if cmd == nil {
			continue
		}
		switch out := cmd().(type) {
		case tea.QuitMsg:
			quit = true
		case flowCreatedMsg, flowActedMsg:
			msgs = append(msgs, out)
		}
	}
	return quit
}

func typed(s string) []tea.Msg {
	var out []tea.Msg
	for _, r := range s {
		out = append(out, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	return out
}

// TestFlowNewForm: the goal is required and may span lines (M-Enter);
// the folder must exist; max workers is a small number (its field shows
// what it limits, the model field that the name goes verbatim to claude
// --model); in-place toggles;
// Enter submits what the fields say, and the form shows the result.
func TestFlowNewForm(t *testing.T) {
	home := t.TempDir()
	proj := filepath.Join(home, "proj")
	if err := os.Mkdir(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	var sent []FlowNewParams
	m := newFlowNew(FlowNewDefaults{Cwd: proj, MaxWorkers: 4, Model: "haiku"}, home, func(p FlowNewParams) (string, error) {
		sent = append(sent, p)
		return "flow 3f2a9c1b started", nil
	})
	if feed(m, tea.KeyPressMsg{Code: tea.KeyEnter}) || len(sent) != 0 || !strings.Contains(m.err, "goal") {
		t.Fatalf("empty goal: err %q, sent %v", m.err, sent)
	}
	feed(m, typed("README에 사용법")...)
	feed(m, tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModAlt})
	feed(m, typed("and tests")...)
	if got := m.goal.Value(); got != "README에 사용법\nand tests" {
		t.Errorf("goal = %q", got)
	}
	v := stripANSI(m.View().Content)
	for _, want := range []string{"New flow", "Goal", "Folder", "~/proj", "Max workers", "4 (config default)", "worktrees", "haiku (config default)"} {
		if !strings.Contains(v, want) {
			t.Errorf("form lacks %q:\n%s", want, v)
		}
	}

	// A bad folder, a bad max workers.
	feed(m, tea.KeyPressMsg{Code: tea.KeyTab})
	m.dir.SetValue("~/missing")
	if feed(m, tea.KeyPressMsg{Code: tea.KeyEnter}) || len(sent) != 0 || !strings.Contains(m.err, "no such directory") {
		t.Fatalf("bad folder: err %q", m.err)
	}
	m.dir.SetValue("~/proj")
	feed(m, tea.KeyPressMsg{Code: tea.KeyTab})
	feed(m, typed("0")...)
	if v := stripANSI(m.View().Content); !strings.Contains(v, "most claude processes this flow runs at once") || !strings.Contains(v, "CPUs/2") {
		t.Errorf("max workers field without its hint:\n%s", v)
	}
	if feed(m, tea.KeyPressMsg{Code: tea.KeyEnter}) || len(sent) != 0 || !strings.Contains(m.err, "max workers") {
		t.Fatalf("bad max workers: err %q", m.err)
	}
	m.maxWorkers.SetValue("2")
	feed(m, tea.KeyPressMsg{Code: tea.KeyTab}, tea.KeyPressMsg{Code: ' ', Text: " "}) // in place
	feed(m, tea.KeyPressMsg{Code: tea.KeyTab})
	feed(m, typed("sonnet")...)
	if v := stripANSI(m.View().Content); !strings.Contains(v, "claude --model") || !strings.Contains(v, "glm-5.3") {
		t.Errorf("model field without its hint:\n%s", v)
	}
	feed(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if len(sent) != 1 {
		t.Fatalf("sent %v", sent)
	}
	want := FlowNewParams{Goal: "README에 사용법\nand tests", Cwd: proj, MaxWorkers: 2, InPlace: true, Model: "sonnet"}
	if sent[0] != want {
		t.Errorf("sent %+v, want %+v", sent[0], want)
	}
	if v := stripANSI(m.View().Content); !strings.Contains(v, "flow 3f2a9c1b started") {
		t.Errorf("result not shown:\n%s", v)
	}
	if !feed(m, tea.KeyPressMsg{Code: 'x', Text: "x"}) {
		t.Error("a key after the result does not close the form")
	}

	// A create error stays on screen; Esc cancels.
	m2 := newFlowNew(FlowNewDefaults{Cwd: proj}, home, func(FlowNewParams) (string, error) {
		return "", errors.New("daemon not reachable")
	})
	feed(m2, typed("goal")...)
	if feed(m2, tea.KeyPressMsg{Code: tea.KeyEnter}) || !strings.Contains(stripANSI(m2.View().Content), "daemon not reachable") {
		t.Errorf("create error: %q", m2.err)
	}
	if !feed(m2, tea.KeyPressMsg{Code: tea.KeyEscape}) {
		t.Error("esc did not cancel")
	}
	for i, l := range strings.Split(stripANSI(m2.View().Content), "\n") {
		if w := lipgloss.Width(l); w > 80 {
			t.Errorf("line %d is %d cells wide", i, w)
		}
	}
}

// TestFlowActionForm: a confirmed action runs only after yes (No is the
// default); its result shows and closes; an error stays until a key;
// an unconfirmed action runs at once; text is cleaned.
func TestFlowActionForm(t *testing.T) {
	runs := 0
	a := FlowAction{
		Title:   "Approve \x1b[31mtask",
		Lines:   []string{"Task rm-build was denied:", "  Bash: rm -rf build\x07"},
		Confirm: true,
		Run:     func() (string, error) { runs++; return "approved; the runner re-runs the task", nil },
	}
	m := newFlowAction(a)
	if cmd := m.Init(); cmd != nil {
		t.Error("a confirmed action started before the answer")
	}
	raw := m.View().Content
	v := stripANSI(raw)
	if strings.Contains(raw, "\x1b[31mtask") || strings.Contains(raw, "\x07") || !strings.Contains(v, "Bash: rm -rf build") {
		t.Errorf("view not cleaned:\n%q", v)
	}
	if !feed(m, tea.KeyPressMsg{Code: tea.KeyEnter}) || runs != 0 {
		t.Fatalf("enter on the default No: runs %d", runs)
	}
	m = newFlowAction(a)
	feed(m, tea.KeyPressMsg{Code: 'y', Text: "y"})
	if runs != 1 || !strings.Contains(stripANSI(m.View().Content), "approved; the runner re-runs the task") {
		t.Fatalf("yes: runs %d, view:\n%s", runs, stripANSI(m.View().Content))
	}

	a.Confirm = false
	a.Run = func() (string, error) { runs++; return "", errors.New("flow 3f2a is running") }
	m = newFlowAction(a)
	msg := m.Init()()
	if feed(m, msg) || runs != 2 || !strings.Contains(stripANSI(m.View().Content), "flow 3f2a is running") {
		t.Fatalf("error: runs %d, view:\n%s", runs, stripANSI(m.View().Content))
	}
	if !feed(m, tea.KeyPressMsg{Code: 'x', Text: "x"}) {
		t.Error("a key does not close the error")
	}
}

// TestFlowActionKeepsButtons: a body taller than the popup is cut with a
// "…" line, so Yes/No and the key hints stay visible (field demo flow I2:
// a 4-line goal pushed them out of the popup).
func TestFlowActionKeepsButtons(t *testing.T) {
	long := strings.Repeat("goal words that wrap ", 20)
	a := FlowAction{Title: "Approve task t1 of flow f1", Confirm: true,
		Lines: []string{"Flow f1: " + long, "", "Task t1 (implementer) was denied:", "  Bash: chmod +x scripts/hello.sh",
			"", "Approving allows, for every implementer worker of this flow:", "  Bash(chmod +x scripts/hello.sh)",
			"", "The task then resumes its own session. The guard hook still denies destructive and remote commands."},
		Run: func() (string, error) { return "ok", nil }}
	// 16 rows: the form inside the 76x18 popup's border; the rule being
	// approved stays when blank lines can go (field demo flow N2).
	for _, h := range []int{18, 16} {
		m := newFlowAction(a)
		feed(m, tea.WindowSizeMsg{Width: 74, Height: h})
		v := stripANSI(m.View().Content)
		lines := strings.Split(strings.TrimRight(v, "\n"), "\n")
		if len(lines) > h {
			t.Errorf("view is %d lines in a %d-row popup:\n%s", len(lines), h, v)
		}
		for _, want := range []string{"Yes", "No", "y yes", "…", "Bash: chmod +x scripts/hello.sh", "Bash(chmod +x scripts/hello.sh)",
			"for every implementer worker"} {
			if !strings.Contains(v, want) {
				t.Errorf("%d rows: view lacks %q:\n%s", h, want, v)
			}
		}
	}
}
