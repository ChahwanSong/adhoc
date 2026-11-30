package remote

import (
	"path/filepath"
	"regexp"
	"strings"

	"github.com/ChahwanSong/adhoc/internal/gitx"
)

// This file holds the guard's local rules for flow workers
// (CheckOptions.Flow, spec §6.6(b) Q2 "hook deny always"): a headless
// worker of adhoc's flow engine runs unattended, often with acceptEdits
// or --yolo, in the user's checkout or in a worktree adhoc integrates, so
// commands that destroy local work or reach outside the worker's job are
// denied there whatever the permission mode. Interactive sessions are not
// affected: locally the guard only ever checks remote commands for them.

// PatternLocal prefixes the pattern names of local findings.
const PatternLocal = "local: "

// gitDenySub are the git subcommands a flow worker may never run
// (beyond the per-subcommand rules in gitDanger).
var gitDenySub = map[string]string{
	"push":          "git push",
	"checkout":      "git checkout",
	"switch":        "git switch",
	"stash":         "git stash",
	"merge":         "git merge",
	"rebase":        "git rebase",
	"pull":          "git pull",
	"filter-branch": "git filter-branch",
	"filter-repo":   "git filter-repo",
	"update-ref":    "git update-ref",
	"symbolic-ref":  "git symbolic-ref",
	"replace":       "git replace",
	"reflog":        "git reflog",
	"prune":         "git prune",
	"difftool":      "git difftool",
	"mergetool":     "git mergetool",
	"bisect":        "git bisect",
	"submodule":     "git submodule",
	"am":            "git am",
	// Plumbing that overwrites the index or the work tree (read-tree -u
	// --reset is reset --hard; checkout-index -f -a overwrites edits).
	"read-tree":      "git read-tree",
	"checkout-index": "git checkout-index",
}

// flowFallbackRE is the text scan for flow command lines the parser
// cannot read (or whose command name it cannot resolve).
var flowFallbackRE = regexp.MustCompile(`(?:^|[^\w.-])(?:rm\s+(?:\S+\s+)*-[a-zA-Z]*[rR]|git\s+(?:\S+\s+)*(?:reset\s+--hard|clean|push|checkout|switch|stash|worktree|rebase|merge|config|difftool|filter-branch|update-ref|branch\s+-[dDmMfc])\b|mkfs|wipefs|shred\s|dd\s+.*\bof=/dev/|tmux|pkill|killall|shutdown|reboot|poweroff|--no-preserve-root|-toolexec|\s-exec[=\s])`)

// flowLocal checks one local command of a flow worker: name is its
// program (wrappers already stripped or still to be stripped: every
// stage of the unwrap is checked), args its arguments. stdinArgs reports
// that more arguments arrive on stdin (xargs), which the guard cannot see.
func (g *guardRun) flowLocal(name string, args []eword, ci *cmdInfo, stdinArgs bool) {
	pat := ""
	switch {
	case name == "rm":
		pat = g.rmDanger(args, stdinArgs)
	case name == "unlink" || name == "truncate":
		if stdinArgs || g.anyOutside(operandsOf(args), true) {
			pat = name + " outside the working directory"
		}
	case name == "rsync":
		pat = g.rsyncDanger(args, stdinArgs)
	case name == "git":
		pat = g.gitDanger(args)
	case name == "go":
		pat = goDanger(args)
		if pat == "" && g.anyOutside(optArgs(args, []string{"-C"}, nil), true) {
			pat = "go -C outside the working directory"
		}
	case name == "dd":
		for _, a := range args {
			if v, ok := strings.CutPrefix(a.text, "of="); ok && (strings.HasPrefix(v, "/dev/") || a.dynamic) {
				pat = "dd of=/dev/..."
			}
		}
	case strings.HasPrefix(name, "mkfs") || name == "wipefs" || name == "shred" || name == "fdisk" || name == "sfdisk" ||
		name == "parted" || name == "mkswap":
		pat = name
	case name == "chmod" || name == "chown" || name == "chgrp":
		if recursiveFlag(args, false) && g.anyOutside(operandsOf(args), true) {
			pat = name + " -R outside the working directory"
		}
	case name == "find":
		// -exec rm {} + inside the working directory is ordinary work; with
		// a start path outside it, any -exec (its command sees {} as a
		// plain word) or -delete may destroy files the worker must not touch.
		if hasAnyFlag(args, "-delete", "-exec", "-execdir", "-ok", "-okdir") && (stdinArgs || g.anyOutside(findRoots(args), true)) {
			pat = "find -delete/-exec outside the working directory"
		}
	case name == "make":
		if g.anyOutside(optArgs(args, []string{"-C", "-f"}, []string{"--directory", "--file", "--makefile"}), true) {
			pat = "make -C/-f outside the working directory"
		}
	case name == "npm" || name == "pnpm" || name == "yarn":
		if g.anyOutside(optArgs(args, []string{"-C"}, []string{"--prefix", "--dir", "--cwd"}), true) {
			pat = name + " --prefix outside the working directory"
		}
	case name == "tmux" || name == "screen":
		pat = name + " (adhoc's terminal server)"
	case name == "pkill" || name == "killall":
		pat = name
	case name == "kill":
		for _, a := range args {
			if a.text == "-1" || a.text == "0" || a.text == "-0" || a.dynamic {
				pat = "kill of every process"
			}
		}
	case name == "shutdown" || name == "reboot" || name == "halt" || name == "poweroff":
		pat = name
	case name == "systemctl":
		for _, a := range args {
			switch a.text {
			case "poweroff", "reboot", "halt", "kexec", "suspend", "hibernate":
				pat = "systemctl " + a.text
			}
		}
	}
	if pat == "" && ci != nil {
		for _, r := range ci.redirs {
			if (r.op == ">" || r.op == ">>" || r.op == ">|" || r.op == "&>" || r.op == "<>") && diskDevRE.MatchString(r.target) {
				pat = "> /dev/<disk>"
			}
		}
	}
	if pat != "" {
		cmd := name
		if len(args) > 0 {
			cmd += " " + joinText(args)
		}
		g.add(finding{kind: findLocal, host: "", pattern: PatternLocal + pat, cmd: cmd})
	}
}

// flowFallback is the conservative text scan of a flow command line the
// guard cannot follow.
func (g *guardRun) flowFallback(raw string) {
	if g.flowMode && flowFallbackRE.MatchString(raw) {
		g.add(finding{kind: findLocal, host: "", pattern: PatternLocal + "unreadable command with a destructive part", cmd: raw})
	}
}

// rmDanger: rm of anything outside the working directory or of a path
// the guard cannot resolve, rm with operands the guard cannot see (xargs,
// no visible operand), rm of anything in .git or adhoc's .adhoc directory
// (every flow and task worktree), and a recursive rm of the working
// directory itself or of everything in it.
func (g *guardRun) rmDanger(args []eword, stdinArgs bool) string {
	for _, a := range args {
		if a.text == "--no-preserve-root" {
			return "rm --no-preserve-root"
		}
	}
	rec := recursiveFlag(args, true)
	ops := operandsOf(args)
	if stdinArgs || len(ops) == 0 {
		return "rm of paths the guard cannot see"
	}
	if g.anyOutside(ops, true) {
		return "rm outside the working directory"
	}
	for _, o := range ops {
		if g.protectedDir(o.text) {
			return "rm of .git or .adhoc"
		}
	}
	if rec {
		for _, o := range ops {
			t := strings.TrimSuffix(o.text, "/")
			if t == "" || t == "." || t == "*" || t == ".*" || filepath.Clean(o.text) == "." {
				return "rm -r of the working directory"
			}
		}
	}
	return ""
}

// adhocDir is the top directory of gitx.WorktreeDir (".adhoc"): in an
// in-place flow the worker's cwd is the base checkout, which holds the
// worktrees made in the in-repository layout (before v0.10, or with
// [worktree] root = "repo") with their unmerged work. Worktrees under
// the v0.10 root lie outside every worker's directory, which the
// outside-the-working-directory rules already protect.
var adhocDir, _, _ = strings.Cut(gitx.WorktreeDir, "/")

// protectedDir reports whether a path names .git or .adhoc or something
// inside them (an absolute path counts from the working directory, which
// may itself lie in .adhoc/worktrees or under the worktree root).
func (g *guardRun) protectedDir(p string) bool {
	p = filepath.Clean(p)
	if filepath.IsAbs(p) && g.workDir() != "" {
		if r, err := filepath.Rel(filepath.Clean(g.workDir()), p); err == nil {
			p = r
		}
	}
	for _, part := range strings.Split(filepath.ToSlash(p), "/") {
		if part == ".git" || part == adhocDir {
			return true
		}
	}
	return false
}

// rsyncDanger: rsync with a --del* option (or --remove-source-files)
// whose local destination may lie outside the working directory.
func (g *guardRun) rsyncDanger(args []eword, stdinArgs bool) string {
	del := false
	for _, a := range args {
		if strings.HasPrefix(a.text, "--del") || a.text == "--remove-source-files" {
			del = true
		}
	}
	if !del {
		return ""
	}
	ops := operandsOf(args)
	if stdinArgs || len(ops) == 0 {
		return "rsync --delete of paths the guard cannot see"
	}
	var local []eword
	for _, o := range ops {
		if !strings.Contains(o.text, ":") {
			local = append(local, o)
		}
	}
	if g.anyOutside(local, true) {
		return "rsync --delete outside the working directory"
	}
	return ""
}

// optArgs collects the values of the given options: "-C dir", "-Cdir",
// "--directory dir" and "--directory=dir" (long options matched by any
// prefix of at least three characters, as GNU getopt allows).
func optArgs(args []eword, short, long []string) []eword {
	var out []eword
	for i := 0; i < len(args); i++ {
		t := args[i].text
		if t == "--" {
			break
		}
		takeNext := func() {
			if i+1 < len(args) {
				out = append(out, args[i+1])
				i++
			}
		}
		if strings.HasPrefix(t, "--") {
			n, v, eq := strings.Cut(t, "=")
			for _, l := range long {
				if longAbbrev(n, l) {
					if eq {
						out = append(out, eword{text: v, dynamic: args[i].dynamic})
					} else {
						takeNext()
					}
					break
				}
			}
			continue
		}
		for _, s := range short {
			if t == s {
				takeNext()
				break
			}
			if strings.HasPrefix(t, s) && len(t) > len(s) {
				out = append(out, eword{text: t[len(s):], dynamic: args[i].dynamic})
				break
			}
		}
	}
	return out
}

// longAbbrev reports whether the option word w (without "=value") names
// the long option opt, spelled out or abbreviated: git's parse-options
// and GNU getopt accept any unambiguous prefix ("--har" for "--hard").
// An ambiguous prefix counts too; the program refuses it anyway.
func longAbbrev(w, opt string) bool {
	w, _, _ = strings.Cut(w, "=")
	return len(w) >= 3 && strings.HasPrefix(w, "--") && strings.HasPrefix(opt, w)
}

// hasOpt reports whether args hold one of the options: short options
// exactly, long options also abbreviated.
func hasOpt(args []eword, opts ...string) bool {
	for _, a := range args {
		if a.text == "--" {
			return false
		}
		for _, o := range opts {
			if a.text == o || (strings.HasPrefix(o, "--") && longAbbrev(a.text, o)) {
				return true
			}
		}
	}
	return false
}

// recursiveFlag reports a -r/-R/--recursive option (short options may be
// bundled: -rf). chmod and friends only know -R and --recursive.
func recursiveFlag(args []eword, lowerR bool) bool {
	for _, a := range args {
		t := a.text
		if t == "--" {
			return false
		}
		if t == "--recursive" {
			return true
		}
		if strings.HasPrefix(t, "-") && !strings.HasPrefix(t, "--") && len(t) > 1 {
			if strings.ContainsRune(t, 'R') || (lowerR && strings.ContainsRune(t, 'r')) {
				return true
			}
		}
	}
	return false
}

// operandsOf are the arguments that are no options (all of them after
// "--").
func operandsOf(args []eword) []eword {
	var out []eword
	for i, a := range args {
		if a.text == "--" {
			return append(out, args[i+1:]...)
		}
		if strings.HasPrefix(a.text, "-") && a.text != "-" {
			continue
		}
		out = append(out, a)
	}
	return out
}

// findRoots are find's starting points: the operands before the first
// expression word.
func findRoots(args []eword) []eword {
	var out []eword
	i := 0
	// Options before the start paths: -H, -L, -P, -D debugopts, -O<level>.
lead:
	for i < len(args) {
		switch t := args[i].text; {
		case t == "-H" || t == "-L" || t == "-P" || strings.HasPrefix(t, "-O"):
			i++
		case t == "-D":
			i += 2
		case t == "--":
			i++
			break lead
		default:
			break lead
		}
	}
	for ; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a.text, "-") || a.text == "(" || a.text == "!" {
			break
		}
		out = append(out, a)
	}
	if len(out) == 0 {
		out = []eword{{text: "."}}
	}
	return out
}

// anyOutside reports whether a path operand may lie outside the working
// directory: under ~, absolute and not under the known cwd, escaping it
// with "..", relative after a cd, or (when dynamicCounts) not resolvable.
func (g *guardRun) anyOutside(ops []eword, dynamicCounts bool) bool {
	for _, o := range ops {
		t := o.text
		switch {
		case o.dynamic:
			if dynamicCounts {
				return true
			}
		case strings.HasPrefix(t, "~"):
			return true
		case filepath.IsAbs(t):
			if g.workDir() == "" || !under(filepath.Clean(t), g.workDir()) {
				return true
			}
		case g.cdSeen:
			if !g.relInside(t) {
				return true
			}
		default:
			c := filepath.Clean(t)
			if c == ".." || strings.HasPrefix(c, "../") {
				return true
			}
		}
	}
	return false
}

// workDir is the flow worker's working directory (the hook's cwd; a cd
// on the line does not change which tree the worker may touch).
func (g *guardRun) workDir() string {
	if g.hookCwd != "" {
		return g.hookCwd
	}
	return g.cwd
}

// relInside reports whether the relative path t, after a cd on the line,
// lies inside the working directory (and outside the protected
// directories) in every directory the cd may have led to.
func (g *guardRun) relInside(t string) bool {
	if g.dirsUnknown || g.hookCwd == "" || len(g.execDirs) == 0 {
		return false
	}
	for _, d := range g.execDirs {
		p := filepath.Join(d, t)
		if !under(p, g.hookCwd) || g.protectedDir(p) {
			return false
		}
	}
	return true
}

// under reports whether path p is dir or inside it.
func under(p, dir string) bool {
	dir = filepath.Clean(dir)
	return p == dir || strings.HasPrefix(p, strings.TrimSuffix(dir, "/")+"/")
}

// gitDanger: git commands that discard work, rewrite or move branches,
// change configuration (core.hooksPath, aliases and pagers run programs),
// push, or run another program (difftool, --ext-diff, --output files).
func (g *guardRun) gitDanger(args []eword) string {
	i := 0
	for ; i < len(args); i++ {
		t := args[i].text
		switch {
		case t == "-c" || strings.HasPrefix(t, "--config-env") || strings.HasPrefix(t, "--exec-path"):
			return "git " + t + " (configuration override)"
		case t == "-C" || t == "--git-dir" || t == "--work-tree" || t == "--namespace":
			i++
		case strings.HasPrefix(t, "-"):
		default:
			goto sub
		}
	}
	return ""
sub:
	if args[i].dynamic {
		return "git with a subcommand the guard cannot resolve"
	}
	name, rest := args[i].text, args[i+1:]
	if p, ok := gitDenySub[name]; ok {
		return p
	}
	// Long options may be abbreviated (git's parse-options), so the
	// dangerous ones match by prefix; the safe forms that allow a command
	// (clean -n, config --get, restore --staged) only when spelled out.
	has := func(flags ...string) bool { return hasAnyFlag(rest, flags...) }
	for _, a := range rest {
		n, _, _ := strings.Cut(a.text, "=")
		if strings.HasPrefix(a.text, "--output") || (len(n) >= 5 && strings.HasPrefix("--output", n)) ||
			(len(n) >= 5 && strings.HasPrefix("--ext-diff", n)) {
			return "git " + name + " " + a.text
		}
	}
	switch name {
	case "reset":
		if hasOpt(rest, "--hard", "--merge", "--keep") {
			return "git reset --hard"
		}
	case "clean":
		if !has("-n", "--dry-run") {
			return "git clean"
		}
	case "restore":
		if !has("--staged", "-S") || hasOpt(rest, "--worktree", "-W") {
			return "git restore"
		}
		for _, a := range rest {
			if strings.HasPrefix(a.text, "-") && !strings.HasPrefix(a.text, "--") && strings.ContainsRune(a.text, 'W') {
				return "git restore -W"
			}
		}
	case "branch":
		for _, a := range rest {
			t := a.text
			if hasOpt([]eword{a}, "--delete", "--force", "--move", "--copy", "--set-upstream-to", "--edit-description") ||
				(strings.HasPrefix(t, "-") && !strings.HasPrefix(t, "--") && strings.ContainsAny(t, "dDmMcCfu")) {
				return "git branch " + t
			}
		}
	case "worktree":
		if len(rest) > 0 && rest[0].text != "list" {
			return "git worktree " + rest[0].text
		}
	case "config":
		if !has("--get", "--get-all", "--get-regexp", "--list", "-l", "--show-origin") {
			return "git config"
		}
	case "remote":
		if len(rest) > 0 && rest[0].text != "-v" && rest[0].text != "show" && rest[0].text != "get-url" {
			return "git remote " + rest[0].text
		}
	case "gc":
		if len(rest) > 0 {
			return "git gc " + rest[0].text
		}
	}
	return ""
}

// goDanger: the go command's options that run another program for it.
func goDanger(args []eword) string {
	for _, a := range args {
		for _, f := range []string{"-exec", "-toolexec", "--exec", "--toolexec"} {
			if a.text == f || strings.HasPrefix(a.text, f+"=") {
				return "go " + f
			}
		}
	}
	return ""
}
