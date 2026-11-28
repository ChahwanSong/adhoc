package tmux

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestArgLiteralUnit(t *testing.T) {
	cases := map[string]string{
		"plain":      "plain",
		"a#b":        "a##b",
		"#(x)":       "##(x)",
		"a#[b":       "a#[b",
		"a##[b":      "a##[b",
		"x##(y)":     "x####(y)",
		"end#":       "end##",
		"#{s}#[f]#S": "##{s}#[f]##S",
		"한글#이름":      "한글##이름",
	}
	for in, want := range cases {
		if got := ArgLiteral(in); got != want {
			t.Errorf("ArgLiteral(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestArgLiteralRoundTrip checks against a real tmux that expanding
// ArgLiteral(s) yields s exactly and never runs a #() job.
func TestArgLiteralRoundTrip(t *testing.T) {
	c := newTestClient(t)
	startServer(t, c)
	marker := filepath.Join(t.TempDir(), "PWN")
	inputs := []string{
		"/home/u/my dir",
		"/tmp/a#b",
		"/tmp/a#[b",
		"/tmp/a##[b",
		"/tmp/###[x",
		"x##(y)",
		"end#",
		"end##",
		"#{session_name}",
		"#S #W #(touch " + marker + ")",
		"Kill #(touch " + marker + ")#[fg=red]x?",
		"한글 #이름 #[bold]",
	}
	for _, s := range inputs {
		got := mustRun(t, c, "display-message", "-p", ArgLiteral(s))
		if got != s {
			t.Errorf("expand(ArgLiteral(%q)) = %q", s, got)
		}
	}
	time.Sleep(300 * time.Millisecond) // #() jobs are asynchronous
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("tmux ran a #() job from an ArgLiteral-escaped value")
	}
}
