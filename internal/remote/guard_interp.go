package remote

import (
	"regexp"
	"strconv"
	"strings"
)

// Interpreter programs that run shell commands or local shell scripts
// (v0.10 re-review of D1): a followed python/perl/ruby/node script, or
// inline program text (python3 -c, perl -e, awk), whose
// os.system("bash fix.sh") or subprocess.run(['bash', 'fix.sh']) runs a
// local script, has that command evaluated and that script followed as
// if typed. A followed interpreter script that names a guard input file
// asks like inline program text does (D2), and in a flow worker its
// Claude-config paths count as for inline text (D3).

var (
	// A string passed to a function that runs a shell command line:
	// system("..."), os.system, os.popen, subprocess.run/call/Popen/
	// check_output(..., shell=True), child_process.exec/execSync, PHP's
	// shell_exec/passthru, Ruby's %x/spawn, awk's system().
	interpShellRE = regexp.MustCompile(`\b(?:system|popen|getoutput|getstatusoutput|run|call|check_call|check_output|Popen|exec|execSync|spawn|spawnSync|shell_exec|passthru|proc_open)\s*\(\s*[rbfu]?(?:"((?:[^"\\\n]|\\.)*)"|'((?:[^'\\\n]|\\.)*)')`)
	// A quoted local shell script name ('fix.sh', "./deploy", "/opt/x.sh"):
	// an argument list element (['bash', 'fix.sh']) or a command string.
	interpScriptRE = regexp.MustCompile(`['"]((?:\.{1,2}/|/|~/)?[\w./~+-]*\.(?:sh|bash)|\.{1,2}/[\w./+-]+)['"]`)
)

// interpScript checks a followed interpreter script: the conservative
// text scan, the shell commands and local scripts it runs (interpFollow),
// and the guard input files and (flow) Claude config it names.
func (g *guardRun) interpScript(f *scriptFrame, env *evalEnv, depth int) {
	g.textScan(f)
	if shown, ok := g.protected.MentionedPath(f.text); ok {
		g.protect(shown, f.shown+" (script)")
	}
	if g.flowMode {
		g.flowConfigText(f.shown, f.text)
	}
	g.interpFollow(f.text, f, env, depth)
}

// interpFollow evaluates the shell command strings interpreter program
// text passes to system()-like functions and follows the local shell
// scripts it names in quotes (frame: the script file the text is from,
// for locations; nil for inline text).
func (g *guardRun) interpFollow(text string, frame *scriptFrame, env *evalEnv, depth int) {
	if depth > maxEvalDepth || g.exhausted || !g.spend(2*len(text)) {
		return
	}
	saved := 0
	if frame != nil {
		saved = frame.line
		defer func() { frame.line = saved }()
	}
	at := func(off int) {
		if frame != nil {
			frame.line = 1 + strings.Count(text[:off], "\n")
		}
	}
	for _, m := range interpShellRE.FindAllStringSubmatchIndex(text, 32) {
		if g.exhausted {
			return
		}
		s := ""
		if m[2] >= 0 {
			s = text[m[2]:m[3]]
		} else {
			s = text[m[4]:m[5]]
		}
		if u, err := strconv.Unquote(`"` + strings.ReplaceAll(s, `"`, `\"`) + `"`); err == nil {
			s = u
		}
		if strings.TrimSpace(s) == "" {
			continue
		}
		at(m[0])
		g.scriptText(s, nil, env, depth+1)
	}
	for _, m := range interpScriptRE.FindAllStringSubmatchIndex(text, 32) {
		if g.exhausted {
			return
		}
		name := text[m[2]:m[3]]
		at(m[0])
		via := viaShell
		if !strings.HasSuffix(name, ".sh") && !strings.HasSuffix(name, ".bash") {
			via = viaPath // ./deploy: the kernel picks the interpreter
		}
		g.execFile(eword{text: name}, via, env, depth)
	}
}
