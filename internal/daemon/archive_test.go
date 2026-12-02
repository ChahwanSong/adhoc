package daemon

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/status"
	"github.com/ChahwanSong/adhoc/internal/store"
	"github.com/ChahwanSong/adhoc/internal/tmux"
	"github.com/ChahwanSong/adhoc/internal/usage"
)

// flashes records the daemon's status-line messages (Daemon.onFlash).
type flashes struct {
	mu   sync.Mutex
	msgs []string
}

func (f *flashes) add(m string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.msgs = append(f.msgs, m)
}

func (f *flashes) all() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.msgs)
}

func (f *flashes) has(msg string) bool { return slices.Contains(f.all(), msg) }

// recordFlashes makes every daemon of e report its flashes to the result.
func recordFlashes(e *testEnv) *flashes {
	f := &flashes{}
	prev := e.beforeRun
	e.beforeRun = func(d *Daemon) {
		if prev != nil {
			prev(d)
		}
		d.onFlash = f.add
	}
	return f
}

// writeTranscript gives claude session id a transcript (with usage lines)
// in the test claude home, as if it had been prompted.
func (e *testEnv) writeTranscript(id string) string {
	e.t.Helper()
	dir := filepath.Join(e.p.ClaudeHome, "projects", "x")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		e.t.Fatal(err)
	}
	p := filepath.Join(dir, id+".jsonl")
	if err := os.WriteFile(p, []byte(usageLine("m-"+id[:8], 10, time.Now())), 0o600); err != nil {
		e.t.Fatal(err)
	}
	return p
}

// archivedRow inserts a killed session row (archived at ago before now).
func (e *testEnv) archivedRow(mut func(*store.Session)) *store.Session {
	e.t.Helper()
	id := uuid.NewString()
	rec := &store.Session{ID: id, ClaudeSessionID: id, Name: "r-" + id[:6], Cwd: e.cwd,
		DesiredState: store.DesiredArchived, ArchivedAt: time.UnixMilli(time.Now().UnixMilli())}
	if mut != nil {
		mut(rec)
	}
	if err := e.d.st.CreateSession(context.Background(), rec); err != nil {
		e.t.Fatal(err)
	}
	return rec
}

// getRec reads a row from the store.
func (e *testEnv) getRec(id string) *store.Session {
	e.t.Helper()
	rec, err := e.d.st.GetSession(context.Background(), id)
	if err != nil {
		e.t.Fatal(err)
	}
	return rec
}

// eventKinds returns the kinds in session id's event log.
func (e *testEnv) eventKinds(id string) []string {
	e.t.Helper()
	e.d.flushEvents(context.Background())
	evs, err := e.d.st.ListEvents(context.Background(), id, 0)
	if err != nil {
		e.t.Fatal(err)
	}
	var out []string
	for _, ev := range evs {
		out = append(out, ev.Kind)
	}
	return out
}

func TestKillArchivesWithTime(t *testing.T) {
	e := newEnv(t)
	fl := recordFlashes(e)
	e.startDaemon()
	a, b := e.newSession("api"), e.newSession("b")
	e.writeTranscript(a)
	e.writeTranscript(b)
	before := time.Now().Add(-time.Millisecond)
	var kr rpc.KillResult
	e.mustCall(rpc.MethodSessionKill, rpc.IDParams{ID: a}, &kr)
	if kr.NoRestore != "" {
		t.Errorf("kill of a prompted session: NoRestore %q", kr.NoRestore)
	}
	rec := e.getRec(a)
	if rec.DesiredState != store.DesiredArchived || rec.ArchivedAt.Before(before) || rec.ArchivedAt.After(time.Now()) {
		t.Errorf("killed row: state %q archived at %v", rec.DesiredState, rec.ArchivedAt)
	}
	if kinds := e.eventKinds(a); !slices.Contains(kinds, eventKindKill) {
		t.Errorf("events of the killed session = %v, want a kill", kinds)
	}
	if !fl.has("killed api · restore: M-x Restore") {
		t.Errorf("flashes = %q", fl.all())
	}
	// With the palette unbound the message names the CLI.
	e.d.mu.Lock()
	e.d.bindings = slices.DeleteFunc(slices.Clone(e.d.bindings), func(b tmux.Binding) bool { return b.Action == "palette" })
	e.d.mu.Unlock()
	e.mustCall(rpc.MethodSessionKill, rpc.IDParams{ID: b}, nil)
	if !fl.has("killed b · restore: adhoc restore b") {
		t.Errorf("flashes without a palette key = %q", fl.all())
	}
	long := strings.Repeat("가", 20)
	if got := e.d.killedMessage(long+"\x1b[31m", ""); strings.Contains(got, "\x1b") || !strings.Contains(got, "…") {
		t.Errorf("long name message = %q", got)
	}
	// Nothing to restore: a session never prompted (no transcript).
	fresh := e.newSession("fresh")
	kr = rpc.KillResult{}
	e.mustCall(rpc.MethodSessionKill, rpc.IDParams{ID: fresh}, &kr)
	if kr.NoRestore != rpc.NoRestoreFresh || !fl.has("killed fresh (no conversation yet; nothing to restore)") {
		t.Errorf("kill of a fresh session: %+v, flashes %q", kr, fl.all())
	}
	if got := e.d.killedMessage("bgs", rpc.NoRestoreBG); got != "killed bgs · reattach: Claude background sessions" {
		t.Errorf("bg kill message = %q", got)
	}
	if got := e.d.removedMessage(2, 0); got != "removed 2 ended sessions" {
		t.Errorf("removed message with nothing restorable = %q", got)
	}
}

// A kill records the worktree's main repository, so the refused restore of
// a removed worktree names it with a git -C command.
func TestRestoreRefusalNamesRepository(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	repo := filepath.Join(e.root, "repo")
	wt := filepath.Join(e.root, "wts", "repo-1234abcd", "wt1")
	gitdir := filepath.Join(repo, ".git", "worktrees", "wt1")
	for _, d := range []string{gitdir, wt} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: "+gitdir+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := worktreeRepo(wt); got != repo {
		t.Errorf("worktreeRepo = %q, want %q", got, repo)
	}
	if got := worktreeRepo(filepath.Join(e.root, "r", ".adhoc", "worktrees", "x")); got != filepath.Join(e.root, "r") {
		t.Errorf("worktreeRepo of the v0.6 layout = %q", got)
	}
	if name, ok := hashedRepoName("my-repo-034ce7c4"); !ok || name != "my-repo" {
		t.Errorf("hashedRepoName = %q %v", name, ok)
	}
	if _, ok := hashedRepoName("wt gone"); ok {
		t.Error("hashedRepoName of a plain folder")
	}
	e.d.mu.Lock()
	s := e.injectSession("wt1", status.Info{State: status.Exited, Since: time.Now()}, func(s *session) {
		s.rec.Worktree, s.rec.Branch, s.rec.Cwd = wt, "adhoc/wt1", wt
	})
	_, err := e.d.killSession(context.Background(), s, nil, true)
	e.d.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	e.writeTranscript(s.rec.ClaudeSessionID)
	if err := os.RemoveAll(wt); err != nil {
		t.Fatal(err)
	}
	err = e.call(rpc.MethodSessionRestore, rpc.IDParams{ID: "wt1"}, nil)
	want := fmt.Sprintf(`cannot restore "wt1": its worktree %s no longer exists; branch adhoc/wt1 may still exist: `+
		`recreate the worktree in repository %s with "git -C %s worktree add %s adhoc/wt1", then restore again`, wt, repo, repo, wt)
	if err == nil || err.Error() != want {
		t.Errorf("restore = %v\nwant %s", err, want)
	}
}

// injectSession adds a session without a pane to the daemon (callers hold
// e.d.mu for the whole test step: a tick would relabel it).
func (e *testEnv) injectSession(name string, info status.Info, mut func(*session)) *session {
	e.t.Helper()
	id := uuid.NewString()
	ctx := context.Background()
	order, _ := e.d.st.NextSortOrder(ctx)
	rec := &store.Session{ID: id, ClaudeSessionID: id, Name: name, Cwd: e.cwd, DesiredState: store.DesiredRunning, SortOrder: order}
	s := &session{rec: rec, info: info, missing: true, dead: true}
	if mut != nil {
		mut(s)
	}
	if err := e.d.st.CreateSession(ctx, rec); err != nil {
		e.t.Fatal(err)
	}
	e.d.sessions = append(e.d.sessions, s)
	e.d.sortSessions()
	return s
}

func TestKillEndedOnlyEnded(t *testing.T) {
	e := newEnv(t)
	fl := recordFlashes(e)
	e.startDaemon()
	ctx := context.Background()
	wt := filepath.Join(e.root, "wt")
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	live := e.newSession("live") // shown, running: never touched
	e.waitReady(live)

	e.d.mu.Lock()
	now := time.Now()
	ex := func(detail string) status.Info { return status.Info{State: status.Exited, Detail: detail, Since: now} }
	exit1 := e.injectSession("exit1", ex("exit 1"), nil)
	e.writeTranscript(exit1.rec.ClaudeSessionID)
	cwdGone := e.injectSession("cwdgone", ex(detailCwdMissing), nil)
	failed := e.injectSession("failed", ex(detailRestoreFailed), nil)
	wts := e.injectSession("wts", ex("exit 0"), func(s *session) {
		s.rec.Worktree, s.rec.Branch, s.rec.Cwd = wt, "adhoc/wts", wt
	})
	keep := map[string]string{}
	for name, s := range map[string]*session{
		"suspended":  e.injectSession("suspended", status.Info{State: status.Suspended, Detail: detailSuspended, Since: now}, nil),
		"suspending": e.injectSession("suspending", ex("exit 0"), func(s *session) { s.suspending = true }),
		"starting":   e.injectSession("starting", status.Info{State: status.Starting, Since: now}, nil),
		"queued": e.injectSession("queued", status.Info{State: status.Restoring, Detail: detailQueued, Since: now},
			func(s *session) { s.queued = true }),
		"idle":        e.injectSession("idle", status.Info{State: status.Idle, Since: now}, nil),
		"working":     e.injectSession("working", status.Info{State: status.Working, Since: now}, nil),
		"needs_input": e.injectSession("needs_input", status.Info{State: status.NeedsInput, Since: now}, nil),
		"done":        e.injectSession("done", status.Info{State: status.Done, Since: now}, nil),
		"error":       e.injectSession("error", status.Info{State: status.Error, Since: now}, nil),
	} {
		keep[s.rec.ID] = name
	}
	ids := []string{exit1.rec.ID, cwdGone.rec.Name, failed.rec.ID[:8], wts.rec.ID, exit1.rec.ID, live}
	for id := range keep {
		ids = append(ids, id)
	}
	res, err := e.d.killEnded(ctx, rpc.KillEndedParams{IDs: ids})
	var left []string
	for _, s := range e.d.sessions {
		left = append(left, s.rec.Name)
	}
	_, emptyErr := e.d.killEnded(ctx, rpc.KillEndedParams{})
	again, againErr := e.d.killEnded(ctx, rpc.KillEndedParams{IDs: []string{exit1.rec.ID}})
	e.d.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	var killed []string
	for _, k := range res.Killed {
		killed = append(killed, k.Name)
		if k.Name == "wts" && (k.Worktree != wt || k.Branch != "adhoc/wts") {
			t.Errorf("worktree session reported as %+v", k)
		}
	}
	slices.Sort(killed)
	if want := []string{"cwdgone", "exit1", "failed", "wts"}; !slices.Equal(killed, want) {
		t.Errorf("killed %v, want %v", killed, want)
	}
	reasons := map[string]string{}
	for _, sk := range res.Skipped {
		reasons[sk.Name] = sk.Reason
	}
	for name, want := range map[string]string{
		"suspended": "suspended is no longer ended (suspended)", "suspending": "suspending is no longer ended (being suspended)",
		"starting": "starting is no longer ended (starting)", "queued": "queued is no longer ended (queued)",
		"idle": "idle is no longer ended (idle)", "working": "working is no longer ended (working)",
		"needs_input": "needs_input is no longer ended (needs input)", "done": "done is no longer ended (done)",
		"error": "error is no longer ended (error)", "live": "live is no longer ended (idle)",
	} {
		if reasons[name] != want {
			t.Errorf("skip reason of %s = %q, want %q", name, reasons[name], want)
		}
	}
	if len(res.Skipped) != 10 {
		t.Errorf("skipped %d (%+v), want 10 (the duplicate id is not reported)", len(res.Skipped), res.Skipped)
	}
	for _, name := range []string{"live", "suspended", "starting", "idle"} {
		if !slices.Contains(left, name) {
			t.Errorf("%s removed (left: %v)", name, left)
		}
	}
	if fi, err := os.Stat(wt); err != nil || !fi.IsDir() {
		t.Errorf("worktree directory removed: %v", err)
	}
	if rec := e.getRec(wts.rec.ID); rec.DesiredState != store.DesiredArchived || rec.Worktree != wt {
		t.Errorf("worktree session row = %+v", rec)
	}
	if emptyErr == nil || emptyErr.Error() != "no session to remove" {
		t.Errorf("empty ids: %v", emptyErr)
	}
	if againErr != nil || len(again.Killed) != 0 || len(again.Skipped) != 1 ||
		again.Skipped[0].Reason != fmt.Sprintf("no session %q", exit1.rec.ID) {
		t.Errorf("an id killed before: %+v, %v", again, againErr)
	}
	if !fl.has("removed 4 ended sessions · restore: M-x Restore") {
		t.Errorf("flashes = %q", fl.all())
	}
	for _, k := range res.Killed {
		if want := map[bool]string{true: "", false: rpc.NoRestoreFresh}[k.Name == "exit1"]; k.NoRestore != want {
			t.Errorf("%s: NoRestore %q, want %q", k.Name, k.NoRestore, want)
		}
	}
	if v := e.stateOf(live); v.State != string(status.Idle) || len(e.starts(live)) != 1 {
		t.Errorf("live session touched: %+v", v)
	}
}

// TestKillEndedShownNeighbour: the slot never lands on a session being
// removed with the shown one; with every session removed the placeholder
// comes back.
func TestKillEndedShownNeighbour(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	a, b, c := e.newSession("a"), e.newSession("b"), e.newSession("c")
	for _, id := range []string{a, b, c} {
		e.waitReady(id)
	}
	e.mustCall(rpc.MethodSessionShow, rpc.IDParams{ID: a}, nil)
	ctx := context.Background()
	end := func(ids ...string) rpc.KillEndedResult {
		e.d.mu.Lock()
		defer e.d.mu.Unlock()
		if err := e.d.refresh(ctx); err != nil {
			t.Fatal(err)
		}
		for _, s := range e.d.sessions {
			if slices.Contains(ids, s.rec.ID) {
				s.info = status.Info{State: status.Exited, Detail: "exit 0", Since: time.Now()}
			}
		}
		res, err := e.d.killEnded(ctx, rpc.KillEndedParams{IDs: ids})
		if err != nil {
			t.Fatal(err)
		}
		e.d.publishLocked(ctx)
		return res
	}
	if res := end(a, b); len(res.Killed) != 2 {
		t.Fatalf("killEnded a, b = %+v", res)
	}
	if s := e.state(); s.Shown != c || e.global(tmux.OptShown) != e.paneOf(c).ID {
		t.Errorf("shown after removing a and b = %q, want c", s.Shown)
	}
	if res := end(c); len(res.Killed) != 1 {
		t.Fatalf("killEnded c = %+v", res)
	}
	if ph := e.role(tmux.RolePlaceholder); e.global(tmux.OptShown) != ph.ID {
		t.Errorf("placeholder not in the slot after removing every session")
	}
}

// TestArchivedList: newest first, background rows left out, and every
// Problem value (a hung mount included, via statFn).
func TestArchivedList(t *testing.T) {
	e := newEnv(t)
	hung := filepath.Join(e.root, "hung")
	if err := os.MkdirAll(hung, 0o755); err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	old := statFn
	statFn = func(p string) (fs.FileInfo, error) {
		if p == hung {
			<-release
		}
		return os.Stat(p)
	}
	defer func() {
		close(release)
		e.stopDaemon()
		statFn = old
	}()
	e.startDaemon()
	live := e.newSession("live")
	base := time.Now().Add(-time.Hour)
	at := func(m int) time.Time { return time.UnixMilli(base.Add(time.Duration(m) * time.Minute).UnixMilli()) }
	ok := e.archivedRow(func(r *store.Session) { r.Name, r.ArchivedAt, r.Model, r.Profile = "ok", at(6), "haiku", "p" })
	e.writeTranscript(ok.ClaudeSessionID)
	e.archivedRow(func(r *store.Session) { r.Name, r.ArchivedAt, r.Cwd = "gone", at(5), filepath.Join(e.root, "nope") })
	e.archivedRow(func(r *store.Session) {
		r.Name, r.ArchivedAt = "wt", at(4)
		r.Worktree, r.Branch, r.Cwd = filepath.Join(e.root, "wt-gone"), "adhoc/wt", filepath.Join(e.root, "wt-gone", "sub")
	})
	e.archivedRow(func(r *store.Session) { r.Name, r.ArchivedAt = "notranscript", at(3) })
	e.archivedRow(func(r *store.Session) { r.Name, r.ArchivedAt, r.ClaudeSessionID = "dup", at(2), live })
	slow := e.archivedRow(func(r *store.Session) { r.Name, r.ArchivedAt, r.Cwd = "slow", at(1), hung })
	e.writeTranscript(slow.ClaudeSessionID)
	e.archivedRow(func(r *store.Session) { r.Name, r.ArchivedAt, r.Kind, r.AttachID = "bg", at(7), store.KindBG, "agent" })
	legacy := e.archivedRow(func(r *store.Session) { r.Name, r.ArchivedAt = "legacy", time.Time{} })
	e.writeTranscript(legacy.ClaudeSessionID)

	var res rpc.ArchivedResult
	e.mustCall(rpc.MethodSessionArchived, rpc.ArchivedParams{}, &res)
	var names, problems []string
	for _, v := range res.Sessions {
		names = append(names, v.Name)
		problems = append(problems, v.Problem)
	}
	// legacy has no archive time: its updated_at (now) makes it newest.
	if want := []string{"legacy", "ok", "gone", "wt", "notranscript", "dup", "slow"}; !slices.Equal(names, want) {
		t.Fatalf("names = %v, want %v", names, want)
	}
	if want := []string{"", "", problemCwdMissing, problemWorktreeGone, problemNoTranscript, "open as live", problemCwdUnavailable}; !slices.Equal(problems, want) {
		t.Errorf("problems = %q, want %q", problems, want)
	}
	if res.Keep != store.MaxArchivedSessions {
		t.Errorf("keep = %d", res.Keep)
	}
	if v := res.Sessions[1]; v.ID != ok.ID || v.Short != ok.ID[:8] || v.Model != "haiku" || v.Profile != "p" ||
		!v.KilledAt.Equal(ok.ArchivedAt) || v.ClaudeSessionID != ok.ClaudeSessionID {
		t.Errorf("ok row = %+v", v)
	}
	if res.Sessions[0].KilledAt.IsZero() {
		t.Error("legacy row has no killed time")
	}
	e.mustCall(rpc.MethodSessionArchived, rpc.ArchivedParams{Limit: 2}, &res)
	if len(res.Sessions) != 2 {
		t.Errorf("limit 2 → %d rows", len(res.Sessions))
	}
	// The hung mount refuses a restore, and the row stays archived.
	err := e.call(rpc.MethodSessionRestore, rpc.IDParams{ID: "slow"}, nil)
	if want := fmt.Sprintf("cannot restore %q: directory %s is not responding (a hung mount?); try again later", "slow", hung); err == nil || err.Error() != want {
		t.Errorf("restore on a hung mount: %v", err)
	}
	if rec := e.getRec(slow.ID); rec.DesiredState != store.DesiredArchived {
		t.Errorf("hung row = %+v", rec)
	}
}

func TestRestoreArchived(t *testing.T) {
	e := newEnv(t)
	e.cfg.Claude.ResumePrompt = "please continue"
	e.cfg.Profiles = map[string]config.Profile{"default": {}, "p": {Model: "haiku", PermissionMode: "acceptEdits", Orchestrate: true}}
	e.startDaemon()
	var nr rpc.NewResult
	e.mustCall(rpc.MethodSessionNew, rpc.NewParams{Name: "a", Cwd: e.cwd, Profile: "p"}, &nr)
	a := nr.ID
	e.prompted(a)
	other := e.newSession("other")
	e.waitReady(other)
	e.mustCall(rpc.MethodSessionKill, rpc.IDParams{ID: a}, nil)
	before := e.getRec(a)

	var res rpc.RestoreResult
	e.mustCall(rpc.MethodSessionRestore, rpc.IDParams{ID: "a"}, &res)
	if res.ID != a || res.Name != "a" || res.Renamed {
		t.Errorf("restore result = %+v", res)
	}
	rec := e.getRec(a)
	if rec.DesiredState != store.DesiredRunning || !rec.ArchivedAt.IsZero() || rec.ClaudeSessionID != before.ClaudeSessionID ||
		rec.Cwd != e.cwd || rec.Profile != "p" || rec.Model != "haiku" || rec.PermissionMode != "acceptEdits" || !rec.Orchestrate {
		t.Errorf("restored row = %+v", rec)
	}
	if rec.SortOrder <= before.SortOrder {
		t.Errorf("sort order %d, want after %d (end of the list)", rec.SortOrder, before.SortOrder)
	}
	waitFor(t, 10*time.Second, "second start of a", func() bool { return len(e.starts(a)) == 2 })
	l := e.starts(a)[1]
	argv := " " + strings.Join(l.Argv, " ") + " "
	if !strings.Contains(argv, " --resume "+a+" -n a ") || !strings.Contains(argv, "--model haiku") ||
		!strings.Contains(argv, "--permission-mode acceptEdits") || strings.Contains(argv, "please continue") ||
		strings.Contains(argv, "--session-id") {
		t.Errorf("restore argv = %q", l.Argv)
	}
	if lastArg(l) != "acceptEdits" {
		t.Errorf("last argument %q: a prompt was passed", lastArg(l))
	}
	s := e.waitState("a shown", 5*time.Second, func(s rpc.Snapshot) bool { return s.Shown == a })
	if v, ok := view(s, a); !ok || v.Name != "a" {
		t.Errorf("restored view = %+v", v)
	}
	e.waitReady(a)
	if kinds := e.eventKinds(a); !slices.Contains(kinds, eventKindRestore) || !slices.Contains(kinds, eventKindKill) {
		t.Errorf("events = %v", kinds)
	}
	// Restoring again: it is live now.
	if err := e.call(rpc.MethodSessionRestore, rpc.IDParams{ID: a}, nil); err == nil ||
		err.Error() != fmt.Sprintf("session %q is not killed (it is in the session list)", a) {
		t.Errorf("restore of a live session: %v", err)
	}
}

func TestRestoreRefusals(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	fresh := e.newSession("fresh") // never prompted: no transcript
	e.waitReady(fresh)
	e.mustCall(rpc.MethodSessionKill, rpc.IDParams{ID: fresh}, nil)
	live := e.newSession("live")
	e.waitReady(live)

	gone := e.archivedRow(func(r *store.Session) { r.Name, r.Cwd = "gone", filepath.Join(e.root, "nope") })
	e.writeTranscript(gone.ClaudeSessionID)
	wtPath := filepath.Join(e.root, "wt gone")
	wt := e.archivedRow(func(r *store.Session) {
		r.Name, r.Worktree, r.Branch, r.Cwd = "wt", wtPath, "adhoc/wt", wtPath
	})
	e.writeTranscript(wt.ClaudeSessionID)
	dup := e.archivedRow(func(r *store.Session) { r.Name, r.ClaudeSessionID = "dup", live })
	e.writeTranscript(live)
	bg := e.archivedRow(func(r *store.Session) { r.Name, r.Kind, r.AttachID = "bgs", store.KindBG, "agent" })
	amb1 := e.archivedRow(func(r *store.Session) { r.ID, r.Name = "abcd1111-0000-4000-8000-000000000000", "amb1" })
	amb2 := e.archivedRow(func(r *store.Session) { r.ID, r.Name = "abcd2222-0000-4000-8000-000000000000", "amb2" })

	for _, c := range []struct{ ref, want string }{
		{"nope", `no killed session "nope" (adhoc restore lists them)`},
		{"live", `session "live" is not killed (it is in the session list)`},
		{"abcd", `killed session "abcd" is ambiguous (2 matches); use more of its id`},
		{"fresh", fmt.Sprintf(`cannot restore "fresh": claude kept no transcript of conversation %s (it never got a prompt, or ~/.claude/projects was cleaned)`, fresh[:8])},
		{"gone", fmt.Sprintf(`cannot restore "gone": directory %s no longer exists`, gone.Cwd)},
		{"wt", fmt.Sprintf(`cannot restore "wt": its worktree %s no longer exists; branch adhoc/wt may still exist: recreate the worktree inside its repository with "git worktree add '%s' adhoc/wt", then restore again`, wtPath, wtPath)},
		{"dup", fmt.Sprintf(`cannot restore "dup": its conversation %s is already open as session "live"`, live[:8])},
		{"bgs", `cannot restore "bgs": it was attached to a Claude background session; attach it again from the palette (Claude background sessions)`},
	} {
		err := e.call(rpc.MethodSessionRestore, rpc.IDParams{ID: c.ref}, nil)
		if err == nil || err.Error() != c.want {
			t.Errorf("restore %s: %v\nwant %s", c.ref, err, c.want)
		}
	}
	for _, rec := range []*store.Session{gone, wt, dup, bg, amb1, amb2} {
		back := e.getRec(rec.ID)
		if back.DesiredState != store.DesiredArchived || back.Name != rec.Name || back.SortOrder != rec.SortOrder ||
			!back.ArchivedAt.Equal(rec.ArchivedAt) {
			t.Errorf("row %s changed: %+v", rec.Name, back)
		}
	}
	if rec := e.getRec(fresh); rec.DesiredState != store.DesiredArchived {
		t.Errorf("fresh row = %+v", rec)
	}
	if s := e.state(); len(s.Sessions) != 1 {
		t.Errorf("sessions after refusals = %+v", s.Sessions)
	}
	// A unique prefix works (and is then refused for its own reason).
	if err := e.call(rpc.MethodSessionRestore, rpc.IDParams{ID: "abcd1"}, nil); err == nil || !strings.Contains(err.Error(), `"amb1"`) {
		t.Errorf("restore by unique prefix: %v", err)
	}
}

func TestRestoreNameClash(t *testing.T) {
	e := newEnv(t)
	fl := recordFlashes(e)
	e.startDaemon()
	a := e.newSession("api")
	e.prompted(a)
	e.mustCall(rpc.MethodSessionKill, rpc.IDParams{ID: a}, nil)
	e.newSession("api")
	e.newSession("api-2")
	var res rpc.RestoreResult
	e.mustCall(rpc.MethodSessionRestore, rpc.IDParams{ID: "api"}, &res)
	if res.ID != a || res.Name != "api-3" || !res.Renamed || res.OldName != "api" {
		t.Errorf("restore result = %+v", res)
	}
	if !fl.has("restored as api-3 (api is taken)") {
		t.Errorf("flashes = %q", fl.all())
	}
	waitFor(t, 10*time.Second, "second start", func() bool { return len(e.starts(a)) == 2 })
	if l := e.starts(a)[1]; !slices.Contains(l.Argv, "api-3") {
		t.Errorf("argv = %q, want -n api-3", l.Argv)
	}
}

func TestRestoreLaunchFailureRollsBack(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	a := e.newSession("api")
	e.prompted(a)
	e.mustCall(rpc.MethodSessionKill, rpc.IDParams{ID: a}, nil)
	e.newSession("api") // the restore would rename it
	before := e.getRec(a)
	ctx := context.Background()

	e.d.mu.Lock()
	sess := e.d.lay.session
	e.d.lay.session = "no-such-session"
	_, err := e.d.restoreArchived(ctx, a)
	e.d.lay.session = sess
	n := len(e.d.sessions)
	e.d.mu.Unlock()
	if err == nil || !strings.Contains(err.Error(), `cannot restore "api"`) {
		t.Fatalf("restore with a failing new-window: %v", err)
	}
	if n != 1 {
		t.Errorf("%d sessions after a failed restore, want 1", n)
	}
	rec := e.getRec(a)
	if rec.DesiredState != store.DesiredArchived || rec.Name != "api" || rec.SortOrder != before.SortOrder ||
		!rec.ArchivedAt.Equal(before.ArchivedAt) {
		t.Errorf("row after a failed restore = %+v, want %+v", rec, before)
	}
	if len(e.starts(a)) != 1 {
		t.Errorf("claude started by a failed restore")
	}
	// It can still be restored afterwards.
	var res rpc.RestoreResult
	e.mustCall(rpc.MethodSessionRestore, rpc.IDParams{ID: a}, &res)
	if res.Name != "api-2" || !res.Renamed {
		t.Errorf("restore after the failure = %+v", res)
	}
}

// A failed restore of a row archived before v0.10.5 (no archived_at)
// keeps its "killed" time: the list sorts it by updated_at, which the
// rollback's write would renew.
func TestRestoreRollbackKeepsOldRowsPlace(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	old := time.UnixMilli(time.Now().Add(-time.Hour).UnixMilli())
	rec := e.archivedRow(func(r *store.Session) { r.Name, r.ArchivedAt, r.UpdatedAt = "legacy", time.Time{}, old })
	e.writeTranscript(rec.ClaudeSessionID)
	e.d.mu.Lock()
	sess := e.d.lay.session
	e.d.lay.session = "no-such-session"
	_, err := e.d.restoreArchived(context.Background(), "legacy")
	e.d.lay.session = sess
	e.d.mu.Unlock()
	if err == nil {
		t.Fatal("restore with a failing new-window succeeded")
	}
	var av rpc.ArchivedResult
	e.mustCall(rpc.MethodSessionArchived, rpc.ArchivedParams{}, &av)
	if len(av.Sessions) != 1 || !av.Sessions[0].KilledAt.Equal(old) {
		t.Errorf("killed time after a failed restore = %+v, want %v", av.Sessions, old)
	}
}

func TestRestoreAfterRestart(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	b := e.newSession("b")
	e.prompted(b)
	e.mustCall(rpc.MethodSessionKill, rpc.IDParams{ID: b}, nil)
	e.stopDaemon()
	e.startDaemon()
	if s := e.state(); len(s.Sessions) != 0 {
		t.Fatalf("killed session back after a restart: %+v", s.Sessions)
	}
	var list rpc.ArchivedResult
	e.mustCall(rpc.MethodSessionArchived, rpc.ArchivedParams{}, &list)
	if len(list.Sessions) != 1 || list.Sessions[0].ID != b || list.Sessions[0].Problem != "" {
		t.Fatalf("archived after a restart = %+v", list)
	}
	e.mustCall(rpc.MethodSessionRestore, rpc.IDParams{ID: "b"}, nil)
	e.waitReady(b)
	if l := e.starts(b); len(l) != 2 || !slices.Contains(l[1].Argv, "--resume") {
		t.Errorf("starts = %+v", l)
	}
}

// TestRestoreUsageNotDoubled: a restored session's tokens before the kill
// stay in the killed total only; its own count starts at the restore.
func TestRestoreUsageNotDoubled(t *testing.T) {
	d := usageDaemon(t)
	ctx := t.Context()
	now := time.Now()
	x := filepath.Join(t.TempDir(), "x.jsonl")
	if err := os.WriteFile(x, []byte(usageLine("x1", 100, now)), 0o600); err != nil {
		t.Fatal(err)
	}
	target := usageTarget{id: "x", transcript: x}
	d.updateUsage(ctx, []usageTarget{target})
	d.updateUsage(ctx, []usageTarget{{id: "x", forget: true}, {id: "x", transcript: x, restored: true}})
	if v := d.usage.sessionView("x"); v != nil {
		t.Errorf("restored session's usage = %+v, want none yet", v)
	}
	f, err := os.OpenFile(x, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(usageLine("x2", 7, now)); err != nil {
		t.Fatal(err)
	}
	f.Close()
	d.updateUsage(ctx, []usageTarget{target})
	if v := d.usage.sessionView("x"); v == nil || v.Input != 7 {
		t.Errorf("session usage after the restore = %+v, want 7", v)
	}
	res := d.usageGetFor(ctx, rpc.UsageParams{Since: now.Add(-time.Hour)}, []usageTarget{target})
	if res.Killed.Input != 100 || res.Total.Input != 7 || res.SinceTotal.Input != 107 || res.Today.Input != 107 {
		t.Errorf("usage.get = killed %d total %d since %d today %d, want 100/7/107/107",
			res.Killed.Input, res.Total.Input, res.SinceTotal.Input, res.Today.Input)
	}
	if got := d.usage.todayOf([]string{"x"}); got == nil || got.Input != 107 {
		t.Errorf("today = %+v, want 107", got)
	}
	// A restarted daemon reads the baseline back from KV.
	d2 := &Daemon{st: d.st, usage: newUsageState(), log: d.log}
	d2.updateUsage(ctx, []usageTarget{target})
	if v := d2.usage.sessionView("x"); v == nil || v.Input != 7 {
		t.Errorf("session usage after a daemon restart = %+v, want 7", v)
	}
}

// TestPruneOnStartupAndKill: an old database with more archived rows
// than the cap is cut on startup (with the pruned rows' KV entries),
// and again after a kill; transcripts are never touched.
func TestPruneOnStartupAndKill(t *testing.T) {
	e := newEnv(t)
	st, err := store.Open(e.p.DBFile)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	base := time.Now().Add(-24 * time.Hour)
	var oldest string
	for i := range store.MaxArchivedSessions + 5 {
		id := uuid.NewString()
		if i == 0 {
			oldest = id
		}
		rec := &store.Session{ID: id, ClaudeSessionID: id, Name: fmt.Sprintf("old-%03d", i), Cwd: e.cwd,
			DesiredState: store.DesiredArchived, ArchivedAt: base.Add(time.Duration(i) * time.Second)}
		if err := st.CreateSession(ctx, rec); err != nil {
			t.Fatal(err)
		}
	}
	for _, k := range []string{kvTrustPrefix, kvLastPrefix, usage.KVPrefix} {
		if err := st.SetKV(ctx, k+oldest, "x"); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()
	tr := e.writeTranscript(oldest)
	e.startDaemon()
	list, err := e.d.st.ListArchived(ctx, 0)
	if err != nil || len(list) != store.MaxArchivedSessions {
		t.Fatalf("archived after startup = %d, %v", len(list), err)
	}
	if _, err := e.d.st.GetSession(ctx, oldest); err == nil {
		t.Error("oldest archived row kept")
	}
	for _, k := range []string{kvTrustPrefix, kvLastPrefix, usage.KVPrefix} {
		if _, err := e.d.st.GetKV(ctx, k+oldest); err == nil {
			t.Errorf("KV %s of a pruned row kept", k)
		}
	}
	if _, err := os.Stat(tr); err != nil {
		t.Errorf("transcript of a pruned row: %v", err)
	}
	a := e.newSession("a")
	e.mustCall(rpc.MethodSessionKill, rpc.IDParams{ID: a}, nil)
	list, _ = e.d.st.ListArchived(ctx, 0)
	if len(list) != store.MaxArchivedSessions || list[0].ID != a {
		t.Errorf("after a kill: %d archived, newest %s", len(list), list[0].Name)
	}
}

// A claude that takes 2 s to exit after the kill's SIGHUP (as a real one
// running its SessionEnd hooks may): a restore sent right after the kill
// waits for it, so two claudes never run on the same conversation.
func TestRestoreWaitsForKilledClaude(t *testing.T) {
	dir := t.TempDir()
	logf := filepath.Join(dir, "slow.log")
	bin := filepath.Join(dir, "slowclaude")
	script := "#!/bin/sh\necho \"start $$ $*\" >> " + logf + "\n" +
		"trap 'echo \"hup $$\" >> " + logf + "; sleep 2; echo \"exit $$\" >> " + logf + "; exit 0' HUP\n" +
		"while :; do sleep 0.1; done\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	e := newEnv(t, withClaude(bin))
	e.startDaemon()
	a := e.newSession("a")
	e.writeTranscript(e.getRec(a).ClaudeSessionID)
	waitFor(t, 5*time.Second, "claude started", func() bool {
		b, _ := os.ReadFile(logf)
		return strings.Contains(string(b), " -n a\n")
	})
	e.mustCall(rpc.MethodSessionKill, rpc.IDParams{ID: a}, nil)
	var av rpc.ArchivedResult
	e.mustCall(rpc.MethodSessionArchived, rpc.ArchivedParams{}, &av)
	if len(av.Sessions) != 1 || av.Sessions[0].Problem != problemStillRunning {
		t.Errorf("archived right after the kill = %+v, want problem %q", av.Sessions, problemStillRunning)
	}
	e.mustCall(rpc.MethodSessionRestore, rpc.IDParams{ID: "a"}, nil)
	ok := false
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline) && !ok; time.Sleep(50 * time.Millisecond) {
		b, _ := os.ReadFile(logf)
		ok = strings.Count(string(b), " -n a\n") == 2
	}
	b, _ := os.ReadFile(logf)
	if !ok {
		t.Fatalf("no second start:\n%s", b)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	firstExit, secondStart, starts := -1, -1, 0
	for i, l := range lines {
		if strings.HasPrefix(l, "start ") && strings.HasSuffix(l, " -n a") {
			if starts++; starts == 2 {
				secondStart = i
			}
		}
		if strings.HasPrefix(l, "exit ") && firstExit < 0 {
			firstExit = i
		}
	}
	if secondStart < 0 || firstExit < 0 || secondStart < firstExit {
		t.Errorf("the restored claude started before the killed one exited:\n%s", b)
	}
}

// A claude running on the conversation outside adhoc (its sessions json
// names the conversation) blocks the restore at once: adhoc did not stop
// it, so it is not waited for (v0.10.5 review).
func TestRestoreRefusesConversationInUse(t *testing.T) {
	e := newEnv(t)
	e.beforeRun = func(d *Daemon) {
		d.after = func(dur time.Duration) <-chan time.Time {
			if dur == suspendWait {
				dur = 3 * time.Second
			}
			return time.After(dur)
		}
	}
	e.startDaemon()
	rec := e.archivedRow(func(r *store.Session) { r.Name = "busy" })
	e.writeTranscript(rec.ClaudeSessionID)
	sdir := filepath.Join(e.p.ClaudeHome, "sessions")
	if err := os.MkdirAll(sdir, 0o755); err != nil {
		t.Fatal(err)
	}
	pid := os.Getpid()
	js := fmt.Sprintf(`{"pid":%d,"sessionId":%q,"procStart":%q,"status":"idle"}`, pid, rec.ClaudeSessionID, pidStart(pid))
	if err := os.WriteFile(filepath.Join(sdir, fmt.Sprint(pid)+".json"), []byte(js), 0o600); err != nil {
		t.Fatal(err)
	}
	var av rpc.ArchivedResult
	e.mustCall(rpc.MethodSessionArchived, rpc.ArchivedParams{}, &av)
	if len(av.Sessions) != 1 || av.Sessions[0].Problem != problemStillRunning {
		t.Errorf("archived = %+v, want problem %q", av.Sessions, problemStillRunning)
	}
	t0 := time.Now()
	err := e.call(rpc.MethodSessionRestore, rpc.IDParams{ID: "busy"}, nil)
	if el := time.Since(t0); el >= 2*time.Second {
		t.Errorf("restore waited %v for a claude adhoc did not stop", el)
	}
	want := fmt.Sprintf(`cannot restore "busy": a claude (pid %d) is still running on its conversation %s`, pid, rec.ClaudeSessionID[:8])
	if err == nil || !strings.HasPrefix(err.Error(), want) {
		t.Errorf("restore = %v, want %s…", err, want)
	}
	if back := e.getRec(rec.ID); back.DesiredState != store.DesiredArchived {
		t.Errorf("row changed: %+v", back)
	}
}
