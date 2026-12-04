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
	if !w.Enabled() || w.DefaultDur() != 30*time.Minute || w.MaxDur() != 2*time.Hour ||
		w.NoPromptMaxDur() != 30*time.Minute || w.IdleDur() != 45*time.Minute || w.AllowNested {
		t.Fatalf("defaults: %+v", w)
	}
	if set := c.Guard.CoverableSet(); !set["reboot"] || set["configure"] || set["rm -rf"] {
		t.Errorf("default set: %v", set)
	}

	c, err = Load(writeConfig(t, `
[guard.window]
enable = false
default = "soon"
max = "5h"
no_prompt_max = "1h"
idle_close = "0"
extra = ["configure", "rm -rf", "mine"]
allow_nested = true

[[guard.patterns]]
name = "mine"
regexp = "mine"
`))
	if err != nil {
		t.Fatal(err)
	}
	w = c.Guard.Window
	if w.Enabled() || w.DefaultDur() != 30*time.Minute || w.MaxDur() != 2*time.Hour || w.NoPromptMaxDur() != 30*time.Minute ||
		w.IdleDur() != 0 || !w.AllowNested {
		t.Fatalf("parsed: %+v", w)
	}
	set := c.Guard.CoverableSet()
	if !set["configure"] || !set["mine"] || set["rm -rf"] {
		t.Errorf("set: %v", set)
	}
	all := strings.Join(c.Warnings, "\n")
	for _, want := range []string{`default "soon" is not a duration`, `max "5h" is above the limit`,
		`no_prompt_max "1h" is above the limit`, `extra: "rm -rf" can never be covered`} {
		if !strings.Contains(all, want) {
			t.Errorf("warnings lack %q:\n%s", want, all)
		}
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
