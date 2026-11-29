package remote

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The package's test binary doubles as a fake `ssh`: tests symlink it as
// <dir>/ssh, put <dir> first on PATH and set envFakeSSHDir. The fake never
// touches the network; its behaviour is chosen by the destination's name
// prefix (see fakeSSH).
const envFakeSSHDir = "ADHOC_FAKE_SSH_DIR"

func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == "ssh" && os.Getenv(envFakeSSHDir) != "" {
		os.Exit(fakeSSH(os.Args[1:], os.Getenv(envFakeSSHDir)))
	}
	os.Exit(m.Run())
}

// fakeCall is what the fake records for each invocation
// (<dir>/calls/<dest>.jsonl).
type fakeCall struct {
	Argv  []string          `json:"argv"`
	Opts  map[string]string `json:"opts"` // -o Key=Value
	Dest  string            `json:"dest"`
	Cmd   string            `json:"cmd"`   // remote command argument
	Stdin string            `json:"stdin"` // stdin, read when there is no remote command
	TTY   bool              `json:"tty"`
}

func fakeSSH(args []string, dir string) int {
	call := fakeCall{Argv: args, Opts: map[string]string{}}
	i := 0
	for ; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			i++
			break
		}
		if !strings.HasPrefix(a, "-") {
			break
		}
		switch a {
		case "-o":
			i++
			k, v, _ := strings.Cut(args[i], "=")
			call.Opts[k] = v
		case "-F", "-l", "-p":
			i++
		case "-tt":
			call.TTY = true
		}
	}
	if i >= len(args) {
		fmt.Fprintln(os.Stderr, "usage: ssh destination [command]")
		return 255
	}
	call.Dest = args[i]
	call.Cmd = strings.Join(args[i+1:], " ")
	if call.Cmd == "" {
		b, _ := io.ReadAll(os.Stdin)
		call.Stdin = string(b)
	}
	if err := os.MkdirAll(filepath.Join(dir, "calls"), 0o700); err == nil {
		if f, err := os.OpenFile(filepath.Join(dir, "calls", call.Dest+".jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
			_ = json.NewEncoder(f).Encode(call)
			f.Close()
		}
	}

	d := call.Dest
	switch {
	case strings.HasPrefix(d, "ok"):
		fmt.Printf("hello from %s\ncmd=%s\n", d, call.Cmd)
		return 0
	case strings.HasPrefix(d, "exit"):
		fmt.Println("partial")
		fmt.Fprintln(os.Stderr, "boom")
		return 3
	case strings.HasPrefix(d, "rc255"):
		fmt.Fprintln(os.Stderr, "remote tool failed")
		return 255
	case strings.HasPrefix(d, "dns"):
		fmt.Fprintf(os.Stderr, "ssh: Could not resolve hostname %s: Name or service not known\n", d)
		return 255
	case strings.HasPrefix(d, "auth"):
		fmt.Fprintf(os.Stderr, "mason@%s: Permission denied (publickey,password).\n", d)
		return 255
	case strings.HasPrefix(d, "hostkey"):
		fmt.Fprint(os.Stderr, "@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@\n"+
			"@    WARNING: REMOTE HOST IDENTIFICATION HAS CHANGED!     @\n"+
			"@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@\n"+
			"IT IS POSSIBLE THAT SOMEONE IS DOING SOMETHING NASTY!\n"+
			"Host key verification failed.\n")
		return 255
	case strings.HasPrefix(d, "refused"):
		fmt.Fprintf(os.Stderr, "ssh: connect to host %s port 22: Connection refused\n", d)
		return 255
	case strings.HasPrefix(d, "ctimeout"):
		fmt.Fprintf(os.Stderr, "ssh: connect to host %s port 22: Connection timed out\n", d)
		return 255
	case strings.HasPrefix(d, "hang"):
		time.Sleep(time.Minute)
		return 0
	case strings.HasPrefix(d, "bigko"):
		// 3-byte runes, so most caps split one.
		fmt.Print(strings.Repeat("한글출력", 20000))
		return 0
	case strings.HasPrefix(d, "bigbin"):
		b := make([]byte, 4096)
		for i := range b {
			b[i] = byte(i * 7)
		}
		os.Stdout.Write(b)
		return 0
	case strings.HasPrefix(d, "esc"):
		fmt.Print("\x1b[31mred\x1b[0m \x1b]0;pwned\x07title\x1b]8;;http://x\x1b\\link\x1b]8;;\x1b\\ ok\r\n\u009b2Jc1\u202edir\x00\x08end\n")
		fmt.Fprint(os.Stderr, "\x1b[2Jwarn\n")
		return 0
	case strings.HasPrefix(d, "otp"):
		// Password/OTP host: works only through an existing master.
		cp := strings.ReplaceAll(call.Opts["ControlPath"], "%C", d)
		if cp != "" && (call.Opts["ControlMaster"] == "auto" || call.Opts["ControlMaster"] == "no") {
			if _, err := os.Stat(cp); err == nil {
				fmt.Println("via master")
				return 0
			}
		}
		fmt.Fprintf(os.Stderr, "mason@%s: Permission denied (keyboard-interactive).\n", d)
		return 255
	case strings.HasPrefix(d, "span"):
		start := time.Now().UnixNano()
		time.Sleep(150 * time.Millisecond)
		end := time.Now().UnixNano()
		_ = os.WriteFile(filepath.Join(dir, "span-"+d), []byte(strconv.FormatInt(start, 10)+" "+strconv.FormatInt(end, 10)), 0o600)
		return 0
	case strings.HasPrefix(d, "sw"):
		// A switch CLI with a pty: echoes each line after a prompt, CRLF.
		for _, l := range strings.Split(strings.TrimRight(call.Stdin, "\n"), "\n") {
			fmt.Printf("%s# %s\r\n", d, l)
			if l == "show version" {
				fmt.Print("Arista vEOS\r\n")
			}
		}
		fmt.Fprintf(os.Stderr, "Shared connection to %s closed.\r\n", d)
		return 0
	}
	fmt.Fprintf(os.Stderr, "ssh: Could not resolve hostname %s: Name or service not known\n", d)
	return 255
}

// installFakeSSH puts the fake ssh first on PATH and returns its record
// directory.
func installFakeSSH(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(exe, filepath.Join(bin, "ssh")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv(envFakeSSHDir, dir)
	// Under -race the fake would otherwise sleep 1 s at exit (the race
	// runtime's atexit_sleep_ms), tripping the short timeouts tests use.
	// GORACE is read at process start, so only the fakes see it.
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	return dir
}

// fakeCalls returns the recorded invocations for dest.
func fakeCalls(t *testing.T, dir, dest string) []fakeCall {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "calls", dest+".jsonl"))
	if err != nil {
		t.Fatalf("no ssh call recorded for %s: %v", dest, err)
	}
	var out []fakeCall
	for _, l := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var c fakeCall
		if err := json.Unmarshal([]byte(l), &c); err != nil {
			t.Fatal(err)
		}
		out = append(out, c)
	}
	return out
}
