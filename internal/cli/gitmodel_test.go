package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ChahwanSong/adhoc/internal/ui/gitview"
)

// TestGitSuggestUsesSessionModel: the AI commit message (git popup C-g)
// runs claude with the session's own model, the one it was created with
// and relaunches with (a gateway model such as glm-5.3), not whatever its
// profile says now; a session with no model sends no --model.
func TestGitSuggestUsesSessionModel(t *testing.T) {
	ta, _ := gitApp(t)
	dir := t.TempDir()
	argsFile := filepath.Join(dir, "args")
	bin := filepath.Join(dir, "claude")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + argsFile + "\ncat > /dev/null\nprintf 'Fix it\\n'\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	ta.writeTestConfig(t, "[claude]\nbinary = \""+bin+"\"\n\n[profiles.default]\nmodel = \"opus\"\n")
	var got []gitview.Options
	old := runGitView
	runGitView = func(o gitview.Options) error { got = append(got, o); return nil }
	t.Cleanup(func() { runGitView = old })

	for _, c := range []struct{ daemon, model, want, not string }{
		{"v0.10.4", "glm-5.3", "--model\nglm-5.3\n", "opus"},
		{"v0.10.4", "", "", "--model"},
		{"dev", "", "", "--model"},
		{"v0.10.4-3-gabc1234-dirty", "", "", "--model"},
		// An older daemon (still running after self-update) sends no
		// model: the profile's model stands in, as before v0.10.4.
		{"v0.10.3", "", "--model\nopus\n", "glm"},
	} {
		ta.d.snap.Version = c.daemon
		ta.d.snap.Sessions[0].Model = c.model
		got = nil
		if code := ta.exec("git", "--popup", "commit", "api"); code != 0 || len(got) != 1 || got[0].Suggest == nil {
			t.Fatalf("model %q: exit %d (%s), %d runs", c.model, code, ta.errb, len(got))
		}
		if _, err := got[0].Suggest(context.Background(), "+x\n"); err != nil {
			t.Fatalf("model %q: suggest: %v", c.model, err)
		}
		args, _ := os.ReadFile(argsFile)
		if !strings.Contains(string(args), c.want) || strings.Contains(string(args), c.not) {
			t.Errorf("model %q: claude args %q (want %q, not %q)", c.model, args, c.want, c.not)
		}
	}
}
