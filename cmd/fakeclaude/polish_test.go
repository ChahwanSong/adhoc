package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/claude"
	"github.com/ChahwanSong/adhoc/internal/usage"
)

// TestAgentsJSON: `agents --json` prints $FAKECLAUDE_AGENTS (or []),
// logs a call but no session start, and can fail like an old claude.
func TestAgentsJSON(t *testing.T) {
	e := newEnv(t)
	run := func(extra ...string) (string, int) {
		cmd := exec.Command(binPath, "--fake-trust-dialog", "agents", "--json")
		cmd.Env = e.vars(extra...)
		out, err := cmd.Output()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		return string(out), code
	}
	if out, code := run(); code != 0 || strings.TrimSpace(out) != "[]" {
		t.Errorf("default agents = %q, exit %d", out, code)
	}
	fixture := filepath.Join(t.TempDir(), "agents.json")
	body := `[{"id":"bg-1","sessionId":"` + testUUID + `","name":"nightly","kind":"background","state":"working","cwd":"/tmp"}]`
	if err := os.WriteFile(fixture, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	out, code := run("FAKECLAUDE_AGENTS=" + fixture)
	if code != 0 {
		t.Fatalf("agents exit %d", code)
	}
	list, err := claude.ParseAgentsJSON([]byte(out))
	if err != nil || len(list) != 1 || list[0].ID != "bg-1" || !list[0].Background() {
		t.Errorf("parsed %+v, %v", list, err)
	}
	if _, code := run("FAKECLAUDE_AGENTS_EXIT=1"); code != 1 {
		t.Errorf("FAKECLAUDE_AGENTS_EXIT=1 exit %d", code)
	}
	if _, err := os.Stat(e.log); !os.IsNotExist(err) {
		t.Errorf("agents logged a session start (stat: %v)", err)
	}
	calls, err := os.ReadFile(e.log + ".agents")
	if err != nil || strings.Count(string(calls), "\n") != 3 {
		t.Errorf("agents call log = %q, %v", calls, err)
	}
}

// TestAttachSession: `attach <id>` is an interactive session named after
// the id, with no prompt.
func TestAttachSession(t *testing.T) {
	e := newEnv(t)
	p := start(t, e, nil, "attach", "bg-1")
	ps := p.waitStatus("idle", 5*time.Second)
	if ps.Name != "attach bg-1" {
		t.Errorf("name = %q", ps.Name)
	}
	if strings.Contains(p.stdout.String(), "fake reply") {
		t.Errorf("attach took a prompt: %q", p.stdout.String())
	}
	p.send("/exit")
	if code := p.wait(5 * time.Second); code != 0 {
		t.Errorf("exit %d", code)
	}
}

// TestWriteAndUsage: /fake write creates the file, and assistant records
// carry usage the usage package counts.
func TestWriteAndUsage(t *testing.T) {
	e := newEnv(t)
	p := start(t, e, []string{"FAKECLAUDE_USAGE=10,20,30,40"}, "--session-id", testUUID, "--model", "fake-model")
	p.waitStatus("idle", 5*time.Second)
	p.send("/fake write reports/out.html 분기 보고서")
	waitFor(t, 5*time.Second, func() (bool, string) {
		ps, _ := p.status()
		data, err := os.ReadFile(filepath.Join(e.cwd, "reports", "out.html"))
		return err == nil && ps.Status == "idle" && strings.Contains(string(data), "<title>분기 보고서</title>"),
			"report not written"
	})
	p.send("hello")
	p.waitStatus("busy", 2*time.Second)
	p.waitStatus("idle", 3*time.Second)
	var c usage.Cache
	if _, err := c.Update(e.transcriptPath(testUUID), time.Now()); err != nil {
		t.Fatal(err)
	}
	want := usage.Tokens{Input: 20, Output: 40, CacheRead: 60, CacheWrite: 80}
	if c.Totals.Tokens != want || c.Totals.Messages != 2 {
		t.Errorf("usage = %+v (%d messages), want %+v over 2", c.Totals.Tokens, c.Totals.Messages, want)
	}
	if _, ok := c.Totals.Models["fake-model"]; !ok {
		t.Errorf("models = %v", c.Totals.Models)
	}
	data, _ := os.ReadFile(e.transcriptPath(testUUID))
	for _, l := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var rec struct {
			Type    string         `json:"type"`
			Message map[string]any `json:"message"`
		}
		if json.Unmarshal([]byte(l), &rec) == nil && rec.Type == "assistant" {
			if id, _ := rec.Message["id"].(string); !strings.HasPrefix(id, "msg_fake_") {
				t.Errorf("assistant message id %q", id)
			}
		}
	}
}

func TestSubcommand(t *testing.T) {
	cases := []struct {
		args []string
		sub  string
	}{
		{[]string{"agents", "--json"}, "agents"},
		{[]string{"--fake-trust-dialog", "agents", "--json"}, "agents"},
		{[]string{"--model", "agents", "hi"}, "hi"},
		{[]string{"--session-id", testUUID, "start now"}, "start now"},
		{[]string{"--", "agents"}, ""},
		{[]string{"--strict-mcp-config"}, ""},
	}
	for _, c := range cases {
		if got, _ := subcommand(c.args); got != c.sub {
			t.Errorf("subcommand(%q) = %q, want %q", c.args, got, c.sub)
		}
	}
}
