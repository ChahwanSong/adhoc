package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestDefaultRoles(t *testing.T) {
	c := Default()
	// Read-only by explicit rules, not by plan mode (which neither blocks
	// Bash nor keeps --model in -p).
	for _, r := range []string{"planner", "explorer", "reviewer", "researcher"} {
		if got := c.Roles[r]; got.Mode != ModeDefault || !reflect.DeepEqual(got.Allow, ReadOnlyAllow) || !reflect.DeepEqual(got.Deny, ReadOnlyDeny) {
			t.Errorf("role %s = %+v, want the read-only profile", r, got)
		}
	}
	if got := c.Roles["remote-ops"]; got.Mode != ModeDefault || !reflect.DeepEqual(got.Deny, []string{"Edit", "Write", "NotebookEdit"}) {
		t.Errorf("remote-ops = %+v", got)
	}
	if c.Flow.MCP != FlowMCPNone {
		t.Errorf("Flow.MCP = %q, want none", c.Flow.MCP)
	}
	for _, r := range []string{"implementer", "tester", "reporter", "git-steward"} {
		if got := c.Roles[r]; got.Mode != ModeAcceptEdits || !reflect.DeepEqual(got.Allow, DefaultRoleAllow) {
			t.Errorf("role %s = %+v, want acceptEdits + default allow", r, got)
		}
	}
	if c.Flow.MaxWorkers != DefaultFlowMaxWorkers {
		t.Errorf("Flow.MaxWorkers = %d", c.Flow.MaxWorkers)
	}
	// Fresh slices: changing one call's result does not leak.
	a := DefaultRoles()
	a["implementer"].Allow[0] = "changed"
	if DefaultRoles()["implementer"].Allow[0] == "changed" {
		t.Error("DefaultRoles shares slices between calls")
	}
}

func TestLoadRoles(t *testing.T) {
	path := writeConfig(t, `
[flow]
max_workers = 2
model = " haiku "

[roles.implementer]
allow = ["Bash(cargo test *)", "  "]

[roles.reviewer]
mode = "plan"
deny = ["Edit", "-x", "Write"]

[roles."adhoc:tester"]
mode = "bypassPermissions"

[roles.custom]
allow = ["Read"]
`)
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.Flow.MaxWorkers != 2 || c.Flow.Model != "haiku" {
		t.Errorf("Flow = %+v", c.Flow)
	}
	if got := c.Roles["implementer"]; got.Mode != ModeAcceptEdits || !reflect.DeepEqual(got.Allow, []string{"Bash(cargo test *)"}) {
		t.Errorf("implementer = %+v (mode kept from the default, allow replaced)", got)
	}
	if got := c.Roles["reviewer"]; got.Mode != ModePlan || !reflect.DeepEqual(got.Allow, ReadOnlyAllow) || !reflect.DeepEqual(got.Deny, []string{"Edit", "Write"}) {
		t.Errorf("reviewer = %+v (allow kept from the default, deny replaced, '-x' dropped)", got)
	}
	if got := c.Roles["tester"]; got.Mode != ModeBypass || !reflect.DeepEqual(got.Allow, DefaultRoleAllow) {
		t.Errorf("tester (namespaced key) = %+v", got)
	}
	if got := c.Roles["custom"]; got.Mode != ModeDefault || !reflect.DeepEqual(got.Allow, []string{"Read"}) {
		t.Errorf("custom = %+v, want mode default", got)
	}
	if got := c.Roles["planner"]; got.Mode != ModeDefault || !reflect.DeepEqual(got.Deny, ReadOnlyDeny) {
		t.Errorf("untouched planner = %+v", got)
	}
	if len(c.Warnings) != 1 || !strings.Contains(c.Warnings[0], "roles.reviewer.deny") {
		t.Errorf("warnings = %q", c.Warnings)
	}

	// An unknown mode falls back to the role's default, with a warning;
	// a model starting with '-' is ignored.
	c, err = Load(writeConfig(t, "[flow]\nmodel = \"--dangerously-skip-permissions\"\nmcp = \"inherit\"\nverify = \" go test ./... \"\n[roles.implementer]\nmode = \"acceptedits\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Roles["implementer"]; got.Mode != ModeAcceptEdits {
		t.Errorf("implementer with a bad mode = %+v", got)
	}
	if c.Flow.Model != "" || c.Flow.MCP != FlowMCPInherit || c.Flow.Verify != "go test ./..." {
		t.Errorf("flow = %+v", c.Flow)
	}
	if len(c.Warnings) != 2 || !strings.Contains(strings.Join(c.Warnings, "\n"), `unknown permission mode "acceptedits"`) {
		t.Errorf("warnings = %q", c.Warnings)
	}

	// A relative flow.mcp is next to the config file, like protocol_file;
	// a missing file is warned about.
	path = writeConfig(t, "[flow]\nmcp = \"mcp.json\"\n")
	c, err = Load(path)
	if want := filepath.Join(filepath.Dir(path), "mcp.json"); err != nil || c.Flow.MCP != want {
		t.Errorf("relative flow.mcp = %q, %v; want %q", c.Flow.MCP, err, want)
	}
	if len(c.Warnings) != 1 || !strings.Contains(c.Warnings[0], "flow.mcp") {
		t.Errorf("warnings = %q", c.Warnings)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(path), "mcp.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if c, err = Load(path); err != nil || len(c.Warnings) != 0 {
		t.Errorf("existing flow.mcp: warnings %q, %v", c.Warnings, err)
	}

	c, err = Load(writeConfig(t, "[flow]\nmax_par = -3\n"))
	if err != nil || c.Flow.MaxWorkers != DefaultFlowMaxWorkers {
		t.Errorf("max_par -3 -> %d, %v", c.Flow.MaxWorkers, err)
	}
	if _, err := Load(writeConfig(t, "[roles.implementer]\nallow = 3\n")); err == nil {
		t.Error("allow = 3 accepted")
	}
}
