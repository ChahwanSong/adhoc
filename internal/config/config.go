// Package config loads adhoc's user configuration (config.toml, spec §6.10)
// on top of built-in defaults.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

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
	// tree wins, so a repository's entry also covers its adhoc worktrees
	// (under <repo>/.adhoc/worktrees).
	Remotes map[string]string `toml:"remotes"`
}

// RemoteFor is the configured push remote for the work tree at repo
// ("" = none configured).
func (g GitConfig) RemoteFor(repo string) string {
	best, bestLen := g.Remote, -1
	repo = filepath.Clean(repo)
	for dir, remote := range g.Remotes {
		dir = resolvePath(dir, "/")
		if (repo == dir || strings.HasPrefix(repo, dir+"/") || dir == "/") && len(dir) > bestLen {
			best, bestLen = remote, len(dir)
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
	Keys          map[string]any            `toml:"keys"`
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

	fc := fileConfig{Claude: cfg.Claude, UI: cfg.UI, Notify: cfg.Notify, Env: cfg.Env, Orchestration: cfg.Orchestration}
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
	cfg.Keys, cfg.Warnings = decodeKeys(fc.Keys)
	cfg.Warnings = append(cfg.Warnings, cfg.Guard.normalize()...)
	cfg.Warnings = append(cfg.Warnings, cfg.Remote.normalize()...)
	cfg.normalize()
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

func (c *Config) normalize() {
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
