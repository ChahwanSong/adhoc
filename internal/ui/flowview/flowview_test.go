package flowview

import (
	"errors"
	"regexp"
	"strings"
	"sync"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

var ansiRE = regexp.MustCompile(`\x1b\[[0-9;:]*[A-Za-z]`)

func plain(s string) string { return ansiRE.ReplaceAllString(s, "") }

type fakeSource struct {
	mu    sync.Mutex
	flow  Flow
	err   error
	tails map[string][]string
	asked []string
}

func (f *fakeSource) source() Source {
	return Source{
		Load: func() (Flow, error) { f.mu.Lock(); defer f.mu.Unlock(); return f.flow, f.err },
		Tail: func(task string, n int) ([]string, string) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.asked = append(f.asked, task)
			return f.tails[task], "work"
		},
	}
}

func sample() *fakeSource {
	return &fakeSource{
		flow: Flow{ID: "3f2a9c1b", State: "running", Goal: "README에 사용법 \x1b[2J추가", Done: 1, Total: 3, Running: true,
			Tasks: []Task{
				{ID: "scan", Role: "explorer", State: "done", Attempt: 1, Detail: "found it"},
				{ID: "edit", Role: "implementer", State: "running", Attempt: 2, Detail: "tool Edit"},
				{ID: "rm", Role: "implementer", State: "needs_approval", Detail: "denied Bash: rm -rf build"},
			}},
		tails: map[string][]string{
			"edit": {"  started (model haiku)", "  tool Edit", "  writing \x1b]0;title\x07add()\x1b[31m red"},
			"rm":   {"  denied Bash: rm -rf build"},
		},
	}
}

// step delivers msg and, when the model answers with a load, runs it
// (ticks are not followed).
func step(m *Model, msg tea.Msg) tea.Cmd {
	_, cmd := m.Update(msg)
	return cmd
}

// TestFlowViewLive: the view loads the flow, selects the running task
// and shows its log tail cleaned; j selects the next task and loads its
// log at once; every line fits; q quits.
func TestFlowViewLive(t *testing.T) {
	src := sample()
	m := New(src.source(), "", theme.ByName(""))
	m.Update(tea.WindowSizeMsg{Width: 60, Height: 16})
	step(m, m.Init()())
	out := m.View().Content
	lines := strings.Split(out, "\n")
	if len(lines) != 16 {
		t.Errorf("%d lines, want 16", len(lines))
	}
	for i, l := range lines {
		if w := lipgloss.Width(l); w > 60 {
			t.Errorf("line %d is %d cells: %q", i, w, plain(l))
		}
	}
	text := plain(out)
	for _, want := range []string{"flow 3f2a9c1b", "running", "1/3 tasks", "runner active", "› ", "edit", "try 2",
		"log: edit (work)", "tool Edit", "writing add() red", "q close"} {
		if !strings.Contains(text, want) {
			t.Errorf("view lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(out, "\x1b[2J") || strings.Contains(out, "\x1b]0;") || strings.Contains(out, "\x07") {
		t.Errorf("model text drawn with escapes: %q", out)
	}
	if m.sel != "edit" {
		t.Errorf("default selection = %q, want the running task", m.sel)
	}

	cmd := step(m, tea.KeyPressMsg{Code: 'j', Text: "j"})
	if cmd == nil {
		t.Fatal("j loaded nothing")
	}
	step(m, cmd())
	if text := plain(m.View().Content); !strings.Contains(text, "log: rm") || !strings.Contains(text, "denied Bash: rm -rf build") {
		t.Errorf("after j:\n%s", text)
	}
	// A refresh keeps the user's choice even when another task runs.
	step(m, m.load()())
	if m.sel != "rm" {
		t.Errorf("refresh moved the selection to %q", m.sel)
	}
	if _, cmd := m.Update(tea.KeyPressMsg{Code: 'q', Text: "q"}); cmd == nil {
		t.Error("q did not quit")
	} else if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Error("q did not quit")
	}
}

// TestFlowViewInterrupted: an interrupted task (stopped with its flow)
// is drawn stopped, not with a spinner, and is selected first (field
// demo flow N4).
func TestFlowViewInterrupted(t *testing.T) {
	src := &fakeSource{flow: Flow{ID: "f1", State: "budget_exhausted", Total: 2, Tasks: []Task{
		{ID: "scan", Role: "explorer", State: "done"},
		{ID: "edit", Role: "implementer", State: "interrupted"},
	}}}
	m := New(src.source(), "", theme.ByName(""))
	m.Update(tea.WindowSizeMsg{Width: 60, Height: 12})
	step(m, m.Init()())
	text := plain(m.View().Content)
	if m.sel != "edit" || !strings.Contains(text, "■ edit") || !strings.Contains(text, "interrupted") {
		t.Errorf("selection %q:\n%s", m.sel, text)
	}
	if strings.ContainsAny(text, "⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏") || strings.Contains(text, "running") {
		t.Errorf("a stopped task drawn running:\n%s", text)
	}
}

// TestFlowViewStartsOnTask: --task selects that task; a load error is
// shown without losing the last state.
func TestFlowViewStartsOnTask(t *testing.T) {
	src := sample()
	m := New(src.source(), "scan", theme.ByName(""))
	step(m, m.Init()())
	if m.sel != "scan" || !strings.Contains(plain(m.View().Content), "log: scan") {
		t.Errorf("selection = %q", m.sel)
	}
	if !strings.Contains(plain(m.View().Content), "(no log yet)") {
		t.Error("a task without a log does not say so")
	}
	src.mu.Lock()
	src.err = errors.New("database is locked")
	src.mu.Unlock()
	step(m, m.load()())
	if text := plain(m.View().Content); !strings.Contains(text, "database is locked") || !strings.Contains(text, "flow 3f2a9c1b") {
		t.Errorf("load error view:\n%s", text)
	}
	// Unknown task: falls back to the default choice.
	m2 := New(src.source(), "nope", theme.ByName(""))
	src.mu.Lock()
	src.err = nil
	src.mu.Unlock()
	step(m2, m2.Init()())
	if m2.sel != "edit" {
		t.Errorf("unknown --task: selection %q", m2.sel)
	}
}
