package hook

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/guardwin"
	"github.com/ChahwanSong/adhoc/internal/paths"
	"github.com/ChahwanSong/adhoc/internal/remote"
	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// GuardArg is the second argument of the guard hook: the plugin registers
// `adhoc hook PreToolUse guard` as a synchronous PreToolUse hook with
// matcher "Bash", next to the asynchronous `adhoc hook PreToolUse` status
// hook for every tool (spec §6.12, plan v0.7 Task 3).
const GuardArg = "guard"

// Environment variables that mark a session nobody watches (spec §6.6(b)).
const (
	// EnvFlow is set by the flow engine in every worker session it starts.
	EnvFlow = "ADHOC_FLOW"
	// EnvEntrypoint is set by claude for the processes it spawns; claude
	// -p and the Agent SDK use "sdk-*" values ("sdk-cli", "sdk-ts", ...).
	EnvEntrypoint = "CLAUDE_CODE_ENTRYPOINT"
)

// guardPayload is the subset of the PreToolUse stdin JSON the guard reads.
type guardPayload struct {
	HookEventName string `json:"hook_event_name"`
	ToolName      string `json:"tool_name"`
	Cwd           string `json:"cwd"`
	SessionID     string `json:"session_id"`
	// PermissionMode is Claude Code's permission mode (default,
	// acceptEdits, plan, auto, dontAsk, bypassPermissions); nil when the
	// payload has no such field, which counts as a mode that cannot
	// prompt.
	PermissionMode *string `json:"permission_mode"`
	// AgentID and AgentType are set when a subagent makes the call.
	AgentID   string `json:"agent_id"`
	AgentType string `json:"agent_type"`
	ToolUseID string `json:"tool_use_id"`
	ToolInput struct {
		Command      string `json:"command"`
		FilePath     string `json:"file_path"`
		NotebookPath string `json:"notebook_path"`
	} `json:"tool_input"`
}

// guardUnreadable is the decision when the payload cannot be read but
// mentions a remote tool: fail closed.
func guardUnreadable(unattended bool) remote.Decision {
	d := remote.Decision{Action: remote.ActionAsk, Pattern: "unreadable hook input",
		Reason: "adhoc guard: could not read the command (malformed hook input) and it mentions a remote tool."}
	if unattended {
		d.Action = remote.ActionDeny
	}
	return d
}

// guardTools are the tools whose tool_input.command the guard checks: a
// "Bash" matcher also fires for commands Claude starts with the Monitor
// tool (Claude Code hooks reference, "Match Monitor commands", checked
// 2026-11-29); those arrive as a Bash call, Monitor is accepted in case a
// future version sends its own name.
var guardTools = map[string]bool{"Bash": true, "Monitor": true}

// guardFileTools are the file tools whose target the guard checks against
// its own input files (plan v0.10 Task 2): tool_input.file_path, or
// notebook_path for NotebookEdit. plugin.GuardFileMatcher registers the
// hook for them.
var guardFileTools = map[string]bool{"Edit": true, "Write": true, "MultiEdit": true, "NotebookEdit": true}

// guardUnreadableProtected is the decision when the payload cannot be read
// but names a file the guard reads: fail closed.
func guardUnreadableProtected(unattended bool, shown, role string) remote.Decision {
	d := remote.Decision{Action: remote.ActionAsk, Pattern: "unreadable hook input",
		Reason: "adhoc guard: could not read the tool input (malformed hook input) and it mentions " + shown + ", which " + role + "."}
	if unattended {
		d.Action = remote.ActionDeny
	}
	return d
}

// guardDecisionOutput is the PreToolUse decision JSON (Claude Code hooks
// reference, "PreToolUse decision control", checked 2026-11-29): for
// "ask" the reason is shown to the user in the permission prompt, for
// "deny" it is shown to Claude. One object, nothing around it.
type guardDecisionOutput struct {
	HookSpecificOutput guardSpecific `json:"hookSpecificOutput"`
}

type guardSpecific struct {
	HookEventName            string `json:"hookEventName"`
	PermissionDecision       string `json:"permissionDecision"`
	PermissionDecisionReason string `json:"permissionDecisionReason"`
}

// Unattended reports whether the hook runs in a session nobody can answer
// a permission prompt in, where the guard denies instead of asking:
//
//   - a flow worker ($ADHOC_FLOW set);
//   - claude -p or the Agent SDK ($CLAUDE_CODE_ENTRYPOINT "sdk-*");
//   - any claude outside an adhoc session pane (neither $TMUX_PANE nor
//     $ADHOC_SID), e.g. a script's claude -p.
//
// A claude -p started inside an adhoc pane inherits the pane's variables;
// Claude Code itself denies an "ask" in a -p run, so the outcome is the
// same.
func Unattended(getenv func(string) string) bool {
	switch {
	case getenv(EnvFlow) != "":
		return true
	case strings.HasPrefix(getenv(EnvEntrypoint), "sdk"):
		return true
	case getenv(EnvPane) == "" && getenv(EnvSID) == "":
		return true
	}
	return false
}

// runGuard is `adhoc hook PreToolUse guard`: it checks the Bash command of
// the payload with remote.CheckWith, or the target of a file tool (Edit,
// Write, MultiEdit, NotebookEdit) with remote.CheckFileWrite, and prints
// the decision JSON for "ask" and "deny". For "allow" (the guard has no
// objection) it prints nothing, so Claude Code's normal permission flow,
// the user's rules and prompts, still applies: the guard can only add a
// prompt or a denial, never approve. It reads the hosts cache and the
// [guard] config (loadGuardInputs).
//
// The daemon is contacted only for an attended ask in a session (its main
// agent, or a subagent, which only a window that includes subagent
// commands covers) whose every finding a maintenance window could cover
// (windowCovered): the ask is then left out when the daemon confirms an
// open window covers it. Allow and deny never contact the daemon.
func runGuard(data []byte, stdout io.Writer, getenv func(string) string, now time.Time) {
	unattended := Unattended(getenv)
	var pl guardPayload
	parseErr := json.Unmarshal(bytes.TrimSpace(data), &pl)
	var cmd, file string
	switch {
	case parseErr != nil:
		// A payload the guard cannot read (wrong types, truncated at
		// maxStdin) must not wave a remote command through, nor a change
		// to one of the guard's own files (checked below).
		if remote.MentionsRemoteTool(string(data)) {
			WriteGuardDecision(stdout, guardUnreadable(unattended))
			return
		}
	case pl.HookEventName != "" && pl.HookEventName != PreToolUse:
		return
	case guardTools[pl.ToolName]:
		if cmd = pl.ToolInput.Command; strings.TrimSpace(cmd) == "" {
			return
		}
	case guardFileTools[pl.ToolName]:
		if file = pl.ToolInput.FilePath; file == "" {
			file = pl.ToolInput.NotebookPath
		}
		if file == "" {
			return
		}
	default:
		return
	}
	// Read the checks and timeout once, here: the goroutine below may
	// outlive this call (a hung check), so it must not read them later.
	load, check, fileCheck, timeout := guardInputsFor, guardCheck, fileGuardCheck, guardTimeout
	done := make(chan guardResult, 1)
	var loaded atomic.Bool // the config and host list are read
	go func() {
		defer func() {
			if recover() != nil {
				done <- guardResult{d: guardNotChecked(unattended, "failed")}
			}
		}()
		var in guardInputs
		var self *remote.SelfContext
		// Without paths (no HOME) the guard still runs with no inventory:
		// dangerous patterns apply to every remote target, no host is
		// critical, no file is protected.
		if p, err := paths.Resolve(getenv); err == nil {
			in = load(p, getenv, now)
			self = remote.NewSelfContext(p, getenv)
		}
		loaded.Store(true)
		switch {
		case parseErr != nil:
			d := remote.Decision{Action: remote.ActionAllow}
			if shown, ok := in.protected.MentionedIn(string(data)); ok {
				d = guardUnreadableProtected(unattended, shown, in.protected.Role(shown))
			}
			done <- guardResult{d: d}
		case file != "":
			if getenv(EnvFlow) != "" {
				// A flow worker may not write Claude config or git
				// internals outside the commit the flow gates.
				if d := remote.CheckFlowFileWrite(file, pl.Cwd); d.Action != remote.ActionAllow {
					done <- guardResult{d: d}
					return
				}
			}
			done <- guardResult{d: fileCheck(file, pl.Cwd, in.protected, unattended)}
		default:
			d := check(cmd, in.hosts, remote.CheckOptions{Unattended: unattended, Config: in.guard, Cwd: pl.Cwd,
				Flow: getenv(EnvFlow) != "", Protected: in.protected, Self: self})
			done <- guardResult{d: d, guard: in.guard, command: true}
		}
	}()
	// The check bounds its own work; this is the backstop for anything
	// else (a hung file system under the inventory or a script file):
	// Claude Code runs the tool when the hook times out, so the guard
	// answers before that.
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	var res guardResult
	select {
	case res = <-done:
	case <-timer.C:
		slow := "reading adhoc's config and host list; the disk or the machine is slow"
		if loaded.Load() {
			slow = "reading the command and the scripts it runs"
		}
		res = guardResult{d: guardNotChecked(unattended, fmt.Sprintf("did not finish in time (after %s it was still %s)", timeout, slow))}
	}
	d := res.d
	logged := false
	if d.Action == remote.ActionAsk && !unattended && res.command && guardTools[pl.ToolName] {
		var covered bool
		covered, logged = windowCovered(pl, d, cmd, res.guard, getenv)
		if covered {
			// A maintenance window covers it: say nothing, so Claude
			// Code's own permission flow decides (never "allow").
			return
		}
	}
	WriteGuardDecision(stdout, d)
	if d.Action == remote.ActionAsk && !unattended && !logged {
		subject := cmd
		if subject == "" {
			subject = file
		}
		logGuardAsk(getenv, guardAskEvent(pl, d, subject, getenv, now))
	}
}

// guardResult is what the check goroutine hands runGuard: the decision,
// and for a Bash command the [guard] config it was checked with.
type guardResult struct {
	d       remote.Decision
	guard   config.Guard
	command bool
}

// windowCovered asks the daemon whether an open maintenance window covers
// the attended ask d of command cmd: only in a session (ADHOC_SID set, a
// live parent), with windows enabled, when every finding could be covered
// by a window naming its hosts. covered needs the daemon's yes AND
// guardwin.Covers against the hosts it returns; a subagent's call
// (agent_id set) also needs the daemon to say the window includes
// subagent commands (the popup's checkbox, off by default). Any failure
// (no daemon, timeout, an old daemon, garbage) leaves it uncovered.
// logged: the daemon recorded the ask.
func windowCovered(pl guardPayload, d remote.Decision, cmd string, g config.Guard, getenv func(string) string) (covered, logged bool) {
	if getenv(EnvSID) == "" || os.Getppid() <= 1 || !g.Window.Enabled() {
		return false, false
	}
	set := g.CoverableSet()
	mode := ""
	if pl.PermissionMode != nil {
		mode = *pl.PermissionMode
	}
	// A payload without permission_mode counts as a Claude that cannot
	// prompt (strict); the daemon may know the mode from other events.
	noPrompt := guardwin.NoPrompt(mode, pl.PermissionMode != nil)
	if ok, _ := guardwin.Covers(d.Refs, guardwin.Scope{Hosts: guardwin.RefHosts(d.Refs), Coverable: set, NoPrompt: noPrompt}); !ok {
		return false, false
	}
	p := rpc.GuardWindowCheckParams{SID: getenv(EnvSID), ClaudePID: os.Getppid(), AgentID: pl.AgentID, AgentType: pl.AgentType,
		ModeKnown: pl.PermissionMode != nil, ToolUseID: pl.ToolUseID, Refs: d.Refs, Summary: remote.AskSummary(d, cmd)}
	if pl.PermissionMode != nil {
		p.PermissionMode = *pl.PermissionMode
	}
	res, err := windowCheck(getenv, p)
	if err != nil {
		return false, false
	}
	if !res.Covered || (pl.AgentID != "" && !res.Subagents) {
		return false, res.Logged
	}
	ok, _ := guardwin.Covers(d.Refs, guardwin.Scope{Hosts: res.Hosts, Coverable: set, NoPrompt: noPrompt})
	return ok, res.Logged
}

// Window check limits: the whole round trip (rpc.ContextTimeout) and the
// dial within it.
const (
	windowCheckTimeout = rpc.ContextTimeout
	windowDialTimeout  = 100 * time.Millisecond
)

// windowCheck is the guard.window.check call (a variable for tests).
var windowCheck = callWindowCheck

func callWindowCheck(getenv func(string) string, p rpc.GuardWindowCheckParams) (rpc.GuardWindowCheckResult, error) {
	var res rpc.GuardWindowCheckResult
	pp, err := paths.Resolve(getenv)
	if err != nil {
		return res, err
	}
	deadline := time.Now().Add(windowCheckTimeout)
	c, err := rpc.Dial(pp.CtlSocket, min(windowDialTimeout, time.Until(deadline)))
	if err != nil {
		return res, err
	}
	defer c.Close()
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	err = c.Call(ctx, rpc.MethodGuardWindowCheck, p, &res)
	return res, err
}

// guardAskEvent is the GuardAsk spool event of an attended ask: who asked
// (session, pane, claude, subagent, permission mode) and AskSummary.
func guardAskEvent(pl guardPayload, d remote.Decision, subject string, getenv func(string) string, now time.Time) Event {
	ev := Event{
		Event:     GuardAsk,
		TS:        now.UnixNano(),
		SID:       getenv(EnvSID),
		Pane:      getenv(EnvPane),
		ClaudePID: claudePID(os.Getppid(), getenv),
		SessionID: pl.SessionID,
		ToolName:  pl.ToolName,
		AgentID:   pl.AgentID,
		AgentType: pl.AgentType,
		Message:   remote.AskSummary(d, subject),
	}
	if pl.PermissionMode != nil {
		ev.PermissionMode = *pl.PermissionMode
	}
	return ev.Clip()
}

// guardLogBudget bounds how long the guard waits for its ask to reach the
// spool: the decision is already printed, and a hung file system must not
// hold claude's tool call.
const guardLogBudget = 50 * time.Millisecond

// logGuardAsk appends ev to the hook spool (the daemon drains it on its
// tick and records a guard-ask event), waiting at most guardLogBudget. It
// never contacts the daemon. The spool is the one getenv's paths name. A
// variable for tests.
var logGuardAsk = func(getenv func(string) string, ev Event) {
	p, err := paths.Resolve(getenv)
	if err != nil {
		return
	}
	spoolGuardAsk(p.SpoolFile, ev, guardLogBudget)
}

// spoolGuardAsk appends ev to the spool at path in a goroutine and waits
// for it at most budget.
func spoolGuardAsk(path string, ev Event, budget time.Duration) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() { _ = recover() }()
		_ = AppendSpool(path, ev)
	}()
	t := time.NewTimer(budget)
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
	}
}

// guardInputsFor loads what the guard checks against (a variable for
// tests).
var guardInputsFor = safeGuardInputs

// guardCheck is the check runGuard runs (a variable for tests).
var guardCheck = remote.CheckWith

// fileGuardCheck is the file-tool check runGuard runs (a variable for
// tests).
var fileGuardCheck = remote.CheckFileWrite

// guardTimeout is how long runGuard waits for the check: well inside the
// hook's 5 s timeout (plugin hooks.json), process start included.
var guardTimeout = 3 * time.Second

// guardNotChecked is the decision when the check did not produce one, why
// saying what happened to it: ask (deny unattended), since the command (or
// file change) was not checked.
func guardNotChecked(unattended bool, why string) remote.Decision {
	d := remote.Decision{Action: remote.ActionAsk, Pattern: "guard timeout",
		Reason: "adhoc guard: the check of this command " + why + ", so it was not checked; confirm it yourself."}
	if unattended {
		d.Action = remote.ActionDeny
		d.Reason = "adhoc guard: unattended session, so not run: the check of this command " + why + ". Run it from an interactive session to confirm it."
	}
	return d
}

// guardInputs are what the guard checks against: the inventory, the
// [guard] config and the files the guard reads (protected from writes).
type guardInputs struct {
	hosts     []remote.Host
	guard     config.Guard
	protected *remote.ProtectedFiles
}

// safeGuardInputs is loadGuardInputs that survives a panic (a bug in
// TOML or cache parsing): the guard then runs with no inventory and the
// built-in rules instead of the hook dying silently; the guard's input
// files stay protected.
func safeGuardInputs(p paths.Paths, getenv func(string) string, now time.Time) (in guardInputs) {
	defer func() {
		if recover() != nil {
			in = guardInputs{protected: remote.ProtectedFor(p, getenv, "", "", nil, nil)}
		}
	}()
	return loadGuardInputs(p, getenv, now)
}

// WriteGuardDecision prints the PreToolUse hook output for d and a newline:
// {"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":
// "ask"|"deny","permissionDecisionReason":...}}. It prints nothing for any
// other action (allow).
func WriteGuardDecision(w io.Writer, d remote.Decision) {
	if d.Action != remote.ActionAsk && d.Action != remote.ActionDeny {
		return
	}
	reason := d.Reason
	if reason == "" {
		reason = "adhoc guard: " + d.Pattern
	}
	b, err := json.Marshal(guardDecisionOutput{guardSpecific{
		HookEventName:            PreToolUse,
		PermissionDecision:       d.Action,
		PermissionDecisionReason: reason,
	}})
	if err != nil {
		return
	}
	_, _ = w.Write(append(b, '\n'))
}

// guardCacheTTL bounds how long the hosts cache counts as fresh when its
// source files look unchanged.
const guardCacheTTL = time.Minute

// loadGuardInputs returns the inventory, [guard] config and protected
// files for the guard.
//
// The inventory comes from <StateDir>/hosts-cache.json (written by the
// daemon, remote.WriteInventoryCache) while it is fresh: written less than
// guardCacheTTL ago and after the last change of every source file (the
// ssh config, the files it Includes, hosts.toml) and of the directories
// its Include patterns look in. Otherwise it is loaded from those files.
// When that load fails (a malformed hosts.toml) the stale cache is used,
// since an empty inventory would forget which hosts are critical; with no
// cache either, the guard runs with no hosts (dangerous patterns still
// apply to every remote target).
//
// The guard never writes the cache itself: a write waits for the disk
// (an fsync, a journal commit), for seconds on a busy one, and a process
// cannot even exit meanwhile. The check then timed out on harmless
// commands, and past the hook's own timeout Claude Code drops the
// decision and runs the command.
//
// The protected files are config.toml, the inventory's sources (from the
// cache, so the ssh config is not parsed per command; a cache written
// before v0.10 has none, and then the ssh config is parsed for its
// Includes), the hosts cache and the plugin directory.
//
// The [guard] section is read from the config file on every run (one
// small TOML file); a missing or malformed file gives the built-in rules.
func loadGuardInputs(p paths.Paths, getenv func(string) string, now time.Time) guardInputs {
	var in guardInputs
	if cfg, err := config.Load(p.ConfigFile); err == nil {
		in.guard = cfg.Guard
		remote.ConfigureVendors(cfg.Remote.Vendors)
	}

	cache, cerr := remote.ReadHostsCache(remote.HostsCacheFile(p.StateDir))
	haveCache := cerr == nil
	sshConfig, hostsTOML, err := remote.InventoryPaths(p, getenv)
	if err != nil {
		in.protected = remote.ProtectedFor(p, getenv, "", "", cache.Sources, cache.Globs)
		if haveCache {
			in.hosts = cache.Hosts
		}
		return in
	}
	protect := func(sources, globs []string) *remote.ProtectedFiles {
		if sources == nil {
			set, _ := remote.GuardInputFiles(p, getenv)
			return set
		}
		return remote.ProtectedFor(p, getenv, sshConfig, hostsTOML, sources, globs)
	}
	if haveCache && cacheFresh(cache.Written, now, cacheSources(sshConfig, hostsTOML, cache)...) {
		in.hosts, in.protected = cache.Hosts, protect(cache.Sources, cache.Globs)
		return in
	}
	inv, err := remote.Load(sshConfig, hostsTOML)
	if err != nil {
		in.protected = protect(nil, nil)
		if haveCache {
			in.hosts = cache.Hosts
		}
		return in
	}
	in.hosts, in.protected = inv.Hosts, protect(inv.Files, inv.Globs)
	return in
}

// maxCacheSources bounds how many source files cacheFresh stats (an ssh
// config can Include a large directory); past it the cache counts as
// stale and the files are read.
const maxCacheSources = 64

// cacheSources are the files and directories whose change makes the cache
// stale: the top-level sources, every cached source file, and the
// directory of every Include pattern (a new matching file changes it).
func cacheSources(sshConfig, hostsTOML string, c remote.HostsCache) []string {
	out := []string{sshConfig, hostsTOML}
	out = append(out, c.Sources...)
	for _, g := range c.Globs {
		out = append(out, filepath.Dir(g))
	}
	return out
}

// cacheFresh reports whether a cache written at written can be used at
// now: younger than guardCacheTTL (and not from the future) and newer than
// every existing source file.
func cacheFresh(written, now time.Time, sources ...string) bool {
	age := now.Sub(written)
	if age < -time.Second || age >= guardCacheTTL || len(sources) > maxCacheSources {
		return false
	}
	for _, f := range sources {
		if f == "" {
			continue
		}
		if fi, err := os.Stat(f); err == nil && !fi.ModTime().Before(written) {
			return false
		}
	}
	return true
}
