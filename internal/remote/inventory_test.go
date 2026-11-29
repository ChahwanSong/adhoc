package remote

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// writeFile writes body to dir/name (creating parent directories) and
// returns the path.
func writeFile(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func hostMap(hosts []Host) map[string]Host {
	m := make(map[string]Host, len(hosts))
	for _, h := range hosts {
		m[h.Name] = h
	}
	return m
}

func names(hosts []Host) []string {
	out := make([]string, len(hosts))
	for i, h := range hosts {
		out[i] = h.Name
	}
	return out
}

func TestParseSSHConfigBasic(t *testing.T) {
	dir := t.TempDir()
	cfg := writeFile(t, dir, "ssh_config", strings.ReplaceAll(`# top comment
Host gpu1
    HostName 10.0.0.1
    User ops
    Port 2222
    IdentityFile ~/.ssh/id_gpu

Host=sw1
  HostName = sw1.lab.example
  User=admin # trailing comment

Host db1 db1-alias
  HostName %h.example.com

Host "quoted1"
  HostName "10.0.0.9"

# A later, broader block must not override values already obtained.
Host gpu*
  User root
  Port 22

Host *
  Port 2200
  User fallback
`, "\n", "\r\n")) // CRLF line endings must parse too

	hosts, err := LoadInventory(cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	got := hostMap(hosts)
	want := map[string]Host{
		"gpu1":      {Name: "gpu1", Address: "10.0.0.1", User: "ops", Port: 2222},
		"sw1":       {Name: "sw1", Address: "sw1.lab.example", User: "admin", Port: 2200},
		"db1":       {Name: "db1", Address: "db1.example.com", User: "fallback", Port: 2200},
		"db1-alias": {Name: "db1-alias", Address: "db1-alias.example.com", User: "fallback", Port: 2200},
		"quoted1":   {Name: "quoted1", Address: "10.0.0.9", User: "fallback", Port: 2200},
	}
	if len(got) != len(want) {
		t.Fatalf("hosts = %v, want %d hosts", names(hosts), len(want))
	}
	for name, w := range want {
		g, ok := got[name]
		if !ok {
			t.Errorf("missing host %q", name)
			continue
		}
		if g.Address != w.Address || g.User != w.User || g.Port != w.Port {
			t.Errorf("%s = {addr %q user %q port %d}, want {addr %q user %q port %d}",
				name, g.Address, g.User, g.Port, w.Address, w.User, w.Port)
		}
		if g.Group != GroupSSHConfig || g.Type != TypeLinux || g.Risk != RiskNormal || g.Source != SourceSSHConfig {
			t.Errorf("%s defaults = group %q type %q risk %q source %q", name, g.Group, g.Type, g.Risk, g.Source)
		}
		if g.Proxy != "" {
			t.Errorf("%s Proxy = %q, want direct", name, g.Proxy)
		}
	}
}

func TestParseSSHConfigDefaultsWhenUnset(t *testing.T) {
	cfg := writeFile(t, t.TempDir(), "ssh_config", "Host plain\n")
	hosts, err := LoadInventory(cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(hosts) != 1 {
		t.Fatalf("hosts = %v", names(hosts))
	}
	h := hosts[0]
	if h.Address != "plain" || h.Port != DefaultSSHPort || h.User != "" {
		t.Errorf("plain = %+v, want address=name, port 22, no user", h)
	}
}

func TestParseSSHConfigInclude(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	sshDir := filepath.Join(home, ".ssh")

	// Relative Includes resolve against ~/.ssh even from nested files,
	// like OpenSSH.
	writeFile(t, sshDir, "conf.d/10-storage.conf", `
Include conf.d/nested/*.conf
Host stor1 stor2
  User storage
`)
	writeFile(t, sshDir, "conf.d/nested/a.conf", `
Host deep1
  HostName 192.168.1.50
`)
	writeFile(t, sshDir, "conf.d/20-jump.conf", `
Host gpu-behind
  ProxyJump bastion
Host legacy
  ProxyCommand ssh -W %h:%p bastion
Host direct
  ProxyJump none
`)
	// A directory matched by the glob is skipped, not an error.
	if err := os.MkdirAll(filepath.Join(sshDir, "conf.d", "30-dir.conf"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, home, "extra_hosts", "Host tilde1\n  Port 2022\n")
	writeFile(t, sshDir, "inner.conf", "User inner-user\n")

	cfg := writeFile(t, sshDir, "config", `
Include conf.d/*.conf
Include ~/extra_hosts
Include does-not-exist/*.conf missing.conf

Host stor1
  HostName 10.1.0.1
  User later-user

# Settings inside an unevaluable Match block must not bleed into any host,
# and Host lines after it start fresh blocks.
Match host stor2 exec "true"
  User match-user
  Port 9999

Host conditional
  Include inner.conf
  Port 2300

Host bastion
  HostName bastion.example
`)

	inv, err := load(cfg, "", home)
	if err != nil {
		t.Fatal(err)
	}
	got := hostMap(inv.Hosts)
	wantNames := []string{"bastion", "conditional", "deep1", "direct", "gpu-behind", "legacy", "stor1", "stor2", "tilde1"}
	if gn := names(inv.Hosts); !reflect.DeepEqual(gn, wantNames) {
		t.Fatalf("hosts = %v, want %v", gn, wantNames)
	}
	checks := []struct {
		name, addr, user, proxy string
		port                    int
	}{
		{"stor1", "10.1.0.1", "storage", "", 22}, // first User (from include) wins
		{"stor2", "stor2", "storage", "", 22},    // Match block ignored
		{"deep1", "192.168.1.50", "", "", 22},
		{"gpu-behind", "gpu-behind", "", "bastion", 22},
		{"legacy", "legacy", "", "command", 22},
		{"direct", "direct", "", "", 22},
		{"tilde1", "tilde1", "", "", 2022},
		{"conditional", "conditional", "inner-user", "", 2300}, // Include inside Host is conditional on it
		{"bastion", "bastion.example", "", "", 22},
	}
	for _, c := range checks {
		h := got[c.name]
		if h.Address != c.addr || h.User != c.user || h.Proxy != c.proxy || h.Port != c.port {
			t.Errorf("%s = {addr %q user %q proxy %q port %d}, want {addr %q user %q proxy %q port %d}",
				c.name, h.Address, h.User, h.Proxy, h.Port, c.addr, c.user, c.proxy, c.port)
		}
	}
	// inner.conf's User must not apply outside "Host conditional".
	if got["bastion"].User == "inner-user" {
		t.Error("conditional Include leaked into another host")
	}
}

func TestParseSSHConfigIncludeCycle(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "a.conf", "Host a\nInclude "+filepath.Join(dir, "b.conf")+"\n")
	writeFile(t, dir, "b.conf", "Host b\nInclude "+filepath.Join(dir, "a.conf")+"\n")
	if _, err := LoadInventory(filepath.Join(dir, "a.conf"), ""); err == nil || !strings.Contains(err.Error(), "nested") {
		t.Fatalf("err = %v, want nested-Include error", err)
	}
}

func TestWildcardsExcluded(t *testing.T) {
	cfg := writeFile(t, t.TempDir(), "ssh_config", `
Host *
  ServerAliveInterval 30
Host *.lab gpu? !bad good
  User labuser
Host -oProxyCommand=evil "two words" ok;rm semi|pipe
  User x
Host Mixed.Case mixed.case
`)
	hosts, err := LoadInventory(cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := names(hosts), []string{"Mixed.Case", "good"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("hosts = %v, want %v (wildcards, negations, unsafe names and case-duplicates excluded)", got, want)
	}
	if u := hostMap(hosts)["good"].User; u != "labuser" {
		t.Errorf("good.User = %q, want labuser", u)
	}
}

func TestHostsTOMLMerge(t *testing.T) {
	dir := t.TempDir()
	cfg := writeFile(t, dir, "ssh_config", `
Host gpu1
  HostName 10.0.0.1
  User ops
Host stor1
  HostName 10.0.1.1
Host *.mgmt
  ProxyJump bastion
  User netops
`)
	toml := writeFile(t, dir, "hosts.toml", `
[groups.gpu]
description = "GPU nodes"
[groups.switch]
description = "ToR \u001b[31mswitches"

[[host]]
name = "GPU1"           # matches the ssh alias case-insensitively
group = "gpu"
tags = ["a100", "rack3", "a100"]
risk = "Critical"
notes = "primary\ttraining\u001b]0;pwn\u0007 box"

[[host]]
name = "sw1.mgmt"
group = "switch"
type = "switch"
vendor = "Arista"
port = 2222

[[host]]
name = "nas1"
address = "192.0.2.10"
user = "admin"

[[host]]
name = "stor1"
group = "storage"
address = "10.9.9.9"
`)
	inv, err := Load(cfg, toml)
	if err != nil {
		t.Fatal(err)
	}
	got := hostMap(inv.Hosts)
	if len(got) != 4 {
		t.Fatalf("hosts = %v", names(inv.Hosts))
	}

	gpu := got["gpu1"]
	if gpu.Source != SourceBoth || gpu.Group != "gpu" || gpu.Risk != RiskCritical || !gpu.IsCritical() {
		t.Errorf("gpu1 = %+v", gpu)
	}
	if gpu.Address != "10.0.0.1" || gpu.User != "ops" {
		t.Errorf("gpu1 lost ssh-config values: %+v", gpu)
	}
	if !reflect.DeepEqual(gpu.Tags, []string{"a100", "rack3"}) || !gpu.HasTag("rack3") {
		t.Errorf("gpu1 tags = %v (want deduplicated)", gpu.Tags)
	}
	if strings.ContainsAny(gpu.Notes, "\x1b\x07\t") {
		t.Errorf("gpu1 notes not sanitized: %q", gpu.Notes)
	}

	sw := got["sw1.mgmt"]
	if sw.Source != SourceHostsTOML || !sw.IsSwitch() || sw.Vendor != "arista" || sw.Port != 2222 {
		t.Errorf("sw1.mgmt = %+v", sw)
	}
	// A hosts.toml-only host still resolves through matching ssh blocks.
	if sw.Proxy != "bastion" || sw.User != "netops" {
		t.Errorf("sw1.mgmt ssh resolution = proxy %q user %q, want bastion/netops", sw.Proxy, sw.User)
	}

	nas := got["nas1"]
	if nas.Group != GroupDefault || nas.Type != TypeLinux || nas.Risk != RiskNormal ||
		nas.Address != "192.0.2.10" || nas.User != "admin" || nas.Port != DefaultSSHPort {
		t.Errorf("nas1 = %+v", nas)
	}

	stor := got["stor1"]
	if stor.Address != "10.9.9.9" || stor.Group != "storage" || stor.Source != SourceBoth {
		t.Errorf("stor1 = %+v (hosts.toml address should override)", stor)
	}

	// Sorted by group, then name.
	if gn, want := names(inv.Hosts), []string{"gpu1", "stor1", "sw1.mgmt", "nas1"}; !reflect.DeepEqual(gn, want) {
		t.Errorf("order = %v, want %v", gn, want)
	}

	wantGroups := []Group{
		{Name: "gpu", Description: "GPU nodes"},
		{Name: "storage"},
		{Name: "switch", Description: "ToR  [31mswitches"},
		{Name: GroupDefault},
	}
	if !reflect.DeepEqual(inv.Groups, wantGroups) {
		t.Errorf("groups = %#v\nwant %#v", inv.Groups, wantGroups)
	}
}

func TestHostsTOMLInvalid(t *testing.T) {
	cases := map[string]string{
		"bad toml":      `[[host]] name = `,
		"unknown key":   "[[host]]\nname = \"a\"\nrisks = \"critical\"\n",
		"risk typo":     "[[host]]\nname = \"a\"\nrisk = \"critcal\"\n",
		"bad type":      "[[host]]\nname = \"a\"\ntype = \"router\"\n",
		"no name":       "[[host]]\ngroup = \"g\"\n",
		"dash name":     "[[host]]\nname = \"-oProxyCommand=x\"\n",
		"wildcard name": "[[host]]\nname = \"gpu*\"\n",
		"duplicate":     "[[host]]\nname = \"a\"\n[[host]]\nname = \"A\"\n",
		"port":          "[[host]]\nname = \"a\"\nport = 70000\n",
		"address":       "[[host]]\nname = \"a\"\naddress = \"-x\"\n",
		"user":          "[[host]]\nname = \"a\"\nuser = \"a b\"\n",
		"tag":           "[[host]]\nname = \"a\"\ntags = [\"has space\"]\n",
		"group":         "[[host]]\nname = \"a\"\ngroup = \"g;rm\"\n",
		"group table":   "[groups.\"bad name\"]\ndescription = \"x\"\n",
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			path := writeFile(t, t.TempDir(), "hosts.toml", body)
			if _, err := LoadInventory("", path); err == nil {
				t.Fatal("want error")
			}
		})
	}
}

func TestLoadInventoryMissingFiles(t *testing.T) {
	dir := t.TempDir()
	hosts, err := LoadInventory(filepath.Join(dir, "nope"), filepath.Join(dir, "nope.toml"))
	if err != nil || len(hosts) != 0 {
		t.Fatalf("hosts = %v, err = %v; want empty, nil", hosts, err)
	}
	hosts, err = LoadInventory("", "")
	if err != nil || len(hosts) != 0 {
		t.Fatalf("empty paths: hosts = %v, err = %v", hosts, err)
	}
}

func TestSSHConfigUnsafeValuesDropped(t *testing.T) {
	cfg := writeFile(t, t.TempDir(), "ssh_config", `
Host weird
  HostName %d.example
  User "bad user"
  Port notaport
Host ctrl
  HostName -oProxyCommand=evil
`)
	got := hostMap(mustLoad(t, cfg, ""))
	if h := got["weird"]; h.Address != "weird" || h.User != "" || h.Port != DefaultSSHPort {
		t.Errorf("weird = %+v", h)
	}
	if h := got["ctrl"]; h.Address != "ctrl" {
		t.Errorf("ctrl address = %q, want fallback to alias", h.Address)
	}
}

func mustLoad(t *testing.T, sshCfg, hostsTOML string) []Host {
	t.Helper()
	hosts, err := LoadInventory(sshCfg, hostsTOML)
	if err != nil {
		t.Fatal(err)
	}
	return hosts
}

func TestSplitArgs(t *testing.T) {
	cases := map[string][]string{
		`a b  c`:         {"a", "b", "c"},
		`"two words" x`:  {"two words", "x"},
		`'single q' y`:   {"single q", "y"},
		`a # comment`:    {"a"},
		`a#b`:            {"a#b"},
		`esc\ aped`:      {"esc aped"},
		`"in \"quote\""`: {`in "quote"`},
		`"dangling`:      {"dangling"},
		"":               nil,
	}
	for in, want := range cases {
		if got := splitArgs(in); !reflect.DeepEqual(got, want) {
			t.Errorf("splitArgs(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestGlobMatch(t *testing.T) {
	cases := []struct {
		pat, s string
		want   bool
	}{
		{"*", "anything", true},
		{"gpu?", "gpu1", true},
		{"gpu?", "gpu10", false},
		{"*.lab", "x.lab", true},
		{"*.lab", "lab", false},
		{"a*b*c", "aXXbYYc", true},
		{"a*b*c", "aXXbYY", false},
		{"exact", "exact", true},
		{"[ab]", "a", false}, // brackets are literal in ssh patterns
	}
	for _, c := range cases {
		if got := globMatch(c.pat, c.s); got != c.want {
			t.Errorf("globMatch(%q, %q) = %v, want %v", c.pat, c.s, got, c.want)
		}
	}
	if matchPatternList("bad", []string{"*", "!bad"}) {
		t.Error("negated pattern must reject")
	}
	if !matchPatternList("good", []string{"*", "!bad"}) {
		t.Error("positive pattern should accept")
	}
}

func TestSanitizeText(t *testing.T) {
	in := "a\x1b[2Jb‮c\u0085d\x00e\xff"
	got := sanitizeText(in)
	if strings.ContainsAny(got, "\x1b‮\u0085\x00") || !strings.Contains(got, "�") {
		t.Errorf("sanitizeText(%q) = %q", in, got)
	}
	if got := sanitizeText("  한국어 메모  "); got != "한국어 메모" {
		t.Errorf("Korean text = %q", got)
	}
}
