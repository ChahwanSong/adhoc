package execprompt

import (
	"regexp"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

var ansiRE = regexp.MustCompile(`\x1b\[[0-9;:?]*[A-Za-z]`)

func typeText(m *Model, s string) {
	for _, r := range s {
		m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
}

func TestPromptEnterAndCancel(t *testing.T) {
	m := New(Options{Theme: theme.ByName(""), Target: "group gpu", Hosts: []string{"gpu1", "gpu2"}, Value: "up",
		Note: "1 critical host(s)\x1b[2J"})
	typeText(m, "time")
	view := ansiRE.ReplaceAllString(m.View().Content, "")
	for _, want := range []string{"Run on group gpu", "gpu1 gpu2", "1 critical host(s)", "$ uptime"} {
		if !strings.Contains(view, want) {
			t.Errorf("view lacks %q:\n%s", want, view)
		}
	}
	if strings.Contains(m.View().Content, "\x1b[2J") {
		t.Error("note drawn with its escape sequence")
	}
	if m.View().Cursor == nil {
		t.Error("no terminal cursor for the IME")
	}
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("enter did not quit")
	}
	if got, ok, err := m.Result(); !ok || err != nil || got != "uptime" {
		t.Errorf("Result = %q %v %v", got, ok, err)
	}

	m = New(Options{Theme: theme.ByName(""), Target: "gpu1", Hosts: []string{"gpu1"}})
	typeText(m, "reboot")
	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if _, ok, _ := m.Result(); ok {
		t.Error("esc returned a command")
	}
	m = New(Options{Theme: theme.ByName(""), Target: "gpu1"})
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if _, ok, _ := m.Result(); ok {
		t.Error("an empty command was accepted")
	}
}

func TestFitHosts(t *testing.T) {
	names := []string{"alpha", "beta", "gamma", "delta"}
	if got := fitHosts(names, 80); got != "alpha beta gamma delta" {
		t.Errorf("wide: %q", got)
	}
	if got := fitHosts(names, 16); got != "alpha beta +2" {
		t.Errorf("narrow: %q", got)
	}
	if got := fitHosts(nil, 10); got != "no hosts" {
		t.Errorf("none: %q", got)
	}
}
