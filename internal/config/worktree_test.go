package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestLoadWorktreeRoot: [worktree] root keeps "" (the default) and
// "repo" (any case), expands "~/", cleans absolute paths, and turns a
// relative path into the default with a warning.
func TestLoadWorktreeRoot(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, c := range []struct {
		toml, want string
		warn       bool
	}{
		{"", "", false},
		{"[worktree]\nroot = \"\"\n", "", false},
		{"[worktree]\nroot = \"repo\"\n", WorktreeRootRepo, false},
		{"[worktree]\nroot = \"REPO\"\n", WorktreeRootRepo, false},
		{"[worktree]\nroot = \"~/wt\"\n", filepath.Join(home, "wt"), false},
		{"[worktree]\nroot = \"/abs/wt/../trees/\"\n", "/abs/trees", false},
		{"[worktree]\nroot = \"rel/wt\"\n", "", true},
	} {
		path := filepath.Join(t.TempDir(), "config.toml")
		if err := os.WriteFile(path, []byte(c.toml), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("Load(%q): %v", c.toml, err)
		}
		if cfg.Worktree.Root != c.want {
			t.Errorf("Load(%q).Worktree.Root = %q, want %q", c.toml, cfg.Worktree.Root, c.want)
		}
		warned := slices.ContainsFunc(cfg.Warnings, func(w string) bool { return strings.HasPrefix(w, "worktree.root") })
		if warned != c.warn {
			t.Errorf("Load(%q) warnings = %q, want a worktree.root warning: %v", c.toml, cfg.Warnings, c.warn)
		}
	}
	if d := Default(); d.Worktree.Root != "" {
		t.Errorf("Default().Worktree.Root = %q", d.Worktree.Root)
	}
}

// TestRemoteForAny: a [git] remotes entry for the repository covers a
// worktree outside it when the main worktree is passed too.
func TestRemoteForAny(t *testing.T) {
	g := GitConfig{Remote: "origin", Remotes: map[string]string{"/src/api": "gerrit", "/src": "corp"}}
	if r := g.RemoteForAny("/data/wt/api-0123abcd/x", "/src/api"); r != "gerrit" {
		t.Errorf("RemoteForAny = %q", r)
	}
	if r := g.RemoteForAny("/data/wt/api-0123abcd/x", ""); r != "origin" {
		t.Errorf("RemoteForAny without the main worktree = %q", r)
	}
	if r := g.RemoteFor("/src/other"); r != "corp" {
		t.Errorf("RemoteFor = %q", r)
	}
}
