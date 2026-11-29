//go:build e2e

package e2e

// v0.5 orchestration end to end (plan Task 5): the M-a toggle makes the
// plugin's sync UserPromptSubmit hook return the protocol as
// additionalContext, which fakeclaude logs to $FAKECLAUDE_LOG.context, and
// an orchestrator's role agents show up as a live tree in the sidebar.

import (
	"bufio"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/orchestrate"
	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// contextRecord is one line of fakeclaude's context log: additionalContext
// a sync hook returned.
type contextRecord struct {
	AdhocSid      string `json:"adhocSid"`
	Event         string `json:"event"`
	Prompt        string `json:"prompt"`
	Source        string `json:"source"`
	Orchestration bool   `json:"orchestration"`
	Context       string `json:"context"`
}

// contexts reads the context records of session id so far.
func (h *Harness) contexts(id string) []contextRecord {
	h.t.Helper()
	f, err := os.Open(h.FakeLog + ".context")
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		h.t.Fatal(err)
	}
	defer f.Close()
	var out []contextRecord
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		var r contextRecord
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			h.t.Fatalf("context log line %q: %v", sc.Text(), err)
		}
		if r.AdhocSid == id {
			out = append(out, r)
		}
	}
	return out
}

func countKind(evs []Event, kind string) int {
	n := 0
	for _, e := range evs {
		if e.Kind == kind {
			n++
		}
	}
	return n
}

// turn types prompt into session id and waits until its turn has ended
// (one more Stop in the event log).
func turn(h *Harness, id, prompt string) {
	h.t.Helper()
	before := countKind(h.Events(id), "Stop")
	h.SessionLine(id, prompt)
	h.WaitFor("the Stop of "+prompt, 10*time.Second, func() bool {
		return countKind(h.Events(id), "Stop") > before
	})
}

func orchestrateIs(on bool) func(rpc.SessionView) bool {
	return func(v rpc.SessionView) bool { return v.Orchestrate == on }
}

func TestOrchestrateToggleInjects(t *testing.T) {
	h := New(t)
	id := h.NewSession("orch")
	waitHooked(h, id)

	// The default profile leaves orchestration off: no context at all.
	turn(h, id, "before")
	if got := h.contexts(id); len(got) != 0 {
		t.Fatalf("context while off: %+v", got)
	}
	h.WaitSidebar("the row without ⚙", 5*time.Second, func(s string) bool {
		return strings.Contains(s, "orch") && !strings.Contains(s, "⚙")
	})

	// M-a turns it on for the shown session: the sidebar marks the row at
	// once and the next prompt carries the protocol.
	h.Keys("M-a")
	h.WaitSession(id, 5*time.Second, orchestrateIs(true))
	h.WaitSidebar("the ⚙ marker", 5*time.Second, func(s string) bool { return strings.Contains(s, "⚙") })
	turn(h, id, "review and implement this")
	got := h.contexts(id)
	if len(got) != 1 {
		t.Fatalf("context records after one prompt = %+v", got)
	}
	r := got[0]
	if r.Event != "UserPromptSubmit" || r.Prompt != "review and implement this" || !r.Orchestration ||
		!strings.HasPrefix(r.Context, orchestrate.Marker) || !strings.Contains(r.Context, "adhoc:reviewer") {
		t.Errorf("injected record = %+v", r)
	}

	// /clear starts a new conversation: SessionStart injects it again.
	h.SessionLine(id, "/clear")
	h.WaitFor("the protocol at SessionStart(clear)", 10*time.Second, func() bool {
		return slices.ContainsFunc(h.contexts(id), func(r contextRecord) bool {
			return r.Event == "SessionStart" && r.Source == "clear" && r.Orchestration
		})
	})

	// Background agents report back in automatic <task-notification>
	// turns, which never get the protocol (the user prompt that launched
	// them does).
	n := len(h.contexts(id))
	stops := countKind(h.Events(id), "Stop")
	h.SessionLine(id, "/fake subagents 2 1")
	h.WaitSession(id, 5*time.Second, func(v rpc.SessionView) bool { return v.Subagents == 2 })
	// Two Stops: the launching turn's and the automatic turn's, which
	// comes after its sync UserPromptSubmit hooks.
	h.WaitFor("the automatic turn to end", 15*time.Second, func() bool {
		return countKind(h.Events(id), "Stop") >= stops+2
	})
	got = h.contexts(id)
	for _, r := range got {
		if strings.HasPrefix(r.Prompt, "<task-notification>") {
			t.Errorf("context injected into an automatic turn: %+v", r)
		}
	}
	if len(got) != n+1 || got[n].Prompt != "/fake subagents 2 1" || !got[n].Orchestration {
		t.Errorf("records after the subagents prompt = %+v", got[n:])
	}

	// M-a again turns it off: one notice that the mode is off, then
	// nothing.
	h.Keys("M-a")
	h.WaitSession(id, 5*time.Second, orchestrateIs(false))
	h.WaitSidebar("the ⚙ marker to go", 5*time.Second, func(s string) bool { return !strings.Contains(s, "⚙") })
	n = len(h.contexts(id))
	turn(h, id, "after off")
	got = h.contexts(id)
	if len(got) != n+1 || got[n].Orchestration || !strings.Contains(got[n].Context, "OFF") {
		t.Fatalf("records after switching off = %+v", got[n:])
	}
	turn(h, id, "after off again")
	if got := h.contexts(id); len(got) != n+1 {
		t.Errorf("context after the off notice: %+v", got[n+1:])
	}
}

// treeLine reports whether a sidebar line holds the tree branch, then the
// icon and role (without the adhoc: namespace).
func treeLine(sidebar, branch, iconRole string) bool {
	for _, l := range strings.Split(sidebar, "\n") {
		if i := strings.Index(l, branch+" "); i >= 0 && strings.Contains(l[i:], iconRole) {
			return true
		}
	}
	return false
}

func TestAgentTreeShown(t *testing.T) {
	h := New(t)
	id := h.MustCLI("new", "--name", "team", "--cwd", h.Work, "--profile", "orchestrator")
	h.WaitState(shownIs(id), 10*time.Second)
	waitHooked(h, id)
	if v, _ := Session(h.State(), id); !v.Orchestrate {
		t.Fatalf("the orchestrator profile did not turn orchestration on: %+v", v)
	}
	h.WaitSidebar("the ⚙ marker", 5*time.Second, func(s string) bool { return strings.Contains(s, "team ⚙") })

	// An implementer and a reviewer launched in one message, running in
	// the background for 4 s.
	h.SessionLine(id, "/fake orchestrate 4")
	v := h.WaitSession(id, 5*time.Second, func(v rpc.SessionView) bool {
		return len(v.Agents) == 2 && v.Agents[0].State == rpc.AgentRunning && v.Agents[1].State == rpc.AgentRunning
	})
	if v.Agents[0].Type != "adhoc:implementer" || v.Agents[1].Type != "adhoc:reviewer" {
		t.Errorf("running team = %+v", v.Agents)
	}
	sb := h.WaitSidebar("the running team", 5*time.Second, func(s string) bool {
		return strings.Contains(s, "↯2") && treeLine(s, "├", "implementer") && treeLine(s, "└", "reviewer")
	})
	if strings.Contains(sb, "adhoc:") {
		t.Errorf("the tree shows the namespace:\n%s", sb)
	}

	// Both finish: the tree keeps them as done (✓) with their results,
	// the chip goes and the turn ends.
	v = h.WaitSession(id, 15*time.Second, func(v rpc.SessionView) bool {
		return v.Subagents == 0 && len(v.Agents) == 2 && v.Agents[0].State == rpc.AgentDone &&
			v.Agents[1].State == rpc.AgentDone && (v.State == "idle" || v.State == "done")
	})
	for _, a := range v.Agents {
		if !strings.Contains(a.Summary, "fake result") {
			t.Errorf("finished agent without its result: %+v", a)
		}
	}
	h.WaitSidebar("the finished team", 5*time.Second, func(s string) bool {
		return !strings.Contains(s, "↯") && strings.Contains(s, "✓ implementer") && strings.Contains(s, "✓ reviewer")
	})

	evs := h.Events(id)
	for _, role := range []string{"adhoc:implementer", "adhoc:reviewer"} {
		for _, kind := range []string{"SubagentStart", "SubagentStop"} {
			if !slices.ContainsFunc(evs, func(e Event) bool { return e.Kind == kind && strings.HasPrefix(e.Detail, role) }) {
				t.Errorf("no %s of %s in the event log %+v", kind, role, evs)
			}
		}
	}
}
