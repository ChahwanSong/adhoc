// Package orchestrate holds the in-session orchestration protocol (spec
// §6.6(a), plan v0.5 Task 1): the names of the role agents the embedded
// adhoc plugin ships and the text the UserPromptSubmit/SessionStart hooks
// return as additionalContext when a session's orchestrate flag is on.
//
// The package has no dependencies beyond the standard library so the daemon
// can call it on the hook's hot path.
package orchestrate

import (
	_ "embed"
	"fmt"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Namespace is the plugin name Claude Code prefixes plugin agents with
// ("adhoc:<role>"). It must equal plugin.Name; the plugin tests check it.
const Namespace = "adhoc"

// Marker starts the default protocol. fakeclaude and the e2e tests look for
// it to tell that the context was injected.
const Marker = "[adhoc] Orchestration mode is ON"

// Reminder is the context of a user prompt in a conversation that already
// received the full protocol (at SessionStart or an earlier prompt): one
// line instead of the whole text on every prompt. It starts with Marker.
const Reminder = Marker + " for this session: keep following the [adhoc] orchestration protocol given earlier in this conversation."

// DefaultMaxParallel is the parallel Agent call limit used when the caller
// passes a non-positive value (config orchestration.max_parallel default).
const DefaultMaxParallel = 6

// MaxContextLen is the Claude Code cap on one hook's additionalContext, in
// characters. Longer text is moved to a file and only a preview reaches the
// model, so a protocol must stay below it.
const MaxContextLen = 10000

// Placeholders substituted by Protocol.
const (
	PlaceholderMaxParallel = "{{max_parallel}}"
	PlaceholderRoles       = "{{roles}}"
)

// defaultProtocol is the exact default protocol text from the v0.5 plan.
//
//go:embed protocol.txt
var defaultProtocol string

// roleNames are the role agents in internal/plugin/files/agents, in the
// order the protocol lists them.
var roleNames = []string{
	"planner",
	"explorer",
	"implementer",
	"tester",
	"reviewer",
	"researcher",
	"remote-ops",
	"reporter",
	"git-steward",
}

// RoleNames returns the bare role agent names (the agent file stems), e.g.
// "implementer". The caller owns the returned slice.
func RoleNames() []string {
	return append([]string(nil), roleNames...)
}

// Roles returns the namespaced role agent names Claude Code expects as the
// Agent tool's subagent_type, e.g. "adhoc:implementer". The caller owns the
// returned slice.
func Roles() []string {
	out := make([]string, len(roleNames))
	for i, n := range roleNames {
		out[i] = Namespace + ":" + n
	}
	return out
}

// Protocol returns the orchestration protocol with {{max_parallel}} and
// {{roles}} substituted. override is the content of the configured
// orchestration.protocol_file; when it is empty or only whitespace the
// embedded default is used. maxParallel <= 0 means DefaultMaxParallel.
// Leading and trailing whitespace is trimmed from the result.
func Protocol(maxParallel int, override string) string {
	if maxParallel <= 0 {
		maxParallel = DefaultMaxParallel
	}
	text := strings.TrimSpace(override)
	if text == "" {
		text = strings.TrimSpace(defaultProtocol)
	}
	return strings.NewReplacer(
		PlaceholderMaxParallel, strconv.Itoa(maxParallel),
		PlaceholderRoles, strings.Join(Roles(), ", "),
	).Replace(text)
}

// Load returns the protocol for the configured orchestration.protocol_file
// path ("" = the built-in text) and max_parallel. A file that cannot be
// read, is empty, or yields a protocol of MaxContextLen characters or more
// (Claude Code would show the model only a preview of it) is not used: Load
// then returns the built-in protocol together with an error describing the
// problem, so callers can warn and still inject the default.
func Load(maxParallel int, path string) (string, error) {
	def := Protocol(maxParallel, "")
	if path == "" {
		return def, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return def, fmt.Errorf("orchestration protocol_file: %w (using the built-in protocol)", err)
	}
	if strings.TrimSpace(string(b)) == "" {
		return def, fmt.Errorf("orchestration protocol_file %s is empty (using the built-in protocol)", path)
	}
	text := Protocol(maxParallel, string(b))
	if n := utf8.RuneCountInString(text); n >= MaxContextLen {
		return def, fmt.Errorf("orchestration protocol_file %s is %d characters; Claude Code shows only a preview of hook context of %d or more (using the built-in protocol)",
			path, n, MaxContextLen)
	}
	return text, nil
}
