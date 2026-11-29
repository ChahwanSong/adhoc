package reports

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeLookPath finds only the named executables, under /fake/bin.
func fakeLookPath(have ...string) func(string) (string, error) {
	return func(name string) (string, error) {
		if slices.Contains(have, name) {
			return "/fake/bin/" + name, nil
		}
		return "", exec.ErrNotFound
	}
}

func TestOpenCommandSelection(t *testing.T) {
	const file = "/home/u/reports/2026-11-30-배포 결과.html"
	const win = `\\wsl.localhost\Ubuntu-24.04\home\u\reports\2026-11-30-배포 결과.html`
	const url = "http://127.0.0.1:7337/home/u/reports/x.html"
	wslpathOK := func(_ context.Context, argv []string) ([]byte, error) {
		if !slices.Equal(argv, []string{"/fake/bin/wslpath", "-w", file}) {
			return nil, errors.New("unexpected argv " + strings.Join(argv, " "))
		}
		return []byte(win + "\n"), nil
	}
	for _, tc := range []struct {
		name    string
		wsl     bool
		have    []string
		output  func(context.Context, []string) ([]byte, error)
		target  string
		want    []string
		wantErr string
	}{
		{name: "wsl prefers wslview", wsl: true, have: []string{"wslview", "explorer.exe", "wslpath", "xdg-open"},
			target: file, want: []string{"/fake/bin/wslview", file}},
		{name: "wsl falls back to explorer.exe via wslpath", wsl: true, have: []string{"explorer.exe", "wslpath", "xdg-open"},
			output: wslpathOK, target: file, want: []string{"/fake/bin/explorer.exe", win}},
		{name: "wsl drive path", wsl: true, have: []string{"explorer.exe", "wslpath"},
			output: func(context.Context, []string) ([]byte, error) { return []byte("C:\\Users\\u\\r.html\r\n"), nil },
			target: "/mnt/c/Users/u/r.html", want: []string{"/fake/bin/explorer.exe", `C:\Users\u\r.html`}},
		{name: "wsl url needs no wslpath", wsl: true, have: []string{"explorer.exe"},
			target: url, want: []string{"/fake/bin/explorer.exe", url}},
		{name: "wslview opens urls", wsl: true, have: []string{"wslview"}, target: url, want: []string{"/fake/bin/wslview", url}},
		{name: "wslpath fails", wsl: true, have: []string{"explorer.exe", "wslpath"},
			output: func(context.Context, []string) ([]byte, error) { return nil, errors.New("exit status 1") },
			target: file, wantErr: "wslpath -w"},
		{name: "wslpath prints garbage", wsl: true, have: []string{"explorer.exe", "wslpath"},
			output: func(context.Context, []string) ([]byte, error) { return []byte("/s,evil\n"), nil },
			target: file, wantErr: "unexpected path"},
		{name: "wslpath missing", wsl: true, have: []string{"explorer.exe"}, target: file, wantErr: "wslpath not found"},
		{name: "wsl without interop tools", wsl: true, have: []string{"xdg-open"}, target: file, wantErr: ErrNoOpener.Error()},
		{name: "native xdg-open", have: []string{"xdg-open", "wslview", "explorer.exe"}, target: file,
			want: []string{"/fake/bin/xdg-open", file}},
		{name: "native url", have: []string{"xdg-open"}, target: url, want: []string{"/fake/bin/xdg-open", url}},
		{name: "native without xdg-open", have: []string{"wslview"}, target: file, wantErr: ErrNoOpener.Error()},
		{name: "relative path refused", have: []string{"xdg-open"}, target: "-x.html", wantErr: "absolute path"},
		{name: "option-like path refused", wsl: true, have: []string{"wslview"}, target: "--help", wantErr: "absolute path"},
		{name: "foreign url refused", have: []string{"xdg-open"}, target: "http://evil.example/x", wantErr: "only http://127.0.0.1"},
		{name: "userinfo url refused", have: []string{"xdg-open"}, target: "http://a@127.0.0.1:1/x", wantErr: "only http://127.0.0.1"},
		{name: "other scheme refused", have: []string{"xdg-open"}, target: "file:///etc/passwd", wantErr: "absolute path"},
		{name: "newline refused", have: []string{"xdg-open"}, target: "/a\n/b.html", wantErr: "invalid open target"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := Opener{WSL: tc.wsl, LookPath: fakeLookPath(tc.have...), Output: tc.output}
			if o.Output == nil {
				o.Output = func(context.Context, []string) ([]byte, error) {
					t.Error("unexpected helper run")
					return nil, errors.New("unexpected")
				}
			}
			got, err := o.Command(context.Background(), tc.target)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("Command = %q, %v; want error containing %q", got, err, tc.wantErr)
				}
				return
			}
			if err != nil || !slices.Equal(got, tc.want) {
				t.Fatalf("Command = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestOpenWSLPathTimeout(t *testing.T) {
	o := Opener{WSL: true, LookPath: fakeLookPath("explorer.exe", "wslpath"), Timeout: 50 * time.Millisecond,
		Output: func(ctx context.Context, _ []string) ([]byte, error) {
			<-ctx.Done() // a hung interop call
			return nil, ctx.Err()
		}}
	start := time.Now()
	if _, err := o.Command(context.Background(), "/home/u/r.html"); err == nil {
		t.Fatal("hung wslpath did not fail")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("Command took %v despite a 50ms timeout", d)
	}
}

// TestOpenRuns runs real (temporary) opener scripts: the argv reaches the
// program untouched by any shell, explorer.exe's exit 1 counts as success,
// and a hanging opener is killed at the timeout.
func TestOpenRuns(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "args")
	script := func(name, body string) string {
		p := filepath.Join(dir, name)
		must(t, os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755))
		return p
	}
	scripts := map[string]string{
		"xdg-open":     script("xdg-open", `printf '%s\n' "$@" > "`+out+`"`),
		"explorer.exe": script("explorer.exe", `printf '%s\n' "$@" > "`+out+`"; exit 1`),
		"wslpath":      script("wslpath", `printf '\\\\wsl.localhost\\U\\r.html\n'`),
		"wslview":      script("wslview", `exec sleep 30`),
	}
	look := func(have ...string) func(string) (string, error) {
		return func(n string) (string, error) {
			if slices.Contains(have, n) {
				return scripts[n], nil
			}
			return "", exec.ErrNotFound
		}
	}
	target := `/tmp/x $(touch pwned) ; "q".html`
	ctx := context.Background()

	must(t, Opener{LookPath: look("xdg-open")}.Open(ctx, target))
	if b, _ := os.ReadFile(out); string(b) != target+"\n" {
		t.Errorf("xdg-open got args %q, want %q verbatim", b, target)
	}
	if _, err := os.Stat("pwned"); err == nil {
		os.Remove("pwned")
		t.Error("target was evaluated by a shell")
	}

	must(t, Opener{WSL: true, LookPath: look("explorer.exe", "wslpath")}.Open(ctx, "/tmp/r.html"))
	if b, _ := os.ReadFile(out); string(b) != `\\wsl.localhost\U\r.html`+"\n" {
		t.Errorf("explorer.exe got %q", b)
	}

	start := time.Now()
	err := Opener{WSL: true, LookPath: look("wslview"), Timeout: 200 * time.Millisecond}.Open(ctx, "/tmp/r.html")
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Errorf("hanging wslview: %v, want a timeout", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("Open took %v, want about the 200ms timeout", d)
	}

	if err := (Opener{LookPath: look()}).Open(ctx, "/tmp/r.html"); !errors.Is(err, ErrNoOpener) {
		t.Errorf("no opener: %v", err)
	}
}

func TestDetectWSL(t *testing.T) {
	files := func(m map[string]string) func(string) ([]byte, error) {
		return func(p string) ([]byte, error) {
			if s, ok := m[p]; ok {
				return []byte(s), nil
			}
			return nil, os.ErrNotExist
		}
	}
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	for _, tc := range []struct {
		env   map[string]string
		files map[string]string
		want  bool
	}{
		{env: map[string]string{"WSL_DISTRO_NAME": "Ubuntu-24.04"}, want: true},
		{env: map[string]string{"WSL_INTEROP": "/run/WSL/1_interop"}, want: true},
		{files: map[string]string{"/proc/sys/kernel/osrelease": "6.6.87.2-microsoft-standard-WSL2"}, want: true},
		{files: map[string]string{"/proc/version": "Linux version 5.15 (Microsoft@Microsoft.com)"}, want: true},
		{files: map[string]string{"/proc/sys/kernel/osrelease": "7.0.0-44-generic", "/proc/version": "Linux version 7.0.0"}, want: false},
	} {
		if got := DetectWSL(env(tc.env), files(tc.files)); got != tc.want {
			t.Errorf("DetectWSL(%v, %v) = %v, want %v", tc.env, tc.files, got, tc.want)
		}
	}
}
