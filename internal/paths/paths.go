// Package paths resolves every filesystem location and name adhoc uses
// (spec §5.2), honouring the ADHOC_* environment overrides used for test
// isolation.
package paths

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Default names used when no override is present.
const (
	DefaultSocket    = "adhoc"
	DefaultClaudeBin = "claude"
)

// Paths holds resolved absolute paths. All fields are plain values so a
// Paths can be copied freely.
type Paths struct {
	// Home is the user's home directory ($HOME). It may be empty when every
	// location that would need it is overridden.
	Home string

	ConfigDir  string // ~/.config/adhoc or $ADHOC_HOME/config
	StateDir   string // ~/.local/state/adhoc or $ADHOC_HOME/state
	DataDir    string // ~/.local/share/adhoc or $ADHOC_HOME/data
	RuntimeDir string // $XDG_RUNTIME_DIR/adhoc, else <StateDir>/run; $ADHOC_HOME/run

	ConfigFile string // <ConfigDir>/config.toml, or $ADHOC_CONFIG
	DBFile     string // <StateDir>/adhoc.db
	LogDir     string // <StateDir>/logs
	SpoolFile  string // <StateDir>/spool.jsonl
	// FlowsDir holds one directory per flow (worker logs, report, runner
	// and journal locks); FlowSlotsDir the flock'ed worker slots shared
	// by every flow runner (v0.8).
	FlowsDir     string // <StateDir>/flows
	FlowSlotsDir string // <StateDir>/flow-slots
	CtlSocket    string // <RuntimeDir>/ctl.sock (daemon RPC socket)
	PluginDir    string // <DataDir>/plugin
	TmuxConf     string // <DataDir>/tmux.conf
	// WorktreesDir is the default [worktree] root (v0.10): session and
	// flow worktrees go to <WorktreesDir>/<repo key>/<slug>.
	WorktreesDir string // <DataDir>/worktrees

	// Socket is the tmux socket name passed to `tmux -L` ($ADHOC_SOCKET or "adhoc").
	Socket string

	// ClaudeBin is $ADHOC_CLAUDE or "claude". Use ClaudeBinary to combine it
	// with the configured claude.binary.
	ClaudeBin string

	// ClaudeHome is the directory claude keeps sessions/, projects/ etc. in:
	// $ADHOC_CLAUDE_HOME, else $CLAUDE_CONFIG_DIR, else ~/.claude.
	// ClaudeJSON is ~/.claude.json, or <ClaudeHome>/.claude.json when
	// ClaudeHome is overridden (claude's own CLAUDE_CONFIG_DIR layout).
	// adhoc only ever reads these.
	ClaudeHome string
	ClaudeJSON string

	claudeBinSet bool
}

// Resolve computes Paths from the environment accessor (normally os.Getenv).
// It fails when a needed directory cannot be determined or an override is
// not absolute.
func Resolve(getenv func(string) string) (Paths, error) {
	var p Paths
	p.Home = getenv("HOME")
	needHome := func(what string) (string, error) {
		if p.Home == "" {
			return "", fmt.Errorf("paths: HOME is not set (needed for %s)", what)
		}
		if !filepath.IsAbs(p.Home) {
			return "", fmt.Errorf("paths: HOME %q is not absolute", p.Home)
		}
		return p.Home, nil
	}

	if root := getenv("ADHOC_HOME"); root != "" {
		if !filepath.IsAbs(root) {
			return Paths{}, fmt.Errorf("paths: ADHOC_HOME %q is not absolute", root)
		}
		root = filepath.Clean(root)
		p.ConfigDir = filepath.Join(root, "config")
		p.StateDir = filepath.Join(root, "state")
		p.DataDir = filepath.Join(root, "data")
		p.RuntimeDir = filepath.Join(root, "run")
	} else {
		home, err := needHome("adhoc directories")
		if err != nil {
			return Paths{}, err
		}
		p.ConfigDir = filepath.Join(home, ".config", "adhoc")
		p.StateDir = filepath.Join(home, ".local", "state", "adhoc")
		p.DataDir = filepath.Join(home, ".local", "share", "adhoc")
		if xrd := getenv("XDG_RUNTIME_DIR"); xrd != "" && filepath.IsAbs(xrd) {
			p.RuntimeDir = filepath.Join(xrd, "adhoc")
		} else {
			p.RuntimeDir = filepath.Join(p.StateDir, "run")
		}
	}

	p.ConfigFile = filepath.Join(p.ConfigDir, "config.toml")
	if cf := getenv("ADHOC_CONFIG"); cf != "" {
		if !filepath.IsAbs(cf) {
			return Paths{}, fmt.Errorf("paths: ADHOC_CONFIG %q is not absolute", cf)
		}
		p.ConfigFile = filepath.Clean(cf)
	}
	p.DBFile = filepath.Join(p.StateDir, "adhoc.db")
	p.LogDir = filepath.Join(p.StateDir, "logs")
	p.SpoolFile = filepath.Join(p.StateDir, "spool.jsonl")
	p.FlowsDir = filepath.Join(p.StateDir, "flows")
	p.FlowSlotsDir = filepath.Join(p.StateDir, "flow-slots")
	p.CtlSocket = filepath.Join(p.RuntimeDir, "ctl.sock")
	p.PluginDir = filepath.Join(p.DataDir, "plugin")
	p.TmuxConf = filepath.Join(p.DataDir, "tmux.conf")
	p.WorktreesDir = filepath.Join(p.DataDir, "worktrees")

	p.Socket = DefaultSocket
	if s := getenv("ADHOC_SOCKET"); s != "" {
		p.Socket = s
	}
	p.ClaudeBin = DefaultClaudeBin
	if b := getenv("ADHOC_CLAUDE"); b != "" {
		p.ClaudeBin = b
		p.claudeBinSet = true
	}

	ch := getenv("ADHOC_CLAUDE_HOME")
	name := "ADHOC_CLAUDE_HOME"
	if ch == "" {
		ch, name = getenv("CLAUDE_CONFIG_DIR"), "CLAUDE_CONFIG_DIR"
	}
	if ch != "" {
		if !filepath.IsAbs(ch) {
			return Paths{}, fmt.Errorf("paths: %s %q is not absolute", name, ch)
		}
		p.ClaudeHome = filepath.Clean(ch)
		p.ClaudeJSON = filepath.Join(p.ClaudeHome, ".claude.json")
	} else {
		home, err := needHome("claude home")
		if err != nil {
			return Paths{}, err
		}
		p.ClaudeHome = filepath.Join(home, ".claude")
		p.ClaudeJSON = filepath.Join(home, ".claude.json")
	}
	return p, nil
}

// ClaudeBinary returns the claude executable to launch: $ADHOC_CLAUDE when
// set, else configured (config claude.binary) when non-empty, else "claude".
func (p Paths) ClaudeBinary(configured string) string {
	switch {
	case p.claudeBinSet:
		return p.ClaudeBin
	case configured != "":
		return configured
	default:
		return DefaultClaudeBin
	}
}

// Ensure creates adhoc's own directories. StateDir and RuntimeDir are
// forced to mode 0700 because they hold the database and control socket.
// It never creates anything under ClaudeHome.
func (p Paths) Ensure() error {
	if p.ConfigDir == "" || p.StateDir == "" || p.DataDir == "" || p.RuntimeDir == "" {
		return errors.New("paths: Ensure on unresolved Paths")
	}
	dirs := []struct {
		path    string
		private bool
	}{
		{p.ConfigDir, false},
		{p.StateDir, true},
		{p.DataDir, false},
		{p.RuntimeDir, true},
		{p.LogDir, false},
	}
	for _, d := range dirs {
		mode := os.FileMode(0o755)
		if d.private {
			mode = 0o700
		}
		if err := os.MkdirAll(d.path, mode); err != nil {
			return fmt.Errorf("paths: %w", err)
		}
		if d.private {
			// MkdirAll leaves an existing directory's mode untouched.
			if err := os.Chmod(d.path, 0o700); err != nil {
				return fmt.Errorf("paths: %w", err)
			}
		}
	}
	return nil
}
