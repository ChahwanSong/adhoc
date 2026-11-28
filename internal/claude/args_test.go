package claude

import (
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"github.com/ChahwanSong/adhoc/internal/config"
)

func TestCommandNew(t *testing.T) {
	tests := []struct {
		name    string
		profile config.Profile
		want    []string
	}{
		{"empty profile", config.Profile{}, []string{"bin", "--session-id", "u", "-n", "n"}},
		{
			"model, mode, extra",
			config.Profile{Model: "haiku", PermissionMode: "plan", ExtraArgs: []string{"--foo"}},
			[]string{"bin", "--session-id", "u", "-n", "n", "--model", "haiku", "--permission-mode", "plan", "--foo"},
		},
		{"inherit mcp", config.Profile{MCP: "inherit"}, []string{"bin", "--session-id", "u", "-n", "n"}},
		{"no mcp", config.Profile{MCP: "none"}, []string{"bin", "--session-id", "u", "-n", "n", "--strict-mcp-config"}},
		{
			"mcp file",
			config.Profile{MCP: "/p.json"},
			[]string{"bin", "--session-id", "u", "-n", "n", "--mcp-config", "/p.json", "--strict-mcp-config"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Command(LaunchSpec{Bin: "bin", UUID: "u", Name: "n", Profile: tt.profile})
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Command = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestCommandEmptyNameOmitsFlag(t *testing.T) {
	got := Command(LaunchSpec{Bin: "bin", UUID: "u", Resume: true})
	want := []string{"bin", "--resume", "u"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Command = %q, want %q", got, want)
	}
}

func TestCommandResumeWithPrompt(t *testing.T) {
	tests := []struct {
		name    string
		profile config.Profile
		want    []string
	}{
		{
			"plain prompt",
			config.Profile{Model: "haiku"},
			[]string{"bin", "--resume", "u", "-n", "n", "--model", "haiku", "go on"},
		},
		{
			"strict mcp is not variadic",
			config.Profile{MCP: "none"},
			[]string{"bin", "--resume", "u", "-n", "n", "--strict-mcp-config", "go on"},
		},
		{
			"mcp config needs --",
			config.Profile{MCP: "/p.json"},
			[]string{"bin", "--resume", "u", "-n", "n", "--mcp-config", "/p.json", "--strict-mcp-config", "--", "go on"},
		},
		{
			"extra args need --",
			config.Profile{ExtraArgs: []string{"--add-dir", "/x"}},
			[]string{"bin", "--resume", "u", "-n", "n", "--add-dir", "/x", "--", "go on"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Command(LaunchSpec{Bin: "bin", UUID: "u", Name: "n", Resume: true, Prompt: "go on", Profile: tt.profile})
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Command = %q, want %q", got, tt.want)
			}
		})
	}
	// A prompt that looks like a flag is always separated by "--".
	got := Command(LaunchSpec{Bin: "bin", UUID: "u", Prompt: "--verbose please"})
	if want := []string{"bin", "--session-id", "u", "--", "--verbose please"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Command = %q, want %q", got, want)
	}
}

func TestShellQuote(t *testing.T) {
	argv := []string{
		"plain", "a b", "it's", "ㅎㅏㄴ", "", "$HOME", "`id`", "a\nb", "~", "X=1", "--opt=v",
		"%9", "*", "back\\slash", "'", `"dq"`, "!bang",
	}
	quoted := ShellQuote(argv)
	if !strings.HasPrefix(quoted, "plain 'a b' ") {
		t.Errorf("safe words should stay bare: %s", quoted)
	}
	// The point of the test is how sh parses the quoted line.
	script := `f() { for a in "$@"; do printf '[%s]' "$a"; done; }; f ` + quoted
	out, err := exec.Command("sh", "-c", script).Output()
	if err != nil {
		t.Fatalf("sh: %v", err)
	}
	var want strings.Builder
	for _, a := range argv {
		want.WriteString("[" + a + "]")
	}
	if string(out) != want.String() {
		t.Errorf("round trip\n got %q\nwant %q\nquoted %s", out, want.String(), quoted)
	}
}
