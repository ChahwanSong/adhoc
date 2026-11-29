package gitview

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/ChahwanSong/adhoc/internal/gitx"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

// TestMain isolates the tests' git calls (and gitx's) from the user's git
// configuration: a private global config with an identity, no system
// config, no inherited repository, ssh or askpass overrides.
func TestMain(m *testing.M) {
	os.Exit(runTests(m))
}

func runTests(m *testing.M) int {
	dir, err := os.MkdirTemp("", "adhoc-gitview-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer os.RemoveAll(dir)
	cfg := filepath.Join(dir, "gitconfig")
	if err := os.WriteFile(cfg, []byte("[user]\n\tname = Adhoc Test\n\temail = adhoc@test.invalid\n"+
		"[init]\n\tdefaultBranch = main\n[commit]\n\tgpgsign = false\n"), 0o644); err != nil {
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

// newRepo returns a repository on main with one commit (a.txt, 문서.txt).
func newRepo(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "repo dir")
	g(t, filepath.Dir(dir), "init", "-q", dir)
	write(t, filepath.Join(dir, "a.txt"), "one\ntwo\n")
	write(t, filepath.Join(dir, "문서.txt"), "안녕\n")
	g(t, dir, "add", ".")
	g(t, dir, "commit", "-q", "-m", "init")
	return dir
}

var ansiRE = regexp.MustCompile(`\x1b\[[0-9;:]*m`)

func plain(m *model) string { return ansiRE.ReplaceAllString(m.View().Content, "") }

// runCmd executes cmd (and batches) and returns the git view's own
// messages it produced; other messages (cursor blinks) are dropped.
func runCmd(t *testing.T, cmd tea.Cmd) []tea.Msg {
	t.Helper()
	if cmd == nil {
		return nil
	}
	done := make(chan tea.Msg, 1)
	go func() { done <- cmd() }()
	var msg tea.Msg
	select {
	case msg = <-done:
	case <-time.After(90 * time.Second):
		t.Fatal("command did not finish")
	}
	switch msg := msg.(type) {
	case tea.BatchMsg:
		var out []tea.Msg
		for _, c := range msg {
			out = append(out, runCmd(t, c)...)
		}
		return out
	case loadedMsg, commitDoneMsg, commitCheckMsg, pushTargetMsg, pushDoneMsg, suggestMsg, toolDoneMsg:
		return []tea.Msg{msg}
	}
	return nil
}

// settle feeds cmd's messages back into m until nothing is left.
func settle(t *testing.T, m *model, cmd tea.Cmd) {
	t.Helper()
	queue := []tea.Cmd{cmd}
	for len(queue) > 0 {
		c := queue[0]
		queue = queue[1:]
		for _, msg := range runCmd(t, c) {
			_, next := m.Update(msg)
			queue = append(queue, next)
		}
	}
}

func press(t *testing.T, m *model, k tea.KeyPressMsg) {
	t.Helper()
	_, cmd := m.Update(k)
	settle(t, m, cmd)
}

func key(r rune) tea.KeyPressMsg     { return tea.KeyPressMsg{Code: r, Text: string(r)} }
func ctrl(r rune) tea.KeyPressMsg    { return tea.KeyPressMsg{Code: r, Mod: tea.ModCtrl} }
func special(r rune) tea.KeyPressMsg { return tea.KeyPressMsg{Code: r} }

func typeText(t *testing.T, m *model, s string) {
	t.Helper()
	for _, r := range s {
		if r == '\n' {
			press(t, m, special(tea.KeyEnter))
			continue
		}
		press(t, m, key(r))
	}
}

func open(t *testing.T, o Options) *model {
	t.Helper()
	if o.Theme.Name == "" {
		o.Theme = theme.ByName("")
	}
	m := newModel(o)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	settle(t, m, m.Init())
	return m
}

func TestGitViewRender(t *testing.T) {
	repo := newRepo(t)
	write(t, filepath.Join(repo, "a.txt"), "one\nTWO\nthree\n")              // unstaged
	write(t, filepath.Join(repo, "새 파일 1.txt"), "새로운\tline\n")               // staged add, Korean name with a space
	write(t, filepath.Join(repo, "evil.txt"), "x\x1b]0;pwned\x07\x1b[2Jy\n") // untracked, escapes
	g(t, repo, "add", "--", "새 파일 1.txt")
	g(t, repo, "mv", "문서.txt", "보고서 v2.txt")

	m := open(t, Options{Title: "리포트", Dir: repo})
	if !m.loaded || m.loadErr != "" {
		t.Fatalf("not loaded: %q", m.loadErr)
	}
	view := plain(m)
	for _, want := range []string{
		"Git · 리포트", "⎇ main", "1 Status", "2 Diff", "3 Log",
		"Staged", "A  새 파일 1.txt", "R  문서.txt → 보고서 v2.txt",
		"Unstaged", "M  a.txt", "Untracked", "?  evil.txt",
		"2 staged · 1 unstaged · 1 untracked",
		"c commit", "p push", "q close",
	} {
		if !strings.Contains(view, want) {
			t.Errorf("status view lacks %q:\n%s", want, view)
		}
	}
	if strings.Contains(view, "t tig") && m.o.Tig == "" {
		t.Error("tig hint without tig")
	}

	// Diff: sections, Korean paths unquoted, coloured lines, tabs expanded.
	press(t, m, key('2'))
	view = plain(m)
	for _, want := range []string{
		"── staged changes ──", "── unstaged changes ──",
		"diff --git a/새 파일 1.txt b/새 파일 1.txt", "+새로운 line", // the tab goes to the next 4-cell stop
		"-two", "+TWO", "@@ -1,2 +1,3 @@", "1 untracked file not shown",
	} {
		if !strings.Contains(view, want) {
			t.Errorf("diff view lacks %q:\n%s", want, view)
		}
	}
	raw := m.View().Content
	add := lipgloss.NewStyle().Foreground(m.o.Theme.Done).Render("+TWO")
	if !strings.Contains(raw, add) {
		t.Errorf("added line not green: %q", raw)
	}
	if strings.Contains(view, `\346`) || strings.Contains(view, `"`+"새") {
		t.Error("path quoted (core.quotePath)")
	}

	// Log: hash and subject.
	press(t, m, key('3'))
	view = plain(m)
	if !regexp.MustCompile(`\* [0-9a-f]{7,} \d{4}-\d{2}-\d{2} Adhoc Test \(HEAD -> main\) init`).MatchString(view) {
		t.Errorf("log view:\n%s", view)
	}

	// Hangul-mode keys: ㄴ is s (Status), ㅇ is d (Diff).
	press(t, m, key('ㅇ'))
	if m.tab != TabDiff {
		t.Errorf("ㅇ: tab %v", m.tab)
	}
	press(t, m, special(tea.KeyTab))
	if m.tab != TabLog {
		t.Errorf("tab: tab %v", m.tab)
	}

	// Escapes in untracked file contents never reach the screen: stage the
	// evil file and look at the diff.
	g(t, repo, "add", "--", "evil.txt")
	press(t, m, key('r'))
	press(t, m, key('d'))
	raw = m.View().Content
	if strings.Contains(raw, "\x1b]") || strings.Contains(raw, "\x1b[2J") || strings.Contains(raw, "\x07") {
		t.Errorf("escape sequence from file contents reached the view: %q", raw)
	}
	if !strings.Contains(plain(m), "+x^[]0;pwned^G^[[2Jy") {
		t.Errorf("escapes not shown in caret notation:\n%s", plain(m))
	}

	// Scrolling keeps within bounds; the narrow popup still renders.
	for range 50 {
		press(t, m, key('j'))
	}
	if m.off[TabDiff] != m.clampOff(TabDiff, 1<<20) {
		t.Errorf("scrolled to %d", m.off[TabDiff])
	}
	m.Update(tea.WindowSizeMsg{Width: 30, Height: 10})
	for i, l := range strings.Split(plain(m), "\n") {
		if w := lipgloss.Width(l); w > 30 {
			t.Errorf("line %d is %d cells wide: %q", i, w, l)
		}
	}
}

func TestGitViewNotRepo(t *testing.T) {
	dir := t.TempDir()
	m := open(t, Options{Dir: dir})
	if m.loaded || !strings.Contains(plain(m), "is not inside a git work tree") {
		t.Errorf("view:\n%s", plain(m))
	}
	press(t, m, key('c'))
	press(t, m, key('p'))
	if m.mode != modeBrowse {
		t.Errorf("mode %v outside a repository", m.mode)
	}
	m = open(t, Options{Err: fmt.Errorf("no session is shown")})
	if !strings.Contains(plain(m), "✗ no session is shown") {
		t.Errorf("error view:\n%s", plain(m))
	}
	press(t, m, key('q'))
}

func commits(t *testing.T, repo string) int {
	t.Helper()
	n, err := strconv.Atoi(g(t, repo, "rev-list", "--count", "HEAD"))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestCommitFlowConfirms(t *testing.T) {
	repo := newRepo(t)
	write(t, filepath.Join(repo, "a.txt"), "changed\n")
	write(t, filepath.Join(repo, "new.txt"), "untracked\n")

	var asked atomic.Int32
	var gotDiff atomic.Value
	suggest := func(ctx context.Context, diff string) (string, error) {
		asked.Add(1)
		gotDiff.Store(diff)
		return "Change a.txt\n\nBody line.", nil
	}
	m := open(t, Options{Dir: repo, Suggest: suggest})

	// Nothing staged: c opens the editor for commit -a.
	press(t, m, key('c'))
	if m.mode != modeEdit || !m.all {
		t.Fatalf("mode %v all %v", m.mode, m.all)
	}
	if v := plain(m); !strings.Contains(v, "Commit all tracked changes") || !strings.Contains(v, "ctrl+g suggest") {
		t.Errorf("editor view:\n%s", v)
	}
	// Empty message: no confirmation.
	press(t, m, ctrl('s'))
	if m.mode != modeEdit || !strings.Contains(plain(m), "the message is empty") {
		t.Errorf("empty message: mode %v", m.mode)
	}

	// The suggestion fills the editor and commits nothing.
	press(t, m, ctrl('g'))
	if asked.Load() != 1 || m.editor.Value() != "Change a.txt\n\nBody line." {
		t.Fatalf("suggestion: asked %d, editor %q", asked.Load(), m.editor.Value())
	}
	if d, _ := gotDiff.Load().(string); !strings.Contains(d, "+changed") || strings.Contains(d, "untracked") {
		t.Errorf("suggestion diff = %q", d)
	}
	if commits(t, repo) != 1 || m.mode != modeEdit {
		t.Fatalf("suggestion committed or left the editor (mode %v)", m.mode)
	}

	// ctrl+s asks first; n goes back to the editor without committing.
	press(t, m, ctrl('s'))
	if m.mode != modeConfirmCommit {
		t.Fatalf("ctrl+s: mode %v", m.mode)
	}
	if v := plain(m); !strings.Contains(v, "Commit all 1 changed tracked file (commit -a)") || !strings.Contains(v, "M  a.txt") ||
		!strings.Contains(v, "1 untracked file NOT included: new.txt") || !strings.Contains(v, "│ Change a.txt") || !strings.Contains(v, "y commit") {
		t.Errorf("confirm view:\n%s", v)
	}
	press(t, m, key('n'))
	if m.mode != modeEdit || commits(t, repo) != 1 {
		t.Fatalf("n: mode %v, %d commits", m.mode, commits(t, repo))
	}
	// Edit the message; esc leaves the editor and keeps the draft.
	typeText(t, m, " (edited)")
	press(t, m, special(tea.KeyEscape))
	if m.mode != modeBrowse || !strings.HasSuffix(m.editor.Value(), "(edited)") || commits(t, repo) != 1 {
		t.Fatalf("esc: mode %v draft %q", m.mode, m.editor.Value())
	}
	// Other keys while confirming do nothing.
	press(t, m, key('c'))
	press(t, m, ctrl('s'))
	press(t, m, key('x'))
	press(t, m, special(tea.KeyEnter))
	if m.mode != modeConfirmCommit || commits(t, repo) != 1 {
		t.Fatalf("stray keys: mode %v, %d commits", m.mode, commits(t, repo))
	}
	// y (here typed in Hangul mode: ㅛ) commits exactly the message.
	press(t, m, key('ㅛ'))
	if commits(t, repo) != 2 {
		t.Fatalf("y did not commit (mode %v, result %q)", m.mode, m.result)
	}
	if msg := g(t, repo, "log", "-1", "--format=%B"); msg != "Change a.txt\n\nBody line. (edited)" {
		t.Errorf("commit message = %q", msg)
	}
	if !strings.Contains(plain(m), "✓ committed: Change a.txt") || m.editor.Value() != "" {
		t.Errorf("after commit:\n%s", plain(m))
	}
	// Untracked files are never added.
	if out := g(t, repo, "status", "--porcelain"); out != "?? new.txt" {
		t.Errorf("status after commit = %q", out)
	}
	// Nothing left to commit: c only says so.
	press(t, m, key('c'))
	if m.mode != modeBrowse || !strings.Contains(plain(m), "nothing to commit") {
		t.Errorf("clean tree: mode %v\n%s", m.mode, plain(m))
	}

	// Staged changes: the commit records only them unless ctrl+a.
	write(t, filepath.Join(repo, "a.txt"), "staged\n")
	g(t, repo, "add", "a.txt")
	write(t, filepath.Join(repo, "a.txt"), "staged and more\n")
	press(t, m, key('r'))
	press(t, m, key('c'))
	if m.all {
		t.Error("staged changes default to commit -a")
	}
	typeText(t, m, "Only staged")
	press(t, m, ctrl('s'))
	press(t, m, key('y'))
	if commits(t, repo) != 3 || g(t, repo, "show", "HEAD:a.txt") != "staged" {
		t.Errorf("staged commit recorded %q", g(t, repo, "show", "HEAD:a.txt"))
	}

	// A failing commit (pre-commit hook) shows git's error and keeps the
	// message.
	write(t, filepath.Join(repo, ".git", "hooks", "pre-commit"), "#!/bin/sh\necho 'hook says no' >&2\nexit 1\n")
	if err := os.Chmod(filepath.Join(repo, ".git", "hooks", "pre-commit"), 0o755); err != nil {
		t.Fatal(err)
	}
	press(t, m, key('c'))
	typeText(t, m, "Blocked")
	press(t, m, ctrl('s'))
	press(t, m, key('y'))
	if m.mode != modeResult || !strings.Contains(plain(m), "hook says no") || commits(t, repo) != 3 {
		t.Errorf("failed commit: mode %v\n%s", m.mode, plain(m))
	}
	press(t, m, key(' '))
	press(t, m, key('c'))
	if m.editor.Value() != "Blocked" {
		t.Errorf("draft after failure = %q", m.editor.Value())
	}
}

func TestCommitActionAndSuggestCancel(t *testing.T) {
	repo := newRepo(t)
	write(t, filepath.Join(repo, "a.txt"), "x\n")
	started := make(chan struct{})
	suggest := func(ctx context.Context, diff string) (string, error) {
		close(started)
		<-ctx.Done()
		return "", ctx.Err()
	}
	m := open(t, Options{Dir: repo, Action: ActionCommit, Suggest: suggest})
	if m.mode != modeEdit {
		t.Fatalf("Action commit: mode %v", m.mode)
	}
	_, cmd := m.Update(ctrl('g'))
	res := make(chan []tea.Msg, 1)
	go func() { res <- runCmd(t, cmd) }()
	<-started
	press(t, m, special(tea.KeyEscape)) // cancels the suggestion, stays in the editor
	if m.mode != modeEdit || m.suggesting {
		t.Fatalf("esc during suggestion: mode %v suggesting %v", m.mode, m.suggesting)
	}
	for _, msg := range <-res {
		m.Update(msg) // the late result is ignored
	}
	if m.editor.Value() != "" || commits(t, repo) != 1 {
		t.Errorf("cancelled suggestion changed things: %q", m.editor.Value())
	}
}

func TestSuggesterFakeClaude(t *testing.T) {
	dir := t.TempDir()
	argsFile := filepath.Join(dir, "args")
	stdinFile := filepath.Join(dir, "stdin")
	envFile := filepath.Join(dir, "env")
	bin := filepath.Join(dir, "claude")
	write(t, bin, "#!/bin/sh\nprintf '%s\\n' \"$@\" > "+argsFile+"\ncat > "+stdinFile+"\nenv > "+envFile+
		"\nprintf '```\\nFix the thing\\033[31m\\n\\n\\n\\nDetails.\\n```\\n'\n")
	if err := os.Chmod(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	s := ClaudeSuggester(bin, "haiku", []string{"PATH=" + os.Getenv("PATH"), "HOME=/nowhere"})
	big := strings.Repeat("+line\n", 20000) // > 60 KB
	msg, err := s(context.Background(), big)
	if err != nil {
		t.Fatal(err)
	}
	if msg != "Fix the thing[31m\n\nDetails." {
		t.Errorf("message = %q", msg)
	}
	args, _ := os.ReadFile(argsFile)
	for _, want := range []string{"-p\n", "--no-session-persistence\n", "--model\nhaiku\n", "--tools\n\n", "--setting-sources\nuser\n"} {
		if !strings.Contains(string(args), want) {
			t.Errorf("args lack %q: %q", want, args)
		}
	}
	in, _ := os.ReadFile(stdinFile)
	if len(in) > SuggestMaxBytes || !strings.HasSuffix(string(in), "[diff truncated]\n") {
		t.Errorf("stdin is %d bytes, ends %q", len(in), in[max(len(in)-30, 0):])
	}
	env, _ := os.ReadFile(envFile)
	if strings.Contains(string(env), "GIT_CONFIG_GLOBAL") || !strings.Contains(string(env), "HOME=/nowhere") {
		t.Errorf("environment not the given one:\n%s", env)
	}

	// A hanging claude is killed when the context ends.
	hang := filepath.Join(dir, "hang")
	write(t, hang, "#!/bin/sh\nsleep 30 &\nwait\n")
	if err := os.Chmod(hang, 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := ClaudeSuggester(hang, "", nil)(ctx, "diff"); err == nil {
		t.Error("hanging claude: no error")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("hanging claude took %v", d)
	}
	// A failing one reports its stderr.
	fail := filepath.Join(dir, "fail")
	write(t, fail, "#!/bin/sh\necho 'Invalid API key' >&2\nexit 1\n")
	if err := os.Chmod(fail, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := ClaudeSuggester(fail, "", nil)(context.Background(), "diff"); err == nil || !strings.Contains(err.Error(), "Invalid API key") {
		t.Errorf("failing claude: %v", err)
	}
}

func TestSanitize(t *testing.T) {
	for in, want := range map[string]string{
		"plain":                "plain",
		"a\tb":                 "a   b",
		"한\t글":                 "한  글",
		"x\x1b[2Jy":            "x^[[2Jy",
		"bell\x07":             "bell^G",
		"del\x7f":              "del^?",
		"c1\u009b31m":          "c1?31m",
		"bidi\u202eevil":       "bidi?evil",
		"bad\xffutf8":          "bad\uFFFDutf8",
		"mixed 파일\x1b]0;t\x07": "mixed 파일^[]0;t^G",
	} {
		if got := clean(in); got != want {
			t.Errorf("clean(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"\x1b[31mred\x1b[0m":                       "\x1b[31mred\x1b[0m",
		"\x1b[38;2;1;2;3mtc\x1b[m":                 "\x1b[38;2;1;2;3mtc\x1b[m",
		"\x1b[2Jclear":                             "clear",
		"\x1b]8;;http://x\x1b\\link\x1b]8;;\x1b\\": "link",
		"\x1b]0;title\x07t":                        "t",
		"\x1b[?1049hx":                             "x",
		"a\tb\x07":                                 "a   b?",
		"\x1bcreset":                               "reset",
		"\x1b[31":                                  "",
	} {
		if got := sanitizeANSI(in); got != want {
			t.Errorf("sanitizeANSI(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDeltaRenderer(t *testing.T) {
	dir := t.TempDir()
	delta := filepath.Join(dir, "delta")
	// A fake delta: colours every line and tries to set the window title.
	write(t, delta, "#!/bin/sh\nprintf '\\033]0;owned\\007'\nsed 's/^/\\x1b[32mD:/; s/$/\\x1b[0m/'\n")
	if err := os.Chmod(delta, 0o755); err != nil {
		t.Fatal(err)
	}
	repo := newRepo(t)
	write(t, filepath.Join(repo, "a.txt"), "changed\n")
	m := open(t, Options{Dir: repo, Delta: delta, Tab: TabDiff})
	raw := m.View().Content
	if !strings.Contains(raw, "\x1b[32mD:+changed") || strings.Contains(raw, "owned") {
		t.Errorf("delta output not used or not sanitized: %q", raw)
	}
	if !strings.Contains(plain(m), "── unstaged changes ──") {
		t.Errorf("no section header:\n%s", plain(m))
	}
	// A failing delta falls back to the internal colorizer.
	write(t, delta, "#!/bin/sh\nexit 3\n")
	press(t, m, key('r'))
	if v := plain(m); !strings.Contains(v, "+changed") || strings.Contains(v, "D:") {
		t.Errorf("fallback view:\n%s", v)
	}
}

// startSSHD runs an unprivileged sshd on a free 127.0.0.1 port that
// accepts no credentials (no authorized keys; password and
// keyboard-interactive offered) and returns the port. It skips the test
// when sshd is not installed or cannot start.
func startSSHD(t *testing.T) int {
	t.Helper()
	sshd := "/usr/sbin/sshd"
	if _, err := os.Stat(sshd); err != nil {
		t.Skip("sshd not installed")
	}
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("ssh-keygen not installed")
	}
	dir := t.TempDir()
	hostKey := filepath.Join(dir, "hostkey")
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", hostKey).CombinedOutput(); err != nil {
		t.Skipf("ssh-keygen: %v %s", err, out)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	cfg := filepath.Join(dir, "sshd_config")
	write(t, cfg, fmt.Sprintf("Port %d\nListenAddress 127.0.0.1\nHostKey %s\nPidFile none\nUsePAM no\n"+
		"PasswordAuthentication yes\nKbdInteractiveAuthentication yes\nPubkeyAuthentication yes\n"+
		"AuthorizedKeysFile none\nStrictModes no\n", port, hostKey))
	cmd := exec.Command(sshd, "-D", "-e", "-f", cfg)
	log := filepath.Join(dir, "log")
	lf, err := os.Create(log)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout, cmd.Stderr = lf, lf
	if err := cmd.Start(); err != nil {
		t.Skipf("sshd: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		lf.Close()
	})
	deadline := time.Now().Add(5 * time.Second)
	for {
		c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 200*time.Millisecond)
		if err == nil {
			c.Close()
			return port
		}
		if time.Now().After(deadline) {
			b, _ := os.ReadFile(log)
			t.Skipf("sshd did not start: %s", b)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestPushNoPrompt: pushing to an internal server that wants credentials
// (ssh with no usable key, HTTPS asking for a password) fails within the
// time limit with the server's message, and nothing ever prompts: no
// askpass program runs and no terminal is touched.
func TestPushNoPrompt(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "askpass-ran")
	askpass := filepath.Join(t.TempDir(), "askpass")
	write(t, askpass, "#!/bin/sh\ntouch "+marker+"\necho secret\n")
	if err := os.Chmod(askpass, 0o755); err != nil {
		t.Fatal(err)
	}
	// Everything that could otherwise produce a prompt is armed.
	t.Setenv("SSH_ASKPASS", askpass)
	t.Setenv("SSH_ASKPASS_REQUIRE", "force")
	t.Setenv("GIT_ASKPASS", askpass)
	t.Setenv("DISPLAY", ":0")
	t.Setenv("SSH_AUTH_SOCK", "")

	pushVia := func(t *testing.T, url string, extra ...string) *model {
		t.Helper()
		repo := newRepo(t)
		g(t, repo, "remote", "add", "origin", url)
		for i := 0; i+1 < len(extra); i += 2 {
			g(t, repo, "config", extra[i], extra[i+1])
		}
		m := open(t, Options{Title: "s", Dir: repo})
		press(t, m, key('p'))
		if m.mode != modeConfirmPush || !strings.Contains(plain(m), "Push main to origin?") {
			t.Fatalf("p: mode %v\n%s", m.mode, plain(m))
		}
		start := time.Now()
		press(t, m, key('y'))
		if d := time.Since(start); d > 30*time.Second {
			t.Errorf("push took %v", d)
		}
		if m.mode != modeResult {
			t.Fatalf("push: mode %v\n%s", m.mode, plain(m))
		}
		if _, err := os.Stat(marker); err == nil {
			t.Error("an askpass program ran")
		}
		return m
	}

	t.Run("ssh", func(t *testing.T) {
		port := startSSHD(t)
		keyDir := t.TempDir()
		ssh := "ssh -F /dev/null -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null " +
			"-o IdentityAgent=none -o IdentitiesOnly=yes -i " + filepath.Join(keyDir, "nokey")
		m := pushVia(t, fmt.Sprintf("ssh://nobody@127.0.0.1:%d/srv/repo.git", port), "core.sshCommand", ssh)
		v := plain(m)
		if !strings.Contains(v, "push to origin failed") || !strings.Contains(v, "Permission denied") {
			t.Errorf("ssh push result:\n%s", v)
		}
	})

	t.Run("https", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.Header().Set("WWW-Authenticate", `Basic realm="internal git"`)
			w.WriteHeader(http.StatusUnauthorized)
		}))
		defer srv.Close()
		m := pushVia(t, srv.URL+"/repo.git", "credential.helper", "")
		v := plain(m)
		if !strings.Contains(v, "push to origin failed") || hits.Load() == 0 ||
			!regexp.MustCompile(`(?i)authentication|terminal prompts disabled|could not read Username`).MatchString(v) {
			t.Errorf("https push result (%d hits):\n%s", hits.Load(), v)
		}
	})

	t.Run("detached", func(t *testing.T) {
		repo := newRepo(t)
		g(t, repo, "checkout", "-q", "--detach")
		m := open(t, Options{Dir: repo})
		press(t, m, key('p'))
		if m.mode != modeBrowse || !strings.Contains(plain(m), "HEAD is detached") {
			t.Errorf("detached: mode %v\n%s", m.mode, plain(m))
		}
	})
}

func TestPushSucceedsToBareRemote(t *testing.T) {
	repo := newRepo(t)
	bare := filepath.Join(t.TempDir(), "remote.git")
	g(t, repo, "init", "-q", "--bare", bare)
	g(t, repo, "remote", "add", "origin", bare)
	m := open(t, Options{Dir: repo, Action: ActionPush})
	if m.mode != modeConfirmPush || !strings.Contains(plain(m), "no upstream yet") {
		t.Fatalf("Action push: mode %v\n%s", m.mode, plain(m))
	}
	press(t, m, key('n'))
	if m.mode != modeBrowse {
		t.Fatalf("n: mode %v", m.mode)
	}
	if _, err := gitx.GetStatus(context.Background(), repo); err != nil {
		t.Fatal(err)
	}
	press(t, m, key('p'))
	press(t, m, key('y'))
	if !strings.Contains(plain(m), "✓ pushed main to origin") {
		t.Fatalf("push:\n%s", plain(m))
	}
	if got := g(t, bare, "rev-parse", "main"); got != g(t, repo, "rev-parse", "HEAD") {
		t.Errorf("remote main = %s", got)
	}
	if !strings.Contains(plain(m), "→ origin/main") {
		t.Errorf("upstream not shown after push:\n%s", plain(m))
	}
}

func TestToolsNotInstalled(t *testing.T) {
	repo := newRepo(t)
	m := open(t, Options{Dir: repo})
	press(t, m, key('t'))
	if !strings.Contains(plain(m), "tig is not installed") {
		t.Errorf("t without tig:\n%s", plain(m))
	}
	press(t, m, key('l'))
	if !strings.Contains(plain(m), "lazygit is not installed") {
		t.Errorf("l without lazygit:\n%s", plain(m))
	}
	// With a "tool", the key runs it through tea.ExecProcess.
	m.o.Tig = "/bin/true"
	_, cmd := m.Update(key('t'))
	if cmd == nil {
		t.Error("t with tig: no command")
	}
}

func TestParseTab(t *testing.T) {
	for in, want := range map[string]Tab{"status": TabStatus, "Diff": TabDiff, "log": TabLog} {
		if got, ok := ParseTab(in); !ok || got != want {
			t.Errorf("ParseTab(%q) = %v, %v", in, got, ok)
		}
	}
	if _, ok := ParseTab("push"); ok {
		t.Error("ParseTab(push) ok")
	}
}

func TestTruncateDiffAndCleanSuggestion(t *testing.T) {
	d := strings.Repeat("가", 30000) // 3 bytes each
	out := TruncateDiff(d, SuggestMaxBytes)
	if len(out) > SuggestMaxBytes || !strings.HasSuffix(out, "[diff truncated]\n") {
		t.Errorf("truncated to %d bytes", len(out))
	}
	if TruncateDiff("small", 100) != "small" {
		t.Error("small diff changed")
	}
	if got := CleanSuggestion("\n\n```text\nSummary\u202e\r\n\n\n\nbody\t1  \n```\n"); got != "Summary\n\nbody 1" {
		t.Errorf("CleanSuggestion = %q", got)
	}
}

func TestHorizontalScroll(t *testing.T) {
	repo := newRepo(t)
	write(t, filepath.Join(repo, "a.txt"), "one\n"+strings.Repeat("x", 150)+"END\n")
	m := open(t, Options{Dir: repo, Tab: TabDiff})
	if strings.Contains(plain(m), "END") {
		t.Fatal("long line not clipped")
	}
	for range 30 {
		press(t, m, special(tea.KeyRight))
	}
	if !strings.Contains(plain(m), "xEND") {
		t.Errorf("right did not reveal the end:\n%s", plain(m))
	}
	if m.hoff > m.maxWidth()-m.bodyWidth() {
		t.Errorf("scrolled past the widest line: %d", m.hoff)
	}
	press(t, m, key('1'))
	if m.hoff != 0 {
		t.Errorf("tab switch kept hoff %d", m.hoff)
	}
}
