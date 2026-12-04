package tmux

import (
	"slices"
	"strings"
	"testing"
)

// TestWindowKeyBound: M-i (and its Hangul twin M-ㅑ) opens the
// maintenance-window popup by default, collides with nothing, and
// [keys] window = "" unbinds it.
func TestWindowKeyBound(t *testing.T) {
	bs, errs := Bindings(nil, "/bin/adhoc")
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	n := 0
	for _, b := range bs {
		if b.Key == "M-i" || b.Key == "M-ㅑ" {
			n++
			if !strings.Contains(b.Command, "form window --focused") || !strings.Contains(b.Command, "' maintenance window '") {
				t.Errorf("%s = %q", b.Key, b.Command)
			}
		}
	}
	if n != 2 {
		t.Errorf("M-i bound %d times", n)
	}
	owners := 0
	for _, a := range actions {
		if slices.Contains(a.Keys, "M-i") {
			owners++
		}
	}
	if owners != 1 {
		t.Errorf("M-i in %d actions", owners)
	}
	bs, errs = Bindings(map[string]string{"window": ""}, "/bin/adhoc")
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	for _, b := range bs {
		if b.Key == "M-i" || b.Key == "M-ㅑ" {
			t.Errorf("unbound key still bound: %+v", b)
		}
	}
}
