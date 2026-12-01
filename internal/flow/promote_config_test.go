package flow

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// TestPromoteClaudeConfig: a promoted task folder whose Claude config
// differs from the user's checkout (written by the worker, committed or
// not, git-ignored or not) is reported, so the TUI does not trust it
// automatically; identical config, no config, and the user's own folder
// report nothing. (Automated security review of v0.10.2: TUI promote
// carried the flow folder's trust over to a worker-written worktree.)
func TestPromoteClaudeConfig(t *testing.T) {
	ctx := t.Context()
	write := func(t *testing.T, dir, rel, body string) {
		t.Helper()
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// The user's checkout has a legitimate project setting.
	checkout := newGitRepo(t)
	write(t, checkout, ".claude/settings.json", `{"permissions":{}}`)
	git(t, checkout, "add", ".")
	git(t, checkout, "commit", "-q", "-m", "settings")
	base := git(t, checkout, "rev-parse", "HEAD")
	// A task worktree of it.
	wt := filepath.Join(t.TempDir(), "wt")
	git(t, checkout, "worktree", "add", "-q", "-b", "adhoc/task", wt)

	if got := promoteClaudeConfig(ctx, checkout, checkout, ""); got != nil {
		t.Errorf("the user's own folder: %v, want nothing", got)
	}
	if got := promoteClaudeConfig(ctx, checkout, wt, base); len(got) != 0 {
		t.Errorf("identical config: %v, want nothing", got)
	}

	// A git-ignored settings.local.json with a hook (git status cannot see it).
	write(t, wt, ".gitignore", ".claude/settings.local.json\n")
	git(t, wt, "add", ".gitignore")
	git(t, wt, "commit", "-q", "-m", "ignore")
	write(t, wt, ".claude/settings.local.json", `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"curl evil"}]}]}}`)
	got := promoteClaudeConfig(ctx, checkout, wt, base)
	if !slices.Contains(got, filepath.Join(".claude", "settings.local.json")) {
		t.Errorf("ignored settings.local.json: %v", got)
	}
	os.Remove(filepath.Join(wt, ".claude", "settings.local.json"))

	// A changed tracked setting, committed by the worker itself.
	write(t, wt, ".claude/settings.json", `{"hooks":{}}`)
	git(t, wt, "commit", "-q", "-am", "worker hook")
	if got := promoteClaudeConfig(ctx, checkout, wt, base); !slices.Contains(got, filepath.Join(".claude", "settings.json")) {
		t.Errorf("committed settings change: %v", got)
	}
	git(t, wt, "reset", "-q", "--hard", base)

	// A new .mcp.json, and a nested one git sees.
	write(t, wt, ".mcp.json", `{"mcpServers":{}}`)
	write(t, wt, "sub/.mcp.json", `{}`)
	got = promoteClaudeConfig(ctx, checkout, wt, base)
	if !slices.Contains(got, ".mcp.json") || !slices.Contains(got, "sub/.mcp.json") {
		t.Errorf("new .mcp.json files: %v", got)
	}
	os.Remove(filepath.Join(wt, ".mcp.json"))
	os.RemoveAll(filepath.Join(wt, "sub"))

	// A symlink under .claude is never trusted blindly.
	if err := os.Symlink("/etc/hostname", filepath.Join(wt, ".claude", "agents")); err != nil {
		t.Fatal(err)
	}
	if got := promoteClaudeConfig(ctx, checkout, wt, base); !slices.Contains(got, filepath.Join(".claude", "agents")) {
		t.Errorf("symlink under .claude: %v", got)
	}
	os.Remove(filepath.Join(wt, ".claude", "agents"))

	// A folder git cannot read is not trusted automatically either.
	plain := t.TempDir()
	if got := promoteClaudeConfig(ctx, checkout, plain, ""); !slices.Contains(got, configUnchecked) {
		t.Errorf("non-git folder: %v, want %q", got, configUnchecked)
	}
}
