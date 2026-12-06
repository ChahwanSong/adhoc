package config

import (
	"strings"
	"testing"
	"time"
)

func TestGuardWindowConfig(t *testing.T) {
	c, err := Load(writeConfig(t, "[guard]\n"))
	if err != nil {
		t.Fatal(err)
	}
	w := c.Guard.Window
	// Defaults (v0.11.0): 24h cap in every mode, 30m preselected, idle
	// close off.
	if !w.Enabled() || w.DefaultDur() != 30*time.Minute || w.MaxDur() != 24*time.Hour ||
		w.NoPromptMaxDur() != 24*time.Hour || w.IdleDur() != 0 || w.AllowNested {
		t.Fatalf("defaults: %+v", w)
	}
	// Coverage B: every dangerous pattern but the never list.
	if set := c.Guard.CoverableSet(); !set.All || !set.Has("reboot") || !set.Has("configure") || !set.Has("write") || set.Has("rm -rf") {
		t.Errorf("default set: %+v", set)
	}

	c, err = Load(writeConfig(t, `
[guard.window]
enable = false
default = "soon"
max = "48h"
no_prompt_max = "30h"
idle_close = "45m"
coverable = ["reboot", "rm -rf", "configure"]
extra = ["mine"]
allow_nested = true
`))
	if err != nil {
		t.Fatal(err)
	}
	w = c.Guard.Window
	if w.Enabled() || w.DefaultDur() != 30*time.Minute || w.MaxDur() != 24*time.Hour || w.NoPromptMaxDur() != 24*time.Hour ||
		w.IdleDur() != 45*time.Minute || !w.AllowNested {
		t.Fatalf("parsed: %+v", w)
	}
	set := c.Guard.CoverableSet()
	if set.All || !set.Has("reboot") || !set.Has("configure") || !set.Has("mine") || set.Has("rm -rf") || set.Has("shutdown") {
		t.Errorf("narrowed set: %+v", set)
	}
	all := strings.Join(c.Warnings, "\n")
	for _, want := range []string{`default "soon" is not a duration`, `max "48h" is above the limit; using 24h`,
		`no_prompt_max "30h" is above the limit; using 24h`, `coverable: "rm -rf" can never be covered`} {
		if !strings.Contains(all, want) {
			t.Errorf("warnings lack %q:\n%s", want, all)
		}
	}

	// Backward-compatible keys: an explicit 30m no-prompt cap and a 2h max
	// still load as caps; a bad idle_close falls back to off.
	c, err = Load(writeConfig(t, "[guard.window]\nmax = \"2h\"\nno_prompt_max = \"30m\"\nidle_close = \"later\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if w := c.Guard.Window; w.MaxDur() != 2*time.Hour || w.NoPromptMaxDur() != 30*time.Minute || w.IdleDur() != 0 {
		t.Errorf("explicit caps: %v %v %v", w.MaxDur(), w.NoPromptMaxDur(), w.IdleDur())
	}
	if all := strings.Join(c.Warnings, "\n"); !strings.Contains(all, `idle_close "later" is not a duration; using 0 (off)`) {
		t.Errorf("idle_close warning:\n%s", all)
	}
}

// TestGuardWindowNever: [[guard.patterns]] never = true and
// [guard.window] never add to the never list (review M2); nothing in the
// configuration takes a built-in never name off.
func TestGuardWindowNever(t *testing.T) {
	c, err := Load(writeConfig(t, `
[guard.window]
never = [" configure ", "my vendor wipe"]
coverable = ["reboot", "drop database", "rm -rf"]

[[guard.patterns]]
name = "drop database"
regexp = '(?i)drop\s+database'
never = true

[[guard.patterns]]
name = "restart app"
regexp = 'appctl\s+restart'
`))
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Guard.NeverPatterns(); strings.Join(got, ",") != "drop database,configure,my vendor wipe" {
		t.Errorf("NeverPatterns %q", got)
	}
	set := c.Guard.CoverableSet()
	for _, n := range []string{"drop database", "configure", "my vendor wipe", "rm -rf"} {
		if set.Has(n) {
			t.Errorf("%q covered", n)
		}
	}
	if !set.Has("reboot") {
		t.Error("reboot not covered")
	}
	// Default coverage: a user pattern without never is covered.
	c, err = Load(writeConfig(t, "[[guard.patterns]]\nname = \"restart app\"\nregexp = 'appctl\\s+restart'\n"))
	if err != nil {
		t.Fatal(err)
	}
	if set := c.Guard.CoverableSet(); !set.Has("restart app") || set.Has("erase") {
		t.Errorf("default with a user pattern: %+v", set)
	}
}

// TestGuardWindowShortCap: a cap under the shortest preset loads as is
// (the popup offers it on its own); a cap under a minute warns, since no
// window could be opened.
func TestGuardWindowShortCap(t *testing.T) {
	c, err := Load(writeConfig(t, "[guard.window]\nmax = \"10m\"\nno_prompt_max = \"30s\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if w := c.Guard.Window; w.MaxDur() != 10*time.Minute || w.DefaultDur() != 10*time.Minute {
		t.Errorf("max 10m: %v default %v", w.MaxDur(), w.DefaultDur())
	}
	all := strings.Join(c.Warnings, "\n")
	if strings.Contains(all, `max "10m"`) {
		t.Errorf("max 10m warned:\n%s", all)
	}
	if !strings.Contains(all, `no_prompt_max "30s" is under 1m`) {
		t.Errorf("no_prompt_max 30s did not warn:\n%s", all)
	}
}
