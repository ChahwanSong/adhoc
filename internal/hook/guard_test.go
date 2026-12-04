package hook

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/paths"
	"github.com/ChahwanSong/adhoc/internal/remote"
)

// guardHostsTOML is a small inventory: a normal GPU node, a critical
// storage node and an Arista switch.
const guardHostsTOML = `
[groups.gpu]
description = "GPU nodes"

[[host]]
name = "gpu1"
address = "10.0.0.11"
group = "gpu"

[[host]]
name = "stor1"
address = "10.0.1.11"
group = "storage"
risk = "critical"

[[host]]
name = "leaf1"
address = "10.0.9.1"
group = "switch"
type = "switch"
vendor = "arista"
`

// guardEnv is an isolated adhoc home whose inventory comes only from
// hosts.toml (ADHOC_SSH_CONFIG=none: never the user's ~/.ssh/config).
type guardEnv struct {
	vars  map[string]string
	p     paths.Paths
	hosts string // hosts.toml path
}

func newGuardEnv(t *testing.T, hostsTOML string) *guardEnv {
	t.Helper()
	root := t.TempDir()
	hosts := filepath.Join(root, "hosts.toml")
	if err := os.WriteFile(hosts, []byte(hostsTOML), 0o600); err != nil {
		t.Fatal(err)
	}
	vars := map[string]string{
		"HOME":                   root,
		"ADHOC_HOME":             root,
		remote.EnvSSHConfig:      remote.SSHConfigNone,
		remote.EnvHosts:          hosts,
		EnvSID:                   "sid-guard",
		EnvPane:                  "%3",
		"CLAUDE_CODE_ENTRYPOINT": "cli",
	}
	p, err := paths.Resolve(envFunc(vars))
	if err != nil {
		t.Fatal(err)
	}
	return &guardEnv{vars: vars, p: p, hosts: hosts}
}

// bashPayload is a PreToolUse payload for the Bash tool, as Claude Code
// sends it (hooks reference, "PreToolUse input").
func bashPayload(tool, command string) string {
	b, _ := json.Marshal(map[string]any{
		"session_id":      "abc123",
		"transcript_path": "/tmp/t.jsonl",
		"cwd":             "/w",
		"permission_mode": "default",
		"hook_event_name": "PreToolUse",
		"tool_name":       tool,
		"tool_input":      map[string]any{"command": command, "description": "d"},
		"tool_use_id":     "toolu_01",
	})
	return string(b)
}

// guardDoc is the exact decision document Claude Code reads; decoding it
// with DisallowUnknownFields catches stray fields.
type guardDoc struct {
	HookSpecificOutput struct {
		HookEventName            string `json:"hookEventName"`
		PermissionDecision       string `json:"permissionDecision"`
		PermissionDecisionReason string `json:"permissionDecisionReason"`
	} `json:"hookSpecificOutput"`
}

// runGuardHook runs `adhoc hook PreToolUse guard` in-process and returns
// its stdout.
func runGuardHook(t *testing.T, vars map[string]string, payload string) string {
	t.Helper()
	var out bytes.Buffer
	if code := Run([]string{PreToolUse, GuardArg}, strings.NewReader(payload), &out, envFunc(vars)); code != 0 {
		t.Fatalf("exit %d", code)
	}
	return out.String()
}

func decodeGuard(t *testing.T, out string) guardDoc {
	t.Helper()
	var doc guardDoc
	dec := json.NewDecoder(strings.NewReader(out))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		t.Fatalf("stdout %q is not the decision JSON: %v", out, err)
	}
	if dec.More() {
		t.Fatalf("stdout %q holds more than one JSON value", out)
	}
	if !strings.HasSuffix(out, "}\n") || strings.Count(out, "\n") != 1 {
		t.Fatalf("stdout %q: want one JSON line", out)
	}
	return doc
}

// TestGuardHookOutputJSON: the guard hook prints the PreToolUse decision
// document exactly as the hooks reference specifies for ask and deny, and
// nothing at all when it has no objection (plan v0.7 Task 3).
func TestGuardHookOutputJSON(t *testing.T) {
	ge := newGuardEnv(t, guardHostsTOML)
	unattended := func(mod func(map[string]string)) map[string]string {
		v := maps(ge.vars)
		mod(v)
		return v
	}
	tests := []struct {
		name     string
		vars     map[string]string
		tool     string
		command  string
		decision string // "" = no output
		reason   []string
	}{
		{"dangerous remote", ge.vars, "Bash", `ssh gpu1 'sudo  rm   -rf /data'`, "ask", []string{"gpu1", "rm -rf"}},
		{"switch write", ge.vars, "Bash", `ssh leaf1 'copy running-config startup-config'`, "ask", []string{"leaf1"}},
		{"critical host write", ge.vars, "Bash", `ssh stor1 'touch /etc/x'`, "ask", []string{"stor1"}},
		{"critical host read", ge.vars, "Bash", `ssh stor1 uptime`, "", nil},
		{"safe remote", ge.vars, "Bash", `ssh gpu1 nvidia-smi`, "", nil},
		{"local rm", ge.vars, "Bash", `rm -rf ./build`, "", nil},
		{"local reboot text", ge.vars, "Bash", `grep reboot /var/log/syslog`, "", nil},
		{"monitor command", ge.vars, "Monitor", `ssh gpu1 reboot`, "ask", []string{"gpu1", "reboot"}},
		{"other tool", ge.vars, "Write", `ssh gpu1 reboot`, "", nil},
		{"empty command", ge.vars, "Bash", "   ", "", nil},
		{"no pane, no sid", unattended(func(v map[string]string) { delete(v, EnvPane); delete(v, EnvSID) }),
			"Bash", `ssh gpu1 reboot`, "deny", []string{"gpu1", "reboot"}},
		{"flow worker", unattended(func(v map[string]string) { v[EnvFlow] = "f1" }),
			"Bash", `ssh gpu1 'mkfs.ext4 /dev/sdb'`, "deny", []string{"gpu1", "mkfs"}},
		{"claude -p", unattended(func(v map[string]string) { v[EnvEntrypoint] = "sdk-cli" }),
			"Bash", `ssh stor1 'systemctl restart ceph-osd@1'`, "deny", []string{"stor1"}},
		{"unattended safe", unattended(func(v map[string]string) { v[EnvFlow] = "f1" }),
			"Bash", `ssh gpu1 uptime`, "", nil},
		// Flow workers: destructive local commands are denied too.
		{"flow local rm", unattended(func(v map[string]string) { v[EnvFlow] = "f1" }),
			"Bash", `rm -rf ~/src`, "deny", []string{"flow worker", "rm outside the working directory"}},
		{"flow git reset", unattended(func(v map[string]string) { v[EnvFlow] = "f1" }),
			"Bash", `git reset --hard HEAD~1`, "deny", []string{"git reset --hard"}},
		{"flow local build", unattended(func(v map[string]string) { v[EnvFlow] = "f1" }),
			"Bash", `rm -rf ./build && go test ./...`, "", nil},
		{"unattended non-flow local rm", unattended(func(v map[string]string) { delete(v, EnvPane); delete(v, EnvSID) }),
			"Bash", `rm -rf ~/src`, "", nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out := runGuardHook(t, tc.vars, bashPayload(tc.tool, tc.command))
			if tc.decision == "" {
				if out != "" {
					t.Fatalf("stdout %q, want nothing (allow leaves the decision to Claude Code)", out)
				}
				return
			}
			doc := decodeGuard(t, out)
			h := doc.HookSpecificOutput
			if h.HookEventName != "PreToolUse" || h.PermissionDecision != tc.decision {
				t.Fatalf("decision %+v, want %s", h, tc.decision)
			}
			for _, s := range tc.reason {
				if !strings.Contains(h.PermissionDecisionReason, s) {
					t.Errorf("reason %q lacks %q", h.PermissionDecisionReason, s)
				}
			}
			if strings.ContainsFunc(h.PermissionDecisionReason, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
				t.Errorf("reason has control characters: %q", h.PermissionDecisionReason)
			}
		})
	}

	// The guard never talks to the daemon: the async status hook reports
	// PreToolUse. It spools only its asks (GuardAsk, v0.11).
	for _, ev := range spooled(t, ge.p.SpoolFile) {
		if ev.Event != GuardAsk {
			t.Errorf("guard hook spooled %+v", ev)
		}
	}
}

func maps(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// TestGuardHookMalformedInput: bad payloads never fail the hook; one that
// cannot be read but mentions a remote tool asks (fail closed), the rest
// print nothing.
func TestGuardHookMalformedInput(t *testing.T) {
	ge := newGuardEnv(t, guardHostsTOML)
	for _, in := range []string{
		"",
		"not json",
		`{"tool_name":"Bash","tool_input":{"command":42}}`,
		`{"hook_event_name":"PostToolUse","tool_name":"Bash","tool_input":{"command":"ssh gpu1 reboot"}}`,
		`[1,2,3]`,
	} {
		if out := runGuardHook(t, ge.vars, in); out != "" {
			t.Errorf("input %q: stdout %q", in, out)
		}
	}
	for _, in := range []string{
		`{"tool_name":"Bash","tool_input":"ssh gpu1 reboot"}`,
		`{"tool_name":"Bash","tool_input":{"command":["ssh","stor1","rm -rf /"]}}`,
		`{"tool_name":"Bash","tool_input":{"command":"ssh stor1 rm -rf /data`, // truncated
	} {
		if doc := decodeGuard(t, runGuardHook(t, ge.vars, in)); doc.HookSpecificOutput.PermissionDecision != "ask" {
			t.Errorf("input %q: %+v, want ask", in, doc)
		}
	}
	// Without HOME the guard still checks, with an empty inventory.
	var out bytes.Buffer
	Run([]string{PreToolUse, GuardArg}, strings.NewReader(bashPayload("Bash", "ssh x 'rm -rf /'")), &out,
		envFunc(map[string]string{EnvPane: "%1"}))
	if doc := decodeGuard(t, out.String()); doc.HookSpecificOutput.PermissionDecision != "ask" {
		t.Errorf("no paths: %+v", doc)
	}
	// A huge payload is read (and the rest drained) without output.
	big := `{"tool_name":"Bash","tool_input":{"command":"echo ` + strings.Repeat("a", maxStdin) + `"}}`
	if out := runGuardHook(t, ge.vars, big); out != "" {
		t.Errorf("huge payload: stdout %q", out[:min(len(out), 200)])
	}
}

func TestUnattended(t *testing.T) {
	for _, tc := range []struct {
		vars map[string]string
		want bool
	}{
		{map[string]string{EnvPane: "%1", EnvSID: "s"}, false},
		{map[string]string{EnvPane: "%1"}, false},
		{map[string]string{EnvSID: "s"}, false},
		{map[string]string{EnvPane: "%1", EnvSID: "s", EnvEntrypoint: "cli"}, false},
		{map[string]string{}, true},
		{map[string]string{EnvPane: "%1", EnvSID: "s", EnvFlow: "nightly"}, true},
		{map[string]string{EnvPane: "%1", EnvSID: "s", EnvEntrypoint: "sdk-cli"}, true},
		{map[string]string{EnvPane: "%1", EnvSID: "s", EnvEntrypoint: "sdk-ts"}, true},
	} {
		if got := Unattended(envFunc(tc.vars)); got != tc.want {
			t.Errorf("Unattended(%v) = %v, want %v", tc.vars, got, tc.want)
		}
	}
}

func TestWriteGuardDecision(t *testing.T) {
	var b bytes.Buffer
	WriteGuardDecision(&b, remote.Decision{Action: remote.ActionAllow, Reason: "x"})
	WriteGuardDecision(&b, remote.Decision{})
	if b.Len() != 0 {
		t.Fatalf("allow printed %q", b.String())
	}
	WriteGuardDecision(&b, remote.Decision{Action: remote.ActionDeny, Pattern: "reboot"})
	doc := decodeGuard(t, b.String())
	if doc.HookSpecificOutput.PermissionDecision != "deny" || !strings.Contains(doc.HookSpecificOutput.PermissionDecisionReason, "reboot") {
		t.Errorf("deny without reason: %+v", doc)
	}
}

// TestGuardHookCache: without a cache the guard loads the inventory from
// its sources and writes <StateDir>/hosts-cache.json; an edit of
// hosts.toml makes the cache stale and is seen on the next run; a broken
// hosts.toml keeps the last good inventory (so a critical host never
// silently becomes normal); the [guard] config is read on every run.
func TestGuardHookCache(t *testing.T) {
	ge := newGuardEnv(t, guardHostsTOML)
	cachePath := remote.HostsCacheFile(ge.p.StateDir)
	if out := runGuardHook(t, ge.vars, bashPayload("Bash", "ssh gpu1 'touch /x'")); out != "" {
		t.Fatalf("normal host write asked: %q", out)
	}
	if c := mustCache(t, cachePath); len(c.Hosts) != 3 {
		t.Errorf("cache = %+v, want 3 hosts", c)
	}
	if fi, err := os.Stat(cachePath); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("cache mode %v (%v), want 0600", fi.Mode(), err)
	}

	// Mark gpu1 critical: hosts.toml is newer than the cache.
	edited := strings.Replace(guardHostsTOML, `group = "gpu"`, "group = \"gpu\"\nrisk = \"critical\"", 1)
	writeLater(t, ge.hosts, edited, mustCache(t, cachePath).Written)
	out := runGuardHook(t, ge.vars, bashPayload("Bash", "ssh gpu1 'touch /x'"))
	if doc := decodeGuard(t, out); doc.HookSpecificOutput.PermissionDecision != "ask" {
		t.Fatalf("after marking gpu1 critical: %+v", doc)
	}
	good := mustCache(t, cachePath)
	if i := slices.IndexFunc(good.Hosts, func(h remote.Host) bool { return h.Name == "gpu1" }); i < 0 || !good.Hosts[i].IsCritical() {
		t.Errorf("rewritten cache: %+v", good.Hosts)
	}

	// A typo breaks hosts.toml: the last good inventory stays in force
	// and the cache is not overwritten.
	writeLater(t, ge.hosts, edited+"\nrisk = \"critcal\"\n", good.Written)
	out = runGuardHook(t, ge.vars, bashPayload("Bash", "ssh gpu1 'touch /x'"))
	if doc := decodeGuard(t, out); doc.HookSpecificOutput.PermissionDecision != "ask" {
		t.Fatalf("broken hosts.toml dropped the critical host: %+v", doc)
	}
	if c := mustCache(t, cachePath); !c.Written.Equal(good.Written) {
		t.Error("cache rewritten from a failed load")
	}

	// [guard] disable applies at once (config read on every run).
	if out := runGuardHook(t, ge.vars, bashPayload("Bash", "ssh leaf1 reload")); out == "" {
		t.Fatal("switch reload did not ask")
	}
	if err := os.MkdirAll(filepath.Dir(ge.p.ConfigFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ge.p.ConfigFile, []byte("[guard]\ndisable = [\"reload\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := runGuardHook(t, ge.vars, bashPayload("Bash", "ssh leaf1 reload")); out != "" {
		t.Errorf("disabled pattern still asks: %q", out)
	}
}

// writeLater writes content to path with a modification time after t, as
// an edit made after the cache was written would have.
func writeLater(t *testing.T, path, content string, after time.Time) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	mt := after.Add(time.Second)
	if err := os.Chtimes(path, mt, mt); err != nil {
		t.Fatal(err)
	}
}

func mustCache(t *testing.T, path string) remote.HostsCache {
	t.Helper()
	c, err := remote.ReadHostsCache(path)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// TestGuardHookUsesFreshCache: a fresh daemon-written cache is used as is
// (db9 exists only there); an expired one is rebuilt from the sources.
func TestGuardHookUsesFreshCache(t *testing.T) {
	ge := newGuardEnv(t, guardHostsTOML)
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(ge.hosts, old, old); err != nil {
		t.Fatal(err)
	}
	cachePath := remote.HostsCacheFile(ge.p.StateDir)
	hosts := []remote.Host{{Name: "db9", Address: "10.9.9.9", Port: 22, Group: "db", Type: remote.TypeLinux, Risk: remote.RiskCritical}}
	if err := remote.WriteHostsCache(cachePath, hosts); err != nil {
		t.Fatal(err)
	}
	out := runGuardHook(t, ge.vars, bashPayload("Bash", "ssh db9 'touch /x'"))
	if doc := decodeGuard(t, out); !strings.Contains(doc.HookSpecificOutput.PermissionDecisionReason, "db9") {
		t.Fatalf("fresh cache ignored: %+v", doc)
	}
	if c := mustCache(t, cachePath); len(c.Hosts) != 1 {
		t.Errorf("fresh cache rewritten: %+v", c)
	}

	now := time.Now()
	if !cacheFresh(now, now, ge.hosts) {
		t.Error("cacheFresh: new cache with an old source is stale")
	}
	if cacheFresh(now.Add(-2*guardCacheTTL), now, ge.hosts) {
		t.Error("cacheFresh: expired cache is fresh")
	}
	if cacheFresh(now.Add(time.Hour), now) {
		t.Error("cacheFresh: cache from the future is fresh")
	}
	if cacheFresh(old.Add(-time.Second), old.Add(time.Second), ge.hosts) {
		t.Error("cacheFresh: cache older than its source is fresh")
	}

	// Expired: rebuilt from hosts.toml, where db9 does not exist.
	if out := runGuardHookAt(t, ge.vars, bashPayload("Bash", "ssh db9 'touch /x'"), now.Add(2*guardCacheTTL)); out != "" {
		t.Fatalf("expired cache used: %q", out)
	}
	if got := mustCache(t, cachePath); len(got.Hosts) != 3 {
		t.Errorf("rebuilt cache has %d hosts, want 3", len(got.Hosts))
	}
}

// runGuardHookAt runs the guard as if the clock read now.
func runGuardHookAt(t *testing.T, vars map[string]string, payload string, now time.Time) string {
	t.Helper()
	var out bytes.Buffer
	runGuard([]byte(payload), &out, envFunc(vars), now)
	return out.String()
}

// bigInventory writes a hosts.toml of n hosts (every tenth critical).
func bigInventory(n int) string {
	var b strings.Builder
	for i := range n {
		risk := "normal"
		if i%10 == 0 {
			risk = "critical"
		}
		fmt.Fprintf(&b, "[[host]]\nname = \"node%03d\"\naddress = \"10.1.%d.%d\"\ngroup = \"g%d\"\nrisk = %q\n\n", i, i/250, i%250+1, i%8, risk)
	}
	return b.String()
}

// TestGuardHookLatency: `adhoc hook PreToolUse guard` (the real binary)
// with a 300-host inventory stays under the sync-hook budget, p95 < 20 ms,
// on both a dangerous and a harmless command.
func TestGuardHookLatency(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the adhoc binary")
	}
	if la := loadAvg(); la > 4.0 {
		t.Skipf("machine too loaded for a latency test (loadavg %.2f > 4.0)", la)
	}
	bin := buildAdhoc(t, t.TempDir())
	ge := newGuardEnv(t, bigInventory(300))
	var env []string
	for k, v := range ge.vars {
		env = append(env, k+"="+v)
	}
	env = append(env, "PATH=/usr/bin:/bin")
	payloads := []struct {
		payload string
		ask     bool
	}{
		{bashPayload("Bash", `ssh node042 'sudo rm -rf /data/scratch'`), true},
		{bashPayload("Bash", `for h in node001 node002 node003; do ssh $h 'nvidia-smi --query-gpu=name --format=csv'; done`), false},
		{bashPayload("Bash", `go test ./... && git status`), false},
	}
	run := func(i int) (time.Duration, error) {
		pl := payloads[i%len(payloads)]
		cmd := exec.Command(bin, "hook", PreToolUse, GuardArg)
		cmd.Env = env
		cmd.Stdin = strings.NewReader(pl.payload)
		var out bytes.Buffer
		cmd.Stdout = &out
		start := time.Now()
		err := cmd.Run()
		el := time.Since(start)
		if err == nil && (out.Len() > 0) != pl.ask {
			err = fmt.Errorf("payload %d: stdout %q", i%len(payloads), out.String())
		}
		return el, err
	}
	// The first run builds the cache; warm the page cache too.
	for i := range len(payloads) {
		if _, err := run(i); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(remote.HostsCacheFile(ge.p.StateDir)); err != nil {
		t.Fatalf("no hosts cache after the first run: %v", err)
	}
	const runs = 60
	times := make([]time.Duration, 0, runs)
	for i := range runs {
		el, err := run(i)
		if err != nil {
			t.Fatal(err)
		}
		times = append(times, el)
	}
	slices.Sort(times)
	p95 := times[(runs*95+99)/100-1]
	t.Logf("adhoc hook PreToolUse guard (300 hosts): min %v  p50 %v  p95 %v  max %v", times[0], times[runs/2], p95, times[runs-1])
	if p95 >= 20*time.Millisecond {
		if la := loadAvg(); la > 4.0 {
			t.Skipf("p95 %v but machine became loaded (loadavg %.2f)", p95, la)
		}
		t.Errorf("p95 wall time %v, want < 20ms", p95)
	}

	// Cold path (no cache: parse hosts.toml and config, write the cache)
	// is measured for information; it runs once per change.
	cold := make([]time.Duration, 0, 10)
	for i := range 10 {
		if err := os.Remove(remote.HostsCacheFile(ge.p.StateDir)); err != nil {
			t.Fatal(err)
		}
		el, err := run(i)
		if err != nil {
			t.Fatal(err)
		}
		cold = append(cold, el)
	}
	slices.Sort(cold)
	t.Logf("cold (cache rebuilt): min %v  p50 %v  max %v", cold[0], cold[len(cold)/2], cold[len(cold)-1])
	if cold[len(cold)/2] >= 50*time.Millisecond {
		t.Errorf("cold guard p50 %v, want < 50ms", cold[len(cold)/2])
	}
}
