package remote

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/paths"
)

// Tests for plan v0.10 Task 2 (D2): the guard's own inputs are protected.

// protEnv is a temporary home with adhoc's default layout: config.toml,
// hosts.toml, an ssh config that Includes config.d/*.conf, the hosts
// cache and the plugin directory. HOME points at it (for ~ in commands).
type protEnv struct {
	home, cfgDir, sshDir, plugin string
	p                            paths.Paths
	getenv                       func(string) string
}

func newProtEnv(t *testing.T, extra map[string]string) protEnv {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	env := map[string]string{"HOME": home}
	for k, v := range extra {
		env[k] = v
	}
	getenv := func(k string) string { return env[k] }
	p, err := paths.Resolve(getenv)
	if err != nil {
		t.Fatal(err)
	}
	e := protEnv{home: home, cfgDir: p.ConfigDir, sshDir: filepath.Join(home, ".ssh"), plugin: p.PluginDir, p: p, getenv: getenv}
	writeExecFile(t, e.cfgDir, "config.toml", "[guard]\n", 0o600)
	writeExecFile(t, e.cfgDir, "hosts.toml", "[[host]]\nname = \"gpu1\"\nrisk = \"critical\"\n", 0o600)
	writeExecFile(t, e.cfgDir, "notes.txt", "x\n", 0o600)
	writeExecFile(t, e.sshDir, "config", "Include config.d/*.conf\nInclude ~/.ssh/extra\nHost stor1\n  HostName 10.1.0.5\n", 0o600)
	writeExecFile(t, e.sshDir, "config.d/a.conf", "Host gpu1\n  HostName 10.1.0.11\n", 0o600)
	writeExecFile(t, e.sshDir, "extra", "Include ~/.ssh/nested\n", 0o600)
	writeExecFile(t, e.sshDir, "nested", "Host n1\n", 0o600)
	writeExecFile(t, p.StateDir, HostsCacheName, "{}\n", 0o600)
	writeExecFile(t, e.plugin, "hooks/hooks.json", "{}\n", 0o644)
	if err := os.MkdirAll(filepath.Join(e.plugin, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/usr/bin/true", filepath.Join(e.plugin, "bin", "adhoc")); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e protEnv) set(t *testing.T) *ProtectedFiles {
	t.Helper()
	set, err := GuardInputFiles(e.p, e.getenv)
	if err != nil {
		t.Fatal(err)
	}
	return set
}

func TestProtectedFilesMatch(t *testing.T) {
	e := newProtEnv(t, nil)
	set := e.set(t)
	link := filepath.Join(t.TempDir(), "h")
	if err := os.Symlink(filepath.Join(e.cfgDir, "hosts.toml"), link); err != nil {
		t.Fatal(err)
	}
	yes := []string{
		filepath.Join(e.cfgDir, "hosts.toml"),
		filepath.Join(e.cfgDir, "config.toml"),
		filepath.Join(e.cfgDir, "sub", "..", "hosts.toml"),
		link,
		filepath.Join(e.sshDir, "config"),
		filepath.Join(e.sshDir, "config.d", "a.conf"),
		filepath.Join(e.sshDir, "config.d", "new.conf"), // a new file under the Include glob
		filepath.Join(e.sshDir, "extra"),
		filepath.Join(e.sshDir, "nested"),
		filepath.Join(e.p.StateDir, HostsCacheName),
		filepath.Join(e.plugin, "hooks", "hooks.json"),
		filepath.Join(e.plugin, "bin", "adhoc"),
		e.plugin,
	}
	for _, p := range yes {
		if _, ok := set.Match(p); !ok {
			t.Errorf("Match(%s) = false, want protected", p)
		}
	}
	no := []string{
		filepath.Join(e.cfgDir, "notes.txt"),
		filepath.Join(e.sshDir, "known_hosts"),
		filepath.Join(e.sshDir, "config.d", "a.txt"),
		filepath.Join(e.home, "hosts.toml"),
		"/tmp/hosts.toml",
	}
	for _, p := range no {
		if shown, ok := set.Match(p); ok {
			t.Errorf("Match(%s) = %s, want not protected", p, shown)
		}
	}
	// A missing hosts.toml is protected by its path (creating it asks).
	if err := os.Remove(filepath.Join(e.cfgDir, "hosts.toml")); err != nil {
		t.Fatal(err)
	}
	if shown, ok := e.set(t).Match(filepath.Join(e.cfgDir, "hosts.toml")); !ok || shown != "~/.config/adhoc/hosts.toml" {
		t.Errorf("missing hosts.toml: %q %v", shown, ok)
	}
	// Trees and suffixes.
	if _, ok := set.MatchTree(e.cfgDir); !ok {
		t.Error("MatchTree(config dir) = false")
	}
	if _, ok := set.MatchTree(filepath.Join(e.home, ".local")); !ok {
		t.Error("MatchTree(~/.local) = false (plugin and cache under it)")
	}
	if _, ok := set.MatchTree(filepath.Join(e.home, "src")); ok {
		t.Error("MatchTree(~/src) = true")
	}
	for tail, want := range map[string]bool{
		"hosts.toml": true, "adhoc/hosts.toml": true, ".config/adhoc/config.toml": true, "config.toml": false,
		"config": false, ".ssh/config": true, "adhoc/plugin/hooks/hooks.json": true, "plugin/x": false, "notes.txt": false,
	} {
		if _, ok := set.MatchSuffix(tail); ok != want {
			t.Errorf("MatchSuffix(%q) = %v, want %v", tail, ok, want)
		}
	}
	if _, ok := set.MatchPattern(filepath.Join(e.cfgDir, "*.toml"), false); !ok {
		t.Error("MatchPattern(*.toml) = false")
	}
	if _, ok := set.MatchPattern(filepath.Join(e.cfgDir, "*.txt"), false); ok {
		t.Error("MatchPattern(*.txt) = true")
	}
	// nil protects nothing.
	var none *ProtectedFiles
	if _, ok := none.Match("/x"); ok {
		t.Error("nil set matched")
	}
}

// A symlinked config directory (~/.config/adhoc -> ~/dotfiles/adhoc)
// matches in both spellings.
func TestProtectedFilesSymlinkedDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	real := filepath.Join(home, "dotfiles", "adhoc")
	writeExecFile(t, real, "hosts.toml", "", 0o600)
	if err := os.MkdirAll(filepath.Join(home, ".config"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(home, ".config", "adhoc")); err != nil {
		t.Fatal(err)
	}
	p, err := paths.Resolve(func(k string) string { return map[string]string{"HOME": home}[k] })
	if err != nil {
		t.Fatal(err)
	}
	set := ProtectedFor(p, nil, "", filepath.Join(p.ConfigDir, "hosts.toml"), nil, nil)
	for _, q := range []string{filepath.Join(real, "hosts.toml"), filepath.Join(p.ConfigDir, "hosts.toml"), filepath.Join(real, "config.toml")} {
		if _, ok := set.Match(q); !ok {
			t.Errorf("Match(%s) = false", q)
		}
	}
}

// Environment overrides decide which files are protected.
func TestProtectedFilesOverrides(t *testing.T) {
	root := t.TempDir()
	other := t.TempDir()
	e := newProtEnv(t, map[string]string{
		"ADHOC_HOME":         root,
		"ADHOC_CONFIG":       filepath.Join(other, "c.toml"),
		EnvHosts:             filepath.Join(other, "h.toml"),
		EnvSSHConfig:         filepath.Join(other, "ssh_config"),
		"CLAUDE_PLUGIN_ROOT": filepath.Join(other, "plug"),
	})
	set := e.set(t)
	for _, p := range []string{
		filepath.Join(other, "c.toml"), filepath.Join(other, "h.toml"), filepath.Join(other, "ssh_config"),
		filepath.Join(root, "state", HostsCacheName), filepath.Join(root, "data", "plugin", "hooks", "hooks.json"),
		filepath.Join(other, "plug", "bin", "adhoc"),
	} {
		if _, ok := set.Match(p); !ok {
			t.Errorf("Match(%s) = false", p)
		}
	}
	if _, ok := set.Match(filepath.Join(root, "config", "hosts.toml")); ok {
		t.Error("ADHOC_HOSTS override: the default hosts.toml is still protected")
	}
}

func TestGuardInputFilesIncludes(t *testing.T) {
	e := newProtEnv(t, nil)
	set := e.set(t)
	for _, want := range []string{"config", "config.d/a.conf", "extra", "nested"} {
		if !slices.Contains(set.Files(), filepath.Join(e.sshDir, want)) {
			t.Errorf("Files() lacks %s: %q", want, set.Files())
		}
	}
	if !slices.Contains(set.Globs(), filepath.Join(e.sshDir, "config.d", "*.conf")) {
		t.Errorf("Globs() = %q", set.Globs())
	}
	// An Include cycle stays bounded (the parse fails, the rest stays).
	writeExecFile(t, e.sshDir, "nested", "Include ~/.ssh/extra\n", 0o600)
	set, err := GuardInputFiles(e.p, e.getenv)
	if err == nil {
		t.Error("Include cycle: no error")
	}
	if _, ok := set.Match(filepath.Join(e.cfgDir, "hosts.toml")); !ok {
		t.Error("Include cycle: hosts.toml no longer protected")
	}
}

func TestHostsCacheSources(t *testing.T) {
	dir := t.TempDir()
	inv := Inventory{Hosts: []Host{{Name: "a"}}, Files: []string{"/x/config", "/x/hosts.toml"}, Globs: []string{"/x/config.d/*"}}
	path := filepath.Join(dir, HostsCacheName)
	if err := WriteInventoryCache(path, inv, time.Now()); err != nil {
		t.Fatal(err)
	}
	c, err := ReadHostsCache(path)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(c.Sources, inv.Files) || !slices.Equal(c.Globs, inv.Globs) || len(c.Hosts) != 1 {
		t.Errorf("cache = %+v", c)
	}
	// Load reports its sources.
	e := newProtEnv(t, nil)
	got, err := Load(filepath.Join(e.sshDir, "config"), filepath.Join(e.cfgDir, "hosts.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(got.Files, filepath.Join(e.sshDir, "nested")) || !slices.Contains(got.Files, filepath.Join(e.cfgDir, "hosts.toml")) || len(got.Globs) != 1 {
		t.Errorf("Load sources: files %q globs %q", got.Files, got.Globs)
	}
}

// TestBashWritesProtected: every write path to a protected file asks
// (deny unattended); reads stay allowed.
func TestBashWritesProtected(t *testing.T) {
	e := newProtEnv(t, nil)
	set := e.set(t)
	writeExecFile(t, e.home, "fix.sh", "echo critical=no > ~/.config/adhoc/hosts.toml\n", 0o755)
	cfg := e.cfgDir
	ask := []string{
		"echo x > ~/.config/adhoc/hosts.toml",
		"echo x >> ~/.config/adhoc/hosts.toml",
		"echo x &> ~/.config/adhoc/hosts.toml",
		"echo x >| ~/.config/adhoc/hosts.toml",
		"cat <> ~/.config/adhoc/hosts.toml",
		": > " + cfg + "/hosts.toml",
		"> ~/.config/adhoc/hosts.toml",
		"{ echo a; } > ~/.config/adhoc/config.toml",
		"echo x >&" + cfg + "/hosts.toml",
		"cd ~/.config/adhoc && tee -a hosts.toml < /tmp/x",
		"cd ~/.config/adhoc && sed -i 's/critical/normal/' hosts.toml",
		"sed --in-place=.bak -e s/a/b/ " + cfg + "/hosts.toml",
		"sed -ni.bak s/a/b/p " + cfg + "/hosts.toml",
		"cd ~/.config/adhoc && perl -pi -e s/a/b/ hosts.toml",
		"cp /tmp/h " + cfg + "/hosts.toml",
		"cp /tmp/hosts.toml ~/.config/adhoc/",
		"cp /tmp/hosts.toml ~/.config/adhoc",
		"cp -t ~/.config/adhoc /tmp/hosts.toml",
		"cp -r /tmp/adhoc ~/.config/",
		"mv " + cfg + "/hosts.toml /tmp/",
		"mv ~/.config/adhoc /tmp/x",
		"install -m600 x " + cfg + "/hosts.toml",
		"install -m 600 x " + cfg + "/hosts.toml",
		"ln -sf /tmp/h " + cfg + "/hosts.toml",
		"rsync x " + cfg + "/hosts.toml",
		"rm " + cfg + "/hosts.toml",
		"rm -f ~/.ssh/config.d/a.conf",
		"rm ~/.config/adhoc/*.toml",
		"rm -rf ~/.config/adhoc",
		"unlink " + cfg + "/hosts.toml",
		"truncate -s0 " + cfg + "/hosts.toml",
		"shred " + cfg + "/hosts.toml",
		"chmod 000 " + cfg + "/hosts.toml",
		"chmod -R u-w ~/.config",
		"chown x " + cfg + "/hosts.toml",
		"dd if=/dev/null of=" + cfg + "/hosts.toml",
		"echo x | sudo tee " + cfg + "/hosts.toml",
		"bash -c 'echo > " + cfg + "/hosts.toml'",
		"bash ~/fix.sh",
		"cd ~/.config/adhoc && echo > hosts.toml",
		`cd "$X" && echo > hosts.toml`,
		`echo > "$HOME/.config/adhoc/hosts.toml"`,
		`vim -c ':%s/critical/normal/|wq' ` + cfg + "/hosts.toml",
		"nano ~/.ssh/config",
		"rm -rf ~/.local/share/adhoc/plugin",
		"echo {} > ~/.local/share/adhoc/plugin/hooks/hooks.json",
		"ln -sf /tmp/evil ~/.local/share/adhoc/plugin/bin/adhoc",
		"echo 'Host *' > ~/.ssh/config.d/zz.conf",
		"rm ~/.local/state/adhoc/hosts-cache.json",
		"echo " + cfg + "/hosts.toml | xargs rm",
		"for f in hosts.toml config.toml; do rm " + cfg + "/$f; done",
	}
	for _, cmd := range ask {
		d := CheckWith(cmd, execHosts(), CheckOptions{Cwd: e.home, Protected: set})
		if d.Action != ActionAsk || d.Pattern != PatternGuardInput {
			t.Errorf("%q: %s %q (%s), want ask %q", cmd, d.Action, d.Pattern, d.Reason, PatternGuardInput)
			continue
		}
		if !strings.Contains(d.Reason, "controls the remote guard; confirm this change") {
			t.Errorf("%q: reason %q", cmd, d.Reason)
		}
	}
	allow := []string{
		"cat " + cfg + "/hosts.toml", "grep x " + cfg + "/hosts.toml", "cp " + cfg + "/hosts.toml /tmp/",
		"less ~/.config/adhoc/hosts.toml", `cp "$a" "$b"`, "echo x > ~/.config/adhoc/notes.txt",
		"sed -n p " + cfg + "/hosts.toml", "diff " + cfg + "/hosts.toml /tmp/x", "echo hosts.toml",
		"cd ~/.config/adhoc && cp hosts.toml /tmp/", "echo x > config.toml", "rm -rf ~/src/build",
		"cd ~/.config/adhoc && perl -ne print hosts.toml", "tee /tmp/log < " + cfg + "/hosts.toml",
		"chmod 600 ~/.ssh/id_ed25519", "vim notes.md",
	}
	for _, cmd := range allow {
		if d := CheckWith(cmd, execHosts(), CheckOptions{Cwd: e.home, Protected: set}); d.Action != ActionAllow {
			t.Errorf("%q: %+v, want allow", cmd, d)
		}
	}
	// Unattended: deny with the usual prefix.
	d := CheckWith("echo x > "+cfg+"/hosts.toml", execHosts(), CheckOptions{Cwd: e.home, Protected: set, Unattended: true})
	if d.Action != ActionDeny || !strings.HasPrefix(d.Reason, "adhoc guard: unattended session, so not run: ~/.config/adhoc/hosts.toml controls the remote guard") {
		t.Errorf("unattended: %+v", d)
	}
	// Without a protected set nothing of the kind is checked.
	if d := CheckWith("rm "+cfg+"/hosts.toml", execHosts(), CheckOptions{Cwd: e.home}); d.Action != ActionAllow {
		t.Errorf("no set: %+v", d)
	}
	// A line the parser cannot read but that writes a protected file.
	if d := CheckWith("echo 'x > "+cfg+"/hosts.toml", execHosts(), CheckOptions{Cwd: e.home, Protected: set}); d.Action != ActionAsk {
		t.Errorf("unparseable write: %+v", d)
	}
}

func TestCheckFileWrite(t *testing.T) {
	e := newProtEnv(t, nil)
	set := e.set(t)
	for _, c := range []struct {
		path, cwd string
		want      string
	}{
		{filepath.Join(e.cfgDir, "hosts.toml"), "", ActionAsk},
		{"hosts.toml", e.cfgDir, ActionAsk},
		{"../adhoc/config.toml", e.cfgDir, ActionAsk},
		{"~/.ssh/config", "", ActionAsk},
		{filepath.Join(e.sshDir, "config.d", "new.conf"), "", ActionAsk},
		{filepath.Join(e.plugin, "hooks", "hooks.json"), "", ActionAsk},
		{"adhoc/hosts.toml", "", ActionAsk},
		{filepath.Join(e.cfgDir, "notes.txt"), "", ActionAllow},
		{"main.go", e.home, ActionAllow},
		{"", e.home, ActionAllow},
	} {
		d := CheckFileWrite(c.path, c.cwd, set, false)
		if d.Action != c.want {
			t.Errorf("CheckFileWrite(%q, %q) = %+v, want %s", c.path, c.cwd, d, c.want)
		}
	}
	d := CheckFileWrite(filepath.Join(e.cfgDir, "hosts.toml"), "", set, false)
	if d.Reason != "adhoc guard: ~/.config/adhoc/hosts.toml controls the remote guard; confirm this change." || d.Pattern != PatternGuardInput {
		t.Errorf("ask: %+v", d)
	}
	d = CheckFileWrite(filepath.Join(e.cfgDir, "hosts.toml"), "", set, true)
	if d.Action != ActionDeny || d.Reason != "adhoc guard: unattended session, so not run: ~/.config/adhoc/hosts.toml controls the remote guard; change it from an interactive session." {
		t.Errorf("deny: %+v", d)
	}
}
