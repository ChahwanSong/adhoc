package keyhint

import "testing"

func TestGlobalHints(t *testing.T) {
	if got := Global(nil, "palette"); got != "M-x" {
		t.Errorf("default palette key = %q", got)
	}
	bound := map[string]string{"palette": "M-l", "next": "M-j", "jump1": "M-1"}
	if got := Global(bound, "palette"); got != "M-l" {
		t.Errorf("remapped palette key = %q", got)
	}
	if got := Global(bound, "grid"); got != "" {
		t.Errorf("unbound grid key = %q, want none", got)
	}
	if got := Pair(nil, "next", "prev", " / "); got != "M-j / M-k" {
		t.Errorf("default pair = %q", got)
	}
	if got := Pair(bound, "next", "prev", "/"); got != "M-j" {
		t.Errorf("half-bound pair = %q", got)
	}
	if got := Jumps(nil, "…"); got != "M-1 … M-9" {
		t.Errorf("default jumps = %q", got)
	}
	if got := Jumps(bound, "…"); got != "M-1" {
		t.Errorf("jumps without jump9 = %q", got)
	}
	if got := Jumps(map[string]string{}, "…"); got != "" {
		t.Errorf("no jumps = %q", got)
	}
}
