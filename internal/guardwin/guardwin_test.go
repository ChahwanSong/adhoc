package guardwin

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCoversTable(t *testing.T) {
	set, _ := Effective(nil, nil, nil)
	sc := Scope{Hosts: []string{"gpu3", "gpu4"}, Coverable: set}
	ok := Ref{Kind: KindDanger, Pattern: "reboot", Host: "gpu3", Label: "gpu3", Known: true}
	with := func(f func(*Ref)) []Ref { r := ok; f(&r); return []Ref{r} }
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
		{"indirect", with(func(r *Ref) { r.Indirect = true }), sc, false},
		{"fallback", with(func(r *Ref) { r.Fallback = true }), sc, false},
		{"unknown host", with(func(r *Ref) { r.Known = false }), sc, false},
		{"dynamic host", with(func(r *Ref) { r.Dynamic = true }), sc, false},
		{"empty host", with(func(r *Ref) { r.Host = "" }), sc, false},
		{"critical", with(func(r *Ref) { r.Critical = true }), sc, false},
		{"outside window", with(func(r *Ref) { r.Host = "gpu5" }), sc, false},
		{"not coverable", with(func(r *Ref) { r.Pattern = "configure" }), sc, false},
		{"base64 suffix", with(func(r *Ref) { r.Pattern = "reboot (base64)" }), sc, false},
		{"never even in set", with(func(r *Ref) { r.Pattern = "rm -rf" }),
			Scope{Hosts: sc.Hosts, Coverable: map[string]bool{"rm -rf": true}}, false},
		{"mixed", []Ref{ok, {Kind: KindDanger, Pattern: "rm -rf", Host: "gpu3", Known: true}}, sc, false},
		{"two covered", []Ref{ok, {Kind: KindDanger, Pattern: "shutdown", Host: "gpu4", Known: true}}, sc, true},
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
	set, w := Effective(nil, []string{"rm -rf"}, nil)
	if set["rm -rf"] || len(w) != 1 || !strings.Contains(w[0], "can never be covered") {
		t.Errorf("never in extra: %v %v", set, w)
	}
	_, w = Effective(nil, []string{"foo"}, nil)
	if len(w) != 1 || !strings.Contains(w[0], `"foo" is not a coverable pattern name`) {
		t.Errorf("unknown: %v", w)
	}
	set, w = Effective([]string{"reboot"}, nil, nil)
	if len(w) != 0 || len(set) != 1 || !set["reboot"] {
		t.Errorf("subset: %v %v", set, w)
	}
	set, w = Effective([]string{"configure"}, nil, nil)
	if set["configure"] || len(w) != 1 {
		t.Errorf("coverable may not widen: %v %v", set, w)
	}
	set, w = Effective(nil, []string{"drop database", "configure"}, []string{"drop database"})
	if len(w) != 0 || !set["drop database"] || !set["configure"] || !set["reboot"] {
		t.Errorf("user pattern and switch opt-in: %v %v", set, w)
	}
	set, _ = Effective([]string{}, nil, nil)
	if len(set) != 0 {
		t.Errorf("empty coverable covers nothing: %v", set)
	}
}

func TestDurations(t *testing.T) {
	if got := Durations(2*time.Hour, 30*time.Minute, true); !slices.Equal(got, Presets[:2]) {
		t.Errorf("no-prompt: %v", got)
	}
	if got := Durations(time.Hour, 30*time.Minute, false); !slices.Equal(got, Presets[:3]) {
		t.Errorf("max 1h: %v", got)
	}
	if got := Durations(5*time.Hour, time.Hour, false); !slices.Equal(got, Presets) {
		t.Errorf("max 5h clamps to 2h: %v", got)
	}
	// A cap below the shortest preset is offered on its own (field v0.11:
	// max = "10m" left no duration and the open failed after the code).
	if got := Durations(10*time.Minute, 30*time.Minute, false); !slices.Equal(got, []time.Duration{10 * time.Minute}) {
		t.Errorf("max 10m: %v", got)
	}
	if got := Durations(2*time.Hour, 7*time.Minute+30*time.Second, true); !slices.Equal(got, []time.Duration{7 * time.Minute}) {
		t.Errorf("no_prompt_max 7m30s: %v", got)
	}
	if got := Durations(30*time.Second, 0, false); len(got) != 0 {
		t.Errorf("max 30s: %v", got)
	}
	if Cap(5*time.Hour, 5*time.Hour, true) != HardNoPromptMax || Cap(5*time.Hour, 0, false) != HardMax {
		t.Error("Cap")
	}
	if FormatDur(90*time.Minute) != "1h30m" || FormatDur(2*time.Hour) != "2h" || FormatDur(15*time.Minute) != "15m" {
		t.Error("FormatDur")
	}
}

func TestListsDisjoint(t *testing.T) {
	for _, n := range append(slices.Clone(DefaultCoverable), SwitchOptIn...) {
		if Never[n] {
			t.Errorf("%q is coverable and never", n)
		}
	}
}
