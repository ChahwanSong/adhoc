package tmux

import (
	"regexp"
	"strconv"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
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
	mustRun(t, c, "set-option", "-p", "-t", "=adhoc:", OptLabel, "api")
	mustRun(t, c, "set-option", "-p", "-t", "=adhoc:", OptLabelState, " · working")
	if got := styleRE.ReplaceAllString(expand(), ""); !strings.HasSuffix(got, " api · working ") {
		t.Errorf("label: %q", got)
	}
}

var styleRE = regexp.MustCompile(`#\[[^]]*\]`)

// TestBorderLabelKeepsState: a name too long for the pane is cut with an
// ellipsis while the state stays whole and takes its state colour; a
// double-width Korean name is cut by cells.
func TestBorderLabelKeepsState(t *testing.T) {
	bin, _ := fakeBin(t, "border bin")
	c := newTestClient(t)
	c.ConfigFile = writeConf(t, bin)
	startServer(t, c)
	format := mustRun(t, c, "show-options", "-gv", "pane-border-format")
	pane := mustRun(t, c, "split-window", "-h", "-d", "-l", "40", "-P", "-F", "#{pane_id}", "-t", "=adhoc:", "sleep 1000")
	width, _ := strconv.Atoi(mustRun(t, c, "display-message", "-p", "-t", pane, "#{pane_width}"))
	expand := func() string { return mustRun(t, c, "display-message", "-p", "-t", pane, format) }
	mustRun(t, c, "set-option", "-p", "-t", pane, OptLabelState, " · needs input · ↯2")
	for _, name := range []string{"infra-check-with-a-really-long-session-name", "아주-긴-한국어-세션-이름-정리-작업-보고서"} {
		mustRun(t, c, "set-option", "-p", "-t", pane, OptLabel, name)
		raw := expand()
		got := styleRE.ReplaceAllString(raw, "")
		if !strings.HasSuffix(got, "… · needs input · ↯2 ") {
			t.Errorf("%s: label %q, want the name cut and the state whole", name, got)
		}
		if w := lipgloss.Width(got); w > width-4 {
			t.Errorf("%s: label %q is %d cells in a %d-cell pane", name, got, w, width)
		}
		if !strings.Contains(raw, "#[fg="+testColors.NeedsInput+"]") {
			t.Errorf("%s: state not in the needs-input colour: %q", name, raw)
		}
	}
	mustRun(t, c, "set-option", "-p", "-t", pane, OptLabel, "api")
	if got := styleRE.ReplaceAllString(expand(), ""); got != " api · needs input · ↯2 " {
		t.Errorf("short label = %q", got)
	}
}
