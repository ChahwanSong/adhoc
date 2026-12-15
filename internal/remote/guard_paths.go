package remote

import (
	"os"
	"path"
	"path/filepath"
	"strings"
)

// Paths a local command line computes that the guard can resolve (v0.10
// review): $HOME, $PWD, $(pwd), $0 / ${BASH_SOURCE[0]} inside a followed
// script, and $(dirname ...) / $(cd DIR && pwd) of those. Without them a
// script run as "$PWD/fix.sh", or found by the usual
// cd "$(dirname "$0")" preamble, would be unknown, and unknown is allowed
// unless the line itself names a remote tool.

// localVar is the value of an environment variable a local command line
// uses without assigning it, when the guard knows it: $HOME (as ~ is
// expanded), $PWD (when the working directory is known exactly) and
// $BASH_SOURCE inside a followed script. Other variables stay unresolved.
func (g *guardRun) localVar(name string) (string, bool) {
	switch name {
	case "HOME":
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return home, true
		}
	case "PWD":
		if g.staticDir != "" {
			return g.staticDir, true
		}
		return g.singleDir()
	case "BASH_SOURCE":
		return g.scriptPath()
	}
	return "", false
}

// localSpecial resolves $0 and ${BASH_SOURCE[0]} inside a followed local
// script: the path the script was run by (for a sourced file $0 is really
// the caller's; using the file only adds candidate directories).
func (g *guardRun) localSpecial(raw string) (string, bool) {
	switch raw {
	case "$0", "${0}", "${BASH_SOURCE[0]}":
		if a := g.argv0; a.name != "" && a.depth == len(g.scripts) {
			// A script read on stdin (cd scripts && bash < build.sh): no
			// file, so $0 is the shell's name and BASH_SOURCE is empty.
			if raw == "${BASH_SOURCE[0]}" {
				return "", true
			}
			return a.name, true
		}
		return g.scriptPath()
	}
	return "", false
}

// argv0Ctx is the $0 of a script a local shell reads on stdin, for the
// script frame depth it was read at (a script it runs has its own).
type argv0Ctx struct {
	name  string
	depth int
}

// withArgv0 runs fn for a script a shell named name reads on stdin ("":
// not known, $0 stays whatever it was).
func (g *guardRun) withArgv0(name string, fn func()) {
	old := g.argv0
	if name != "" {
		g.argv0 = argv0Ctx{name: name, depth: len(g.scripts)}
	} else {
		g.argv0 = argv0Ctx{}
	}
	defer func() { g.argv0 = old }()
	fn()
}

// scriptPath is the path of the innermost followed script file.
func (g *guardRun) scriptPath() (string, bool) {
	if n := len(g.scripts); n > 0 && g.scripts[n-1].path != "" {
		return g.scripts[n-1].path, true
	}
	return "", false
}

// staticCd recognises a pipeline that is just `cd DIR` with a literal DIR
// inside a command substitution the guard computes ($(cd "$d" && pwd)),
// and returns the directory it changes to.
func (g *guardRun) staticCd(pl *shPipeline, env *evalEnv, depth int) (string, bool) {
	if len(pl.elems) != 1 || pl.elems[0].cmd == nil || len(pl.elems[0].cmd.words) == 0 {
		return "", false
	}
	var av []eword
	for _, w := range pl.elems[0].cmd.words {
		av = append(av, g.expandWord(w, env, nil, depth, true)...)
	}
	if len(av) < 1 || av[0].text != "cd" || av[0].dynamic {
		return "", false
	}
	args := av[1:]
	if len(args) > 0 && (args[0].text == "-P" || args[0].text == "-L" || args[0].text == "--") {
		args = args[1:]
	}
	if len(args) != 1 || args[0].dynamic {
		return "", false
	}
	dir := args[0].text
	switch {
	case dir == "~" || strings.HasPrefix(dir, "~/"):
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return "", false
		}
		return filepath.Join(home, strings.TrimPrefix(dir[1:], "/")), true
	case filepath.IsAbs(dir):
		return filepath.Clean(dir), true
	}
	base := g.staticDir
	if base == "" {
		var ok bool
		if base, ok = g.singleDir(); !ok {
			return "", false
		}
	}
	return filepath.Join(base, dir), true
}

// staticPwd is the output of pwd in a command substitution the guard
// computes.
func (g *guardRun) staticPwd() (string, bool) {
	if g.staticDir != "" {
		return g.staticDir + "\n", true
	}
	d, ok := g.singleDir()
	if !ok {
		return "", false
	}
	return d + "\n", true
}

// dirnameOut is the output of dirname ARGS.
func dirnameOut(args []string) (string, bool) {
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	if len(args) == 0 {
		return "", false
	}
	var b strings.Builder
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			return "", false
		}
		if t := strings.TrimRight(a, "/"); t != "" {
			a = t // dirname a/b/ is a, as for a/b
		} else if a != "" {
			a = "/"
		}
		b.WriteString(path.Dir(a))
		b.WriteByte('\n')
	}
	return b.String(), true
}
