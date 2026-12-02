package claude

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	maxClaudeJSONSize  = 50 << 20
	maxSessionFileSize = 1 << 20
)

// FindTranscript looks for <claudeHome>/projects/*/<uuid>.jsonl and returns
// its path. The same uuid used from two directories leaves two files; the
// most recently modified one wins.
func FindTranscript(claudeHome, uuid string) (path string, ok bool) {
	if uuid == "" || strings.ContainsAny(uuid, `*?[\/`) {
		return "", false
	}
	matches, err := filepath.Glob(filepath.Join(claudeHome, "projects", "*", uuid+".jsonl"))
	if err != nil {
		return "", false
	}
	var newest time.Time
	for _, m := range matches {
		fi, err := os.Stat(m)
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		if path == "" || fi.ModTime().After(newest) {
			path, newest = m, fi.ModTime()
		}
	}
	return path, path != ""
}

// IsTrusted reports whether claude will start in dir without its trust
// dialog, from projects[<path>].hasTrustDialogAccepted in the claude.json
// file at claudeJSON. Like claude, it checks dir and then its ancestors up
// to and including the git root (the nearest directory holding a .git dir
// or file, so worktrees count); only outside a git repository does the
// walk go up to "/". A trusted ancestor covers its subfolders even when a
// subfolder's own entry says false (testdata/fixtures/identity: proj2/sub),
// so any true entry on that path wins. A missing file yields (false, nil).
// Files larger than 50MB are rejected with an error rather than loaded.
func IsTrusted(claudeJSON, dir string) (bool, error) {
	fi, err := os.Stat(claudeJSON)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if fi.Size() > maxClaudeJSONSize {
		return false, fmt.Errorf("claude: %s is larger than 50MB", claudeJSON)
	}
	data, err := os.ReadFile(claudeJSON)
	if err != nil {
		return false, err
	}
	var cfg struct {
		Projects map[string]struct {
			HasTrustDialogAccepted bool `json:"hasTrustDialogAccepted"`
		} `json:"projects"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return false, fmt.Errorf("claude: parse %s: %w", claudeJSON, err)
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return false, err
	}
	root := gitRoot(abs)
	for d := abs; ; {
		if cfg.Projects[d].HasTrustDialogAccepted {
			return true, nil
		}
		parent := filepath.Dir(d)
		if d == root || parent == d {
			return false, nil
		}
		d = parent
	}
}

// gitRoot returns the nearest of dir and its ancestors that contains a
// .git entry, or "" when there is none.
func gitRoot(dir string) string {
	for d := dir; ; {
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			return d
		}
		parent := filepath.Dir(d)
		if parent == d {
			return ""
		}
		d = parent
	}
}

// ProcStatus is the subset of a ~/.claude/sessions/<pid>.json file adhoc
// uses (see testdata/fixtures/identity/sessions-pid-*.json).
type ProcStatus struct {
	PID        int    // "pid"
	SessionID  string // "sessionId"
	Name       string // "name"
	Status     string // "status": "idle" | "busy" | "waiting" (unknown values kept verbatim)
	WaitingFor string // "waitingFor", e.g. "permission prompt"; "" when absent
	Kind       string // "kind", e.g. "interactive"
	// TmuxPane is the pane id parsed from "tmux" ("id:@9.%9" -> "%9"); ""
	// when absent or unparsable.
	TmuxPane  string
	Cwd       string    // "cwd"
	ProcStart string    // "procStart": /proc/<pid>/stat field 22 as a decimal string
	UpdatedAt time.Time // "updatedAt" (Unix milliseconds)
}

type sessionFile struct {
	PID        int             `json:"pid"`
	SessionID  string          `json:"sessionId"`
	Name       string          `json:"name"`
	Status     string          `json:"status"`
	WaitingFor *string         `json:"waitingFor"`
	Kind       string          `json:"kind"`
	Tmux       string          `json:"tmux"`
	Cwd        string          `json:"cwd"`
	ProcStart  json.RawMessage `json:"procStart"`
	UpdatedAt  int64           `json:"updatedAt"`
}

// ReadSessionsDir parses every *.json file in dir, skipping unparsable
// files. A missing dir yields (nil, nil). Results are sorted by PID.
func ReadSessionsDir(dir string) ([]ProcStatus, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []ProcStatus
	for _, e := range entries {
		if !e.Type().IsRegular() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		ps, ok := readSessionFile(filepath.Join(dir, e.Name()))
		if ok {
			out = append(out, ps)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].PID < out[j].PID })
	return out, nil
}

// sessionsFresh: SessionsReader re-reads a file modified this recently
// even when its size and time look unchanged, so a coarse file system
// clock (one rewrite of "busy" to "idle" within the same tick, same size)
// cannot hide a change.
const sessionsFresh = 2 * time.Second

// SessionsReader is ReadSessionsDir with a parse cache, for the daemon's
// status loop that reads the sessions dir every tick: a file whose size
// and modification time are unchanged since the last Read, and older than
// sessionsFresh, is not opened again. It is not safe for concurrent use.
type SessionsReader struct {
	files map[string]cachedSession
}

type cachedSession struct {
	size int64
	mod  time.Time
	ps   ProcStatus
	ok   bool
}

// Read is ReadSessionsDir(dir) at time now.
func (r *SessionsReader) Read(dir string, now time.Time) ([]ProcStatus, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		clear(r.files)
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if r.files == nil {
		r.files = map[string]cachedSession{}
	}
	seen := make(map[string]bool, len(entries))
	var out []ProcStatus
	for _, e := range entries {
		if !e.Type().IsRegular() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue // removed since ReadDir
		}
		path := filepath.Join(dir, e.Name())
		seen[path] = true
		c, hit := r.files[path]
		if !hit || c.size != fi.Size() || !c.mod.Equal(fi.ModTime()) || now.Sub(fi.ModTime()) < sessionsFresh {
			c = cachedSession{size: fi.Size(), mod: fi.ModTime()}
			c.ps, c.ok = readSessionFile(path)
			r.files[path] = c
		}
		if c.ok {
			out = append(out, c.ps)
		}
	}
	maps.DeleteFunc(r.files, func(path string, _ cachedSession) bool { return !seen[path] })
	sort.SliceStable(out, func(i, j int) bool { return out[i].PID < out[j].PID })
	return out, nil
}

func readSessionFile(path string) (ProcStatus, bool) {
	fi, err := os.Stat(path)
	if err != nil || fi.Size() > maxSessionFileSize {
		return ProcStatus{}, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ProcStatus{}, false
	}
	var f sessionFile
	if err := json.Unmarshal(data, &f); err != nil || f.PID <= 0 {
		return ProcStatus{}, false
	}
	ps := ProcStatus{
		PID:       f.PID,
		SessionID: f.SessionID,
		Name:      f.Name,
		Status:    f.Status,
		Kind:      f.Kind,
		TmuxPane:  paneFromTmux(f.Tmux),
		Cwd:       f.Cwd,
		ProcStart: rawScalar(f.ProcStart),
	}
	if f.WaitingFor != nil {
		ps.WaitingFor = *f.WaitingFor
	}
	if f.UpdatedAt > 0 {
		ps.UpdatedAt = time.UnixMilli(f.UpdatedAt)
	}
	return ps, true
}

// paneFromTmux extracts "%9" from claude's "<session>:@9.%9" value.
func paneFromTmux(v string) string {
	i := strings.LastIndexByte(v, '.')
	if i < 0 {
		return ""
	}
	pane := v[i+1:]
	if len(pane) < 2 || pane[0] != '%' {
		return ""
	}
	if _, err := strconv.Atoi(pane[1:]); err != nil {
		return ""
	}
	return pane
}

// rawScalar returns a JSON string's value, or a JSON number's literal text,
// so procStart parses whether claude writes "123" or 123.
func rawScalar(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var n json.Number
	if json.Unmarshal(raw, &n) == nil {
		return n.String()
	}
	return ""
}

// ProcStartMatches reports whether process pid exists and field 22
// (starttime) of /proc/<pid>/stat equals procStart. Fields are counted after
// the last ')' because the comm field may contain spaces and parentheses.
func ProcStartMatches(pid int, procStart string) bool {
	procStart = strings.TrimSpace(procStart)
	if pid <= 0 || procStart == "" {
		return false
	}
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return false
	}
	i := bytes.LastIndexByte(data, ')')
	if i < 0 {
		return false
	}
	// After ')' the first field is field 3 (state), so field 22 is index 19.
	fields := strings.Fields(string(data[i+1:]))
	return len(fields) > 19 && fields[19] == procStart
}

// ProcRunning reports whether pid is the process started at procStart
// (ProcStartMatches) and has not exited: a zombie waiting to be reaped
// counts as gone.
func ProcRunning(pid int, procStart string) bool {
	if !ProcStartMatches(pid, procStart) {
		return false
	}
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return false
	}
	i := bytes.LastIndexByte(data, ')')
	if i < 0 {
		return false
	}
	fields := strings.Fields(string(data[i+1:]))
	return len(fields) > 0 && fields[0] != "Z" && fields[0] != "X"
}

// ProcExe is the executable process pid runs (the /proc/<pid>/exe link,
// without the " (deleted)" the kernel adds once the file was
// replaced, as an update of claude does); "" when it cannot be read.
// Together with the start time it tells a process adhoc recorded from
// one that exec'd another program since.
func ProcExe(pid int) string {
	if pid <= 0 {
		return ""
	}
	exe, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
	if err != nil {
		return ""
	}
	return strings.TrimSuffix(exe, " (deleted)")
}

// SameProgram reports whether pid, started at procStart and running exe
// when it was recorded, still is that process running that program: the
// check before adhoc signals a process it recorded earlier.
func SameProgram(pid int, procStart, exe string) bool {
	return exe != "" && ProcRunning(pid, procStart) && ProcExe(pid) == exe
}

// BootID identifies the running boot (/proc/sys/kernel/random/boot_id;
// "" when unknown). Process start times count from boot: a pid and start
// time recorded in an earlier boot may name a process of this one.
func BootID() string {
	b, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}
