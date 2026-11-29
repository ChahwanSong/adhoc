package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Hook event names fakeclaude emits (Claude Code hook_event_name values).
// They are spelled out here rather than imported from internal/hook: the
// fake stands in for an external program and must not share adhoc's code.
const (
	evSessionStart       = "SessionStart"
	evUserPromptSubmit   = "UserPromptSubmit"
	evPreToolUse         = "PreToolUse"
	evPermissionRequest  = "PermissionRequest"
	evPostToolUse        = "PostToolUse"
	evPostToolUseFailure = "PostToolUseFailure"
	evNotification       = "Notification"
	evSubagentStart      = "SubagentStart"
	evSubagentStop       = "SubagentStop"
	evStop               = "Stop"
	evStopFailure        = "StopFailure"
	evPreCompact         = "PreCompact"
	evPostCompact        = "PostCompact"
	evSessionEnd         = "SessionEnd"
)

// envPluginDirs is claude's variable for extra plugin directories
// (colon-separated absolute paths), which adhoc sets in the tmux global
// environment.
const envPluginDirs = "CLAUDE_CODE_PLUGIN_DIRS"

// Hook budgets. Claude's default command timeout is 60 s; the fake uses a
// shorter default so a hung test hook cannot stall a test for a minute.
// SessionEnd hooks share a 1.5 s budget in claude (docs/research/spikes/plugin.md).
const (
	defaultHookTimeout = 10 * time.Second
	sessionEndBudget   = 1500 * time.Millisecond
)

// hookDef is one command hook from a plugin's hooks/hooks.json.
type hookDef struct {
	root    string   // plugin directory, the value of ${CLAUDE_PLUGIN_ROOT}
	matcher string   // "" or "*" match everything
	command string   // unexpanded
	args    []string // exec form when non-nil; nil = shell form (sh -c command)
	async   bool
	timeout time.Duration
}

// hooksFile is the shape of hooks/hooks.json
// (testdata/fixtures/plugin/adhoc-spike-plugin/hooks/hooks.json).
type hooksFile struct {
	Hooks map[string][]struct {
		Matcher string `json:"matcher"`
		Hooks   []struct {
			Type    string   `json:"type"`
			Command string   `json:"command"`
			Args    []string `json:"args"`
			Async   bool     `json:"async"`
			Timeout float64  `json:"timeout"` // seconds
		} `json:"hooks"`
	} `json:"hooks"`
}

// pluginDirs lists plugin directories from --plugin-dir flags (resolved
// against cwd) followed by $CLAUDE_CODE_PLUGIN_DIRS, whose entries must be
// absolute like in claude. Duplicates and empty entries are dropped.
func pluginDirs(flagDirs []string, envVal, cwd string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(d string) {
		d = filepath.Clean(d)
		if !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	for _, d := range flagDirs {
		if d == "" {
			continue
		}
		if !filepath.IsAbs(d) {
			d = filepath.Join(cwd, d)
		}
		add(d)
	}
	for _, d := range strings.Split(envVal, ":") {
		if filepath.IsAbs(d) {
			add(d)
		}
	}
	return out
}

// loadHooks reads <dir>/hooks/hooks.json of every plugin directory. A
// plugin without hooks.json contributes nothing; unreadable or invalid
// files are reported and skipped, like claude does.
func loadHooks(dirs []string) (map[string][]hookDef, []error) {
	hooks := map[string][]hookDef{}
	var errs []error
	for _, dir := range dirs {
		path := filepath.Join(dir, "hooks", "hooks.json")
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		var f hooksFile
		if err := json.Unmarshal(data, &f); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", path, err))
			continue
		}
		for event, groups := range f.Hooks {
			for _, g := range groups {
				for _, h := range g.Hooks {
					if h.Type != "command" || h.Command == "" {
						continue
					}
					d := hookDef{root: dir, matcher: g.Matcher, command: h.Command, args: h.Args,
						async: h.Async, timeout: defaultHookTimeout}
					if h.Timeout > 0 {
						d.timeout = time.Duration(h.Timeout * float64(time.Second))
					}
					hooks[event] = append(hooks[event], d)
				}
			}
		}
	}
	return hooks, errs
}

var plainMatcher = regexp.MustCompile(`^[A-Za-z0-9_|]+$`)

// matches applies claude's matcher rules: empty or "*" matches all, a
// plain word list "A|B" matches exactly, anything else is a regexp.
func (h hookDef) matches(target string) bool {
	switch {
	case h.matcher == "" || h.matcher == "*":
		return true
	case plainMatcher.MatchString(h.matcher):
		for _, m := range strings.Split(h.matcher, "|") {
			if m == target {
				return true
			}
		}
		return false
	default:
		re, err := regexp.Compile(h.matcher)
		return err == nil && re.MatchString(target)
	}
}

// expand replaces ${CLAUDE_PLUGIN_ROOT} and ${CLAUDE_PROJECT_DIR}. Exec form
// gets no shell, so this is the only substitution its command and args see.
func (h hookDef) expand(s, projectDir string) string {
	return strings.NewReplacer("${CLAUDE_PLUGIN_ROOT}", h.root, "${CLAUDE_PROJECT_DIR}", projectDir).Replace(s)
}

// hookRunner runs the registered hooks for each event the fake emits.
// Methods are called from the app's event loop only; async hook processes
// are reaped by their own goroutines.
type hookRunner struct {
	hooks map[string][]hookDef
	cwd   string
	base  []string // environment hooks inherit (fakeclaude's own)
	wg    sync.WaitGroup
}

func newHookRunner(hooks map[string][]hookDef, cwd string, base []string) *hookRunner {
	return &hookRunner{hooks: hooks, cwd: cwd, base: base}
}

// env is the hook environment: fakeclaude's environment plus the variables
// claude sets for hook commands (see the logger envelope in
// docs/research/spikes/plugin.md).
func (r *hookRunner) env(def hookDef, sessionID string) []string {
	set := map[string]string{
		"CLAUDE_PLUGIN_ROOT":     def.root,
		"CLAUDE_PROJECT_DIR":     r.cwd,
		"CLAUDECODE":             "1",
		"CLAUDE_CODE_ENTRYPOINT": "cli",
		"CLAUDE_CODE_SESSION_ID": sessionID,
		"CLAUDE_PID":             strconv.Itoa(os.Getpid()),
	}
	out := make([]string, 0, len(r.base)+len(set))
	for _, kv := range r.base {
		k, _, _ := strings.Cut(kv, "=")
		if _, ok := set[k]; !ok {
			out = append(out, kv)
		}
	}
	for k, v := range set {
		out = append(out, k+"="+v)
	}
	return out
}

// contextEvents are the events whose sync hooks may add context for the
// model through hookSpecificOutput.additionalContext (the events adhoc's
// plugin runs synchronously).
var contextEvents = map[string]bool{evSessionStart: true, evUserPromptSubmit: true}

// decisionEvents are the events whose sync hooks may decide on the tool
// call through hookSpecificOutput.permissionDecision.
var decisionEvents = map[string]bool{evPreToolUse: true}

// maxHookOutput bounds the stdout kept from one sync hook; claude caps
// additionalContext at 10,000 characters.
const maxHookOutput = 64 << 10

// Permission decisions of a PreToolUse hook (Claude Code hooks reference,
// "PreToolUse decision control").
const (
	decisionAllow = "allow"
	decisionAsk   = "ask"
	decisionDeny  = "deny"
)

// permDecision is what the sync PreToolUse hooks decided about a tool
// call; Decision is "" when none printed one (the normal permission flow).
type permDecision struct {
	Decision string
	Reason   string
}

// decisionRank orders decisions when several hooks print one: deny wins
// over ask, ask over allow (the most restrictive applies).
var decisionRank = map[string]int{decisionAllow: 1, decisionAsk: 2, decisionDeny: 3}

// hookResult is what the sync hooks of one event returned.
type hookResult struct {
	contexts []string     // additionalContext (SessionStart, UserPromptSubmit)
	decision permDecision // permissionDecision (PreToolUse)
}

// emit runs every hook registered for event whose matcher accepts target,
// with payload as JSON on stdin. Sync hooks are awaited (bounded by their
// timeout); async ones are started and left running. The stdout of sync
// SessionStart and UserPromptSubmit hooks is parsed for additionalContext
// (see hookContext), that of sync PreToolUse hooks for a permission
// decision (see hookDecision); any other hook output is discarded. The
// returned errors are hooks that could not be started.
func (r *hookRunner) emit(event, target, sessionID string, payload map[string]any) (res hookResult, errs []error) {
	defs := r.hooks[event]
	if len(defs) == 0 {
		return res, nil
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return res, []error{err}
	}
	for _, def := range defs {
		if !def.matches(target) {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), def.timeout)
		var cmd *exec.Cmd
		if def.args != nil {
			args := make([]string, len(def.args))
			for i, a := range def.args {
				args[i] = def.expand(a, r.cwd)
			}
			cmd = exec.CommandContext(ctx, def.expand(def.command, r.cwd), args...)
		} else {
			cmd = exec.CommandContext(ctx, "/bin/sh", "-c", def.command)
		}
		cmd.Dir = r.cwd
		cmd.Env = r.env(def, sessionID)
		cmd.Stdin = bytes.NewReader(data) // stderr (and stdout unless captured) go to /dev/null
		cmd.WaitDelay = time.Second
		var out *limitedBuffer
		if !def.async && (contextEvents[event] || decisionEvents[event]) {
			out = &limitedBuffer{max: maxHookOutput}
			cmd.Stdout = out
		}
		if err := cmd.Start(); err != nil {
			cancel()
			errs = append(errs, fmt.Errorf("%s hook: %w", event, err))
			continue
		}
		if !def.async {
			err := cmd.Wait()
			cancel()
			// Like claude, only a hook that exits 0 has its JSON read.
			if out == nil || err != nil {
				continue
			}
			if c := hookContext(event, out.Bytes()); c != "" && contextEvents[event] {
				res.contexts = append(res.contexts, c)
			}
			if d := hookDecision(event, out.Bytes()); decisionEvents[event] &&
				decisionRank[d.Decision] > decisionRank[res.decision.Decision] {
				res.decision = d
			}
			continue
		}
		r.wg.Add(1)
		go func() {
			defer r.wg.Done()
			defer cancel()
			_ = cmd.Wait()
		}()
	}
	return res, errs
}

// hookContext extracts the context a sync hook adds for the model from its
// stdout: the JSON object {"hookSpecificOutput": {"hookEventName": event,
// "additionalContext": "..."}} documented for SessionStart and
// UserPromptSubmit. Anything else (no output, plain text, invalid JSON,
// another event name) yields "".
func hookContext(event string, out []byte) string {
	o, ok := hookSpecific(event, out)
	if !ok {
		return ""
	}
	return o.AdditionalContext
}

// hookDecision extracts a PreToolUse permission decision from a sync
// hook's stdout: {"hookSpecificOutput": {"hookEventName": "PreToolUse",
// "permissionDecision": "allow"|"ask"|"deny", "permissionDecisionReason":
// "..."}}. Anything else yields the zero permDecision.
func hookDecision(event string, out []byte) permDecision {
	o, ok := hookSpecific(event, out)
	if !ok || decisionRank[o.PermissionDecision] == 0 {
		return permDecision{}
	}
	return permDecision{Decision: o.PermissionDecision, Reason: o.PermissionDecisionReason}
}

// specificOutput is the hookSpecificOutput object of a sync hook's JSON.
type specificOutput struct {
	HookEventName            string `json:"hookEventName"`
	AdditionalContext        string `json:"additionalContext"`
	PermissionDecision       string `json:"permissionDecision"`
	PermissionDecisionReason string `json:"permissionDecisionReason"`
}

// hookSpecific parses out as {"hookSpecificOutput": {...}} for event.
func hookSpecific(event string, out []byte) (specificOutput, bool) {
	out = bytes.TrimSpace(out)
	if len(out) == 0 || out[0] != '{' {
		return specificOutput{}, false
	}
	var o struct {
		HookSpecificOutput specificOutput `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(out, &o); err != nil || o.HookSpecificOutput.HookEventName != event {
		return specificOutput{}, false
	}
	return o.HookSpecificOutput, true
}

// limitedBuffer keeps the first max bytes written to it and drops the
// rest while still reporting success, so a chatty hook never blocks on a
// full pipe.
type limitedBuffer struct {
	buf bytes.Buffer
	max int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := b.max - b.buf.Len(); room > 0 {
		b.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func (b *limitedBuffer) Bytes() []byte { return b.buf.Bytes() }

// wait waits up to d for async hooks still running (used before exit so
// SessionEnd gets delivered). It reports whether all of them finished.
func (r *hookRunner) wait(d time.Duration) bool {
	done := make(chan struct{})
	go func() {
		r.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}
