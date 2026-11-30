package plugin

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/hook"
)

// hooksFile mirrors the parts of hooks/hooks.json claude reads.
type hooksFile struct {
	Description string `json:"description"`
	Hooks       map[string][]struct {
		Matcher string `json:"matcher"`
		Hooks   []struct {
			Type    string   `json:"type"`
			Command string   `json:"command"`
			Args    []string `json:"args"`
			Async   bool     `json:"async"`
			Timeout int      `json:"timeout"`
		} `json:"hooks"`
	} `json:"hooks"`
}

func readJSON(t *testing.T, path string, v any) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

type manifest struct {
	Name        string `json:"name"`
	Version     string `json:"version"`
	Description string `json:"description"`
}

func TestInstallWritesTree(t *testing.T) {
	data := t.TempDir()
	bin := "/opt/adhoc/bin/adhoc"
	dir, err := Install(data, bin, "0.2.0")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(data, "plugin"); dir != want {
		t.Fatalf("dir = %q, want %q", dir, want)
	}

	var m manifest
	readJSON(t, filepath.Join(dir, ".claude-plugin", "plugin.json"), &m)
	if m.Name != "adhoc" || m.Version != "0.2.0" || m.Description == "" {
		t.Errorf("plugin.json = %+v", m)
	}

	var hf hooksFile
	readJSON(t, filepath.Join(dir, "hooks", "hooks.json"), &hf)
	var got []string
	for ev := range hf.Hooks {
		got = append(got, ev)
	}
	slices.Sort(got)
	want := slices.Clone(Events)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("hooks.json events = %v, want %v", got, want)
	}
	if len(got) != 14 {
		t.Errorf("hooks.json has %d events, want 14", len(got))
	}

	link := filepath.Join(dir, "bin", "adhoc")
	target, err := os.Readlink(link)
	if err != nil {
		t.Fatal(err)
	}
	if target != bin {
		t.Errorf("bin/adhoc -> %q, want %q", target, bin)
	}
	assertNoLeftovers(t, data)
}

func TestInstallIdempotentAndUpgrades(t *testing.T) {
	data := t.TempDir()
	bin := "/opt/adhoc/bin/adhoc"
	dir, err := Install(data, bin, "0.2.0")
	if err != nil {
		t.Fatal(err)
	}
	manifestFile := filepath.Join(dir, ".claude-plugin", "plugin.json")
	hooksJSON := filepath.Join(dir, "hooks", "hooks.json")
	agentFile := filepath.Join(dir, "agents", "implementer.md")
	skillFile := filepath.Join(dir, "skills", "orchestrate", "SKILL.md")
	all := []string{manifestFile, hooksJSON, agentFile, skillFile}
	// Backdate everything so a rewrite is visible in the mtime.
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	for _, p := range all {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	mtime := func(p string) time.Time {
		t.Helper()
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		return fi.ModTime()
	}

	// Same version and binary: nothing is rewritten.
	if _, err := Install(data, bin, "0.2.0"); err != nil {
		t.Fatal(err)
	}
	for _, p := range all {
		if !mtime(p).Equal(old) {
			t.Errorf("%s rewritten on identical install", p)
		}
	}

	// New version: the whole tree is replaced.
	if _, err := Install(data, bin, "0.3.0"); err != nil {
		t.Fatal(err)
	}
	var m manifest
	readJSON(t, manifestFile, &m)
	if m.Version != "0.3.0" {
		t.Errorf("version after upgrade = %q", m.Version)
	}
	for _, p := range all {
		if mtime(p).Equal(old) {
			t.Errorf("%s not rewritten on upgrade", p)
		}
	}
	assertNoLeftovers(t, data)

	// Same version, moved binary: the symlink is repointed.
	bin2 := "/usr/local/bin/adhoc"
	if _, err := Install(data, bin2, "0.3.0"); err != nil {
		t.Fatal(err)
	}
	if target, _ := os.Readlink(filepath.Join(dir, "bin", "adhoc")); target != bin2 {
		t.Errorf("bin/adhoc -> %q after binary move, want %q", target, bin2)
	}

	// A damaged install (edited file) is repaired.
	if err := os.WriteFile(hooksJSON, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(data, bin2, "0.3.0"); err != nil {
		t.Fatal(err)
	}
	var hf hooksFile
	readJSON(t, hooksJSON, &hf)
	if len(hf.Hooks) != len(Events) {
		t.Errorf("repaired hooks.json has %d events", len(hf.Hooks))
	}
	assertNoLeftovers(t, data)

	// So is one with a deleted agent or skill (an old install predating
	// the files, or a user's cleanup).
	for _, p := range []string{agentFile, skillFile} {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
		if _, err := Install(data, bin2, "0.3.0"); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s not restored: %v", p, err)
		}
	}
	assertNoLeftovers(t, data)
}

func TestInstallConcurrent(t *testing.T) {
	data := t.TempDir()
	errs := make(chan error, 8)
	for i := range cap(errs) {
		go func() {
			_, err := Install(data, "/opt/adhoc/bin/adhoc", []string{"0.2.0", "0.3.0"}[i%2])
			errs <- err
		}()
	}
	for range cap(errs) {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	var m manifest
	readJSON(t, filepath.Join(data, "plugin", ".claude-plugin", "plugin.json"), &m)
	if m.Version != "0.2.0" && m.Version != "0.3.0" {
		t.Errorf("version = %q", m.Version)
	}
	assertNoLeftovers(t, data)
}

func TestInstallRejectsBadArgs(t *testing.T) {
	data := t.TempDir()
	for _, tc := range []struct{ data, bin, version string }{
		{"rel/data", "/bin/adhoc", "1"},
		{data, "adhoc", "1"},
		{data, "/bin/adhoc", ""},
	} {
		if _, err := Install(tc.data, tc.bin, tc.version); err == nil {
			t.Errorf("Install(%q, %q, %q) succeeded", tc.data, tc.bin, tc.version)
		}
	}
}

// assertNoLeftovers fails when Install left temporary or old trees behind.
func assertNoLeftovers(t *testing.T, data string) {
	t.Helper()
	ents, err := os.ReadDir(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if n := e.Name(); n != "plugin" && n != "plugin.lock" {
			t.Errorf("leftover %s in data dir", n)
		}
	}
}

func TestHooksJSONShape(t *testing.T) {
	var hf hooksFile
	readJSON(t, filepath.Join("files", "hooks", "hooks.json"), &hf)
	if len(hf.Hooks) != len(Events) {
		t.Errorf("hooks.json registers %d events, want %d", len(hf.Hooks), len(Events))
	}
	for _, banned := range []string{"MessageDisplay", "WorktreeCreate", "WorktreeRemove"} {
		if _, ok := hf.Hooks[banned]; ok {
			t.Errorf("hooks.json registers forbidden %s", banned)
		}
	}
	for _, ev := range Events {
		groups, ok := hf.Hooks[ev]
		if !ok {
			t.Errorf("hooks.json misses %s", ev)
			continue
		}
		wantGroups := 1
		if ev == hook.PreToolUse {
			wantGroups = 3 // status (async, all tools) + guard (sync, Bash) + file guard (sync, file tools)
		}
		if len(groups) != wantGroups || len(groups[0].Hooks) != 1 {
			t.Errorf("%s: want %d hook group(s) of one hook, got %+v", ev, wantGroups, groups)
			continue
		}
		if groups[0].Matcher != "" {
			t.Errorf("%s: matcher %q, want none (all)", ev, groups[0].Matcher)
		}
		h := groups[0].Hooks[0]
		if h.Type != "command" {
			t.Errorf("%s: type %q", ev, h.Type)
		}
		if h.Command != "${CLAUDE_PLUGIN_ROOT}/"+BinLink {
			t.Errorf("%s: command %q, want exec form ${CLAUDE_PLUGIN_ROOT}/bin/adhoc", ev, h.Command)
		}
		if strings.ContainsAny(h.Command, " ;|&'\"") {
			t.Errorf("%s: command %q is not exec form", ev, h.Command)
		}
		if !slices.Equal(h.Args, []string{"hook", ev}) {
			t.Errorf("%s: args %q, want [hook %s]", ev, h.Args, ev)
		}
		if h.Async == Sync(ev) {
			t.Errorf("%s: async = %v, want %v", ev, h.Async, !Sync(ev))
		}
		if h.Timeout <= 0 {
			t.Errorf("%s: timeout %d, want > 0", ev, h.Timeout)
		}
	}
}

// TestHooksJSONGuard: PreToolUse carries a second, synchronous group with
// matcher Bash that runs the remote host guard (plan v0.7 Task 3); the
// async status hook for all tools stays first and unchanged.
func TestHooksJSONGuard(t *testing.T) {
	var hf hooksFile
	readJSON(t, filepath.Join("files", "hooks", "hooks.json"), &hf)
	groups := hf.Hooks[hook.PreToolUse]
	if len(groups) != 3 {
		t.Fatalf("PreToolUse groups = %+v, want status + guard + file guard", groups)
	}
	status, guard := groups[0], groups[1]
	if status.Matcher != "" || !status.Hooks[0].Async || !slices.Equal(status.Hooks[0].Args, []string{"hook", hook.PreToolUse}) {
		t.Errorf("status group changed: %+v", status)
	}
	if guard.Matcher != GuardMatcher || len(guard.Hooks) != 1 {
		t.Fatalf("guard group = %+v, want matcher %q with one hook", guard, GuardMatcher)
	}
	h := guard.Hooks[0]
	if h.Async {
		t.Error("guard hook is async: its decision would be ignored")
	}
	if h.Type != "command" || h.Command != "${CLAUDE_PLUGIN_ROOT}/"+BinLink {
		t.Errorf("guard hook command %q (%s)", h.Command, h.Type)
	}
	if !slices.Equal(h.Args, []string{"hook", hook.PreToolUse, hook.GuardArg}) {
		t.Errorf("guard hook args %q", h.Args)
	}
	if h.Timeout <= 0 || h.Timeout > 10 {
		t.Errorf("guard hook timeout %d s, want 1..10", h.Timeout)
	}
	for ev, gs := range hf.Hooks {
		for _, g := range gs[1:] {
			if ev != hook.PreToolUse {
				t.Errorf("%s: unexpected extra group %+v", ev, g)
			}
		}
	}
}

// TestHooksJSONFileGuard: PreToolUse carries a third, synchronous group
// with matcher Edit|Write|MultiEdit|NotebookEdit running the same guard
// command, so it can ask before claude edits a guard input file (plan
// v0.10 Task 2).
func TestHooksJSONFileGuard(t *testing.T) {
	var hf hooksFile
	readJSON(t, filepath.Join("files", "hooks", "hooks.json"), &hf)
	found := 0
	for ev, groups := range hf.Hooks {
		for _, g := range groups {
			if g.Matcher == GuardFileMatcher {
				found++
				if ev != hook.PreToolUse {
					t.Errorf("file guard registered for %s", ev)
				}
			}
		}
	}
	groups := hf.Hooks[hook.PreToolUse]
	if found != 1 || len(groups) != 3 || groups[2].Matcher != GuardFileMatcher || len(groups[2].Hooks) != 1 {
		t.Fatalf("file guard: %d groups, PreToolUse = %+v; want exactly one, third, with one hook", found, groups)
	}
	h := groups[2].Hooks[0]
	if h.Async {
		t.Error("file guard hook is async: its decision would be ignored")
	}
	if h.Type != "command" || h.Command != "${CLAUDE_PLUGIN_ROOT}/"+BinLink {
		t.Errorf("file guard command %q (%s)", h.Command, h.Type)
	}
	if !slices.Equal(h.Args, []string{"hook", hook.PreToolUse, hook.GuardArg}) {
		t.Errorf("file guard args %q", h.Args)
	}
	if h.Timeout != 5 {
		t.Errorf("file guard timeout %d s, want 5", h.Timeout)
	}
}

func TestEmbeddedManifest(t *testing.T) {
	var m manifest
	readJSON(t, filepath.Join("files", ".claude-plugin", "plugin.json"), &m)
	if m.Name != Name {
		t.Errorf("embedded plugin name %q, want %q", m.Name, Name)
	}
}
