package form

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

func TestFormValidatesDir(t *testing.T) {
	home := t.TempDir()
	sub := filepath.Join(home, "proj")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(home, "file.txt")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	ok := []struct{ in, base, want string }{
		{"~", "", home},
		{"~/proj", "", sub},
		{"  ~/proj/  ", "", sub},
		{sub, "", sub},
		{"proj", home, sub},
		{"./proj/../proj", home, sub},
	}
	for _, c := range ok {
		got, err := resolveDir(c.in, home, c.base)
		if err != nil || got != c.want {
			t.Errorf("resolveDir(%q, base %q) = %q, %v; want %q", c.in, c.base, got, err, c.want)
		}
	}
	bad := []struct{ in, home, base, msg string }{
		{"", home, "", "required"},
		{"~/missing", home, "", "no such directory"},
		{file, home, "", "not a directory"},
		{"~/proj", "", "", "HOME"},
		{"proj", home, "", "absolute"},
	}
	for _, c := range bad {
		if _, err := resolveDir(c.in, c.home, c.base); err == nil || !strings.Contains(err.Error(), c.msg) {
			t.Errorf("resolveDir(%q) error = %v, want one mentioning %q", c.in, err, c.msg)
		}
	}
}

func key(s string) tea.KeyPressMsg {
	switch s {
	case "enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter}
	case "tab":
		return tea.KeyPressMsg{Code: tea.KeyTab}
	case "esc":
		return tea.KeyPressMsg{Code: tea.KeyEscape}
	case "right":
		return tea.KeyPressMsg{Code: tea.KeyRight}
	}
	r := []rune(s)[0]
	return tea.KeyPressMsg{Code: r, Text: s}
}

// drive feeds keys to m and runs the resulting commands synchronously
// (except tea.Quit), returning whether the model asked to quit.
func drive(t *testing.T, m tea.Model, keys ...string) bool {
	t.Helper()
	quit := false
	for _, k := range keys {
		var msgs []tea.Msg
		if len(k) > 1 && k != "enter" && k != "tab" && k != "esc" && k != "right" {
			for _, r := range k {
				msgs = append(msgs, tea.KeyPressMsg{Code: r, Text: string(r)})
			}
		} else {
			msgs = append(msgs, key(k))
		}
		for len(msgs) > 0 {
			var cmd tea.Cmd
			m, cmd = m.Update(msgs[0])
			msgs = msgs[1:]
			if cmd == nil {
				continue
			}
			switch out := cmd().(type) {
			case tea.QuitMsg:
				quit = true
			case doneMsg, completedMsg:
				msgs = append(msgs, out)
			}
		}
	}
	return quit
}

func TestNewFormFlow(t *testing.T) {
	home := t.TempDir()
	proj := filepath.Join(home, "proj")
	os.Mkdir(proj, 0o755)

	var sent []rpc.NewParams
	m := newNew(NewDefaults{Cwd: home, Profiles: []string{"default", "orchestrator"}}, home)
	m.create = func(p rpc.NewParams) error { sent = append(sent, p); return nil }
	m.trusted = func(dir string) (bool, error) { return dir == home, nil }

	// Bad directory: error shown, nothing sent, focus moves to the dir field.
	drive(t, m, "tab")
	m.dir.SetValue("~/nope")
	if drive(t, m, "enter") || len(sent) != 0 || !strings.Contains(m.err, "no such directory") || m.field != fieldDir {
		t.Fatalf("invalid dir accepted: err=%q sent=%v field=%d", m.err, sent, m.field)
	}
	if v := m.View().Content; !strings.Contains(v, "no such directory") {
		t.Errorf("error not rendered:\n%s", v)
	}

	// Trusted dir, empty name -> name defaults to folder, profile cycled.
	m.dir.SetValue("~")
	drive(t, m, "tab", "right")
	if !drive(t, m, "enter") || len(sent) != 1 {
		t.Fatalf("trusted submit did not send+quit: %v", sent)
	}
	if want := (rpc.NewParams{Name: filepath.Base(home), Cwd: home, Profile: "orchestrator"}); sent[0] != want {
		t.Errorf("sent %+v, want %+v", sent[0], want)
	}

	// Untrusted dir: the form asks; "y" sends Trust=true (the daemon then
	// answers claude's trust dialog), "n" sends Trust=false.
	untrusted := func() *newModel {
		m := newNew(NewDefaults{Cwd: proj}, home)
		m.create = func(p rpc.NewParams) error { sent = append(sent, p); return nil }
		m.trusted = func(string) (bool, error) { return false, nil }
		drive(t, m, "work", "enter")
		return m
	}
	m = untrusted()
	if m.step != stepTrust || len(sent) != 1 {
		t.Fatalf("untrusted dir should ask first (step %d, sent %d)", m.step, len(sent))
	}
	if v := m.View().Content; !strings.Contains(v, "Trust this folder?") || !strings.Contains(v, `adhoc answers "Yes, I trust this folder" for you`) {
		t.Errorf("trust question not rendered as expected:\n%s", v)
	}
	if drive(t, m, "esc"); m.step != stepForm || len(sent) != 1 {
		t.Fatalf("esc should go back to the form (step %d, sent %d)", m.step, len(sent))
	}
	drive(t, m, "enter")
	if drive(t, m, "x") || len(sent) != 1 {
		t.Fatal("an unrelated key answered the question")
	}
	if !drive(t, m, "y") || len(sent) != 2 {
		t.Fatal("'y' did not send+quit")
	}
	if want := (rpc.NewParams{Name: "work", Cwd: proj, Trust: true}); sent[1] != want {
		t.Errorf("sent %+v, want %+v", sent[1], want)
	}
	if m = untrusted(); !drive(t, m, "ㅜ") || len(sent) != 3 { // Hangul n
		t.Fatal("'n' did not send+quit")
	}
	if want := (rpc.NewParams{Name: "work", Cwd: proj}); sent[2] != want {
		t.Errorf("sent %+v, want %+v", sent[2], want)
	}
	if m = untrusted(); !drive(t, m, "enter") || len(sent) != 4 || !sent[3].Trust {
		t.Fatalf("enter should answer yes: %+v", sent)
	}

	// Daemon error keeps the form open with the message.
	m = newNew(NewDefaults{Cwd: proj}, home)
	m.create = func(rpc.NewParams) error { return errors.New("boom") }
	if drive(t, m, "enter") || m.err != "boom" || m.step != stepForm {
		t.Errorf("daemon error not shown: err=%q step=%d", m.err, m.step)
	}
	if !drive(t, m, "esc") {
		t.Error("esc should cancel")
	}
}

func TestRenameAndConfirm(t *testing.T) {
	var got string
	r := newRename("old", func(n string) error { got = n; return nil })
	r.in.SetValue("  ")
	if drive(t, r, "enter") || r.err == "" {
		t.Error("empty rename accepted")
	}
	r.in.SetValue("새 이름")
	if !drive(t, r, "enter") || got != "새 이름" {
		t.Errorf("rename sent %q", got)
	}

	for _, c := range []struct {
		keys []string
		want bool
	}{
		{[]string{"y"}, true},
		{[]string{"ㅛ"}, true},
		{[]string{"n"}, false},
		{[]string{"esc"}, false},
		{[]string{"enter"}, false},
		{[]string{"right", "enter"}, true},
	} {
		m := &confirmModel{st: newStyles(r.st.th), title: "Kill x?"}
		if !drive(t, m, c.keys...) || m.answer != c.want {
			t.Errorf("confirm %v = %v, want %v", c.keys, m.answer, c.want)
		}
	}
}

var ansiRE = regexp.MustCompile(`\x1b\[[0-9;:?]*[A-Za-z]`)

// TestNewFormProfileAligned: the profile value starts in the same column as
// the text inputs.
func TestNewFormProfileAligned(t *testing.T) {
	home := t.TempDir()
	m := newNew(NewDefaults{Cwd: home, Profiles: []string{"default"}}, home)
	col := func(label, value string) int {
		for _, l := range strings.Split(ansiRE.ReplaceAllString(m.View().Content, ""), "\n") {
			if strings.Contains(l, label) {
				return lipgloss.Width(l[:strings.Index(l, value)])
			}
		}
		t.Fatalf("no %s row", label)
		return -1
	}
	for _, focus := range []int{fieldName, fieldProfile} {
		m.focus(focus)
		if d, p := col("Directory", "~"), col("Profile", "default"); d != p {
			t.Errorf("focus %d: directory value at column %d, profile value at %d", focus, d, p)
		}
	}
}

// TestUseTheme: forms follow the configured theme.
func TestUseTheme(t *testing.T) {
	defer UseTheme(popupTheme)
	UseTheme(theme.ByName("light"))
	if m := newNew(NewDefaults{}, ""); m.st.th.Name != "light" {
		t.Errorf("new form theme = %q, want light", m.st.th.Name)
	}
	if r := newRename("x", nil); r.st.th.Name != "light" {
		t.Errorf("rename form theme = %q, want light", r.st.th.Name)
	}
}
