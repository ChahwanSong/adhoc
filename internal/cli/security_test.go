package cli

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestErrorsAreSanitized pins the fix for terminal escape injection: error
// text often wraps git output (remote "remote:" lines, hook output, file
// names), which must never reach the terminal with control sequences.
func TestErrorsAreSanitized(t *testing.T) {
	evil := "push failed:\nremote: \x1b]0;pwned\x07\x1b[2J\x1b[31mred‮\u009b31m tail"
	bad := []string{"\x1b", "\x07", "‮", "\u009b"}
	got := cleanErrorText(evil)
	for _, c := range bad {
		if strings.Contains(got, c) {
			t.Fatalf("control/bidi character %q survived: %q", c, got)
		}
	}
	if !strings.Contains(got, "\n") || !strings.HasPrefix(got, "push failed:") || !strings.Contains(got, "tail") {
		t.Fatalf("lines or text lost: %q", got)
	}

	ta := newTestApp(t)
	if code := ta.exitCode([]string{"git", "push"}, errors.New(evil)); code != 1 {
		t.Fatalf("exit code %d", code)
	}
	for _, c := range bad {
		if strings.Contains(ta.errb.String(), c) {
			t.Fatalf("exitCode printed raw %q: %q", c, ta.errb.String())
		}
	}
	// The non-terminal path also logs the error to cli.log: sanitized too.
	p, err := ta.paths()
	if err != nil {
		t.Fatal(err)
	}
	logged, _ := os.ReadFile(filepath.Join(p.LogDir, "cli.log"))
	if len(logged) == 0 {
		t.Fatal("error was not logged")
	}
	for _, c := range bad {
		if strings.Contains(string(logged), c) {
			t.Fatalf("cli.log holds raw %q: %q", c, logged)
		}
	}
}
