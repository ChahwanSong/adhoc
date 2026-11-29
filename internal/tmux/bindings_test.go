package tmux

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ChahwanSong/adhoc/internal/ui/keys"
)

// keyErrs indexes the KeyErrors of Bindings by action.
func keyErrs(t *testing.T, errs []error) map[string][]*KeyError {
	t.Helper()
	m := map[string][]*KeyError{}
	for _, err := range errs {
		var ke *KeyError
		if !errors.As(err, &ke) {
			t.Fatalf("error %v is not a *KeyError", err)
		}
		m[ke.Action] = append(m[ke.Action], ke)
	}
	return m
}

func bindingMap(bs []Binding) map[string]Binding {
	m := map[string]Binding{}
	for _, b := range bs {
		m[b.Key] = b
	}
	return m
}

// TestBindingsDefaultsClean: the default table binds without reports, so no
// default key is reserved or a known conflict.
//
// Evidence that the v0.4 keys (M-x, M-/, M-?, M-w) are free, checked on
// 2026-11-29 (details and sources in the comment on `actions` in
// bindings.go): Claude Code's documented Meta defaults are only M-p, M-o,
// M-t, M-v, M-m, M-Up/Down and the readline M-b/f/d/y; Windows Terminal's
// Alt defaults are alt+enter, alt+space, alt+f4, alt+arrows, alt+shift+…
// and ctrl+alt+…, none of which is one of these keys.
//
// Spec §6.8 re-check of M-h (reserved for v0.7 remote hosts): neither list
// above contains Meta+H / alt+h, so M-h (and its jamo M-ㅗ) is free too;
// it is deliberately absent from `conflicts` and bound to the v0.7 Hosts
// tab (TestBindingsHostsKey).
func TestBindingsDefaultsClean(t *testing.T) {
	bs, errs := Bindings(nil, "/opt/adhoc")
	if len(errs) != 0 {
		t.Fatalf("default keys report errors: %v", errs)
	}
	seen := map[string]bool{}
	for _, b := range bs {
		if seen[b.Key] {
			t.Errorf("duplicate key %s", b.Key)
		}
		seen[b.Key] = true
		if b.Action == "" {
			t.Errorf("%s has no action", b.Key)
		}
		// Every default is conflict-free (spike status.md and the doc
		// check recorded on the actions table).
		if c := KeyConflict(b.Key); c != "" {
			t.Errorf("default %s conflicts: %s", b.Key, c)
		}
	}
	// Every action has a key by default and the table names are unique.
	names := map[string]bool{}
	for _, a := range Actions() {
		if names[a.Name] {
			t.Errorf("duplicate action %s", a.Name)
		}
		names[a.Name] = true
		if len(a.Keys) == 0 || a.Desc == "" {
			t.Errorf("action %s lacks keys or a description", a.Name)
		}
	}
	m := bindingMap(bs)
	if !m["M-ㅌ"].Alias || m["M-x"].Alias || m["M-x"].Action != "palette" {
		t.Errorf("palette bindings = %+v / %+v", m["M-x"], m["M-ㅌ"])
	}
	if m["M-/"].Action != "help" || m["M-?"].Action != "help" || m["M-?"].Alias {
		t.Errorf("help bindings = %+v / %+v", m["M-/"], m["M-?"])
	}
}

// TestBindingsFromConfig covers the [keys] table: overrides add their
// Hangul duplicate, take precedence over defaults, accept several keys or
// none, and reserved, malformed, unknown and duplicate entries are
// reported and skipped without failing the rest.
func TestBindingsFromConfig(t *testing.T) {
	bin := "/opt/adhoc"
	bs, errs := Bindings(map[string]string{
		"next":      "M-l",     // adds M-ㅣ; M-j/M-ㅓ become free
		"PREV":      " m-h ",   // case/space-insensitive -> M-h, M-ㅗ
		"zoom":      "M-Enter", // reserved: not bound, zoom keeps M-z
		"detach":    "M-] M-'", // one reserved, one usable
		"palette":   "C-M-[",   // reserved (Alt+[ with Ctrl): keeps M-x
		"help":      "M-/ M-; F1",
		"grid":      "none",    // unbound
		"resume":    "",        // unbound
		"focus":     "M-p",     // shadows claude's model picker: bound + warned
		"attention": "M-l",     // already claimed by next; default M-u taken by jump3
		"jump1":     "M-Bogus", // malformed: keeps M-1
		"jump2":     "j",       // no modifier: keeps M-2
		"nosuch":    "M-y",     // unknown action
		"new":       "M-k",     // takes prev's... prev was overridden, so free
		"jump3":     "M-u",     // takes attention's default (attention moved anyway)
		"jump4":     "M-s",     // takes focus's default; focus moved to M-p
	}, bin)
	m := bindingMap(bs)
	for key, action := range map[string]string{
		"M-l": "next", "M-ㅣ": "next", "M-h": "prev", "M-ㅗ": "prev", "M-/": "help", "M-;": "help",
		"F1": "help", "M-p": "focus", "M-ㅔ": "focus", "M-k": "new", "M-ㅏ": "new", "M-u": "jump3",
		"M-ㅕ": "jump3", "M-s": "jump4", "M-x": "palette", "M-ㅌ": "palette", "M-5": "jump5",
		"M-z": "zoom", "M-'": "detach", "M-1": "jump1", "M-2": "jump2",
	} {
		if m[key].Action != action {
			t.Errorf("%s -> %q, want %q", key, m[key].Action, action)
		}
	}
	for _, key := range []string{"M-j", "M-ㅓ", "M-n", "M-ㅜ", "M-q", "M-Enter", "M-]", "M-w", "M-r",
		"M-?", "j", "M-y", "C-M-["} {
		if b, ok := m[key]; ok {
			t.Errorf("%s bound to %s", key, b.Action)
		}
	}
	if m["M-l"].Command != Actions()[0].Command(bin) || !strings.Contains(m["M-l"].Command, bin+" nav next") {
		t.Errorf("next command = %q", m["M-l"].Command)
	}
	if !m["M-ㅣ"].Alias || m["M-l"].Alias {
		t.Error("alias flags wrong")
	}

	ke := keyErrs(t, errs)
	expect := map[string]string{
		"zoom": "reserved", "detach": "reserved", "palette": "reserved", "attention": "already bound to next",
		"jump1": "unknown key", "jump2": "needs a C- or M- modifier", "nosuch": "unknown action",
		"focus": "shadows Claude Code model picker",
		// prev claims M-h, the hosts tab's default (v0.7).
		"hosts": "default key taken by [keys] prev",
	}
	for action, want := range expect {
		if len(ke[action]) == 0 || !strings.Contains(ke[action][0].Reason, want) {
			t.Errorf("%s errors = %v, want the first containing %q", action, ke[action], want)
		}
	}
	if len(ke["attention"]) != 2 || !strings.Contains(ke["attention"][1].Reason, "default key taken by [keys] jump3") {
		t.Errorf("attention errors = %v", ke["attention"])
	}
	if !ke["focus"][0].Bound || ke["zoom"][0].Bound {
		t.Error("Bound flags wrong")
	}
	if len(ke) != len(expect) {
		t.Errorf("errors for %d actions, want %d: %v", len(ke), len(expect), errs)
	}
	if !strings.Contains(ke["zoom"][0].Error(), `[keys] zoom = "M-Enter": reserved`) ||
		!strings.HasSuffix(ke["zoom"][0].Error(), "(not bound)") {
		t.Errorf("message = %q", ke["zoom"][0].Error())
	}

	// A default key claimed by an explicit entry is dropped and reported.
	bs, errs = Bindings(map[string]string{"next": "M-u"}, bin)
	m = bindingMap(bs)
	if m["M-u"].Action != "next" || m["M-ㅕ"].Action != "next" {
		t.Errorf("M-u -> %q", m["M-u"].Action)
	}
	ke = keyErrs(t, errs)
	if len(errs) != 1 || len(ke["attention"]) != 1 || !strings.Contains(ke["attention"][0].Reason, "set [keys] attention") {
		t.Errorf("errors = %v", errs)
	}

	// Determinism: same input, same output.
	in := map[string]string{"next": "M-l", "a": "M-1", "b": "M-2", "help": "M-g M-e"}
	b1, e1 := Bindings(in, bin)
	b2, e2 := Bindings(in, bin)
	if len(b1) != len(b2) || len(e1) != len(e2) {
		t.Fatal("non-deterministic lengths")
	}
	for i := range b1 {
		if b1[i] != b2[i] {
			t.Fatalf("binding %d differs: %+v vs %+v", i, b1[i], b2[i])
		}
	}
	for i := range e1 {
		if e1[i].Error() != e2[i].Error() {
			t.Fatalf("error %d differs", i)
		}
	}
}

func TestParseKey(t *testing.T) {
	for in, want := range map[string]string{
		"M-j": "M-j", "m-j": "M-j", "M-J": "M-J", "C-M-x": "C-M-x", "M-C-x": "C-M-x", "C-X": "C-x",
		"M-S-up": "M-S-Up", "M-pageup": "M-PageUp", "F5": "F5", "S-F5": "S-F5", "M-ㅓ": "M-ㅓ",
		"M--": "M--", "M-;": "M-;", "M-#": "M-#", "M-?": "M-?", " M-/ ": "M-/",
	} {
		if got, err := ParseKey(in); err != nil || got != want {
			t.Errorf("ParseKey(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "j", "Enter", "S-x", "M-", "M-jk", "X-j", "M-Bogus", "M- ", "M-\x01"} {
		if got, err := ParseKey(in); err == nil {
			t.Errorf("ParseKey(%q) = %q, want an error", in, got)
		}
	}
	for _, k := range []string{"M-Enter", "M-[", "M-]", "C-M-[", "M-S-Enter", "C-c", "C-j"} {
		if ReservedKey(k) == "" {
			t.Errorf("%s not reserved", k)
		}
	}
	for _, k := range []string{"M-j", "M-x", "M-/", "M-?", "M-w", "C-M-j", "M-{"} {
		if r := ReservedKey(k); r != "" {
			t.Errorf("%s reserved: %s", k, r)
		}
	}
}

// TestHangulKeyMatchesKeysLatin keeps tmux's QWERTY->jamo table the exact
// inverse of ui/keys.Latin (the sidebar's jamo->QWERTY mapping).
func TestHangulKeyMatchesKeysLatin(t *testing.T) {
	for l, h := range hangulFor {
		if got := keys.Latin(h); got != l {
			t.Errorf("keys.Latin(%q) = %q, want %q", h, got, l)
		}
	}
	for r := rune(0x3131); r <= 0x318e; r++ {
		if l := keys.Latin(r); l != r && hangulFor[l] != r {
			t.Errorf("keys.Latin maps %q -> %q but hangulFor[%q] = %q", r, l, l, hangulFor[l])
		}
	}
	for in, want := range map[string]string{"M-j": "M-ㅓ", "M-Q": "M-ㅃ", "M-P": "M-ㅖ"} {
		if got, ok := HangulKey(in); !ok || got != want {
			t.Errorf("HangulKey(%q) = %q, %v", in, got, ok)
		}
	}
	for _, in := range []string{"M-J", "C-M-j", "C-j", "M-1", "M-/", "M-ㅓ", "j"} {
		if got, ok := HangulKey(in); ok {
			t.Errorf("HangulKey(%q) = %q", in, got)
		}
	}
}

func TestRenderStyles(t *testing.T) {
	bs := DefaultBindings("/x")
	styles, err := RenderStyles(ConfData{Colors: testColors, Bindings: bs})
	if err != nil {
		t.Fatal(err)
	}
	conf, err := RenderConf(ConfData{AdhocBin: "/x", Colors: testColors, Bindings: bs})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(conf, styles) {
		t.Error("the full conf does not embed RenderStyles verbatim")
	}
	var opts []string
	for _, l := range strings.Split(styles, "\n") {
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		if !strings.HasPrefix(l, "set -g ") {
			t.Errorf("non-style line %q", l)
			continue
		}
		opts = append(opts, strings.Fields(l)[2])
	}
	for _, want := range []string{"status-style", "status-left", "status-right", "message-style", "mode-style",
		"pane-border-style", "pane-active-border-style", "popup-border-style", "menu-selected-style",
		"remain-on-exit-format"} {
		if !strings.Contains(" "+strings.Join(opts, " ")+" ", " "+want+" ") {
			t.Errorf("styles lack %s", want)
		}
	}
	for _, opt := range opts {
		if !strings.Contains(opt, "style") && !strings.Contains(opt, "colour") && !strings.Contains(opt, "format") &&
			opt != "status-left" && opt != "status-right" {
			t.Errorf("unexpected option %s in styles", opt)
		}
	}
	// The exited-pane hint follows the resume key, and disappears with it.
	rebound, _ := Bindings(map[string]string{"resume": "M-#"}, "/x")
	s, _ := RenderStyles(ConfData{Bindings: rebound})
	if !strings.Contains(s, "press M-## to resume'") {
		t.Errorf("resume hint not rebound:\n%s", s)
	}
	unbound, _ := Bindings(map[string]string{"resume": "none"}, "/x")
	if s, _ := RenderStyles(ConfData{Bindings: unbound}); strings.Contains(s, "to resume") {
		t.Error("resume hint shown although resume is unbound")
	}
	if _, err := RenderStyles(ConfData{Colors: ConfColors{Accent: "red]"}}); err == nil {
		t.Error("colour breaking out of #[...] accepted")
	}
}

// TestRenderStylesLive re-sources only the style lines on a running server
// (as a theme switch does) and checks that the global styles change while
// options and bindings outside the block are untouched.
func TestRenderStylesLive(t *testing.T) {
	bin, _ := fakeBin(t, "bin")
	c := newTestClient(t)
	c.ConfigFile = writeConf(t, bin)
	startServer(t, c)
	if got := mustRun(t, c, "show-options", "-gv", "status-style"); !strings.Contains(got, "#c0caf5") {
		t.Fatalf("initial status-style = %q", got)
	}
	other := ConfColors{Fg: "#112233", Muted: "#445566", Accent: "#778899", Working: "#00aaff",
		NeedsInput: "#ffaa00", Done: "#00ff00", Error: "#ff0000", Idle: "#999999", Exited: "#333333", SelBg: "#222244"}
	styles, err := RenderStyles(ConfData{Colors: other, Bindings: DefaultBindings(bin)})
	if err != nil {
		t.Fatal(err)
	}
	mustRun(t, c, "set-option", "-g", "escape-time", "77") // must survive
	path := filepath.Join(t.TempDir(), "styles.conf")
	if err := os.WriteFile(path, []byte(styles), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := c.Run(context.Background(), "source-file", path); err != nil || out != "" {
		t.Fatalf("source-file: out=%q err=%v", out, err)
	}
	for opt, want := range map[string]string{
		"status-style": "#112233", "pane-active-border-style": "#778899", "popup-border-style": "#778899",
		"mode-style": "#222244", "status-left": "#778899", "remain-on-exit-format": "#ff0000",
	} {
		if got := mustRun(t, c, "show-options", "-gv", opt); !strings.Contains(got, want) {
			t.Errorf("%s = %q, want %s", opt, got, want)
		}
	}
	if got := mustRun(t, c, "show-options", "-sv", "escape-time"); got != "77" {
		t.Errorf("escape-time = %q, styles touched other options", got)
	}
	if keys := mustRun(t, c, "list-keys", "-T", "root"); !strings.Contains(keys, " M-j ") {
		t.Error("bindings lost")
	}
}

// TestBindingAddsMA: the v0.5 orchestration toggle is bound to M-a and its
// Hangul jamo M-ㅁ, runs `adhoc orchestrate toggle` on the focused session
// (the active grid tile's, else the shown one), is conflict-free, can be
// rebound in [keys], and a live tmux server accepts it.
func TestBindingAddsMA(t *testing.T) {
	bin, _ := fakeBin(t, "bin")
	bs, errs := Bindings(nil, bin)
	if len(errs) != 0 {
		t.Fatalf("default keys report errors: %v", errs)
	}
	m := bindingMap(bs)
	a, h := m["M-a"], m["M-ㅁ"]
	if a.Action != "orchestrate" || a.Alias || h.Action != "orchestrate" || !h.Alias || a.Command != h.Command {
		t.Fatalf("M-a = %+v, M-ㅁ = %+v", a, h)
	}
	if !strings.Contains(a.Command, "orchestrate toggle") || !strings.Contains(a.Command, FocusedSessionFormat) ||
		!strings.HasPrefix(a.Command, "run-shell -b") {
		t.Errorf("M-a command = %q", a.Command)
	}
	if c := KeyConflict("M-a"); c != "" {
		t.Errorf("M-a conflicts: %s", c)
	}
	if PrimaryKeys(bs)["orchestrate"] != "M-a" {
		t.Errorf("primary keys = %v", PrimaryKeys(bs))
	}
	re, errs := Bindings(map[string]string{"orchestrate": "M-o"}, bin)
	rm := bindingMap(re)
	if rm["M-o"].Action != "orchestrate" || rm["M-a"].Action != "" || len(errs) != 1 {
		t.Errorf("rebound: M-o %+v, M-a %+v, errs %v", rm["M-o"], rm["M-a"], errs)
	}

	conf, err := RenderConf(ConfData{AdhocBin: bin, Colors: testColors, Bindings: bs})
	if err != nil {
		t.Fatal(err)
	}
	c := newTestClient(t)
	startServer(t, c)
	path := filepath.Join(t.TempDir(), "tmux.conf")
	if err := os.WriteFile(path, []byte(conf), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := c.Run(context.Background(), "source-file", path); err != nil || out != "" {
		t.Fatalf("source-file: out=%q err=%v", out, err)
	}
	for _, k := range []string{"M-a", "M-ㅁ"} {
		out, err := c.Run(context.Background(), "list-keys", "-T", "root", k)
		if err != nil || !strings.Contains(out, "orchestrate toggle") {
			t.Errorf("%s not bound: %q %v", k, out, err)
		}
	}
}

// TestBindingAddsMG: the v0.6 git view is bound to M-g and its Hangul jamo
// M-ㅎ, opens `adhoc git --popup` in a popup (the command finds the focused
// session itself), is conflict-free, and a live tmux server accepts it.
func TestBindingAddsMG(t *testing.T) {
	bin, _ := fakeBin(t, "bin")
	bs, errs := Bindings(nil, bin)
	if len(errs) != 0 {
		t.Fatalf("default keys report errors: %v", errs)
	}
	m := bindingMap(bs)
	g, h := m["M-g"], m["M-ㅎ"]
	if g.Action != "git" || g.Alias || h.Action != "git" || !h.Alias || g.Command != h.Command {
		t.Fatalf("M-g = %+v, M-ㅎ = %+v", g, h)
	}
	want := "display-popup -E -w 90% -h 85% -T ' git ' '" + shellWord(bin) + " git --popup'"
	if g.Command != want {
		t.Errorf("M-g command = %q, want %q", g.Command, want)
	}
	if c := KeyConflict("M-g"); c != "" {
		t.Errorf("M-g conflicts: %s", c)
	}
	if PrimaryKeys(bs)["git"] != "M-g" {
		t.Errorf("primary keys = %v", PrimaryKeys(bs))
	}

	conf, err := RenderConf(ConfData{AdhocBin: bin, Colors: testColors, Bindings: bs})
	if err != nil {
		t.Fatal(err)
	}
	c := newTestClient(t)
	startServer(t, c)
	path := filepath.Join(t.TempDir(), "tmux.conf")
	if err := os.WriteFile(path, []byte(conf), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := c.Run(context.Background(), "source-file", path); err != nil || out != "" {
		t.Fatalf("source-file: out=%q err=%v", out, err)
	}
	for _, k := range []string{"M-g", "M-ㅎ"} {
		out, err := c.Run(context.Background(), "list-keys", "-T", "root", k)
		if err != nil || !strings.Contains(out, "git --popup") {
			t.Errorf("%s not bound: %q %v", k, out, err)
		}
	}
}

// TestConfQuotesKeys sources a conf binding keys that the tmux config
// parser treats specially when bare.
func TestConfQuotesKeys(t *testing.T) {
	bin, _ := fakeBin(t, "bin")
	weird := []string{"M-;", "M-#", "M-'", `M-"`, "M-{", "M-}", "M-$", `M-\`, "M-~", "M-ㅓ"}
	var bs []Binding
	for _, k := range weird {
		bs = append(bs, Binding{Key: k, Command: "detach-client"})
	}
	conf, err := RenderConf(ConfData{AdhocBin: bin, Colors: testColors, Bindings: bs})
	if err != nil {
		t.Fatal(err)
	}
	c := newTestClient(t)
	startServer(t, c)
	path := filepath.Join(t.TempDir(), "tmux.conf")
	if err := os.WriteFile(path, []byte(conf), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := c.Run(context.Background(), "source-file", path); err != nil || out != "" {
		t.Fatalf("source-file: out=%q err=%v\n%s", out, err, conf)
	}
	for _, k := range weird {
		out, err := c.Run(context.Background(), "list-keys", "-T", "root", k)
		if err != nil || !strings.Contains(out, "detach-client") {
			t.Errorf("%s not bound: %q %v", k, out, err)
		}
	}
}

// TestBindingsHostsKey: M-h (and the Hangul M-ㅗ) focus the sidebar's
// Hosts tab (v0.7), and M-h is no known Claude Code / Windows Terminal key.
func TestBindingsHostsKey(t *testing.T) {
	m := bindingMap(DefaultBindings("/opt/adhoc"))
	for _, k := range []string{"M-h", "M-ㅗ"} {
		b := m[k]
		if b.Action != "hosts" || !strings.Contains(b.Command, "/opt/adhoc focus hosts") {
			t.Errorf("%s -> %+v", k, b)
		}
	}
	if !m["M-ㅗ"].Alias || m["M-h"].Alias {
		t.Error("alias flags wrong")
	}
	if c := KeyConflict("M-h"); c != "" {
		t.Errorf("M-h conflicts: %s", c)
	}
	if r := ReservedKey("M-h"); r != "" {
		t.Errorf("M-h reserved: %s", r)
	}
}
