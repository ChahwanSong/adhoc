package doctor

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/ChahwanSong/adhoc/internal/tmux"
)

func TestDoctorKeysAndTheme(t *testing.T) {
	f := newFake(false)
	got := run(t, f.env(), false)
	expect(t, got, "keys", LevelOK, "defaults")
	expect(t, got, "theme", LevelOK, "tokyonight")

	env := f.env()
	env.Config.Keys = map[string]string{
		"next":    "M-l",     // fine: M-l and M-ㅣ
		"prev":    "M-Enter", // reserved: refused, defaults kept
		"bogus":   "M-g",     // unknown action
		"palette": "M-p",     // shadows Claude Code's model picker: bound
	}
	env.Config.Warnings = []string{"[keys] zoom: want a key name"}
	env.Config.UI.Theme = "solarized"
	got = run(t, env, false)
	k := got["keys"]
	if k.Status != LevelWarn {
		t.Fatalf("keys = %s", describe(k))
	}
	for _, want := range []string{"reserved", "unknown action", "bogus", "M-p", "bound anyway", "[keys] zoom"} {
		if !strings.Contains(k.Detail, want) {
			t.Errorf("keys detail lacks %q: %s", want, describe(k))
		}
	}
	if strings.Contains(k.Detail, "M-l") {
		t.Errorf("a valid override is reported: %s", describe(k))
	}
	expect(t, got, "theme", LevelWarn, "solarized")

	runtime := f.env()
	runtime.Theme = "light"
	expect(t, run(t, runtime, false), "theme", LevelOK, "light, chosen at runtime (config: tokyonight")

	// A non-[keys] warning goes to "config", not to "keys" (field demo
	// recovery I2: a [limits] warning said "fix [keys]").
	env.Config.Keys = nil
	env.Config.Warnings = []string{"limits.suspend_idle_after 30s is shorter than 1m; using 1m"}
	got = run(t, env, false)
	expect(t, got, "keys", LevelOK, "defaults")
	expect(t, got, "config", LevelWarn, "limits.suspend_idle_after")
	if c := got["config"]; strings.Contains(c.Hint, "[keys]") {
		t.Errorf("config hint names [keys]: %s", describe(c))
	}
	expect(t, run(t, f.env(), false), "config", LevelOK, "config.toml")

	// An old setting name that still works (flow.max_par): doctor warns
	// with a rename hint; ConfigProblems (the launcher) leaves it out.
	old := f.env()
	old.Config.Deprecated = []string{"flow.max_par is the old name of flow.max_workers (still read); rename it"}
	got = run(t, old, false)
	expect(t, got, "config", LevelWarn, "flow.max_par is the old name")
	if c := got["config"]; !strings.Contains(c.Hint, "rename") {
		t.Errorf("deprecated-only hint: %s", describe(c))
	}
	if ps := ConfigProblems(old.Config, nil); len(ps) != 0 {
		t.Errorf("ConfigProblems reports a deprecated name: %q", ps)
	}
	// With a real warning too: the hint does not claim the old name falls
	// back to the default, and still asks for the rename.
	old.Config.Warnings = []string{"flow.max_par = 8 and flow.max_workers = 2 are both set (max_par is the old name); using max_workers"}
	c := run(t, old, false)["config"]
	if c.Status != LevelWarn || !strings.Contains(c.Hint, "the newer setting") || !strings.Contains(c.Hint, "rename the old names") {
		t.Errorf("warning plus deprecated hint: %s", describe(c))
	}
	old.Config.Warnings = nil

	// Only a shadowing key: still a warning, with the trade-off explained.
	env.Config.Keys = map[string]string{"palette": "M-p"}
	env.Config.Warnings = nil
	expect(t, run(t, env, false), "keys", LevelWarn, "take it away")
}

func TestConfigProblems(t *testing.T) {
	f := newFake(false)
	cfg := f.env().Config
	if ps := ConfigProblems(cfg, nil); len(ps) != 0 {
		t.Errorf("default config problems: %q", ps)
	}
	cfg.UI.Theme = "nope"
	cfg.Warnings = []string{"w1"}
	_, errs := tmux.Bindings(map[string]string{"zzz": "M-g"}, "adhoc")
	ps := ConfigProblems(cfg, errs)
	if len(ps) != 3 || ps[0] != "w1" || !strings.Contains(ps[1], "zzz") || !strings.Contains(ps[2], `"nope"`) {
		t.Errorf("problems = %q", ps)
	}

	// An unusable protocol_file is reported (the built-in text is used).
	cfg = f.env().Config
	cfg.Orchestration.ProtocolFile = filepath.Join(t.TempDir(), "missing.txt")
	if ps := ConfigProblems(cfg, nil); len(ps) != 1 || !strings.HasPrefix(ps[0], "[orchestration]") ||
		!strings.Contains(ps[0], "missing.txt") {
		t.Errorf("protocol_file problems = %q", ps)
	}
}
