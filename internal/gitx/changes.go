package gitx

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// This file holds read-only change listings for the flow engine's
// protected-path gate (plan v0.10 Task 3): what a commit of a work tree,
// or a merge of a branch, would change. They never take the index lock.

// WorkTreeChanges lists every path a `git add -A` in dir's work tree would
// stage, relative to the work tree's top level: new, modified, deleted and
// type-changed files (both names of a rename) and untracked files that
// are not ignored, staged or not, and the unmerged paths of a merge in
// progress. The list is sorted and holds each path once.
func WorkTreeChanges(ctx context.Context, dir string) ([]string, error) {
	out, err := run(ctx, dir, opts{readOnly: true, timeout: LongTimeout},
		"status", "--porcelain=v1", "-z", "--untracked-files=all", "--no-renames", "--ignore-submodules=none")
	if err != nil {
		return nil, err
	}
	return parsePorcelainV1(out)
}

// parsePorcelainV1 parses NUL-separated `status --porcelain=v1 -z`
// entries ("XY path"; a rename or copy is followed by its source path,
// which --no-renames should prevent but a listing is read defensively).
func parsePorcelainV1(out string) ([]string, error) {
	var paths []string
	fields := strings.Split(out, "\x00")
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		if f == "" {
			continue
		}
		if len(f) < 4 || f[2] != ' ' {
			return nil, fmt.Errorf("git status: malformed entry %q", f)
		}
		if f[0] == '!' {
			continue
		}
		paths = append(paths, f[3:])
		if f[0] == 'R' || f[0] == 'C' || f[1] == 'R' || f[1] == 'C' {
			if i+1 >= len(fields) || fields[i+1] == "" {
				return nil, fmt.Errorf("git status: rename without source %q", f)
			}
			i++
			paths = append(paths, fields[i])
		}
	}
	return uniqueSorted(paths), nil
}

// BranchChanges lists the paths a merge of branch into dir's HEAD brings:
// what branch changed since its merge base with HEAD (`git diff
// HEAD...branch`), deletions included and both names of a rename. The
// list is sorted and holds each path once.
func BranchChanges(ctx context.Context, dir, branch string) ([]string, error) {
	return RangeChanges(ctx, dir, "HEAD", branch)
}

// RangeChanges lists the paths commit to changed since its merge base with
// from (`git diff from...to`), deletions included and both names of a
// rename, sorted and each once.
func RangeChanges(ctx context.Context, dir, from, to string) ([]string, error) {
	if from == "" || to == "" || strings.HasPrefix(from, "-") || strings.HasPrefix(to, "-") {
		return nil, fmt.Errorf("git diff: invalid range %q...%q", from, to)
	}
	out, err := run(ctx, dir, opts{readOnly: true, timeout: LongTimeout},
		"diff", "--name-only", "--no-renames", "--no-ext-diff", "--ignore-submodules=none", "-z", from+"..."+to, "--")
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, p := range strings.Split(out, "\x00") {
		if p != "" {
			paths = append(paths, p)
		}
	}
	return uniqueSorted(paths), nil
}

// ChangesSince lists the paths whose content a `git add -A` and commit in
// dir's work tree would make differ from commit base: tracked paths that
// differ between base and the work tree (`git diff base`, deletions
// included) and untracked files that are not ignored. Unlike
// WorkTreeChanges plus RangeChanges(base, HEAD), a path a commit since
// base changed and the work tree changed back is not listed. Sorted, each
// once.
func ChangesSince(ctx context.Context, dir, base string) ([]string, error) {
	if base == "" || strings.HasPrefix(base, "-") {
		return nil, fmt.Errorf("git diff: invalid commit %q", base)
	}
	out, err := run(ctx, dir, opts{readOnly: true, timeout: LongTimeout},
		"diff", "--name-only", "--no-renames", "--no-ext-diff", "--ignore-submodules=none", "-z", base, "--")
	if err != nil {
		return nil, err
	}
	others, err := run(ctx, dir, opts{readOnly: true, timeout: LongTimeout},
		"ls-files", "-z", "--others", "--exclude-standard", "--full-name", ":/")
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, p := range strings.Split(out+"\x00"+others, "\x00") {
		if p != "" {
			paths = append(paths, p)
		}
	}
	return uniqueSorted(paths), nil
}

func uniqueSorted(paths []string) []string {
	if len(paths) == 0 {
		return nil
	}
	slices.Sort(paths)
	return slices.Compact(paths)
}
