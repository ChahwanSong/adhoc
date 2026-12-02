package palette

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// rankActions returns the action titles matching query, best first (as
// the palette orders them).
func rankActions(items []Item, query string) []string {
	type r struct {
		title string
		score int
	}
	var out []r
	for _, it := range items {
		if it.Kind != KindAction {
			continue
		}
		if h, ok := matchItem(strings.Fields(query), it); ok {
			out = append(out, r{it.Title, h.score})
		}
	}
	sort.SliceStable(out, func(a, b int) bool { return out[a].score > out[b].score })
	titles := make([]string, len(out))
	for i, x := range out {
		titles[i] = x.title
	}
	return titles
}

// liveSnapshot is sampleSnapshot without the exited session.
func liveSnapshot() rpc.Snapshot {
	s := sampleSnapshot()
	s.Sessions = s.Sessions[:3]
	return s
}

func TestAliasFindsKill(t *testing.T) {
	rec := &recorder{}
	env := rec.env()
	env.Restore = func() error { return nil }
	items := Items(liveSnapshot(), env)
	for _, q := range []string{"삭제", "ㅅㅈ", "delete", "remove", "close", "종료", "kill", "제거", "지우기", "닫기", "없애기"} {
		got := rankActions(items, q)
		if len(got) == 0 || got[0] != "Kill session" {
			t.Errorf("%q ranks %v, want Kill session first", q, got)
		}
	}
	if got := rankActions(items, "mv"); slices.Contains(got, "Kill session") {
		t.Errorf("mv matches Kill session through an alias: %v", got)
	}
	// A title match keeps its highlight; aliases are never highlighted.
	kill := find(t, items, KindAction, "Kill session")
	if h, ok := matchItem([]string{"kill"}, kill); !ok || !slices.Equal(h.titlePos, []int{0, 1, 2, 3}) || len(h.subPos) != 0 {
		t.Errorf("kill highlight = %+v", h)
	}
	if h, ok := matchItem([]string{"삭제"}, kill); !ok || len(h.titlePos) != 0 || len(h.subPos) != 0 {
		t.Errorf("alias hit highlighted: %+v", h)
	}
	// Restore is found by its words.
	for _, q := range []string{"restore", "복원", "undo", "되살리기"} {
		if got := rankActions(items, q); len(got) == 0 || got[0] != "Restore killed session…" {
			t.Errorf("%q ranks %v, want Restore killed session… first", q, got)
		}
	}
}

func TestKillSessionWithoutTarget(t *testing.T) {
	rec := &recorder{}
	s := liveSnapshot()
	s.Shown = ""
	items := Items(s, rec.env())
	by := itemsByTitle(items)
	if _, ok := by["Kill session"]; ok {
		t.Error("Kill session offered with nothing shown")
	}
	it, ok := by["Kill session…"]
	if !ok || it.Subtitle != "pick it in the sidebar, then press x" {
		t.Fatalf("Kill session… = %+v, %v", it, ok)
	}
	if got := rankActions(items, "삭제"); len(got) == 0 || got[0] != "Kill session…" {
		t.Errorf("삭제 without a target ranks %v", got)
	}
	rec.calls = nil
	if err := it.Run(); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(rec.calls, "; "); got != `call ui.focus {"target":"sidebar"}` {
		t.Errorf("Kill session… ran %q", got)
	}
	// With a session shown there is only the real one.
	if _, ok := itemsByTitle(Items(liveSnapshot(), rec.env()))["Kill session…"]; ok {
		t.Error("Kill session… offered next to Kill session")
	}
	// No sessions at all: neither.
	if _, ok := itemsByTitle(Items(rpc.Snapshot{}, rec.env()))["Kill session…"]; ok {
		t.Error("Kill session… offered without sessions")
	}
}

func TestRemoveEndedItem(t *testing.T) {
	rec := &recorder{}
	s := liveSnapshot()
	s.Sessions = append(s.Sessions,
		rpc.SessionView{ID: "s1", Name: "sleepy", State: "suspended", Dead: true},
		rpc.SessionView{ID: "q1", Name: "queued", State: "restoring", Dead: true})
	for _, it := range Items(s, rec.env()) {
		if strings.HasPrefix(it.Title, "Remove ended sessions") {
			t.Fatalf("offered without an ended session: %+v", it)
		}
	}
	s.Sessions = append(s.Sessions,
		rpc.SessionView{ID: "e1", Name: "e1", State: "exited", Dead: true, LastMessage: "done"},
		rpc.SessionView{ID: "e2", Name: "e\x1b[2J2", State: "exited", Dead: true, Kind: rpc.KindBG})
	items := Items(s, rec.env())
	it := find(t, items, KindAction, "Remove ended sessions (2)")
	if it.Subtitle != "claude exited · worktrees and conversations are kept" {
		t.Errorf("subtitle %q", it.Subtitle)
	}
	if got := rankActions(items, "정리"); len(got) == 0 || got[0] != it.Title {
		t.Errorf("정리 ranks %v", got)
	}
	rec.calls = nil
	if err := it.Run(); err != nil {
		t.Fatal(err)
	}
	want := "confirm Remove 2 ended sessions?\ne1, e [2J2\n" +
		`Their claude is not running. They leave the list; worktrees are kept. Conversations are kept (restore: "Restore killed session").` +
		` Background-attached ones are reattached from Claude background sessions.` +
		`; call session.killEnded {"ids":["e1","e2"]}`
	if got := strings.Join(rec.calls, "; "); got != want {
		t.Errorf("ran %q\nwant %q", got, want)
	}
	// Nothing to restore among them: no restore promise.
	if got := endedNote(0, 0); strings.Contains(got, "restore") {
		t.Errorf("endedNote(0, 0) = %q", got)
	}

	// Many: ten names and "and N more".
	var many []rpc.SessionView
	for i := range 13 {
		many = append(many, rpc.SessionView{ID: fmt.Sprint("x", i), Name: fmt.Sprint("x", i), State: "exited"})
	}
	env := rec.env()
	var details string
	env.ConfirmDetails = func(q, d string) (bool, error) { details = q + " | " + d; return true, nil }
	if err := find(t, Items(rpc.Snapshot{Sessions: many}, env), KindAction, "Remove ended sessions (13)").Run(); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(details, "Remove 13 ended sessions? | x0, x1, x2, x3, x4, x5, x6, x7, x8, x9 and 3 more\n") {
		t.Errorf("details %q", details)
	}

	// Everything skipped (they changed meanwhile): an error; declined: nothing.
	env = rec.env()
	env.Call = func(method string, _, result any) error {
		if r, ok := result.(*rpc.KillEndedResult); ok {
			r.Skipped = []rpc.KillSkip{{Name: "e1", Reason: "e1 is no longer ended (starting)"}}
		}
		return nil
	}
	err := find(t, Items(s, env), KindAction, "Remove ended sessions (2)").Run()
	if err == nil || err.Error() != "nothing removed: e1 is no longer ended (starting)" {
		t.Errorf("all skipped: %v", err)
	}
	env.Call = func(string, any, any) error { return errors.New(`unknown method "session.killEnded"`) }
	if err := find(t, Items(s, env), KindAction, "Remove ended sessions (2)").Run(); err == nil || !strings.Contains(err.Error(), "restart-daemon") {
		t.Errorf("old daemon: %v", err)
	}
	env = rec.env()
	env.Confirm = func(string) (bool, error) { return false, nil }
	rec.calls = nil
	if err := find(t, Items(s, env), KindAction, "Remove ended sessions (2)").Run(); err != nil || len(rec.calls) != 0 {
		t.Errorf("declined: %v, %v", err, rec.calls)
	}
}

func TestRestoreItemAlwaysThere(t *testing.T) {
	rec := &recorder{}
	opened := 0
	env := rec.env()
	env.Restore = func() error { opened++; return nil }
	for _, s := range []rpc.Snapshot{{}, sampleSnapshot()} {
		it := find(t, Items(s, env), KindAction, "Restore killed session…")
		if it.Subtitle != "reopen a killed session with its conversation" {
			t.Errorf("subtitle %q", it.Subtitle)
		}
		if err := it.Run(); err != nil {
			t.Fatal(err)
		}
	}
	if opened != 2 {
		t.Errorf("picker opened %d times", opened)
	}
	// Without Env.Restore it is left out.
	if _, ok := itemsByTitle(Items(sampleSnapshot(), rec.env()))["Restore killed session…"]; ok {
		t.Error("Restore offered without a picker")
	}
}
