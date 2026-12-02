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
	parent := []string{"CLAUDE_CODE_CORP_FEATURE=1", "CLAUDE_CODE_SESSION_ID=x"}
	if got := Build(parent, nil); len(got) != 0 {
		t.Fatalf("Build without passthrough = %q, want empty", got)
	}
	got := Build(parent, []string{"CLAUDE_CODE_CORP_FEATURE"})
	if !slices.Equal(got, []string{"CLAUDE_CODE_CORP_FEATURE=1"}) {
		t.Fatalf("Build = %q, want only CLAUDE_CODE_CORP_FEATURE", got)
	}
}

// TestBuildEnvKeepsClaudeConfig: Claude Code's gateway, model and provider
// settings outside ANTHROPIC_* (CLAUDE_CODE_SUBAGENT_MODEL, the context
// window of an unknown model such as glm-5.3, the gateway 400 fixes,
// prompt caching, timeouts) pass without passthrough; identity variables,
// the ones adhoc sets itself and other providers' credentials do not.
func TestBuildEnvKeepsClaudeConfig(t *testing.T) {
	keep := []string{
		"CLAUDE_CODE_SUBAGENT_MODEL", "CLAUDE_CODE_MAX_CONTEXT_TOKENS", "CLAUDE_CODE_AUTO_COMPACT_WINDOW",
		"CLAUDE_CODE_MAX_OUTPUT_TOKENS", "CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC",
		"CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY", "CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_CLIENT_CERT",
		"DISABLE_PROMPT_CACHING", "DISABLE_PROMPT_CACHING_HAIKU", "API_TIMEOUT_MS", "MAX_THINKING_TOKENS",
		"CLOUD_ML_REGION", "VERTEX_REGION_CLAUDE_HAIKU_4_5", "AWS_REGION",
	}
	drop := []string{
		"CLAUDE_CODE_ENTRYPOINT", "CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_SSE_PORT", "CLAUDE_CODE_PLUGIN_DIRS",
		"CLAUDE_CODE_MAX_CONCURRENT_SUBAGENTS", "CLAUDE_CODE_DISABLE_BACKGROUND_TASKS", "CLAUDE_CODE_OAUTH_TOKEN",
		"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_BEARER_TOKEN_BEDROCK", "GOOGLE_APPLICATION_CREDENTIALS",
	}
	var parent []string
	for _, k := range append(slices.Clone(keep), drop...) {
		parent = append(parent, k+"=v")
	}
	if got := keys(Build(parent, nil)); !slices.Equal(got, keep) {
		t.Fatalf("kept %q, want %q", got, keep)
	}
	for _, k := range ProviderCredentialNames {
		if Allowed(k, nil) || !Allowed(k, []string{k}) {
			t.Errorf("%s: passed by default or not opted in by passthrough", k)
		}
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
