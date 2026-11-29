package form

import (
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

// TestNewFormDirectoryTypingReplacesDefault: the pre-filled directory is
// replaced by the first character typed (not appended to), Backspace clears
// it whole, and moving the cursor first keeps it for editing; the hints say
// so. A stale completion (the field changed meanwhile) is dropped.
func TestNewFormDirectoryTypingReplacesDefault(t *testing.T) {
	home := mkdirs(t, t.TempDir(), "work", "src/x")
	work := filepath.Join(home, "work")

	m := newNew(NewDefaults{Cwd: work}, home)
	drive(t, m, "tab") // name -> directory
	if v := formView(m); !strings.Contains(v, "replaces") {
		t.Errorf("pristine hints do not say typing replaces:\n%s", v)
	}
	drive(t, m, "~/src/x")
	if got := m.dir.Value(); got != "~/src/x" {
		t.Errorf("typing over the default gave %q, want ~/src/x", got)
	}

	m = newNew(NewDefaults{Cwd: work}, home)
	m.focus(fieldDir)
	m.Update(tea.KeyPressMsg{Code: tea.KeyBackspace})
	if got := m.dir.Value(); got != "" {
		t.Errorf("backspace on the default left %q", got)
	}

	m = newNew(NewDefaults{Cwd: work}, home)
	m.focus(fieldDir)
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnd})
	drive(t, m, "/sub")
	if got := m.dir.Value(); got != "~/work/sub" {
		t.Errorf("editing after End gave %q, want ~/work/sub", got)
	}

	m = newNew(NewDefaults{Cwd: work}, home)
	m.focus(fieldDir)
	m.Update(tea.PasteMsg{Content: "/tmp"})
	if got := m.dir.Value(); got != "/tmp" {
		t.Errorf("paste over the default gave %q", got)
	}

	// A completion of input the user has since changed is not applied.
	m.Update(completedMsg{input: "/old", c: completion{value: "/old/"}, ok: true})
	if got := m.dir.Value(); got != "/tmp" {
		t.Errorf("stale completion applied: %q", got)
	}
}

// TestNewFormLongDirShowsTail: unfocused, a path longer than the field
// shows its end.
func TestNewFormLongDirShowsTail(t *testing.T) {
	long := "/home/someone/.claude/jobs/1eda59e7/tmp/v04/ux/r/work"
	m := newNew(NewDefaults{Cwd: long}, "/nowhere")
	m.setSize(40, 0)
	v := formView(m)
	if !strings.Contains(v, "…") || !strings.Contains(v, "/ux/r/work") {
		t.Errorf("unfocused long directory does not show its tail:\n%s", v)
	}
}
