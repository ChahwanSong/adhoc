package screen

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	identityDir = "../../testdata/fixtures/identity"
	statusDir   = "../../testdata/fixtures/status"
)

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// stateScreen joins the screen_tail of a status state fixture.
func stateScreen(t *testing.T, name string) string {
	t.Helper()
	var st struct {
		ScreenTail []string `json:"screen_tail"`
	}
	if err := json.Unmarshal([]byte(readFile(t, filepath.Join(statusDir, name))), &st); err != nil {
		t.Fatal(err)
	}
	if len(st.ScreenTail) == 0 {
		t.Fatalf("%s: empty screen_tail", name)
	}
	return strings.Join(st.ScreenTail, "\n")
}

// screenPatterns is the subset of the evidence table the tests use.
type screenPatterns struct {
	States struct {
		Trust struct {
			MustMatch []string `json:"must_match"`
			Example   []string `json:"example"`
		} `json:"trust_dialog"`
		Busy struct {
			MustMatchAny []string `json:"must_match_any"`
			Example      []string `json:"example"`
		} `json:"busy"`
		Permission struct {
			MustMatch []string `json:"must_match"`
			Example   []string `json:"example"`
		} `json:"permission_prompt"`
		Question struct {
			MustMatch []string `json:"must_match"`
			Example   []string `json:"example"`
		} `json:"ask_user_question"`
		Idle struct {
			Example []string `json:"example"`
			Footer  string   `json:"footer_idle_empty_input"`
		} `json:"idle_turn_done"`
		Exited struct {
			RemainOnExitOn []string `json:"remain_on_exit_on"`
		} `json:"exited"`
	} `json:"states"`
}

func loadScreenPatterns(t *testing.T) screenPatterns {
	t.Helper()
	var sp screenPatterns
	if err := json.Unmarshal([]byte(readFile(t, filepath.Join(statusDir, "screen_patterns.json"))), &sp); err != nil {
		t.Fatal(err)
	}
	return sp
}

func checkDetect(t *testing.T, capture, want, wantText string) {
	t.Helper()
	m, ok := Detect(capture)
	if want == "" {
		if ok {
			t.Fatalf("Detect matched %+v, want no match", m)
		}
		return
	}
	if !ok || m.Kind != want {
		t.Fatalf("Detect = %+v, %v; want kind %q", m, ok, want)
	}
	if wantText != "" && m.Text != wantText {
		t.Fatalf("Detect text = %q, want %q", m.Text, wantText)
	}
	if m.Text != strings.TrimSpace(m.Text) || m.Text == "" {
		t.Fatalf("Detect text %q is empty or untrimmed", m.Text)
	}
}

func TestDetectFixtures(t *testing.T) {
	identity := map[string]struct{ kind, text string }{
		"screen-trust-dialog.txt":                   {KindTrust, "Yes, I trust this folder"},
		"screen-permission-prompt-bash.txt":         {KindPermission, "Do you want to proceed?"},
		"screen-busy-running-bash.txt":              {KindBusy, "⏸ manual mode on · esc to interrupt"},
		"screen-auto-mode-default-nudge-dialog.txt": {KindDialog, "Make auto mode your default permission mode?"},
		// Idle prompt with a ghost suggestion ("Try ...") after '❯' NBSP.
		"screen-idle-fresh.txt": {},
		// "Interrupted · ..." is in the transcript but a later turn finished.
		"screen-resume-after-sigkill.txt": {},
		// remain-on-exit: claude is gone; pane death is not a screen state.
		"screen-after-exit-resume-hint.txt": {},
	}
	files, err := filepath.Glob(filepath.Join(identityDir, "screen-*.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != len(identity) {
		t.Fatalf("found %d identity screens, table has %d: update the table", len(files), len(identity))
	}
	for _, f := range files {
		want, ok := identity[filepath.Base(f)]
		if !ok {
			t.Fatalf("no expectation for %s", f)
		}
		t.Run(filepath.Base(f), func(t *testing.T) {
			checkDetect(t, readFile(t, f), want.kind, want.text)
		})
	}

	states := map[string]struct{ kind, text string }{
		"state_A_idle.json":               {}, // ghost suggestion in the input box
		"state_B_busy.json":               {KindBusy, "⏸ manual mode on · esc to interrupt"},
		"state_C_permission_prompt.json":  {KindPermission, "Do you want to proceed?"},
		"state_C2_ask_user_question.json": {KindQuestion, "Enter to select · ↑/↓ to navigate · Esc to cancel"},
		"state_D_idle_after_turn.json":    {},
		"state_D2_idle_after_perm.json":   {}, // typed text "delete y.txt" in the input box
		"state_T_trust_dialog.json":       {KindTrust, "Yes, I trust this folder"},
	}
	files, err = filepath.Glob(filepath.Join(statusDir, "state_*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != len(states) {
		t.Fatalf("found %d status states, table has %d: update the table", len(files), len(states))
	}
	for _, f := range files {
		want, ok := states[filepath.Base(f)]
		if !ok {
			t.Fatalf("no expectation for %s", f)
		}
		t.Run(filepath.Base(f), func(t *testing.T) {
			checkDetect(t, stateScreen(t, filepath.Base(f)), want.kind, want.text)
		})
	}

	sp := loadScreenPatterns(t)
	examples := []struct {
		name  string
		lines []string
		kind  string
	}{
		{"trust example", sp.States.Trust.Example, KindTrust},
		{"busy example", sp.States.Busy.Example, KindBusy},
		{"permission example", sp.States.Permission.Example, KindPermission},
		{"question example", sp.States.Question.Example, KindQuestion},
		{"idle example", append(append([]string{}, sp.States.Idle.Example...), sp.States.Idle.Footer), ""},
		{"exited example", sp.States.Exited.RemainOnExitOn, ""},
	}
	for _, e := range examples {
		t.Run(e.name, func(t *testing.T) {
			if len(e.lines) == 0 {
				t.Fatal("fixture example missing")
			}
			checkDetect(t, strings.Join(e.lines, "\n"), e.kind, "")
		})
	}
}

// TestPatternsCoverEvidence keeps patterns.json in sync with the phrases
// the spike recorded as must-match.
func TestPatternsCoverEvidence(t *testing.T) {
	sp := loadScreenPatterns(t)
	cases := []struct {
		kind    string
		phrases []string
	}{
		{KindTrust, sp.States.Trust.MustMatch},
		{KindBusy, sp.States.Busy.MustMatchAny},
		{KindPermission, sp.States.Permission.MustMatch},
		{KindQuestion, sp.States.Question.MustMatch},
	}
	for _, c := range cases {
		if len(c.phrases) == 0 {
			t.Fatalf("%s: no evidence phrases", c.kind)
		}
		for _, p := range c.phrases {
			m, ok := Detect(p)
			if c.kind == KindTrust {
				// adhoc answers the trust dialog, so its rule is
				// structural: neither the shared footer nor the option
				// text alone (e.g. quoted in a permission preview) is a
				// trust dialog. The full example is covered by
				// TestDetectFixtures.
				if ok && m.Kind == KindTrust {
					t.Errorf("lone phrase %q detected as trust", p)
				}
				continue
			}
			if !ok || m.Kind != c.kind {
				t.Errorf("phrase %q: Detect = %+v, %v; want %s", p, m, ok, c.kind)
			}
		}
	}
	// Every kind has at least one rule.
	seen := map[string]bool{}
	for _, r := range table.Rules {
		seen[r.Kind] = true
	}
	for _, k := range []string{KindTrust, KindPermission, KindQuestion, KindBusy, KindInterrupted, KindDialog} {
		if !seen[k] {
			t.Errorf("no rule for kind %s", k)
		}
	}
}

// box renders a real-claude fullscreen bottom: transcript, rule, input box
// (glyph + NBSP + input), rule, footer.
func box(transcript []string, input, footer string) string {
	rule := strings.Repeat("─", 40)
	lines := append(append([]string{}, transcript...), "", rule, "❯ "+input, rule, "  "+footer)
	return strings.Join(lines, "\n") + "\n"
}

func TestDetectInputBox(t *testing.T) {
	idleFooter := "⏸ manual mode on · ? for shortcuts"
	busyFooter := "⏸ manual mode on · esc to interrupt"
	done := "✻ Baked for 22s · done 11:35 PM"
	cases := []struct {
		name, capture, kind, text string
	}{
		{"idle empty", box([]string{"● hi", done}, "", idleFooter), "", ""},
		{"ghost text never matches", box([]string{done}, "Try \"Do you want to proceed?\"", idleFooter), "", ""},
		{"ghost trust phrase", box([]string{done}, "Yes, I trust this folder", idleFooter), "", ""},
		{"ghost busy phrase", box([]string{done}, "esc to interrupt", idleFooter), "", ""},
		{"ghost interrupted phrase", box([]string{done}, "Interrupted · What should Claude do instead?", idleFooter), "", ""},
		{"ghost numbered option", box([]string{done}, "1. Yes", idleFooter), "", ""},
		{"busy footer", box([]string{"❯ do it"}, "", busyFooter), KindBusy, busyFooter},
		{"busy footer with typed text", box([]string{"❯ do it"}, "next thing", busyFooter), KindBusy, busyFooter},
		{"busy spinner only", box([]string{"❯ do it", "✢ Accomplishing… (1m 12s · ↓ 1.2k tokens)"}, "", idleFooter), KindBusy, "✢ Accomplishing… (1m 12s · ↓ 1.2k tokens)"},
		{"busy short spinner", box([]string{"❯ do it", "✳ Thinking…"}, "", idleFooter), KindBusy, "✳ Thinking…"},
		{
			"interrupted after esc deny",
			box([]string{"❯ touch y.txt", "● Bash(touch y.txt)", "  ⎿  Interrupted · What should Claude do instead?"}, "", idleFooter),
			KindInterrupted, "⎿  Interrupted · What should Claude do instead?",
		},
		{
			"interrupted earlier in transcript",
			box([]string{"  ⎿  Interrupted · What should Claude do instead?", "❯ again", "● ok", done}, "", idleFooter),
			"", "",
		},
		{
			"dialog phrases in transcript above input box",
			box([]string{"● Do you want to proceed? Yes, I trust this folder.", "  ❯ 1. Yes", done}, "", idleFooter),
			"", "",
		},
		{
			// NBSP lost (e.g. the capture went through a terminal copy):
			// the input box is still recognised by the rules around it.
			"rule framed prompt without NBSP",
			strings.ReplaceAll(box([]string{done}, "Do you want to proceed?", idleFooter), " ", " "),
			"", "",
		},
		{"crlf capture", strings.ReplaceAll(box([]string{"❯ do it"}, "", busyFooter), "\n", "\r\n"), KindBusy, busyFooter},
		{"blank", "", "", ""},
		{"whitespace only", "\n   \n \n", "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			checkDetect(t, c.capture, c.kind, c.text)
		})
	}
}

func TestDetectDialogPriority(t *testing.T) {
	// A permission dialog while the turn is running: no input box, footer
	// still says "esc to interrupt". The dialog wins.
	capture := strings.Join([]string{
		"✢ Accomplishing… (12s · ↓ 88 tokens)",
		strings.Repeat("─", 40),
		" Bash command",
		" rm -rf build",
		" Do you want to proceed?",
		" ❯ 1. Yes",
		"   2. No",
		" Esc to cancel · Tab to amend",
		"  ⏸ manual mode on · esc to interrupt",
	}, "\n")
	checkDetect(t, capture, KindPermission, "Do you want to proceed?")

	// Unknown modal dialog with an indented cursor.
	generic := strings.Join([]string{
		strings.Repeat("─", 40),
		"  Something new?",
		"  ❯ Yes",
		"    No",
	}, "\n")
	checkDetect(t, generic, KindDialog, "❯ Yes")

	// A dialog far above the bottom of the screen is out of the tail.
	far := []string{" Do you want to proceed?"}
	for i := 0; i < table.DialogTail; i++ {
		far = append(far, "  output line")
	}
	checkDetect(t, strings.Join(far, "\n"), "", "")
}

// TestDetectPlainLayout covers screens without the fullscreen input box,
// such as cmd/fakeclaude: a header, a status line borrowed from real
// claude, a rule, the transcript and a trailing "❯ " prompt line.
func TestDetectPlainLayout(t *testing.T) {
	fake := func(status string, transcript []string, input string) string {
		lines := append([]string{"fakeclaude demo 0d6e8a5c", status, strings.Repeat("─", 60)}, transcript...)
		return strings.Join(append(lines, "", "❯ "+input), "\n")
	}
	cases := []struct {
		name, capture, kind, text string
	}{
		{"idle", fake("status: idle", []string{"❯ hello", "hi"}, ""), "", ""},
		{"busy", fake("✻ Working… (esc to interrupt)", []string{"❯ hello"}, ""), KindBusy, "✻ Working… (esc to interrupt)"},
		{"permission", fake("Do you want to proceed? ❯ 1. Yes  3. No  (y/n)", []string{"❯ hello"}, ""), KindPermission, "Do you want to proceed? ❯ 1. Yes  3. No  (y/n)"},
		{"interrupted", fake("status: idle", []string{"❯ hello", "Interrupted · What should Claude do instead?"}, ""), KindInterrupted, "Interrupted · What should Claude do instead?"},
		{"typed text in prompt", fake("status: idle", nil, "Do you want to proceed? esc to interrupt"), "", ""},
		{"typed numbered text in prompt", fake("status: idle", nil, "1. Yes"), "", ""},
		{"echoed prompt mentions busy", fake("status: idle", []string{"❯ what does esc to interrupt do"}, ""), "", ""},
		{"trust dialog", fake("status: starting", []string{" ❯ No, exit", "   Yes, I trust this folder", " Enter to confirm · Esc to cancel"}, ""), KindTrust, "Yes, I trust this folder"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			checkDetect(t, c.capture, c.kind, c.text)
		})
	}
}

func TestLoadTableRejectsBadTables(t *testing.T) {
	bad := map[string]string{
		"not json":       `{`,
		"no tail":        `{"rules":[{"kind":"busy","region":"footer","contains":["x"]}]}`,
		"no rules":       `{"dialog_tail":5,"rules":[]}`,
		"unknown kind":   `{"dialog_tail":5,"rules":[{"kind":"nope","region":"footer","contains":["x"]}]}`,
		"unknown region": `{"dialog_tail":5,"rules":[{"kind":"busy","region":"nope","contains":["x"]}]}`,
		"empty rule":     `{"dialog_tail":5,"rules":[{"kind":"busy","region":"footer"}]}`,
		"blank phrase":   `{"dialog_tail":5,"rules":[{"kind":"busy","region":"footer","contains":[" "]}]}`,
		"bad regex":      `{"dialog_tail":5,"rules":[{"kind":"busy","region":"footer","regex":["("]}]}`,
	}
	for name, data := range bad {
		if _, err := loadTable([]byte(data)); err == nil {
			t.Errorf("%s: loadTable accepted %s", name, data)
		}
	}
	if _, err := loadTable(patternsJSON); err != nil {
		t.Fatalf("embedded table: %v", err)
	}
}

func TestMatchNeedsInput(t *testing.T) {
	want := map[string]bool{
		KindTrust: true, KindPermission: true, KindQuestion: true, KindDialog: true,
		KindBusy: false, KindInterrupted: false,
	}
	for k, w := range want {
		if got := (Match{Kind: k}).NeedsInput(); got != w {
			t.Errorf("Match{%s}.NeedsInput() = %v, want %v", k, got, w)
		}
	}
}
