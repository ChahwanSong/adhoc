package form

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/ChahwanSong/adhoc/internal/gitx"
	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// settle delivers the pending repository check of m (its repoCheck is a
// synchronous stub in tests).
func settle(m *newModel) {
	if m.repoFor != "" && m.repoRoot == "" {
		m.Update(repoMsg{dir: m.repoFor, root: m.repoCheck(m.repoFor)})
	}
}

// TestNewFormWorktree: the worktree option shows only for a directory in a
// git work tree; turning it on adds the base field and sends Worktree and
// Base with session.new.
func TestNewFormWorktree(t *testing.T) {
	home := mkdirs(t, t.TempDir(), "repo/pkg", "plain")
	repo := filepath.Join(home, "repo")
	var sent []rpc.NewParams
	m := newNew(NewDefaults{Cwd: filepath.Join(repo, "pkg")}, home)
	m.repoCheck = func(dir string) string {
		if dir == repo || strings.HasPrefix(dir, repo+"/") {
			return repo
		}
		return ""
	}
	m.create = func(p rpc.NewParams) error { sent = append(sent, p); return nil }
	if c := m.Init(); c == nil {
		t.Fatal("Init did not check the repository")
	}
	settle(m)
	if v := formView(m); !strings.Contains(v, "Worktree") || !strings.Contains(v, "[ ] off") || strings.Contains(v, "Base") {
		t.Fatalf("worktree row missing or base shown:\n%s", v)
	}
	m.name.SetValue("Fix login")
	m.focus(fieldWorktree)
	m.Update(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	if !m.worktree {
		t.Fatal("space did not turn the worktree on")
	}
	v := formView(m)
	if !strings.Contains(v, "[x] on adhoc/Fix-login") || !strings.Contains(v, "→ .adhoc/worktrees/Fix-login") || !strings.Contains(v, "Base") {
		t.Fatalf("worktree on:\n%s", v)
	}
	drive(t, m, "tab")
	if m.field != fieldBase {
		t.Fatalf("tab from the worktree row: field %d", m.field)
	}
	drive(t, m, "main", "enter")
	if len(sent) != 1 || !sent[0].Worktree || sent[0].Base != "main" || sent[0].Cwd != filepath.Join(repo, "pkg") {
		t.Fatalf("sent = %+v", sent)
	}

	// A directory outside any repository: no option, no worktree.
	sent = nil
	m.step = stepForm
	m.focus(fieldDir)
	m.setDir("~/plain")
	m.dirEdited()
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnd})
	settle(m)
	if v := formView(m); strings.Contains(v, "Worktree") {
		t.Errorf("worktree row outside a repository:\n%s", v)
	}
	// The worktree was asked for: say it cannot be, then create a plain
	// session on the next Enter.
	drive(t, m, "enter")
	if len(sent) != 0 || m.worktree || !strings.Contains(m.err, "not in a git repository") {
		t.Fatalf("outside a repository: sent %+v, worktree %v, err %q", sent, m.worktree, m.err)
	}
	drive(t, m, "enter")
	if len(sent) != 1 || sent[0].Worktree || sent[0].Base != "" {
		t.Fatalf("sent outside a repository = %+v", sent)
	}
}

// fakeRemoval records RemoveWorktree calls of the kill form.
type fakeRemoval struct {
	calls []bool // force flags
	errs  []error
}

func (f *fakeRemoval) remove(path string, force bool) (gitx.RemoveResult, error) {
	f.calls = append(f.calls, force)
	var err error
	if len(f.errs) > 0 {
		err, f.errs = f.errs[0], f.errs[1:]
	}
	return gitx.RemoveResult{Branch: "adhoc/x"}, err
}

// runKill feeds keys to the kill form and runs its commands.
func runKill(m *killModel, keys ...string) bool {
	quit := false
	for _, k := range keys {
		msgs := []tea.Msg{key(k)}
		if len(k) > 1 && k != "enter" && k != "esc" {
			msgs = msgs[:0]
			for _, r := range k {
				msgs = append(msgs, tea.KeyPressMsg{Code: r, Text: string(r)})
			}
		}
		for len(msgs) > 0 {
			_, cmd := m.Update(msgs[0])
			msgs = msgs[1:]
			if cmd == nil {
				continue
			}
			switch out := cmd().(type) {
			case tea.QuitMsg:
				quit = true
			case killedMsg, removedMsg:
				msgs = append(msgs, out)
			}
		}
	}
	return quit
}

// TestKillFormWorktree: keep kills without touching the worktree; remove
// kills, then removes only if safe and, when refused, deletes it after
// "delete" is typed; force asks for "delete" before anything happens.
func TestKillFormWorktree(t *testing.T) {
	target := KillTarget{ID: "id1", Name: "x", Worktree: "/r/.adhoc/worktrees/x", Branch: "adhoc/x"}
	newWith := func(f *fakeRemoval, killed *int) *killModel {
		return newKill(target, KillOps{
			Kill: func(string) (rpc.KillResult, error) {
				*killed++
				return rpc.KillResult{Worktree: target.Worktree, Branch: target.Branch}, nil
			},
			Remove: f.remove,
		})
	}

	t.Run("keep", func(t *testing.T) {
		f, killed := &fakeRemoval{}, 0
		m := newWith(f, &killed)
		if v := formView(m); !strings.Contains(v, "worktree /r/.adhoc/worktrees/x (branch adhoc/x)") {
			t.Errorf("view:\n%s", v)
		}
		if runKill(m, "k") || killed != 1 || len(f.calls) != 0 || m.step != killDone {
			t.Fatalf("keep: killed %d, removals %v, step %d", killed, f.calls, m.step)
		}
		// The kept path and the command that removes it later show
		// before the popup closes.
		if v := formView(m); !strings.Contains(v, "worktree kept") || !strings.Contains(v, "/r/.adhoc/worktrees/x") ||
			!strings.Contains(v, "adhoc worktree remove /r/.adhoc/worktrees/x") {
			t.Errorf("keep result:\n%s", v)
		}
		if !runKill(m, "x") {
			t.Error("a key did not close the result")
		}
	})
	t.Run("remove refused then forced", func(t *testing.T) {
		unsafe := &gitx.UnsafeRemoveError{Path: target.Worktree, Branch: "adhoc/x", Untracked: 1, Ignored: []string{".env"}}
		f, killed := &fakeRemoval{errs: []error{unsafe}}, 0
		m := newWith(f, &killed)
		runKill(m, "r")
		if killed != 1 || len(f.calls) != 1 || f.calls[0] || m.step != killRefused {
			t.Fatalf("remove: killed %d calls %v step %d", killed, f.calls, m.step)
		}
		if v := formView(m); !strings.Contains(v, ".env") || !strings.Contains(v, "Type delete") {
			t.Errorf("refusal view:\n%s", v)
		}
		runKill(m, "nope", "enter")
		if len(f.calls) != 1 || !strings.Contains(m.err, "delete") {
			t.Fatalf("a wrong word removed it: %v, err %q", f.calls, m.err)
		}
		m.in.SetValue("")
		runKill(m, "delete", "enter")
		if len(f.calls) != 2 || !f.calls[1] || m.step != killDone || !m.resOK {
			t.Fatalf("forced after delete: calls %v step %d", f.calls, m.step)
		}
		if killed != 1 {
			t.Errorf("killed %d times", killed)
		}
	})
	t.Run("remove refused, esc keeps", func(t *testing.T) {
		f, killed := &fakeRemoval{errs: []error{&gitx.UnsafeRemoveError{Path: target.Worktree, Unstaged: 1}}}, 0
		m := newWith(f, &killed)
		runKill(m, "r", "esc")
		if len(f.calls) != 1 || m.step != killDone || !strings.Contains(strings.Join(m.result, " "), "worktree kept") {
			t.Errorf("esc after refusal: calls %v result %q", f.calls, m.result)
		}
	})
	t.Run("force asks first", func(t *testing.T) {
		f, killed := &fakeRemoval{}, 0
		m := newWith(f, &killed)
		runKill(m, "f")
		if killed != 0 || m.step != killTyping {
			t.Fatalf("f killed before the confirmation: killed %d step %d", killed, m.step)
		}
		runKill(m, "esc")
		if m.step != killChoose || killed != 0 {
			t.Fatalf("esc: step %d killed %d", m.step, killed)
		}
		runKill(m, "f", "delete", "enter")
		if killed != 1 || len(f.calls) != 1 || !f.calls[0] {
			t.Errorf("force: killed %d calls %v", killed, f.calls)
		}
	})
	t.Run("kill fails", func(t *testing.T) {
		f := &fakeRemoval{}
		m := newKill(target, KillOps{
			Kill:   func(string) (rpc.KillResult, error) { return rpc.KillResult{}, errors.New("daemon not reachable") },
			Remove: f.remove,
		})
		runKill(m, "r")
		if len(f.calls) != 0 || m.resOK || m.step != killDone {
			t.Errorf("a failed kill went on: calls %v", f.calls)
		}
	})
}
