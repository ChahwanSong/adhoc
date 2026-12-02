package cli

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/rpc"
)

func TestKillExitedRefusals(t *testing.T) {
	ta := newTestApp(t)
	for _, c := range []struct {
		args []string
		msg  string
	}{
		{[]string{"kill", "--exited"}, "kill --exited: refusing without --yes (stdin is not a terminal)"},
		{[]string{"kill", "--exited", "--yes", "a"}, "kill --exited: takes no session names"},
		{[]string{"kill", "--exited", "--yes", "--worktree", "remove"}, "kill --exited: worktrees are always kept; remove them later with adhoc worktree remove <path>"},
		{[]string{"kill", "--exited", "--yes", "--confirm", "delete"}, "kill --exited: worktrees are always kept"},
	} {
		if code := ta.exec(c.args...); code != 2 || !strings.Contains(ta.errb.String(), c.msg) {
			t.Errorf("%q: exit %d, stderr %q; want 2 and %q", c.args, code, ta.errb, c.msg)
		}
	}
	if got := ta.d.taken(); len(got) != 0 {
		t.Errorf("refusals sent %q", got)
	}
}

func TestKillExited(t *testing.T) {
	ta := newTestApp(t)
	home := ta.vars["HOME"]
	ta.d.snap = rpc.Snapshot{Sessions: []rpc.SessionView{
		{ID: "id-e1", Name: "e1", State: "exited", Detail: "exit 1", Cwd: filepath.Join(home, "w")},
		{ID: "id-s", Name: "s", State: "suspended", Cwd: "/w"},
		{ID: "id-r", Name: "r", State: "idle", Cwd: "/w"},
		{ID: "id-w", Name: "w\x1b[2J", State: "exited", Detail: "not running", Cwd: "/r/wt", Worktree: "/r/wt", Branch: "adhoc/w"},
	}}
	ta.d.results = map[string]any{rpc.MethodSessionKillEnded: rpc.KillEndedResult{
		Killed:  []rpc.KilledSession{{ID: "id-e1", Name: "e1"}, {ID: "id-w", Name: "w", Worktree: "/r/wt", Branch: "adhoc/w"}},
		Skipped: nil,
	}}
	if code := ta.exec("kill", "--exited", "--yes"); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, ta.errb)
	}
	if got, want := ta.d.taken(), []string{"state.get", `session.killEnded {"ids":["id-e1","id-w"]}`}; !reflect.DeepEqual(got, want) {
		t.Errorf("calls %q, want %q", got, want)
	}
	out := ta.out.String()
	for _, want := range []string{
		"ended sessions (claude is not running):\n",
		"  e1     exit 1       ~/w\n",
		"worktree /r/wt",
		"removed e1\nremoved w\n",
		"worktree kept: /r/wt (branch adhoc/w); remove it later with: adhoc worktree remove /r/wt\n",
		"restore any of them with: adhoc restore <name>\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "\x1b") {
		t.Errorf("control characters printed: %q", out)
	}

	// Nothing restorable among those removed: no restore hint.
	ta.d.results[rpc.MethodSessionKillEnded] = rpc.KillEndedResult{Killed: []rpc.KilledSession{
		{ID: "id-e1", Name: "e1", NoRestore: rpc.NoRestoreFresh}, {ID: "id-b", Name: "b", NoRestore: rpc.NoRestoreBG}}}
	if code := ta.exec("kill", "--exited", "--yes"); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if out := ta.out.String(); !strings.Contains(out, "removed e1 (no conversation yet; nothing to restore)\n") ||
		!strings.Contains(out, "removed b (its Claude background session goes on: reattach it from the palette)\n") ||
		strings.Contains(out, "restore any") {
		t.Errorf("stdout %q", out)
	}
	ta.d.taken()

	// Skipped only: exit 1 with the reasons.
	ta.d.results[rpc.MethodSessionKillEnded] = rpc.KillEndedResult{Skipped: []rpc.KillSkip{
		{ID: "id-e1", Name: "e1", Reason: "e1 is no longer ended (starting)"}, {ID: "gone", Reason: `no session "gone"`}}}
	if code := ta.exec("kill", "--exited", "--yes"); code != 1 {
		t.Errorf("all skipped: exit %d", code)
	}
	if out := ta.out.String(); !strings.Contains(out, "skipped e1: e1 is no longer ended (starting)\n") ||
		!strings.Contains(out, `skipped gone: no session "gone"`) || strings.Contains(out, "restore any") {
		t.Errorf("stdout %q", out)
	}
	ta.d.taken()

	// None ended.
	ta.d.snap = rpc.Snapshot{Sessions: []rpc.SessionView{{ID: "id-s", Name: "s", State: "suspended"}}}
	if code := ta.exec("kill", "--exited", "--yes"); code != 0 || ta.out.String() != "no ended sessions\n" {
		t.Errorf("none ended: exit %d, stdout %q", code, ta.out)
	}
	if got := ta.d.taken(); !reflect.DeepEqual(got, []string{"state.get"}) {
		t.Errorf("calls %q", got)
	}

	// On a terminal it asks first.
	ta.d.snap = rpc.Snapshot{Sessions: []rpc.SessionView{{ID: "id-e1", Name: "e1", State: "exited"}}}
	ta.interactive = true
	ta.stdin = strings.NewReader("n\n")
	if code := ta.exec("kill", "--exited"); code != 1 {
		t.Errorf("declined: exit %d", code)
	}
	if !strings.Contains(ta.out.String(), "Remove 1 ended session? Worktrees and conversations are kept. [y/N] ") {
		t.Errorf("prompt %q", ta.out)
	}
	if got := ta.d.taken(); !reflect.DeepEqual(got, []string{"state.get"}) {
		t.Errorf("declined sent %q", got)
	}

	// An old daemon.
	ta.stdin = strings.NewReader("y\n")
	ta.d.errs = map[string]string{rpc.MethodSessionKillEnded: `unknown method "session.killEnded"`}
	if code := ta.exec("kill", "--exited"); code != 1 || !strings.Contains(ta.errb.String(), errOldDaemon) {
		t.Errorf("old daemon: exit %d, stderr %q", code, ta.errb)
	}
}

func TestKillSingleMentionsRestore(t *testing.T) {
	ta := newTestApp(t)
	if code := ta.exec("kill", "api", "--yes"); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if got := ta.out.String(); got != "killed api; restore it with: adhoc restore api\n" {
		t.Errorf("stdout %q", got)
	}
	// Nothing to restore: no restore hint.
	for why, want := range map[string]string{
		rpc.NoRestoreFresh: "killed api (no conversation yet; nothing to restore)\n",
		rpc.NoRestoreBG:    "killed api; its Claude background session goes on: reattach it from the palette (Claude background sessions)\n",
	} {
		ta.d.kill = rpc.KillResult{NoRestore: why}
		if code := ta.exec("kill", "api", "--yes"); code != 0 || ta.out.String() != want {
			t.Errorf("%s: exit %d, stdout %q, want %q", why, code, ta.out, want)
		}
	}
	ta.d.kill = rpc.KillResult{}
	ta.interactive = true
	ta.stdin = strings.NewReader("n\n")
	ta.exec("kill", "my api")
	if got := ta.out.String(); !strings.HasPrefix(got, "Stops claude and removes it from the list; the conversation is kept (adhoc restore 'my api').\nKill session my api? [y/N] ") {
		t.Errorf("prompt %q", got)
	}
}

func TestRestoreList(t *testing.T) {
	ta := newTestApp(t)
	home := ta.vars["HOME"]
	at := time.Date(2026, 12, 2, 9, 30, 0, 0, time.Local)
	ta.d.results = map[string]any{rpc.MethodSessionArchived: rpc.ArchivedResult{Keep: 200, Sessions: []rpc.ArchivedView{
		{ID: "aaaaaaaa-1", Short: "aaaaaaaa", Name: "api", Cwd: filepath.Join(home, "src", "api"), KilledAt: at, Model: "haiku"},
		{ID: "bbbbbbbb-2", Short: "bbbbbbbb", Name: "w\x1b]0;x\x07t", Cwd: "/r/wt", Worktree: filepath.Join(home, "wt"), KilledAt: at, Problem: "worktree missing"},
	}}}
	if code := ta.exec("restore"); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, ta.errb)
	}
	if got := ta.d.taken(); !reflect.DeepEqual(got, []string{"session.archived {}"}) {
		t.Errorf("calls %q", got)
	}
	out := ta.out.String()
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "KILLED") || !strings.Contains(lines[0], "NOTE") {
		t.Fatalf("table:\n%s", out)
	}
	for _, f := range []string{"2026-12-02 09:30", "api", "~/src/api", "haiku", "aaaaaaaa"} {
		if !strings.Contains(lines[1], f) {
			t.Errorf("row 1 lacks %q: %q", f, lines[1])
		}
	}
	if !strings.Contains(lines[1], "  -  ") || !strings.HasSuffix(lines[1], "-") {
		t.Errorf("empty columns not '-': %q", lines[1])
	}
	if !strings.Contains(lines[2], "~/wt") || !strings.HasSuffix(lines[2], "worktree missing") || strings.ContainsAny(lines[2], "\x1b\x07") {
		t.Errorf("row 2 = %q", lines[2])
	}

	ta.d.results[rpc.MethodSessionArchived] = rpc.ArchivedResult{Keep: 200, Sessions: []rpc.ArchivedView{}}
	if code := ta.exec("restore"); code != 0 || ta.out.String() != "no killed sessions (adhoc keeps the newest 200)\n" {
		t.Errorf("empty: exit %d, stdout %q", code, ta.out)
	}
	ta.d.results[rpc.MethodSessionArchived] = rpc.ArchivedResult{Keep: 200, Sessions: []rpc.ArchivedView{{ID: "x", Name: "x"}}}
	if code := ta.exec("restore", "--json"); code != 0 {
		t.Fatalf("--json: exit %d", code)
	}
	var back rpc.ArchivedResult
	if err := json.Unmarshal(ta.out.Bytes(), &back); err != nil || len(back.Sessions) != 1 || back.Keep != 200 {
		t.Errorf("--json output %q: %v", ta.out, err)
	}
	ta.d.taken()
	for _, args := range [][]string{{"restore", "a", "b"}, {"restore", "a", "--json"}} {
		if code := ta.exec(args...); code != 2 {
			t.Errorf("%q: exit %d", args, code)
		}
	}
	if got := ta.d.taken(); len(got) != 0 {
		t.Errorf("usage errors sent %q", got)
	}
}

func TestRestoreOne(t *testing.T) {
	ta := newTestApp(t)
	ta.d.results = map[string]any{rpc.MethodSessionRestore: rpc.RestoreResult{ID: "0123456789", Name: "api", ClaudeSessionID: "fedcba9876"}}
	if code := ta.exec("restore", "api"); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, ta.errb)
	}
	if got := ta.d.taken(); !reflect.DeepEqual(got, []string{`session.restore {"id":"api"}`}) {
		t.Errorf("calls %q", got)
	}
	if got := ta.out.String(); got != "restored api (claude --resume fedcba98)\n" {
		t.Errorf("stdout %q", got)
	}
	// Restored by id: the message names the old name the daemon reports.
	ta.d.results[rpc.MethodSessionRestore] = rpc.RestoreResult{ID: "0123456789", Name: "api-2", Renamed: true, OldName: "api"}
	if code := ta.exec("restore", "01234567"); code != 0 || ta.out.String() != "restored as api-2 (api is taken) (claude --resume 01234567)\n" {
		t.Errorf("renamed: exit %d, stdout %q", code, ta.out)
	}
	ta.d.results[rpc.MethodSessionRestore] = rpc.RestoreResult{ID: "0123456789", Name: "api-2", Renamed: true}
	if code := ta.exec("restore", "01234567"); code != 0 || ta.out.String() != "restored as api-2 (the name was taken) (claude --resume 01234567)\n" {
		t.Errorf("renamed without the old name: exit %d, stdout %q", code, ta.out)
	}
	ta.d.errs = map[string]string{rpc.MethodSessionRestore: `cannot restore "api": directory /w no longer exists`}
	if code := ta.exec("restore", "api"); code != 1 || !strings.Contains(ta.errb.String(), `cannot restore "api": directory /w no longer exists`) {
		t.Errorf("refusal: exit %d, stderr %q", code, ta.errb)
	}
	ta.d.errs = map[string]string{rpc.MethodSessionRestore: `unknown method "session.restore"`, rpc.MethodSessionArchived: `unknown method "session.archived"`}
	for _, args := range [][]string{{"restore", "api"}, {"restore"}} {
		if code := ta.exec(args...); code != 1 || !strings.Contains(ta.errb.String(), "the running daemon is older than this adhoc; run: adhoc restart-daemon") {
			t.Errorf("%q with an old daemon: exit %d, stderr %q", args, code, ta.errb)
		}
	}
}
