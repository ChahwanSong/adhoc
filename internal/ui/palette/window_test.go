package palette

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/rpc"
)

func TestPaletteWindowItems(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	prev := windowNow
	windowNow = func() time.Time { return now }
	t.Cleanup(func() { windowNow = prev })

	rec := &recorder{}
	env := rec.env()
	env.Window = func(id string) error { rec.log("window %s", id); return nil }
	items := Items(sampleSnapshot(), env)
	it := find(t, items, KindAction, "Maintenance window…")
	if !strings.Contains(it.Subtitle, "api-refactor") {
		t.Errorf("subtitle %q", it.Subtitle)
	}
	if err := it.Run(); err != nil || len(rec.calls) != 1 || rec.calls[0] != "window aaaaaaaa-1" {
		t.Errorf("run: %v %q", err, rec.calls)
	}
	for _, it := range items {
		if it.Title == "Close maintenance window" {
			t.Error("close item without a window")
		}
	}
	for _, q := range []string{"점검", "maint", "window"} {
		if got := rankActions(items, q); !slices.Contains(got, "Maintenance window…") {
			t.Errorf("%q finds %q", q, got)
		}
	}

	s := sampleSnapshot()
	s.Sessions[0].Window = &rpc.WindowView{SID: "aaaaaaaa-1", Hosts: []string{"gpu3", "gpu4"}, Until: now.Add(23 * time.Minute)}
	rec.calls = nil
	items = Items(s, env)
	find(t, items, KindAction, "Maintenance window: gpu3,gpu4 · 23m left")
	cl := find(t, items, KindAction, "Close maintenance window")
	if err := cl.Run(); err != nil || len(rec.calls) != 1 || !strings.Contains(rec.calls[0], "call guard.window.close") ||
		!strings.Contains(rec.calls[0], `"sid":"aaaaaaaa-1"`) {
		t.Errorf("close: %v %q", err, rec.calls)
	}
	for _, c := range rec.calls {
		if strings.Contains(c, "guard.window.open") || strings.Contains(c, "guard.window.prepare") {
			t.Errorf("palette called %s", c)
		}
	}
	// A 24h window that includes subagent commands.
	s.Sessions[0].Window = &rpc.WindowView{SID: "aaaaaaaa-1", Hosts: []string{"gpu3"}, Until: now.Add(23*time.Hour + 30*time.Minute), Subagents: true}
	find(t, Items(s, env), KindAction, "Maintenance window: gpu3 · 23h30m left · subagents too")
	// No Window env (e.g. tests, old wiring): no item.
	for _, it := range Items(sampleSnapshot(), rec.env()) {
		if strings.HasPrefix(it.Title, "Maintenance window") {
			t.Errorf("item %q without Env.Window", it.Title)
		}
	}
}
