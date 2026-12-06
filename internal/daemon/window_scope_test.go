package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/guardwin"
	"github.com/ChahwanSong/adhoc/internal/hook"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/store"
)

// Tests for the v0.11.0 pre-release scope: coverage of every dangerous
// pattern but the never list, the subagent checkbox, 24h windows in every
// mode, idle close off by default, and the daemon's limit on open
// attempts.

// TestCheckCoverageB: on a ticked normal host every dangerous-pattern ask
// is skipped (switch configuration, systemctl stop, a user pattern);
// never patterns, critical and unticked hosts and uncoverable refs still
// ask.
func TestCheckCoverageB(t *testing.T) {
	fx := newWinFixture(t)
	fx.mustOpen([]string{"gpu3"}, 30*time.Minute)
	for _, pat := range []string{"reboot", "configure", "write", "commit", "reload", "copy run start",
		"systemctl stop|restart <critical>", "service <critical> stop|restart", "interface down", "drop database"} {
		if res := fx.check(fx.checkParams(refsOn("gpu3", pat))); !res.Covered {
			t.Errorf("%q on gpu3: not covered", pat)
		}
	}
	for name, refs := range map[string][]guardwin.Ref{
		"never rm -rf":         refsOn("gpu3", "rm -rf"),
		"never erase":          refsOn("gpu3", "erase"),
		"never mkfs":           refsOn("gpu3", "mkfs"),
		"never disable":        refsOn("gpu3", "systemctl disable|mask|kill <critical>"),
		"critical host":        refsOn("stor1", "configure"),
		"critical alias":       refsOn("s1", "reboot"),
		"unticked host":        refsOn("gpu4", "configure"),
		"decoded":              refsOn("gpu3", "reboot (base64)"),
		"fallback":             {{Kind: guardwin.KindDanger, Pattern: "reboot", Host: "gpu3", Known: true, Fallback: true}},
		"obfuscated":           {{Kind: guardwin.KindObfuscated, Pattern: "decoded script piped to shell", Host: "gpu3", Known: true}},
		"too complex":          {{Kind: guardwin.KindOpaque, Pattern: "command too complex to check", Host: "?"}},
		"critical-host write":  {{Kind: guardwin.KindWrite, Pattern: "non-read-only command on critical host", Host: "stor1", Known: true, Critical: true}},
		"self":                 {{Kind: guardwin.KindSelf, Pattern: "adhoc session control"}},
		"protected":            {{Kind: guardwin.KindProtected, Pattern: "change to a guard input file"}},
		"unknown host":         {{Kind: guardwin.KindDanger, Pattern: "reboot", Label: "x9"}},
		"dynamic host":         {{Kind: guardwin.KindDanger, Pattern: "reboot", Host: "gpu3", Known: true, Dynamic: true}},
		"mixed with never":     append(refsOn("gpu3", "configure"), refsOn("gpu3", "rm -rf")...),
		"mixed with unticked":  append(refsOn("gpu3", "reboot"), refsOn("gpu4", "reboot")...),
		"pane-dependent keys":  {{Kind: guardwin.KindOpaque, Pattern: "pane-dependent keys typed into an SSH window", Host: "gpu3", Known: true}},
		"indirect (a script)":  {{Kind: guardwin.KindDanger, Pattern: "reboot", Host: "gpu3", Known: true, Indirect: true}},
		"mapped (ssh -F)":      {{Kind: guardwin.KindDanger, Pattern: "reboot", Host: "gpu3", Known: true, Mapped: true}},
		"empty (no findings)":  nil,
		"unknown kind":         {{Kind: "unknown", Pattern: "reboot", Host: "gpu3", Known: true}},
		"local finding":        {{Kind: guardwin.KindLocal, Pattern: "local: reboot", Host: "gpu3", Known: true}},
		"opaque critical host": {{Kind: guardwin.KindOpaque, Pattern: "unreadable remote command on critical host", Host: "stor1", Known: true, Critical: true}},
	} {
		if res := fx.check(fx.checkParams(refs)); res.Covered {
			t.Errorf("%s: covered", name)
		}
	}
	// [guard.window] coverable narrows it.
	fx = newWinFixture(t)
	fx.locked(func() { fx.d.cfg.Guard.Window.Coverable = []string{"reboot"} })
	fx.mustOpen([]string{"gpu3"}, 30*time.Minute)
	if !fx.check(fx.checkParams(refsOn("gpu3", "reboot"))).Covered || fx.check(fx.checkParams(refsOn("gpu3", "configure"))).Covered {
		t.Error("narrowed coverable")
	}
	if pre, _ := fx.prepare(); pre.CoverAll || len(pre.Coverable) != 1 || pre.Coverable[0] != "reboot" {
		t.Errorf("narrowed prepare: %v %v", pre.CoverAll, pre.Coverable)
	}
}

// TestCheckUserNever: the daemon applies [[guard.patterns]] never = true
// and [guard.window] never too (review M2), and the popup lists them.
func TestCheckUserNever(t *testing.T) {
	fx := newWinFixture(t)
	fx.locked(func() {
		fx.d.cfg.Guard.Patterns = []config.GuardPattern{
			{Name: "drop database", Regexp: `(?i)drop\s+database`, Never: true},
			{Name: "restart app", Regexp: `appctl\s+restart`},
		}
		fx.d.cfg.Guard.Window.Never = []string{"configure"}
	})
	fx.mustOpen([]string{"gpu3"}, 30*time.Minute)
	for pat, want := range map[string]bool{"drop database": false, "configure": false, "restart app": true, "reboot": true} {
		if got := fx.check(fx.checkParams(refsOn("gpu3", pat))).Covered; got != want {
			t.Errorf("%q: covered %v, want %v", pat, got, want)
		}
	}
	pre := fx.prepareFor(fx.s.rec.ID, true)
	if !slices.Contains(pre.NeverShort, "drop database") || !slices.Contains(pre.NeverShort, "configure") {
		t.Errorf("NeverShort %q", pre.NeverShort)
	}
}

// openSub opens a window through prepare and open with the subagent
// checkbox set to sub.
func (fx *winFixture) openSub(hosts []string, dur time.Duration, sub bool) rpc.WindowView {
	fx.t.Helper()
	pre, err := fx.prepare()
	if err != nil || pre.Refusal != "" {
		fx.t.Fatalf("prepare: %v %q", err, pre.Refusal)
	}
	ctx := fx.ctx(fxPopup)
	pi, refusal := fx.d.checkOpenPeer(ctx)
	fx.d.mu.Lock()
	defer fx.d.mu.Unlock()
	res, err := fx.d.windowOpen(ctx, rpc.GuardWindowOpenParams{Nonce: pre.Nonce, SID: fx.s.rec.ID, Hosts: hosts,
		DurationSec: int64(dur / time.Second), Subagents: sub}, pi, refusal)
	if err != nil {
		fx.t.Fatalf("open: %v", err)
	}
	return res.(rpc.WindowView)
}

// TestCheckSubagentsIncluded: with the checkbox on, a subagent's call
// (agent_id) and a call while subagents run are covered under the same
// rules, and the window says so; off keeps the main-agent-only rule.
func TestCheckSubagentsIncluded(t *testing.T) {
	fx := newWinFixture(t)
	v := fx.openSub([]string{"gpu3"}, 30*time.Minute, true)
	if !v.Subagents {
		t.Errorf("view %+v", v)
	}
	if ev := fx.events(eventKindGuardWindow); len(ev) != 1 ||
		ev[0] != "opened: gpu3 for 30m [mode default] [subagents included] by popup pid 900 /dev/pts/5" {
		t.Errorf("open event %q", ev)
	}
	if len(fx.flashs) != 1 || !strings.Contains(fx.flashs[0], "· subagent commands too") {
		t.Errorf("flash %q", fx.flashs)
	}
	p := fx.checkParams(refsOn("gpu3", "reboot"))
	p.AgentID, p.AgentType = "a1", "fake:worker"
	res := fx.check(p)
	if !res.Covered || !res.Subagents {
		t.Fatalf("subagent call: %+v", res)
	}
	if ev := fx.events(eventKindGuardSkip); len(ev) != 1 || ev[0] != "skipped (maintenance window): summary (subagent fake:worker)" {
		t.Errorf("skip event %q", ev)
	}
	// The same rules: a never pattern, another host still ask.
	p.Refs = refsOn("gpu3", "rm -rf")
	if fx.check(p).Covered {
		t.Error("subagent never pattern covered")
	}
	p.Refs = refsOn("gpu4", "reboot")
	if fx.check(p).Covered {
		t.Error("subagent unticked host covered")
	}
	// A main-agent call while a subagent runs (or one without agent_id).
	fx.locked(func() {
		fx.d.windowHookEvent(context.Background(), fx.s, hook.Event{Event: hook.SubagentStart, AgentID: "a1"})
	})
	q := fx.checkParams(refsOn("gpu3", "reboot"))
	if !fx.check(q).Covered {
		t.Error("main-agent call while a subagent runs: not covered with subagents included")
	}
	fx.d.mu.Lock()
	st := fx.d.windowStatusLocked()
	fx.d.mu.Unlock()
	if len(st.Windows) != 1 || !st.Windows[0].Subagents {
		t.Errorf("status %+v", st)
	}

	// Off: the strict rule.
	fx = newWinFixture(t)
	v = fx.openSub([]string{"gpu3"}, 30*time.Minute, false)
	if v.Subagents {
		t.Errorf("view %+v", v)
	}
	p = fx.checkParams(refsOn("gpu3", "reboot"))
	p.AgentID = "a1"
	if res := fx.check(p); res.Covered || res.Subagents {
		t.Errorf("subagent call, checkbox off: %+v", res)
	}
	p.AgentID = ""
	if res := fx.check(p); !res.Covered || res.Subagents {
		t.Errorf("main call, checkbox off: %+v", res)
	}
}

// TestOpenNoPrompt24h: a Claude that cannot prompt gets up to 24h (no
// 30-minute cap), with the warning in the view and the flash.
func TestOpenNoPrompt24h(t *testing.T) {
	for _, mode := range []string{"bypassPermissions", "auto", "dontAsk", ""} {
		fx := newWinFixture(t)
		fx.s.lastMode, fx.s.lastModeSeen = mode, mode != ""
		v := fx.mustOpen([]string{"gpu3"}, 24*time.Hour)
		if !v.NoPrompt || v.Until.Sub(v.OpenedAt) != 24*time.Hour || v.CappedMode != "" {
			t.Errorf("%q: view %+v", mode, v)
		}
		want := "· Claude cannot prompt in " + mode
		if mode == "" {
			want = "· Claude's mode is unknown (treated as unable to prompt)"
		}
		if len(fx.flashs) != 1 || !strings.Contains(fx.flashs[0], "for 24h") || !strings.Contains(fx.flashs[0], want) {
			t.Errorf("%q: flash %q", mode, fx.flashs)
		}
		// Still covered after 23 hours in that mode.
		fx.clock.advance(23*time.Hour, 23*time.Hour)
		p := fx.checkParams(refsOn("gpu3", "reboot"))
		p.PermissionMode, p.ModeKnown = mode, mode != ""
		if !fx.check(p).Covered {
			t.Errorf("%q: not covered at hour 23", mode)
		}
		fx.clock.advance(time.Hour, time.Hour)
		if fx.check(p).Covered {
			t.Errorf("%q: covered past 24h", mode)
		}
	}
}

// TestWindowIdleOffByDefault: with the default config a quiet window
// stays open until it expires; idle_close set closes it.
func TestWindowIdleOffByDefault(t *testing.T) {
	ctx := context.Background()
	fx := newWinFixture(t)
	fx.mustOpen([]string{"gpu3"}, 8*time.Hour)
	fx.clock.advance(5*time.Hour, 5*time.Hour)
	fx.locked(func() { fx.d.windowTick(ctx) })
	if len(fx.d.wins.windows) != 1 {
		t.Fatalf("closed after 5h without activity: %q", fx.events(eventKindGuardWindow))
	}
	if !fx.check(fx.checkParams(refsOn("gpu3", "reboot"))).Covered {
		t.Error("not covered after 5h without activity")
	}
	fx.clock.advance(3*time.Hour, 3*time.Hour)
	fx.locked(func() { fx.d.windowTick(ctx) })
	if ev := fx.events(eventKindGuardWindow); ev[len(ev)-1] != "expired: 1 skipped" {
		t.Errorf("end %q", ev)
	}
}

// prepareFor runs prepare for session sid as the popup (peek or not).
func (fx *winFixture) prepareFor(sid string, peek bool) rpc.GuardWindowPrepare {
	fx.t.Helper()
	ctx := fx.ctx(fxPopup)
	pi, refusal := fx.d.checkOpenPeer(ctx)
	fx.d.mu.Lock()
	defer fx.d.mu.Unlock()
	res, err := fx.d.windowPrepare(ctx, rpc.GuardWindowPrepareParams{SID: sid, Peek: peek}, pi, refusal)
	if err != nil {
		fx.t.Fatalf("prepare %s: %v", sid, err)
	}
	return res.(rpc.GuardWindowPrepare)
}

// TestOpenAttemptLimit: past 6 nonces without a successful open in 10
// minutes, prepare is refused for 10 minutes and the live nonces are
// dropped; peeks and refused peers do not count; a successful open
// clears the count; the limit also holds across sessions.
func TestOpenAttemptLimit(t *testing.T) {
	fx := newWinFixture(t)
	sid := fx.s.rec.ID
	for range 10 {
		if pre := fx.prepareFor(sid, true); pre.Nonce != "" || pre.Refusal != "" {
			t.Fatalf("peek %+v", pre)
		}
	}
	// A caller that fails the peer checks does not count either.
	delete(fx.proc.adhoc, fxPopup)
	for range 10 {
		if _, err := fx.prepare(); err == nil {
			t.Fatal("not-adhoc prepare passed")
		}
	}
	fx.proc.adhoc[fxPopup] = true
	var nonces []string
	for i := range windowAttemptsMax {
		pre := fx.prepareFor(sid, false)
		if pre.Nonce == "" || pre.Refusal != "" {
			t.Fatalf("prepare %d: %+v", i+1, pre)
		}
		nonces = append(nonces, pre.Nonce)
		fx.clock.advance(time.Minute, time.Minute)
	}
	pre := fx.prepareFor(sid, false)
	if pre.Nonce != "" || pre.Refusal != "too many attempts to open a maintenance window; try again in 10m" {
		t.Fatalf("7th prepare: %+v", pre)
	}
	if ev := fx.events(eventKindGuardRefused); len(ev) == 0 ||
		ev[len(ev)-1] != "refused: too many attempts (6 popups without an open in 10m); refused for 10m" {
		t.Errorf("refused events %q", ev)
	}
	if !strings.Contains(fx.flashs[len(fx.flashs)-1], "maintenance window refused: too many attempts") {
		t.Errorf("flash %q", fx.flashs)
	}
	// The nonces handed out before are dropped.
	if _, err := fx.openNonce(nonces[len(nonces)-1], []string{"gpu3"}, 30*time.Minute); err == nil || err.Error() != refuseNonce {
		t.Errorf("open with an earlier nonce: %v", err)
	}
	// Refused while the lock holds, peeks included (an open window can
	// still be closed: Open is set).
	fx.clock.advance(9*time.Minute, 9*time.Minute)
	if pre := fx.prepareFor(sid, false); !strings.HasPrefix(pre.Refusal, "too many attempts") || pre.Nonce != "" {
		t.Errorf("during the lock: %+v", pre)
	}
	if pre := fx.prepareFor(sid, true); pre.Refusal != "too many attempts to open a maintenance window; try again in 1m" {
		t.Errorf("peek during the lock: %q", pre.Refusal)
	}
	fx.clock.advance(time.Minute, time.Minute)
	pre = fx.prepareFor(sid, false)
	if pre.Nonce == "" || pre.Refusal != "" {
		t.Fatalf("after the lock: %+v", pre)
	}
	// A successful open clears the count.
	for range windowAttemptsMax - 2 {
		fx.prepareFor(sid, false)
	}
	fx.mustOpenNonce(pre.Nonce)
	for i := range windowAttemptsMax {
		if pre := fx.prepareFor(sid, false); pre.Refusal != "" {
			t.Fatalf("after an open, prepare %d: %q", i+1, pre.Refusal)
		}
	}
	if pre := fx.prepareFor(sid, true); pre.Open == nil {
		t.Error("peek: the open window is not shown")
	}
	if pre := fx.prepareFor(sid, false); pre.Open == nil || !strings.HasPrefix(pre.Refusal, "too many attempts") {
		t.Errorf("locked with a window open: open %v refusal %q", pre.Open != nil, pre.Refusal)
	}

	// Across sessions: 5 + 5 + 2 nonces reach the limit of 12.
	fx = newWinFixture(t)
	var sids []string
	fx.locked(func() {
		for i, pid := range []int{501, 502} {
			fx.proc.stats[pid] = procStat{ppid: fxServer, start: "77" + string(rune('8'+i))}
			s := &session{rec: &store.Session{ID: "bbbbbbbb-222" + string(rune('0'+i)), Name: "s" + string(rune('b'+i)), Cwd: "/w",
				ClaudePID: pid, LaunchCount: 1}, claudeStart: fx.proc.stats[pid].start, lastMode: "default", lastModeSeen: true}
			fx.d.sessions = append(fx.d.sessions, s)
		}
		for _, s := range fx.d.sessions {
			sids = append(sids, s.rec.ID)
		}
	})
	for i, n := range []int{5, 5, 2} {
		for j := range n {
			if pre := fx.prepareFor(sids[i], false); pre.Refusal != "" {
				t.Fatalf("session %d prepare %d: %q", i, j+1, pre.Refusal)
			}
		}
	}
	if pre := fx.prepareFor(sids[2], false); !strings.HasPrefix(pre.Refusal, "too many attempts") {
		t.Errorf("13th across sessions: %q", pre.Refusal)
	}
	if pre := fx.prepareFor(sids[0], false); !strings.HasPrefix(pre.Refusal, "too many attempts") {
		t.Errorf("another session during the global lock: %q", pre.Refusal)
	}
	if ev := fx.events(eventKindGuardRefused); len(ev) != 1 || !strings.Contains(ev[0], "across sessions (12 popups") {
		t.Errorf("global events %q", ev)
	}
}

// TestAttemptLimitClock: attempts older than the window fall out, and a
// clock that jumps back does not lock forever.
func TestAttemptLimitClock(t *testing.T) {
	var a attemptLimit
	t0 := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	n := 0
	add := func(sid string, at time.Time) string {
		n++
		why, _ := a.add(sid, fmt.Sprint("n", n), at)
		return why
	}
	for i := range windowAttemptsMax {
		if why := add("s", t0.Add(time.Duration(i)*2*time.Minute)); why != "" {
			t.Fatalf("attempt %d: %s", i+1, why)
		}
	}
	// 11 minutes after the first: it fell out, so a 7th is allowed.
	if why := add("s", t0.Add(11*time.Minute)); why != "" {
		t.Errorf("after the first fell out: %s", why)
	}
	if why := add("s", t0.Add(11*time.Minute)); why == "" {
		t.Error("6 within 10m then one more: not locked")
	}
	if left := a.locked("s", t0.Add(11*time.Minute)); left != windowLockout {
		t.Errorf("left %v", left)
	}
	// The clock jumps back an hour: the lock (now 70 minutes ahead) is
	// dropped instead of holding for 70 minutes.
	if left := a.locked("s", t0.Add(-time.Hour)); left != 0 {
		t.Errorf("after a clock jump back: %v", left)
	}
	a.used("s", "n1")
	if left := a.locked("other", t0); left != 0 {
		t.Errorf("other session locked: %v", left)
	}
}

// TestAttemptLimitRotation: the review's M1. A per-session lock used to
// drop that session's attempts from the count across sessions, so
// rotating through sessions never reached the global limit (120 nonces,
// 360 codes across 20 sessions in 140 s). The list across sessions now
// keeps them: rotating through 20 sessions is refused at the 13th nonce
// without an open. A successful open removes only its own nonce from it.
func TestAttemptLimitRotation(t *testing.T) {
	var a attemptLimit
	t0 := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	// The review's run: one session after another, popups until each is
	// locked (6 nonces, the 7th refused), 20 sessions within 140 s.
	handed, i := 0, 0
	for s := 0; s < 20; s++ {
		sid := fmt.Sprintf("s%02d", s)
		for try := 0; try < windowAttemptsMax+1; try++ {
			now := t0.Add(time.Duration(i) * time.Second)
			i++
			if a.locked(sid, now) > 0 {
				break
			}
			if why, _ := a.add(sid, fmt.Sprint("n", i), now); why != "" {
				break
			}
			handed++
		}
	}
	if handed != windowAttemptsAll {
		t.Fatalf("20 sessions one after another: %d nonces handed out (%d codes), want %d", handed, 3*handed, windowAttemptsAll)
	}
	// The same rotation after per-session locks: 6 in one session (the
	// 7th locks it), then other sessions reach the global limit at 12.
	var b attemptLimit
	for i := range windowAttemptsMax {
		b.add("a", fmt.Sprint("a", i), t0)
	}
	if why, all := b.add("a", "a7", t0); why == "" || all {
		t.Fatalf("7th in a: %q all=%v", why, all)
	}
	for i := range windowAttemptsAll - windowAttemptsMax {
		if why, _ := b.add(fmt.Sprint("b", i), fmt.Sprint("b", i), t0); why != "" {
			t.Fatalf("other session %d: %s", i, why)
		}
	}
	if why, all := b.add("c", "c1", t0); why == "" || !all {
		t.Errorf("after a's lock, the global limit: %q all=%v", why, all)
	}
	// A successful open frees only its nonce in the global list.
	var c attemptLimit
	for i := range windowAttemptsAll {
		c.add(fmt.Sprint("s", i%4), fmt.Sprint("n", i), t0)
	}
	c.used("s0", "n0")
	if why, _ := c.add("s1", "x", t0); why != "" {
		t.Errorf("after one open: %s", why)
	}
	if why, all := c.add("s2", "y", t0); why == "" || !all {
		t.Errorf("12 again: %q all=%v", why, all)
	}
}
