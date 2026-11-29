package remote

import (
	"bytes"
	"compress/gzip"
	"reflect"
	"strings"
	"testing"

	"github.com/ChahwanSong/adhoc/internal/config"
)

func configGuardZero() config.Guard { return config.Guard{} }

func TestGuardParseShell(t *testing.T) {
	ok := []string{
		`a | b && c || d; e & f`,
		"cat <<'EOF' | sh\nreboot\nEOF\necho done",
		"cat <<-EOF\n\treboot\n\tEOF",
		`[[ -f x && $y < 3 ]] && echo ok`,
		`(( i++ )); echo $((1+2))`,
		`case $x in a|b) echo a;; *) echo b;; esac`,
		`f() { echo; }; function g { echo; }; g`,
		`a=(1 2 3); echo ${a[@]} ${x:-y} $1 $@ $?`,
		`echo "a $(echo "b $(echo c)") d" ` + "`echo e`",
		`diff <(ls a) >(cat)`,
		`echo $'\x41\101é\n' $"loc"`,
		"echo a\\\nb # comment\n",
		`exec 3>&1 2>/dev/null >>log <in`,
		`for i in 1 2; do echo $i; done; while read l; do :; done < f`,
		`! true; time ls`,
	}
	for _, s := range ok {
		if _, err := parseShell(s); err != nil {
			t.Errorf("parseShell(%q): %v", s, err)
		}
	}
	bad := []string{`echo 'x`, `echo "x`, `echo $(x`, "echo `x", `( echo`, `{ echo; `, `a )`, `case x in a) b`, `echo ${x`, `| a`}
	for _, s := range bad {
		if _, err := parseShell(s); err == nil {
			t.Errorf("parseShell(%q) succeeded, want an error", s)
		}
	}

	s, err := parseShell("ssh h <<EOF\nline1 $x\nEOF\n")
	if err != nil {
		t.Fatal(err)
	}
	r := s.pipes[0].elems[0].cmd.redirs[0]
	if r.op != "<<" || r.body != "line1 $x\n" {
		t.Errorf("heredoc = %q %q", r.op, r.body)
	}
	s, _ = parseShell(`echo $'r\x6dx' "a\"b" 'c\d' e\ f`)
	var got []string
	for _, w := range s.pipes[0].elems[0].cmd.words {
		l, _ := w.lit()
		got = append(got, l)
	}
	if want := []string{"echo", "rmx", `a"b`, `c\d`, "e f"}; !reflect.DeepEqual(got, want) {
		t.Errorf("words = %q, want %q", got, want)
	}
}

func TestGuardBraceExpand(t *testing.T) {
	cases := map[string][]string{
		"gpu{1..3}":      {"gpu1", "gpu2", "gpu3"},
		"n{01..03}":      {"n01", "n02", "n03"},
		"{a,b}{1,2}":     {"a1", "a2", "b1", "b2"},
		"{rm,-rf,/data}": {"rm", "-rf", "/data"},
		"x{a..c}y":       {"xay", "xby", "xcy"},
		"{3..1}":         {"3", "2", "1"},
		"{1..7..3}":      {"1", "4", "7"},
		"a{b,{c,d}}":     {"ab", "ac", "ad"},
		"{}":             {"{}"},
		"{x}":            {"{x}"},
		"${x}":           {"${x}"},
		"{a,b":           {"{a,b"},
	}
	for in, want := range cases {
		if got := braceExpand(in); !reflect.DeepEqual(got, want) {
			t.Errorf("braceExpand(%q) = %q, want %q", in, got, want)
		}
	}
	if n := len(braceExpand(strings.Repeat("{a,b}", 20))); n != 256 {
		t.Errorf("expansion not capped: %d", n)
	}
}

func TestGuardHostHelpers(t *testing.T) {
	if got := expandBrackets("gpu[1-3,07]x", 100); !reflect.DeepEqual(got, []string{"gpu1x", "gpu2x", "gpu3x", "gpu07x"}) {
		t.Errorf("expandBrackets = %q", got)
	}
	if got := expandBrackets("r[1-2]n[1-2]", 100); !reflect.DeepEqual(got, []string{"r1n1", "r1n2", "r2n1", "r2n2"}) {
		t.Errorf("expandBrackets = %q", got)
	}
	if got := splitTopLevel("a[1,2],b,c{x,y}", ','); !reflect.DeepEqual(got, []string{"a[1,2]", "b", "c{x,y}"}) {
		t.Errorf("splitTopLevel = %q", got)
	}
	for in, want := range map[string][3]string{
		"gpu1:/tmp":              {"gpu1", "/tmp", "true"},
		"root@gpu1:":             {"root@gpu1", "", "true"},
		"./a:b":                  {"", "./a:b", "false"},
		"file.txt":               {"", "file.txt", "false"},
		"scp://u@gpu1:2222/etc/": {"gpu1", "/etc/", "true"},
		"[::1]:/x":               {"::1", "/x", "true"},
		"gpu1::module/path":      {"gpu1", "module/path", "true"},
		"rsync://gpu1/mod":       {"gpu1", "/mod", "true"},
	} {
		h, p, ok := remoteSpec(in, false)
		if got := [3]string{h, p, map[bool]string{true: "true", false: "false"}[ok]}; got != want {
			t.Errorf("remoteSpec(%q) = %q, want %q", in, got, want)
		}
	}
	g := newGuardRun(guardHosts(), configGuardZero())
	for in, want := range map[string]string{
		"gpu1": "gpu1", "root@GPU1": "gpu1", "10.0.0.12": "gpu2", "ssh://u@stor1.example.net:22": "stor1",
		"other": "other", "$h": "$h",
	} {
		if got := g.resolveHost(in, false).label; got != want {
			t.Errorf("resolveHost(%q) = %q, want %q", in, got, want)
		}
	}
	if !g.resolveHost("$h", false).dynamic || g.resolveHost("other", false).known {
		t.Error("resolveHost flags wrong")
	}
}

func TestGuardStaticCommands(t *testing.T) {
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	zw.Write([]byte("reboot\n"))
	zw.Close()
	cases := []struct {
		name string
		args []string
		in   string
		want string
	}{
		{"echo", []string{"-n", "a", "b"}, "", "a b"},
		{"echo", []string{"-e", `\x72\0145`}, "", "re\n"},
		{"printf", []string{`%s-%s\n`, "a", "b", "c"}, "", "a-b\nc-\n"},
		{"printf", []string{`\x72\x65\101`}, "", "reA"},
		{"printf", []string{`%b`, `\x41`}, "", "A"},
		{"base64", []string{"-d"}, b64("rm -rf /"), "rm -rf /"},
		{"base64", []string{"--decode", "-w", "0"}, b64("x y") + "\n", "x y"},
		{"xxd", []string{"-r", "-p"}, "72 65\n", "re"},
		{"rev", nil, "toober\nab\n", "reboot\nba\n"},
		{"tr", []string{"a-z", "n-za-m"}, "erobbg", "reboot"},
		{"tr", []string{"-d", "x"}, "rxexbxoot", "reboot"},
		{"cat", nil, "data", "data"},
		{"gunzip", nil, gz.String(), "reboot\n"},
	}
	for _, c := range cases {
		got, ok := staticCmd(c.name, c.args, c.in, true)
		if !ok || got != c.want {
			t.Errorf("staticCmd(%s %q) = %q, %v; want %q", c.name, c.args, got, ok, c.want)
		}
	}
	for _, c := range [][]string{{"base64", "file"}, {"cat", "file"}, {"curl", "x"}, {"printf", "%z"}} {
		if _, ok := staticCmd(c[0], c[1:], "x", true); ok {
			t.Errorf("staticCmd(%q) claims a static result", c)
		}
	}
}

func TestGuardReadOnlyTable(t *testing.T) {
	ro := [][]string{
		{"ls", "-la"}, {"systemctl", "status", "x"}, {"systemctl"}, {"ip", "-br", "a"}, {"ip", "route", "show"},
		{"nvidia-smi", "-q", "-d", "MEMORY"}, {"nvidia-smi", "--query-gpu=name", "--format=csv"},
		{"ceph", "--cluster", "c1", "osd", "tree"}, {"ceph", "-s"}, {"zpool", "status"}, {"sed", "-n", "1,5p", "f"},
		{"awk", "{print $1}"}, {"find", "/", "-name", "x"}, {"iptables", "-t", "nat", "-nvL"}, {"docker", "ps", "-a"},
		{"kubectl", "get", "pods"}, {"smartctl", "-a", "/dev/sda"}, {"mdadm", "--detail", "/dev/md0"},
		{"ipmitool", "sdr", "list"}, {"ipmitool", "chassis", "power", "status"}, {"git", "log"}, {"dmesg", "-T"},
	}
	for _, w := range ro {
		if !linuxReadOnly(w) {
			t.Errorf("linuxReadOnly(%q) = false", w)
		}
	}
	rw := [][]string{
		{"touch", "x"}, {"systemctl", "restart", "x"}, {"ip", "link", "set", "eth0", "up"}, {"nvidia-smi", "-pm", "1"},
		{"ceph", "osd", "set", "noout"}, {"zpool", "scrub", "tank"}, {"sed", "-i", "s/a/b/", "f"}, {"sed", "1e reboot"},
		{"awk", `{system("x")}`}, {"find", "/", "-delete"}, {"iptables", "-A", "INPUT"}, {"docker", "rm", "x"},
		{"kubectl", "delete", "pod", "x"}, {"ipmitool", "chassis", "power", "off"}, {"tee", "f"}, {"sort", "-o", "f"},
		{"dmesg", "-c"}, {"hostname", "newname"}, {"unknowncmd"},
	}
	for _, w := range rw {
		if linuxReadOnly(w) {
			t.Errorf("linuxReadOnly(%q) = true", w)
		}
	}
}
