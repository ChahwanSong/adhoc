package form

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/ChahwanSong/adhoc/internal/gitx"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/testutil"
)

// bigRefusal is a refusal report far longer than the kill popup.
func bigRefusal(path string) *gitx.UnsafeRemoveError {
	ue := &gitx.UnsafeRemoveError{Path: path, Branch: "adhoc/feat", Unstaged: 1, Untracked: 1,
		Changed: []string{"modified: README.md", "untracked: notes.md"}, Ignored: []string{".env", "데이터 폴더/결과 파일.log"}}
	for i := 0; i < 12; i++ {
		ue.Unpushed = append(ue.Unpushed, fmt.Sprintf("abc%04d claude change number %d", i, i))
	}
	return ue
}

func killWith(t KillTarget, kr rpc.KillResult, remove func(string, bool) (gitx.RemoveResult, error)) *killModel {
	return newKill(t, KillOps{
		Kill:   func(string) (rpc.KillResult, error) { return kr, nil },
		Remove: remove,
	})
}

// TestKillFormRefusalFits: a long refusal report scrolls inside the popup
// (20 rows inside its border); the prompt, the input and the hints always
// show, and the list items keep their indentation.
func TestKillFormRefusalFits(t *testing.T) {
	path := "/home/user/work/proj/.adhoc/worktrees/feat"
	target := KillTarget{ID: "id1", Name: "feat", Worktree: path, Branch: "adhoc/feat"}
	m := killWith(target, rpc.KillResult{Worktree: path, Branch: "adhoc/feat"}, func(string, bool) (gitx.RemoveResult, error) {
		return gitx.RemoveResult{}, bigRefusal(path)
	})
	m.Update(tea.WindowSizeMsg{Width: 74, Height: 20})
	runKill(m, "r")
	if m.step != killRefused {
		t.Fatalf("step %d", m.step)
	}
	check := func() string {
		t.Helper()
		v := formView(m)
		// screen() adds a blank first row and a trailing newline.
		if n := strings.Count(v, "\n") + 1; n > 20 {
			t.Errorf("view is %d rows for a 20-row popup:\n%s", n, v)
		}
		for _, want := range []string{"Type delete to delete it anyway:", "esc", "keep it", "scroll"} {
			if !strings.Contains(v, want) {
				t.Errorf("%q missing:\n%s", want, v)
			}
		}
		return v
	}
	v := check()
	if !strings.Contains(v, "\n     modified: README.md") || !strings.Contains(v, "- uncommitted changes") {
		t.Errorf("items lost their indentation:\n%s", v)
	}
	if strings.Contains(v, "remove with force") {
		t.Errorf("the form shows gitx's CLI hint:\n%s", v)
	}
	for i := 0; i < 30; i++ {
		m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	}
	v = check()
	if !strings.Contains(v, "claude change number 11") || !strings.Contains(v, "branch adhoc/feat is kept") {
		t.Errorf("scrolled to the end:\n%s", v)
	}
	runKill(m, "delete", "enter")
	if m.step != killDone {
		t.Errorf("typing delete after scrolling: step %d", m.step)
	}
}

// TestKillFormWrapsPaths: a long path wraps without losing characters.
func TestKillFormWrapsPaths(t *testing.T) {
	path := "/home/user/work/proj/.adhoc/worktrees/proj-3"
	for w := 20; w <= 48; w++ {
		got := strings.Join(wrap(path, w), "")
		if got != path {
			t.Fatalf("width %d: %q", w, wrap(path, w))
		}
		for _, l := range wrap(path, w) {
			if ansi.StringWidth(l) > w {
				t.Fatalf("width %d: line %q too wide", w, l)
			}
		}
	}
}

// TestKillFormOtherSessions: a worktree another session works in is kept,
// and the form says why and how to remove it later.
func TestKillFormOtherSessions(t *testing.T) {
	path := "/r/.adhoc/worktrees/owner"
	target := KillTarget{ID: "id1", Name: "owner", Worktree: path, Branch: "adhoc/owner", Others: []string{"guest"}}
	f := &fakeRemoval{}
	m := killWith(target, rpc.KillResult{Worktree: path, Branch: "adhoc/owner", Others: []string{"guest"}}, f.remove)
	if v := formView(m); !strings.Contains(v, "also used by session guest") {
		t.Errorf("choose view:\n%s", v)
	}
	runKill(m, "f", "delete", "enter")
	v := formView(m)
	if len(f.calls) != 0 || m.resOK || !strings.Contains(v, "still used by session guest") || !strings.Contains(v, "adhoc worktree remove "+path) {
		t.Errorf("removed under another session: calls %v\n%s", f.calls, v)
	}
}

// TestKillFormBusyAndGone: processes still in the worktree keep it; a
// worktree already gone is reported as such.
func TestKillFormBusyAndGone(t *testing.T) {
	path := "/r/.adhoc/worktrees/x"
	target := KillTarget{ID: "id1", Name: "x", Worktree: path, Branch: "adhoc/x"}
	kr := rpc.KillResult{Worktree: path, Branch: "adhoc/x"}
	m := killWith(target, kr, func(string, bool) (gitx.RemoveResult, error) {
		return gitx.RemoveResult{}, &gitx.BusyError{Path: path, Procs: []string{"node (pid 42)"}}
	})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	runKill(m, "r")
	if v := formView(m); m.resOK || !strings.Contains(v, "still in use by node (pid 42)") || !strings.Contains(v, "adhoc worktree remove") {
		t.Errorf("busy:\n%s", v)
	}
	m = killWith(target, kr, func(string, bool) (gitx.RemoveResult, error) {
		return gitx.RemoveResult{Gone: true, Branch: "adhoc/x"}, nil
	})
	runKill(m, "r")
	if v := formView(m); !m.resOK || !strings.Contains(v, "already gone") {
		t.Errorf("gone:\n%s", v)
	}
}

// TestNewFormWorktreeWaitsForRepoCheck: Enter before the repository check
// of a changed directory answered still creates the worktree session.
func TestNewFormWorktreeWaitsForRepoCheck(t *testing.T) {
	home := mkdirs(t, t.TempDir(), "repo/pkg", "repo/cmd")
	repo := filepath.Join(home, "repo")
	var sent []rpc.NewParams
	m := newNew(NewDefaults{Cwd: filepath.Join(repo, "pkg")}, home)
	m.repoCheck = func(dir string) string {
		if strings.HasPrefix(dir, repo) {
			return repo
		}
		return ""
	}
	m.create = func(p rpc.NewParams) error { sent = append(sent, p); return nil }
	m.Init()
	settle(m)
	m.focus(fieldWorktree)
	m.Update(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	m.focus(fieldDir)
	m.setDir("~/repo/cmd")
	m.dirEdited()
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnd}) // starts the check; its answer is not delivered
	if !m.repoPending {
		t.Fatal("no check pending")
	}
	drive(t, m, "enter")
	if len(sent) != 1 || !sent[0].Worktree || sent[0].Cwd != filepath.Join(repo, "cmd") {
		t.Fatalf("sent = %+v (err %q)", sent, m.err)
	}
}

// TestNewFormTrustNamesWorktree: the trust question of a worktree session
// says that claude runs in the new worktree.
func TestNewFormTrustNamesWorktree(t *testing.T) {
	home := mkdirs(t, t.TempDir(), "repo")
	repo := filepath.Join(home, "repo")
	m := newNew(NewDefaults{Cwd: repo}, home)
	m.repoCheck = func(string) string { return repo }
	m.trusted = func(string) (bool, error) { return false, nil }
	m.create = func(rpc.NewParams) error { return nil }
	m.Init()
	settle(m)
	m.name.SetValue("feat")
	m.focus(fieldWorktree)
	m.Update(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	drive(t, m, "enter")
	if v := formView(m); m.step != stepTrust || !strings.Contains(v, "new worktree:\n") || !strings.Contains(v, ".adhoc/worktrees/feat)") {
		t.Errorf("trust view (step %d):\n%s", m.step, v)
	}
}

// fakeOldDaemon answers session.new like a daemon from before v0.6: no
// worktree in the result.
type fakeOldDaemon struct {
	mu    sync.Mutex
	calls []string
}

func (f *fakeOldDaemon) Handle(_ context.Context, method string, params json.RawMessage) (any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, method+" "+string(params))
	if method == rpc.MethodSessionNew {
		return rpc.NewResult{ID: "s1"}, nil
	}
	return nil, nil
}

func (f *fakeOldDaemon) Subscribe() (<-chan rpc.Snapshot, func()) {
	return make(chan rpc.Snapshot), func() {}
}

// TestNewCreateOldDaemon: a session.new with Worktree answered without a
// worktree stops the session it started and reports why.
func TestNewCreateOldDaemon(t *testing.T) {
	sock := filepath.Join(testutil.ShortTempDir(t), "ctl.sock")
	f := &fakeOldDaemon{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = rpc.Serve(ctx, sock, f) }()
	t.Cleanup(func() { cancel(); <-done })
	deadline := time.Now().Add(5 * time.Second)
	for {
		if c, err := rpc.Dial(sock, 100*time.Millisecond); err == nil {
			c.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("fake daemon did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	create := newCreate(sock)
	if err := create(rpc.NewParams{Name: "a", Cwd: "/x"}); err != nil {
		t.Fatalf("plain session: %v", err)
	}
	err := create(rpc.NewParams{Name: "b", Cwd: "/x", Worktree: true})
	if !errors.Is(err, rpc.ErrNoWorktree) {
		t.Fatalf("worktree session on an old daemon: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if last := f.calls[len(f.calls)-1]; !strings.HasPrefix(last, rpc.MethodSessionKill) || !strings.Contains(last, `"s1"`) {
		t.Errorf("the session was not stopped: %q", f.calls)
	}
}
