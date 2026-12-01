package cli

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ChahwanSong/adhoc/internal/flow"
	"github.com/ChahwanSong/adhoc/internal/store"
)

// TestFormFlowActions: the action form's operations (`adhoc form flow
// <verb>`): approve shows the denied calls and the rules it adds, asks,
// then approves and restarts the flow; a denial without a default rule
// or a task not waiting is refused with the way out; cancel asks; resume
// and promote run at once.
func TestFormFlowActions(t *testing.T) {
	ta := newTestApp(t)
	st := ta.flowStore(t)
	p, _ := ta.paths()
	work := t.TempDir()
	ctx := context.Background()
	sid := "55555555-5555-4555-8555-555555555555"
	seedFlow(t, st, &store.Flow{ID: "fx", Goal: "clean \x1b[2Jup", Cwd: work, State: flow.FlowNeedsApproval},
		store.FlowTask{ID: "rm", Title: "RM", Role: "implementer", Kind: flow.KindRead, State: flow.TaskNeedsApproval, SessionUUID: sid,
			ResultJSON: outcome(flow.Outcome{Result: flow.Result{Class: flow.ClassDenied, Denials: []flow.Denial{{Tool: "Bash", Input: "rm -rf build"}}}})},
		store.FlowTask{ID: "ml", Seq: 1, Title: "ML", Role: "implementer", Kind: flow.KindRead, State: flow.TaskNeedsApproval,
			ResultJSON: outcome(flow.Outcome{Result: flow.Result{Class: flow.ClassDenied, Denials: []flow.Denial{{Tool: "Bash", Input: "echo a\necho b"}}}})},
		store.FlowTask{ID: "ok", Seq: 2, Title: "OK", Role: "tester", Kind: flow.KindRead, State: flow.TaskDone, SessionUUID: sid},
	)
	_, j, closeStore, err := ta.flowJournal()
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore()

	act, err := ta.flowAction(p, j, "approve", "fx", "rm")
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Join(act.Lines, "\n")
	if !act.Confirm || !strings.Contains(text, "Bash: rm -rf build") || !strings.Contains(text, "Bash(rm -rf build)") ||
		strings.ContainsRune(text, 0x1b) {
		t.Errorf("approve form: confirm %v\n%s", act.Confirm, text)
	}
	msg, err := act.Run()
	if err != nil || !strings.Contains(msg, "approved Bash(rm -rf build)") {
		t.Fatalf("approve: %q, %v", msg, err)
	}
	if calls := ta.d.taken(); !slices.Equal(calls, []string{`flow.start {"id":"fx"}`}) {
		t.Errorf("approve calls = %q", calls)
	}
	if f, _ := st.GetFlow(ctx, "fx"); f.State != flow.FlowPending {
		t.Errorf("state after approve = %s", f.State)
	}
	for _, c := range []struct{ task, want string }{{"ml", "--rule"}, {"ok", "nothing to approve"}, {"nope", "no task"}, {"", "want <id> <task>"}} {
		act, err := ta.flowAction(p, j, "approve", "fx", c.task)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := act.Run(); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("approve %q: %v, want %q", c.task, err, c.want)
		}
	}

	act, _ = ta.flowAction(p, j, "promote", "fx", "ok")
	if act.Confirm {
		t.Error("promote asks")
	}
	if msg, err = act.Run(); err != nil || !strings.Contains(msg, "continues task ok") || !strings.Contains(msg, "note: flow fx") {
		t.Errorf("promote: %q, %v", msg, err)
	}
	if calls := ta.d.taken(); len(calls) != 1 || !strings.Contains(calls[0], `"resume":"`+sid+`"`) || strings.Contains(calls[0], `"trust"`) {
		t.Errorf("promote calls = %q", calls)
	}
	if !strings.Contains(msg, "claude asks whether to trust") {
		t.Errorf("untrusted promote message: %q", msg)
	}
	// The flow's folder is trusted: the promoted session in the task's
	// worktree is trusted like it (field demo flow I9).
	if err := os.MkdirAll(filepath.Dir(p.ClaudeJSON), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.ClaudeJSON, []byte(`{"projects":{"`+work+`":{"hasTrustDialogAccepted":true}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	act, _ = ta.flowAction(p, j, "promote", "fx", "ok")
	if msg, err := act.Run(); err != nil || strings.Contains(msg, "trust") {
		t.Errorf("trusted promote: %q, %v", msg, err)
	}
	if calls := ta.d.taken(); len(calls) != 1 || !strings.Contains(calls[0], `"trust":true`) {
		t.Errorf("trusted promote calls = %q", calls)
	}

	act, _ = ta.flowAction(p, j, "cancel", "fx", "")
	if !act.Confirm || !strings.Contains(act.Title, "Cancel flow fx") {
		t.Errorf("cancel form = %+v", act)
	}
	if msg, err := act.Run(); err != nil || !strings.Contains(msg, "cancelled") {
		t.Errorf("cancel: %q, %v", msg, err)
	}
	act, _ = ta.flowAction(p, j, "resume", "fx", "")
	if msg, err := act.Run(); err != nil || !strings.Contains(msg, "resumed") {
		t.Errorf("resume: %q, %v", msg, err)
	}
	act, _ = ta.flowAction(p, j, "resume", "nope", "")
	if _, err := act.Run(); err == nil || !strings.Contains(err.Error(), `no flow "nope"`) {
		t.Errorf("resume of an unknown flow: %v", err)
	}
	if _, err := ta.flowAction(p, j, "explode", "fx", ""); err == nil {
		t.Error("unknown verb accepted")
	}
	if code := ta.exec("form", "flow", "approve"); code != 2 {
		t.Errorf("form flow without an id: exit %d", code)
	}
}

// TestLiveFlowInterrupted: the live view (flow show --follow, Enter on
// the Flows tab) shows a task stored running as interrupted once no
// runner holds its flow, and as running while one does (field demo flow
// N4: it kept "running" and a spinner after a cancel or the budget).
func TestLiveFlowInterrupted(t *testing.T) {
	v := flowView{flowRow: flowRow{ID: "f1", State: flow.FlowBudgetExhausted},
		Tasks: []flowTaskView{{ID: "a", State: flow.TaskRunning}, {ID: "b", State: flow.TaskDone}}}
	if got := liveFlow(v).Tasks; got[0].State != flow.TaskInterrupted || got[1].State != flow.TaskDone {
		t.Errorf("no runner: %+v", got)
	}
	v.Running = true
	if got := liveFlow(v).Tasks; got[0].State != flow.TaskRunning {
		t.Errorf("runner active: %+v", got)
	}
}

// TestLogTailer: the live view's log tail is the task's latest log
// rendered like `flow logs`, re-read only when the file changed, and
// only its end for a big log.
func TestLogTailer(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("001-edit-work.jsonl", `{"type":"result","subtype":"success","result":"first run"}`+"\n")
	write("004-edit-verify.jsonl", strings.Join([]string{
		`{"type":"system","subtype":"init","session_id":"s1","model":"haiku"}`,
		`{"type":"assistant","session_id":"s1","message":{"content":[{"type":"text","text":"checking \u001b]0;x\u0007it"}]}}`,
	}, "\n")+"\n")
	write("002-other-work.jsonl", `{"type":"result","subtype":"success","result":"other"}`+"\n")
	lt := &logTailer{dir: dir}
	lines, stage := lt.tail("edit", 50)
	text := strings.Join(lines, "\n")
	if stage != flow.StageVerify || !strings.Contains(text, "started (model haiku") || strings.Contains(text, "first run") ||
		strings.Contains(text, "other") || strings.ContainsRune(text, 0x1b) {
		t.Errorf("tail = %q (stage %q)", lines, stage)
	}
	// Appending changes the tail; n limits it.
	f, _ := os.OpenFile(filepath.Join(dir, "004-edit-verify.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"type":"result","subtype":"success","is_error":false,"result":"verdict pass","total_cost_usd":0.01}` + "\n")
	f.Close()
	lines, _ = lt.tail("edit", 3)
	if len(lines) != 3 || !strings.Contains(strings.Join(lines, "\n"), "verdict pass") {
		t.Errorf("tail after append = %q", lines)
	}
	if lines, _ := lt.tail("nope", 10); lines != nil {
		t.Errorf("tail of a task without logs = %q", lines)
	}
	// A big log: only its end is read (the cut first line is skipped).
	big := strings.Repeat(`{"type":"assistant","session_id":"s","message":{"content":[{"type":"text","text":"`+strings.Repeat("x", 200)+`"}]}}`+"\n", 8000)
	write("009-big-work.jsonl", big+`{"type":"assistant","session_id":"s","message":{"content":[{"type":"text","text":"the end"}]}}`+"\n")
	lines, _ = lt.tail("big", 5)
	if len(lines) == 0 || !strings.Contains(lines[len(lines)-1], "the end") {
		t.Errorf("big tail = %q", lines)
	}
}
