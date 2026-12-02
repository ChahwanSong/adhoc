package flow

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/store"
)

// TestRealClaudeSmoke runs a tiny flow against the real claude CLI. It is
// skipped unless ADHOC_FLOW_REAL=1; the model comes from
// ADHOC_FLOW_REAL_MODEL (default haiku) and the temporary git repository
// is created under ADHOC_FLOW_REAL_DIR (default
// ~/workspace/.adhoc-smoke) and removed afterwards.
func TestRealClaudeSmoke(t *testing.T) {
	if os.Getenv("ADHOC_FLOW_REAL") != "1" {
		t.Skip("set ADHOC_FLOW_REAL=1 to run against the real claude CLI")
	}
	claudeBin, err := exec.LookPath("claude")
	if err != nil {
		t.Skip("claude not on PATH")
	}
	model := os.Getenv("ADHOC_FLOW_REAL_MODEL")
	if model == "" {
		model = "haiku"
	}
	base := os.Getenv("ADHOC_FLOW_REAL_DIR")
	if base == "" {
		home, _ := os.UserHomeDir()
		base = filepath.Join(home, "workspace", ".adhoc-smoke")
	}
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatal(err)
	}
	root, err := os.MkdirTemp(base, "flow-real-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	repo := filepath.Join(root, "repo")
	if err := os.Mkdir(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "init", "-q")
	writeTestFile(t, filepath.Join(repo, "README.md"), "# smoke\n\nA tiny shell project.\n")
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-q", "-m", "init")

	st, err := store.Open(filepath.Join(root, "adhoc.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	e := &Engine{Store: st, Claude: claudeBin, MaxWorkers: 2, Dir: filepath.Join(root, "data")}
	f := &store.Flow{ID: "real1", Goal: "Create a file hello.sh that defines a bash function hello which prints exactly: hello. " +
		"Keep it to one small task; do not touch other files.", Cwd: repo, OptionsJSON: Options{Model: model}.JSON()}
	if err := st.CreateFlow(context.Background(), f); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	ch := make(chan Update, 64)
	go func() {
		for u := range ch {
			t.Logf("%s %-8s %-14s %s", u.At.Format("15:04:05"), u.TaskID, u.State, u.Detail)
		}
	}()
	runErr := e.Run(ctx, "real1", ch)
	close(ch)
	got, _ := st.GetFlow(context.Background(), "real1")
	t.Logf("summary:\n%s", got.Summary)
	if runErr != nil {
		t.Fatalf("Run: %v", runErr)
	}
	if got.State != FlowDone {
		ts, _ := st.ListFlowTasks(context.Background(), "real1")
		for _, tk := range ts {
			t.Logf("task %s %s %s", tk.ID, tk.State, tk.ResultJSON)
		}
		logs, _ := filepath.Glob(filepath.Join(e.Dir, "real1", "logs", "*"))
		t.Logf("logs: %s", strings.Join(logs, " "))
		t.Fatalf("flow state %s: %s", got.State, got.Error)
	}
	if out := git(t, repo, "show", got.Branch+":hello.sh"); !strings.Contains(out, "hello") {
		t.Errorf("hello.sh on the flow branch = %q", out)
	}
	git(t, repo, "worktree", "list")
}
