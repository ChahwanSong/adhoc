package gitx

import (
	"context"
	"fmt"
	"strings"
)

// MaxFiles caps the entries Files returns.
const MaxFiles = 2000

// Change kinds (the porcelain v2 entry types).
const (
	ChangeOrdinary  = '1' // modified, added, deleted, type-changed
	ChangeRenamed   = '2' // renamed or copied (Orig is the source)
	ChangeUnmerged  = 'u' // merge conflict
	ChangeUntracked = '?'
)

// Change is one changed path of a work tree.
type Change struct {
	Kind byte // ChangeOrdinary | ChangeRenamed | ChangeUnmerged | ChangeUntracked
	// Index and Work are the porcelain XY codes: the change staged in the
	// index and the one in the work tree ('.' = none; for a conflict the
	// two sides, e.g. 'U','U'; '?' for untracked).
	Index, Work byte
	Path        string // path relative to the work tree top level
	Orig        string // rename/copy source (ChangeRenamed only)
}

// Staged reports whether the change has a staged part.
func (c Change) Staged() bool {
	return (c.Kind == ChangeOrdinary || c.Kind == ChangeRenamed) && c.Index != '.'
}

// Unstaged reports whether the change has an unstaged part in a tracked file.
func (c Change) Unstaged() bool {
	return (c.Kind == ChangeOrdinary || c.Kind == ChangeRenamed) && c.Work != '.'
}

// Files lists the changed paths of the work tree containing dir (from
// `git status --porcelain=v2 -z`, untracked files listed one by one), in
// git's order, at most MaxFiles of them; truncated reports a longer list.
// Like GetStatus it never takes the index lock.
func Files(ctx context.Context, dir string) (changes []Change, truncated bool, err error) {
	out, err := run(ctx, dir, opts{readOnly: true}, "status", "--porcelain=v2", "-z", "--untracked-files=all")
	if err != nil {
		return nil, false, err
	}
	return parseFiles(out)
}

// parseFiles parses NUL-separated `status --porcelain=v2` entries.
func parseFiles(out string) ([]Change, bool, error) {
	var cs []Change
	fields := strings.Split(out, "\x00")
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		if f == "" || f[0] == '#' || f[0] == '!' {
			continue
		}
		var c Change
		var ok bool
		switch f[0] {
		case '1':
			// 1 XY sub mH mI mW hH hI path
			c, ok = entry(f, 8)
		case '2':
			// 2 XY sub mH mI mW hH hI Xscore path, then the source path
			c, ok = entry(f, 9)
			if ok {
				if i+1 >= len(fields) || fields[i+1] == "" {
					return nil, false, fmt.Errorf("git status: rename without source %q", f)
				}
				i++
				c.Orig = fields[i]
			}
		case 'u':
			// u XY sub m1 m2 m3 mW h1 h2 h3 path
			c, ok = entry(f, 10)
		case '?':
			c, ok = Change{Index: '?', Work: '?', Path: strings.TrimPrefix(f, "? ")}, len(f) > 2
		default:
			return nil, false, fmt.Errorf("git status: unexpected entry %q", f)
		}
		if !ok {
			return nil, false, fmt.Errorf("git status: malformed entry %q", f)
		}
		c.Kind = f[0]
		if len(cs) == MaxFiles {
			return cs, true, nil
		}
		cs = append(cs, c)
	}
	return cs, false, nil
}

// entry splits a tracked entry whose path follows n space-separated fields
// (the path itself may contain spaces).
func entry(f string, n int) (Change, bool) {
	parts := strings.SplitN(f, " ", n+1)
	if len(parts) != n+1 || len(parts[1]) != 2 || parts[n] == "" {
		return Change{}, false
	}
	return Change{Index: parts[1][0], Work: parts[1][1], Path: parts[n]}, true
}
