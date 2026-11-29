package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/tmux"
)

func helpApp(t *testing.T, configBody string) (*app, *bytes.Buffer) {
	t.Helper()
	root := t.TempDir()
	cfgPath := filepath.Join(root, "config.toml")
	if err := os.WriteFile(cfgPath, []byte(configBody), 0o600); err != nil {
		t.Fatal(err)
	}
	vars := map[string]string{"HOME": root, "ADHOC_HOME": root, "ADHOC_SOCKET": "adhoc-test-help", "ADHOC_CONFIG": cfgPath}
	out := &bytes.Buffer{}
	return &app{stdout: out, stderr: &bytes.Buffer{}, getenv: func(k string) string { return vars[k] }}, out
}

// TestHelpPopupPlain: outside a terminal `help --popup` prints the cheat
// sheet, generated from the configured [keys].
func TestHelpPopupPlain(t *testing.T) {
	a, out := helpApp(t, "[keys]\nnext = \"M-l\"\ngrid = \"none\"\n")
	if code := a.exitCode(nil, a.run([]string{"help", "--popup"})); code != 0 {
		t.Fatalf("exit %d: %s", code, a.stderr)
	}
	s := out.String()
	for _, want := range []string{"Global (no prefix)", "M-l ㅣ", "next session", "M-/ M-?", "Claude Code", "WSL"} {
		if !strings.Contains(s, want) {
			t.Errorf("output lacks %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "M-j") || strings.Contains(s, "grid view") {
		t.Errorf("output shows overridden keys:\n%s", s)
	}
	for _, args := range [][]string{{"help", "extra"}, {"help", "--bogus"}} {
		if code := a.exitCode(nil, a.run(args)); code != 2 {
			t.Errorf("%v: exit %d, want 2", args, code)
		}
	}
}

func TestConfigWarnings(t *testing.T) {
	cfg := config.Default()
	cfg.UI.Theme = "solarized"
	cfg.Warnings = []string{"[keys] zoom: want a key name"}
	_, keyErrs := tmux.Bindings(map[string]string{"next": "M-Enter"}, "/x")
	ws := configWarnings(cfg, keyErrs)
	if len(ws) != 3 || ws[0] != cfg.Warnings[0] || !strings.Contains(ws[1], `[keys] next = "M-Enter": reserved`) ||
		!strings.Contains(ws[2], `theme "solarized" is unknown`) || !strings.Contains(ws[2], "catppuccin") {
		t.Errorf("warnings = %q", ws)
	}
	if ws := configWarnings(config.Default(), nil); len(ws) != 0 {
		t.Errorf("default config warns: %q", ws)
	}
}
