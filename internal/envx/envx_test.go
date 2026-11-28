package envx

import (
	"slices"
	"strings"
	"testing"
)

func keys(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		out = append(out, k)
	}
	return out
}

func TestBuildEnvDropsClaudeVars(t *testing.T) {
	parent := []string{
		"CLAUDECODE=1",
		"CLAUDE_CODE_SESSION_ID=x",
		"CLAUDE_CODE_MESSAGING_TOKEN=t",
		"CLAUDE_PID=1",
		"CLAUDE_JOB_DIR=/j",
		"CLAUDE_EFFORT=hi",
		"AI_AGENT=c",
		"TMUX=/s",
		"TMUX_PANE=%1",
		"HOME=/h",
	}
	got := Build(parent, nil)
	if !slices.Equal(got, []string{"HOME=/h"}) {
		t.Fatalf("Build = %q, want only HOME", got)
	}
	// Even passthrough, glob or exact, must not let the exact-name denies
	// through, and a glob must not override the CLAUDE_CODE_* deny.
	got = Build(parent, []string{"CLAUDE*", "TMUX", "TMUX_PANE", "AI_AGENT", "CLAUDECODE", "CLAUDE_CODE_*"})
	if !slices.Equal(got, []string{"HOME=/h"}) {
		t.Fatalf("Build with passthrough = %q, want only HOME", got)
	}
}

func TestBuildEnvKeepsGateway(t *testing.T) {
	want := []string{
		"ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_DEFAULT_HAIKU_MODEL",
		"HTTPS_PROXY", "https_proxy", "NO_PROXY", "NODE_EXTRA_CA_CERTS",
		"SSH_AUTH_SOCK", "WSL_DISTRO_NAME", "WSL_INTEROP", "WT_SESSION",
		"LANG", "LC_ALL", "TERM", "COLORTERM", "HOME", "PATH",
		"XDG_RUNTIME_DIR", "CLAUDE_CONFIG_DIR",
	}
	parent := make([]string, 0, len(want))
	for _, k := range want {
		parent = append(parent, k+"=v")
	}
	got := keys(Build(parent, nil))
	if !slices.Equal(got, want) {
		t.Fatalf("kept keys = %q, want %q (in parent order)", got, want)
	}
}

func TestBuildEnvPassthrough(t *testing.T) {
	parent := []string{"FOO=1", "CORP_X=2", "CORPX=3", "BAR=4"}
	if got := Build(parent, nil); len(got) != 0 {
		t.Fatalf("default Build = %q, want empty", got)
	}
	if got := Build(parent, []string{"FOO"}); !slices.Equal(got, []string{"FOO=1"}) {
		t.Fatalf("passthrough FOO = %q", got)
	}
	if got := Build(parent, []string{"CORP_*"}); !slices.Equal(got, []string{"CORP_X=2"}) {
		t.Fatalf("passthrough CORP_* = %q", got)
	}
	if got := Build(parent, []string{"*"}); len(got) != 0 {
		t.Fatalf("bare * passthrough = %q, want empty", got)
	}
}

func TestBuildEnvPassthroughExactClaudeCode(t *testing.T) {
	parent := []string{"CLAUDE_CODE_USE_BEDROCK=1", "CLAUDE_CODE_SESSION_ID=x"}
	got := Build(parent, []string{"CLAUDE_CODE_USE_BEDROCK"})
	if !slices.Equal(got, []string{"CLAUDE_CODE_USE_BEDROCK=1"}) {
		t.Fatalf("Build = %q, want only CLAUDE_CODE_USE_BEDROCK", got)
	}
}

func TestBuildEnvDropsUnknown(t *testing.T) {
	got := Build([]string{"RANDOM_VAR=1", "PATH=/bin", "NOEQUALS", "=weird"}, nil)
	if !slices.Equal(got, []string{"PATH=/bin"}) {
		t.Fatalf("Build = %q, want only PATH", got)
	}
}

func TestBuildEnvKeepsValuesWithEquals(t *testing.T) {
	got := Build([]string{"ANTHROPIC_CUSTOM_HEADERS=a=b=c", "LANG="}, nil)
	want := []string{"ANTHROPIC_CUSTOM_HEADERS=a=b=c", "LANG="}
	if !slices.Equal(got, want) {
		t.Fatalf("Build = %q, want %q", got, want)
	}
}
