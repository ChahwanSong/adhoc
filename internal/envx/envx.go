// Package envx builds the allowlisted environment the private tmux server is
// started with (spec §6.1), so variables such as CLAUDECODE, CLAUDE_CODE_*,
// TMUX or TMUX_PANE never leak from the launching shell into session panes.
package envx

import (
	"slices"
	"strings"
)

// allowedNames is the spec §6.1 exact-name allowlist. Proxy variables are
// listed in both cases because tools disagree on which one they read.
var allowedNames = set(
	"HOME", "USER", "LOGNAME", "SHELL", "PATH",
	"LANG", "TERM", "COLORTERM", "TZ",
	"XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS",
	"DISPLAY", "WAYLAND_DISPLAY", "SSH_AUTH_SOCK",
	"EDITOR", "VISUAL", "PAGER",
	"CLAUDE_CONFIG_DIR",
	"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "NO_PROXY", "no_proxy",
	"NODE_EXTRA_CA_CERTS", "SSL_CERT_FILE", "SSL_CERT_DIR",
)

// allowedPrefixes is the spec §6.1 prefix allowlist.
var allowedPrefixes = []string{"LC_", "ANTHROPIC_", "WSL_", "WT_"}

// ClaudeConfigNames are Claude Code's own configuration variables outside
// ANTHROPIC_* that a gateway or another model provider needs (v0.10.4):
// the model of subagents, the context window and output limits of a model
// Claude Code does not know (glm-5.3 behind an in-house gateway), the
// switches that fix gateway 400s, the provider choice and mTLS. They pass
// like ANTHROPIC_*, the CLAUDE_CODE_* ones despite the prefix deny. The
// identity variables Claude Code sets in its own children and the ones
// adhoc sets itself (CLAUDE_CODE_ENTRYPOINT, _SESSION_ID, _SSE_PORT,
// _PLUGIN_DIRS, _MAX_CONCURRENT_SUBAGENTS, _DISABLE_BACKGROUND_TASKS,
// _OAUTH_TOKEN …) stay denied. Credentials of other providers (AWS_*
// keys, GOOGLE_APPLICATION_CREDENTIALS) are not here: [env] passthrough
// opts them in, and doctor's leak check names them when they are set.
var ClaudeConfigNames = []string{
	"CLAUDE_CODE_SUBAGENT_MODEL", "CLAUDE_CODE_SUBAGENT_MODEL_FORCE",
	"CLAUDE_CODE_MAX_OUTPUT_TOKENS", "CLAUDE_CODE_MAX_CONTEXT_TOKENS", "CLAUDE_CODE_AUTO_COMPACT_WINDOW",
	"CLAUDE_CODE_DISABLE_1M_CONTEXT", "CLAUDE_CODE_DISABLE_ADAPTIVE_THINKING",
	"CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC",
	"CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY", "CLAUDE_CODE_API_KEY_HELPER_TTL_MS",
	"CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY", "CLAUDE_CODE_USE_ANTHROPIC_AWS",
	"CLAUDE_CODE_SKIP_BEDROCK_AUTH", "CLAUDE_CODE_SKIP_VERTEX_AUTH", "CLAUDE_CODE_SKIP_FOUNDRY_AUTH",
	"CLAUDE_CODE_CLIENT_CERT", "CLAUDE_CODE_CLIENT_KEY", "CLAUDE_CODE_CLIENT_KEY_PASSPHRASE",
	"API_TIMEOUT_MS", "MAX_THINKING_TOKENS", "DISABLE_COMPACT", "DISABLE_TELEMETRY", "DISABLE_ERROR_REPORTING",
	"CLOUD_ML_REGION", "AWS_REGION", "AWS_PROFILE",
}

// ClaudeConfigPrefixes are the prefix form of ClaudeConfigNames:
// DISABLE_PROMPT_CACHING (and its _HAIKU, _SONNET, _OPUS variants) and
// the per-model Vertex regions.
var ClaudeConfigPrefixes = []string{"DISABLE_PROMPT_CACHING", "VERTEX_REGION_"}

// ProviderCredentialNames are other providers' credentials Claude Code
// reads that are not passed unless listed in [env] passthrough.
var ProviderCredentialNames = []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN",
	"AWS_BEARER_TOKEN_BEDROCK", "GOOGLE_APPLICATION_CREDENTIALS"}

var claudeConfigSet = set(ClaudeConfigNames...)

// claudeConfig reports whether key is one of Claude Code's configuration
// variables (ClaudeConfigNames, ClaudeConfigPrefixes).
func claudeConfig(key string) bool {
	if claudeConfigSet[key] {
		return true
	}
	for _, p := range ClaudeConfigPrefixes {
		if strings.HasPrefix(key, p) {
			return true
		}
	}
	return false
}

// deniedNames can never enter the server environment, not even through
// passthrough: inherited from a Claude Code session they make a child claude
// adopt its parent's identity, and TMUX/TMUX_PANE make tmux think it is
// nested.
var deniedNames = set(
	"CLAUDECODE", "CLAUDE_PID", "CLAUDE_JOB_DIR", "CLAUDE_EFFORT",
	"AI_AGENT", "TMUX", "TMUX_PANE",
)

const deniedPrefix = "CLAUDE_CODE_"

func set(names ...string) map[string]bool {
	m := make(map[string]bool, len(names))
	for _, n := range names {
		m[n] = true
	}
	return m
}

// Build returns the subset of parent ("KEY=VALUE" entries, as from
// os.Environ) whose keys pass Allowed, preserving parent order. Entries
// without '=' are dropped.
func Build(parent []string, passthrough []string) []string {
	out := make([]string, 0, len(parent))
	for _, kv := range parent {
		key, _, ok := strings.Cut(kv, "=")
		if ok && Allowed(key, passthrough) {
			out = append(out, kv)
		}
	}
	return out
}

// Allowed reports whether key may enter the tmux server environment: it is
// in the spec §6.1 exact-name set or matches an allowed prefix (LC_*,
// ANTHROPIC_*, WSL_*, WT_*), is one of Claude Code's configuration
// variables (ClaudeConfigNames, ClaudeConfigPrefixes), or matches a
// passthrough entry (exact name, or prefix when the entry ends in "*"),
// and is not explicitly denied (CLAUDECODE, CLAUDE_CODE_* outside
// ClaudeConfigNames, CLAUDE_PID, CLAUDE_JOB_DIR, CLAUDE_EFFORT, AI_AGENT,
// TMUX, TMUX_PANE). Deny rules win over passthrough, with one exception:
// an exact-name passthrough entry (no "*") overrides the CLAUDE_CODE_*
// prefix deny, so any other CLAUDE_CODE_* variable can be opted in; the
// exact-name denies can never be overridden.
func Allowed(key string, passthrough []string) bool {
	if key == "" || deniedNames[key] {
		return false
	}
	if strings.HasPrefix(key, deniedPrefix) {
		return claudeConfigSet[key] || slices.Contains(passthrough, key)
	}
	if allowedNames[key] || claudeConfig(key) {
		return true
	}
	for _, p := range allowedPrefixes {
		if strings.HasPrefix(key, p) {
			return true
		}
	}
	for _, p := range passthrough {
		if matchPassthrough(p, key) {
			return true
		}
	}
	return false
}

// matchPassthrough matches key against an exact name or, when pattern ends in
// "*", a prefix. A bare "*" matches nothing rather than everything.
func matchPassthrough(pattern, key string) bool {
	prefix, glob := strings.CutSuffix(pattern, "*")
	if !glob {
		return pattern == key
	}
	return prefix != "" && strings.HasPrefix(key, prefix)
}
