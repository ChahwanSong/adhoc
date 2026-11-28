// Package claude knows the claude CLI's surface that adhoc relies on: the
// interactive launch command line, transcript lookup, the read-only trust
// check in ~/.claude.json and the ~/.claude/sessions/<pid>.json status
// files. adhoc never writes anything under ~/.claude.
package claude

import (
	"strings"

	"github.com/ChahwanSong/adhoc/internal/config"
)

// LaunchSpec describes one interactive claude start.
type LaunchSpec struct {
	Bin    string // claude executable
	UUID   string // claude session id
	Name   string // -n display name
	Resume bool   // --resume UUID instead of --session-id UUID
	Prompt string // optional positional prompt, always the last argv element
	// Profile supplies --model, --permission-mode, MCP flags and ExtraArgs;
	// empty values omit the flag.
	Profile config.Profile
}

// Command returns the argv (Bin first):
//
//	Bin (--session-id|--resume) UUID [-n Name] [--model M] [--permission-mode P]
//	    [--mcp-config F] [--strict-mcp-config] [ExtraArgs...] [--] [Prompt]
//
// An empty Name omits -n. MCP "none" adds --strict-mcp-config; a path adds
// --mcp-config <path> --strict-mcp-config; "" and "inherit" add nothing.
// "--" precedes Prompt only when --mcp-config (variadic in claude's CLI) or
// any ExtraArgs are present, or when Prompt starts with '-' (it would be
// parsed as a flag); otherwise Prompt directly follows the flags.
// No Prompt, no "--".
func Command(spec LaunchSpec) []string {
	argv := []string{spec.Bin}
	if spec.Resume {
		argv = append(argv, "--resume", spec.UUID)
	} else {
		argv = append(argv, "--session-id", spec.UUID)
	}
	if spec.Name != "" {
		argv = append(argv, "-n", spec.Name)
	}
	p := spec.Profile
	if p.Model != "" {
		argv = append(argv, "--model", p.Model)
	}
	if p.PermissionMode != "" {
		argv = append(argv, "--permission-mode", p.PermissionMode)
	}
	variadic := false
	switch p.MCP {
	case "", "inherit":
	case "none":
		argv = append(argv, "--strict-mcp-config")
	default:
		argv = append(argv, "--mcp-config", p.MCP, "--strict-mcp-config")
		variadic = true
	}
	if len(p.ExtraArgs) > 0 {
		argv = append(argv, p.ExtraArgs...)
		variadic = true
	}
	if spec.Prompt != "" {
		if variadic || strings.HasPrefix(spec.Prompt, "-") {
			argv = append(argv, "--")
		}
		argv = append(argv, spec.Prompt)
	}
	return argv
}

// ShellQuote joins argv into one POSIX shell command line, single-quoting
// every element that needs it (as required for tmux pane commands).
func ShellQuote(argv []string) string {
	parts := make([]string, len(argv))
	for i, a := range argv {
		parts[i] = quoteArg(a)
	}
	return strings.Join(parts, " ")
}

func quoteArg(s string) string {
	if s != "" && strings.IndexFunc(s, needsQuote) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// needsQuote reports runes outside a conservative safe set. '=' is left out
// so a first word like A=B is never parsed as an assignment, and '~' so it
// is never tilde-expanded.
func needsQuote(r rune) bool {
	switch {
	case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		return false
	}
	return !strings.ContainsRune("_-./:,+@%", r)
}
