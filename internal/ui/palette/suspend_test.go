package palette

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// TestPaletteSuspendItems: "Suspend session" for each session that can be
// suspended (idle or done, running, off screen, no subagents, not bg),
// none for the shown one, and "Suspend idle sessions" with the count; a
// refusal is the item's error.
func TestPaletteSuspendItems(t *testing.T) {
	s := sampleSnapshot()
	s.Sessions = append(s.Sessions,
		rpc.SessionView{ID: "eeeeeeee-5", Name: "idle-one", Cwd: "/w", State: "idle", Index: 5},
		rpc.SessionView{ID: "ffffffff-6", Name: "tiled", Cwd: "/w", State: "idle", Index: 6},
		rpc.SessionView{ID: "gggggggg-7", Name: "agents", Cwd: "/w", State: "idle", Subagents: 2, Index: 7},
		rpc.SessionView{ID: "hhhhhhhh-8", Name: "bg", Cwd: "/w", State: "idle", Kind: "bg", Index: 8},
		rpc.SessionView{ID: "iiiiiiii-9", Name: "paused", Cwd: "/w", State: "suspended", Dead: true, Index: 9},
	)
	s.Grid = []string{"ffffffff-6"}
	var calls []string
	var res rpc.SuspendResult
	env := Env{Call: func(method string, params, result any) error {
		b, _ := json.Marshal(params)
		calls = append(calls, method+" "+string(b))
		if r, ok := result.(*rpc.SuspendResult); ok {
			*r = res
		}
		return nil
	}}
	var subs []string
	var idle Item
	for _, it := range Items(s, env) {
		switch it.Title {
		case "Suspend session":
			subs = append(subs, it.Subtitle)
		case "Suspend idle sessions":
			idle = it
		}
	}
	want := []string{"리포트-gpu · frees its memory; showing it resumes it", "idle-one · frees its memory; showing it resumes it"}
	if strings.Join(subs, "|") != strings.Join(want, "|") {
		t.Errorf("Suspend session items = %q, want %q", subs, want)
	}
	if idle.Subtitle != "2 eligible · idle or done, off screen" {
		t.Errorf("Suspend idle sessions = %+v", idle)
	}
	if err := idle.Run(); err != nil || len(calls) != 1 || calls[0] != `session.suspend {"idle":true}` {
		t.Errorf("run idle: %v, calls %q", err, calls)
	}

	// A refusal is the item's error (cleaned for the footer).
	calls = nil
	res = rpc.SuspendResult{Refused: []rpc.SuspendRefusal{{Reason: "session \"idle-one\" is working;\x1b[2J only an idle session can be suspended"}}}
	for _, it := range Items(s, env) {
		if it.Title == "Suspend session" && strings.HasPrefix(it.Subtitle, "idle-one") {
			err := it.Run()
			if err == nil || strings.ContainsRune(err.Error(), '\x1b') || !strings.Contains(err.Error(), "is working") {
				t.Errorf("refused run: %v", err)
			}
		}
	}
	if len(calls) != 1 || calls[0] != `session.suspend {"ids":["eeeeeeee-5"]}` {
		t.Errorf("calls = %q", calls)
	}

	// Nothing eligible: no suspend items at all.
	none := sampleSnapshot()
	none.Sessions = none.Sessions[:2]
	for _, it := range Items(none, env) {
		if strings.HasPrefix(it.Title, "Suspend") {
			t.Errorf("unexpected %q with nothing eligible", it.Title)
		}
	}
}
