package form

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/ChahwanSong/adhoc/internal/rpc"
)

type windowHarness struct {
	t       *testing.T
	m       *windowModel
	prep    rpc.GuardWindowPrepare
	opened  []rpc.GuardWindowOpenParams
	closed  []string
	openErr error
	quit    bool
	codes   []string
	peeks   int
	fulls   int
	// fullRefusal is the refusal of every prepare that asks for a nonce
	// (the daemon's attempt limit).
	fullRefusal string
}

func windowPrep() rpc.GuardWindowPrepare {
	return rpc.GuardWindowPrepare{
		Nonce:   "n1",
		Session: rpc.GuardWindowSession{ID: "aaaaaaaa-1", Short: "aaaaaaaa", Name: "storage-fix", Cwd: "/home/u/work/storage", ClaudeRunning: true},
		Mode:    "default", ModeSeen: true,
		Hosts: []rpc.GuardWindowHost{
			{Name: "gpu3", Group: "rack7", Risk: "normal", Eligible: true},
			{Name: "gpu4", Group: "rack7", Risk: "normal", Eligible: true},
			{Name: "stor1", Group: "storage", Risk: "critical", Why: "critical"},
		},
		Durations: []int64{1800, 3600, 7200, 14400, 28800, 86400}, DefaultSec: 1800, MaxSec: 86400,
		CoverAll:   true,
		NeverShort: []string{"rm -rf", "mkfs"},
	}
}

func newWindowHarness(t *testing.T, prep rpc.GuardWindowPrepare) *windowHarness {
	t.Helper()
	h := &windowHarness{t: t, prep: prep}
	n := 0
	prevCode := newCode
	newCode = func() string {
		n++
		c := []string{"4729", "1111", "2222", "3333"}[min(n-1, 3)]
		h.codes = append(h.codes, c)
		return c
	}
	t.Cleanup(func() { newCode = prevCode })
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	h.m = newWindowForm(WindowOps{
		Prepare: func(_ string, peek bool) (rpc.GuardWindowPrepare, error) {
			p := h.prep
			if peek {
				h.peeks++
				p.Nonce = ""
				return p, nil
			}
			h.fulls++
			if h.fullRefusal != "" {
				p.Nonce, p.Refusal = "", h.fullRefusal
				return p, nil
			}
			p.Nonce = "n" + string(rune('0'+len(h.opened)))
			return p, nil
		},
		Open: func(p rpc.GuardWindowOpenParams) (rpc.WindowView, error) {
			h.opened = append(h.opened, p)
			return rpc.WindowView{SID: p.SID, Hosts: p.Hosts}, h.openErr
		},
		Close: func(sid string) error { h.closed = append(h.closed, sid); return nil },
	}, "", "/home/u", func() time.Time { return now })
	h.m.Update(tea.WindowSizeMsg{Width: 76, Height: 30})
	h.feedMsg(h.m.Init()())
	return h
}

func (h *windowHarness) feedMsg(msg tea.Msg) {
	_, cmd := h.m.Update(msg)
	for cmd != nil {
		out := cmd()
		if _, ok := out.(tea.QuitMsg); ok {
			h.quit = true
			return
		}
		_, cmd = h.m.Update(out)
	}
}

func (h *windowHarness) key(k string) {
	var msg tea.KeyPressMsg
	switch k {
	case "tab":
		msg = tea.KeyPressMsg{Code: tea.KeyTab}
	case "shift+tab":
		msg = tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}
	case "enter":
		msg = tea.KeyPressMsg{Code: tea.KeyEnter}
	case "esc":
		msg = tea.KeyPressMsg{Code: tea.KeyEscape}
	case "space":
		msg = tea.KeyPressMsg{Code: tea.KeySpace, Text: " "}
	case "down":
		msg = tea.KeyPressMsg{Code: tea.KeyDown}
	case "right":
		msg = tea.KeyPressMsg{Code: tea.KeyRight}
	case "left":
		msg = tea.KeyPressMsg{Code: tea.KeyLeft}
	case "backspace":
		msg = tea.KeyPressMsg{Code: tea.KeyBackspace}
	default:
		r := []rune(k)[0]
		msg = tea.KeyPressMsg{Code: r, Text: k}
	}
	h.feedMsg(msg)
}

// flatView is the plain view with whitespace collapsed (wrapped lines
// joined).
func flatView(m *windowModel) string { return strings.Join(strings.Fields(plainView(m)), " ") }

func (h *windowHarness) typeCode(c string) {
	for _, r := range c {
		h.key(string(r))
	}
}

func TestWindowFormCodeGate(t *testing.T) {
	h := newWindowHarness(t, windowPrep())
	v := plainView(h.m)
	if !strings.Contains(v, "Type 4 7 2 9 to open:") {
		t.Fatalf("no code:\n%s", v)
	}
	// The popup peeks first (no nonce, not counted) and asks for a nonce
	// once for the form.
	if h.peeks != 1 || h.fulls != 1 {
		t.Errorf("prepares: %d peeks, %d full", h.peeks, h.fulls)
	}
	h.key("space") // tick gpu3
	h.key("tab")
	h.key("right") // 1h
	h.key("left")  // back to 30m
	h.key("tab")
	h.key("tab")
	h.typeCode("1234")
	if len(h.opened) != 0 || h.quit || !strings.Contains(plainView(h.m), "wrong code, 2 tries left") {
		t.Fatalf("wrong code: opened %v quit %v\n%s", h.opened, h.quit, plainView(h.m))
	}
	h.typeCode("4729")
	if len(h.opened) != 1 || !h.quit {
		t.Fatalf("right code: %+v quit %v", h.opened, h.quit)
	}
	if p := h.opened[0]; p.Nonce != "n0" || p.SID != "aaaaaaaa-1" || len(p.Hosts) != 1 || p.Hosts[0] != "gpu3" || p.DurationSec != 1800 || p.Subagents {
		t.Errorf("open params %+v", p)
	}
	// Three wrong codes: the popup says so, never opening, and any key
	// closes it as failed.
	h = newWindowHarness(t, windowPrep())
	h.key("space")
	h.key("tab")
	h.key("tab")
	for range 3 {
		h.typeCode("0000")
	}
	if h.quit || !h.m.failed || len(h.opened) != 0 || !strings.Contains(plainView(h.m), "wrong code typed three times: nothing was opened") {
		t.Errorf("three wrong: quit %v failed %v opened %v\n%s", h.quit, h.m.failed, h.opened, plainView(h.m))
	}
	h.key("x")
	if !h.quit {
		t.Error("three wrong: a key did not close")
	}
	// No host ticked.
	h = newWindowHarness(t, windowPrep())
	h.key("tab")
	h.key("tab")
	h.typeCode("4729")
	if len(h.opened) != 0 || !strings.Contains(plainView(h.m), "tick at least one host") {
		t.Errorf("no host: %v\n%s", h.opened, plainView(h.m))
	}
	// A failed open fetches a new nonce and draws a new code.
	h = newWindowHarness(t, windowPrep())
	h.openErr = errors.New("terminal is a pane, not a popup")
	h.key("space")
	h.key("tab")
	h.key("tab")
	h.typeCode("4729")
	v = plainView(h.m)
	if h.quit || !strings.Contains(v, "terminal is a pane, not a popup") || !strings.Contains(v, "Type 1 1 1 1 to open") || h.fulls != 2 {
		t.Errorf("failed open (%d full prepares):\n%s", h.fulls, v)
	}
}

func TestWindowFormRows(t *testing.T) {
	h := newWindowHarness(t, windowPrep())
	h.key("down")
	h.key("down")
	h.key("space") // stor1: cannot be ticked
	v := flatView(h.m)
	for _, want := range []string{"[-] stor1", "CRITICAL", "never (critical)", "Claude mode: default", "30m", "1h", "2h", "4h", "8h", "24h",
		"custom…", "Subagents [ ] include subagent commands", "(off: main agent only)",
		"Covered on the ticked hosts: every dangerous-pattern ask", "switch configure/write/reload",
		"except the never list", "Still asks: critical, unticked and unknown hosts", "never: rm -rf · mkfs",
		"unreadable, decoded or too complex commands, paths too slow to check · subagents", "Did not open this yourself? Press Esc."} {
		if !strings.Contains(v, want) {
			t.Errorf("view lacks %q:\n%s", want, v)
		}
	}
	if h.m.ticked["stor1"] {
		t.Error("stor1 ticked")
	}
	if strings.Contains(v, "Subagents may run in their own permission mode") {
		t.Errorf("subagent warning with the box off:\n%s", v)
	}
	// Claude cannot prompt: the same durations up to 24h, a red mode line.
	p := windowPrep()
	p.Mode, p.NoPrompt = "bypassPermissions", true
	v = flatView(newWindowHarness(t, p).m)
	if !strings.Contains(v, "Claude mode: bypassPermissions — Claude cannot prompt: nothing else will ask for covered commands") ||
		!strings.Contains(v, "24h") || strings.Contains(v, "max 30m") {
		t.Errorf("no-prompt view:\n%s", v)
	}
	p.ModeSeen, p.Mode = false, ""
	if v := plainView(newWindowHarness(t, p).m); !strings.Contains(v, "unknown — treated as unable to prompt") {
		t.Errorf("unknown mode view:\n%s", v)
	}
	// A narrowed coverable list is listed by name.
	p = windowPrep()
	p.CoverAll, p.Coverable = false, []string{"reboot", "systemctl stop|restart <critical>"}
	if v := flatView(newWindowHarness(t, p).m); !strings.Contains(v, "Covered on the ticked hosts: only reboot · systemctl stop/restart of important services") {
		t.Errorf("narrowed view:\n%s", v)
	}
}

// TestWindowFormSubagents: the checkbox is off by default; on, it is sent
// with open and the still-asks line drops subagents.
func TestWindowFormSubagents(t *testing.T) {
	h := newWindowHarness(t, windowPrep())
	h.key("space")
	h.key("tab")
	h.key("tab") // Subagents row
	h.key("space")
	v := flatView(h.m)
	if !strings.Contains(v, "Subagents [x] include subagent commands") || strings.Contains(v, "commands · subagents") ||
		!strings.Contains(v, "Subagents may run in their own permission mode (e.g. bypassPermissions): Claude may not ask before their covered commands") {
		t.Errorf("checked view:\n%s", v)
	}
	h.typeCode("4729")
	if len(h.opened) != 1 || !h.opened[0].Subagents {
		t.Fatalf("open %+v", h.opened)
	}
	// Space twice: off again.
	h = newWindowHarness(t, windowPrep())
	h.key("space")
	h.key("tab")
	h.key("tab")
	h.key("space")
	h.key("space")
	h.typeCode("4729")
	if len(h.opened) != 1 || h.opened[0].Subagents {
		t.Errorf("unchecked open %+v", h.opened)
	}
}

// TestWindowFormCustomDuration: the custom item takes a typed duration
// (digits go to the field, not the code), checked against 1m..the cap.
func TestWindowFormCustomDuration(t *testing.T) {
	h := newWindowHarness(t, windowPrep())
	h.key("space")
	h.key("tab")
	for range 6 {
		h.key("right") // past 24h: custom
	}
	h.key("enter")
	if !h.m.editing {
		t.Fatal("enter on custom did not start typing")
	}
	for _, c := range []struct{ in, err string }{{"25h", "at most 24h"}, {"30s", "at least 1m"}, {"soon", "not a duration"}} {
		h.typeCode(c.in)
		h.key("enter")
		if v := plainView(h.m); !h.m.editing || !strings.Contains(v, c.err) || h.m.typed != "" {
			t.Errorf("%q: editing %v typed %q\n%s", c.in, h.m.editing, h.m.typed, v)
		}
		for range len(c.in) {
			h.key("backspace")
		}
	}
	h.typeCode("1h30m")
	h.key("enter")
	if h.m.editing || h.m.custom != 90*time.Minute || h.m.focus != focusSubagents {
		t.Fatalf("custom 1h30m: editing %v custom %v focus %d", h.m.editing, h.m.custom, h.m.focus)
	}
	if v := plainView(h.m); !strings.Contains(v, "custom 1h30m") {
		t.Errorf("view:\n%s", v)
	}
	h.typeCode("4729")
	if len(h.opened) != 1 || h.opened[0].DurationSec != 5400 {
		t.Fatalf("open %+v", h.opened)
	}
	// A bare number is minutes; Esc stops typing and keeps the value.
	h = newWindowHarness(t, windowPrep())
	h.key("space")
	h.key("tab")
	h.key("left") // from 30m (the first) nothing; go to custom with right
	for range 6 {
		h.key("right")
	}
	h.key("space")
	h.typeCode("90")
	h.key("tab")
	if h.m.custom != 90*time.Minute || h.m.editing {
		t.Fatalf("bare 90: %v editing %v", h.m.custom, h.m.editing)
	}
	h.key("shift+tab")
	h.key("enter")
	h.typeCode("5")
	h.key("esc")
	if h.m.custom != 90*time.Minute || h.m.editing || h.quit {
		t.Fatalf("esc: %v editing %v quit %v", h.m.custom, h.m.editing, h.quit)
	}
	// A custom item without a typed duration cannot open.
	h = newWindowHarness(t, windowPrep())
	h.key("space")
	h.key("tab")
	for range 6 {
		h.key("right")
	}
	h.typeCode("4729")
	if len(h.opened) != 0 || !strings.Contains(plainView(h.m), "pick a duration") {
		t.Errorf("no custom duration: %+v\n%s", h.opened, plainView(h.m))
	}
	// The cap the daemon gives (no_prompt_max of 2h) bounds a custom one.
	p := windowPrep()
	p.MaxSec, p.Durations = 7200, []int64{1800, 3600, 7200}
	h = newWindowHarness(t, p)
	h.key("tab")
	for range 3 {
		h.key("right")
	}
	h.key("enter")
	h.typeCode("3h")
	h.key("enter")
	if !strings.Contains(plainView(h.m), "at most 2h") {
		t.Errorf("3h under a 2h cap:\n%s", plainView(h.m))
	}
}

func TestWindowFormOpenExisting(t *testing.T) {
	p := windowPrep()
	p.Open = &rpc.WindowView{SID: "aaaaaaaa-1", Hosts: []string{"gpu3"}, Until: time.Date(2026, 12, 4, 10, 23, 0, 0, time.UTC), Skipped: 2,
		Subagents: true}
	h := newWindowHarness(t, p)
	v := plainView(h.m)
	if !strings.Contains(v, "Close now") || !strings.Contains(v, "23m left · 2 skipped so far") || !strings.Contains(v, "Subagent commands included") ||
		!strings.Contains(flatView(h.m), "Subagents may run in their own permission mode") {
		t.Fatalf("existing:\n%s", v)
	}
	// Showing an open window takes no nonce.
	if h.fulls != 0 {
		t.Errorf("%d full prepares for the existing screen", h.fulls)
	}
	h.key("enter")
	if len(h.closed) != 1 || h.closed[0] != "aaaaaaaa-1" || !h.quit {
		t.Errorf("close: %v quit %v", h.closed, h.quit)
	}
	h = newWindowHarness(t, p)
	h.key("c")
	if v := plainView(h.m); !strings.Contains(v, "Type 4 7 2 9 to open") || !h.m.ticked["gpu3"] || !h.m.subagents || h.fulls != 1 {
		t.Errorf("change (%d full prepares):\n%s", h.fulls, v)
	}
	// Change refused by the attempt limit: the popup stays on the open
	// window, which can still be closed.
	h = newWindowHarness(t, p)
	h.fullRefusal = "too many attempts to open a maintenance window; try again in 10m"
	h.key("c")
	if v := plainView(h.m); !strings.Contains(v, "too many attempts") || !strings.Contains(v, "Close now") || strings.Contains(v, "Change or restart") {
		t.Errorf("change refused:\n%s", v)
	}
	h.key("c") // no second attempt
	if h.fulls != 1 {
		t.Errorf("%d full prepares", h.fulls)
	}
	h.key("enter")
	if len(h.closed) != 1 {
		t.Errorf("close after a refusal: %v", h.closed)
	}
	// A peek refused (the limit) while a window is open: the window
	// screen, close only.
	p.Refusal = "too many attempts to open a maintenance window; try again in 4m"
	h = newWindowHarness(t, p)
	if v := plainView(h.m); !strings.Contains(v, "Close now") || strings.Contains(v, "(c)") || !strings.Contains(v, "Cannot change it now: too many attempts") {
		t.Errorf("limited existing:\n%s", v)
	}
}

func TestWindowFormRefusal(t *testing.T) {
	p := windowPrep()
	p.Refusal, p.Nonce = "no claude running", ""
	h := newWindowHarness(t, p)
	if v := plainView(h.m); !strings.Contains(v, "✗ no claude running") || !strings.Contains(v, "any key closes") || strings.Contains(v, "Type") {
		t.Errorf("refusal:\n%s", v)
	}
	if h.fulls != 0 {
		t.Errorf("a refused peek asked for a nonce")
	}
	h.key("x")
	if !h.quit {
		t.Error("any key closes")
	}
	// The attempt limit hits the counted prepare.
	hh := newLimitedHarness(t, windowPrep(), "too many attempts to open a maintenance window; try again in 10m")
	if v := plainView(hh.m); !strings.Contains(v, "✗ too many attempts") || strings.Contains(v, "Type") {
		t.Errorf("limit refusal:\n%s", v)
	}
}

// newLimitedHarness is a harness whose counted prepares are refused from
// the start.
func newLimitedHarness(t *testing.T, p rpc.GuardWindowPrepare, refusal string) *windowHarness {
	t.Helper()
	h := &windowHarness{t: t, prep: p, fullRefusal: refusal}
	h.m = newWindowForm(WindowOps{
		Prepare: func(_ string, peek bool) (rpc.GuardWindowPrepare, error) {
			q := h.prep
			q.Nonce = ""
			if !peek {
				h.fulls++
				q.Refusal = h.fullRefusal
			}
			return q, nil
		},
	}, "", "/home/u", time.Now)
	h.m.Update(tea.WindowSizeMsg{Width: 76, Height: 30})
	h.feedMsg(h.m.Init()())
	return h
}

func TestWindowFormNoBypassWord(t *testing.T) {
	for _, p := range func() []rpc.GuardWindowPrepare {
		a, b := windowPrep(), windowPrep()
		b.Mode, b.NoPrompt = "bypassPermissions", true
		c := windowPrep()
		c.Open = &rpc.WindowView{Hosts: []string{"gpu3"}, NoPrompt: true}
		return []rpc.GuardWindowPrepare{a, b, c}
	}() {
		v := strings.ReplaceAll(plainView(newWindowHarness(t, p).m), "bypassPermissions", "")
		if strings.Contains(strings.ToLower(v), "bypass") {
			t.Errorf("view says bypass:\n%s", v)
		}
	}
}

func TestWindowFormHangulFilter(t *testing.T) {
	h := newWindowHarness(t, windowPrep())
	h.key("/")
	if !h.m.filting {
		t.Fatal("/ did not start the filter")
	}
	h.typeCode("gpu4")
	h.key("enter")
	h.key("space")
	if !h.m.ticked["gpu4"] || h.m.ticked["gpu3"] {
		t.Errorf("ticked %v", h.m.ticked)
	}
	// ㅡ is m, ㄴ is s: Hangul jamo map to Latin keys outside the filter
	// (here: no effect, nothing breaks).
	h.key("ㅡ")
	if h.quit {
		t.Error("jamo quit the popup")
	}
}

// TestWindowFormDigitsAnyRow: the code's digits are taken on any row (the
// duration moves with the arrows only), so typing the shown code right
// after ticking a host opens with the default duration.
func TestWindowFormDigitsAnyRow(t *testing.T) {
	h := newWindowHarness(t, windowPrep())
	h.key("space")
	h.typeCode("4729") // focus still on Hosts
	if len(h.opened) != 1 || h.opened[0].DurationSec != 1800 {
		t.Fatalf("hosts row: %+v", h.opened)
	}
	for _, tabs := range []int{1, 2} { // Duration row, Subagents row
		h = newWindowHarness(t, windowPrep())
		h.key("space")
		for range tabs {
			h.key("tab")
		}
		h.typeCode("4729")
		if len(h.opened) != 1 || h.opened[0].DurationSec != 1800 {
			t.Fatalf("row %d: %+v", tabs, h.opened)
		}
	}
	if v := plainView(h.m); strings.Contains(v, "1-4") {
		t.Errorf("hint still offers 1-4:\n%s", v)
	}
}

// TestWindowFormFewerDurations: a failed open whose re-prepare offers
// fewer durations (a lower cap) must not keep an index past the list (it
// panicked).
func TestWindowFormFewerDurations(t *testing.T) {
	h := newWindowHarness(t, windowPrep())
	h.openErr = errors.New("that duration is not allowed (at most 1h while Claude cannot prompt)")
	h.prep.Durations, h.prep.DefaultSec, h.prep.MaxSec, h.prep.NoPrompt, h.prep.Mode = []int64{1800, 3600}, 1800, 3600, true, "bypassPermissions"
	h.key("space")
	h.key("tab")
	h.key("right")
	h.key("right") // 2h
	if h.m.durSec != 7200 {
		t.Fatalf("durSec %d", h.m.durSec)
	}
	h.typeCode("4729") // open fails, re-prepare offers 30m/1h
	if h.m.durIdx >= len(h.m.prep.Durations) || h.m.customSel {
		t.Fatalf("durIdx %d of %d (custom %v)", h.m.durIdx, len(h.m.prep.Durations), h.m.customSel)
	}
	h.openErr = nil
	h.typeCode("1111")
	if len(h.opened) != 2 || h.opened[1].DurationSec != 1800 {
		t.Errorf("second open %+v", h.opened)
	}
}

// TestWindowFormPrepareRefusal: a refusal from the peer checks is shown
// in the popup until a key is pressed.
func TestWindowFormPrepareRefusal(t *testing.T) {
	m := newWindowForm(WindowOps{}, "", "/home/u", time.Now)
	m.pre = &preparedMsg{err: errors.New("another terminal multiplexer is attached"), peek: true}
	m.Update(m.Init()())
	if v := plainView(m); !strings.Contains(v, "another terminal multiplexer is attached") || !strings.Contains(v, "any key closes") {
		t.Errorf("refusal view:\n%s", v)
	}
}

// TestWindowFormCapped: a window opened while Claude's mode was unknown,
// shortened by a lower no_prompt_max, says it is capped, not that Claude
// cannot prompt, once the mode is known to prompt.
func TestWindowFormCapped(t *testing.T) {
	p := windowPrep()
	opened := time.Date(2026, 12, 4, 9, 50, 0, 0, time.UTC)
	p.Open = &rpc.WindowView{SID: "aaaaaaaa-1", Hosts: []string{"gpu3"}, OpenedAt: opened, Until: opened.Add(time.Hour), CappedMode: "unknown"}
	v := plainView(newWindowHarness(t, p).m)
	if strings.Contains(v, "cannot prompt") || !strings.Contains(v, "Capped at 1h (no_prompt_max): opened while Claude's mode was unknown") {
		t.Errorf("capped view:\n%s", v)
	}
}
