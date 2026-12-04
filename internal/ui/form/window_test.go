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
		Durations: []int64{900, 1800, 3600, 7200}, DefaultSec: 1800,
		Coverable:  []string{"reboot", "shutdown"},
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
		Prepare: func(string) (rpc.GuardWindowPrepare, error) {
			p := h.prep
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
	default:
		r := []rune(k)[0]
		msg = tea.KeyPressMsg{Code: r, Text: k}
	}
	h.feedMsg(msg)
}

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
	h.key("space") // tick gpu3
	h.key("tab")
	h.key("right") // 1h
	h.key("left")  // back to 30m
	h.key("tab")
	h.typeCode("1234")
	if len(h.opened) != 0 || h.quit || !strings.Contains(plainView(h.m), "wrong code, 2 tries left") {
		t.Fatalf("wrong code: opened %v quit %v\n%s", h.opened, h.quit, plainView(h.m))
	}
	h.typeCode("4729")
	if len(h.opened) != 1 || !h.quit {
		t.Fatalf("right code: %+v quit %v", h.opened, h.quit)
	}
	if p := h.opened[0]; p.Nonce != "n0" || p.SID != "aaaaaaaa-1" || len(p.Hosts) != 1 || p.Hosts[0] != "gpu3" || p.DurationSec != 1800 {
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
	if h.quit || !strings.Contains(v, "terminal is a pane, not a popup") || !strings.Contains(v, "Type 1 1 1 1 to open") {
		t.Errorf("failed open:\n%s", v)
	}
}

func TestWindowFormRows(t *testing.T) {
	h := newWindowHarness(t, windowPrep())
	h.key("down")
	h.key("down")
	h.key("space") // stor1: cannot be ticked
	v := plainView(h.m)
	for _, want := range []string{"[-] stor1", "CRITICAL", "never (critical)", "Claude mode: default", "15m", "2h",
		"Covered: reboot · shutdown", "Still asks: critical and unlisted hosts", "Did not open this yourself? Press Esc."} {
		if !strings.Contains(v, want) {
			t.Errorf("view lacks %q:\n%s", want, v)
		}
	}
	if h.m.ticked["stor1"] {
		t.Error("stor1 ticked")
	}
	p := windowPrep()
	p.Mode, p.NoPrompt, p.Durations = "bypassPermissions", true, []int64{900, 1800}
	v = plainView(newWindowHarness(t, p).m)
	if !strings.Contains(v, "Claude mode: bypassPermissions — Claude cannot prompt") || strings.Contains(v, " 1h ") || strings.Contains(v, "2h") ||
		!strings.Contains(v, "max 30m while Claude cannot prompt") {
		t.Errorf("no-prompt view:\n%s", v)
	}
	p.ModeSeen, p.Mode = false, ""
	if v := plainView(newWindowHarness(t, p).m); !strings.Contains(v, "unknown — treated as unable to prompt") {
		t.Errorf("unknown mode view:\n%s", v)
	}
}

func TestWindowFormOpenExisting(t *testing.T) {
	p := windowPrep()
	p.Open = &rpc.WindowView{SID: "aaaaaaaa-1", Hosts: []string{"gpu3"}, Until: time.Date(2026, 12, 4, 10, 23, 0, 0, time.UTC), Skipped: 2}
	h := newWindowHarness(t, p)
	v := plainView(h.m)
	if !strings.Contains(v, "Close now") || !strings.Contains(v, "23m left · 2 skipped so far") {
		t.Fatalf("existing:\n%s", v)
	}
	h.key("enter")
	if len(h.closed) != 1 || h.closed[0] != "aaaaaaaa-1" || !h.quit {
		t.Errorf("close: %v quit %v", h.closed, h.quit)
	}
	h = newWindowHarness(t, p)
	h.key("c")
	if v := plainView(h.m); !strings.Contains(v, "Type 4 7 2 9 to open") || !h.m.ticked["gpu3"] {
		t.Errorf("change:\n%s", v)
	}
}

func TestWindowFormRefusal(t *testing.T) {
	p := windowPrep()
	p.Refusal, p.Nonce = "no claude running", ""
	h := newWindowHarness(t, p)
	if v := plainView(h.m); !strings.Contains(v, "✗ no claude running") || !strings.Contains(v, "any key closes") || strings.Contains(v, "Type") {
		t.Errorf("refusal:\n%s", v)
	}
	h.key("x")
	if !h.quit {
		t.Error("any key closes")
	}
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
	h = newWindowHarness(t, windowPrep())
	h.key("space")
	h.key("tab") // Duration row
	h.typeCode("4729")
	if len(h.opened) != 1 || h.opened[0].DurationSec != 1800 {
		t.Fatalf("duration row: %+v", h.opened)
	}
	if v := plainView(h.m); strings.Contains(v, "1-4") {
		t.Errorf("hint still offers 1-4:\n%s", v)
	}
}

// TestWindowFormFewerDurations: a failed open whose re-prepare offers
// fewer durations (Claude switched to a mode that cannot prompt) must not
// keep an index past the list (it panicked).
func TestWindowFormFewerDurations(t *testing.T) {
	h := newWindowHarness(t, windowPrep())
	h.openErr = errors.New("that duration is not offered (at most 30m while Claude cannot prompt)")
	h.prep.Durations, h.prep.DefaultSec, h.prep.NoPrompt, h.prep.Mode = []int64{900, 1800}, 1800, true, "bypassPermissions"
	h.key("space")
	h.key("tab")
	h.key("right")
	h.key("right") // 2h
	if h.m.durSec != 7200 {
		t.Fatalf("durSec %d", h.m.durSec)
	}
	h.typeCode("4729") // open fails, re-prepare offers 15m/30m
	if h.m.durIdx >= len(h.m.prep.Durations) {
		t.Fatalf("durIdx %d of %d", h.m.durIdx, len(h.m.prep.Durations))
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
	m.pre = &preparedMsg{err: errors.New("another terminal multiplexer is attached")}
	m.Update(m.Init()())
	if v := plainView(m); !strings.Contains(v, "another terminal multiplexer is attached") || !strings.Contains(v, "any key closes") {
		t.Errorf("refusal view:\n%s", v)
	}
}

// TestWindowFormCapped: a window opened while Claude's mode was unknown
// says it is capped, not that Claude cannot prompt, once the mode is
// known to prompt.
func TestWindowFormCapped(t *testing.T) {
	p := windowPrep()
	p.Open = &rpc.WindowView{SID: "aaaaaaaa-1", Hosts: []string{"gpu3"}, Until: time.Date(2026, 12, 4, 10, 20, 0, 0, time.UTC), CappedMode: "unknown"}
	v := plainView(newWindowHarness(t, p).m)
	if strings.Contains(v, "cannot prompt") || !strings.Contains(v, "Capped at 30m: opened while Claude's mode was unknown") {
		t.Errorf("capped view:\n%s", v)
	}
}
