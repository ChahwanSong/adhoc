package tmux

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
)

var testColors = ConfColors{
	Fg: "#c0caf5", Muted: "#565f89", Accent: "#7aa2f7", Working: "#7dcfff",
	NeedsInput: "#ff9e64", Done: "#9ece6a", Error: "#f7768e", Idle: "#a9b1d6",
	Exited: "#414868", SelBg: "#283457",
}

// fakeBin writes an executable that appends its arguments, one call per
// line, to the returned log file. dir may contain spaces to exercise quoting.
func fakeBin(t *testing.T, sub string) (bin, log string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), sub)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	bin = filepath.Join(dir, "adhoc")
	log = filepath.Join(dir, "calls.log")
	script := "#!/bin/sh\necho \"$*\" >> '" + log + "'\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, log
}

func readLines(path string) []string {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func writeConf(t *testing.T, bin string) string {
	t.Helper()
	conf, err := RenderConf(ConfData{AdhocBin: bin, SidebarWidth: 34, Colors: testColors, Bindings: DefaultBindings(bin)})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "tmux.conf")
	if err := os.WriteFile(path, []byte(conf), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRenderConf(t *testing.T) {
	bin, _ := fakeBin(t, "bin")
	conf, err := RenderConf(ConfData{AdhocBin: bin, SidebarWidth: 34, Colors: testColors, Bindings: DefaultBindings(bin)})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"set -s escape-time 10",
		"set -as terminal-features 'xterm*:extkeys'",
		"remain-on-exit on",
		"bind -n M-j ",
		"bind -n M-ㅓ ",
		"bind -n M-u ",
		"bind -n M-ㅕ ",
		"bind -n M-x ",
		"bind -n M-/ ",
		"bind -n M-? ",
		" - press M-r to resume'",
		"set-hook -g pane-died",
		bin + " hook-tmux died #{hook_pane}",
		"#7aa2f7",
		"▌adhoc▐",
		"#{@adhoc_status} ",
		"│ %H:%M",
	} {
		if !strings.Contains(conf, want) {
			t.Errorf("conf lacks %q", want)
		}
	}
	for _, bad := range []string{"set -g window-size", "M-Enter", "bind -n M-[", "bind -n M-]"} {
		if strings.Contains(conf, bad) {
			t.Errorf("conf contains %q", bad)
		}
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
	if got := mustRun(t, c, "show-options", "-gv", "remain-on-exit"); got != "on" {
		t.Errorf("remain-on-exit = %q", got)
	}
	if got := mustRun(t, c, "show-options", "-sv", "escape-time"); got != "10" {
		t.Errorf("escape-time = %q", got)
	}
	if got := mustRun(t, c, "show-options", "-gv", "window-size"); got == "manual" {
		t.Error("global window-size is manual")
	}
	keys := mustRun(t, c, "list-keys", "-T", "root")
	for _, want := range []string{"M-j", "M-ㅓ", "M-9", "M-ㅋ", "M-x", "M-ㅌ", "M-/", "M-?", "M-w", "M-ㅈ"} {
		if !strings.Contains(keys, " "+want+" ") {
			t.Errorf("root table lacks %s", want)
		}
	}
	mustRun(t, c, "set-option", "-g", OptTitle, "my-session")
	if got := mustRun(t, c, "display", "-p", "-t", "=adhoc:", "#{T:status-left}"); !strings.Contains(got, "my-session") || !strings.Contains(got, "adhoc") {
		t.Errorf("status-left renders %q", got)
	}
	// In the grid view the indicator replaces the shown session's name.
	mustRun(t, c, "set-option", "-g", OptGrid, "▦ grid")
	if got := mustRun(t, c, "display", "-p", "-t", "=adhoc:", "#{T:status-left}"); !strings.Contains(got, "▦ grid") || strings.Contains(got, "my-session") {
		t.Errorf("status-left in the grid renders %q", got)
	}
	mustRun(t, c, "set-option", "-g", OptGrid, "")
	if got := mustRun(t, c, "display", "-p", "-t", "=adhoc:", "#{T:status-left}"); strings.Contains(got, "grid") || !strings.Contains(got, "my-session") {
		t.Errorf("status-left after the grid renders %q", got)
	}
}

func TestRenderConfRejects(t *testing.T) {
	ok := ConfData{AdhocBin: "/usr/bin/adhoc", Colors: testColors}
	if _, err := RenderConf(ok); err != nil {
		t.Fatalf("valid data rejected: %v", err)
	}
	for name, d := range map[string]ConfData{
		"empty bin":   {},
		"quote bin":   {AdhocBin: "/x/it's/adhoc"},
		"hash bin":    {AdhocBin: "/x/#/adhoc"},
		"M-Enter":     {AdhocBin: "/x", Bindings: []Binding{{Key: "M-Enter", Command: "detach-client"}}},
		"M-[":         {AdhocBin: "/x", Bindings: []Binding{{Key: "M-[", Command: "detach-client"}}},
		"newline cmd": {AdhocBin: "/x", Bindings: []Binding{{Key: "M-q", Command: "detach-client\nkill-server"}}},
		"bad colour":  {AdhocBin: "/x", Colors: ConfColors{Fg: "red,bold"}},
	} {
		if _, err := RenderConf(d); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// Empty colours render as "default".
	conf, err := RenderConf(ConfData{AdhocBin: "/x"})
	if err != nil || !strings.Contains(conf, "fg=default") {
		t.Errorf("empty colours: err=%v", err)
	}
}

func TestDefaultBindings(t *testing.T) {
	bin := "/opt/adhoc/bin/adhoc"
	bs := DefaultBindings(bin)
	got := map[string]string{}
	for _, b := range bs {
		if _, dup := got[b.Key]; dup {
			t.Errorf("duplicate key %s", b.Key)
		}
		got[b.Key] = b.Command
	}
	pairs := map[string]string{"j": "ㅓ", "k": "ㅏ", "u": "ㅕ", "s": "ㄴ", "n": "ㅜ", "r": "ㄱ", "q": "ㅂ", "z": "ㅋ",
		"x": "ㅌ", "w": "ㅈ", "a": "ㅁ", "g": "ㅎ", "h": "ㅗ", "e": "ㄷ", "i": "ㅑ"}
	want := []string{"M-/", "M-?"}
	for l, h := range pairs {
		want = append(want, "M-"+l, "M-"+h)
		if got["M-"+l] != got["M-"+h] {
			t.Errorf("M-%s and M-%s differ: %q vs %q", l, h, got["M-"+l], got["M-"+h])
		}
	}
	for i := '1'; i <= '9'; i++ {
		want = append(want, "M-"+string(i))
	}
	var keys []string
	for k := range got {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	sort.Strings(want)
	if strings.Join(keys, " ") != strings.Join(want, " ") {
		t.Errorf("keys = %v, want %v", keys, want)
	}
	for _, k := range []string{"M-Enter", "M-[", "M-]"} {
		if _, ok := got[k]; ok {
			t.Errorf("%s bound", k)
		}
	}
	direct := map[string]bool{"M-q": true, "M-ㅂ": true, "M-z": true, "M-ㅋ": true, "M-n": true, "M-ㅜ": true,
		"M-x": true, "M-ㅌ": true, "M-/": true, "M-?": true, "M-g": true, "M-ㅎ": true, "M-i": true, "M-ㅑ": true}
	for k, cmd := range got {
		if direct[k] {
			continue
		}
		if !strings.HasPrefix(cmd, "run-shell -b '"+bin+" ") {
			t.Errorf("%s = %q, want run-shell -b with the absolute binary", k, cmd)
		}
	}
	for k, cmd := range map[string]string{
		"M-j": "nav next", "M-k": "nav prev", "M-3": "nav jump 3", "M-u": "nav attention",
		"M-s": "focus toggle", "M-r": "resume ", "M-w": "grid toggle", "M-ㅈ": "grid toggle",
	} {
		if !strings.Contains(got[k], bin+" "+cmd) {
			t.Errorf("%s = %q, want %q", k, got[k], cmd)
		}
	}
	if got["M-q"] != "detach-client" {
		t.Errorf("M-q = %q", got["M-q"])
	}
	newForm := "-T ' new session ' '" + bin + " form new'"
	if want := "if-shell -F '#{&&:#{e|>=:#{client_width},76},#{e|>=:#{client_height},22}}' { display-popup -E -w 74 -h 20 " +
		newForm + " } { display-popup -E -w 90% -h 90% " + newForm + " }"; got["M-n"] != want {
		t.Errorf("M-n = %q, want %q", got["M-n"], want)
	}
	if want := "display-popup -E -w 70% -h 60% -T ' commands ' '" + bin + " palette'"; got["M-x"] != want {
		t.Errorf("M-x = %q, want %q", got["M-x"], want)
	}
	if want := "display-popup -E -w 80% -h 80% -T ' help ' '" + bin + " help --popup'"; got["M-/"] != want || got["M-?"] != want {
		t.Errorf("M-/ = %q, M-? = %q, want %q", got["M-/"], got["M-?"], want)
	}
	if !strings.Contains(got["M-z"], "resize-pane -Z") || !strings.Contains(got["M-z"], "#{@adhoc_shown}") {
		t.Errorf("M-z = %q", got["M-z"])
	}
}

// TestBindingCommandsExecute runs every binding command through tmux's own
// parser (control mode parses lines like a config file) and checks that the
// run-shell ones reach the binary with the right arguments, even when its
// path contains a space, and that zoom targets @adhoc_shown.
func TestBindingCommandsExecute(t *testing.T) {
	bin, log := fakeBin(t, "my bin")
	c := newTestClient(t)
	startServer(t, c)
	ctl := newControl(t, c)
	ctx := context.Background()

	slot := mustRun(t, c, "split-window", "-h", "-d", "-P", "-F", "#{pane_id}", "-t", "=adhoc:", "sleep 1000")
	mustRun(t, c, "set-option", "-g", OptShown, slot)

	want := map[string]bool{}
	for _, b := range DefaultBindings(bin) {
		if !strings.HasPrefix(b.Command, "run-shell -b") {
			continue
		}
		if _, err := ctl.Command(ctx, b.Command); err != nil {
			t.Fatalf("%s: %v", b.Key, err)
		}
		_, args, _ := strings.Cut(strings.TrimPrefix(b.Command, "run-shell -b '"+shellWord(bin)), " ")
		args, _, _ = strings.Cut(args, " >/dev/null")
		switch b.Action {
		case "resume":
			// Outside the grid its session format expands to "".
			args = "resume "
		case "orchestrate":
			args = "orchestrate toggle "
		}
		want[args] = true
	}
	waitFor(t, 5*time.Second, "all binding calls", func() bool {
		seen := map[string]bool{}
		for _, l := range readLines(log) {
			seen[l] = true
		}
		for w := range want {
			if !seen[w] {
				return false
			}
		}
		return true
	})
	for _, k := range []string{"nav next", "nav prev", "nav jump 9", "nav attention", "focus toggle", "resume ", "orchestrate toggle "} {
		if !want[k] {
			t.Errorf("no binding runs %q", k)
		}
	}

	var zoom string
	for _, b := range DefaultBindings(bin) {
		if b.Key == "M-z" {
			zoom = b.Command
		}
	}
	if _, err := ctl.Command(ctx, zoom); err != nil {
		t.Fatalf("zoom: %v", err)
	}
	waitFor(t, 2*time.Second, "zoom", func() bool {
		return mustRun(t, c, "display", "-p", "-t", slot, "#{window_zoomed_flag}#{pane_active}") == "11"
	})
	// In the grid window zoom acts on the active tile, not the slot.
	out := mustRun(t, c, "new-window", "-P", "-F", "#{window_id} #{pane_id}", "-t", "=adhoc:", "sleep 1000")
	gridW, first, _ := strings.Cut(out, " ")
	tile := mustRun(t, c, "split-window", "-h", "-P", "-F", "#{pane_id}", "-t", first, "sleep 1000")
	mustRun(t, c, "set-option", "-g", OptGridWindow, gridW)
	if _, err := ctl.Command(ctx, zoom); err != nil {
		t.Fatalf("zoom in the grid: %v", err)
	}
	waitFor(t, 2*time.Second, "zoom in the grid", func() bool {
		return mustRun(t, c, "display", "-p", "-t", tile, "#{window_zoomed_flag}#{pane_active}") == "11"
	})
	// Resume in the grid names the active tile's session: a tile standing
	// in for an exited session, then a live session pane.
	var resume string
	for _, b := range DefaultBindings(bin) {
		if b.Key == "M-r" {
			resume = b.Command
		}
	}
	mustRun(t, c, "set-option", "-p", "-t", tile, OptTileSID, "exited-1")
	if _, err := ctl.Command(ctx, resume); err != nil {
		t.Fatalf("resume in the grid: %v", err)
	}
	mustRun(t, c, "set-option", "-p", "-t", tile, OptSID, "live-2")
	if _, err := ctl.Command(ctx, resume); err != nil {
		t.Fatalf("resume in the grid: %v", err)
	}
	waitFor(t, 2*time.Second, "resume of the active tile's session", func() bool {
		lines := readLines(log)
		return slices.Contains(lines, "resume exited-1") && slices.Contains(lines, "resume live-2")
	})
	// Silent failures: no pane may end up in view-mode.
	if modes := mustRun(t, c, "list-panes", "-a", "-F", "#{pane_in_mode}"); strings.Contains(modes, "1") {
		t.Errorf("a pane entered view-mode: %q", modes)
	}
}

func TestPaneDiedHookRunsBin(t *testing.T) {
	bin, log := fakeBin(t, "hook bin")
	c := newTestClient(t)
	c.ConfigFile = writeConf(t, bin)
	startServer(t, c)
	ctx := context.Background()

	// tmux 3.4 occasionally misses a SIGCHLD (seen ~1 in 20 under -race):
	// the pane shows dead with no status and pane-died does not fire until
	// some other child of the server exits. A no-op job provides one.
	for _, tc := range []struct{ cmd, args string }{
		{"sleep 0.3; exit 3", "3 0"},
		{"sleep 0.3; kill -TERM $$", "0 15"},
	} {
		pane, _, err := c.NewWindow(ctx, WindowOpts{Session: DefaultSession, Command: tc.cmd, Detached: true})
		if err != nil {
			t.Fatal(err)
		}
		want := "hook-tmux died " + pane + " " + tc.args
		deadline := time.Now().Add(5 * time.Second)
		for i := 1; !strings.Contains(strings.Join(readLines(log), "\n"), want); i++ {
			if time.Now().After(deadline) {
				t.Fatalf("no %q in hook log:\n%s\npanes:\n%s", want, strings.Join(readLines(log), "\n"),
					mustRun(t, c, "list-panes", "-a", "-F", "#{pane_id} dead=#{pane_dead} status=#{pane_dead_status} signal=#{pane_dead_signal}"))
			}
			if i%25 == 0 {
				mustRun(t, c, "run-shell", "-b", "true")
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	panes, err := c.ListPanes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var dead []Pane
	for _, p := range panes {
		if p.Dead {
			dead = append(dead, p)
		}
	}
	// remain-on-exit keeps both panes, with their exit status / signal.
	if len(dead) != 2 || dead[0].DeadStatus != 3 || dead[1].DeadSignal != 15 {
		t.Errorf("dead panes = %+v", dead)
	}
}
