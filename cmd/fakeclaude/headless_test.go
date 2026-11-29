package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ChahwanSong/adhoc/internal/flow"
)

// runP runs `fakeclaude args...` in e.cwd with the flow environment and
// returns stdout and the exit code.
func runP(t *testing.T, e env, stage, task string, args ...string) ([]byte, int) {
	t.Helper()
	cmd := exec.Command(binPath, args...)
	cmd.Dir = e.cwd
	cmd.Env = e.vars("ADHOC_FLOW=f1", "ADHOC_FLOW_TASK="+task, "ADHOC_FLOW_STAGE="+stage)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	if code != 0 && code != 1 {
		t.Logf("stderr: %s", errb.String())
	}
	return out.Bytes(), code
}

func workerArgv(sessionFlag, sid, prompt string, extra ...string) []string {
	args := []string{"-p", "--output-format", "stream-json", "--verbose", "--include-hook-events", sessionFlag, sid,
		"--permission-mode", "acceptEdits", "--permission-prompts", "none", "--allowedTools", "Bash(go test *)", "Read"}
	args = append(args, extra...)
	return append(args, "--", prompt)
}

// TestHeadlessPlanner: the planner call prints the plan as
// structured_output that flow.Classify accepts, without a transcript.
func TestHeadlessPlanner(t *testing.T) {
	e := newEnv(t)
	plan := `{"tasks":[{"id":"a","title":"A","role":"explorer","kind":"read","deps":[],"brief":"b","acceptance":"","files":[]}],"notes":""}`
	planFile := filepath.Join(t.TempDir(), "plan.json")
	if err := os.WriteFile(planFile, []byte(plan+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, code := runP(t, e, "plan", "", "-p", "--output-format", "json", "--json-schema", "{}", "--no-session-persistence",
		"--permission-mode", "plan", "--", "Goal:\nsomething\nFAKE plan file "+planFile)
	res := flow.Classify(code, out, "")
	if !res.OK {
		t.Fatalf("planner result %+v (exit %d): %s", res, code, out)
	}
	p, err := flow.ParsePlan(res.Structured)
	if err != nil || len(p.Tasks) != 1 || p.Tasks[0].ID != "a" {
		t.Fatalf("plan %+v, %v", p, err)
	}
	if m, _ := filepath.Glob(filepath.Join(e.home, "projects", "*", "*.jsonl")); len(m) != 0 {
		t.Fatalf("--no-session-persistence wrote transcripts %v", m)
	}
	calls := readFlowLog(t, e)
	if len(calls) != 1 || calls[0].Stage != "plan" || calls[0].Flow != "f1" || calls[0].Format != "json" {
		t.Fatalf("flow log %+v", calls)
	}
}

// TestHeadlessWorkerDirectives: a worker writes files, reports denials
// and the session resumes with its original brief's directives.
func TestHeadlessWorkerDirectives(t *testing.T) {
	e := newEnv(t)
	brief := "do it\nFAKE work write sub/out.txt hello world\nFAKE work say finished\nFAKE verify fail nope\nFAKE work sleep-once 1"
	out, code := runP(t, e, "work", "t1", workerArgv("--session-id", testUUID, brief)...)
	res, err := flow.ParseStream(bytes.NewReader(out), nil)
	if err != nil {
		t.Fatal(err)
	}
	res = flow.Classify(code, out, "")
	if !res.OK || res.Text != "finished" || res.SessionID != testUUID {
		t.Fatalf("worker result %+v: %s", res, out)
	}
	if data, err := os.ReadFile(filepath.Join(e.cwd, "sub", "out.txt")); err != nil || string(data) != "hello world\n" {
		t.Fatalf("written file %q, %v", data, err)
	}
	if !fileExists(e.transcriptPath(testUUID)) {
		t.Fatal("no transcript for the worker session")
	}
	// A second --session-id with the same uuid is refused like claude.
	if _, code := runP(t, e, "work", "t1", workerArgv("--session-id", testUUID, brief)...); code != 1 {
		t.Fatalf("reused session id: exit %d", code)
	}
	// Resume: the brief's directives apply again from the transcript.
	os.Remove(filepath.Join(e.cwd, "sub", "out.txt"))
	out, code = runP(t, e, "work", "t1", workerArgv("--resume", testUUID, "continue")...)
	if res := flow.Classify(code, out, ""); !res.OK || res.Text != "finished" {
		t.Fatalf("resumed result %+v: %s", res, out)
	}
	if !fileExists(filepath.Join(e.cwd, "sub", "out.txt")) {
		t.Fatal("resumed worker did not apply the original write directive")
	}
	// Reviewer: verdict as structured_output.
	out, code = runP(t, e, "verify", "t1", workerArgv("--session-id", "1d6e8a5c-3f0e-4a59-9a39-5a1d2b7c9e11", brief, "--json-schema", "{}")...)
	res = flow.Classify(code, out, "")
	var v flow.Verdict
	if err := json.Unmarshal(res.Structured, &v); err != nil || v.Passed() || len(v.Issues) != 1 || v.Issues[0] != "nope" {
		t.Fatalf("verdict %s (%v): %s", res.Structured, err, out)
	}
	// Denials.
	out, code = runP(t, e, "work", "t2", workerArgv("--session-id", "2d6e8a5c-3f0e-4a59-9a39-5a1d2b7c9e11", "FAKE * deny rm -rf x")...)
	if res := flow.Classify(code, out, ""); res.Class != flow.ClassDenied || len(res.Denials) != 1 || res.Denials[0].Input != "rm -rf x" {
		t.Fatalf("denied result %+v", res)
	}
	calls := readFlowLog(t, e)
	if len(calls) != 5 || !calls[2].Resume || calls[2].Session != testUUID || len(calls[0].Allowed) != 2 {
		t.Fatalf("flow log %+v", calls)
	}
	// Every call ran with the requested permission mode.
	for _, c := range calls {
		if c.Mode != "acceptEdits" {
			t.Fatalf("mode %q", c.Mode)
		}
	}
}

// TestHeadlessResolveAndRefusals: the resolver drops conflict markers;
// paths outside the cwd and an unknown resume are refused.
func TestHeadlessResolveAndRefusals(t *testing.T) {
	e := newEnv(t)
	conflict := "a\n<<<<<<< HEAD\nours\n=======\ntheirs\n>>>>>>> branch\nz\n"
	if err := os.WriteFile(filepath.Join(e.cwd, "f.txt"), []byte(conflict), 0o644); err != nil {
		t.Fatal(err)
	}
	out, code := runP(t, e, "resolve", "t1", workerArgv("--session-id", testUUID, "resolve")...)
	if res := flow.Classify(code, out, ""); !res.OK {
		t.Fatalf("resolver %+v", res)
	}
	if data, _ := os.ReadFile(filepath.Join(e.cwd, "f.txt")); string(data) != "a\nours\ntheirs\nz\n" {
		t.Fatalf("resolved %q", data)
	}
	if _, code := runP(t, e, "work", "t1", workerArgv("--session-id", "3d6e8a5c-3f0e-4a59-9a39-5a1d2b7c9e11", "FAKE work write ../x y")...); code != 2 {
		t.Fatalf("write outside the cwd: exit %d", code)
	}
	if _, code := runP(t, e, "work", "t1", workerArgv("--resume", "4d6e8a5c-3f0e-4a59-9a39-5a1d2b7c9e11", "go on")...); code != 1 {
		t.Fatalf("resume of an unknown session: exit %d", code)
	}
}

func readFlowLog(t *testing.T, e env) []headlessCall {
	t.Helper()
	f, err := os.Open(e.log + ".flow")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []headlessCall
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var c headlessCall
		if err := json.Unmarshal(sc.Bytes(), &c); err != nil {
			t.Fatalf("flow log %q: %v", sc.Text(), err)
		}
		if strings.TrimSpace(c.Stage) == "" {
			t.Fatalf("flow log line without stage: %q", sc.Text())
		}
		out = append(out, c)
	}
	return out
}
