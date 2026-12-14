package remote

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestHostsCacheRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := HostsCacheFile(filepath.Join(dir, "state"))
	if _, err := ReadHostsCache(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing cache: %v", err)
	}
	hosts := []Host{
		{Name: "gpu1", Address: "10.0.0.1", Port: 22, Group: "gpu", Type: TypeLinux, Risk: RiskCritical, Tags: []string{"a"}, Source: SourceHostsTOML},
		{Name: "sw1", Address: "sw1", Port: 22, Group: "switch", Type: TypeSwitch, Vendor: "arista", Risk: RiskNormal, Source: SourceBoth},
	}
	if err := WriteHostsCache(path, hosts); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("cache mode %v, %v", st.Mode(), err)
	}
	c, err := ReadHostsCache(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Hosts) != 2 || c.Hosts[0].Risk != RiskCritical || c.Hosts[1].Vendor != "arista" || c.Written.IsZero() {
		t.Errorf("read back %+v", c)
	}
	// Replacing leaves no temp files behind.
	if err := WriteHostsCache(path, nil); err != nil {
		t.Fatal(err)
	}
	if c, err := ReadHostsCache(path); err != nil || len(c.Hosts) != 0 || c.Hosts == nil {
		t.Errorf("empty cache: %+v, %v", c, err)
	}
	ents, _ := os.ReadDir(filepath.Dir(path))
	if len(ents) != 1 {
		t.Errorf("state dir holds %d entries", len(ents))
	}

	// Another version, garbage and a directory are refused.
	for name, data := range map[string]string{
		"v2":      `{"version":2,"hosts":[]}`,
		"garbage": `{"version":`,
	} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadHostsCache(p); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if _, err := ReadHostsCache(dir); err == nil {
		t.Error("a directory was accepted")
	}
}

func TestInteractiveArgs(t *testing.T) {
	dir := "/run/user/1000/adhoc"
	toml := Host{Name: "gpu1", Address: "10.0.0.5", User: "ops", Port: 2222, Source: SourceHostsTOML,
		explicit: connFields{Address: "10.0.0.5", User: "ops", Port: 2222}}
	got := InteractiveArgs(toml, ExecOpts{SSHConfig: "/tmp/cfg", ControlDir: dir})
	want := []string{"-F", "/tmp/cfg",
		"-o", "ControlMaster=auto", "-o", "ControlPath=" + dir + "/ssh-%C", "-o", "ControlPersist=10m",
		"-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=3",
		"-o", "HostName=10.0.0.5", "-l", "ops", "-p", "2222", "--", "gpu1"}
	if !slices.Equal(got, want) {
		t.Errorf("hosts.toml host:\n got %q\nwant %q", got, want)
	}
	for _, a := range got {
		if strings.Contains(a, "BatchMode") || a == "-T" || a == "-tt" {
			t.Errorf("interactive args carry %q", a)
		}
	}
	// ssh-config hosts are left to ssh (ProxyJump, Match): alias only.
	cfg := Host{Name: "bastion-gpu", Address: "10.9.9.9", User: "x", Port: 22, Source: SourceSSHConfig, Proxy: "bastion"}
	got = InteractiveArgs(cfg, ExecOpts{})
	// No ConnectTimeout: the user's own applies (password/OTP bastions).
	if !slices.Equal(got, []string{"--", "bastion-gpu"}) {
		t.Errorf("ssh-config host: %q", got)
	}
	// The same ControlPath as exec, so exec reuses the window's master.
	ex, _ := ExecArgs(toml, "uptime", ExecOpts{ControlDir: dir})
	if !slices.Contains(ex, "ControlPath="+dir+"/ssh-%C") {
		t.Errorf("exec args %q lack the shared ControlPath", ex)
	}
}

func TestSSHConfigFlag(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "ssh_config")
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if got := SSHConfigFlag(env(nil), "/home/u/.ssh/config"); got != "" {
		t.Errorf("default config: %q", got)
	}
	if got := SSHConfigFlag(env(map[string]string{"ADHOC_HOME": dir}), cfg); got != os.DevNull {
		t.Errorf("isolated, missing config: %q", got)
	}
	if err := os.WriteFile(cfg, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := SSHConfigFlag(env(map[string]string{EnvSSHConfig: cfg}), cfg); got != cfg {
		t.Errorf("override: %q", got)
	}
	if got := SSHConfigFlag(env(map[string]string{EnvSSHConfig: SSHConfigNone}), ""); got != os.DevNull {
		t.Errorf("none: %q", got)
	}
}

func TestFindHost(t *testing.T) {
	inv := []Host{{Name: "GPU1", Group: "gpu", Source: SourceHostsTOML}}
	if h, ok := FindHost(inv, "gpu1"); !ok || h.Name != "GPU1" || h.Group != "gpu" {
		t.Errorf("case-insensitive lookup: %+v %v", h, ok)
	}
	if h, ok := FindHost(inv, "other.example"); !ok || h.Source != SourceCommandLine || h.Type != TypeLinux {
		t.Errorf("unknown valid alias: %+v %v", h, ok)
	}
	for _, bad := range []string{"", "-oProxyCommand=x", "a b", "x;y"} {
		if _, ok := FindHost(inv, bad); ok {
			t.Errorf("FindHost(%q) accepted", bad)
		}
	}
}

// The daemon's write removes the temp files that killed writers left
// behind, and nothing else.
func TestInventoryCacheSweepsTemps(t *testing.T) {
	dir := t.TempDir()
	path := HostsCacheFile(dir)
	old := time.Now().Add(-2 * hostsCacheTempAge)
	for name, at := range map[string]time.Time{
		".hosts-cache-111": old, ".hosts-cache-222": time.Now(), "hosts-cache.json.bak": old, "adhoc.db": old,
	} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
	}
	inv := Inventory{Hosts: []Host{{Name: "gpu1", Port: 22}}, Files: []string{"/a"}, Globs: []string{"/b/*"}}
	if err := WriteInventoryCache(path, inv, time.Now()); err != nil {
		t.Fatal(err)
	}
	var got []string
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		got = append(got, e.Name())
	}
	if want := []string{".hosts-cache-222", "adhoc.db", "hosts-cache.json", "hosts-cache.json.bak"}; !slices.Equal(got, want) {
		t.Errorf("state dir: %v, want %v", got, want)
	}
}
