package gitx

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestMain isolates every git call (the tests' own and gitx's) from the
// user's git configuration: a private global config with an identity, no
// system config, and no inherited repository or ssh overrides.
func TestMain(m *testing.M) {
	os.Exit(runTests(m))
}

func runTests(m *testing.M) int {
	dir, err := os.MkdirTemp("", "adhoc-gitx-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer os.RemoveAll(dir)
	cfg := filepath.Join(dir, "gitconfig")
	err = os.WriteFile(cfg, []byte(`[user]
	name = Adhoc Test
	email = adhoc@test.invalid
[init]
	defaultBranch = main
[commit]
	gpgsign = false
[protocol "file"]
	allow = always
[advice]
	detachedHead = false
`), 0o644)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	os.Setenv("GIT_CONFIG_GLOBAL", cfg)
	os.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, k := range []string{
		"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_SSH", "GIT_SSH_COMMAND",
		"GIT_ASKPASS", "SSH_ASKPASS", "GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL",
		"GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL", "GIT_CONFIG_PARAMETERS", "GIT_CONFIG_COUNT",
	} {
		os.Unsetenv(k)
	}
	return m.Run()
}

// g runs git in dir for test setup and returns its trimmed stdout.
func g(t *testing.T, dir string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "LC_ALL=C", "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// newRepo returns a fresh repository on main with one commit (a.txt, b.txt).
func newRepo(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "repo")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	g(t, dir, "init", "-q")
	write(t, filepath.Join(dir, "a.txt"), "a\n")
	write(t, filepath.Join(dir, "b.txt"), "b\n")
	g(t, dir, "add", ".")
	g(t, dir, "commit", "-q", "-m", "init")
	return dir
}

// newRemote returns a bare repository holding repo's main, set up as
// repo's origin with main tracking origin/main.
func newRemote(t *testing.T, repo string) string {
	t.Helper()
	bare := filepath.Join(t.TempDir(), "remote.git")
	g(t, repo, "init", "-q", "--bare", bare)
	g(t, repo, "remote", "add", "origin", bare)
	g(t, repo, "push", "-q", "-u", "origin", "main")
	return bare
}

func commitFile(t *testing.T, repo, name, content, msg string) {
	t.Helper()
	write(t, filepath.Join(repo, name), content)
	g(t, repo, "add", "--", name)
	g(t, repo, "commit", "-q", "-m", msg)
}

func tctx(t *testing.T) context.Context {
	t.Helper()
	c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return c
}

func mustStatus(t *testing.T, dir string) Status {
	t.Helper()
	st, err := GetStatus(tctx(t), dir)
	if err != nil {
		t.Fatalf("GetStatus(%s): %v", dir, err)
	}
	return st
}

func realpath(t *testing.T, p string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}
