package gitx

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Where adhoc puts a repository's worktrees (spec §6.11; v0.10
// [worktree] root). Since v0.10 they live outside the repository, under
// <root>/<repo key>/<slug>, so that `git clean -ffdx` in the main
// checkout cannot delete them with the uncommitted work of other
// sessions. The v0.6 layout <main work tree>/.adhoc/worktrees/<slug> is
// still made on request ([worktree] root = "repo") and every worktree of
// either layout is still recognised and removed: worktrees identify
// themselves through git, never through the layout in effect now.

// LayoutRepo is the [worktree] root value that keeps the v0.6 layout
// inside the repository.
const LayoutRepo = "repo"

// RepoMarker is the file in each <root>/<repo key> directory that names
// the repository (its absolute git common directory) the worktrees in it
// belong to: a worktree whose directory was deleted can still be
// unregistered without knowing its repository.
const RepoMarker = ".adhoc-repo"

// maxKeyBase caps the repository-name part of a repo key, in bytes.
const maxKeyBase = 64

// repoKeyRE is what the base name of a <root>/<repo key> directory looks
// like (RepoKey).
var repoKeyRE = regexp.MustCompile(`^.+-[0-9a-f]{8}$`)

// Layout says where AddWorktree and AddSnapshot put a repository's
// worktrees.
type Layout struct {
	// Root "" is the v0.6 layout <main work tree>/.adhoc/worktrees/<slug>
	// (for a bare repository: the work tree containing the given
	// directory). Otherwise worktrees go to <Root>/<RepoKey>/<slug>.
	Root string
}

// ResolveLayout turns the [worktree] root setting into a Layout: "" is
// the default worktreesDir (paths.Paths.WorktreesDir), "repo" (any case)
// the in-repository layout, anything else that directory. An empty
// worktreesDir with an empty setting also means the in-repository
// layout.
func ResolveLayout(cfgRoot, worktreesDir string) Layout {
	cfgRoot = strings.TrimSpace(cfgRoot)
	switch {
	case strings.EqualFold(cfgRoot, LayoutRepo):
		return Layout{}
	case cfgRoot != "":
		return Layout{Root: filepath.Clean(cfgRoot)}
	case worktreesDir != "":
		return Layout{Root: filepath.Clean(worktreesDir)}
	}
	return Layout{}
}

// InRepo reports whether l is the v0.6 in-repository layout.
func (l Layout) InRepo() bool { return l.Root == "" }

// RepoKey names the directory of repo's worktrees under a layout root:
// <base>-<first 8 hex digits of sha256(path)>, where path is the main
// worktree as git reports it (resolved, so the main checkout and every
// linked worktree give the same key) and base its last element. A bare
// repository is keyed by its git directory (base without ".git").
func RepoKey(ctx context.Context, repo string) (string, error) {
	list, err := worktreeList(ctx, repo)
	if err != nil {
		return "", err
	}
	return repoKey(list[0]), nil
}

func repoKey(main wtEntry) string {
	base := filepath.Base(main.path)
	if main.bare {
		base = strings.TrimSuffix(base, ".git")
	}
	if base == "" || base == "." || base == string(filepath.Separator) {
		base = "repo"
	}
	if len(base) > maxKeyBase {
		cut := maxKeyBase
		for cut > 0 && !utf8.RuneStart(base[cut]) {
			cut--
		}
		base = base[:cut]
	}
	sum := sha256.Sum256([]byte(main.path))
	return base + "-" + hex.EncodeToString(sum[:4])
}

// Dir is the directory repo's worktrees go into under l (it may not
// exist yet).
func (l Layout) Dir(ctx context.Context, repo string) (string, error) {
	if l.InRepo() {
		top, err := worktreeBase(ctx, repo)
		if err != nil {
			return "", err
		}
		return filepath.Join(top, filepath.FromSlash(WorktreeDir)), nil
	}
	key, err := RepoKey(ctx, repo)
	if err != nil {
		return "", err
	}
	return filepath.Join(resolve(l.Root), key), nil
}

// Target is where AddWorktree(ctx, l, repo, slug, ...) puts the worktree
// when the name is free (for display: no -2, -3 suffix search).
func (l Layout) Target(ctx context.Context, repo, slug string) (string, error) {
	dir, err := l.Dir(ctx, repo)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, slug), nil
}

// prepare makes the directory repo's worktrees go into under l and
// returns it: in the repository it adds .adhoc/ to info/exclude; outside
// it creates <Root>/<key> (0700) with its RepoMarker. The caller holds
// addMu.
func (l Layout) prepare(ctx context.Context, repo string) (string, error) {
	if l.InRepo() {
		if err := ensureExclude(ctx, repo); err != nil {
			return "", err
		}
		return l.Dir(ctx, repo)
	}
	dir, err := l.Dir(ctx, repo)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create the worktree directory: %w", err)
	}
	if err := writeRepoMarker(ctx, dir, repo); err != nil {
		return "", err
	}
	return resolve(dir), nil
}

// writeRepoMarker records repo's git common directory in dir's
// RepoMarker unless it already says so (atomically: temp file, rename).
func writeRepoMarker(ctx context.Context, dir, repo string) error {
	common, err := run(ctx, repo, opts{readOnly: true}, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	want := filepath.Clean(common) + "\n"
	file := filepath.Join(dir, RepoMarker)
	if b, err := os.ReadFile(file); err == nil && string(b) == want {
		return nil
	}
	tmp, err := os.CreateTemp(dir, RepoMarker+".tmp*")
	if err != nil {
		return fmt.Errorf("write %s: %w", file, err)
	}
	_, werr := tmp.WriteString(want)
	cerr := tmp.Close()
	if err := errors.Join(werr, cerr); err != nil {
		os.Remove(tmp.Name())
		return fmt.Errorf("write %s: %w", file, err)
	}
	if err := os.Rename(tmp.Name(), file); err != nil {
		os.Remove(tmp.Name())
		return fmt.Errorf("write %s: %w", file, err)
	}
	return nil
}

// keepMarker writes dir's RepoMarker again when another process's
// removeRepoDirIfEmpty took it (and the directory) away while a worktree
// was being added to it. Best effort.
func (l Layout) keepMarker(ctx context.Context, dir, repo string) {
	if l.InRepo() {
		return
	}
	if _, err := os.Lstat(filepath.Join(dir, RepoMarker)); errors.Is(err, fs.ErrNotExist) {
		_ = writeRepoMarker(ctx, dir, repo)
	}
}

// readRepoMarker returns the git common directory dir's RepoMarker names
// ("" when there is none).
func readRepoMarker(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, RepoMarker))
	if err != nil || len(b) > 4096 {
		return ""
	}
	p := strings.TrimSpace(string(b))
	if !filepath.IsAbs(p) {
		return ""
	}
	return filepath.Clean(p)
}

// removeRepoDirIfEmpty removes a <root>/<key> directory that holds
// nothing but its RepoMarker any more (the last worktree in it was
// removed). A directory that is not empty is left alone.
func removeRepoDirIfEmpty(dir string) {
	if dir == "" || !repoKeyRE.MatchString(filepath.Base(dir)) {
		return
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range ents {
		if e.Name() != RepoMarker {
			return
		}
	}
	if err := os.Remove(filepath.Join(dir, RepoMarker)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return
	}
	_ = os.Remove(dir) // ENOTEMPTY: a worktree was added meanwhile
}

// LayoutOf returns the layout the existing adhoc worktree path was made
// in, judged by its path alone: <repo>/.adhoc/worktrees/<slug> is the
// in-repository layout, <root>/<name>-<8 hex>/<slug> the root layout.
// A flow keeps the layout of its flow worktree for the worktrees and
// snapshots it adds later (a flow journaled before v0.10 stays inside
// the repository). ok is false for any other path.
func LayoutOf(path string) (l Layout, ok bool) {
	if path == "" {
		return Layout{}, false
	}
	path = filepath.Clean(path)
	parent := filepath.Dir(path)
	if legacyDir(parent) {
		return Layout{}, true
	}
	if repoKeyRE.MatchString(filepath.Base(parent)) && filepath.Dir(parent) != parent {
		return Layout{Root: filepath.Dir(parent)}, true
	}
	return Layout{}, false
}

// legacyDir reports whether dir is shaped <something>/.adhoc/worktrees.
func legacyDir(dir string) bool {
	return filepath.Base(dir) == filepath.Base(filepath.FromSlash(WorktreeDir)) &&
		filepath.Base(filepath.Dir(dir)) == filepath.Base(filepath.Dir(filepath.FromSlash(WorktreeDir)))
}

// MainWorktree returns the main work tree of the repository containing
// dir (dir may be in a linked worktree of either layout). A bare
// repository has none: that is an error.
func MainWorktree(ctx context.Context, dir string) (string, error) {
	list, err := worktreeList(ctx, dir)
	if err != nil {
		return "", err
	}
	if list[0].bare {
		return "", fmt.Errorf("%s belongs to a bare repository (%s): it has no main work tree", dir, list[0].path)
	}
	return list[0].path, nil
}
