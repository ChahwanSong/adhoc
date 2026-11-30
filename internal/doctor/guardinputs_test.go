package doctor

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ChahwanSong/adhoc/internal/paths"
	"github.com/ChahwanSong/adhoc/internal/remote"
)

// TestGuardInputsCheck: the check counts the files that control the guard
// and suggests permissions.deny rules for them; it writes nothing.
func TestGuardInputsCheck(t *testing.T) {
	f := newFake(false)
	got := run(t, f.env(), false)
	c := got[GuardInputsID]
	if c.Status != LevelOK || !strings.Contains(c.Detail, "files control the remote guard; adhoc guard asks before claude changes them") {
		t.Fatalf("guard.inputs = %s", describe(c))
	}
	var rules []string
	if err := json.Unmarshal([]byte(c.Hint), &rules); err != nil {
		t.Fatalf("hint %q is not a JSON array: %v", c.Hint, err)
	}
	for _, want := range []string{
		"Edit(~/.ssh/config)", "Edit(//h/config/config.toml)", "Edit(//h/config/hosts.toml)", "Edit(//h/state/hosts-cache.json)",
		"Edit(//h/data/plugin/**)",
	} {
		if !slices.Contains(rules, want) {
			t.Errorf("rules %q lack %q", rules, want)
		}
	}

	// The text report moves the rules below the table.
	checks, snippet := TakeGuardDenySnippet([]Check{c, {ID: "x", Hint: "keep"}})
	if !strings.HasPrefix(snippet, GuardDenyHeading+"\n{\n  \"permissions\": {\n    \"deny\": [\n      \"Edit(") || checks[0].Hint == c.Hint || checks[1].Hint != "keep" {
		t.Errorf("snippet %q, checks %+v", snippet, checks)
	}
	// The snippet is a settings object to merge.
	var obj struct {
		Permissions struct{ Deny []string } `json:"permissions"`
	}
	if err := json.Unmarshal([]byte(strings.TrimPrefix(snippet, GuardDenyHeading+"\n")), &obj); err != nil || !slices.Equal(obj.Permissions.Deny, rules) {
		t.Errorf("snippet object %+v (%v), want deny %q", obj, err, rules)
	}
	if !slices.Contains(rules, "Edit(~/.claude/settings.json)") || !slices.Contains(rules, "Edit(.claude/settings.local.json)") {
		t.Errorf("rules %q lack the Claude settings", rules)
	}
	if _, s := TakeGuardDenySnippet([]Check{{ID: "x"}}); s != "" {
		t.Errorf("no guard check: snippet %q", s)
	}
}

// TestGuardInputsAlreadyDenied: rules already in ~/.claude/settings.json
// are not suggested again; with all of them there, no snippet.
func TestGuardInputsAlreadyDenied(t *testing.T) {
	f := newFake(false)
	env := f.env()
	all := GuardDenyRules(mustGuardSet(t, env), env.Paths.Home)
	settings := func(deny []string) {
		b, _ := json.Marshal(map[string]any{"permissions": map[string]any{"deny": deny}})
		f.files[filepath.Join(env.Paths.ClaudeHome, "settings.json")] = string(b)
	}
	settings(all[:2])
	c := run(t, f.env(), false)[GuardInputsID]
	var rules []string
	if err := json.Unmarshal([]byte(c.Hint), &rules); err != nil || slices.Contains(rules, all[0]) || len(rules) != len(all)-2 {
		t.Errorf("partly denied: hint %q (%v), want the %d missing rules", c.Hint, err, len(all)-2)
	}
	settings(all)
	c = run(t, f.env(), false)[GuardInputsID]
	if c.Hint != "" || !strings.Contains(c.Detail, "permissions.deny already blocks edits to them") {
		t.Errorf("all denied: %s", describe(c))
	}
	if _, s := TakeGuardDenySnippet([]Check{c}); s != "" {
		t.Errorf("all denied: snippet %q", s)
	}
}

func mustGuardSet(t *testing.T, env Env) *remote.ProtectedFiles {
	t.Helper()
	set, _ := remote.GuardInputFiles(env.Paths, func(k string) string {
		if k == "CLAUDE_PLUGIN_ROOT" {
			return ""
		}
		return env.Getenv(k)
	})
	return set
}

// GuardDenyRules with the default layout under $HOME, and an ssh config
// (ADHOC_SSH_CONFIG) outside it.
func TestGuardDenyRules(t *testing.T) {
	home := t.TempDir()
	other := t.TempDir()
	env := map[string]string{"HOME": home, remote.EnvSSHConfig: filepath.Join(other, "ssh_config")}
	if err := os.WriteFile(filepath.Join(other, "ssh_config"), []byte("Include "+other+"/conf.d/*.conf\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	getenv := func(k string) string { return env[k] }
	p, err := paths.Resolve(getenv)
	if err != nil {
		t.Fatal(err)
	}
	set, _ := remote.GuardInputFiles(p, getenv)
	rules := GuardDenyRules(set, home)
	for _, want := range []string{
		"Edit(~/.config/adhoc/config.toml)", "Edit(~/.config/adhoc/hosts.toml)", "Edit(~/.local/share/adhoc/plugin/**)",
		"Edit(~/.local/state/adhoc/hosts-cache.json)", "Edit(/" + filepath.Join(other, "ssh_config") + ")",
		"Edit(/" + filepath.Join(other, "conf.d", "*.conf") + ")",
	} {
		if !slices.Contains(rules, want) {
			t.Errorf("rules %q lack %q", rules, want)
		}
	}
	// Nothing was created (doctor only prints).
	if ents, err := os.ReadDir(home); err != nil || len(ents) != 0 {
		t.Errorf("home has %v (%v), want nothing created", ents, err)
	}
}
