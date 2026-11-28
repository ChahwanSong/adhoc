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
// ANTHROPIC_*, WSL_*, WT_*), or matches a passthrough entry (exact name, or
// prefix when the entry ends in "*"), and is not explicitly denied
// (CLAUDECODE, CLAUDE_CODE_*, CLAUDE_PID, CLAUDE_JOB_DIR, CLAUDE_EFFORT,
// AI_AGENT, TMUX, TMUX_PANE). Deny rules win over passthrough, with one
// exception: an exact-name passthrough entry (no "*") overrides the
// CLAUDE_CODE_* prefix deny, so e.g. CLAUDE_CODE_USE_BEDROCK can be opted in;
// the exact-name denies can never be overridden.
func Allowed(key string, passthrough []string) bool {
	if key == "" || deniedNames[key] {
		return false
	}
	if strings.HasPrefix(key, deniedPrefix) {
		return slices.Contains(passthrough, key)
	}
	if allowedNames[key] {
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
