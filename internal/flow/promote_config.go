package flow

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/ChahwanSong/adhoc/internal/gitx"
)

// maxPromoteConfigFiles bounds the files promoteClaudeConfig compares
// under a .claude directory; past it the directory counts as changed.
const maxPromoteConfigFiles = 2000

// configUnchecked is reported in place of paths when the check could not
// be done (git failed, a file was unreadable, too many files): the folder
// must not be trusted automatically then either.
const configUnchecked = "(Claude config could not be checked)"

// promoteClaudeConfig lists the Claude configuration a promoted session
// would load from dir that the user's own checkout does not have: claude
// reads a project's .claude/ (settings, settings.local, agents, commands,
// skills) and .mcp.json once the folder is trusted, so a worker that wrote
// them (through a shell command, --yolo, or a refused commit whose work
// tree is kept) could run hooks or MCP servers in the interactive session.
// Files are compared by content with the same paths in checkout, so a
// git-ignored .claude/settings.local.json counts too; git's view (changes
// in the work tree, and since base when known) adds protected paths at
// any depth. dir == checkout (a task that ran in the user's own folder)
// reports nothing: its trust does not change by promoting.
func promoteClaudeConfig(ctx context.Context, checkout, dir, base string) []string {
	if filepath.Clean(dir) == filepath.Clean(checkout) {
		return nil
	}
	var out []string
	add := func(p string) {
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	// .mcp.json at the root.
	if differs, err := fileDiffers(filepath.Join(dir, ".mcp.json"), filepath.Join(checkout, ".mcp.json")); err != nil {
		add(configUnchecked)
	} else if differs {
		add(".mcp.json")
	}
	// Everything under .claude/ at the root.
	root := filepath.Join(dir, ".claude")
	n := 0
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) && p == root {
				return fs.SkipAll
			}
			return err
		}
		if d.IsDir() {
			return nil
		}
		if n++; n > maxPromoteConfigFiles {
			return errors.New("too many files")
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			add(rel) // a symlink or special file: never trusted blindly
			return nil
		}
		differs, err := fileDiffers(p, filepath.Join(checkout, rel))
		if err != nil {
			return err
		}
		if differs {
			add(rel)
		}
		return nil
	})
	if err != nil {
		add(configUnchecked)
	}
	// git: protected paths at any depth the worker changed.
	if changes, err := gitx.WorkTreeChanges(ctx, dir); err != nil {
		add(configUnchecked)
	} else {
		for _, p := range ClaudeConfigPaths(changes) {
			add(p)
		}
	}
	if base != "" {
		if changes, err := gitx.ChangesSince(ctx, dir, base); err != nil {
			add(configUnchecked)
		} else {
			for _, p := range ClaudeConfigPaths(changes) {
				add(p)
			}
		}
	}
	slices.Sort(out)
	return out
}

// fileDiffers reports whether the regular file a exists and is not
// byte-identical to b (a missing b counts as different). A missing a is
// no difference.
func fileDiffers(a, b string) (bool, error) {
	da, err := os.ReadFile(a)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	db, err := os.ReadFile(b)
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return !bytes.Equal(da, db), nil
}
