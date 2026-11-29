package gitx

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

// Status is the state of one work tree, as the session badge shows it.
type Status struct {
	Repo     string // work tree top-level directory
	Branch   string // checked-out branch ("" when Detached)
	Upstream string // upstream branch, e.g. "origin/main" ("" = none)
	Detached bool
	// Ahead and Behind count commits relative to Upstream (0 without one,
	// or when the upstream branch no longer exists).
	Ahead, Behind int
	// Gone: Upstream is configured but its remote-tracking branch no
	// longer exists (deleted on the server and pruned).
	Gone bool
	// Unpublished counts, for a branch without an upstream in a repository
	// with remote-tracking branches, the commits of HEAD on none of them
	// (at most MaxUnpublished); 0 otherwise.
	Unpublished int
	Staged      int // entries with changes in the index
	Unstaged    int // tracked entries with changes in the work tree
	Untracked   int
	Conflicts   int    // unmerged entries (counted only here)
	Head        string // full commit id of HEAD ("" before the first commit)
}

// Dirty reports whether the work tree has anything not committed.
func (s Status) Dirty() bool {
	return s.Staged+s.Unstaged+s.Untracked+s.Conflicts > 0
}

// GetStatus returns the status of the work tree containing dir from
// `git status --porcelain=v2 --branch -z`. It never takes the index lock.
// Outside a work tree (no repository, a bare one, a missing directory) the
// error wraps ErrNotRepo; a status slower than the timeout (DefaultTimeout,
// or ctx's earlier deadline) wraps context.DeadlineExceeded.
func GetStatus(ctx context.Context, dir string) (Status, error) {
	root, err := Root(ctx, dir)
	if err != nil {
		return Status{}, err
	}
	out, err := run(ctx, dir, opts{readOnly: true}, "status", "--porcelain=v2", "--branch", "-z")
	if err != nil {
		return Status{}, err
	}
	st, err := parseStatus(out)
	if err != nil {
		return Status{}, err
	}
	st.Repo = root
	if st.Upstream == "" && !st.Detached && st.Head != "" {
		if st.Unpublished, err = unpublished(ctx, dir); err != nil {
			return Status{}, err
		}
	}
	return st, nil
}

// MaxUnpublished caps Status.Unpublished.
const MaxUnpublished = 999

// unpublished counts the commits of HEAD on no remote-tracking branch, or
// returns 0 when the repository has none (a local-only repository: every
// commit would count).
func unpublished(ctx context.Context, dir string) (int, error) {
	some, err := run(ctx, dir, opts{readOnly: true}, "for-each-ref", "--count=1", "--format=x", "refs/remotes/")
	if err != nil || some == "" {
		return 0, err
	}
	out, err := run(ctx, dir, opts{readOnly: true}, "rev-list", "--count",
		fmt.Sprintf("--max-count=%d", MaxUnpublished), "HEAD", "--not", "--remotes", "--")
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(out)
}

// parseStatus parses NUL-separated `status --porcelain=v2 --branch` output.
func parseStatus(out string) (Status, error) {
	var st Status
	ab := false
	fields := strings.Split(out, "\x00")
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		if f == "" {
			continue
		}
		switch f[0] {
		case '#':
			if err := parseHeader(&st, f); err != nil {
				return Status{}, err
			}
			ab = ab || strings.HasPrefix(f, "# branch.ab ")
		case '1', '2':
			// "1 XY sub mH mI mW hH hI path"; "2 ... Xscore path" is
			// followed by the rename source as its own field.
			if len(f) < 4 {
				return Status{}, fmt.Errorf("git status: malformed entry %q", f)
			}
			if f[2] != '.' {
				st.Staged++
			}
			if f[3] != '.' {
				st.Unstaged++
			}
			if f[0] == '2' {
				i++
			}
		case 'u':
			st.Conflicts++
		case '?':
			st.Untracked++
		case '!':
			// ignored files are not requested
		default:
			return Status{}, fmt.Errorf("git status: unexpected entry %q", f)
		}
	}
	// git prints branch.ab only when the upstream branch exists.
	st.Gone = st.Upstream != "" && !ab
	return st, nil
}

func parseHeader(st *Status, line string) error {
	key, val, _ := strings.Cut(strings.TrimPrefix(line, "# "), " ")
	switch key {
	case "branch.oid":
		if val != "(initial)" {
			st.Head = val
		}
	case "branch.head":
		if val == "(detached)" {
			st.Detached = true
		} else {
			st.Branch = val
		}
	case "branch.upstream":
		st.Upstream = val
	case "branch.ab":
		a, b, ok := strings.Cut(val, " ")
		ahead, err1 := strconv.Atoi(strings.TrimPrefix(a, "+"))
		behind, err2 := strconv.Atoi(strings.TrimPrefix(b, "-"))
		if !ok || err1 != nil || err2 != nil {
			return fmt.Errorf("git status: malformed %q", line)
		}
		st.Ahead, st.Behind = ahead, behind
	}
	return nil
}
