package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/ChahwanSong/adhoc/internal/doctor"
	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// fakeDoctorExec answers tmux and claude version queries and nothing else
// (no Windows command, no real claude).
// Doctor runs its checks concurrently, so the call log is locked.
func fakeDoctorExec(calls *[]string) func(context.Context, string, ...string) ([]byte, error) {
	var mu sync.Mutex
	return func(_ context.Context, name string, args ...string) ([]byte, error) {
		mu.Lock()
		*calls = append(*calls, strings.TrimSpace(name+" "+strings.Join(args, " ")))
		mu.Unlock()
		switch name {
		case "tmux":
			return []byte("tmux 3.4\n"), nil
		case "claude":
			return []byte("2.1.332 (Claude Code)\n"), nil
		}
		return nil, &exec.Error{Name: name, Err: exec.ErrNotFound}
	}
}

func TestDoctorJSON(t *testing.T) {
	ta := newTestApp(t)
	var calls []string
	ta.doctorExec = fakeDoctorExec(&calls)
	ta.vars["ANTHROPIC_AUTH_TOKEN"] = "sk-very-secret"
	ta.environ = func() []string { return []string{"ANTHROPIC_AUTH_TOKEN=sk-very-secret", "LANG=C.UTF-8"} }
	ta.d.snap = rpc.Snapshot{Sessions: []rpc.SessionView{{Name: "api", Cwd: t.TempDir(), State: "idle"}}}
	code := ta.exec("doctor", "--json")
	if code != 0 && code != 1 {
		t.Fatalf("exit %d: %s", code, ta.errb)
	}
	if strings.Contains(ta.out.String(), "sk-very-secret") {
		t.Fatal("doctor printed a variable value")
	}
	var rep doctorReport
	if err := json.Unmarshal(ta.out.Bytes(), &rep); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, ta.out)
	}
	var ids []string
	byID := map[string]doctor.Check{}
	for _, c := range rep.Checks {
		ids = append(ids, c.ID)
		byID[c.ID] = c
	}
	if !reflect.DeepEqual(ids, doctor.CheckIDs) || rep.Version != "v9.9.9" {
		t.Errorf("ids %q version %q", ids, rep.Version)
	}
	if c := byID["trust"]; c.Status != doctor.LevelWarn || !strings.Contains(c.Detail, "untrusted: api") {
		t.Errorf("trust check did not use the daemon's sessions: %+v", c)
	}
	if c := byID["tmux"]; c.Status != doctor.LevelOK {
		t.Errorf("tmux: %+v", c)
	}
	if !slices.Contains(calls, "tmux -L adhoc-test-cli -V") {
		t.Errorf("calls %q", calls)
	}
	for _, c := range calls {
		if strings.HasPrefix(c, "claude -p") {
			t.Errorf("probe ran without --probe: %q", c)
		}
	}
	if (rep.Summary.Fail > 0) != (code == 1) {
		t.Errorf("exit %d with summary %+v", code, rep.Summary)
	}
}

func TestDoctorHumanAndExitCode(t *testing.T) {
	ta := newTestApp(t)
	var calls []string
	// One fake for all calls: it holds the lock that guards calls.
	fake := fakeDoctorExec(&calls)
	ta.doctorExec = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if name == "claude" {
			return nil, &exec.Error{Name: name, Err: exec.ErrNotFound}
		}
		return fake(ctx, name, args...)
	}
	if code := ta.exec("doctor"); code != 1 {
		t.Fatalf("missing claude: exit %d, want 1\n%s", code, ta.out)
	}
	out := ta.out.String()
	for _, want := range []string{"adhoc doctor v9.9.9", "✗  claude", "not found", "→ install Claude Code", "✓  tmux", "failure"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "\x1b[") {
		t.Error("colour codes written to a non-terminal")
	}
	rows := 0
	for _, line := range strings.Split(out, "\n") {
		for _, mark := range []string{"  ✓  ", "  ⚠  ", "  ✗  ", "  –  "} {
			if strings.HasPrefix(line, mark) {
				rows++
			}
		}
	}
	if rows != len(doctor.CheckIDs) {
		t.Errorf("%d rows, want one per check:\n%s", rows, out)
	}
	if code := ta.exec("doctor", "extra"); code != 2 {
		t.Errorf("extra argument: exit %d", code)
	}
}

// TestDoctorProbeProgressLine: with --probe the text mode announces both
// claude -p requests on stderr (stdout stays the report); JSON mode prints
// nothing extra, and both probes ran through the injected exec.
func TestDoctorProbeProgressLine(t *testing.T) {
	const line = "adhoc: running the claude -p probes (two tiny requests, up to 90 s)…"
	ta := newTestApp(t)
	var calls []string
	ta.doctorExec = fakeDoctorExec(&calls)
	ta.exec("doctor", "--probe")
	if !strings.Contains(ta.errb.String(), line) || strings.Contains(ta.out.String(), line) {
		t.Errorf("progress line missing from stderr:\nstderr %q\nstdout %q", ta.errb, ta.out)
	}
	if !strings.Contains(ta.out.String(), "Structured output probe") {
		t.Errorf("report lacks the structured output probe:\n%s", ta.out)
	}
	var plain, schema int
	for _, c := range calls {
		switch {
		case strings.HasPrefix(c, "claude -p --output-format json --json-schema "):
			schema++
		case strings.HasPrefix(c, "claude -p "):
			plain++
		}
	}
	if plain != 1 || schema != 1 {
		t.Errorf("probes: %d plain, %d structured; calls %q", plain, schema, calls)
	}

	ta = newTestApp(t)
	ta.doctorExec = fakeDoctorExec(new([]string))
	ta.exec("doctor", "--probe", "--json")
	if strings.Contains(ta.errb.String(), "running the claude -p") {
		t.Errorf("JSON mode printed the progress line: %q", ta.errb)
	}
}

func TestWriteDoctorAlignment(t *testing.T) {
	var b bytes.Buffer
	writeDoctor(&b, "v1", []doctor.Check{
		{ID: "a", Title: "OS", Status: doctor.LevelOK, Detail: "Linux"},
		{ID: "b", Title: "WSL idle timeout", Status: doctor.LevelFail, Detail: "not set", Hint: "run adhoc setup-wsl"},
		{ID: "c", Title: "Probe", Status: doctor.LevelSkip, Detail: "not run"},
	}, false, true)
	want := "adhoc doctor v1\n\n" +
		"  +  OS                Linux\n" +
		"  x  WSL idle timeout  not set\n" +
		"                       -> run adhoc setup-wsl\n" +
		"  -  Probe             not run\n" +
		"\n1 ok · 0 warnings · 1 failure · 1 skipped\n"
	if b.String() != want {
		t.Errorf("got\n%s\nwant\n%s", b.String(), want)
	}
	// Several hints: one arrow each; an indented line (a command) continues.
	b.Reset()
	writeDoctor(&b, "v1", []doctor.Check{{Title: "X", Status: doctor.LevelWarn, Detail: "d",
		Hint: "first\nsecond:\n  cmd --flag"}}, false, true)
	if want := "  !  X  d\n" +
		"        -> first\n" +
		"        -> second:\n" +
		"          cmd --flag\n"; !strings.Contains(b.String(), want) {
		t.Errorf("multi-line hint:\n%s\nwant\n%s", b.String(), want)
	}
	b.Reset()
	writeDoctor(&b, "v1", []doctor.Check{{Title: "X", Status: doctor.LevelWarn, Detail: "d"}}, true, false)
	if !strings.Contains(b.String(), "\x1b[33m⚠\x1b[0m") {
		t.Errorf("no coloured warning mark: %q", b.String())
	}
}

func TestSetupWSL(t *testing.T) {
	ta := newTestApp(t)
	ta.doctorExec = func(context.Context, string, ...string) ([]byte, error) {
		t.Error("setup-wsl ran a command despite ADHOC_WSLCONFIG")
		return nil, exec.ErrNotFound
	}
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, ".wslconfig")
	orig := "[wsl2]\r\nmemory=8GB\r\n"
	if err := os.WriteFile(cfgPath, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	ta.vars[doctor.EnvWSLConfig] = cfgPath

	// Dry run: diff printed, file untouched.
	if code := ta.exec("setup-wsl", "--dry-run"); code != 0 {
		t.Fatalf("dry run: exit %d: %s", code, ta.errb)
	}
	for _, want := range []string{"--- " + cfgPath, "+[general]", "+instanceIdleTimeout=-1", " memory=8GB", "dry run: nothing written"} {
		if !strings.Contains(ta.out.String(), want) {
			t.Errorf("dry run output lacks %q:\n%s", want, ta.out)
		}
	}
	if b, _ := os.ReadFile(cfgPath); string(b) != orig {
		t.Errorf("dry run changed the file: %q", b)
	}

	// Non-interactive without --yes: refused.
	if code := ta.exec("setup-wsl"); code != 2 {
		t.Errorf("no --yes, no tty: exit %d", code)
	}
	// Interactive "n": nothing written.
	ta.interactive = true
	ta.stdin = strings.NewReader("n\n")
	if code := ta.exec("setup-wsl"); code != 1 {
		t.Errorf("answered no: exit %d", code)
	}
	if b, _ := os.ReadFile(cfgPath); string(b) != orig {
		t.Errorf("declined change was written: %q", b)
	}
	// Interactive "y": written with a backup, follow-up printed.
	ta.stdin = strings.NewReader("y\n")
	if code := ta.exec("setup-wsl"); code != 0 {
		t.Fatalf("answered yes: exit %d: %s", code, ta.errb)
	}
	if b, _ := os.ReadFile(cfgPath); string(b) != orig+"\r\n[general]\r\ninstanceIdleTimeout=-1\r\n" {
		t.Errorf("patched file %q", b)
	}
	backups, _ := filepath.Glob(cfgPath + ".adhoc-backup-*")
	if len(backups) != 1 {
		t.Fatalf("backups %q", backups)
	}
	if b, _ := os.ReadFile(backups[0]); string(b) != orig {
		t.Errorf("backup %q", b)
	}
	out := ta.out.String()
	if strings.Count(out, "wsl --shutdown") != 1 || !strings.Contains(out, `"sendInput", "input": "\u001b\r"`) || !strings.Contains(out, "shift+enter") {
		t.Errorf("follow-up missing:\n%s", out)
	}

	// Already patched: nothing to do, no new backup.
	if code := ta.exec("setup-wsl", "--yes"); code != 0 || !strings.Contains(ta.out.String(), "nothing to change") {
		t.Errorf("idempotent run: exit %d\n%s", code, ta.out)
	}
	if again, _ := filepath.Glob(cfgPath + ".adhoc-backup-*"); len(again) != 1 {
		t.Errorf("backups after no-op %q", again)
	}

	// Missing file: created with --yes, no backup.
	fresh := filepath.Join(dir, "sub", ".wslconfig")
	os.MkdirAll(filepath.Dir(fresh), 0o755)
	ta.vars[doctor.EnvWSLConfig] = fresh
	if code := ta.exec("setup-wsl", "-y"); code != 0 || !strings.Contains(ta.out.String(), "Created "+fresh) {
		t.Errorf("create: exit %d\n%s%s", code, ta.out, ta.errb)
	}
	if b, _ := os.ReadFile(fresh); string(b) != "[general]\ninstanceIdleTimeout=-1\n" {
		t.Errorf("new file %q", b)
	}
}

func TestSetupWSLNotWSL(t *testing.T) {
	ta := newTestApp(t)
	ta.doctorExec = func(context.Context, string, ...string) ([]byte, error) {
		t.Error("ran a command off WSL")
		return nil, exec.ErrNotFound
	}
	if doctor.IsWSL(doctor.Env{Getenv: ta.getenv}) {
		t.Skip("test host is WSL")
	}
	if code := ta.exec("setup-wsl", "--dry-run"); code != 1 || !strings.Contains(ta.errb.String(), "not running under WSL") {
		t.Errorf("exit %d, stderr %q", code, ta.errb)
	}
}
