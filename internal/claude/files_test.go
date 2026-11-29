package claude

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const fixtureDir = "../../testdata/fixtures/identity"

func TestFindTranscript(t *testing.T) {
	home := t.TempDir()
	const u = "b590fbd8-5d77-46a3-9ea7-7f685029144a"
	if _, ok := FindTranscript(home, u); ok {
		t.Fatal("found transcript in empty home")
	}
	dir := filepath.Join(home, "projects", "-x-y")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(dir, u+".jsonl")
	if err := os.WriteFile(want, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, ok := FindTranscript(home, u)
	if !ok || got != want {
		t.Errorf("FindTranscript = %q, %v; want %q", got, ok, want)
	}
	for _, bad := range []string{"", "*", "../x", "b590fbd8-*"} {
		if p, ok := FindTranscript(home, bad); ok {
			t.Errorf("FindTranscript(%q) = %q, want no match", bad, p)
		}
	}
}

func TestFindTranscriptPrefersNewest(t *testing.T) {
	home := t.TempDir()
	const u = "11111111-2222-3333-4444-555555555555"
	write := func(slug string, mtime time.Time) string {
		dir := filepath.Join(home, "projects", slug)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, u+".jsonl")
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, mtime, mtime); err != nil {
			t.Fatal(err)
		}
		return p
	}
	newest := write("-b", time.Now())
	write("-a", time.Now().Add(-time.Hour))
	if got, _ := FindTranscript(home, u); got != newest {
		t.Errorf("FindTranscript = %q, want newest %q", got, newest)
	}
}

func writeJSON(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestIsTrustedAncestor(t *testing.T) {
	f := filepath.Join(t.TempDir(), ".claude.json")
	writeJSON(t, f, `{"projects":{"/a":{"hasTrustDialogAccepted":true},"/n":{"hasTrustDialogAccepted":false}}}`)
	tests := map[string]bool{"/a": true, "/a/b/c": true, "/z": false, "/": false, "/n/x": false, "/ab": false}
	for dir, want := range tests {
		got, err := IsTrusted(f, dir)
		if err != nil || got != want {
			t.Errorf("IsTrusted(%q) = %v, %v; want %v", dir, got, err, want)
		}
	}
}

// TestIsTrustedStopsAtGitRoot: like claude, trust of an ancestor above the
// git root does not cover a repository (a .git file, as in a worktree,
// counts too).
func TestIsTrustedStopsAtGitRoot(t *testing.T) {
	base := t.TempDir()
	mk := func(rel string) string {
		p := filepath.Join(base, rel)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	mk("repo/.git")
	mk("repo/sub/deeper")
	mk("plain/sub")
	mk("wt/sub")
	writeJSON(t, filepath.Join(base, "wt", ".git"), "gitdir: /elsewhere\n")
	mk("trusted-repo/.git")
	mk("trusted-repo/sub")
	f := filepath.Join(t.TempDir(), ".claude.json")
	writeJSON(t, f, fmt.Sprintf(`{"projects":{%q:{"hasTrustDialogAccepted":true},%q:{"hasTrustDialogAccepted":true}}}`,
		base, filepath.Join(base, "trusted-repo")))
	tests := map[string]bool{
		"repo":             false, // trusted parent is above the git root
		"repo/sub/deeper":  false,
		"wt/sub":           false,
		"plain/sub":        true, // no git root: inherited from base
		"trusted-repo/sub": true, // the git root itself is trusted
		"":                 true,
	}
	for rel, want := range tests {
		dir := filepath.Join(base, rel)
		got, err := IsTrusted(f, dir)
		if err != nil || got != want {
			t.Errorf("IsTrusted(%q) = %v, %v; want %v", rel, got, err, want)
		}
	}
}

func TestIsTrustedFixture(t *testing.T) {
	f := filepath.Join(fixtureDir, "claude-json-projects-trust-subset.json")
	base := "/home/user/.claude/jobs/1eda59e7/tmp/spike-identity/"
	tests := map[string]bool{
		base + "proj2":                     true,
		base + "proj2/sub":                 true, // own entry false, inherits from proj2 (spike evidence)
		base + "proj2/sub/deeper":          true,
		base + "fresh_A.b c+한글/x":          true,
		base + "other":                     false,
		"/home/user/.claude/jobs/1eda59e7": false,
	}
	for dir, want := range tests {
		got, err := IsTrusted(f, dir)
		if err != nil || got != want {
			t.Errorf("IsTrusted(%q) = %v, %v; want %v", dir, got, err, want)
		}
	}
}

func TestIsTrustedMissingAndInvalid(t *testing.T) {
	dir := t.TempDir()
	if ok, err := IsTrusted(filepath.Join(dir, "nope.json"), "/a"); ok || err != nil {
		t.Errorf("missing file: %v, %v; want false, nil", ok, err)
	}
	bad := filepath.Join(dir, "bad.json")
	writeJSON(t, bad, "{not json")
	if _, err := IsTrusted(bad, "/a"); err == nil {
		t.Error("invalid JSON: want error")
	}
}

func TestIsTrustedRejectsHugeFile(t *testing.T) {
	f := filepath.Join(t.TempDir(), "huge.json")
	fh, err := os.Create(f)
	if err != nil {
		t.Fatal(err)
	}
	// Sparse file: no disk use, but Stat reports > 50MB.
	if err := fh.Truncate(maxClaudeJSONSize + 1); err != nil {
		t.Fatal(err)
	}
	fh.Close()
	if _, err := IsTrusted(f, "/a"); err == nil || !strings.Contains(err.Error(), "50MB") {
		t.Errorf("err = %v, want size error", err)
	}
}

func TestReadSessionsDir(t *testing.T) {
	dir := t.TempDir()
	matches, err := filepath.Glob(filepath.Join(fixtureDir, "sessions-pid-*.json"))
	if err != nil || len(matches) != 5 {
		t.Fatalf("fixtures: %v %v", matches, err)
	}
	for _, m := range matches {
		data, err := os.ReadFile(m)
		if err != nil {
			t.Fatal(err)
		}
		writeJSON(t, filepath.Join(dir, filepath.Base(m)), string(data))
	}
	writeJSON(t, filepath.Join(dir, "garbage.json"), "{truncated")
	writeJSON(t, filepath.Join(dir, "nopid.json"), `{"status":"idle"}`)
	writeJSON(t, filepath.Join(dir, "1.abc.key"), "secret")
	writeJSON(t, filepath.Join(dir, "42.json"),
		`{"pid":42,"procStart":12345,"status":"idle","waitingFor":null,"tmux":"garbled"}`)

	got, err := ReadSessionsDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 6 {
		t.Fatalf("got %d entries, want 6: %+v", len(got), got)
	}
	if got[0].PID != 42 || got[0].ProcStart != "12345" || got[0].TmuxPane != "" || got[0].WaitingFor != "" {
		t.Errorf("numeric procStart / bad tmux entry: %+v", got[0])
	}
	counts := map[string]int{}
	for _, ps := range got[1:] {
		counts[ps.Status]++
		if ps.PID != 1093912 || ps.SessionID != "b590fbd8-5d77-46a3-9ea7-7f685029144a" ||
			ps.Name != "spike-identity" || ps.Kind != "interactive" || ps.TmuxPane != "%9" ||
			ps.ProcStart != "13133407" || ps.Cwd != "/home/user/.claude/jobs/1eda59e7/tmp/spike-identity/proj2" {
			t.Errorf("unexpected entry %+v", ps)
		}
		if ps.UpdatedAt.Year() < 2026 {
			t.Errorf("UpdatedAt not parsed: %v", ps.UpdatedAt)
		}
		if ps.Status == "waiting" {
			if ps.WaitingFor != "permission prompt" {
				t.Errorf("WaitingFor = %q", ps.WaitingFor)
			}
			if want := time.UnixMilli(1795877120469); !ps.UpdatedAt.Equal(want) {
				t.Errorf("UpdatedAt = %v, want %v", ps.UpdatedAt, want)
			}
		} else if ps.WaitingFor != "" {
			t.Errorf("WaitingFor = %q for status %s", ps.WaitingFor, ps.Status)
		}
	}
	if counts["idle"] != 2 || counts["busy"] != 2 || counts["waiting"] != 1 {
		t.Errorf("status counts = %v", counts)
	}
}

func TestReadSessionsDirMissing(t *testing.T) {
	got, err := ReadSessionsDir(filepath.Join(t.TempDir(), "nope"))
	if got != nil || err != nil {
		t.Errorf("ReadSessionsDir(missing) = %v, %v; want nil, nil", got, err)
	}
}

// TestSessionsReaderCache: SessionsReader answers like ReadSessionsDir,
// skips files unchanged since the last Read (size and mtime) once they
// are older than sessionsFresh, re-reads changed or recent ones and
// forgets removed ones.
func TestSessionsReaderCache(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "7.json")
	old := time.Now().Add(-time.Minute).Truncate(time.Second)
	write := func(status string, mod time.Time) {
		t.Helper()
		writeJSON(t, path, `{"pid":7,"procStart":"1","status":"`+status+`"}`)
		if err := os.Chtimes(path, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
	var r SessionsReader
	read := func() string {
		t.Helper()
		got, err := r.Read(dir, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		want, _ := ReadSessionsDir(dir)
		if len(got) == 0 {
			if len(want) != 0 {
				t.Fatalf("Read = none, ReadSessionsDir = %+v", want)
			}
			return ""
		}
		return got[0].Status
	}

	write("busy", old)
	if s := read(); s != "busy" {
		t.Fatalf("first read = %q", s)
	}
	// Same size and mtime, old: the cached parse stands (this is the
	// read it saves; a real writer always moves the mtime).
	write("idle", old)
	if s := read(); s != "busy" {
		t.Errorf("unchanged old file re-read: %q", s)
	}
	// A new mtime is a change.
	write("idle", old.Add(time.Second))
	if s := read(); s != "idle" {
		t.Errorf("after mtime change = %q, want idle", s)
	}
	// A recent file is always re-read, even with the same size and mtime.
	recent := time.Now().Truncate(time.Second)
	write("busy", recent)
	read()
	write("idle", recent)
	if s := read(); s != "idle" {
		t.Errorf("recent same-size rewrite = %q, want idle", s)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if s := read(); s != "" || len(r.files) != 0 {
		t.Errorf("after remove: %q, cache %v", s, r.files)
	}
	if got, err := r.Read(filepath.Join(dir, "nope"), time.Now()); got != nil || err != nil {
		t.Errorf("missing dir = %v, %v", got, err)
	}
}

func TestPaneFromTmux(t *testing.T) {
	tests := map[string]string{
		"id:@9.%9": "%9", "spike:@1.%12": "%12", "": "", "x:@1": "", "x:@1.%": "", "x:@1.%a": "", "x:@1.9": "",
	}
	for in, want := range tests {
		if got := paneFromTmux(in); got != want {
			t.Errorf("paneFromTmux(%q) = %q, want %q", in, got, want)
		}
	}
}

// ownStart reads field 22 of /proc/self/stat independently of the code
// under test (comm of a Go test binary has no spaces).
func ownStart(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		t.Skip("no /proc")
	}
	fields := strings.Fields(string(data[bytes.LastIndexByte(data, ')')+1:]))
	return fields[19]
}

func TestProcStatusStaleIgnored(t *testing.T) {
	start := ownStart(t)
	pid := os.Getpid()
	if !ProcStartMatches(pid, start) {
		t.Errorf("ProcStartMatches(self, %s) = false", start)
	}
	if !ProcStartMatches(pid, " "+start+" ") {
		t.Error("surrounding space should be ignored")
	}
	if ProcStartMatches(pid, start+"1") {
		t.Error("wrong start matched")
	}
	if ProcStartMatches(pid, "") {
		t.Error("empty start matched")
	}
	if ProcStartMatches(0, start) || ProcStartMatches(-1, start) {
		t.Error("invalid pid matched")
	}
	// pid_max is at most 2^22, so this pid never exists.
	if ProcStartMatches(1<<23, start) {
		t.Error("nonexistent pid matched")
	}
}
