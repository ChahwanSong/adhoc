// Package plugin embeds the adhoc Claude Code plugin (plugin.json and
// hooks/hooks.json) and installs it under the adhoc data directory. Every
// session sees it through the tmux global environment variable
// CLAUDE_CODE_PLUGIN_DIRS (spec §6.4, plan v0.2 Task 1).
package plugin

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"syscall"

	"github.com/ChahwanSong/adhoc/internal/hook"
)

// Name is the plugin name; plugin agents and skills are namespaced
// "adhoc:<name>".
const Name = "adhoc"

// EnvPluginDirs is the environment variable claude reads extra plugin
// directories from (colon-separated).
const EnvPluginDirs = "CLAUDE_CODE_PLUGIN_DIRS"

// Events are the hook events hooks/hooks.json registers, in file order.
// MessageDisplay, WorktreeCreate and WorktreeRemove must never be added.
var Events = []string{
	hook.SessionStart,
	hook.UserPromptSubmit,
	hook.PreToolUse,
	hook.PermissionRequest,
	hook.PostToolUse,
	hook.PostToolUseFailure,
	hook.Notification,
	hook.SubagentStart,
	hook.SubagentStop,
	hook.Stop,
	hook.StopFailure,
	hook.PreCompact,
	hook.PostCompact,
	hook.SessionEnd,
}

// Sync reports whether the event's status hook runs synchronously (claude
// waits for it). Only SessionStart and UserPromptSubmit are sync
// (hook.IsSync), so they can return additionalContext (v0.5); every other
// event's status hook is "async": true. The PreToolUse guard hook
// (GuardMatcher) and the file-tool guard hook (GuardFileMatcher) are
// separate, synchronous entries.
func Sync(event string) bool { return hook.IsSync(event) }

// GuardMatcher is the matcher of the one extra hook group: PreToolUse also
// runs `adhoc hook PreToolUse guard` (hook.GuardArg) synchronously for
// Bash commands, so the remote host guard can answer ask or deny (v0.7,
// spec §6.12). A "Bash" matcher also covers commands of the Monitor tool.
// The asynchronous status hook of PreToolUse stays registered for every
// tool.
const GuardMatcher = "Bash"

// GuardFileMatcher is the matcher of the second extra hook group (v0.10,
// plan Task 2): the same synchronous `adhoc hook PreToolUse guard` runs
// for the file tools, so it can ask before claude edits a file the guard
// reads (config.toml, hosts.toml, the ssh config and its Includes, the
// hosts cache, the plugin). The plugin tree is reinstalled by content, so
// an existing install picks the entry up on the next launch.
const GuardFileMatcher = "Edit|Write|MultiEdit|NotebookEdit"

// files is the plugin tree. plugin.json carries a placeholder version that
// Install replaces.
//
//go:embed all:files
var files embed.FS

const (
	filesRoot    = "files"
	manifestPath = ".claude-plugin/plugin.json"
	// BinLink is the path, relative to the plugin directory, of the symlink
	// to the adhoc binary that hooks/hooks.json runs.
	BinLink = "bin/adhoc"
)

// Install writes the embedded plugin to <dataDir>/plugin and returns that
// directory. bin/adhoc inside it is a symlink to adhocBin, which the hook
// commands run as ${CLAUDE_PLUGIN_ROOT}/bin/adhoc. version is written to
// plugin.json; an existing install with the same version and symlink target
// is left untouched, otherwise the tree is rebuilt in
// <dataDir>/plugin.tmp-<pid> and renamed into place atomically.
//
// "Same" is checked by content (every embedded file and the symlink target),
// so a development build that keeps its version but changes the embedded
// files is still reinstalled. Concurrent Installs (launcher and daemon) are
// serialized with a flock on <dataDir>/plugin.lock.
func Install(dataDir, adhocBin, version string) (pluginDir string, err error) {
	if !filepath.IsAbs(dataDir) {
		return "", fmt.Errorf("plugin: data dir %q is not absolute", dataDir)
	}
	if !filepath.IsAbs(adhocBin) {
		return "", fmt.Errorf("plugin: adhoc binary %q is not absolute", adhocBin)
	}
	if version == "" {
		return "", errors.New("plugin: empty version")
	}
	dataDir = filepath.Clean(dataDir)
	dir := filepath.Join(dataDir, "plugin")
	tree, err := render(version)
	if err != nil {
		return "", err
	}
	if upToDate(dir, tree, adhocBin) {
		return dir, nil
	}

	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return "", fmt.Errorf("plugin: %w", err)
	}
	unlock, err := lock(filepath.Join(dataDir, "plugin.lock"))
	if err != nil {
		return "", err
	}
	defer unlock()
	// Another process may have installed the same tree while we waited.
	if upToDate(dir, tree, adhocBin) {
		return dir, nil
	}

	tmp := filepath.Join(dataDir, fmt.Sprintf("plugin.tmp-%d", os.Getpid()))
	if err := os.RemoveAll(tmp); err != nil {
		return "", fmt.Errorf("plugin: %w", err)
	}
	defer os.RemoveAll(tmp) // no-op once renamed into place
	if err := writeTree(tmp, tree, adhocBin); err != nil {
		return "", err
	}
	if err := replaceDir(tmp, dir); err != nil {
		return "", err
	}
	return dir, nil
}

// render returns the embedded tree (slash-separated paths relative to the
// plugin directory) with version set in plugin.json.
func render(version string) (map[string][]byte, error) {
	tree := map[string][]byte{}
	err := fs.WalkDir(files, filesRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := files.ReadFile(p)
		if err != nil {
			return err
		}
		rel := p[len(filesRoot)+1:]
		if rel == manifestPath {
			if b, err = setVersion(b, version); err != nil {
				return err
			}
		}
		tree[rel] = b
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("plugin: read embedded files: %w", err)
	}
	if _, ok := tree[manifestPath]; !ok {
		return nil, errors.New("plugin: embedded plugin.json missing")
	}
	return tree, nil
}

// setVersion rewrites the "version" field of plugin.json, keeping the other
// fields in their embedded order.
func setVersion(manifest []byte, version string) ([]byte, error) {
	var m struct {
		Name        string `json:"name"`
		Version     string `json:"version"`
		Description string `json:"description"`
	}
	dec := json.NewDecoder(bytes.NewReader(manifest))
	dec.DisallowUnknownFields() // a new field must be added to the struct above
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("plugin: embedded plugin.json: %w", err)
	}
	if m.Name != Name {
		return nil, fmt.Errorf("plugin: embedded plugin.json name %q, want %q", m.Name, Name)
	}
	m.Version = version
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// upToDate reports whether dir already holds tree and bin/adhoc points at
// adhocBin.
func upToDate(dir string, tree map[string][]byte, adhocBin string) bool {
	if target, err := os.Readlink(filepath.Join(dir, filepath.FromSlash(BinLink))); err != nil || target != adhocBin {
		return false
	}
	for rel, want := range tree {
		got, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
		if err != nil || !bytes.Equal(got, want) {
			return false
		}
	}
	return true
}

// writeTree creates dir with tree and the bin/adhoc symlink.
func writeTree(dir string, tree map[string][]byte, adhocBin string) error {
	for rel, b := range tree {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return fmt.Errorf("plugin: %w", err)
		}
		if err := os.WriteFile(p, b, 0o644); err != nil {
			return fmt.Errorf("plugin: %w", err)
		}
	}
	link := filepath.Join(dir, filepath.FromSlash(BinLink))
	if err := os.MkdirAll(filepath.Join(dir, path.Dir(BinLink)), 0o755); err != nil {
		return fmt.Errorf("plugin: %w", err)
	}
	if err := os.Symlink(adhocBin, link); err != nil {
		return fmt.Errorf("plugin: %w", err)
	}
	return nil
}

// replaceDir moves the fully written tmp into place as dir. An existing dir
// is first renamed aside and removed afterwards; if tmp cannot take its
// place the old tree is put back. Without renameat2(RENAME_EXCHANGE) (not in
// the standard library) the old tree is briefly absent; a hook spawned in
// that window fails to start, which claude reports as a non-blocking hook
// error.
func replaceDir(tmp, dir string) error {
	err := os.Rename(tmp, dir)
	if err == nil {
		return nil
	}
	if _, serr := os.Lstat(dir); serr != nil {
		return fmt.Errorf("plugin: install: %w", err)
	}
	old := fmt.Sprintf("%s.old-%d", dir, os.Getpid())
	if err := os.RemoveAll(old); err != nil {
		return fmt.Errorf("plugin: %w", err)
	}
	if err := os.Rename(dir, old); err != nil {
		return fmt.Errorf("plugin: move old install aside: %w", err)
	}
	if err := os.Rename(tmp, dir); err != nil {
		if rerr := os.Rename(old, dir); rerr != nil {
			return fmt.Errorf("plugin: install: %w (restore old install: %v)", err, rerr)
		}
		return fmt.Errorf("plugin: install: %w", err)
	}
	if err := os.RemoveAll(old); err != nil {
		return fmt.Errorf("plugin: remove old install: %w", err)
	}
	return nil
}

// lock takes an exclusive flock on path (created if missing) and returns
// the function that releases it.
func lock(path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, fmt.Errorf("plugin: %w", err)
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("plugin: lock %s: %w", path, err)
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}
