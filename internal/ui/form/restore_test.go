package form

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// restoreHarness is a restore picker with fake daemon calls.
type restoreHarness struct {
	m        *restoreModel
	restored []string
	fail     error
}

func newRestoreHarness(t *testing.T, rows []rpc.ArchivedView) *restoreHarness {
	t.Helper()
	h := &restoreHarness{}
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	h.m = newRestore(RestoreOps{
		List: func() (rpc.ArchivedResult, error) { return rpc.ArchivedResult{Sessions: rows, Keep: 200}, nil },
		Restore: func(id string) (rpc.RestoreResult, error) {
			h.restored = append(h.restored, id)
			return rpc.RestoreResult{ID: id}, h.fail
		},
	}, "/home/u", func() time.Time { return now })
	h.m.Update(tea.WindowSizeMsg{Width: 80, Height: 20})
	h.m.Update(h.m.Init()())
	return h
}

// feed sends one message and runs its command (but not a quit),
// reporting whether the picker quit.
func (h *restoreHarness) feed(msg tea.Msg) bool {
	_, cmd := h.m.Update(msg)
	if cmd == nil {
		return false
	}
	switch out := cmd().(type) {
	case tea.QuitMsg:
		return true
	case restoredMsg:
		_, cmd = h.m.Update(out)
		if cmd != nil {
			_, quit := cmd().(tea.QuitMsg)
			return quit
		}
	}
	return false
}

func (h *restoreHarness) typeText(s string) {
	for _, r := range s {
		h.feed(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
}

func restoreRows() []rpc.ArchivedView {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	return []rpc.ArchivedView{
		{ID: "id-api", Name: "api", Cwd: "/home/u/src/api", KilledAt: now.Add(-2 * time.Hour), Model: "haiku"},
		{ID: "id-web", Name: "리포트\x1b[31m", Cwd: "/srv/web", KilledAt: now.Add(-5 * time.Minute), Worktree: "/srv/web"},
		{ID: "id-old", Name: "old", Cwd: "/gone", KilledAt: now.Add(-72 * time.Hour), Problem: "cwd missing"},
	}
}

func TestRestorePickerRows(t *testing.T) {
	h := newRestoreHarness(t, restoreRows())
	v := plainView(h.m)
	for _, want := range []string{
		"Restore killed session",
		"› api · killed 2h ago · haiku · ~/src/api",
		"리포트 [31m · killed 5m ago · wt · /srv/web",
		"old · killed 3d ago — cwd missing · /gone",
		"enter restore",
	} {
		if !strings.Contains(v, want) {
			t.Errorf("view lacks %q:\n%s", want, v)
		}
	}
	if strings.Contains(h.m.View().Content, "\x1b[31m") {
		t.Error("control sequence from a name drawn")
	}
}

// A long folder is cut from the left, after the kill time, the wt mark
// and the reason a restore would be refused.
func TestRestorePickerLongFolder(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	m := newRestore(RestoreOps{}, "/home/u", func() time.Time { return now })
	v := rpc.ArchivedView{Name: "wt1", Cwd: "/home/u/.local/share/adhoc/worktrees/repo-034ce7c4/wt1",
		Worktree: "/x", KilledAt: now.Add(-2 * time.Minute), Problem: "worktree missing"}
	got := m.rowText(v, 60)
	want := "wt1 · killed 2m ago · wt — worktree missing · …-034ce7c4/wt1"
	if got != want || ansi.StringWidth(got) > 60 {
		t.Errorf("row = %q (%d cells), want %q", got, ansi.StringWidth(got), want)
	}
	if got := m.rowText(v, 30); ansi.StringWidth(got) > 30 || strings.Contains(got, "~") {
		t.Errorf("narrow row = %q", got)
	}
}

// An old daemon's "unknown method" reads as a hint to restart it.
func TestRestorePickerOldDaemon(t *testing.T) {
	err := OldDaemonErr(rpc.MethodSessionArchived, errors.New(`unknown method "session.archived"`))
	if err == nil || err.Error() != ErrOldDaemon {
		t.Errorf("OldDaemonErr = %v", err)
	}
	if OldDaemonErr(rpc.MethodSessionArchived, nil) != nil {
		t.Error("nil error mapped")
	}
	if err := OldDaemonErr(rpc.MethodSessionRestore, errors.New("boom")); err == nil || err.Error() != "boom" {
		t.Errorf("other error = %v", err)
	}
}

func TestRestorePickerFilterAndEnter(t *testing.T) {
	h := newRestoreHarness(t, restoreRows())
	h.typeText("ㄹㅍ") // 초성 of 리포트
	if len(h.m.hits) != 1 || h.m.all[h.m.hits[0]].ID != "id-web" {
		t.Fatalf("hits after ㄹㅍ = %v", h.m.hits)
	}
	if !h.feed(tea.KeyPressMsg{Code: tea.KeyEnter}) {
		t.Error("a successful restore did not close the picker")
	}
	if len(h.restored) != 1 || h.restored[0] != "id-web" {
		t.Errorf("restored %v", h.restored)
	}

	// By folder, then moving down.
	h = newRestoreHarness(t, restoreRows())
	h.typeText("srv")
	if len(h.m.hits) != 1 || h.m.all[h.m.hits[0]].ID != "id-web" {
		t.Errorf("hits after srv = %v", h.m.hits)
	}
	h = newRestoreHarness(t, restoreRows())
	h.feed(tea.KeyPressMsg{Code: tea.KeyDown})
	h.feed(tea.KeyPressMsg{Code: 'n', Mod: tea.ModCtrl})
	h.feed(tea.KeyPressMsg{Code: tea.KeyEnter})
	if len(h.restored) != 1 || h.restored[0] != "id-old" {
		t.Errorf("restored after two downs = %v", h.restored)
	}
	h = newRestoreHarness(t, restoreRows())
	h.typeText("zzzz")
	if v := plainView(h.m); !strings.Contains(v, "no match") {
		t.Errorf("no-match view:\n%s", v)
	}
	if h.feed(tea.KeyPressMsg{Code: tea.KeyEnter}) || len(h.restored) != 0 {
		t.Error("enter with no match did something")
	}
}

func TestRestorePickerErrorStays(t *testing.T) {
	h := newRestoreHarness(t, restoreRows())
	h.fail = errors.New(`cannot restore "old": directory /gone no longer exists`)
	h.feed(tea.KeyPressMsg{Code: tea.KeyUp})
	h.feed(tea.KeyPressMsg{Code: tea.KeyDown})
	h.feed(tea.KeyPressMsg{Code: tea.KeyDown})
	if h.feed(tea.KeyPressMsg{Code: tea.KeyEnter}) {
		t.Fatal("a refused restore closed the picker")
	}
	if v := plainView(h.m); !strings.Contains(v, "✗ cannot restore") || !strings.Contains(v, "no longer exists") {
		t.Errorf("refusal not shown:\n%s", v)
	}
	if !h.feed(tea.KeyPressMsg{Code: tea.KeyEscape}) {
		t.Error("esc did not close")
	}
}

func TestRestorePickerEmpty(t *testing.T) {
	h := newRestoreHarness(t, nil)
	v := plainView(h.m)
	for _, want := range []string{"no killed sessions", "adhoc keeps the newest 200", "any key closes"} {
		if !strings.Contains(v, want) {
			t.Errorf("empty view lacks %q:\n%s", want, v)
		}
	}
	if !h.feed(tea.KeyPressMsg{Code: 'x', Text: "x"}) {
		t.Error("a key did not close the empty picker")
	}
}

func TestKillDetails(t *testing.T) {
	got := KillDetails("0123abcd", "~/src/api", KillRestorable)
	want := "0123abcd · ~/src/api\nStops claude and removes the session from the list.\n" +
		"The conversation is kept. Bring it back with\n" + `"Restore killed session" or adhoc restore 0123abcd`
	if got != want {
		t.Errorf("KillDetails =\n%s\nwant\n%s", got, want)
	}
	// Every line fits the sidebar popup's 52 text cells (cwd is cut to 40).
	cwd := "…" + strings.Repeat("d", 39)
	for _, r := range []KillRestore{KillRestorable, KillNoConversation, KillReattach} {
		text := KillDetails("0123abcd", cwd, r)
		for _, l := range strings.Split(text, "\n") {
			if w := ansi.StringWidth(l); w > 52 {
				t.Errorf("restore %d: line %q is %d cells", r, l, w)
			}
		}
		if r != KillRestorable && strings.Contains(text, "adhoc restore") {
			t.Errorf("restore %d promises a restore: %q", r, text)
		}
	}
	for v, want := range map[*rpc.SessionView]KillRestore{
		{Kind: rpc.KindBG, LastMessage: "x"}: KillReattach,
		{}:                                   KillNoConversation,
		{LastMessage: "done"}:                KillRestorable,
		{Usage: &rpc.Usage{Input: 1}}:        KillRestorable,
	} {
		if got := KillRestoreOf(*v); got != want {
			t.Errorf("KillRestoreOf(%+v) = %d, want %d", *v, got, want)
		}
	}
	// A long name wraps the question: ConfirmHeight counts its rows.
	short := ConfirmHeight("Kill api?", got, 54)
	long := ConfirmHeight("Kill "+strings.Repeat("a-really-long-name-", 4)+"?", got, 54)
	if short != 10 || long <= short {
		t.Errorf("ConfirmHeight = %d (short), %d (long)", short, long)
	}
	m := &confirmModel{st: newStyles(popupTheme), title: "Kill api?", details: got, width: 54}
	if n := strings.Count(m.View().Content, "\n"); n != short { // screen ends every row with a newline
		t.Errorf("view has %d rows, ConfirmHeight %d", n, short)
	}
	if got := RestoreHint("a\x1b[2Jb"); got != "adhoc restore 'a [2Jb'" {
		t.Errorf("RestoreHint with a control character = %q", got)
	}
}
