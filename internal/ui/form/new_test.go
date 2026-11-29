package form

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// mkdirs creates dirs (relative to root) and returns root.
func mkdirs(t *testing.T, root string, dirs ...string) string {
	t.Helper()
	for _, d := range dirs {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestCompleteDir(t *testing.T) {
	home := mkdirs(t, t.TempDir(), "proj", "project", "Pictures", "Public", ".hidden", "src/api", "src/web", "only/one", "리포트")
	if err := os.WriteFile(filepath.Join(home, "profile.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, "src"), filepath.Join(home, "srclink")); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		in, base string
		ok       bool
		value    string
		matches  []string
	}{
		{"", "", false, "", nil},
		{"~", "", false, "", nil},
		{"~/", "", false, "", nil},                                      // nothing typed after the slash
		{"~/onl", "", true, "~/only/", nil},                             // unique: completed with "/"
		{"~/only", "", false, "", nil},                                  // already names the only match: move on
		{"~/only/", "", false, "", nil},                                 // then Tab moves on
		{"~/only/one", "", false, "", nil},                              // already the only match
		{"~/pr", "", true, "~/proj", []string{"~/proj/", "~/project/"}}, // common prefix; files ignored
		{"~/proj", "", true, "~/proj", []string{"~/proj/", "~/project/"}},
		{"~/P", "", true, "~/P", []string{"~/Pictures/", "~/Public/"}},
		{"~/pi", "", true, "~/Pictures/", nil},  // case-insensitive fallback
		{"~/.h", "", true, "~/.hidden/", nil},   // hidden only with a "." prefix
		{"~/h", "", true, "~/h", nil},           // no match: unchanged
		{"~/srcl", "", true, "~/srclink/", nil}, // symlink to a directory
		{"~/src/a", "", true, "~/src/api/", nil},
		{"sr", home, true, "src", []string{"src/", "srclink/"}}, // relative to base
		{home + "/리", "", true, home + "/리포트/", nil},
		{"~/missing/x", "", true, "~/missing/x", nil},
	}
	for _, c := range cases {
		got, ok := completeDir(c.in, home, c.base)
		if ok != c.ok || (ok && (got.value != c.value || !reflect.DeepEqual(got.matches, c.matches))) {
			t.Errorf("completeDir(%q) = %+v, %v; want {%q %q}, %v", c.in, got, ok, c.value, c.matches, c.ok)
		}
	}
}

func TestSuggestName(t *testing.T) {
	home := mkdirs(t, t.TempDir(), "src/api", "src/web", "src/리포트", "base/rel")
	taken := map[string]bool{"api": true, "api-2": true, "web": true}
	for _, c := range []struct{ dir, want string }{
		{"~/src/api", "api-3"},
		{"~/src/api/", "api-3"},
		{"~/src/web", "web-2"},
		{"~/src/리포트", "리포트"},
		{"~/src/missing", ""}, // only existing directories
		{"/", ""},
		{"", ""},
		{"rel", "rel"},
	} {
		if got := suggestName(c.dir, home, filepath.Join(home, "base"), taken); got != c.want {
			t.Errorf("suggestName(%q) = %q, want %q", c.dir, got, c.want)
		}
	}
}

func formView(m tea.Model) string { return ansiRE.ReplaceAllString(m.View().Content, "") }

func keyMsg(code rune) tea.KeyPressMsg { return tea.KeyPressMsg{Code: code} }

// TestNewFormRecentDirs: ↓/↑ walk the recent directories (filling the
// field), typing filters them by fuzzy match, Esc restores what was typed,
// and Enter creates the session in the highlighted directory with a
// unique suggested name.
func TestNewFormRecentDirs(t *testing.T) {
	home := mkdirs(t, t.TempDir(), "src/api", "ops", "srv/reports")
	api, ops, rep := filepath.Join(home, "src/api"), filepath.Join(home, "ops"), filepath.Join(home, "srv/reports")
	var sent []rpc.NewParams
	m := newNew(NewDefaults{Cwd: home, Recent: []string{api, ops, rep}, Names: []string{"ops"}}, home)
	m.create = func(p rpc.NewParams) error { sent = append(sent, p); return nil }

	v := formView(m)
	for _, want := range []string{"recent", "~/src/api", "~/ops", "~/srv/reports"} {
		if !strings.Contains(v, want) {
			t.Errorf("view lacks %q:\n%s", want, v)
		}
	}
	drive(t, m, "tab") // name -> directory
	m.Update(keyMsg(tea.KeyDown))
	if m.dir.Value() != "~/src/api" || m.sel != 0 {
		t.Fatalf("down: field %q sel %d", m.dir.Value(), m.sel)
	}
	m.Update(keyMsg(tea.KeyDown))
	if m.dir.Value() != "~/ops" || m.name.Placeholder != "ops-2" {
		t.Fatalf("second down: field %q, suggestion %q", m.dir.Value(), m.name.Placeholder)
	}
	if v := formView(m); !strings.Contains(v, "▌ ~/ops") {
		t.Errorf("highlight not drawn:\n%s", v)
	}
	m.Update(keyMsg(tea.KeyUp))
	m.Update(keyMsg(tea.KeyUp))
	if m.dir.Value() != "~" || m.sel != -1 {
		t.Fatalf("up past the top should restore the typed value: %q sel %d", m.dir.Value(), m.sel)
	}
	m.Update(keyMsg(tea.KeyUp))
	if m.field != fieldName {
		t.Fatalf("up with nothing highlighted should go to the name field, field %d", m.field)
	}

	// Typing filters: "rep" keeps only ~/srv/reports.
	m.focus(fieldDir)
	m.setDir("")
	drive(t, m, "rep")
	if len(m.list) != 1 || m.list[0].value != "~/srv/reports" {
		t.Fatalf("filter rep = %+v", m.list)
	}
	m.Update(keyMsg(tea.KeyDown))
	if m.dir.Value() != "~/srv/reports" {
		t.Fatalf("down on the filtered list: %q", m.dir.Value())
	}
	m.Update(keyMsg(tea.KeyEscape)) // undo the pick, not cancel
	if m.dir.Value() != "rep" || m.sel != -1 {
		t.Fatalf("esc should restore the typed text: %q", m.dir.Value())
	}
	m.Update(keyMsg(tea.KeyDown))
	if !drive(t, m, "enter") || len(sent) != 1 {
		t.Fatalf("enter did not create: %v", sent)
	}
	if want := (rpc.NewParams{Name: "reports", Cwd: rep}); sent[0] != want {
		t.Errorf("sent %+v, want %+v", sent[0], want)
	}
}

// TestNewFormTabCompletes: Tab completes the directory, cycles ambiguous
// matches, and moves on once there is nothing to complete.
func TestNewFormTabCompletes(t *testing.T) {
	home := mkdirs(t, t.TempDir(), "proj", "project", "only")
	m := newNew(NewDefaults{Cwd: home, Profiles: []string{"default", "fast"}}, home)
	m.focus(fieldDir)
	m.setDir("~/pr")
	m.dirEdited()
	drive(t, m, "tab")
	if m.dir.Value() != "~/proj" || m.kind != listMatches || len(m.list) != 2 {
		t.Fatalf("tab on ~/pr: field %q kind %d list %+v", m.dir.Value(), m.kind, m.list)
	}
	if v := formView(m); !strings.Contains(v, "matches") || !strings.Contains(v, "~/project/") || !strings.Contains(v, "next match") {
		t.Errorf("matches not drawn:\n%s", v)
	}
	drive(t, m, "tab")
	if m.dir.Value() != "~/proj/" {
		t.Fatalf("second tab: %q", m.dir.Value())
	}
	drive(t, m, "tab")
	if m.dir.Value() != "~/project/" {
		t.Fatalf("third tab: %q", m.dir.Value())
	}
	drive(t, m, "tab")
	if m.dir.Value() != "~/proj/" {
		t.Fatalf("tab should wrap: %q", m.dir.Value())
	}
	// Typing ends the cycle; the field then ends in "/" and Tab moves on.
	m.setDir("~/on")
	m.dirEdited()
	drive(t, m, "tab")
	if m.dir.Value() != "~/only/" || m.kind != listRecent || m.field != fieldDir {
		t.Fatalf("unique completion: %q kind %d field %d", m.dir.Value(), m.kind, m.field)
	}
	drive(t, m, "tab")
	if m.field != fieldProfile {
		t.Fatalf("tab with nothing to complete should move to the profile, field %d", m.field)
	}
	m.focus(fieldDir)
	m.setDir("~/zz")
	m.dirEdited()
	if drive(t, m, "tab"); m.err != "no matching directory" || m.field != fieldDir {
		t.Errorf("no match: err %q field %d", m.err, m.field)
	}
}

// TestNewFormNameSuggestion: the empty name shows the unique suggestion,
// → takes it for editing, and an empty name submits it.
func TestNewFormNameSuggestion(t *testing.T) {
	home := mkdirs(t, t.TempDir(), "api")
	api := filepath.Join(home, "api")
	var sent []rpc.NewParams
	m := newNew(NewDefaults{Cwd: api, Names: []string{"api", "api-2"}}, home)
	m.create = func(p rpc.NewParams) error { sent = append(sent, p); return nil }
	if v := formView(m); !strings.Contains(v, "api-3") || !strings.Contains(v, "use name") {
		t.Errorf("suggestion not shown:\n%s", v)
	}
	m.Update(keyMsg(tea.KeyRight))
	if m.name.Value() != "api-3" {
		t.Errorf("→ should take the suggestion, name %q", m.name.Value())
	}
	m.name.SetValue("")
	if !drive(t, m, "enter") || len(sent) != 1 || sent[0].Name != "api-3" {
		t.Errorf("empty name should submit the suggestion: %+v", sent)
	}
}

// TestNewFormProfileSummary: the selected profile's summary is shown under
// it and follows ← →.
func TestNewFormProfileSummary(t *testing.T) {
	home := t.TempDir()
	m := newNew(NewDefaults{Cwd: home, Profiles: []string{"default", "fast"},
		Summaries: map[string]string{"default": "your Claude settings", "fast": "model haiku · no MCP"}}, home)
	if v := formView(m); !strings.Contains(v, "your Claude settings") {
		t.Errorf("default summary missing:\n%s", v)
	}
	m.focus(fieldProfile)
	m.Update(keyMsg(tea.KeyRight))
	v := formView(m)
	if !strings.Contains(v, "model haiku · no MCP") || strings.Contains(v, "your Claude settings") {
		t.Errorf("summary did not follow the profile:\n%s", v)
	}
	// It lines up with the field values.
	var profCol, sumCol int
	for _, l := range strings.Split(v, "\n") {
		if i := strings.Index(l, "fast"); i >= 0 && strings.Contains(l, "Profile") {
			profCol = lipgloss.Width(l[:i])
		}
		if i := strings.Index(l, "model haiku"); i >= 0 {
			sumCol = lipgloss.Width(l[:i])
		}
	}
	if profCol == 0 || profCol != sumCol {
		t.Errorf("profile value at column %d, summary at %d", profCol, sumCol)
	}
}

// TestNewFormFits: the form fits every popup size (60%x60% of small
// terminals included), keeps the name and directory rows, puts the cursor
// on the focused row, and scrolls the list to the highlight.
func TestNewFormFits(t *testing.T) {
	home := mkdirs(t, t.TempDir(), "a")
	var recent []string
	for _, n := range []string{"one", "two", "three", "four", "five", "six", "seven", "eight", "아주-긴-한국어-디렉터리-이름-입니다-정말로-길어요"} {
		recent = append(recent, mkdirs(t, filepath.Join(home, n)))
	}
	for _, sz := range [][2]int{{36, 7}, {48, 9}, {48, 12}, {72, 20}, {120, 30}} {
		w, h := sz[0], sz[1]
		m := newNew(NewDefaults{Cwd: home, Recent: recent, Profiles: []string{"default"},
			Summaries: map[string]string{"default": "your Claude settings"}}, home)
		m.Update(tea.WindowSizeMsg{Width: w, Height: h})
		m.focus(fieldDir)
		for range 7 {
			m.Update(keyMsg(tea.KeyDown))
		}
		view := m.View()
		lines := strings.Split(strings.TrimSuffix(ansiRE.ReplaceAllString(view.Content, ""), "\n"), "\n")
		if len(lines) > h {
			t.Errorf("%dx%d: %d lines:\n%s", w, h, len(lines), strings.Join(lines, "\n"))
		}
		for _, l := range lines {
			if lipgloss.Width(l) > w {
				t.Errorf("%dx%d: line wider than the popup (%d): %q", w, h, lipgloss.Width(l), l)
			}
		}
		if view.Cursor == nil || view.Cursor.Y >= len(lines) || !strings.Contains(lines[view.Cursor.Y], "Directory") {
			t.Errorf("%dx%d: cursor %+v not on the directory row:\n%s", w, h, view.Cursor, strings.Join(lines, "\n"))
		}
		if h >= 12 && !strings.Contains(strings.Join(lines, "\n"), "▌ ~/seven") {
			t.Errorf("%dx%d: highlighted row scrolled out of view:\n%s", w, h, strings.Join(lines, "\n"))
		}
	}
}

func TestSnapshotDirs(t *testing.T) {
	s := rpc.Snapshot{Sessions: []rpc.SessionView{
		{Cwd: "/a", Since: t0(1)}, {Cwd: "/b", Since: t0(3)}, {Cwd: "/a", Since: t0(2)}, {Cwd: ""},
	}}
	if got := snapshotDirs(s); !reflect.DeepEqual(got, []string{"/b", "/a"}) {
		t.Errorf("snapshotDirs = %v", got)
	}
}

func t0(min int) time.Time { return time.Date(2026, 11, 29, 10, min, 0, 0, time.UTC) }
