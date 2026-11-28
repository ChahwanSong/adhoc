package tmux

import (
	"strings"
	"testing"
)

// TestBorderLabelEmptyWithoutSession: the slot border draws the session
// label, else the shown title, else nothing (no empty bold "  " label).
func TestBorderLabelEmptyWithoutSession(t *testing.T) {
	bin, _ := fakeBin(t, "border bin")
	c := newTestClient(t)
	c.ConfigFile = writeConf(t, bin)
	startServer(t, c)
	format := mustRun(t, c, "show-options", "-gv", "pane-border-format")
	expand := func() string { return mustRun(t, c, "display-message", "-p", "-t", "=adhoc:", format) }
	if got := expand(); got != "" {
		t.Errorf("no session shown: border label %q, want empty", got)
	}
	mustRun(t, c, "set-option", "-g", OptTitle, "api")
	if got := expand(); !strings.HasSuffix(got, " api ") {
		t.Errorf("title only: %q", got)
	}
	mustRun(t, c, "set-option", "-p", "-t", "=adhoc:", OptLabel, "api · working")
	if got := expand(); !strings.HasSuffix(got, " api · working ") {
		t.Errorf("label: %q", got)
	}
}
