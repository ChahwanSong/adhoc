package claude_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ChahwanSong/adhoc/internal/claude"
	"github.com/ChahwanSong/adhoc/internal/screen"
	"github.com/ChahwanSong/adhoc/internal/status"
	"github.com/ChahwanSong/adhoc/internal/store"
)

// TestClassifyStatusValues checks that the status strings Classify mirrors
// (package status imports package claude, so it cannot use them directly)
// match the real status constants.
func TestClassifyStatusValues(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "projects", "-w")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	const u = "55555555-5555-4555-8555-555555555555"
	complete := `{"type":"user","message":{"role":"user","content":"hi"}}` + "\n" +
		`{"type":"assistant","message":{"role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"hello"}]}}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, u+".jsonl"), []byte(complete), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		state  status.State
		detail string
		want   claude.RestoreKind
	}{
		{status.Working, "", claude.RestoreInterrupted},
		{status.Working, status.DetailBackground, claude.RestoreResumable},
		{status.Working, status.DetailAutoCompacting, claude.RestoreInterrupted},
		{status.Working, status.DetailCompacting, claude.RestoreResumable},
		{status.NeedsInput, status.DetailQuestion, claude.RestoreInterrupted},
		{status.NeedsInput, screen.KindTrust, claude.RestoreResumable},
		{status.NeedsInput, screen.KindDialog, claude.RestoreResumable},
		{status.Idle, "", claude.RestoreResumable},
		{status.Done, "", claude.RestoreResumable},
		{status.Error, "", claude.RestoreResumable},
		{status.Exited, "", claude.RestoreResumable},
		{status.Starting, "", claude.RestoreResumable},
		{status.Restoring, "", claude.RestoreResumable},
	}
	for _, c := range cases {
		s := store.Session{ClaudeSessionID: u, Status: string(c.state), StatusDetail: c.detail}
		if got := claude.Classify(s, home); got != c.want {
			t.Errorf("Classify(%s/%s) = %q, want %q", c.state, c.detail, got, c.want)
		}
	}
}
