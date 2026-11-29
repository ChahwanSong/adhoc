package doctor

import (
	"context"
	"fmt"
	"io/fs"
	"os/exec"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/paths"
	"github.com/ChahwanSong/adhoc/internal/remote"
)

// fakeEnv is an in-memory machine for the checks.
type fakeEnv struct {
	mu    sync.Mutex
	vars  map[string]string
	files map[string]string
	dirs  map[string]bool
	// cmds maps a command name to its behaviour; a missing name is "not
	// found".
	cmds  map[string]func(ctx context.Context, args []string) ([]byte, error)
	calls []string
	free  uint64
	sess  []Session
	// readOnly paths fail Access(write).
	readOnly map[string]bool
	// inv/invErr answer LoadInventory; invCalls records its arguments.
	inv      remote.Inventory
	invErr   error
	invCalls []string
}

const (
	procVersionLinux = "Linux version 6.8.0-49-generic (buildd@lcy02) (gcc 13.2.0) #49-Ubuntu SMP\n"
	procVersionWSL2  = "Linux version 6.6.87.2-microsoft-standard-WSL2 (root@439a258ad544) (gcc (GCC) 11.2.0) #1 SMP\n"
	osRelease        = "NAME=\"Ubuntu\"\nPRETTY_NAME=\"Ubuntu 24.04.1 LTS\"\n"
	meminfoText      = "MemTotal:       16000000 kB\nMemFree:  1000 kB\nMemAvailable:   12000000 kB\n"
)

func newFake(wsl bool) *fakeEnv {
	f := &fakeEnv{
		vars: map[string]string{
			"HOME": "/home/u", "USER": "u", "LANG": "C.UTF-8", "TERM": "xterm-256color", "COLORTERM": "truecolor",
		},
		files: map[string]string{
			"/proc/version":   procVersionLinux,
			"/etc/os-release": osRelease,
			"/proc/meminfo":   meminfoText,
			"/proc/1/comm":    "systemd\n",
			"/proc/mounts":    "/dev/sda1 / ext4 rw 0 0\ntmpfs /tmp tmpfs rw 0 0\n",
			"/h/data/plugin/.claude-plugin/plugin.json": `{"name":"adhoc","version":"v0.3.0"}`,
			"/h/data/plugin/bin/adhoc":                  "",
		},
		dirs: map[string]bool{"/h/state": true, "/h/run": true},
		cmds: map[string]func(context.Context, []string) ([]byte, error){
			"tmux":   func(context.Context, []string) ([]byte, error) { return []byte("tmux 3.4\n"), nil },
			"claude": func(context.Context, []string) ([]byte, error) { return []byte("2.1.332 (Claude Code)\n"), nil },
			// OpenSSH prints its version on stderr: stdout is empty.
			"ssh": func(context.Context, []string) ([]byte, error) { return nil, nil },
		},
		free: 50 << 30,
	}
	if wsl {
		f.files["/proc/version"] = procVersionWSL2
		f.files[interopFile] = "enabled\ninterpreter /init\n"
		f.vars["WSL_DISTRO_NAME"] = "Ubuntu-24.04"
		f.vars["WT_SESSION"] = "abc"
		f.cmds["wsl.exe"] = func(context.Context, []string) ([]byte, error) {
			return utf16le("WSL version: 2.5.10.0\r\nKernel version: 6.6.87.2-1\r\n"), nil
		}
		f.cmds["cmd.exe"] = func(context.Context, []string) ([]byte, error) { return []byte("C:\\Users\\U\r\n"), nil }
		f.cmds["wslpath"] = func(_ context.Context, args []string) ([]byte, error) {
			if len(args) == 2 && args[1] == `C:\Users\U` {
				return []byte("/mnt/c/Users/U\n"), nil
			}
			return nil, &ExitError{Code: 1, Stderr: []byte("bad path")}
		}
		f.dirs["/mnt/c/Users/U"] = true
		f.files["/mnt/c/Users/U/.wslconfig"] = "[general]\ninstanceIdleTimeout=-1\n"
	}
	return f
}

func (f *fakeEnv) env() Env {
	p, err := paths.Resolve(func(k string) string {
		switch k {
		case "HOME":
			return "/home/u"
		case "ADHOC_HOME":
			return "/h"
		case "ADHOC_SOCKET":
			return "adhoc-test-doctor"
		case "ADHOC_CLAUDE_HOME":
			return "/home/u/.claude"
		}
		return ""
	})
	if err != nil {
		panic(err)
	}
	return Env{
		Getenv: func(k string) string {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.vars[k]
		},
		Environ: func() []string {
			f.mu.Lock()
			defer f.mu.Unlock()
			var out []string
			for k, v := range f.vars {
				out = append(out, k+"="+v)
			}
			return out
		},
		ReadFile: func(name string) ([]byte, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			if s, ok := f.files[name]; ok {
				return []byte(s), nil
			}
			return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
		},
		Exec: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			f.mu.Lock()
			f.calls = append(f.calls, strings.TrimSpace(name+" "+strings.Join(args, " ")))
			run := f.cmds[name]
			f.mu.Unlock()
			if run == nil {
				return nil, &exec.Error{Name: name, Err: exec.ErrNotFound}
			}
			return run(ctx, args)
		},
		Glob: func(pattern string) ([]string, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			var out []string
			for _, set := range []map[string]bool{f.dirs, keys(f.files)} {
				for name := range set {
					if ok, _ := path.Match(pattern, name); ok {
						out = append(out, name)
					}
				}
			}
			return out, nil
		},
		Stat: func(name string) (fs.FileInfo, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.dirs[name] {
				return fakeInfo{name: path.Base(name), dir: true}, nil
			}
			if _, ok := f.files[name]; ok {
				return fakeInfo{name: path.Base(name)}, nil
			}
			return nil, &fs.PathError{Op: "stat", Path: name, Err: fs.ErrNotExist}
		},
		DiskFree: func(string) (uint64, error) { return f.free, nil },
		Access: func(name string, mode uint32) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			_, isFile := f.files[name]
			switch {
			case !f.dirs[name] && !isFile:
				return fs.ErrNotExist
			case mode&accessWrite != 0 && f.readOnly[name]:
				return fs.ErrPermission
			}
			return nil
		},
		LoadInventory: func(sshConfig, hostsTOML string) (remote.Inventory, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.invCalls = append(f.invCalls, sshConfig+"|"+hostsTOML)
			return f.inv, f.invErr
		},
		Sessions: func(context.Context) ([]Session, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.sess, nil
		},
		Paths:   p,
		Config:  config.Default(),
		Version: "v0.3.0",
	}
}

func (f *fakeEnv) called() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func keys(m map[string]string) map[string]bool {
	out := make(map[string]bool, len(m))
	for k := range m {
		out[k] = true
	}
	return out
}

type fakeInfo struct {
	name string
	dir  bool
}

func (i fakeInfo) Name() string { return i.name }
func (i fakeInfo) Size() int64  { return 0 }
func (i fakeInfo) Mode() fs.FileMode {
	return map[bool]fs.FileMode{true: fs.ModeDir | 0o755, false: 0o644}[i.dir]
}
func (i fakeInfo) ModTime() time.Time { return time.Time{} }
func (i fakeInfo) IsDir() bool        { return i.dir }
func (i fakeInfo) Sys() any           { return nil }

func utf16le(s string) []byte { return encodeUTF16LE(s, false) }

func byID(checks []Check) map[string]Check {
	m := make(map[string]Check, len(checks))
	for _, c := range checks {
		m[c.ID] = c
	}
	return m
}

func describe(c Check) string {
	return fmt.Sprintf("%s=%s (%s | %s)", c.ID, c.Status, c.Detail, c.Hint)
}
