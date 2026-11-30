package remote

import (
	"path/filepath"
	"regexp"
	"strings"
)

// A flow worker must not change Claude configuration or git internals
// outside its own commit (v0.10 review of D3): the commit gate only sees
// what the worker commits, while a write straight into the main checkout's
// .claude/settings.local.json or .mcp.json would load hooks or MCP servers
// into the next interactive session there, and a write into .git (hooks,
// config's core.fsmonitor) runs in the user's next git command.

// flowConfigWrite returns the pattern for a flow worker's write to the
// path w: a .git directory component anywhere, or a .claude component or
// a .mcp.json file, or a .claude.json file (~/.claude.json holds the
// user's and every project's MCP servers) outside the worker's working
// directory (inside it the commit gate applies). "" when the write is not
// one of these.
func (g *guardRun) flowConfigWrite(w eword) string {
	text := w.text
	if text == "" || harmlessTargets[text] {
		return ""
	}
	var cands []string
	if w.dynamic {
		cands = []string{text} // its literal parts
	} else if c, _ := g.execCandidates(text); len(c) > 0 {
		cands = c
	} else {
		cands = []string{text}
	}
	for _, c := range cands {
		if pat := g.flowConfigPath(c); pat != "" {
			return pat
		}
	}
	return ""
}

// flowConfigPath classifies one (absolute, or unresolved) path.
func (g *guardRun) flowConfigPath(p string) string {
	parts := strings.Split(filepath.ToSlash(p), "/")
	claude := false
	for i, part := range parts {
		switch {
		case strings.EqualFold(part, ".git"):
			return "write into a .git directory"
		case strings.EqualFold(part, ".claude"):
			claude = true
		case i == len(parts)-1 && (strings.EqualFold(part, ".mcp.json") || strings.EqualFold(part, ".claude.json") ||
			strings.EqualFold(part, ".claude.json.backup")):
			claude = true
		}
	}
	if !claude {
		return ""
	}
	if g.hookCwd != "" && filepath.IsAbs(p) && under(filepath.Clean(p), g.hookCwd) {
		return "" // inside the worker's tree: the commit gate decides
	}
	return "Claude config outside the working directory"
}

// CheckFlowFileWrite is the decision on a flow worker's file tool (Edit,
// Write, MultiEdit, NotebookEdit) writing path (relative to cwd): deny a
// write into a .git directory, or to Claude configuration (.claude/,
// .mcp.json, ~/.claude.json) outside the worker's working directory; allow
// otherwise (CheckFileWrite still
// applies).
func CheckFlowFileWrite(path, cwd string) Decision {
	g := &guardRun{}
	if filepath.IsAbs(cwd) {
		g.hookCwd = filepath.Clean(cwd)
		g.execDirs = []string{g.hookCwd}
	} else {
		g.dirsUnknown = true
	}
	pat := g.flowConfigWrite(eword{text: path})
	if pat == "" {
		return Decision{Action: ActionAllow}
	}
	shown := sanitizeText(excerpt(path))
	return Decision{Action: ActionDeny, Pattern: PatternLocal + pat,
		Reason:   "adhoc guard: flow worker, so not changed: " + shown + " (" + pat + "); flows may not change Claude config or git internals outside their commit.",
		Findings: []string{sanitizeText(pat + ": " + excerpt(path))}}
}

// flowPathRE finds absolute paths in program text.
var flowPathRE = regexp.MustCompile(`/[^\s'"(),;]+`)

// flowConfigText checks interpreter program text (python3 -c, awk, sed
// scripts) of a flow worker for the same paths.
func (g *guardRun) flowConfigText(name, text string) {
	for _, p := range flowPathRE.FindAllString(text, 32) {
		if pat := g.flowConfigPath(p); pat != "" {
			g.add(finding{kind: findLocal, pattern: PatternLocal + pat, cmd: strings.TrimSpace(name + " " + excerpt(text))})
			return
		}
	}
}
