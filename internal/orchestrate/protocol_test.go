package orchestrate

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

var wantRoles = []string{
	"adhoc:planner",
	"adhoc:explorer",
	"adhoc:implementer",
	"adhoc:tester",
	"adhoc:reviewer",
	"adhoc:researcher",
	"adhoc:remote-ops",
	"adhoc:reporter",
	"adhoc:git-steward",
}

func TestRoles(t *testing.T) {
	if got := Roles(); !slices.Equal(got, wantRoles) {
		t.Fatalf("Roles() = %q, want %q", got, wantRoles)
	}
	names := RoleNames()
	if len(names) != len(wantRoles) {
		t.Fatalf("RoleNames() has %d names, want %d", len(names), len(wantRoles))
	}
	for i, n := range names {
		if Namespace+":"+n != wantRoles[i] {
			t.Errorf("RoleNames()[%d] = %q, want %q", i, n, strings.TrimPrefix(wantRoles[i], "adhoc:"))
		}
	}
	// Callers own the slices: mutating them must not leak into the package.
	Roles()[0] = "x"
	RoleNames()[0] = "x"
	if Roles()[0] != wantRoles[0] || RoleNames()[0] != "planner" {
		t.Error("Roles/RoleNames return shared slices")
	}
}

func TestProtocolSubstitution(t *testing.T) {
	p := Protocol(3, "")
	if strings.Contains(p, "{{") || strings.Contains(p, "}}") {
		t.Fatalf("unsubstituted placeholder in protocol:\n%s", p)
	}
	if !strings.HasPrefix(p, Marker) {
		t.Errorf("protocol does not start with %q:\n%s", Marker, p)
	}
	wantRolesLine := "(subagent_type must be exactly one of: " + strings.Join(wantRoles, ", ") + ")."
	if !strings.Contains(p, wantRolesLine) {
		t.Errorf("protocol lacks roles list %q:\n%s", wantRolesLine, p)
	}
	if !strings.Contains(p, "(at most 3 at a time)") {
		t.Errorf("protocol lacks max parallel 3:\n%s", p)
	}
	if p != strings.TrimSpace(p) {
		t.Errorf("protocol has surrounding whitespace: %q", p)
	}
	if n := utf8.RuneCountInString(p); n >= MaxContextLen {
		t.Errorf("protocol is %d characters, must stay below %d", n, MaxContextLen)
	}

	// Non-positive limits fall back to the default.
	for _, n := range []int{0, -1} {
		if got := Protocol(n, ""); !strings.Contains(got, "(at most 6 at a time)") {
			t.Errorf("Protocol(%d) does not use DefaultMaxParallel:\n%s", n, got)
		}
	}
	if DefaultMaxParallel != 6 {
		t.Errorf("DefaultMaxParallel = %d, want 6 (plan v0.5 Task 3)", DefaultMaxParallel)
	}
}

func TestProtocolOverride(t *testing.T) {
	got := Protocol(4, "\n  custom: up to {{max_parallel}} of [{{roles}}] ({{max_parallel}})\n\n")
	want := "custom: up to 4 of [" + strings.Join(wantRoles, ", ") + "] (4)"
	if got != want {
		t.Errorf("override = %q, want %q", got, want)
	}
	// An override without placeholders is used verbatim.
	if got := Protocol(4, "plain"); got != "plain" {
		t.Errorf("plain override = %q", got)
	}
	// A blank override (empty protocol_file) means the default.
	if got, def := Protocol(4, " \n\t"), Protocol(4, ""); got != def {
		t.Errorf("blank override = %q, want default", got)
	}
}

// TestProtocolMatchesPlan keeps protocol.txt an exact copy of the default
// protocol in the v0.5 plan.
func TestProtocolMatchesPlan(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "docs", "superpowers", "plans", "2026-11-29-v0.5-orchestration.md"))
	if err != nil {
		t.Skipf("plan not available: %v", err)
	}
	_, rest, ok := strings.Cut(string(b), "Default protocol (exact copy):")
	if !ok {
		t.Fatal("plan has no default protocol section")
	}
	_, rest, ok = strings.Cut(rest, "```text\n")
	if !ok {
		t.Fatal("plan default protocol has no ```text block")
	}
	block, _, ok := strings.Cut(rest, "```")
	if !ok {
		t.Fatal("plan default protocol block is not closed")
	}
	if defaultProtocol != block {
		t.Errorf("protocol.txt differs from the plan:\n--- protocol.txt\n%s\n--- plan\n%s", defaultProtocol, block)
	}
}
