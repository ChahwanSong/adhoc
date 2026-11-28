//go:build e2e

package e2e

// v0.3 scenarios (plan Task 4): a simulated reboot (the inner tmux server
// dies with every claude and the daemon; the launcher is run again) and the
// doctor / setup-wsl commands.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/claude"
	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/doctor"
	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// rebootStagger is claude.stagger_restore_seconds in TestRebootSimulation:
// long enough that the "restoring 1/2" badge stays up between the two
// launches while the test looks for it after the launcher attaches.
const rebootStagger = 4

// prompt types one plain prompt into session id and waits until its turn
// is in the transcript and the session has settled.
func prompt(h *Harness, id string) {
	h.t.Helper()
	h.SessionLine(id, "hello")
	h.WaitFor("a reply in the transcript of "+id[:8], 10*time.Second, func() bool {
		path, ok := claude.FindTranscript(h.ClaudeHome, id)
		if !ok {
			return false
		}
		data, err := os.ReadFile(path)
		return err == nil && strings.Contains(string(data), `"type":"assistant"`)
	})
	h.WaitSession(id, 10*time.Second, stateIs("idle", "done"))
}

func lastArg(argv []string) string {
	if len(argv) == 0 {
		return ""
	}
	return argv[len(argv)-1]
}

// resumedWith reports whether argv resumes conversation id.
func resumedWith(argv []string, id string) bool {
	i := slices.Index(argv, "--resume")
	return i >= 0 && i+1 < len(argv) && argv[i+1] == id
}

func TestRebootSimulation(t *testing.T) {
	h := New(t, WithConfig(fmt.Sprintf("[claude]\nstagger_restore_seconds = %d\n", rebootStagger)))
	// Sidebar order busy1, idle, fresh, busy2: M-j from busy1 (shown last)
	// lands on a suspended session.
	busy1 := h.NewSession("busy1")
	waitHooked(h, busy1)
	prompt(h, busy1)
	idle := h.NewSession("idle")
	waitHooked(h, idle)
	prompt(h, idle)
	fresh := h.NewSession("fresh") // never prompted: no transcript
	waitHooked(h, fresh)
	busy2 := h.NewSession("busy2")
	waitHooked(h, busy2)
	prompt(h, busy2)

	// Two sessions mid-turn when the "reboot" hits; busy1 is shown.
	h.SessionLine(busy2, "/fake busy 30")
	h.WaitSession(busy2, 5*time.Second, stateIs("working"))
	h.MustCLI("show", busy1)
	h.SessionLine(busy1, "/fake busy 30")
	h.WaitSession(busy1, 5*time.Second, stateIs("working"))
	h.WaitState(shownIs(busy1), 5*time.Second)

	h.KillInner()
	h.Reattach()

	// The restore runs in the background: busy1 (last shown) launches at
	// once, busy2 a stagger later, so the header badge shows 1 of 2 (0 of
	// 2 for a moment before the first launch) and busy2 waits as Restoring
	// "queued".
	h.WaitSidebar("the restoring badge", rebootStagger*time.Second, func(s string) bool {
		return strings.Contains(s, "restoring 1/2") || strings.Contains(s, "restoring 0/2")
	})
	if v, _ := Session(h.State(), busy2); v.State != "restoring" || v.Detail != "queued" {
		t.Errorf("busy2 during the stagger: %+v, want restoring/queued", v)
	}
	if st := h.State(); st.Restore == nil || !st.Restore.Running || st.Restore.Total != 2 {
		t.Errorf("snapshot restore progress %+v, want running of 2", st.Restore)
	}

	// Both interrupted sessions come back with --resume and the resume
	// prompt as the last argument; claude takes the prompt as a turn.
	for _, id := range []string{busy1, busy2} {
		h.WaitFor("a second start of "+id[:8], 3*rebootStagger*time.Second, func() bool {
			return len(h.StartsFor(id)) == 2
		})
		argv := h.StartsFor(id)[1].Argv
		if !resumedWith(argv, id) || lastArg(argv) != config.DefaultResumePrompt {
			t.Errorf("restart of %s: argv %q, want --resume %s ... <resume prompt>", id[:8], argv, id)
		}
		h.WaitFor("the resume prompt as a turn of "+id[:8], 15*time.Second, func() bool {
			return slices.ContainsFunc(h.Events(id), func(e Event) bool {
				return e.Kind == "UserPromptSubmit" && strings.Contains(e.Detail, "시스템 재시작")
			})
		})
		h.WaitSession(id, 15*time.Second, stateIs("idle", "done"))
	}
	h.WaitSidebar("the badge to clear", 5*time.Second, func(s string) bool { return !strings.Contains(s, "restoring") })
	s := h.WaitState(shownIs(busy1), 5*time.Second)
	if s.Restore != nil {
		t.Errorf("restore progress after the restore: %+v", s.Restore)
	}

	// The others are suspended (⏸) with no process.
	for _, id := range []string{idle, fresh} {
		v, _ := Session(s, id)
		if v.State != "suspended" || !v.Dead {
			t.Errorf("session %s after the restore: %+v, want suspended", v.Name, v)
		}
		if n := len(h.StartsFor(id)); n != 1 {
			t.Errorf("session %s started %d times, want once (before the reboot)", v.Name, n)
		}
	}
	h.WaitSidebar("⏸ on the suspended rows", 5*time.Second, func(s string) bool {
		return strings.Contains(s, "⏸ idle") && strings.Contains(s, "⏸ fresh")
	})

	// M-j shows the next session, the suspended "idle": it starts with
	// --resume and no prompt.
	h.Keys("M-j")
	h.WaitState(shownIs(idle), 5*time.Second)
	h.WaitFor("idle to start", 10*time.Second, func() bool { return len(h.StartsFor(idle)) == 2 })
	argv := h.StartsFor(idle)[1].Argv
	if !resumedWith(argv, idle) || lastArg(argv) != "idle" {
		t.Errorf("idle restart argv %q, want --resume %s -n idle and no prompt", argv, idle)
	}
	h.WaitSession(idle, 15*time.Second, func(v rpc.SessionView) bool { return v.State == "idle" && !v.Dead })
	h.WaitScreen("fakeclaude idle", 10*time.Second)
	h.WaitSidebar("idle running again", 5*time.Second, func(s string) bool {
		return !strings.Contains(s, "⏸ idle") && strings.Contains(s, "⏸ fresh")
	})
	if n := len(h.StartsFor(fresh)); n != 1 {
		t.Errorf("fresh started %d times, want once", n)
	}
}

// runAdhoc runs the adhoc binary with exactly env and returns its stdout,
// stderr and exit code.
func runAdhoc(t *testing.T, env []string, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, adhocBin, args...)
	cmd.Env = env
	cmd.Dir = t.TempDir()
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("adhoc %s: %v", strings.Join(args, " "), err)
	}
	return out.String(), errb.String(), code
}

func TestDoctorRuns(t *testing.T) {
	h := New(t)
	h.NewSession("doc")

	start := time.Now()
	stdout, stderr, code := runAdhoc(t, h.Env(), "doctor", "--json")
	if code != 0 {
		t.Fatalf("doctor --json exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	if d := time.Since(start); d > 15*time.Second {
		t.Errorf("doctor took %s", d)
	}
	var rep struct {
		Version string         `json:"version"`
		Checks  []doctor.Check `json:"checks"`
		Summary doctor.Summary `json:"summary"`
	}
	if err := json.Unmarshal([]byte(stdout), &rep); err != nil {
		t.Fatalf("doctor --json output: %v\n%s", err, stdout)
	}
	byID := map[string]doctor.Check{}
	for _, c := range rep.Checks {
		byID[c.ID] = c
	}
	for _, id := range doctor.CheckIDs {
		if _, ok := byID[id]; !ok {
			t.Errorf("check %q missing from %s", id, stdout)
		}
	}
	if len(rep.Checks) != len(doctor.CheckIDs) {
		t.Errorf("%d checks, want %d", len(rep.Checks), len(doctor.CheckIDs))
	}
	if rep.Summary.Fail != 0 {
		t.Errorf("summary %+v, want no failures:\n%s", rep.Summary, stdout)
	}
	// This machine is not WSL; the harness tmux and fakeclaude answer.
	for id, want := range map[string]doctor.Level{
		"tmux":   doctor.LevelOK,
		"claude": doctor.LevelOK,
		"probe":  doctor.LevelSkip,
		"leak":   doctor.LevelOK,
	} {
		if c := byID[id]; c.Status != want {
			t.Errorf("check %s = %+v, want %s", id, c, want)
		}
	}
	if !strings.Contains(byID["claude"].Detail, "fakeclaude") {
		t.Errorf("claude check %+v, want the fakeclaude version", byID["claude"])
	}

	// The human table lists the same checks and ends with the summary.
	stdout, _, code = runAdhoc(t, h.Env(), "doctor")
	if code != 0 || !strings.Contains(stdout, "adhoc doctor") || !strings.Contains(stdout, "skipped") {
		t.Errorf("doctor exit %d:\n%s", code, stdout)
	}
}

func TestSetupWSLDryRun(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(root, "win", ".wslconfig")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		t.Fatal(err)
	}
	// CRLF, a comment and an existing 15 s timeout.
	orig := []byte("# my settings\r\n[wsl2]\r\nmemory=8GB\r\n\r\n[general]\r\ninstanceIdleTimeout=15000\r\n")
	if err := os.WriteFile(cfgPath, orig, 0o644); err != nil {
		t.Fatal(err)
	}
	env := []string{
		"HOME=" + home,
		"PATH=" + os.Getenv("PATH"),
		"LANG=C.UTF-8",
		"ADHOC_HOME=" + filepath.Join(root, "ah"),
		"ADHOC_SOCKET=adhoc-e2e-wslcfg",
		doctor.EnvWSLConfig + "=" + cfgPath,
	}
	files := func() []string {
		ents, err := os.ReadDir(filepath.Dir(cfgPath))
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, e := range ents {
			names = append(names, e.Name())
		}
		return names
	}

	stdout, stderr, code := runAdhoc(t, env, "setup-wsl", "--dry-run")
	if code != 0 {
		t.Fatalf("setup-wsl --dry-run exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	for _, want := range []string{"-instanceIdleTimeout=15000", "+instanceIdleTimeout=-1", "dry run: nothing written"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("dry run output lacks %q:\n%s", want, stdout)
		}
	}
	if strings.Contains(stdout, "+memory") || strings.Contains(stdout, "-memory") {
		t.Errorf("dry run touches other lines:\n%s", stdout)
	}
	if got, _ := os.ReadFile(cfgPath); !bytes.Equal(got, orig) {
		t.Errorf("dry run changed the file:\n%q", got)
	}
	if names := files(); len(names) != 1 {
		t.Errorf("dry run left files %q", names)
	}

	// Without --yes and without a terminal it refuses to write.
	if _, _, code := runAdhoc(t, env, "setup-wsl"); code == 0 {
		t.Error("setup-wsl without --yes on a pipe succeeded")
	}
	if got, _ := os.ReadFile(cfgPath); !bytes.Equal(got, orig) {
		t.Errorf("setup-wsl without --yes changed the file:\n%q", got)
	}

	// --yes writes the minimal patch with a backup; a second run is a no-op.
	if stdout, stderr, code := runAdhoc(t, env, "setup-wsl", "--yes"); code != 0 {
		t.Fatalf("setup-wsl --yes exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	want := bytes.Replace(orig, []byte("instanceIdleTimeout=15000"), []byte("instanceIdleTimeout=-1"), 1)
	if got, _ := os.ReadFile(cfgPath); !bytes.Equal(got, want) {
		t.Errorf("patched file %q, want %q", got, want)
	}
	names := files()
	if len(names) != 2 || !slices.ContainsFunc(names, func(n string) bool { return strings.HasPrefix(n, ".wslconfig.adhoc-backup-") }) {
		t.Fatalf("files after --yes: %q, want the config and one backup", names)
	}
	for _, n := range names {
		if n == ".wslconfig" {
			continue
		}
		if got, _ := os.ReadFile(filepath.Join(filepath.Dir(cfgPath), n)); !bytes.Equal(got, orig) {
			t.Errorf("backup %s = %q, want the original", n, got)
		}
	}
	stdout, _, code = runAdhoc(t, env, "setup-wsl", "--yes")
	if code != 0 || !strings.Contains(stdout, "nothing to change") {
		t.Errorf("second setup-wsl exit %d:\n%s", code, stdout)
	}
	if n := len(files()); n != 2 {
		t.Errorf("second run left %d files, want 2", n)
	}
}
