package guardwin

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCoversTable(t *testing.T) {
	set, _ := Effective(nil, nil)
	sc := Scope{Hosts: []string{"gpu3", "gpu4"}, Coverable: set}
	ok := Ref{Kind: KindDanger, Pattern: "reboot", Host: "gpu3", Label: "gpu3", Known: true}
	with := func(f func(*Ref)) []Ref { r := ok; f(&r); return []Ref{r} }
	narrow := Scope{Hosts: sc.Hosts, Coverable: Patterns{Names: map[string]bool{"reboot": true}}}
	cases := []struct {
		name string
		refs []Ref
		sc   Scope
		want bool
	}{
		{"happy", []Ref{ok}, sc, true},
		{"empty", nil, sc, false},
		{"write kind", with(func(r *Ref) { r.Kind = KindWrite }), sc, false},
		{"self kind", with(func(r *Ref) { r.Kind = KindSelf }), sc, false},
		{"protected kind", with(func(r *Ref) { r.Kind = KindProtected }), sc, false},
		{"obfuscated kind", with(func(r *Ref) { r.Kind = KindObfuscated }), sc, false},
		{"opaque kind (too complex, pane keys)", with(func(r *Ref) { r.Kind = KindOpaque }), sc, false},
		{"indirect", with(func(r *Ref) { r.Indirect = true }), sc, false},
		{"fallback", with(func(r *Ref) { r.Fallback = true }), sc, false},
		{"unknown host", with(func(r *Ref) { r.Known = false }), sc, false},
		{"dynamic host", with(func(r *Ref) { r.Dynamic = true }), sc, false},
		{"empty host", with(func(r *Ref) { r.Host = "" }), sc, false},
		{"critical", with(func(r *Ref) { r.Critical = true }), sc, false},
		{"outside window", with(func(r *Ref) { r.Host = "gpu5" }), sc, false},
		// Coverage B: every dangerous pattern but the never list.
		{"switch configure", with(func(r *Ref) { r.Pattern = "configure" }), sc, true},
		{"switch write", with(func(r *Ref) { r.Pattern = "write" }), sc, true},
		{"systemctl stop", with(func(r *Ref) { r.Pattern = "systemctl stop|restart <critical>" }), sc, true},
		{"a user pattern", with(func(r *Ref) { r.Pattern = "drop database" }), sc, true},
		{"narrowed: not listed", with(func(r *Ref) { r.Pattern = "configure" }), narrow, false},
		{"narrowed: listed", []Ref{ok}, narrow, true},
		{"zero patterns cover nothing", []Ref{ok}, Scope{Hosts: sc.Hosts}, false},
		{"base64 suffix", with(func(r *Ref) { r.Pattern = "reboot (base64)" }), sc, false},
		{"never even in set", with(func(r *Ref) { r.Pattern = "rm -rf" }),
			Scope{Hosts: sc.Hosts, Coverable: Patterns{Names: map[string]bool{"rm -rf": true}}}, false},
		{"never with all", with(func(r *Ref) { r.Pattern = "erase" }), sc, false},
		{"never systemctl disable", with(func(r *Ref) { r.Pattern = "systemctl disable|mask|kill <critical>" }), sc, false},
		{"mixed", []Ref{ok, {Kind: KindDanger, Pattern: "rm -rf", Host: "gpu3", Known: true}}, sc, false},
		{"two covered", []Ref{ok, {Kind: KindDanger, Pattern: "shutdown", Host: "gpu4", Known: true}}, sc, true},
		{"bundled while no prompt", with(func(r *Ref) { r.Bundled = true }), Scope{Hosts: sc.Hosts, Coverable: set, NoPrompt: true}, false},
		{"mapped", with(func(r *Ref) { r.Mapped = true }), sc, false},
	}
	for _, c := range cases {
		got, why := Covers(c.refs, c.sc)
		if got != c.want {
			t.Errorf("%s: Covers = %v (%s), want %v", c.name, got, why, c.want)
		}
		if !got && why == "" {
			t.Errorf("%s: no why", c.name)
		}
	}
}

// TestWithNever: configuration adds names to the never list (a
// [[guard.patterns]] entry with never = true, [guard.window] never), and
// cannot take a built-in one off.
func TestWithNever(t *testing.T) {
	p := AllPatterns.WithNever("drop database", "configure")
	sc := Scope{Hosts: []string{"gpu3"}, Coverable: p}
	for _, pat := range []string{"drop database", "configure", "rm -rf"} {
		if p.Has(pat) {
			t.Errorf("%q covered", pat)
		}
		if ok, why := Covers([]Ref{{Kind: KindDanger, Pattern: pat, Host: "gpu3", Known: true}}, sc); ok || !strings.Contains(why, "never") {
			t.Errorf("%q: Covers %v %q", pat, ok, why)
		}
	}
	if !p.Has("reboot") || !AllPatterns.Has("configure") || len(AllPatterns.Never) != 0 {
		t.Error("WithNever changed the default or dropped other patterns")
	}
	n, _ := Effective([]string{"drop database", "reboot"}, nil)
	if n = n.WithNever("drop database"); n.Has("drop database") || !n.Has("reboot") {
		t.Errorf("narrowed + never: %+v", n)
	}
}

// TestNeverNotCoverable: every Never name stays uncovered under the
// default and when a coverable list names it.
func TestNeverNotCoverable(t *testing.T) {
	for n := range Never {
		if AllPatterns.Has(n) || (Patterns{Names: map[string]bool{n: true}}).Has(n) || AllPatterns.Has(n+" (base64)") {
			t.Errorf("%q is coverable", n)
		}
	}
}

func TestHostInCase(t *testing.T) {
	if !HostIn([]string{"gpu3"}, "GPU3.") || HostIn([]string{"gpu3"}, "gpu") || HostIn(nil, "gpu3") || HostIn([]string{""}, "") {
		t.Fatal("HostIn")
	}
}

func TestNoPrompt(t *testing.T) {
	if !NoPrompt("", false) || !NoPrompt("default", false) {
		t.Error("missing field must count as no-prompt")
	}
	for _, m := range []string{"default", "acceptEdits", "plan"} {
		if NoPrompt(m, true) {
			t.Errorf("%s: prompts", m)
		}
	}
	for _, m := range []string{"bypassPermissions", "auto", "dontAsk", "weird", ""} {
		if !NoPrompt(m, true) {
			t.Errorf("%s: cannot prompt", m)
		}
	}
}

func TestEffectiveWarnings(t *testing.T) {
	p, w := Effective(nil, nil)
	if !p.All || len(w) != 0 {
		t.Errorf("default: %+v %v", p, w)
	}
	p, w = Effective(nil, []string{"configure"})
	if !p.All || len(w) != 1 || !strings.Contains(w[0], "extra is not needed") {
		t.Errorf("extra without coverable: %+v %v", p, w)
	}
	p, w = Effective([]string{"reboot", "rm -rf"}, []string{"configure", "erase"})
	if p.All || !p.Has("reboot") || !p.Has("configure") || p.Has("rm -rf") || p.Has("erase") || p.Has("shutdown") || len(w) != 2 ||
		!strings.Contains(w[0], `coverable: "rm -rf" can never be covered`) || !strings.Contains(w[1], `extra: "erase" can never be covered`) {
		t.Errorf("narrowed: %+v %v", p, w)
	}
	p, _ = Effective([]string{}, nil)
	if p.All || p.Has("reboot") {
		t.Errorf("empty coverable covers nothing: %+v", p)
	}
}

func TestDurations(t *testing.T) {
	if got := Durations(24*time.Hour, 24*time.Hour, true); !slices.Equal(got, Presets) {
		t.Errorf("no-prompt: the same 24h presets: %v", got)
	}
	if got := Durations(0, 0, false); !slices.Equal(got, Presets) {
		t.Errorf("defaults: %v", got)
	}
	if got := Durations(time.Hour, 24*time.Hour, false); !slices.Equal(got, Presets[:2]) {
		t.Errorf("max 1h: %v", got)
	}
	if got := Durations(48*time.Hour, 0, false); !slices.Equal(got, Presets) {
		t.Errorf("max 48h clamps to 24h: %v", got)
	}
	if got := Durations(24*time.Hour, 2*time.Hour, true); !slices.Equal(got, Presets[:3]) {
		t.Errorf("no_prompt_max 2h: %v", got)
	}
	// A cap below the shortest preset is offered on its own (field v0.11:
	// max = "10m" left no duration and the open failed after the code).
	if got := Durations(10*time.Minute, 0, false); !slices.Equal(got, []time.Duration{10 * time.Minute}) {
		t.Errorf("max 10m: %v", got)
	}
	if got := Durations(24*time.Hour, 7*time.Minute+30*time.Second, true); !slices.Equal(got, []time.Duration{7 * time.Minute}) {
		t.Errorf("no_prompt_max 7m30s: %v", got)
	}
	if got := Durations(30*time.Second, 0, false); len(got) != 0 {
		t.Errorf("max 30s: %v", got)
	}
	if Cap(48*time.Hour, 48*time.Hour, true) != 24*time.Hour || Cap(0, 0, true) != 24*time.Hour || Cap(5*time.Hour, 0, false) != 5*time.Hour {
		t.Error("Cap")
	}
	if FormatDur(90*time.Minute) != "1h30m" || FormatDur(24*time.Hour) != "24h" || FormatDur(15*time.Minute) != "15m" {
		t.Error("FormatDur")
	}
}

// TestCustomDuration: the popup's custom entry, 1m..24h in whole minutes.
func TestCustomDuration(t *testing.T) {
	for in, want := range map[string]time.Duration{"90m": 90 * time.Minute, "3h": 3 * time.Hour, "1h30m": 90 * time.Minute,
		" 45 ": 45 * time.Minute, "24h": 24 * time.Hour, "1M": time.Minute} {
		d, err := ParseDur(in)
		if err != nil || d != want {
			t.Errorf("ParseDur(%q) = %v %v, want %v", in, d, err, want)
		}
		if err := CheckDur(d, HardMax); err != nil {
			t.Errorf("%q: %v", in, err)
		}
	}
	for _, in := range []string{"", "soon", "1d", "-"} {
		if _, err := ParseDur(in); err == nil {
			t.Errorf("ParseDur(%q) accepted", in)
		}
	}
	for d, want := range map[time.Duration]string{30 * time.Second: "at least 1m", 24*time.Hour + time.Minute: "at most 24h",
		90*time.Second + time.Minute: "whole minutes", 0: "at least 1m"} {
		if err := CheckDur(d, HardMax); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("CheckDur(%v) = %v, want %q", d, err, want)
		}
	}
	if err := CheckDur(3*time.Hour, 2*time.Hour); err == nil || err.Error() != "at most 2h" {
		t.Errorf("under a lower cap: %v", err)
	}
}
