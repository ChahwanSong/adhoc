package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/gitx"
	"github.com/ChahwanSong/adhoc/internal/hook"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/store"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

var gt0 = time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

func at(d time.Duration) time.Time { return gt0.Add(d) }

func testPoller() *gitPoller {
	g := newGitPoller(nil, nil)
	g.status = func(context.Context, string) (gitx.Status, error) {
		return gitx.Status{}, errors.New("status not stubbed")
	}
	return g
}

func dirsOf(es []*gitEntry) []string {
	out := make([]string, len(es))
	for i, e := range es {
		out[i] = e.dir
	}
	return out
}

var mainStatus = gitx.Status{Branch: "main"}

// finishAll records st/err for every entry in es at now.
func finishAll(g *gitPoller, now time.Time, es []*gitEntry, st gitx.Status, err error) {
	for _, e := range es {
		g.finish(now, e, st, err)
	}
}

// TestPollerSchedules drives the scheduler's state machine on a synthetic
// clock: on-screen directories every 5 s, others every 30 s, sessions
// sharing a directory share one poll, non-repos back off 5 minutes,
// timeouts mark the badge stale and back off, at most gitWorkers polls run
// at once.
func TestPollerSchedules(t *testing.T) {
	g := testPoller()
	g.track(gt0, []gitTarget{{"/r/a", true}, {"/r/b", false}, {"/r/b/", false}, {"/r/c", false}, {"", true}})
	if len(g.entries) != 3 {
		t.Fatalf("entries = %v, want /r/a /r/b /r/c", g.entries)
	}
	due := g.due(gt0)
	if got := dirsOf(due); !slices.Equal(got, []string{"/r/a", "/r/b", "/r/c"}) {
		t.Fatalf("first round = %v (on-screen first, then by due time and name)", got)
	}
	g.finish(gt0, due[0], mainStatus, nil)
	g.finish(gt0, due[1], gitx.Status{Branch: "dev", Ahead: 2, Behind: 1, Untracked: 1}, nil)
	g.finish(gt0, due[2], gitx.Status{}, fmt.Errorf("x: %w", gitx.ErrNotRepo))
	if v := g.view("/r/a/"); v == nil || *v != (rpc.GitView{Branch: "main"}) {
		t.Errorf("view a = %+v", v)
	}
	if v := g.view("/r/b"); v == nil || *v != (rpc.GitView{Branch: "dev", Dirty: true, Ahead: 2, Behind: 1}) {
		t.Errorf("view b = %+v", v)
	}
	if v := g.view("/r/c"); v != nil {
		t.Errorf("non-repo view = %+v", v)
	}
	if w := g.wait(gt0); w != gitShownEvery {
		t.Errorf("wait = %v, want %v", w, gitShownEvery)
	}

	// Shown: every 5 s; others: every 30 s.
	if got := g.due(at(5*time.Second - time.Millisecond)); len(got) != 0 {
		t.Errorf("due before 5 s: %v", dirsOf(got))
	}
	due = g.due(at(5 * time.Second))
	if got := dirsOf(due); !slices.Equal(got, []string{"/r/a"}) {
		t.Errorf("due at 5 s = %v", got)
	}
	finishAll(g, at(5*time.Second), due, mainStatus, nil)
	for s := 10; s < 30; s += 5 {
		due = g.due(at(time.Duration(s) * time.Second))
		if got := dirsOf(due); !slices.Equal(got, []string{"/r/a"}) {
			t.Errorf("due at %d s = %v", s, got)
		}
		finishAll(g, at(time.Duration(s)*time.Second), due, mainStatus, nil)
	}
	due = g.due(at(30 * time.Second))
	if got := dirsOf(due); !slices.Equal(got, []string{"/r/a", "/r/b"}) {
		t.Errorf("due at 30 s = %v", got)
	}
	finishAll(g, at(30*time.Second), due, mainStatus, nil)

	// The non-repo waits 5 minutes, refresh requests included.
	g.refresh(at(4*time.Minute), "/r/c")
	if got := g.due(at(4*time.Minute + 2*time.Second)); slices.Contains(dirsOf(got), "/r/c") {
		t.Error("non-repo polled before its backoff")
	} else {
		finishAll(g, at(4*time.Minute+2*time.Second), got, mainStatus, nil)
	}
	due = g.due(at(5 * time.Minute))
	if !slices.Contains(dirsOf(due), "/r/c") {
		t.Errorf("non-repo not retried after 5 minutes: %v", dirsOf(due))
	}
	finishAll(g, at(5*time.Minute), due, mainStatus, nil)
	if v := g.view("/r/c"); v == nil || v.Branch != "main" {
		t.Errorf("a cwd that became a repo: %+v", v)
	}

	// Coming on screen: due gitShownEvery after its last poll.
	b := g.entries["/r/b"]
	g.track(at(5*time.Minute+time.Second), []gitTarget{{"/r/a", false}, {"/r/b", true}, {"/r/c", false}})
	if want := b.lastDone.Add(gitShownEvery); !b.next.Equal(want) {
		t.Errorf("b on screen: next %v, want %v", b.next, want)
	}
	// A directory that left is dropped, and so is its view.
	g.track(at(5*time.Minute+2*time.Second), []gitTarget{{"/r/a", false}})
	if g.view("/r/b") != nil || len(g.entries) != 1 {
		t.Errorf("entries after removal: %v", g.entries)
	}

	// Detached HEAD: the abbreviated commit; a timeout keeps the old view
	// marked stale and backs off; git missing counts as no repository.
	a := g.entries["/r/a"]
	a.running = true
	g.inflight++
	g.finish(at(6*time.Minute), a, gitx.Status{Detached: true, Head: "0123456789abcdef0123"}, nil)
	if v := g.view("/r/a"); v == nil || *v != (rpc.GitView{Branch: "0123456", Detached: true}) {
		t.Errorf("detached view = %+v", v)
	}
	a.running = true
	g.inflight++
	g.finish(at(7*time.Minute), a, gitx.Status{}, fmt.Errorf("git status: %w", context.DeadlineExceeded))
	if v := g.view("/r/a"); v == nil || *v != (rpc.GitView{Branch: "0123456", Detached: true, Stale: true}) {
		t.Errorf("timed out view = %+v", v)
	}
	if want := at(7*time.Minute + gitSlowBackoff); a.next.Before(want) {
		t.Errorf("after a timeout next = %v, want >= %v", a.next, want)
	}
	next := a.next
	g.refresh(at(7*time.Minute+time.Second), "/r/a")
	if !a.next.Equal(next) {
		t.Error("a slow repository took a refresh request")
	}
	a.running = true
	g.inflight++
	g.finish(at(9*time.Minute), a, gitx.Status{}, errors.New("fatal: index file corrupt"))
	if v := g.view("/r/a"); v == nil || !v.Stale || !a.next.Equal(at(9*time.Minute+gitOtherEvery)) {
		t.Errorf("failed poll: view %+v next %v", v, a.next)
	}
	a.running = true
	g.inflight++
	g.finish(at(10*time.Minute), a, gitx.Status{}, &exec.Error{Name: "git", Err: exec.ErrNotFound})
	if v := g.view("/r/a"); v != nil || !a.next.Equal(at(10*time.Minute+gitNotRepoBackoff)) {
		t.Errorf("git missing: view %+v next %v", v, a.next)
	}
	if g.inflight != 0 {
		t.Errorf("inflight = %d", g.inflight)
	}

	// At most gitWorkers polls at a time, on-screen ones first.
	w := testPoller()
	var targets []gitTarget
	for i := range 7 {
		targets = append(targets, gitTarget{fmt.Sprintf("/w/%d", i), i == 6})
	}
	w.track(gt0, targets)
	first := w.due(gt0)
	if len(first) != gitWorkers || first[0].dir != "/w/6" {
		t.Fatalf("first batch = %v", dirsOf(first))
	}
	if got := w.due(gt0); len(got) != 0 {
		t.Errorf("handed out %v with every worker busy", dirsOf(got))
	}
	if d := w.wait(gt0); d != gitIdleWait {
		t.Errorf("wait with every worker busy = %v", d)
	}
	// A directory removed while polled: its result is dropped.
	w.track(gt0, targets[1:])
	if w.finish(at(time.Second), first[1], mainStatus, nil) {
		t.Error("orphaned poll reported a change")
	}
	if got := w.due(at(time.Second)); len(got) != 1 {
		t.Errorf("after one finished: %v", dirsOf(got))
	}
	if w.polls != gitWorkers+1 {
		t.Errorf("polls = %d", w.polls)
	}
}

// TestPollerSlowRepo: a repository whose status takes seconds (huge tree,
// Windows drive under WSL) is polled no sooner than gitSlowFactor-1 poll
// durations after the last one finished, refresh requests included, so it
// keeps a worker busy at most 1/gitSlowFactor of the time; repositories
// faster than gitSlowPoll keep their schedule.
func TestPollerSlowRepo(t *testing.T) {
	g := testPoller()
	g.track(gt0, []gitTarget{{"/r/slow", true}, {"/r/fast", true}})
	due := g.due(gt0)
	if len(due) != 2 {
		t.Fatalf("first round = %v", dirsOf(due))
	}
	slow, fast := g.entries["/r/slow"], g.entries["/r/fast"]
	g.finish(at(3*time.Second), slow, mainStatus, nil)        // took 3 s
	g.finish(at(900*time.Millisecond), fast, mainStatus, nil) // under gitSlowPoll
	if want := at(3*time.Second + 27*time.Second); !slow.next.Equal(want) {
		t.Errorf("slow next = %v, want %v (9 x 3 s after it finished)", slow.next, want)
	}
	if want := at(900*time.Millisecond + gitShownEvery); !fast.next.Equal(want) {
		t.Errorf("fast next = %v, want %v (its plain interval)", fast.next, want)
	}
	if !slow.started.IsZero() || !fast.started.IsZero() {
		t.Error("started not cleared by finish")
	}

	// A refresh does not bring the slow repository forward past its cap.
	g.refresh(at(5*time.Second), "/r/slow")
	if want := at(30 * time.Second); !slow.next.Equal(want) {
		t.Errorf("slow next after refresh = %v, want %v", slow.next, want)
	}
	g.refresh(at(time.Second), "/r/fast")
	if want := at(2 * time.Second); !fast.next.Equal(want) {
		t.Errorf("fast next after refresh = %v, want %v", fast.next, want)
	}

	// A failed poll counts too; a quick success lifts the cap.
	due = g.due(at(30 * time.Second))
	if !slices.Contains(dirsOf(due), "/r/slow") {
		t.Fatalf("slow not due at its cap: %v", dirsOf(due))
	}
	for _, e := range due {
		if e == slow {
			g.finish(at(32*time.Second), e, gitx.Status{}, errors.New("fatal: index file corrupt"))
		} else {
			g.finish(at(30*time.Second), e, mainStatus, nil)
		}
	}
	if want := at(32*time.Second + 18*time.Second); !slow.next.Equal(want) {
		t.Errorf("slow next after a 2 s failure = %v, want %v", slow.next, want)
	}
	due = g.due(at(50 * time.Second))
	for _, e := range due {
		g.finish(at(50*time.Second), e, mainStatus, nil)
	}
	if want := at(50*time.Second + gitShownEvery); !slow.next.Equal(want) {
		t.Errorf("slow next after an instant poll = %v, want %v", slow.next, want)
	}
}

// TestPollerTimeoutDoesNotBlock: a git that hangs ties up at most
// gitWorkers workers until the poll timeout, marks the badges stale and
// never blocks the poller's callers (track/view run under d.mu) or the
// daemon's RPC handlers.
func TestPollerTimeoutDoesNotBlock(t *testing.T) {
	t.Run("poller", func(t *testing.T) {
		g := newGitPoller(nil, nil)
		g.timeout = 300 * time.Millisecond
		var cur, peak, calls atomic.Int32
		g.status = func(ctx context.Context, dir string) (gitx.Status, error) {
			calls.Add(1)
			n := cur.Add(1)
			defer cur.Add(-1)
			for {
				p := peak.Load()
				if n <= p || peak.CompareAndSwap(p, n) {
					break
				}
			}
			<-ctx.Done() // a hung git, killed by the timeout
			return gitx.Status{}, fmt.Errorf("git status: %w", ctx.Err())
		}
		var changes atomic.Int32
		g.changed = func() { changes.Add(1) }
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); g.run(ctx) }()
		defer func() {
			cancel()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Error("poller did not stop")
			}
		}()

		var targets []gitTarget
		for i := range 9 {
			targets = append(targets, gitTarget{fmt.Sprintf("/hang/%d", i), i == 0})
		}
		g.track(time.Now(), targets)
		waitFor(t, 2*time.Second, "polls in flight", func() bool { return cur.Load() == gitWorkers })
		// Workers are stuck in git; the daemon's side stays instant.
		start := time.Now()
		for range 100 {
			g.track(time.Now(), targets)
			_ = g.view("/hang/0")
			g.refresh(time.Now(), "/hang/1")
		}
		if d := time.Since(start); d > 200*time.Millisecond {
			t.Errorf("track/view/refresh took %v while git hung", d)
		}
		waitFor(t, 5*time.Second, "every badge stale", func() bool {
			for _, tg := range targets {
				if v := g.view(tg.dir); v == nil || !v.Stale {
					return false
				}
			}
			return true
		})
		if p := peak.Load(); p > gitWorkers {
			t.Errorf("%d polls ran at once, want <= %d", p, gitWorkers)
		}
		if changes.Load() == 0 {
			t.Error("stale badges did not kick a publish")
		}
		// Slow repositories back off: no new polls right away.
		n := calls.Load()
		time.Sleep(500 * time.Millisecond)
		if got := calls.Load(); got != n {
			t.Errorf("%d more polls of timed-out repos within their backoff", got-n)
		}
	})

	t.Run("daemon", func(t *testing.T) {
		e := newEnv(t)
		started := make(chan string, 64)
		e.beforeRun = func(d *Daemon) {
			d.git.timeout = 2 * time.Second
			d.git.status = func(ctx context.Context, dir string) (gitx.Status, error) {
				select {
				case started <- dir:
				default:
				}
				<-ctx.Done()
				return gitx.Status{}, fmt.Errorf("git status: %w", ctx.Err())
			}
		}
		e.startDaemon()
		a := e.newSession("a")
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			t.Fatal("no git poll started")
		}
		// git hangs now; RPCs that take d.mu answer at once.
		for _, call := range []func() error{
			func() error { return e.call(rpc.MethodStateGet, nil, nil) },
			func() error { return e.call(rpc.MethodSessionRename, rpc.RenameParams{ID: a, Name: "a2"}, nil) },
			func() error { return e.call(rpc.MethodSessionShow, rpc.IDParams{ID: a}, nil) },
			func() error { return e.call(rpc.MethodUIFocus, rpc.FocusParams{Target: rpc.FocusSidebar}, nil) },
		} {
			start := time.Now()
			if err := call(); err != nil {
				t.Fatal(err)
			}
			if d := time.Since(start); d > time.Second {
				t.Errorf("RPC took %v while git hung", d)
			}
		}
		s := e.waitState("stale badge", 6*time.Second, func(s rpc.Snapshot) bool {
			v, ok := view(s, a)
			return ok && v.Git != nil && v.Git.Stale
		})
		if v, _ := view(s, a); v.Name != "a2" || v.Git.Branch != "" {
			t.Errorf("after the timeout: %+v %+v", v, v.Git)
		}
	})
}

// gitEnv isolates git from the user's and the system's configuration, for
// the test's own git commands and the in-process daemon's polls.
func gitEnv(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	cfg := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(cfg, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", cfg)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
}

// gitRun runs git in dir (gitEnv first) with a timeout.
func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	argv := append([]string{"-C", dir, "-c", "user.name=adhoc test", "-c", "user.email=test@example.invalid",
		"-c", "commit.gpgsign=false", "-c", "init.defaultBranch=main"}, args...)
	out, err := exec.CommandContext(ctx, "git", argv...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// TestRefreshOnEditHook: a PostToolUse of a file-changing tool polls the
// session's cwd about gitDebounce later (requests coalesce), other tools
// do not, and the badge reaches the snapshot and the border label.
func TestRefreshOnEditHook(t *testing.T) {
	t.Run("events", func(t *testing.T) {
		for _, tc := range []struct {
			ev   hook.Event
			want bool
		}{
			{hook.Event{Event: hook.PostToolUse, ToolName: "Edit"}, true},
			{hook.Event{Event: hook.PostToolUse, ToolName: "Write"}, true},
			{hook.Event{Event: hook.PostToolUse, ToolName: "MultiEdit"}, true},
			{hook.Event{Event: hook.PostToolUse, ToolName: "NotebookEdit"}, true},
			{hook.Event{Event: hook.PostToolUse, ToolName: "Bash"}, true},
			{hook.Event{Event: hook.PostToolUseFailure, ToolName: "Bash"}, true},
			{hook.Event{Event: hook.PostToolUse, ToolName: "Read"}, false},
			{hook.Event{Event: hook.PostToolUse, ToolName: "Grep"}, false},
			{hook.Event{Event: hook.PreToolUse, ToolName: "Edit"}, false},
			{hook.Event{Event: hook.Stop}, false},
		} {
			if got := gitRefreshEvent(tc.ev); got != tc.want {
				t.Errorf("%s %s: %v, want %v", tc.ev.Event, tc.ev.ToolName, got, tc.want)
			}
		}
	})

	t.Run("debounce", func(t *testing.T) {
		g := testPoller()
		g.track(gt0, []gitTarget{{"/r/a", false}})
		finishAll(g, gt0, g.due(gt0), mainStatus, nil)
		a := g.entries["/r/a"]
		g.refresh(at(10*time.Second), "/r/a")
		if !a.next.Equal(at(11 * time.Second)) {
			t.Fatalf("next after refresh = %v", a.next)
		}
		// A burst coalesces into the first request's poll.
		g.refresh(at(10*time.Second+500*time.Millisecond), "/r/a")
		if !a.next.Equal(at(11 * time.Second)) {
			t.Errorf("a second request moved the poll to %v", a.next)
		}
		if got := g.due(at(11*time.Second - time.Millisecond)); len(got) != 0 {
			t.Error("polled before the debounce")
		}
		due := g.due(at(11 * time.Second))
		if len(due) != 1 {
			t.Fatalf("not polled after the debounce")
		}
		// A request while git runs (it may have read the old files): one
		// more poll after its debounce.
		g.refresh(at(11*time.Second+200*time.Millisecond), "/r/a")
		g.finish(at(11*time.Second+500*time.Millisecond), due[0], mainStatus, nil)
		if !a.next.Equal(at(12*time.Second + 200*time.Millisecond)) {
			t.Errorf("next after a request during the poll = %v", a.next)
		}
		finishAll(g, at(13*time.Second), g.due(at(13*time.Second)), mainStatus, nil)
		if !a.next.Equal(at(13*time.Second + gitOtherEvery)) {
			t.Errorf("back to the schedule: next = %v", a.next)
		}
		// Unknown directories are ignored.
		g.refresh(at(14*time.Second), "/nope")
	})

	t.Run("daemon", func(t *testing.T) {
		gitEnv(t)
		e := newEnv(t)
		repo := filepath.Join(e.root, "repo 한글")
		if err := os.MkdirAll(repo, 0o755); err != nil {
			t.Fatal(err)
		}
		gitRun(t, repo, "init", "-q")
		if err := os.WriteFile(filepath.Join(repo, "README"), []byte("hi\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		gitRun(t, repo, "add", "README")
		gitRun(t, repo, "commit", "-q", "-m", "init")
		var repoPolls atomic.Int32
		e.beforeRun = func(d *Daemon) {
			// Only the first poll and the hooks poll within the test.
			d.git.shown, d.git.other = time.Minute, time.Minute
			d.git.status = func(ctx context.Context, dir string) (gitx.Status, error) {
				if filepath.Base(dir) == filepath.Base(repo) {
					repoPolls.Add(1)
				}
				return gitx.GetStatus(ctx, dir)
			}
		}
		e.startDaemon()
		var res rpc.NewResult
		e.mustCall(rpc.MethodSessionNew, rpc.NewParams{Name: "a", Cwd: repo}, &res)
		a := res.ID
		e.waitReady(a)
		b := e.newSession("b") // shown, outside the repo: a polls every 30 s
		e.waitReady(b)
		badge := func(what string, cond func(*rpc.GitView) bool) *rpc.GitView {
			t.Helper()
			s := e.waitState(what, 4*time.Second, func(s rpc.Snapshot) bool {
				v, ok := view(s, a)
				return ok && cond(v.Git)
			})
			v, _ := view(s, a)
			return v.Git
		}
		badge("clean main", func(g *rpc.GitView) bool { return g != nil && g.Branch == "main" && !g.Dirty })
		if v, _ := view(e.state(), b); v.Git != nil {
			t.Errorf("non-repo session has a badge: %+v", v.Git)
		}
		pollsOf := repoPolls.Load

		// A tool that changes nothing: no poll.
		if err := os.WriteFile(filepath.Join(repo, "new.txt"), []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		before := pollsOf()
		e.ingest(hook.Event{Event: hook.PostToolUse, TS: time.Now().UnixNano(), SID: a, ToolName: "Read"})
		time.Sleep(gitDebounce + 700*time.Millisecond)
		if v, _ := view(e.state(), a); v.Git == nil || v.Git.Dirty || pollsOf() != before {
			t.Fatalf("Read refreshed the badge: %+v (polls %d -> %d)", v.Git, before, pollsOf())
		}

		// Edit: dirty about a second later (the 30 s schedule is far off).
		start := time.Now()
		e.ingest(hook.Event{Event: hook.PostToolUse, TS: time.Now().UnixNano(), SID: a, ToolName: "Edit"})
		badge("dirty after Edit", func(g *rpc.GitView) bool { return g != nil && g.Dirty })
		if d := time.Since(start); d < gitDebounce-100*time.Millisecond || d > 3*time.Second {
			t.Errorf("badge turned dirty after %v, want about %v", d, gitDebounce)
		}
		if pollsOf() != before+1 {
			t.Errorf("polls %d -> %d, want one", before, pollsOf())
		}
		pane := e.paneOf(a).ID
		waitFor(t, 2*time.Second, "branch in the border label", func() bool {
			return strings.HasPrefix(e.label(pane), "a · ⎇ main* · ")
		})

		// Bash committing it: clean again.
		gitRun(t, repo, "add", "new.txt")
		gitRun(t, repo, "commit", "-q", "-m", "add")
		e.ingest(hook.Event{Event: hook.PostToolUse, TS: time.Now().UnixNano(), SID: a, ToolName: "Bash"})
		badge("clean after Bash", func(g *rpc.GitView) bool { return g != nil && !g.Dirty })
		waitFor(t, 2*time.Second, "clean border label", func() bool {
			return strings.HasPrefix(e.label(pane), "a · ⎇ main · ")
		})
	})
}

// TestGitLabel covers the border label text.
func TestGitLabel(t *testing.T) {
	u, a := theme.IconSet("unicode"), theme.IconSet("ascii")
	for _, tc := range []struct {
		v    *rpc.GitView
		ic   theme.Icons
		want string
	}{
		{nil, u, ""},
		{&rpc.GitView{Branch: "main"}, u, "⎇ main"},
		{&rpc.GitView{Branch: "main", Dirty: true, Ahead: 1, Behind: 2}, u, "⎇ main* ↑1↓2"},
		{&rpc.GitView{Branch: "main", Dirty: true, Conflicts: 1}, u, "⎇ main!"},
		{&rpc.GitView{Branch: "abc1234", Detached: true}, u, "⎇ (abc1234)"},
		{&rpc.GitView{Branch: "main", Stale: true}, u, "⎇ main?"},
		{&rpc.GitView{Stale: true}, u, "⎇ ?"},
		{&rpc.GitView{Branch: "feat", Dirty: true, Ahead: 3}, a, "git feat* +3"},
		{&rpc.GitView{Branch: "adhoc/x", Unpublished: 2}, u, "⎇ adhoc/x ↑2 (no upstream)"},
		{&rpc.GitView{Branch: "feat", Gone: true}, u, "⎇ feat (upstream gone)"},
	} {
		if got := gitLabel(tc.ic, tc.v); got != tc.want {
			t.Errorf("gitLabel(%+v) = %q, want %q", tc.v, got, tc.want)
		}
	}

	// The label part is escaped for the border format: a branch may hold
	// '#' ("fix-#12"), which must not start a tmux format.
	d := &Daemon{icons: u, git: testPoller()}
	s := &session{rec: &store.Session{Name: "n#1", Cwd: "/r"}}
	d.git.track(gt0, []gitTarget{{"/r", false}})
	e := d.git.due(gt0)
	d.git.finish(gt0, e[0], gitx.Status{Branch: "fix-#12/error"}, nil)
	name, rest := d.label(s)
	if name != "n##1 · ⎇ fix-##12/error" || strings.Contains(rest, "error") {
		t.Errorf("label = %q + %q", name, rest)
	}
}

// TestPollerRefreshCauses: a Bash call probes a directory that was not a
// repository (claude may have run git init or git clone) while an Edit
// does not; a git.refresh from the popup polls at once, lifting the slow
// backoff, for the cwd and every directory inside the repository.
func TestPollerRefreshCauses(t *testing.T) {
	g := testPoller()
	g.track(gt0, []gitTarget{{"/w/empty", false}, {"/r", false}, {"/r/sub", false}, {"/other", false}})
	for _, e := range g.due(gt0) {
		if e.dir == "/w/empty" {
			g.finish(gt0, e, gitx.Status{}, fmt.Errorf("x: %w", gitx.ErrNotRepo))
		} else {
			g.finish(gt0, e, mainStatus, nil)
		}
	}
	empty := g.entries["/w/empty"]
	if !empty.next.Equal(gt0.Add(gitNotRepoBackoff)) {
		t.Fatalf("non-repo next = %v", empty.next)
	}
	g.request(at(time.Minute), "/w/empty", causeEdit)
	if !empty.next.Equal(gt0.Add(gitNotRepoBackoff)) {
		t.Errorf("an Edit lifted the non-repo backoff: next = %v", empty.next)
	}
	g.request(at(time.Minute), "/w/empty", causeShell)
	if !empty.next.Equal(at(time.Minute + gitDebounce)) {
		t.Errorf("Bash: next = %v, want after the debounce", empty.next)
	}

	r, sub, other := g.entries["/r"], g.entries["/r/sub"], g.entries["/other"]
	r.quietUntil = at(10 * time.Minute) // a timed-out poll backed off
	g.request(at(5*time.Second), "/r", causeShell)
	if r.next.Before(gt0.Add(gitOtherEvery)) {
		t.Errorf("Bash lifted a slow repository's backoff: next = %v", r.next)
	}
	g.refreshUnder(at(10*time.Second), "/r/sub", "/r")
	for _, e := range []*gitEntry{r, sub} {
		if !e.next.Equal(at(10 * time.Second)) {
			t.Errorf("%s: next = %v, want now", e.dir, e.next)
		}
	}
	if !r.quietUntil.IsZero() {
		t.Error("git.refresh kept the slow backoff")
	}
	if other.next.Equal(at(10 * time.Second)) {
		t.Error("git.refresh polled a directory outside the repository")
	}
}

// TestWorktreeSession creates a worktree session through the daemon: it
// runs in <data dir>/worktrees/<repo>-<hash>/<slug> (the v0.10 default
// [worktree] root, d.layout) on adhoc/<slug>, keeps the subdirectory it
// was asked for, shows its branch, and session.kill returns the worktree
// (left in place). Nothing is created inside the repository.
func TestWorktreeSession(t *testing.T) {
	gitEnv(t)
	e := newEnv(t)
	repo := filepath.Join(e.root, "repo")
	if err := os.MkdirAll(filepath.Join(repo, "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	gitRun(t, repo, "init", "-q")
	if err := os.WriteFile(filepath.Join(repo, "pkg", "x.go"), []byte("package x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, repo, "add", ".")
	gitRun(t, repo, "commit", "-q", "-m", "init")
	e.beforeRun = func(d *Daemon) { d.git.shown, d.git.other = time.Minute, time.Minute }
	e.startDaemon()

	var res rpc.NewResult
	e.mustCall(rpc.MethodSessionNew, rpc.NewParams{Name: "Fix bug #12", Cwd: filepath.Join(repo, "pkg"), Worktree: true}, &res)
	wantWT, err := gitx.Layout{Root: e.p.WorktreesDir}.Target(context.Background(), repo, "Fix-bug-12")
	if err != nil {
		t.Fatal(err)
	}
	if res.Worktree != wantWT || res.Branch != "adhoc/Fix-bug-12" || !strings.HasPrefix(wantWT, e.p.WorktreesDir+"/repo-") {
		t.Fatalf("NewResult = %+v, want %s on adhoc/Fix-bug-12", res, wantWT)
	}
	if _, err := os.Lstat(filepath.Join(repo, ".adhoc")); err == nil {
		t.Error(".adhoc created inside the repository")
	}
	e.waitReady(res.ID)
	s := e.waitState("worktree badge", 5*time.Second, func(s rpc.Snapshot) bool {
		v, ok := view(s, res.ID)
		return ok && v.Git != nil && v.Git.Branch == "adhoc/Fix-bug-12"
	})
	v, _ := view(s, res.ID)
	if v.Cwd != filepath.Join(wantWT, "pkg") || v.Worktree != wantWT || v.Branch != "adhoc/Fix-bug-12" || v.Name != "Fix bug #12" {
		t.Errorf("session view = cwd %q worktree %q branch %q name %q", v.Cwd, v.Worktree, v.Branch, v.Name)
	}
	if st, err := gitx.GetStatus(context.Background(), repo); err != nil || st.Branch != "main" || st.Dirty() {
		t.Errorf("base checkout changed: %+v, %v", st, err)
	}

	// Not a repository: refused before anything is created.
	plain := filepath.Join(e.root, "plain")
	if err := os.MkdirAll(plain, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := e.call(rpc.MethodSessionNew, rpc.NewParams{Name: "p", Cwd: plain, Worktree: true}, nil); err == nil || !strings.Contains(err.Error(), "not inside a git work tree") {
		t.Errorf("worktree outside a repo: err = %v", err)
	}

	var kr rpc.KillResult
	e.mustCall(rpc.MethodSessionKill, rpc.IDParams{ID: res.ID}, &kr)
	if kr.Worktree != wantWT || kr.Branch != "adhoc/Fix-bug-12" {
		t.Errorf("KillResult = %+v", kr)
	}
	if _, err := os.Stat(wantWT); err != nil {
		t.Errorf("the daemon removed the worktree: %v", err)
	}
	st, err := store.Open(e.p.DBFile)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	row, err := st.GetSession(context.Background(), res.ID)
	if err != nil || row.Worktree != wantWT || row.DesiredState != store.DesiredArchived {
		t.Errorf("archived row = %+v, %v", row, err)
	}
}

// TestGitRefreshRPC: git.refresh (sent by the popup after a commit)
// updates the badge at once instead of on the 30 s schedule.
func TestGitRefreshRPC(t *testing.T) {
	gitEnv(t)
	e := newEnv(t)
	repo := filepath.Join(e.root, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	gitRun(t, repo, "init", "-q")
	if err := os.WriteFile(filepath.Join(repo, "a"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.beforeRun = func(d *Daemon) { d.git.shown, d.git.other = time.Hour, time.Hour }
	e.startDaemon()
	var res rpc.NewResult
	e.mustCall(rpc.MethodSessionNew, rpc.NewParams{Name: "a", Cwd: repo}, &res)
	e.waitReady(res.ID)
	e.waitState("unborn dirty badge", 5*time.Second, func(s rpc.Snapshot) bool {
		v, ok := view(s, res.ID)
		return ok && v.Git != nil && v.Git.Dirty
	})
	gitRun(t, repo, "add", "a")
	gitRun(t, repo, "commit", "-q", "-m", "a")
	e.mustCall(rpc.MethodGitRefresh, rpc.GitRefreshParams{Cwd: repo, Repo: repo}, nil)
	e.waitState("clean badge after git.refresh", 2*time.Second, func(s rpc.Snapshot) bool {
		v, ok := view(s, res.ID)
		return ok && v.Git != nil && !v.Git.Dirty
	})
}
