package hook

import (
	"strings"
	"testing"
	"time"
)

// TestParseFilePath: tool_input.file_path is kept for Write, Edit and
// MultiEdit only (v0.9 report registration), never for other tools or
// malformed inputs.
func TestParseFilePath(t *testing.T) {
	env := envFunc(map[string]string{})
	long := "/" + strings.Repeat("a", MaxField) + ".html"
	cases := []struct {
		name, payload, want string
	}{
		{"write", `{"hook_event_name":"PostToolUse","tool_name":"Write","tool_input":{"file_path":"/r/a.html","content":"<html>"}}`, "/r/a.html"},
		{"edit", `{"hook_event_name":"PostToolUse","tool_name":"Edit","tool_input":{"file_path":"rel/b.html","old_string":"x"}}`, "rel/b.html"},
		{"multiedit", `{"hook_event_name":"PreToolUse","tool_name":"MultiEdit","tool_input":{"file_path":"/r/c.htm"}}`, "/r/c.htm"},
		{"bash", `{"hook_event_name":"PostToolUse","tool_name":"Bash","tool_input":{"file_path":"/r/a.html","command":"ls"}}`, ""},
		{"read", `{"hook_event_name":"PostToolUse","tool_name":"Read","tool_input":{"file_path":"/r/a.html"}}`, ""},
		{"number", `{"hook_event_name":"PostToolUse","tool_name":"Write","tool_input":{"file_path":7}}`, ""},
		{"no input", `{"hook_event_name":"PostToolUse","tool_name":"Write"}`, ""},
		{"input not object", `{"hook_event_name":"PostToolUse","tool_name":"Write","tool_input":"x"}`, ""},
		{"nul", `{"hook_event_name":"PostToolUse","tool_name":"Write","tool_input":{"file_path":"/r/a\u0000.html"}}`, ""},
		{"too long", `{"hook_event_name":"PostToolUse","tool_name":"Write","tool_input":{"file_path":"` + long + `"}}`, ""},
	}
	for _, c := range cases {
		ev, err := Parse("", []byte(c.payload), env, 10, time.Unix(1, 0))
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if ev.FilePath != c.want {
			t.Errorf("%s: FilePath = %q, want %q", c.name, ev.FilePath, c.want)
		}
	}
}
