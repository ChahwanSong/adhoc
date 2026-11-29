package gitx

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestCommit(t *testing.T) {
	repo := newRepo(t)
	write(t, filepath.Join(repo, "a.txt"), "changed\n")
	write(t, filepath.Join(repo, "new.txt"), "new\n")

	msg := "커밋 제목\n\n본문 with -dash and \"quotes\"\n"
	if err := Commit(tctx(t), repo, msg, true); err != nil {
		t.Fatal(err)
	}
	if got := g(t, repo, "log", "-1", "--format=%B"); got != strings.TrimSpace(msg) {
		t.Errorf("message = %q", got)
	}
	st := mustStatus(t, repo)
	if st.Unstaged != 0 || st.Staged != 0 || st.Untracked != 1 {
		t.Errorf("after commit -a: %+v (new files must not be added)", st)
	}

	if err := Commit(tctx(t), repo, "nothing", false); err == nil || !strings.Contains(err.Error(), "nothing") {
		t.Errorf("empty commit: err = %v", err)
	}
	if err := Commit(tctx(t), repo, "  \n", true); err == nil {
		t.Error("blank message accepted")
	}

	g(t, repo, "add", "new.txt")
	if err := Commit(tctx(t), repo, "staged only", false); err != nil {
		t.Fatal(err)
	}
	if st := mustStatus(t, repo); st.Dirty() {
		t.Errorf("after staged commit: %+v", st)
	}
}

func TestPushSetsUpstream(t *testing.T) {
	repo := newRepo(t)
	bare := newRemote(t, repo)
	g(t, repo, "checkout", "-q", "-b", "topic")
	commitFile(t, repo, "t.txt", "t\n", "topic work")
	if st := mustStatus(t, repo); st.Upstream != "" {
		t.Fatalf("topic already has upstream %q", st.Upstream)
	}
	if err := Push(tctx(t), repo, ""); err != nil {
		t.Fatal(err)
	}
	st := mustStatus(t, repo)
	if st.Upstream != "origin/topic" || st.Ahead != 0 {
		t.Errorf("after push: %+v", st)
	}
	if got, want := g(t, bare, "rev-parse", "refs/heads/topic"), st.Head; got != want {
		t.Errorf("remote topic = %s, want %s", got, want)
	}

	// A diverged remote is never overwritten (no force).
	other := filepath.Join(t.TempDir(), "other")
	g(t, repo, "clone", "-q", "-b", "topic", bare, other)
	commitFile(t, other, "o.txt", "o\n", "other")
	g(t, other, "push", "-q")
	commitFile(t, repo, "r.txt", "r\n", "mine")
	if err := Push(tctx(t), repo, "origin"); err == nil || !strings.Contains(err.Error(), "rejected") {
		t.Errorf("non-fast-forward push: err = %v, want rejection", err)
	}
	if got := g(t, bare, "log", "-1", "--format=%s", "topic"); got != "other" {
		t.Errorf("remote topic overwritten: tip %q", got)
	}

	g(t, repo, "checkout", "-q", "--detach")
	if err := Push(tctx(t), repo, ""); err == nil || !strings.Contains(err.Error(), "detached") {
		t.Errorf("detached push: err = %v", err)
	}
	if err := Push(tctx(t), repo, "--force"); err == nil {
		t.Error("option-like remote accepted")
	}
}

// fakeTool writes an executable shell script into a fresh directory that
// is prepended to PATH, and returns that directory.
func fakeTool(t *testing.T, name, script string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dir
}

func TestPushSSHBatchMode(t *testing.T) {
	repo := newRepo(t)
	g(t, repo, "remote", "add", "origin", "ssh://git@internal.example.invalid/team/repo.git")
	log := filepath.Join(t.TempDir(), "ssh-args")
	fakeTool(t, "ssh", `echo "$@" > '`+log+`'
echo "Permission denied (publickey)." >&2
exit 255
`)
	start := time.Now()
	err := Push(tctx(t), repo, "")
	if err == nil || !strings.Contains(err.Error(), "Permission denied") {
		t.Errorf("err = %v, want the ssh auth error", err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("push took %v", d)
	}
	args, _ := os.ReadFile(log)
	if !strings.Contains(string(args), "BatchMode=yes") || !strings.Contains(string(args), "internal.example.invalid") {
		t.Errorf("ssh args = %q, want BatchMode=yes", args)
	}

	t.Run("user ssh command kept", func(t *testing.T) {
		g(t, repo, "config", "core.sshCommand", "ssh -i /keys/work")
		if err := Push(tctx(t), repo, ""); err == nil {
			t.Fatal("push succeeded")
		}
		args, _ := os.ReadFile(log)
		if !strings.HasPrefix(string(args), "-i /keys/work -o BatchMode=yes") {
			t.Errorf("ssh args = %q", args)
		}
	})
}

func TestPushHTTPNoPrompt(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("WWW-Authenticate", `Basic realm="internal git"`)
		http.Error(w, "auth required", http.StatusUnauthorized)
	}))
	defer srv.Close()

	repo := newRepo(t)
	g(t, repo, "remote", "add", "origin", srv.URL+"/team/repo.git")
	marker := filepath.Join(t.TempDir(), "askpass-ran")
	askpass := filepath.Join(fakeTool(t, "askpass", "touch '"+marker+"'\necho secret\n"), "askpass")
	t.Setenv("GIT_ASKPASS", askpass)
	t.Setenv("SSH_ASKPASS", askpass)

	start := time.Now()
	err := Push(tctx(t), repo, "")
	if err == nil {
		t.Fatal("push to an auth-requiring server succeeded")
	}
	if !strings.Contains(err.Error(), "terminal prompts disabled") && !strings.Contains(err.Error(), "Authentication failed") {
		t.Errorf("err = %v, want an auth error", err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("push took %v", d)
	}
	if exists(marker) {
		t.Error("an askpass program was run")
	}
}

func TestTimeoutKillsProcessGroup(t *testing.T) {
	repo := newRepo(t)
	pidFile := filepath.Join(t.TempDir(), "hook.pid")
	hook := filepath.Join(repo, ".git", "hooks", "pre-commit")
	write(t, hook, "#!/bin/sh\necho $$ > '"+pidFile+"'\nexec sleep 30\n")
	if err := os.Chmod(hook, 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(repo, "a.txt"), "x\n")

	c, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := Commit(c, repo, "hangs", true)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want DeadlineExceeded", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("Commit returned after %v", d)
	}
	data, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("hook never ran: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("hook process %d survived the timeout", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestCommitTimeoutReleasesIndexLock: a commit stopped by its timeout while
// a slow pre-commit hook runs gets SIGTERM first, so git removes
// .git/index.lock instead of leaving the repository locked.
func TestCommitTimeoutReleasesIndexLock(t *testing.T) {
	repo := newRepo(t)
	hook := filepath.Join(repo, ".git", "hooks", "pre-commit")
	write(t, hook, "#!/bin/sh\nsleep 30\n")
	if err := os.Chmod(hook, 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(repo, "a.txt"), "x\n")
	c, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := Commit(c, repo, "slow", true); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want DeadlineExceeded", err)
	}
	if exists(filepath.Join(repo, ".git", "index.lock")) {
		t.Fatal("index.lock left behind")
	}
	g(t, repo, "add", "a.txt") // takes the index lock
}

// TestResolvePush: the push remote follows git's own configuration before
// adhoc's fallback, an existing upstream is never re-pointed, and a missing
// remote is reported before pushing.
func TestResolvePush(t *testing.T) {
	repo := newRepo(t)
	company := filepath.Join(t.TempDir(), "company.git")
	g(t, repo, "init", "-q", "--bare", company)
	g(t, repo, "remote", "add", "company", company)
	g(t, repo, "push", "-q", "-u", "company", "main")
	commitFile(t, repo, "c.txt", "c\n", "one more")

	pt, err := ResolvePush(tctx(t), repo, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if pt.Remote != "company" || pt.Branch != "main" || pt.SetUpstream || pt.Upstream != "company/main" {
		t.Errorf("ResolvePush = %+v, want company, keep upstream", pt)
	}
	if err := Push(tctx(t), repo, ""); err != nil {
		t.Fatalf("push to the only remote, not origin: %v", err)
	}

	fork := filepath.Join(t.TempDir(), "fork.git")
	g(t, repo, "init", "-q", "--bare", fork)
	g(t, repo, "remote", "add", "fork", fork)
	if pt, _ := ResolvePush(tctx(t), repo, "", "fork"); pt.Remote != "company" {
		t.Errorf("fallback beat branch.main.remote: %+v", pt)
	}
	g(t, repo, "config", "remote.pushDefault", "fork")
	if pt, _ := ResolvePush(tctx(t), repo, "", ""); pt.Remote != "fork" || pt.SetUpstream {
		t.Errorf("remote.pushDefault: %+v", pt)
	}
	g(t, repo, "config", "branch.main.pushRemote", "company")
	if pt, _ := ResolvePush(tctx(t), repo, "", ""); pt.Remote != "company" {
		t.Errorf("branch.main.pushRemote: %+v", pt)
	}
	if pt, _ := ResolvePush(tctx(t), repo, "fork", ""); pt.Remote != "fork" {
		t.Errorf("explicit remote: %+v", pt)
	}
	pt, _ = ResolvePush(tctx(t), repo, "fork", "")
	if err := PushBranch(tctx(t), repo, pt); err != nil {
		t.Fatal(err)
	}
	if got := g(t, repo, "rev-parse", "--abbrev-ref", "main@{upstream}"); got != "company/main" {
		t.Errorf("upstream re-pointed to %s", got)
	}
	if _, err := ResolvePush(tctx(t), repo, "nope", ""); err == nil || !strings.Contains(err.Error(), `no remote "nope"`) {
		t.Errorf("missing remote: err = %v", err)
	}

	t.Run("no remote at all", func(t *testing.T) {
		repo := newRepo(t)
		if _, err := ResolvePush(tctx(t), repo, "", ""); err == nil || !strings.Contains(err.Error(), "no remote") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("branch moved since the confirmation", func(t *testing.T) {
		pt, err := ResolvePush(tctx(t), repo, "", "")
		if err != nil {
			t.Fatal(err)
		}
		g(t, repo, "switch", "-q", "-c", "other")
		if err := PushBranch(tctx(t), repo, pt); err == nil || !strings.Contains(err.Error(), "now other") {
			t.Errorf("err = %v, want a moved-branch refusal", err)
		}
	})
}

func TestWithBatchMode(t *testing.T) {
	const o = " -o BatchMode=yes -o ConnectTimeout=20"
	for in, want := range map[string]string{
		"":                       "ssh" + o,
		"ssh":                    "ssh" + o,
		"ssh -i ~/.ssh/work":     "ssh -i ~/.ssh/work" + o,
		"/usr/bin/ssh -p 2222":   "/usr/bin/ssh -p 2222" + o,
		"'/opt/my ssh/ssh'":      "", // quoted path with a space: first field is not ssh
		"'/usr/bin/ssh'":         "'/usr/bin/ssh'" + o,
		"plink -batch":           "",
		"/usr/local/bin/wrapper": "",
		// Windows OpenSSH under WSL takes the same options.
		"ssh.exe": "ssh.exe" + o,
		"/mnt/c/Windows/System32/OpenSSH/ssh.exe": "/mnt/c/Windows/System32/OpenSSH/ssh.exe" + o,
		"env FOO=1 ssh -i k":                      "env FOO=1 ssh -i k" + o,
		"env FOO=1":                               "",
		"env FOO=1 plink":                         "",
	} {
		if got := withBatchMode(in); got != want {
			t.Errorf("withBatchMode(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSSHCommandResolution(t *testing.T) {
	repo := newRepo(t)
	c := tctx(t)
	if got, _ := sshCommand(c, repo); got != "ssh -o BatchMode=yes -o ConnectTimeout=20" {
		t.Errorf("default = %q", got)
	}
	t.Setenv("GIT_SSH", "/usr/bin/plink")
	if got, _ := sshCommand(c, repo); got != "" {
		t.Errorf("GIT_SSH=plink: %q, want no override", got)
	}
	g(t, repo, "config", "core.sshCommand", "ssh -F /etc/work_ssh_config")
	if got, _ := sshCommand(c, repo); got != "ssh -F /etc/work_ssh_config -o BatchMode=yes -o ConnectTimeout=20" {
		t.Errorf("core.sshCommand: %q", got)
	}
	t.Setenv("GIT_SSH_COMMAND", "ssh -v")
	if got, _ := sshCommand(c, repo); got != "ssh -v -o BatchMode=yes -o ConnectTimeout=20" {
		t.Errorf("GIT_SSH_COMMAND: %q", got)
	}

	// A non-ssh GIT_SSH_COMMAND is passed through untouched.
	t.Setenv("GIT_SSH_COMMAND", "my-wrapper")
	if got, _ := sshCommand(c, repo); got != "" {
		t.Errorf("wrapper: %q, want no override", got)
	}
	for _, kv := range env(opts{net: true}) {
		if kv == "GIT_SSH_COMMAND=my-wrapper" {
			return
		}
	}
	t.Error("user GIT_SSH_COMMAND dropped from the environment")
}

func TestEnvNonInteractive(t *testing.T) {
	t.Setenv("LC_ALL", "ko_KR.UTF-8")
	t.Setenv("GIT_DIR", "/elsewhere")
	got := map[string]string{}
	for _, kv := range env(opts{readOnly: true, net: true, sshCmd: "ssh -o BatchMode=yes"}) {
		k, v, _ := strings.Cut(kv, "=")
		if _, dup := got[k]; dup {
			t.Errorf("duplicate %s", k)
		}
		got[k] = v
	}
	for k, want := range map[string]string{
		"LC_ALL": "C", "GIT_TERMINAL_PROMPT": "0", "GIT_ASKPASS": "", "GIT_OPTIONAL_LOCKS": "0",
		"GIT_SSH_COMMAND": "ssh -o BatchMode=yes", "GCM_INTERACTIVE": "never",
	} {
		if v, ok := got[k]; !ok || v != want {
			t.Errorf("%s = %q (set %v), want %q", k, v, ok, want)
		}
	}
	if _, ok := got["GIT_DIR"]; ok {
		t.Error("GIT_DIR leaked")
	}
	for _, kv := range env(opts{}) {
		if strings.HasPrefix(kv, "GIT_OPTIONAL_LOCKS=") {
			t.Error("GIT_OPTIONAL_LOCKS set on a writing call")
		}
	}
}

func TestDiffTruncated(t *testing.T) {
	repo := newRepo(t)
	big := strings.Repeat("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcde\n", DiffMaxBytes/64+1024)
	commitFile(t, repo, "big.txt", big, "big")
	write(t, filepath.Join(repo, "big.txt"), strings.ToUpper(big))
	out, err := Diff(tctx(t), repo, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != DiffMaxBytes+len(DiffTruncatedNote) || !strings.HasSuffix(out, DiffTruncatedNote) {
		t.Errorf("diff length %d, suffix %q", len(out), out[max(0, len(out)-40):])
	}
}
