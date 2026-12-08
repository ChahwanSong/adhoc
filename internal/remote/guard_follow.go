package remote

import (
	"strings"
)

// More local files a command line runs (v0.10 review of D1): shell
// startup files ($BASH_ENV, $ENV, --rcfile), python -m modules from the
// working directory, and Makefile recipes.

// setVar returns the value of the variable name when the command line
// sets it (a prefix assignment, or an assignment or export earlier on the
// line), dynamic or not.
func setVar(name string, ci *cmdInfo, env *evalEnv) (eword, bool) {
	if ci != nil {
		if v, ok := ci.prefix[name]; ok {
			return v, true
		}
	}
	if env != nil {
		if v, ok := env.vars[name]; ok {
			if v.dynamic || len(v.vals) != 1 {
				return eword{text: "$" + name, dynamic: true}, true
			}
			return eword{text: v.vals[0]}, true
		}
	}
	return eword{}, false
}

// pathLookup follows a command word without a slash found through a
// PATH the command line sets (PATH=.:$PATH fix.sh, export PATH=...): in
// each directory of it the guard can name ("." or empty for the working
// directory, a literal path), a script by that name is followed like
// ./fix.sh. The command's own rules still apply.
func (g *guardRun) pathLookup(w0 eword, ci *cmdInfo, env *evalEnv, depth int) {
	val := ""
	if ci != nil {
		if v, ok := ci.prefix["PATH"]; ok {
			val = v.text
		}
	}
	if val == "" && env != nil {
		if v, ok := env.vars["PATH"]; ok && len(v.vals) == 1 {
			val = v.vals[0]
		}
	}
	if val == "" || w0.text == "" {
		return
	}
	for _, dir := range strings.Split(val, ":") {
		if strings.ContainsAny(dir, "$`") {
			continue // the inherited PATH: not a script the line chose
		}
		if dir == "" {
			dir = "."
		}
		g.execFile(eword{text: strings.TrimSuffix(dir, "/") + "/" + w0.text}, viaPath, env, depth)
	}
}

// pythonModule returns the module of python's -m MODULE (also -mMODULE
// and after other options), ok false when there is none.
func pythonModule(name string, args []eword) (eword, bool) {
	if interpFamily(name) != "python" {
		return eword{}, false
	}
	for i := 0; i < len(args); i++ {
		a := args[i].text
		switch {
		case args[i].dynamic || a == "-" || a == "--" || !strings.HasPrefix(a, "-"):
			return eword{}, false
		case a == "-W" || a == "-X" || a == "-Q":
			i++
			continue
		case strings.HasPrefix(a, "--"):
			continue
		}
		for j := 1; j < len(a); j++ {
			switch a[j] {
			case 'c':
				return eword{}, false
			case 'W', 'X', 'Q':
				if j == len(a)-1 {
					i++
				}
				j = len(a)
			case 'm':
				if j < len(a)-1 {
					return eword{text: a[j+1:]}, true
				}
				if i+1 < len(args) {
					return args[i+1], true
				}
				return eword{}, false
			}
		}
	}
	return eword{}, false
}

// execModule follows python -m MODULE: MODULE.py or MODULE/__main__.py in
// a candidate working directory (sys.path[0] is the cwd), scanned like an
// interpreter script. A module found nowhere there is left alone (the
// standard library or an installed package).
func (g *guardRun) execModule(mod eword, env *evalEnv, depth int, lang string) {
	if mod.dynamic {
		g.unknownScript()
		return
	}
	rel := strings.ReplaceAll(mod.text, ".", "/")
	if rel == "" || strings.HasPrefix(rel, "/") || strings.Contains(mod.text, "..") {
		return
	}
	for _, p := range []string{rel + ".py", rel + "/__main__.py"} {
		cands, _ := g.execCandidates(p)
		g.scriptLang = lang
		g.followCandidates(cands, eword{text: p}, viaInterp, env, depth)
	}
}
