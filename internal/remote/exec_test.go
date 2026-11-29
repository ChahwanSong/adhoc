package remote

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// controlDir returns a fresh private directory short enough for ssh's
// ControlPath (t.TempDir() can exceed the unix socket limit).
func controlDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "adhoc-cm-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if err := ControlDirUsable(dir); err != nil {
		t.Fatal(err)
	}
	return dir
}

func linuxHost(name string) Host {
	return Host{Name: name, Address: name, Port: 22, Type: TypeLinux, Risk: RiskNormal, Source: SourceSSHConfig}
}

func resultMap(rs []ExecResult) map[string]ExecResult {
	m := map[string]ExecResult{}
	for _, r := range rs {
		m[r.Host] = r
	}
	return m
}

// argAfter returns the value following flag in args, or "".
func optValues(args []string) map[string]string {
	m := map[string]string{}
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-o" {
			k, v, _ := strings.Cut(args[i+1], "=")
			m[k] = v
		}
	}
	return m
}

func TestExecArgv(t *testing.T) {
	ctl := controlDir(t)
	opts := ExecOpts{ControlDir: ctl, SSHConfig: "/cfg/ssh_config"}

	t.Run("linux", func(t *testing.T) {
		args, stdin := ExecArgs(linuxHost("gpu1"), "nvidia-smi -L", opts)
		if stdin != "" {
			t.Errorf("stdin = %q, want none", stdin)
		}
		o := optValues(args)
		want := map[string]string{
			"BatchMode":      "yes",
			"ConnectTimeout": "5",
			// A window's master is reused, but exec never becomes one.
			"ControlMaster":  "no",
			"ControlPath":    ctl + "/ssh-%C",
			"ControlPersist": "",
		}
		for k, v := range want {
			if o[k] != v {
				t.Errorf("-o %s = %q, want %q (args %q)", k, o[k], v, args)
			}
		}
		if args[0] != "-F" || args[1] != "/cfg/ssh_config" {
			t.Errorf("args should start with -F <config>: %q", args)
		}
		tail := args[len(args)-4:]
		if !slices.Equal(tail, []string{"-T", "--", "gpu1", "nvidia-smi -L"}) {
			t.Errorf("args tail = %q", tail)
		}
		if slices.Contains(args, "-l") || slices.Contains(args, "-p") || o["HostName"] != "" {
			t.Errorf("ssh-config host must leave HostName/User/Port to ssh: %q", args)
		}
	})

	t.Run("switch with no-paging", func(t *testing.T) {
		for vendor, np := range map[string]string{"arista": "terminal length 0", "cisco": "terminal length 0", "juniper": "set cli screen-length 0"} {
			h := Host{Name: "sw1", Type: TypeSwitch, Vendor: vendor, Source: SourceSSHConfig}
			args, stdin := ExecArgs(h, "show version", opts)
			if !slices.Contains(args, "-tt") || slices.Contains(args, "-T") {
				t.Errorf("%s: switch needs -tt: %q", vendor, args)
			}
			if args[len(args)-1] != "sw1" || args[len(args)-2] != "--" {
				t.Errorf("%s: switch command goes on stdin, args end %q", vendor, args[len(args)-2:])
			}
			if want := np + "\nshow version\nexit\n"; stdin != want {
				t.Errorf("%s: stdin = %q, want %q", vendor, stdin, want)
			}
		}
	})

	t.Run("linux-shell switch", func(t *testing.T) {
		h := Host{Name: "leaf1", Type: TypeSwitch, Vendor: "sonic", Source: SourceSSHConfig}
		args, stdin := ExecArgs(h, "show interfaces status", opts)
		if stdin != "" || !slices.Contains(args, "-tt") || args[len(args)-1] != "show interfaces status" {
			t.Errorf("sonic: args %q stdin %q", args, stdin)
		}
	})

	t.Run("hosts.toml connection fields", func(t *testing.T) {
		h := Host{Name: "nas1", Address: "10.0.0.5", User: "admin", Port: 2222, Type: TypeLinux, Source: SourceHostsTOML,
			explicit: connFields{Address: "10.0.0.5", User: "admin", Port: 2222}}
		args, _ := ExecArgs(h, "df -h", ExecOpts{})
		o := optValues(args)
		if o["HostName"] != "10.0.0.5" {
			t.Errorf("HostName = %q", o["HostName"])
		}
		s := strings.Join(args, " ")
		if !strings.Contains(s, "-l admin") || !strings.Contains(s, "-p 2222") {
			t.Errorf("want -l admin -p 2222: %q", args)
		}
		if slices.Contains(args, "-F") || o["ControlPath"] != "" {
			t.Errorf("no -F / mux without SSHConfig / ControlDir: %q", args)
		}
		v6 := Host{Name: "v6", Address: "[fd00::1]", Type: TypeLinux, Source: SourceBoth, explicit: connFields{Address: "[fd00::1]"}}
		if args, _ := ExecArgs(v6, "true", ExecOpts{}); optValues(args)["HostName"] != "fd00::1" {
			t.Errorf("IPv6 HostName: %q", args)
		}
		zone := Host{Name: "ll", Address: "fe80::1%eth0", Type: TypeLinux, Source: SourceHostsTOML, explicit: connFields{Address: "fe80::1%eth0"}}
		if args, _ := ExecArgs(zone, "true", ExecOpts{}); optValues(args)["HostName"] != "fe80::1%%eth0" {
			t.Errorf("zone not escaped for ssh's token expansion: %q", args)
		}
	})

	t.Run("connect timeout and persist", func(t *testing.T) {
		args, _ := ExecArgs(linuxHost("h"), "true", ExecOpts{ConnectTimeout: 1500 * time.Millisecond, ControlDir: ctl, ControlPersist: "30s"})
		o := optValues(args)
		if o["ConnectTimeout"] != "2" || o["ControlPersist"] != "" {
			t.Errorf("opts = %v", o)
		}
	})

	t.Run("unusable control dir disables sharing", func(t *testing.T) {
		long := "/" + strings.Repeat("d", 60)
		for _, dir := range []string{long, "relative/run", "/tmp/with space"} {
			if args, _ := ExecArgs(linuxHost("h"), "true", ExecOpts{ControlDir: dir}); optValues(args)["ControlPath"] != "" {
				t.Errorf("ControlDir %q should disable multiplexing: %q", dir, args)
			}
		}
		if got := MuxOptions("/run/user/1000/a%b", ""); got[3] != "ControlPath=/run/user/1000/a%%b/ssh-%C" {
			t.Errorf("percent not escaped: %q", got)
		}
	})

	t.Run("recorded by fake ssh", func(t *testing.T) {
		rec := installFakeSSH(t)
		hosts := []Host{linuxHost("ok1"), {Name: "sw-a1", Type: TypeSwitch, Vendor: "arista", Source: SourceSSHConfig}}
		rs := Exec(context.Background(), hosts, "show version", opts)
		for _, r := range rs {
			if !r.OK() {
				t.Fatalf("%s: %+v", r.Host, r)
			}
		}
		c := fakeCalls(t, rec, "ok1")[0]
		if c.Cmd != "show version" || c.TTY || c.Opts["BatchMode"] != "yes" || c.Opts["ControlPath"] != ctl+"/ssh-%C" {
			t.Errorf("linux call = %+v", c)
		}
		sw := fakeCalls(t, rec, "sw-a1")[0]
		if !sw.TTY || sw.Cmd != "" || sw.Stdin != "terminal length 0\nshow version\nexit\n" {
			t.Errorf("switch call = %+v", sw)
		}
		out := resultMap(rs)["sw-a1"]
		if strings.Contains(out.Stdout, "\r") || !strings.Contains(out.Stdout, "sw-a1# terminal length 0\n") || !strings.Contains(out.Stdout, "Arista vEOS") {
			t.Errorf("switch stdout = %q", out.Stdout)
		}
		if out.Stderr != "" {
			t.Errorf("closed-connection notice should be dropped: %q", out.Stderr)
		}
	})
}

func TestExecErrorClasses(t *testing.T) {
	installFakeSSH(t)
	ctl := controlDir(t)
	names := []string{"ok1", "exit1", "rc2551", "dns1", "auth1", "hostkey1", "refused1", "ctimeout1", "hang1"}
	var hosts []Host
	for _, n := range names {
		hosts = append(hosts, linuxHost(n))
	}
	start := time.Now()
	rs := Exec(context.Background(), hosts, "uptime", ExecOpts{Timeout: 700 * time.Millisecond, ControlDir: ctl})
	if el := time.Since(start); el > 10*time.Second {
		t.Fatalf("Exec took %s; a hung host must not hold the run", el)
	}
	if len(rs) != len(hosts) {
		t.Fatalf("got %d results", len(rs))
	}
	for i, r := range rs {
		if r.Host != names[i] {
			t.Errorf("result %d is %s, want input order (%s)", i, r.Host, names[i])
		}
	}
	m := resultMap(rs)
	want := map[string]struct {
		class string
		code  int
	}{
		"ok1":       {ExecOK, 0},
		"exit1":     {ExecExit, 3},
		"rc2551":    {ExecExit, 255}, // remote command's own 255, not an ssh error
		"dns1":      {ExecDNS, 255},
		"auth1":     {ExecAuth, 255},
		"hostkey1":  {ExecHostKey, 255},
		"refused1":  {ExecConnect, 255},
		"ctimeout1": {ExecTimeout, 255},
		"hang1":     {ExecTimeout, -1},
	}
	for n, w := range want {
		r := m[n]
		if r.ErrClass != w.class || r.ExitCode != w.code {
			t.Errorf("%s: class %q exit %d, want %q %d (%+v)", n, r.ErrClass, r.ExitCode, w.class, w.code, r)
		}
		if (r.ErrClass == ExecOK) != (r.Error == "") {
			t.Errorf("%s: Error %q with class %q", n, r.Error, r.ErrClass)
		}
		if r.Duration <= 0 {
			t.Errorf("%s: no duration", n)
		}
	}
	if r := m["exit1"]; r.Stdout != "partial\n" || r.Stderr != "boom\n" {
		t.Errorf("exit1 output: %+v", r)
	}
	if r := m["auth1"]; !strings.Contains(r.Hint, "SSH window") || !strings.Contains(r.Hint, "10m") {
		t.Errorf("auth hint = %q", r.Hint)
	}
	if r := m["hostkey1"]; r.Error != "@    WARNING: REMOTE HOST IDENTIFICATION HAS CHANGED!     @" && r.Error != "Host key verification failed." {
		t.Errorf("hostkey error line = %q", r.Error)
	}
	if r := m["hang1"]; !strings.Contains(r.Error, "700ms") {
		t.Errorf("hang error = %q", r.Error)
	}

	t.Run("ssh missing", func(t *testing.T) {
		rs := Exec(context.Background(), []Host{linuxHost("ok1")}, "true", ExecOpts{SSHBinary: filepath.Join(t.TempDir(), "nope")})
		if rs[0].ErrClass != ExecConnect || rs[0].ExitCode != -1 {
			t.Errorf("missing ssh: %+v", rs[0])
		}
	})
}

func TestExecCanceled(t *testing.T) {
	installFakeSSH(t)
	ctx, cancel := context.WithCancel(context.Background())
	hosts := []Host{linuxHost("hang1"), linuxHost("hang2"), linuxHost("hang3")}
	go func() { time.Sleep(300 * time.Millisecond); cancel() }()
	start := time.Now()
	rs := Exec(ctx, hosts, "sleep", ExecOpts{Parallel: 1, Timeout: time.Minute})
	if el := time.Since(start); el > 5*time.Second {
		t.Fatalf("cancel took %s", el)
	}
	for _, r := range rs {
		if r.ErrClass != ExecCanceled {
			t.Errorf("%s: %q, want canceled", r.Host, r.ErrClass)
		}
	}
}

func TestExecUsesExistingMaster(t *testing.T) {
	rec := installFakeSSH(t)
	ctl := controlDir(t)
	h := []Host{linuxHost("otp1")}
	opts := ExecOpts{ControlDir: ctl}

	r := Exec(context.Background(), h, "uptime", opts)[0]
	if r.ErrClass != ExecAuth || !strings.Contains(r.Hint, "open an adhoc SSH window") {
		t.Fatalf("without a master: %+v", r)
	}
	// The user logs in once in an adhoc SSH window, which leaves a master
	// socket at the shared ControlPath.
	if err := os.WriteFile(filepath.Join(ctl, "ssh-otp1"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r = Exec(context.Background(), h, "uptime", opts)[0]
	if !r.OK() || r.Stdout != "via master\n" {
		t.Fatalf("with a master: %+v", r)
	}
	for _, c := range fakeCalls(t, rec, "otp1") {
		if c.Opts["BatchMode"] != "yes" || c.Opts["ControlMaster"] != "no" {
			t.Errorf("call %+v", c)
		}
	}
	if fi, err := os.Stat(ctl); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("control dir mode: %v %v", fi.Mode(), err)
	}
}

func TestExecOutputLimits(t *testing.T) {
	installFakeSSH(t)
	hosts := []Host{linuxHost("bigko1"), linuxHost("bigbin1"), linuxHost("esc1"), linuxHost("ok1")}
	m := resultMap(Exec(context.Background(), hosts, "cat", ExecOpts{MaxOutput: 1000}))

	ko := m["bigko1"]
	if !ko.OK() || !ko.Truncated {
		t.Fatalf("bigko: %+v", ko)
	}
	body, marker, ok := strings.Cut(ko.Stdout, "\n[adhoc: output truncated")
	if !ok || !strings.Contains(marker, "of 240000 bytes shown]") {
		t.Errorf("missing truncation marker: %q", ko.Stdout[max(0, len(ko.Stdout)-120):])
	}
	if len(body) > 1000 || len(body) < 997 || !utf8.ValidString(body) || strings.ContainsRune(body, utf8.RuneError) {
		t.Errorf("Korean output not cut on a rune boundary: len %d, tail %q", len(body), body[max(0, len(body)-9):])
	}
	if !strings.HasPrefix(body, "한글출력한글") {
		t.Errorf("body starts %q", body[:12])
	}

	bin := m["bigbin1"]
	if !bin.Truncated || !utf8.ValidString(bin.Stdout) || strings.ContainsAny(bin.Stdout, "\x1b\x00\r\x7f") {
		t.Errorf("binary output not made safe: truncated=%v valid=%v", bin.Truncated, utf8.ValidString(bin.Stdout))
	}

	esc := m["esc1"]
	if want := "red titlelink ok\nc1dirend\n"; esc.Stdout != want {
		t.Errorf("escapes: got %q, want %q", esc.Stdout, want)
	}
	if esc.Stderr != "warn\n" || esc.Truncated {
		t.Errorf("escapes stderr: %+v", esc)
	}
	if m["ok1"].Truncated {
		t.Error("small output marked truncated")
	}
}

func TestExecParallelBound(t *testing.T) {
	rec := installFakeSSH(t)
	var hosts []Host
	for i := range 9 {
		hosts = append(hosts, linuxHost("span"+strconv.Itoa(i)))
	}
	var order []string
	rs := Exec(context.Background(), hosts, "true", ExecOpts{Parallel: 3, OnResult: func(r ExecResult) { order = append(order, r.Host) }})
	if len(order) != len(hosts) {
		t.Errorf("OnResult called %d times", len(order))
	}
	type ev struct {
		at    int64
		delta int
	}
	var evs []ev
	for _, r := range rs {
		if !r.OK() {
			t.Fatalf("%s: %+v", r.Host, r)
		}
		data, err := os.ReadFile(filepath.Join(rec, "span-"+r.Host))
		if err != nil {
			t.Fatal(err)
		}
		f := strings.Fields(string(data))
		s, _ := strconv.ParseInt(f[0], 10, 64)
		e, _ := strconv.ParseInt(f[1], 10, 64)
		evs = append(evs, ev{s, 1}, ev{e, -1})
	}
	sort.Slice(evs, func(i, j int) bool {
		if evs[i].at != evs[j].at {
			return evs[i].at < evs[j].at
		}
		return evs[i].delta < evs[j].delta
	})
	cur, peak := 0, 0
	for _, e := range evs {
		cur += e.delta
		peak = max(peak, cur)
	}
	if peak > 3 {
		t.Errorf("%d ssh processes ran at once, bound is 3", peak)
	}
	if peak < 2 {
		t.Errorf("hosts ran one at a time (peak %d)", peak)
	}
}

func TestExecResultJSON(t *testing.T) {
	r := ExecResult{Host: "h", ExitCode: 3, Stdout: "o", ErrClass: ExecExit, Error: "exit status 3", Duration: 1500 * time.Millisecond}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"host":"h","err_class":"exit","exit_code":3,"duration_ms":1500,"stdout":"o","stderr":"","truncated":false,"error":"exit status 3"}`
	if string(b) != want {
		t.Errorf("json = %s\nwant   %s", b, want)
	}
}

func TestSelect(t *testing.T) {
	inv := []Host{
		{Name: "gpu1", Group: "gpu", Tags: []string{"a100"}},
		{Name: "gpu2", Group: "gpu", Tags: []string{"h100"}},
		{Name: "nas1", Group: "storage", Tags: []string{"a100"}},
		{Name: "sw1", Group: "switch"},
	}
	names := func(hs []Host) string {
		var out []string
		for _, h := range hs {
			out = append(out, h.Name)
		}
		return strings.Join(out, ",")
	}
	cases := []struct {
		sel  Selector
		want string
		err  string
	}{
		{Selector{Groups: []string{"gpu"}}, "gpu1,gpu2", ""},
		{Selector{Groups: []string{"GPU"}, Hosts: []string{"sw1", "gpu1"}}, "gpu1,gpu2,sw1", ""},
		{Selector{Tags: []string{"a100"}}, "gpu1,nas1", ""},
		{Selector{Groups: []string{"gpu"}, Tags: []string{"a100"}}, "gpu1", ""},
		{Selector{Hosts: []string{"gpu-17", "nas1", "gpu-17"}}, "nas1,gpu-17", ""},
		{Selector{}, "", "no hosts selected"},
		{Selector{Groups: []string{"nope"}}, "", `unknown group "nope" (known: gpu, storage, switch)`},
		{Selector{Hosts: []string{"-oProxyCommand=x"}}, "", "invalid host name"},
		{Selector{Hosts: []string{"a b"}}, "", "invalid host name"},
		{Selector{Groups: []string{"switch"}, Tags: []string{"a100"}}, "", "no hosts match"},
	}
	for _, c := range cases {
		got, err := Select(inv, c.sel)
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%+v: err %v, want %q", c.sel, err, c.err)
			}
			continue
		}
		if err != nil || names(got) != c.want {
			t.Errorf("%+v: got %q, %v; want %q", c.sel, names(got), err, c.want)
		}
	}
	got, _ := Select(inv, Selector{Hosts: []string{"gpu-17"}})
	if got[0].Source != SourceCommandLine || got[0].Type != TypeLinux {
		t.Errorf("command-line host = %+v", got[0])
	}
}

func TestClassifySSHError(t *testing.T) {
	cases := []struct{ stderr, class string }{
		{"ssh: Could not resolve hostname nope.invalid: Name or service not known", ExecDNS},
		{"ssh: Could not resolve hostname x: Temporary failure in name resolution", ExecDNS},
		{"mason@127.0.0.1: Permission denied (publickey).", ExecAuth},
		{"Received disconnect from 1.2.3.4 port 22:2: Too many authentication failures", ExecAuth},
		{"No ED25519 host key is known for [127.0.0.1]:2222 and you have requested strict checking.\nHost key verification failed.", ExecHostKey},
		{"ssh: connect to host 10.0.0.1 port 22: Connection timed out", ExecTimeout},
		{"Connection timed out during banner exchange", ExecTimeout},
		{"ssh: connect to host 127.0.0.1 port 1: Connection refused", ExecConnect},
		{"ssh: connect to host 10.9.9.9 port 22: No route to host", ExecConnect},
		{"kex_exchange_identification: Connection closed by remote host\nConnection closed by 1.2.3.4 port 22", ExecConnect},
		{"Connection closed by UNKNOWN port 65535", ExecConnect},
		{"unix_listener: path \"/x\" too long for Unix domain socket", ExecConnect},
		{"Unable to negotiate with 1.2.3.4 port 22: no matching host key type found.", ExecConnect},
	}
	for _, c := range cases {
		class, line, ok := classifySSHError(c.stderr, false)
		if !ok || class != c.class || line == "" {
			t.Errorf("%q: got %q %q %v, want %q", c.stderr, class, line, ok, c.class)
		}
	}
	// A remote command's own errors (exit 255) must not look like ssh's.
	for _, remote := range []string{
		"grep: /etc/foo: No such file or directory",
		"rm: cannot remove '/data/x': Permission denied",
		"curl: (7) Failed to connect to proxy port 3128: Connection refused",
		"ping: nohost: Name or service not known",
		"sudo: authentication failed",
	} {
		if class, _, ok := classifySSHError(remote, false); ok {
			t.Errorf("%q classified as %s", remote, class)
		}
	}
	// Once the remote command printed something, ssh had connected:
	// only connection-level failures count.
	if class, _, ok := classifySSHError("Connection to gpu1 closed by remote host.", true); !ok || class != ExecConnect {
		t.Errorf("lost connection after output: %q %v", class, ok)
	}
	if _, _, ok := classifySSHError("mason@h: Permission denied (publickey).", true); ok {
		t.Error("auth failure after remote output")
	}
}

func TestSanitizeOutput(t *testing.T) {
	cases := []struct{ in, want string }{
		{"plain\ttext\n", "plain\ttext\n"},
		{"a\r\nb\r\n", "a\nb\n"},
		{"\x1b[1;31mbold\x1b[0m", "bold"},
		{"\x1b]0;title\x07x", "x"},
		{"\x1b]52;c;ZXZpbA==\x1b\\y", "y"},
		{"\x1bPq#0;2;0;0;0\x1b\\z", "z"},
		{"\x1b(Bq", "q"},
		{"\x1b7saved\x1b8", "saved"},
		{"\u009b31mc1\u009dosc\u009c!", "c1!"},
		{"bi\u202edi\u2066x\u2069", "bidix"},
		{"line\u2028sep", "linesep"},
		{"bad\xff\xfeutf", "bad\uFFFDutf"},
		{"한글 출력", "한글 출력"},
		{"bell\x07nul\x00del\x7f", "bellnuldel"},
		{"unterminated \x1b]0;never ends", "unterminated "},
		{"trailing esc\x1b", "trailing esc"},
	}
	for _, c := range cases {
		if got := sanitizeOutput(c.in); got != c.want {
			t.Errorf("sanitizeOutput(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestDropSSHNotices(t *testing.T) {
	in := "real error\nShared connection to sw1 closed.\nControlSocket /run/user/1000/adhoc/ssh-0123abcd already exists, disabling multiplexing\nConnection to 10.0.0.1 closed.\nkeep: Connection to x closed. later\n"
	want := "real error\nkeep: Connection to x closed. later\n"
	if got := dropSSHNotices(in); got != want {
		t.Errorf("dropSSHNotices = %q, want %q", got, want)
	}
	if got := dropSSHNotices("plain\n"); got != "plain\n" {
		t.Errorf("unchanged text altered: %q", got)
	}
}

func TestCutAtRuneBoundary(t *testing.T) {
	s := []byte("가나") // 6 bytes
	for n := 0; n <= len(s); n++ {
		got := string(cutAtRuneBoundary(s[:n]))
		if !utf8.ValidString(got) || len(got) != n/3*3 {
			t.Errorf("cut %d: %q", n, got)
		}
	}
	if got := string(cutAtRuneBoundary([]byte("ab\xff"))); got != "ab\xff" {
		t.Errorf("invalid trailing byte must be kept for sanitizing: %q", got)
	}
}
