package form

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

// TestNewFormShowsWorktreeTarget: the worktree row and the trust question
// show where the worktree really goes (v0.10 [worktree] root): a
// placeholder under the root while the lookup is pending or failed, the
// real ~-shortened path once it answers, and .adhoc/worktrees/<slug> when
// worktrees stay in the repository. Control characters in the answer are
// not drawn.
func TestNewFormShowsWorktreeTarget(t *testing.T) {
	home := mkdirs(t, t.TempDir(), "src/api")
	repo := filepath.Join(home, "src", "api")
	root := filepath.Join(home, ".local", "share", "adhoc", "worktrees")
	check := func(dir string) string {
		if dir == repo {
			return repo
		}
		return ""
	}
	open := func(d NewDefaults) (*newModel, tea.Cmd) {
		d.Cwd = repo
		m := newNew(d, home)
		m.setSize(140, 0)
		m.repoCheck = check
		cmd := m.Init()
		if cmd == nil {
			t.Fatal("Init did not check the repository")
		}
		m.name.SetValue("Fix login")
		m.worktree = true
		return m, cmd
	}
	// row is the worktree row and the target line under it.
	row := func(m *newModel) string {
		lines := strings.Split(formView(m), "\n")
		for i, l := range lines {
			if strings.Contains(l, "Worktree") && i+1 < len(lines) {
				return l + "\n" + lines[i+1]
			}
		}
		return ""
	}

	t.Run("pending then answered", func(t *testing.T) {
		var asked []string
		m, cmd := open(NewDefaults{WorktreeRoot: root, WorktreeDir: func(dir string) (string, error) {
			asked = append(asked, dir)
			return filepath.Join(root, "api-0123abcd"), nil
		}})
		if r := m.worktreeTarget("Fix-login"); r != "~/.local/share/adhoc/worktrees/<repo>-…/Fix-login" {
			t.Errorf("pending target = %q", r)
		}
		m.Update(cmd())
		if len(asked) != 1 || asked[0] != repo {
			t.Errorf("WorktreeDir asked for %q", asked)
		}
		if r := row(m); !strings.Contains(r, "[x] on adhoc/Fix-login") || !strings.Contains(r, "→ ~/.local/share/adhoc/worktrees/api-0123abcd/Fix-login") {
			t.Errorf("answered row:\n%s", formView(m))
		}
		// The trust question names the same place.
		m.pending.Cwd, m.pending.Worktree, m.step = repo, true, stepTrust
		if v := formView(m); !strings.Contains(v, "new worktree:\n") || !strings.Contains(v, "  ~/.local/share/adhoc/worktrees/api-0123abcd/Fix-login)") {
			t.Errorf("trust question:\n%s", v)
		}
	})

	t.Run("error keeps the placeholder", func(t *testing.T) {
		m, cmd := open(NewDefaults{WorktreeRoot: root, WorktreeDir: func(string) (string, error) {
			return "", errors.New("git: timeout")
		}})
		m.Update(cmd())
		if r := row(m); !strings.Contains(r, "→ ~/.local/share/adhoc/worktrees/api-…/Fix-login") {
			t.Errorf("row after an error:\n%s", formView(m))
		}
	})

	t.Run("repo layout", func(t *testing.T) {
		m, cmd := open(NewDefaults{})
		m.Update(cmd())
		if r := row(m); !strings.Contains(r, "[x] on adhoc/Fix-login") || !strings.Contains(r, "→ .adhoc/worktrees/Fix-login") {
			t.Errorf("repo layout row:\n%s", formView(m))
		}
	})

	t.Run("hostile path", func(t *testing.T) {
		m, cmd := open(NewDefaults{WorktreeRoot: root, WorktreeDir: func(string) (string, error) {
			return "/wt/x\x1b]52;c;AAAA\x07y", nil
		}})
		m.Update(cmd())
		if v := formView(m); strings.ContainsAny(v, "\x07") || strings.Contains(v, "\x1b]52") {
			t.Errorf("control characters drawn: %q", v)
		}
	})

	t.Run("long target keeps its head and tail", func(t *testing.T) {
		deep := filepath.Join(root, strings.Repeat("very-long-directory/", 8), "api-0123abcd")
		m, cmd := open(NewDefaults{WorktreeRoot: root, WorktreeDir: func(string) (string, error) { return deep, nil }})
		m.Update(cmd())
		m.setSize(64, 0)
		r := row(m)
		if !strings.Contains(r, "[x] on adhoc/Fix-login") || !strings.Contains(r, "→ ~/.local/") ||
			!strings.Contains(r, "…") || !strings.Contains(r, "/api-0123abcd/Fix-login") {
			t.Errorf("long row:\n%s", formView(m))
		}
		// The trust question fits the popup too, cut in the middle.
		m.pending.Cwd, m.pending.Worktree, m.step = deep, true, stepTrust
		for _, l := range strings.Split(formView(m), "\n") {
			if w := len([]rune(l)); w > 64 {
				t.Errorf("trust line wider than the popup (%d): %q", w, l)
			}
		}
		if v := formView(m); !strings.Contains(v, "/api-0123abcd/Fix-login)") {
			t.Errorf("trust question lost the tail:\n%s", v)
		}
	})
}
