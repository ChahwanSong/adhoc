// Package config loads adhoc's user configuration (config.toml, spec §6.10)
// on top of built-in defaults.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// MinSidebarWidth is the smallest accepted ui.sidebar_width; smaller values
// are clamped to it.
const MinSidebarWidth = 20

// DefaultResumePrompt is sent as the positional prompt when an interrupted
// session is resumed after a restart (spec §6.7; the wording is the v0.3
// plan's Global Constraint, which also asks to verify that the interrupted
// step actually completed).
const DefaultResumePrompt = "시스템 재시작으로 이전 프로세스가 중단되었습니다. 중단 직전에 하던 작업과 git status, " +
	"중간 산출물을 확인하고, 중단된 단계가 실제로 완료됐는지 검증한 뒤 이어서 진행하세요. 이미 완료된 단계는 반복하지 마세요."

// Restore policies (claude.restore, spec §6.7): what the daemon does with
// sessions that lost their process (reboot, WSL shutdown, tmux server death).
const (
	// RestoreActive relaunches interrupted sessions at once (with the resume
	// prompt) and suspends the rest until they are first shown.
	RestoreActive = "active"
	// RestoreAll relaunches every session, staggered.
	RestoreAll = "all"
	// RestoreNone suspends every session; nothing starts until shown.
	RestoreNone = "none"
)

// DefaultMaxSubagents is the CLAUDE_CODE_MAX_CONCURRENT_SUBAGENTS value a
// session gets when its profile leaves max_subagents unset (spec §6.6(a)).
const DefaultMaxSubagents = 10

// DefaultMaxParallel is orchestration.max_parallel's default: the most
// Agent calls the orchestration protocol asks claude to launch at once.
const DefaultMaxParallel = 6

// Config is the full adhoc configuration.
type Config struct {
	Claude        ClaudeConfig        `toml:"claude"`
	Profiles      map[string]Profile  `toml:"profiles"`
	UI            UIConfig            `toml:"ui"`
	Notify        NotifyConfig        `toml:"notify"`
	Env           EnvConfig           `toml:"env"`
	Orchestration OrchestrationConfig `toml:"orchestration"`
	Git           GitConfig           `toml:"git"`
	Guard         Guard               `toml:"guard"`
	Remote        Remote              `toml:"remote"`
	// Roles are the flow engine's per-role permission profiles
	// ([roles.<role>], spec §6.6(b) builder-check Q2), keyed by the bare
	// role name ("implementer"). Default() fills every built-in role; a
	// file table is merged onto the default of the same name.
	Roles map[string]Role `toml:"roles"`
	Flow  FlowConfig      `toml:"flow"`
	// Reports configures the Reports tab and the local report server
	// (v0.9).
	Reports ReportsConfig `toml:"reports"`
	// Limits are soft resource limits (v0.9).
	Limits LimitsConfig `toml:"limits"`
	// Worktree says where session and flow worktrees go (v0.10).
	Worktree WorktreeConfig `toml:"worktree"`
	// Keys overrides global key bindings: action name (lower case, e.g.
	// "next", "palette", "jump1") -> tmux key names separated by spaces
	// ("M-l", "M-/ M-?"; "" or "none" unbinds). In the file a value may
	// also be an array of key names. tmux.Bindings validates the entries
	// (unknown actions, reserved or malformed keys are reported, never
	// fatal); nil means all defaults.
	Keys map[string]string `toml:"keys"`

	// Warnings lists problems in the file that were skipped instead of
	// failing the load (e.g. a [keys] value of the wrong type).
	Warnings []string `toml:"-"`
	// Deprecated lists old setting names the file uses that still work
	// (e.g. flow.max_par); doctor's config check suggests the new names.
	// Unlike Warnings, the launcher does not print them.
	Deprecated []string `toml:"-"`
}

// Profile is a named set of claude launch options. Empty strings mean "omit
// the flag" so the user's own Claude settings apply.
type Profile struct {
	Model          string `toml:"model"`
	PermissionMode string `toml:"permission_mode"`
	// MCP is "inherit" (or ""), "none" (--strict-mcp-config) or a path to an
	// MCP JSON file (--mcp-config <path> --strict-mcp-config).
	MCP string `toml:"mcp"`
	// Orchestrate is the default of a new session's orchestrate flag (v0.5:
	// while it is on, the UserPromptSubmit hook injects the orchestration
	// protocol; M-a toggles it per session).
	Orchestrate bool `toml:"orchestrate"`
	// MaxSubagents sets CLAUDE_CODE_MAX_CONCURRENT_SUBAGENTS for the
	// session's claude; see SubagentLimit.
	MaxSubagents int      `toml:"max_subagents"`
	ExtraArgs    []string `toml:"extra_args"`
}

// SubagentLimit is the CLAUDE_CODE_MAX_CONCURRENT_SUBAGENTS value the
// profile asks for: MaxSubagents when positive, DefaultMaxSubagents when
// it is 0 (unset), and -1 (leave the variable unset, i.e. claude's own
// default) when it is negative.
func (p Profile) SubagentLimit() int {
	switch {
	case p.MaxSubagents > 0:
		return p.MaxSubagents
	case p.MaxSubagents < 0:
		return -1
	}
	return DefaultMaxSubagents
}

// Role is a flow worker's permission profile: the --permission-mode it
// runs with, the --allowedTools rules it gets and the --disallowedTools
// rules that hold whatever the mode (spec §6.6(b) Q2). The PreToolUse
// guard hook's deny rules apply on top in every mode.
type Role struct {
	// Mode is the claude permission mode ("default", "acceptEdits",
	// "dontAsk", "plan", "bypassPermissions"); "" means "default".
	Mode string `toml:"mode"`
	// Allow are permission rules passed as --allowedTools, e.g.
	// "Bash(go test *)".
	Allow []string `toml:"allow"`
	// Deny are permission rules passed as --disallowedTools: a denied
	// tool is unavailable to the worker even with --yolo
	// (bypassPermissions) or an allow rule from the project's or the
	// user's settings.
	Deny []string `toml:"deny"`
}

// Permission modes.
const (
	ModeDefault     = "default"
	ModePlan        = "plan"
	ModeAcceptEdits = "acceptEdits"
	ModeDontAsk     = "dontAsk"
	ModeBypass      = "bypassPermissions"
)

// ValidMode reports whether m is a claude permission mode.
func ValidMode(m string) bool {
	switch m {
	case ModeDefault, ModePlan, ModeAcceptEdits, ModeDontAsk, ModeBypass:
		return true
	}
	return false
}

// DefaultRoleAllow is the allow list of the default editing roles
// (implementer, tester, reporter, git-steward). The test and build
// commands run the repository's own code (a Makefile, a test file, a
// package.json script the worker may have edited); the guard hook denies
// their options that run another program (go test -exec, go build
// -toolexec). The git rules match the plain read-only forms only: `git
// diff*` would also match git difftool and git diff --output=<file>.
var DefaultRoleAllow = []string{
	"Bash(go test *)", "Bash(go build *)", "Bash(make *)", "Bash(npm test *)",
	"Bash(pytest *)", "Bash(git status)", "Bash(git status *)", "Bash(git diff)", "Bash(git diff *)",
}

// ReadOnlyAllow and ReadOnlyDeny make the profile of the default
// read-only roles: the file reading tools run without asking, editing
// tools and the shell are not available at all. (Permission mode "plan"
// is not used: in -p it neither blocks Bash nor keeps --model, and it
// writes plan files under ~/.claude/plans.)
var (
	ReadOnlyAllow = []string{"Read", "Grep", "Glob"}
	ReadOnlyDeny  = []string{"Edit", "Write", "NotebookEdit", "Bash"}
)

// DefaultRoles returns the built-in role profiles (plan v0.8 Global
// Constraints, with spec §6.6(b) Q2): planner, explorer, reviewer and
// researcher are read-only (mode default, ReadOnlyAllow, ReadOnlyDeny);
// remote-ops is read-only too but may ask for shell commands (its tasks
// are skipped unless a flow allows remote work, and the guard hook denies
// remote commands in flows); implementer, tester, reporter and
// git-steward get acceptEdits plus DefaultRoleAllow. Each call returns a
// fresh map and fresh slices.
func DefaultRoles() map[string]Role {
	roles := map[string]Role{}
	for _, r := range []string{"planner", "explorer", "reviewer", "researcher"} {
		roles[r] = Role{Mode: ModeDefault, Allow: clone(ReadOnlyAllow), Deny: clone(ReadOnlyDeny)}
	}
	roles["remote-ops"] = Role{Mode: ModeDefault, Allow: clone(ReadOnlyAllow), Deny: []string{"Edit", "Write", "NotebookEdit"}}
	for _, r := range []string{"implementer", "tester", "reporter", "git-steward"} {
		roles[r] = Role{Mode: ModeAcceptEdits, Allow: clone(DefaultRoleAllow)}
	}
	return roles
}

func clone(s []string) []string { return append([]string(nil), s...) }

// CheckRule reports why a permission rule cannot be passed to claude as
// one --allowedTools/--disallowedTools argument: empty, a control
// character, or a leading '-' (claude would read it as an option).
func CheckRule(r string) error {
	if strings.TrimSpace(r) == "" {
		return errors.New("empty permission rule")
	}
	if strings.ContainsFunc(r, func(c rune) bool { return c < 0x20 || c == 0x7f || (c >= 0x80 && c < 0xa0) }) {
		return fmt.Errorf("permission rule %q contains control characters", r)
	}
	if strings.HasPrefix(strings.TrimSpace(r), "-") {
		return fmt.Errorf("permission rule %q starts with '-'", r)
	}
	return nil
}

// DefaultFlowMaxWorkers is flow.max_workers' default: the most claude
// processes one flow runs at once.
const DefaultFlowMaxWorkers = 4

// FlowConfig configures the flow engine (v0.8).
type FlowConfig struct {
	// MaxWorkers is the most claude processes one flow runs at once
	// (planner, task workers, reviewers, resolver, reporter; every flow
	// together is also capped at CPUs/2). `adhoc flow new --max-workers`
	// overrides it; Load turns <= 0 into DefaultFlowMaxWorkers.
	MaxWorkers int `toml:"max_workers"`
	// MaxParOld is max_par, the name of max_workers before v0.10.4: Load
	// copies it into MaxWorkers when max_workers is not set (max_workers
	// wins when both are, with a warning) and then clears it.
	MaxParOld int `toml:"max_par"`
	// Model is the default --model of the planner and the workers ("" =
	// claude's own default).
	Model string `toml:"model"`
	// MCP is the MCP servers flow workers get: "none" (the default:
	// --strict-mcp-config, no MCP server), "inherit" (the user's and the
	// project's MCP configuration) or the path of an MCP JSON file
	// (--mcp-config <path> --strict-mcp-config).
	MCP string `toml:"mcp"`
	// Verify is a shell command (e.g. "go test ./...") the runner runs in
	// the flow worktree after each integrate: its result goes to the
	// reviewers and the summary, and a flow whose last check failed ends
	// failed. "" = none.
	Verify string `toml:"verify"`
	// BudgetUSD and BudgetTokens are the default budget of a new flow
	// (`adhoc flow new --budget-usd/--budget-tokens` override them; 0 =
	// none): once its claude calls reached either, no new worker starts
	// and the flow ends budget_exhausted.
	BudgetUSD    float64 `toml:"budget_usd"`
	BudgetTokens int64   `toml:"budget_tokens"`
	// WorkerBudgetUSD, when > 0, is every worker's --max-budget-usd (a
	// soft cap claude checks after each turn).
	WorkerBudgetUSD float64 `toml:"worker_budget_usd"`
	// WorkerTimeout bounds one worker run's wall-clock time and
	// StallTimeout how long it may print nothing (0 = no limit); a worker
	// past either is stopped and its session resumed up to StallRetries
	// times before its task fails. PlannerTimeout bounds the planner call.
	// TOML strings such as "60m" or "90s".
	WorkerTimeout  time.Duration `toml:"worker_timeout"`
	StallTimeout   time.Duration `toml:"stall_timeout"`
	StallRetries   int           `toml:"stall_retries"`
	PlannerTimeout time.Duration `toml:"planner_timeout"`
}

// Defaults of the flow liveness settings.
const (
	DefaultFlowWorkerTimeout = 60 * time.Minute
	// DefaultFlowStallTimeout is above the longest silent tool call claude
	// allows (a 10-minute Bash timeout), so a long build or test run is not
	// taken for a stall.
	DefaultFlowStallTimeout   = 15 * time.Minute
	DefaultFlowStallRetries   = 2
	DefaultFlowPlannerTimeout = 10 * time.Minute
	// MaxFlowStallRetries caps flow.stall_retries.
	MaxFlowStallRetries = 5
	// MinFlowTimeout is the shortest liveness limit Load accepts (other
	// than 0): anything shorter is a mistake, often a bare TOML integer,
	// which is nanoseconds.
	MinFlowTimeout = 30 * time.Second
)

// Flow MCP settings (FlowConfig.MCP).
const (
	FlowMCPNone    = "none"
	FlowMCPInherit = "inherit"
)

// DefaultReportsPort is reports.port's default: the local report server
// binds 127.0.0.1 on it, or the next free port.
const DefaultReportsPort = 7337

// ReportsConfig configures the Reports tab (v0.9, spec §6.13).
type ReportsConfig struct {
	// Dirs are the directories scanned for HTML reports ("~/" allowed;
	// relative entries are ignored). Empty means ~/reports. The reports/
	// directory of every session's cwd and the HTML files sessions write
	// (Write/Edit) are always listed too.
	Dirs []string `toml:"dirs"`
	// Port is the local report server's preferred port on 127.0.0.1 (the
	// next free one is used when it is busy; 0 = any free port).
	Port int `toml:"port"`
}

// DefaultMaxSessionsWarn is limits.max_sessions_warn's default: the scale
// adhoc is measured at (spec §2: 20 sessions, TestPerf20Sessions).
const DefaultMaxSessionsWarn = 20

// LimitsConfig holds soft resource limits; nothing is ever refused.
type LimitsConfig struct {
	// MaxSessionsWarn: creating a session beyond this many live (not
	// archived) sessions shows a warning, and `adhoc doctor`'s memory
	// check warns. 0 turns the warning off.
	MaxSessionsWarn int `toml:"max_sessions_warn"`
	// SuspendIdleAfter (v0.10): the daemon suspends a session that has
	// been idle (or done) this long and is not on screen: its claude
	// process stops to free memory, and showing the session resumes it
	// (claude --resume, no prompt). 0 (the default) turns it off; values
	// below MinSuspendIdleAfter are raised to it. Read when the daemon
	// starts (adhoc restart-daemon applies a change).
	SuspendIdleAfter time.Duration `toml:"suspend_idle_after"`
}

// MinSuspendIdleAfter is the shortest limits.suspend_idle_after: the
// daemon checks for idle sessions about once a minute.
const MinSuspendIdleAfter = time.Minute

// OrchestrationConfig configures the in-session orchestration protocol
// (spec §6.6(a)).
type OrchestrationConfig struct {
	// ProtocolFile replaces the built-in protocol text with the file's
	// content ({{max_parallel}} and {{roles}} are substituted). "~/" is the
	// home directory and a relative path is relative to config.toml's
	// directory; Load makes it absolute. "" = the built-in text.
	ProtocolFile string `toml:"protocol_file"`
	// MaxParallel is the most Agent calls the protocol allows in one
	// message ({{max_parallel}}); Load turns <= 0 into DefaultMaxParallel.
	MaxParallel int `toml:"max_parallel"`
}

// GitConfig configures the git popup (v0.6, spec §6.11).
type GitConfig struct {
	// Remote is the push remote used when git's own configuration names
	// none for the branch (branch.<b>.pushRemote, remote.pushDefault and
	// branch.<b>.remote come first). "" = the only remote, else origin.
	Remote string `toml:"remote"`
	// Remotes overrides Remote per repository: work tree path ("~/"
	// allowed) -> remote. The longest path containing the session's work
	// tree wins. A repository's entry covers its worktrees in either
	// layout (under <repo>/.adhoc/worktrees or the [worktree] root): they
	// are matched through their main worktree as well.
	Remotes map[string]string `toml:"remotes"`
}

// WorktreeRootRepo is the [worktree] root value that keeps worktrees
// inside the repository (v0.6 layout, <repo>/.adhoc/worktrees/<slug>);
// it equals gitx.LayoutRepo.
const WorktreeRootRepo = "repo"

// WorktreeConfig says where session and flow worktrees go (v0.10).
type WorktreeConfig struct {
	// Root is the directory holding <repo>-<hash>/<slug> worktrees.
	// "" = the default, <data dir>/worktrees (~/.local/share/adhoc/
	// worktrees); WorktreeRootRepo = inside the repository. Load
	// expands "~/", cleans absolute paths and turns anything else into
	// "" with a warning.
	Root string `toml:"root"`
}

// normalize applies WorktreeConfig.Root's rules (see there).
func (w *WorktreeConfig) normalize() (warnings []string) {
	r := strings.TrimSpace(w.Root)
	switch {
	case r == "":
		w.Root = ""
	case strings.EqualFold(r, WorktreeRootRepo):
		w.Root = WorktreeRootRepo
	case r == "~" || strings.HasPrefix(r, "~/"):
		w.Root = resolvePath(r, "/")
		if !filepath.IsAbs(w.Root) {
			warnings = append(warnings, fmt.Sprintf("worktree.root %q: no home directory to expand ~ in; using the default", r))
			w.Root = ""
		}
	case filepath.IsAbs(r):
		w.Root = filepath.Clean(r)
	default:
		warnings = append(warnings, fmt.Sprintf("worktree.root %q is not absolute; using the default", r))
		w.Root = ""
	}
	return warnings
}

// RemoteFor is the configured push remote for the work tree at repo
// ("" = none configured).
func (g GitConfig) RemoteFor(repo string) string { return g.RemoteForAny(repo) }

// RemoteForAny is RemoteFor for a work tree known under several paths:
// the longest [git] remotes entry containing any of them wins. A
// worktree outside its repository (v0.10 [worktree] root) passes its own
// top and its main worktree, so the repository's entry covers it.
func (g GitConfig) RemoteForAny(repos ...string) string {
	best, bestLen := g.Remote, -1
	for _, repo := range repos {
		if repo == "" {
			continue
		}
		repo = filepath.Clean(repo)
		for dir, remote := range g.Remotes {
			dir = resolvePath(dir, "/")
			if (repo == dir || strings.HasPrefix(repo, dir+"/") || dir == "/") && len(dir) > bestLen {
				best, bestLen = remote, len(dir)
			}
		}
	}
	return strings.TrimSpace(best)
}

// ClaudeConfig configures how claude is launched.
type ClaudeConfig struct {
	Binary                string  `toml:"binary"`
	DefaultProfile        string  `toml:"default_profile"`
	ResumePrompt          string  `toml:"resume_prompt"`
	StaggerRestoreSeconds float64 `toml:"stagger_restore_seconds"`
	// Restore is the restore policy: RestoreActive (default), RestoreAll
	// or RestoreNone. Unknown values fall back to RestoreActive.
	Restore string `toml:"restore"`
}

// UIConfig configures the sidebar and tmux theme.
type UIConfig struct {
	Theme        string `toml:"theme"`
	Icons        string `toml:"icons"` // "unicode" | "ascii"
	SidebarWidth int    `toml:"sidebar_width"`
	// GroupByStatus starts the sidebar in its group-by-status view (the
	// sidebar's 'o' key toggles it); the default is the stable order.
	GroupByStatus bool `toml:"group_by_status"`
}

// NotifyConfig toggles notification channels.
type NotifyConfig struct {
	Bell         bool `toml:"bell"`
	OSC777       bool `toml:"osc777"`
	WindowsToast bool `toml:"windows_toast"`
}

// EnvConfig extends the tmux server environment allowlist. Entries are
// exact variable names or prefixes ending in "*".
type EnvConfig struct {
	Passthrough []string `toml:"passthrough"`
}

// Default returns the built-in configuration. Each call returns a fresh
// Profiles map.
func Default() Config {
	return Config{
		Claude: ClaudeConfig{
			Binary:                "claude",
			DefaultProfile:        "default",
			ResumePrompt:          DefaultResumePrompt,
			StaggerRestoreSeconds: 2,
			Restore:               RestoreActive,
		},
		Profiles: map[string]Profile{
			"default":      {MCP: "inherit"},
			"orchestrator": {MCP: "inherit", Orchestrate: true},
		},
		UI:            UIConfig{Theme: "tokyonight", Icons: "unicode", SidebarWidth: 34},
		Notify:        NotifyConfig{Bell: true},
		Orchestration: OrchestrationConfig{MaxParallel: DefaultMaxParallel},
		Roles:         DefaultRoles(),
		Flow: FlowConfig{MaxWorkers: DefaultFlowMaxWorkers, MCP: FlowMCPNone, WorkerTimeout: DefaultFlowWorkerTimeout,
			StallTimeout: DefaultFlowStallTimeout, StallRetries: DefaultFlowStallRetries, PlannerTimeout: DefaultFlowPlannerTimeout},
		Reports: ReportsConfig{Port: DefaultReportsPort},
		Limits:  LimitsConfig{MaxSessionsWarn: DefaultMaxSessionsWarn},
	}
}

// fileConfig mirrors Config but defers profile decoding so a file profile is
// merged onto the built-in profile of the same name instead of replacing it.
type fileConfig struct {
	Claude        ClaudeConfig              `toml:"claude"`
	Profiles      map[string]toml.Primitive `toml:"profiles"`
	UI            UIConfig                  `toml:"ui"`
	Notify        NotifyConfig              `toml:"notify"`
	Env           EnvConfig                 `toml:"env"`
	Orchestration OrchestrationConfig       `toml:"orchestration"`
	Git           GitConfig                 `toml:"git"`
	Guard         Guard                     `toml:"guard"`
	Remote        Remote                    `toml:"remote"`
	Roles         map[string]toml.Primitive `toml:"roles"`
	Flow          FlowConfig                `toml:"flow"`
	Reports       ReportsConfig             `toml:"reports"`
	Limits        LimitsConfig              `toml:"limits"`
	Worktree      WorktreeConfig            `toml:"worktree"`
	Keys          map[string]any            `toml:"keys"`
}

// SetsFlowBudget reports whether the config file at path sets a [flow]
// budget key (budget_usd, budget_tokens, worker_budget_usd), or might: a
// file that is no valid TOML counts too. A caller that falls back to the
// defaults because Load failed checks it before creating a flow, which
// would otherwise get no ceiling at all.
func SetsFlowBudget(path string) bool {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false
	}
	if err != nil {
		return true
	}
	var raw map[string]any
	if _, err := toml.Decode(string(data), &raw); err != nil {
		return true
	}
	flow, _ := raw["flow"].(map[string]any)
	for _, k := range []string{"budget_usd", "budget_tokens", "worker_budget_usd"} {
		if _, ok := flow[k]; ok {
			return true
		}
	}
	return false
}

// Load reads the TOML file at path over Default(). A missing file yields
// Default() and a nil error. Out-of-range values are normalized rather than
// rejected; malformed TOML is an error.
func Load(path string) (Config, error) {
	cfg := Default()
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return cfg, fmt.Errorf("config: %w", err)
	}

	fc := fileConfig{Claude: cfg.Claude, UI: cfg.UI, Notify: cfg.Notify, Env: cfg.Env, Orchestration: cfg.Orchestration, Flow: cfg.Flow,
		Reports: cfg.Reports, Limits: cfg.Limits}
	md, err := toml.Decode(string(data), &fc)
	if err != nil {
		return Default(), fmt.Errorf("config %s: %w", path, err)
	}
	cfg.Claude, cfg.UI, cfg.Notify, cfg.Env = fc.Claude, fc.UI, fc.Notify, fc.Env
	cfg.Orchestration = fc.Orchestration
	cfg.Git = fc.Git
	cfg.Guard = fc.Guard
	cfg.Remote = fc.Remote
	cfg.Orchestration.ProtocolFile = resolvePath(cfg.Orchestration.ProtocolFile, filepath.Dir(path))
	for name, prim := range fc.Profiles {
		p := cfg.Profiles[name]
		if err := md.PrimitiveDecode(prim, &p); err != nil {
			return Default(), fmt.Errorf("config %s: profile %q: %w", path, name, err)
		}
		cfg.Profiles[name] = p
	}
	cfg.Flow = fc.Flow
	var flowWarn []string
	if md.IsDefined("flow", "max_par") {
		switch {
		case md.IsDefined("flow", "max_workers") && cfg.Flow.MaxParOld == cfg.Flow.MaxWorkers:
			// The same value under both names: nothing conflicts.
			cfg.Deprecated = append(cfg.Deprecated, "flow.max_par is the old name of flow.max_workers (both set to the same value); delete max_par")
		case md.IsDefined("flow", "max_workers"):
			flowWarn = append(flowWarn, fmt.Sprintf("flow.max_par = %d and flow.max_workers = %d are both set (max_par is the old name); using max_workers",
				cfg.Flow.MaxParOld, cfg.Flow.MaxWorkers))
		default:
			cfg.Flow.MaxWorkers = cfg.Flow.MaxParOld
			cfg.Deprecated = append(cfg.Deprecated, "flow.max_par is the old name of flow.max_workers (still read); rename it")
		}
	}
	cfg.Flow.MaxParOld = 0
	cfg.Reports = fc.Reports
	cfg.Limits = fc.Limits
	cfg.Worktree = fc.Worktree
	var mcpWarn []string
	if m := strings.TrimSpace(cfg.Flow.MCP); m != "" && m != FlowMCPNone && m != FlowMCPInherit {
		// Like protocol_file: relative to the config file's directory.
		cfg.Flow.MCP = resolvePath(m, filepath.Dir(path))
		if _, err := os.Stat(cfg.Flow.MCP); err != nil {
			mcpWarn = append(mcpWarn, fmt.Sprintf("flow.mcp: %v (every flow worker would fail to start)", err))
		}
	}
	for name, prim := range fc.Roles {
		key := strings.TrimPrefix(strings.TrimSpace(name), "adhoc:")
		r := cfg.Roles[key]
		var fr struct {
			Mode  *string   `toml:"mode"`
			Allow *[]string `toml:"allow"`
			Deny  *[]string `toml:"deny"`
		}
		if err := md.PrimitiveDecode(prim, &fr); err != nil {
			return Default(), fmt.Errorf("config %s: roles %q: %w", path, name, err)
		}
		if fr.Mode != nil {
			r.Mode = strings.TrimSpace(*fr.Mode)
		}
		if fr.Allow != nil {
			r.Allow = *fr.Allow
		}
		if fr.Deny != nil {
			r.Deny = *fr.Deny
		}
		cfg.Roles[key] = r
	}
	cfg.Keys, cfg.Warnings = decodeKeys(fc.Keys)
	cfg.Warnings = append(cfg.Warnings, cfg.Guard.normalize()...)
	cfg.Warnings = append(cfg.Warnings, cfg.Remote.normalize()...)
	cfg.Warnings = append(cfg.Warnings, cfg.normalize()...)
	cfg.Warnings = append(cfg.Warnings, mcpWarn...)
	cfg.Warnings = append(cfg.Warnings, flowWarn...)
	return cfg, nil
}

// decodeKeys converts the [keys] table: string values are kept (trimmed),
// arrays of strings are joined with spaces, and anything else is skipped
// with a warning so one bad entry does not discard the whole file. Action
// names are lower-cased and trimmed.
func decodeKeys(raw map[string]any) (map[string]string, []string) {
	if len(raw) == 0 {
		return nil, nil
	}
	keys := make(map[string]string, len(raw))
	var warnings []string
	names := make([]string, 0, len(raw))
	for name := range raw {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		action := strings.ToLower(strings.TrimSpace(name))
		switch v := raw[name].(type) {
		case string:
			keys[action] = strings.TrimSpace(v)
		case []any:
			parts := make([]string, 0, len(v))
			ok := true
			for _, e := range v {
				s, isStr := e.(string)
				ok = ok && isStr
				parts = append(parts, strings.TrimSpace(s))
			}
			if !ok {
				warnings = append(warnings, fmt.Sprintf("[keys] %s: array must hold key names (strings); entry ignored", name))
				continue
			}
			keys[action] = strings.Join(parts, " ")
		default:
			warnings = append(warnings, fmt.Sprintf("[keys] %s: want a key name such as \"M-l\", got %T; entry ignored", name, v))
		}
	}
	return keys, warnings
}

func (c *Config) normalize() (warnings []string) {
	d := Default()
	if c.Claude.Binary == "" {
		c.Claude.Binary = d.Claude.Binary
	}
	if c.Claude.DefaultProfile == "" {
		c.Claude.DefaultProfile = d.Claude.DefaultProfile
	}
	if c.Claude.StaggerRestoreSeconds < 0 {
		c.Claude.StaggerRestoreSeconds = 0
	}
	switch r := strings.ToLower(strings.TrimSpace(c.Claude.Restore)); r {
	case RestoreActive, RestoreAll, RestoreNone:
		c.Claude.Restore = r
	default:
		c.Claude.Restore = d.Claude.Restore
	}
	if c.UI.SidebarWidth < MinSidebarWidth {
		c.UI.SidebarWidth = MinSidebarWidth
	}
	c.UI.Theme = strings.ToLower(strings.TrimSpace(c.UI.Theme))
	if c.UI.Theme == "" {
		c.UI.Theme = d.UI.Theme
	}
	if c.UI.Icons != "unicode" && c.UI.Icons != "ascii" {
		c.UI.Icons = d.UI.Icons
	}
	if c.Orchestration.MaxParallel <= 0 {
		c.Orchestration.MaxParallel = d.Orchestration.MaxParallel
	}
	if c.Limits.MaxSessionsWarn < 0 {
		warnings = append(warnings, fmt.Sprintf("limits.max_sessions_warn %d is negative; using %d", c.Limits.MaxSessionsWarn, DefaultMaxSessionsWarn))
		c.Limits.MaxSessionsWarn = DefaultMaxSessionsWarn
	}
	switch v := c.Limits.SuspendIdleAfter; {
	case v < 0:
		warnings = append(warnings, fmt.Sprintf("limits.suspend_idle_after %s is negative; using 0 (off)", v))
		c.Limits.SuspendIdleAfter = 0
	case v > 0 && v < MinSuspendIdleAfter:
		warnings = append(warnings, fmt.Sprintf("limits.suspend_idle_after %s is shorter than 1m%s; using 1m", v, bareNumberHint(v, "30m")))
		c.Limits.SuspendIdleAfter = MinSuspendIdleAfter
	}
	if c.Reports.Port < 0 || c.Reports.Port > 65535 {
		warnings = append(warnings, fmt.Sprintf("reports.port %d is not a TCP port; using %d", c.Reports.Port, DefaultReportsPort))
		c.Reports.Port = DefaultReportsPort
	}
	if c.Flow.MaxWorkers <= 0 {
		c.Flow.MaxWorkers = d.Flow.MaxWorkers
	}
	c.Flow.Model = strings.TrimSpace(c.Flow.Model)
	if strings.HasPrefix(c.Flow.Model, "-") {
		warnings = append(warnings, fmt.Sprintf("flow.model %q starts with '-'; ignored", c.Flow.Model))
		c.Flow.Model = ""
	}
	warnings = append(warnings, c.Worktree.normalize()...)
	switch m := strings.TrimSpace(c.Flow.MCP); m {
	case "":
		c.Flow.MCP = d.Flow.MCP
	case FlowMCPNone, FlowMCPInherit:
		c.Flow.MCP = m
	default:
		c.Flow.MCP = resolvePath(m, "/")
	}
	c.Flow.Verify = strings.TrimSpace(c.Flow.Verify)
	for _, b := range []struct {
		key string
		v   *float64
	}{{"budget_usd", &c.Flow.BudgetUSD}, {"worker_budget_usd", &c.Flow.WorkerBudgetUSD}} {
		if *b.v < 0 || math.IsNaN(*b.v) || math.IsInf(*b.v, 0) {
			warnings = append(warnings, fmt.Sprintf("flow.%s %v is not a cost; ignored", b.key, *b.v))
			*b.v = 0
		}
	}
	if c.Flow.BudgetTokens < 0 {
		warnings = append(warnings, fmt.Sprintf("flow.budget_tokens %d is negative; ignored", c.Flow.BudgetTokens))
		c.Flow.BudgetTokens = 0
	}
	for _, t := range []struct {
		key string
		v   *time.Duration
		def time.Duration
	}{
		{"worker_timeout", &c.Flow.WorkerTimeout, d.Flow.WorkerTimeout},
		{"stall_timeout", &c.Flow.StallTimeout, d.Flow.StallTimeout},
		{"planner_timeout", &c.Flow.PlannerTimeout, d.Flow.PlannerTimeout},
	} {
		switch {
		case *t.v < 0:
			warnings = append(warnings, fmt.Sprintf("flow.%s %s is negative; using %s", t.key, *t.v, t.def))
			*t.v = t.def
		case *t.v > 0 && *t.v < MinFlowTimeout:
			warnings = append(warnings, fmt.Sprintf("flow.%s %s is shorter than %s%s; using %s",
				t.key, *t.v, MinFlowTimeout, bareNumberHint(*t.v, "10m"), t.def))
			*t.v = t.def
		}
	}
	switch r := c.Flow.StallRetries; {
	case r < 0:
		warnings = append(warnings, fmt.Sprintf("flow.stall_retries %d is negative; using %d", r, d.Flow.StallRetries))
		c.Flow.StallRetries = d.Flow.StallRetries
	case r > MaxFlowStallRetries:
		warnings = append(warnings, fmt.Sprintf("flow.stall_retries %d is more than %d; using %d", r, MaxFlowStallRetries, MaxFlowStallRetries))
		c.Flow.StallRetries = MaxFlowStallRetries
	}
	if c.Roles == nil {
		c.Roles = d.Roles
	}
	for name, r := range c.Roles {
		def, builtin := d.Roles[name]
		if r.Mode == "" {
			r.Mode = ModeDefault
		}
		if !ValidMode(r.Mode) {
			fallback := ModeDefault
			if builtin {
				fallback = def.Mode
			}
			warnings = append(warnings, fmt.Sprintf("roles.%s: unknown permission mode %q (want default, acceptEdits, dontAsk, plan or bypassPermissions); using %q",
				name, r.Mode, fallback))
			r.Mode = fallback
		}
		r.Allow = cleanRules(&warnings, "roles."+name+".allow", r.Allow)
		r.Deny = cleanRules(&warnings, "roles."+name+".deny", r.Deny)
		c.Roles[name] = r
	}
	return warnings
}

// cleanRules trims permission rules and drops empty and unusable ones
// (CheckRule), with a warning for the unusable ones.
func cleanRules(warnings *[]string, where string, rules []string) []string {
	var out []string
	for _, a := range rules {
		if a = strings.TrimSpace(a); a == "" {
			continue
		}
		if err := CheckRule(a); err != nil {
			*warnings = append(*warnings, fmt.Sprintf("%s: %v; ignored", where, err))
			continue
		}
		out = append(out, a)
	}
	return out
}

// resolvePath makes a configured file path absolute: "~" and "~/..." are
// under the home directory, a relative path is under dir (the config
// file's directory). "" stays "".
func resolvePath(p, dir string) string {
	p = strings.TrimSpace(p)
	switch {
	case p == "":
		return ""
	case p == "~" || strings.HasPrefix(p, "~/"):
		home, err := os.UserHomeDir()
		if err != nil {
			return p
		}
		return filepath.Join(home, p[1:])
	case filepath.IsAbs(p):
		return filepath.Clean(p)
	}
	if abs, err := filepath.Abs(filepath.Join(dir, p)); err == nil {
		return abs
	}
	return p
}

// Profile returns the named profile. An unknown (or empty) name falls back
// to claude.default_profile, then to the "default" profile, then to the zero
// Profile.
func (c Config) Profile(name string) Profile {
	if p, ok := c.Profiles[name]; ok {
		return p
	}
	if p, ok := c.Profiles[c.Claude.DefaultProfile]; ok {
		return p
	}
	return c.Profiles["default"]
}

// bareNumberHint is the " (a bare number is nanoseconds …)" note of a
// too-short duration warning, only for a value that looks like a bare TOML
// number (under a millisecond: 30 decodes as 30ns); a written duration
// such as "30s" gets no note.
func bareNumberHint(v time.Duration, example string) string {
	if v >= time.Millisecond {
		return ""
	}
	return fmt.Sprintf(" (a bare number is nanoseconds: write it like %q)", example)
}
