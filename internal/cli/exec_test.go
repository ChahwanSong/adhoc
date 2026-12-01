package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeSSHScript stands in for ssh on PATH: it records its arguments in
// <dir>/argv-<dest> and answers by destination prefix. It never touches
// the network.
const fakeSSHScript = `#!/bin/sh
all="$*"
while [ $# -gt 0 ]; do
  if [ "$1" = "--" ]; then shift; break; fi
  shift
done
dest=$1; shift
printf '%s\n' "$all" > "@DIR@/argv-$dest"
case $dest in
ok*) printf 'up 3 days\n\033[31mred\033[0m\n'; exit 0 ;;
exit*) echo out; echo err >&2; exit 4 ;;
sw*) cat >/dev/null; echo "$dest#% Invalid input (at token 0: uptime)"; exit 0 ;;
auth*) echo "u@$dest: Permission denied (publickey)." >&2; exit 255 ;;
*) echo "ssh: Could not resolve hostname $dest: Name or service not known" >&2; exit 255 ;;
esac
`

type execApp struct {
	*app
	out, errb *bytes.Buffer
	vars      map[string]string
	rec       string // fake ssh record directory
	sshConfig string
}

// newExecApp returns an app isolated under a short ADHOC_HOME (so the
// ControlMaster directory fits a unix socket path), with an inventory of
// ok1/exit1/auth1 in group "lab" and the fake ssh first on PATH.
func newExecApp(t *testing.T) *execApp {
	t.Helper()
	root, err := os.MkdirTemp("/tmp", "adhoc-x")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	rec := filepath.Join(root, "rec")
	bin := filepath.Join(root, "bin")
	for _, d := range []string{rec, bin} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	script := strings.ReplaceAll(fakeSSHScript, "@DIR@", rec)
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	sshConfig := filepath.Join(root, "ssh_config")
	if err := os.WriteFile(sshConfig, []byte("Host ok1 exit1 auth1\n  User tester\nHost *\n  ConnectTimeout 3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hostsTOML := filepath.Join(root, "hosts.toml")
	toml := `[[host]]
name = "ok1"
group = "lab"
tags = ["a100"]
[[host]]
name = "exit1"
group = "lab"
[[host]]
name = "auth1"
group = "lab"
[[host]]
name = "sw1"
group = "net"
type = "switch"
vendor = "arista"
`
	if err := os.WriteFile(hostsTOML, []byte(toml), 0o600); err != nil {
		t.Fatal(err)
	}
	vars := map[string]string{
		"HOME":             filepath.Join(root, "home"),
		"ADHOC_HOME":       filepath.Join(root, "h"),
		"ADHOC_SSH_CONFIG": sshConfig,
		"ADHOC_HOSTS":      hostsTOML,
	}
	ea := &execApp{out: &bytes.Buffer{}, errb: &bytes.Buffer{}, vars: vars, rec: rec, sshConfig: sshConfig}
	ea.app = &app{
		version: "v9.9.9",
		stdin:   strings.NewReader(""),
		stdout:  ea.out,
		stderr:  ea.errb,
		getenv:  func(k string) string { return vars[k] },
		environ: func() []string { return nil },
	}
	return ea
}

func (ea *execApp) exec(args ...string) int {
	ea.out.Reset()
	ea.errb.Reset()
	return ea.exitCode(args, ea.run(args))
}

func (ea *execApp) argv(t *testing.T, dest string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(ea.rec, "argv-"+dest))
	if err != nil {
		t.Fatalf("ssh not run for %s: %v", dest, err)
	}
	return strings.TrimSpace(string(b))
}

func TestExecCLIUsage(t *testing.T) {
	ea := newExecApp(t)
	cases := [][]string{
		{"exec", "-g", "lab"},                                    // no command
		{"exec", "-g", "lab", "--"},                              // empty command
		{"exec", "-g", "lab", "uptime"},                          // command without --
		{"exec", "--", "uptime"},                                 // no hosts
		{"exec", "-g", "nope", "--", "uptime"},                   // unknown group
		{"exec", "-H", "-oProxyCommand=x", "--", "uptime"},       // option-like host
		{"exec", "-g", "lab", "--parallel", "0", "--", "x"},      // bad parallel
		{"exec", "-g", "lab", "--max-output", "lots", "--", "x"}, // bad size
		{"exec", "-g", "lab", "--max-output", "1g", "--", "x"},
		{"exec", "-g", "lab", "--timeout", "0s", "--", "x"},
		{"exec", "-g", "lab", "--connect-timeout", "10ms", "--", "x"},
	}
	for _, args := range cases {
		if code := ea.exec(args...); code != 2 {
			t.Errorf("%q: exit %d, want 2 (stderr %q)", args, code, ea.errb.String())
		}
	}
	if entries, _ := os.ReadDir(ea.rec); len(entries) != 0 {
		t.Errorf("usage errors must not run ssh: %v", entries)
	}
	// A host list before -- is pointed at -H (field demo remote I4).
	if code := ea.exec("exec", "ok1,exit1", "--", "uptime"); code != 2 || !strings.Contains(ea.errb.String(), "adhoc exec -H ok1,exit1 -- uptime") {
		t.Errorf("positional hosts: exit %d, stderr %q", code, ea.errb.String())
	}
}

// TestExecNoTerminalWarns: without a terminal exec runs a command the
// guard questions (nobody to ask), but says so on stderr; --yes and a
// read-only command print nothing (field demo remote I1).
func TestExecNoTerminalWarns(t *testing.T) {
	ea := newExecApp(t)
	if code := ea.exec("exec", "-H", "ok1", "--", "reboot"); code != 0 || !strings.Contains(ea.errb.String(), "no terminal to confirm on, running anyway") ||
		!strings.Contains(ea.errb.String(), "reboot") {
		t.Errorf("reboot: exit %d, stderr %q", code, ea.errb.String())
	}
	for _, args := range [][]string{{"exec", "-H", "ok1", "--yes", "--", "reboot"}, {"exec", "-H", "ok1", "--", "uptime"}} {
		if ea.exec(args...); strings.Contains(ea.errb.String(), "no terminal") {
			t.Errorf("%q warned: %q", args, ea.errb.String())
		}
	}
}

func TestExecCLIHuman(t *testing.T) {
	ea := newExecApp(t)
	code := ea.exec("exec", "-g", "lab", "--", "uptime", "-p")
	if code != 1 {
		t.Fatalf("exit %d, want 1 (a host failed); stderr %q", code, ea.errb.String())
	}
	out := ea.out.String()
	if strings.Contains(out, "\x1b") {
		t.Errorf("remote escape sequences reached the terminal: %q", out)
	}
	for _, want := range []string{
		"✓ ok1  ok  ", "\n    up 3 days\n    red\n",
		"✗ exit1  exit 4  ", "\n    out\n  │ err\n",
		"✗ auth1  auth  ", "    u@auth1: Permission denied (publickey).\n", "    → exec never prompts",
		"HOST   STATUS  EXIT  TIME", "3 hosts · 1 ok · 2 failed",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	// Summary rows follow the selection order (group, then name).
	summary := out[strings.Index(out, "HOST   STATUS"):]
	if a, e, o := strings.Index(summary, "\nauth1"), strings.Index(summary, "\nexit1"), strings.Index(summary, "\nok1"); !(a < e && e < o) {
		t.Errorf("summary order:\n%s", summary)
	}

	argv := ea.argv(t, "ok1")
	runDir := filepath.Join(ea.vars["ADHOC_HOME"], "run")
	for _, want := range []string{
		"-F " + ea.sshConfig, "-o BatchMode=yes", "-o ConnectTimeout=5",
		"-o ControlMaster=no", "-o ControlPath=" + runDir + "/ssh-%C",
		"-T -- ok1 uptime -p",
	} {
		if !strings.Contains(argv, want) {
			t.Errorf("ssh argv lacks %q: %s", want, argv)
		}
	}
	if fi, err := os.Stat(runDir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("control dir: %v %v", fi, err)
	}
}

func TestExecCLIJSON(t *testing.T) {
	ea := newExecApp(t)
	if code := ea.exec("exec", "--json", "-H", "ok1,exit1", "--timeout", "10s", "--parallel", "2", "--max-output", "4k", "--", "uptime"); code != 1 {
		t.Fatalf("exit %d; stderr %q", code, ea.errb.String())
	}
	var rep struct {
		Command string `json:"command"`
		Total   int    `json:"total"`
		OK      int    `json:"ok"`
		Failed  int    `json:"failed"`
		Results []struct {
			Host     string `json:"host"`
			ErrClass string `json:"err_class"`
			ExitCode int    `json:"exit_code"`
			Stdout   string `json:"stdout"`
			Stderr   string `json:"stderr"`
		} `json:"results"`
	}
	if err := json.Unmarshal(ea.out.Bytes(), &rep); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, ea.out.String())
	}
	if rep.Command != "uptime" || rep.Total != 2 || rep.OK != 1 || rep.Failed != 1 || len(rep.Results) != 2 {
		t.Fatalf("report = %+v", rep)
	}
	ok, ex := rep.Results[1], rep.Results[0] // inventory order: exit1, ok1
	if ok.Host != "ok1" || ok.ErrClass != "ok" || ok.Stdout != "up 3 days\nred\n" {
		t.Errorf("ok1 = %+v", ok)
	}
	if ex.Host != "exit1" || ex.ErrClass != "exit" || ex.ExitCode != 4 || ex.Stderr != "err\n" {
		t.Errorf("exit1 = %+v", ex)
	}
	if ea.errb.Len() != 0 {
		t.Errorf("--json printed to stderr: %q", ea.errb.String())
	}

	if code := ea.exec("exec", "--json", "-t", "a100", "--", "true"); code != 0 {
		t.Errorf("all ok: exit %d (%s)", code, ea.out.String())
	}
}

func TestExecCLIHostNotInInventory(t *testing.T) {
	ea := newExecApp(t)
	if code := ea.exec("exec", "-H", "ok-wild7", "--", "true"); code != 0 {
		t.Fatalf("exit %d: %s %s", code, ea.out.String(), ea.errb.String())
	}
	if !strings.Contains(ea.errb.String(), "ok-wild7 is not in the inventory") {
		t.Errorf("stderr = %q", ea.errb.String())
	}
}

func TestExecCLISSHConfigIsolation(t *testing.T) {
	ea := newExecApp(t)
	// No ssh config at all: ssh must not fall back to ~/.ssh/config.
	ea.vars["ADHOC_SSH_CONFIG"] = "none"
	ea.vars["ADHOC_HOSTS"] = ""
	if code := ea.exec("exec", "-H", "ok1", "--", "true"); code != 0 {
		t.Fatalf("exit %d: %s", code, ea.errb.String())
	}
	if argv := ea.argv(t, "ok1"); !strings.Contains(argv, "-F /dev/null") {
		t.Errorf("argv = %s", argv)
	}
	// The user's own setup (no overrides): ssh reads its default files.
	if got := (&app{getenv: func(string) string { return "" }}).execSSHConfig("/home/u/.ssh/config"); got != "" {
		t.Errorf("default config passed as -F %q", got)
	}
}

func TestExecCLILongRuntimeDir(t *testing.T) {
	ea := newExecApp(t)
	ea.vars["ADHOC_HOME"] = filepath.Join(ea.vars["ADHOC_HOME"], strings.Repeat("x", 60))
	if code := ea.exec("exec", "-H", "ok1", "--", "true"); code != 0 {
		t.Fatalf("exit %d: %s", code, ea.errb.String())
	}
	if !strings.Contains(ea.errb.String(), "connection sharing off") {
		t.Errorf("stderr = %q", ea.errb.String())
	}
	if argv := ea.argv(t, "ok1"); strings.Contains(argv, "ControlPath") {
		t.Errorf("unusable ControlPath passed: %s", argv)
	}
}

func TestParseSize(t *testing.T) {
	for in, want := range map[string]int{"64k": 65536, "64K": 65536, "64KiB": 65536, "1m": 1 << 20, "100": 100, "2kb": 2048} {
		if got, err := parseSize(in); err != nil || got != want {
			t.Errorf("parseSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "k", "-1", "1g", "65m", "1.5k"} {
		if _, err := parseSize(in); err == nil {
			t.Errorf("parseSize(%q) accepted", in)
		}
	}
}

// A switch that rejects the command (its CLI still exits 0) is a failure.
func TestExecSwitchCLIError(t *testing.T) {
	ea := newExecApp(t)
	if code := ea.exec("exec", "-H", "sw1", "--json", "--", "uptime"); code != 1 {
		t.Fatalf("exit = %d, want 1: %s %s", code, ea.out, ea.errb)
	}
	var rep struct {
		Failed  int `json:"failed"`
		Results []struct {
			ErrClass string `json:"err_class"`
			Error    string `json:"error"`
		} `json:"results"`
	}
	if err := json.Unmarshal(ea.out.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if rep.Failed != 1 || rep.Results[0].ErrClass != "cli-error" || !strings.Contains(rep.Results[0].Error, "Invalid input") {
		t.Errorf("report = %+v", rep)
	}
	// A host that is not in the inventory is noted in JSON.
	ea.exec("exec", "-H", "ok-elsewhere", "--json", "--", "uptime")
	if !strings.Contains(ea.out.String(), `"note": "not in inventory"`) {
		t.Errorf("no note for a command-line host: %s", ea.out)
	}
}
