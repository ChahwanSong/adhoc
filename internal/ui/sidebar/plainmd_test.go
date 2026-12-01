package sidebar

import "testing"

// TestPlainMarkdown: the detail panel's last message drops markdown
// syntax (field demo orch I2: "**검증 근거**" showed its asterisks), and
// a '#' that is not a heading marker stays.
func TestPlainMarkdown(t *testing.T) {
	for in, want := range map[string]string{
		"**검증 근거**: `tasks.py:12`": "검증 근거: tasks.py:12",
		"## Summary\n- __done__":   "Summary\n- done",
		"issue #12 fixed":          "issue #12 fixed",
		"#hashtag":                 "#hashtag",
	} {
		if got := plainMarkdown(in); got != want {
			t.Errorf("plainMarkdown(%q) = %q, want %q", in, got, want)
		}
	}
}
