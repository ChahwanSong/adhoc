// Package config loads adhoc's user configuration (config.toml, spec §6.10)
// on top of built-in defaults.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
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

// Config is the full adhoc configuration.
type Config struct {
	Claude   ClaudeConfig       `toml:"claude"`
	Profiles map[string]Profile `toml:"profiles"`
	UI       UIConfig           `toml:"ui"`
	Notify   NotifyConfig       `toml:"notify"`
	Env      EnvConfig          `toml:"env"`
}

// Profile is a named set of claude launch options. Empty strings mean "omit
// the flag" so the user's own Claude settings apply.
type Profile struct {
	Model          string `toml:"model"`
	PermissionMode string `toml:"permission_mode"`
	// MCP is "inherit" (or ""), "none" (--strict-mcp-config) or a path to an
	// MCP JSON file (--mcp-config <path> --strict-mcp-config).
	MCP         string   `toml:"mcp"`
	Orchestrate bool     `toml:"orchestrate"`
	ExtraArgs   []string `toml:"extra_args"`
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
		UI:     UIConfig{Theme: "tokyonight", Icons: "unicode", SidebarWidth: 34},
		Notify: NotifyConfig{Bell: true},
	}
}

// fileConfig mirrors Config but defers profile decoding so a file profile is
// merged onto the built-in profile of the same name instead of replacing it.
type fileConfig struct {
	Claude   ClaudeConfig              `toml:"claude"`
	Profiles map[string]toml.Primitive `toml:"profiles"`
	UI       UIConfig                  `toml:"ui"`
	Notify   NotifyConfig              `toml:"notify"`
	Env      EnvConfig                 `toml:"env"`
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

	fc := fileConfig{Claude: cfg.Claude, UI: cfg.UI, Notify: cfg.Notify, Env: cfg.Env}
	md, err := toml.Decode(string(data), &fc)
	if err != nil {
		return Default(), fmt.Errorf("config %s: %w", path, err)
	}
	cfg.Claude, cfg.UI, cfg.Notify, cfg.Env = fc.Claude, fc.UI, fc.Notify, fc.Env
	for name, prim := range fc.Profiles {
		p := cfg.Profiles[name]
		if err := md.PrimitiveDecode(prim, &p); err != nil {
			return Default(), fmt.Errorf("config %s: profile %q: %w", path, name, err)
		}
		cfg.Profiles[name] = p
	}
	cfg.normalize()
	return cfg, nil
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
	if c.UI.Theme == "" {
		c.UI.Theme = d.UI.Theme
	}
	if c.UI.Icons != "unicode" && c.UI.Icons != "ascii" {
		c.UI.Icons = d.UI.Icons
	}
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
