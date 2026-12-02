package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/flow"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/store"
)

// flowStore opens the test app's store.
func (ta *testApp) flowStore(t *testing.T) *store.Store {
	t.Helper()
	p, err := ta.paths()
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Ensure(); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(p.DBFile)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// seedFlow records a flow with tasks.
func seedFlow(t *testing.T, st *store.Store, f *store.Flow, tasks ...store.FlowTask) {
	t.Helper()
	ctx := context.Background()
	if f.OptionsJSON == "" {
		f.OptionsJSON = "{}"
	}
	if err := st.CreateFlow(ctx, f); err != nil {
		t.Fatal(err)
	}
	if err := st.ReplaceFlowTasks(ctx, f.ID, tasks); err != nil {
		t.Fatal(err)
	}
}

func outcome(o flow.Outcome) string {
	b, _ := json.Marshal(o)
	return string(b)
}

func TestFlowNewStartsRunner(t *testing.T) {
	ta := newTestApp(t)
	work := t.TempDir()
	if code := ta.exec("flow", "new", "README에 사용법을 추가해", "--cwd", work, "--max-workers", "2", "--yolo", "--model", "haiku"); code != 0 {
		t.Fatalf("exit %d: %s", code, ta.errb)
	}
	st := ta.flowStore(t)
	flows, err := st.ListFlows(context.Background())
	if err != nil || len(flows) != 1 {
		t.Fatalf("flows = %v, %v", flows, err)
	}
	f := flows[0]
	o, _ := flow.ParseOptions(f.OptionsJSON)
	if f.Goal != "README에 사용법을 추가해" || f.Cwd != work || f.State != flow.FlowPending || o.MaxWorkers != 2 || !o.Yolo || o.Model != "haiku" {
		t.Errorf("flow = %+v options %+v", f, o)
	}
	if calls := ta.d.taken(); !slices.Equal(calls, []string{`flow.start {"id":"` + f.ID + `"}`}) {
		t.Errorf("calls = %q", calls)
	}
	if !strings.Contains(ta.out.String(), f.ID) || !strings.Contains(ta.out.String(), "flow show "+f.ID+" --follow") {
		t.Errorf("output = %q", ta.out)
	}

	if code := ta.exec("flow", "new"); code != 2 {
		t.Errorf("flow new without a goal: exit %d", code)
	}
	if code := ta.exec("flow", "new", "x", "--cwd", filepath.Join(work, "missing")); code != 1 {
		t.Errorf("flow new in a missing dir: exit %d", code)
	}
	if code := ta.exec("flow", "bogus"); code != 2 {
		t.Errorf("flow bogus: exit %d", code)
	}
	if code := ta.exec("flow"); code != 2 {
		t.Errorf("flow: exit %d", code)
	}
	// The daemon refusing leaves the flow recorded, with the way out.
	ta.d.fail = rpc.MethodFlowStart
	if code := ta.exec("flow", "new", "y", "--cwd", work); code != 1 || !strings.Contains(ta.errb.String(), "adhoc flow run") {
		t.Errorf("flow new with a failing daemon: exit %d, %s", code, ta.errb)
	}
	if flows, _ := st.ListFlows(context.Background()); len(flows) != 2 {
		t.Errorf("flows after a failed start = %d", len(flows))
	}
}

func TestFlowListShow(t *testing.T) {
	ta := newTestApp(t)
	st := ta.flowStore(t)
	work := t.TempDir()
	seedFlow(t, st, &store.Flow{ID: "f1", Goal: "evil \x1b[31mgoal\x1b]0;x\x07", Cwd: work, State: flow.FlowNeedsApproval,
		Error: "tasks wait for approval", Summary: "Flow f1: needs_approval\n\x1b[2Jdone"},
		store.FlowTask{ID: "a", Title: "A", Role: "explorer", Kind: flow.KindRead, State: flow.TaskDone,
			ResultJSON: outcome(flow.Outcome{Result: flow.Result{OK: true, Text: "found it\x1b[1m"}})},
		store.FlowTask{ID: "b", Seq: 1, Title: "B", Role: "implementer", Kind: flow.KindWrite, State: flow.TaskNeedsApproval, Attempt: 1,
			ResultJSON: outcome(flow.Outcome{Result: flow.Result{Class: flow.ClassDenied, Denials: []flow.Denial{{Tool: "Bash", Input: "rm -rf build"}}}})},
	)
	seedFlow(t, st, &store.Flow{ID: "f2", Goal: "second", Cwd: work, State: flow.FlowDone})

	if code := ta.exec("flow", "list"); code != 0 {
		t.Fatalf("list: exit %d %s", code, ta.errb)
	}
	out := ta.out.String()
	for _, want := range []string{"ID", "f1", "needs_approval", "1/2", "f2", "done", "0/0", "second"} {
		if !strings.Contains(out, want) {
			t.Errorf("list lacks %q:\n%s", want, out)
		}
	}
	if strings.ContainsRune(out, 0x1b) || strings.ContainsRune(out, 0x07) {
		t.Errorf("list prints control characters: %q", out)
	}
	if code := ta.exec("flow", "ls", "--json"); code != 0 {
		t.Fatalf("list --json: exit %d", code)
	}
	var rows []flowRow
	if err := json.Unmarshal(ta.out.Bytes(), &rows); err != nil || len(rows) != 2 {
		t.Fatalf("list --json = %v %s", err, ta.out)
	}

	if code := ta.exec("flow", "show", "f1"); code != 0 {
		t.Fatalf("show: exit %d %s", code, ta.errb)
	}
	out = ta.out.String()
	for _, want := range []string{"Flow f1: needs_approval, 1/2 tasks done", "denied Bash: rm -rf build", "found it",
		"adhoc flow approve f1 b", "implementer", "Flow f1: needs_approval"} {
		if !strings.Contains(out, want) {
			t.Errorf("show lacks %q:\n%s", want, out)
		}
	}
	if strings.ContainsRune(out, 0x1b) || strings.ContainsRune(out, 0x07) {
		t.Errorf("show prints control characters: %q", out)
	}
	if code := ta.exec("flow", "show", "f1", "--json"); code != 0 {
		t.Fatalf("show --json: exit %d", code)
	}
	var v flowView
	if err := json.Unmarshal(ta.out.Bytes(), &v); err != nil || len(v.Tasks) != 2 || len(v.Tasks[1].Denials) != 1 {
		t.Fatalf("show --json = %v %+v", err, v)
	}
	// --follow of a stopped flow prints it once and returns.
	if code := ta.exec("flow", "show", "f2", "--follow"); code != 0 || !strings.Contains(ta.out.String(), "Flow f2: done") {
		t.Errorf("show --follow: exit %d %q", code, ta.out)
	}
	if code := ta.exec("flow", "show", "nope"); code != 1 {
		t.Errorf("show of an unknown flow: exit %d", code)
	}
	if code := ta.exec("flow", "show"); code != 2 {
		t.Errorf("show without id: exit %d", code)
	}
}

func TestFlowApproveResumeCancel(t *testing.T) {
	ta := newTestApp(t)
	st := ta.flowStore(t)
	work := t.TempDir()
	ctx := context.Background()
	seedFlow(t, st, &store.Flow{ID: "ap", Goal: "g", Cwd: work, State: flow.FlowNeedsApproval},
		store.FlowTask{ID: "b", Title: "B", Role: "implementer", Kind: flow.KindRead, State: flow.TaskNeedsApproval, SessionUUID: "s",
			ResultJSON: outcome(flow.Outcome{Result: flow.Result{Class: flow.ClassDenied, Denials: []flow.Denial{{Tool: "Bash", Input: "make lint"}}}})},
		store.FlowTask{ID: "c", Seq: 1, Title: "C", Role: "tester", Kind: flow.KindRead, State: flow.TaskFailed, Attempt: 2},
	)
	if code := ta.exec("flow", "approve", "ap", "b", "--rule", "Bash(make *)"); code != 0 {
		t.Fatalf("approve: exit %d %s", code, ta.errb)
	}
	if !strings.Contains(ta.out.String(), "Bash(make *)") {
		t.Errorf("approve output = %q", ta.out)
	}
	if calls := ta.d.taken(); !slices.Equal(calls, []string{`flow.start {"id":"ap"}`}) {
		t.Errorf("approve calls = %q", calls)
	}
	f, _ := st.GetFlow(ctx, "ap")
	if o, _ := flow.ParseOptions(f.OptionsJSON); !slices.Equal(o.RoleAllow["implementer"], []string{"Bash(make *)"}) || f.State != flow.FlowPending {
		t.Errorf("after approve: %s %+v", f.State, o)
	}
	if code := ta.exec("flow", "approve", "ap", "b"); code != 1 {
		t.Errorf("approving twice: exit %d", code)
	}
	if code := ta.exec("flow", "approve", "ap"); code != 2 {
		t.Errorf("approve without task: exit %d", code)
	}
	if code := ta.exec("flow", "approve", "ap", "nope"); code != 1 {
		t.Errorf("approve of an unknown task: exit %d", code)
	}

	st.SetFlowState(ctx, "ap", flow.FlowFailed, "x")
	if code := ta.exec("flow", "resume", "ap"); code != 0 {
		t.Fatalf("resume: exit %d %s", code, ta.errb)
	}
	if calls := ta.d.taken(); !slices.Equal(calls, []string{`flow.start {"id":"ap"}`}) {
		t.Errorf("resume calls = %q", calls)
	}
	if tk, _ := st.GetFlowTask(ctx, "ap", "c"); tk.State != flow.TaskPending || tk.Attempt != 0 {
		t.Errorf("c after resume: %s %d", tk.State, tk.Attempt)
	}
	if code := ta.exec("flow", "resume", "nope"); code != 1 {
		t.Errorf("resume of an unknown flow: exit %d", code)
	}

	if code := ta.exec("flow", "cancel", "ap", "--grace", "10ms"); code != 0 {
		t.Fatalf("cancel: exit %d %s", code, ta.errb)
	}
	if f, _ := st.GetFlow(ctx, "ap"); f.State != flow.FlowCancelled {
		t.Errorf("state after cancel = %s", f.State)
	}
	if !strings.Contains(ta.out.String(), "adhoc flow resume ap") {
		t.Errorf("cancel output = %q", ta.out)
	}
	if code := ta.exec("flow", "cancel", "nope"); code != 1 {
		t.Errorf("cancel of an unknown flow: exit %d", code)
	}
}

func TestFlowPromote(t *testing.T) {
	ta := newTestApp(t)
	st := ta.flowStore(t)
	work := t.TempDir()
	if err := os.Mkdir(work+"/wt", 0o755); err != nil {
		t.Fatal(err)
	}
	sid := "44444444-4444-4444-8444-444444444444"
	seedFlow(t, st, &store.Flow{ID: "pm", Goal: "g", Cwd: work, State: flow.FlowDone},
		store.FlowTask{ID: "w", Title: "W", Role: "implementer", Kind: flow.KindWrite, State: flow.TaskDone, SessionUUID: sid, Worktree: work + "/wt"},
		store.FlowTask{ID: "n", Seq: 1, Title: "N", Role: "explorer", Kind: flow.KindRead, State: flow.TaskPending},
	)
	if code := ta.exec("flow", "promote", "pm", "w", "--trust"); code != 0 {
		t.Fatalf("promote: exit %d %s", code, ta.errb)
	}
	want := `session.new {"name":"flow-pm-w","cwd":"` + work + `/wt","trust":true,"resume":"` + sid + `"}`
	if calls := ta.d.taken(); !slices.Equal(calls, []string{want}) {
		t.Errorf("promote calls = %q, want %q", calls, want)
	}
	if !strings.Contains(ta.out.String(), "01234567") {
		t.Errorf("promote output = %q", ta.out)
	}
	if code := ta.exec("flow", "promote", "pm", "n"); code != 1 {
		t.Errorf("promoting a task that never ran: exit %d", code)
	}
}

func TestFlowLogs(t *testing.T) {
	ta := newTestApp(t)
	p, _ := ta.paths()
	dir := flow.LogDir(p.FlowsDir, "lg")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("001-flow-plan.jsonl", `{"type":"result","subtype":"success","is_error":false,"result":"{\"tasks\":[]}","total_cost_usd":0.01}`+"\n")
	write("002-add-readme-work.jsonl", strings.Join([]string{
		`{"type":"system","subtype":"init","session_id":"s1","model":"haiku","tools":["Bash"]}`,
		`{"type":"assistant","session_id":"s1","message":{"content":[{"type":"text","text":"I will edit \u001b[31mREADME"}]}}`,
		`{"type":"assistant","session_id":"s1","message":{"content":[{"type":"tool_use","name":"Edit","id":"t1","input":{"file_path":"README.md"}}]}}`,
		`{"type":"result","subtype":"success","is_error":false,"terminal_reason":"completed","session_id":"s1","total_cost_usd":0.02,"result":"added usage","permission_denials":[]}`,
	}, "\n")+"\n")
	write("003-other-verify.jsonl", `{"type":"result","subtype":"success","is_error":false,"result":"ok"}`+"\n")
	write("notes.txt", "ignored")

	if code := ta.exec("flow", "logs", "lg"); code != 0 {
		t.Fatalf("logs: exit %d %s", code, ta.errb)
	}
	out := ta.out.String()
	for _, want := range []string{"== (flow) plan", "== add-readme work", "started (model haiku", "tool Edit", "added usage", "== other verify", "$0.0200"} {
		if !strings.Contains(out, want) {
			t.Errorf("logs lack %q:\n%s", want, out)
		}
	}
	if strings.ContainsRune(out, 0x1b) {
		t.Errorf("logs print escapes: %q", out)
	}
	if code := ta.exec("flow", "logs", "lg", "add-readme"); code != 0 || strings.Contains(ta.out.String(), "other") {
		t.Errorf("logs of one task: exit %d\n%s", code, ta.out)
	}
	if code := ta.exec("flow", "logs", "lg", "add-readme", "--raw"); code != 0 || !strings.Contains(ta.out.String(), `"type":"system"`) {
		t.Errorf("raw logs: exit %d\n%s", code, ta.out)
	}
	if code := ta.exec("flow", "logs", "lg", "nope"); code != 1 {
		t.Errorf("logs of an unknown task: exit %d", code)
	}
	if code := ta.exec("flow", "logs", "none"); code != 1 {
		t.Errorf("logs of a flow without logs: exit %d", code)
	}
	if code := ta.exec("flow", "logs", "../x"); code != 1 {
		t.Errorf("logs of an invalid id: exit %d", code)
	}
}

func TestParseLogName(t *testing.T) {
	cases := map[string]logFile{
		"001-flow-plan.jsonl":             {seq: 1, task: "flow", stage: "plan"},
		"012-add-readme-usage-work.jsonl": {seq: 12, task: "add-readme-usage", stage: "work"},
	}
	for name, want := range cases {
		got, ok := parseLogName(name)
		if !ok || got != want {
			t.Errorf("parseLogName(%q) = %+v %v, want %+v", name, got, ok, want)
		}
	}
	for _, bad := range []string{"x.txt", "001.jsonl", "abc-t-work.jsonl", "001-work.jsonl"} {
		if _, ok := parseLogName(bad); ok {
			t.Errorf("parseLogName(%q) ok", bad)
		}
	}
}

// TestFlowRunForwardsUpdates runs `flow run` on a flow whose tasks are all
// done (so no claude starts): the runner finishes it, prints the summary
// and forwards its updates to the daemon.
func TestFlowRunForwardsUpdates(t *testing.T) {
	ta := newTestApp(t)
	st := ta.flowStore(t)
	work := t.TempDir()
	seedFlow(t, st, &store.Flow{ID: "rn", Goal: "g", Cwd: work, State: flow.FlowRunning},
		store.FlowTask{ID: "a", Title: "A", Role: "explorer", Kind: flow.KindRead, State: flow.TaskDone,
			ResultJSON: outcome(flow.Outcome{Result: flow.Result{OK: true, Text: "fine"}})},
	)
	if code := ta.exec("flow", "run", "rn"); code != 0 {
		t.Fatalf("run: exit %d %s", code, ta.errb)
	}
	if f, _ := st.GetFlow(context.Background(), "rn"); f.State != flow.FlowDone {
		t.Errorf("state = %s", f.State)
	}
	if !strings.Contains(ta.out.String(), "Flow rn: done") {
		t.Errorf("run output = %q", ta.out)
	}
	var updates int
	for _, c := range ta.d.taken() {
		if strings.HasPrefix(c, rpc.MethodFlowUpdate+" ") && strings.Contains(c, `"flowId":"rn"`) {
			updates++
		}
	}
	if updates == 0 {
		t.Error("no flow.update reached the daemon")
	}
	// A done flow is not run again.
	if code := ta.exec("flow", "run", "rn"); code != 1 {
		t.Errorf("run of a done flow: exit %d", code)
	}
	if code := ta.exec("flow", "run"); code != 2 {
		t.Errorf("run without id: exit %d", code)
	}
}

func TestFlowNewAllowClaudeConfig(t *testing.T) {
	ta := newTestApp(t)
	work := t.TempDir()
	ctx := context.Background()
	if code := ta.exec("flow", "new", "settings.json에 훅을 추가해", "--cwd", work, "--allow-claude-config"); code != 0 {
		t.Fatalf("exit %d: %s", code, ta.errb)
	}
	st := ta.flowStore(t)
	flows, err := st.ListFlows(ctx)
	if err != nil || len(flows) != 1 {
		t.Fatalf("flows = %v, %v", flows, err)
	}
	id := flows[0].ID
	if o, _ := flow.ParseOptions(flows[0].OptionsJSON); !o.AllowClaudeConfig {
		t.Errorf("options = %s, want allowClaudeConfig", flows[0].OptionsJSON)
	}
	if code := ta.exec("flow", "show", id); code != 0 || !strings.Contains(ta.out.String(), "claude config: allowed (--allow-claude-config)") {
		t.Errorf("show: exit %d\n%s", code, ta.out)
	}
	// A resume (one that rewrites the options for a new budget too)
	// keeps the opt-in.
	st.SetFlowState(ctx, id, flow.FlowFailed, "x")
	if code := ta.exec("flow", "resume", id, "--budget-usd", "5"); code != 0 {
		t.Fatalf("resume: exit %d %s", code, ta.errb)
	}
	f, _ := st.GetFlow(ctx, id)
	if o, _ := flow.ParseOptions(f.OptionsJSON); !o.AllowClaudeConfig || o.BudgetUSD != 5 {
		t.Errorf("options after resume = %s", f.OptionsJSON)
	}
	// Without the flag nothing is allowed, and show says nothing.
	if code := ta.exec("flow", "new", "x", "--cwd", work); code != 0 {
		t.Fatalf("exit %d: %s", code, ta.errb)
	}
	flows, _ = st.ListFlows(ctx)
	for _, f := range flows {
		if f.ID == id {
			continue
		}
		if o, _ := flow.ParseOptions(f.OptionsJSON); o.AllowClaudeConfig {
			t.Errorf("flow new without the flag: options %s", f.OptionsJSON)
		}
		if code := ta.exec("flow", "show", f.ID); code != 0 || strings.Contains(ta.out.String(), "claude config") {
			t.Errorf("show without the flag: exit %d\n%s", code, ta.out)
		}
	}
	if !strings.Contains(helpText, "[--allow-claude-config]") {
		t.Error("help text lacks --allow-claude-config")
	}
	// flow resume --allow-claude-config turns the opt-in on for a flow
	// created without it (after a refusal the user reviewed).
	var other string
	for _, f := range flows {
		if f.ID != id {
			other = f.ID
		}
	}
	st.SetFlowState(ctx, other, flow.FlowFailed, "x")
	if code := ta.exec("flow", "resume", other, "--allow-claude-config"); code != 0 {
		t.Fatalf("resume --allow-claude-config: exit %d %s", code, ta.errb)
	}
	if f, _ := st.GetFlow(ctx, other); !strings.Contains(f.OptionsJSON, `"allowClaudeConfig":true`) {
		t.Errorf("options after resume --allow-claude-config = %s", f.OptionsJSON)
	}
}

// TestSubcommandHelp: -h/--help on a subcommand prints its usage and
// flags on stdout and exits 0.
func TestSubcommandHelp(t *testing.T) {
	for _, c := range []struct {
		args []string
		want []string
	}{
		{[]string{"flow", "new", "--help"}, []string{"adhoc flow new", "-allow-claude-config"}},
		{[]string{"flow", "resume", "-h"}, []string{"adhoc flow resume <id>", "-allow-claude-config", "-budget-usd"}},
		{[]string{"new", "--help"}, []string{"adhoc new", "flags:"}},
	} {
		ta := newTestApp(t)
		if code := ta.exec(c.args...); code != 0 {
			t.Errorf("%q: exit %d (%s)", c.args, code, ta.errb)
		}
		for _, w := range c.want {
			if !strings.Contains(ta.out.String(), w) {
				t.Errorf("%q: output lacks %q:\n%s", c.args, w, ta.out)
			}
		}
	}
}

func TestShortAge(t *testing.T) {
	for d, want := range map[string]string{"30s": "30s", "5m": "5m", "3h": "3h", "72h": "3d"} {
		dur, _ := time.ParseDuration(d)
		if got := shortAge(dur); got != want {
			t.Errorf("shortAge(%s) = %s, want %s", d, got, want)
		}
	}
	if clipRunes("가나다라", 3) != "가나…" || clipRunes("ab", 3) != "ab" {
		t.Error("clipRunes")
	}
}
