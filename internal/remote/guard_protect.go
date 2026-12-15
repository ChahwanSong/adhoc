package remote

import (
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/ChahwanSong/adhoc/internal/paths"
)

// This file protects the guard's own inputs (plan v0.10 Task 2, D2):
// claude must not silently weaken the guard by editing the files it reads.
// A Bash command that writes, moves, deletes or changes the mode of one
// asks (findProtected), and so does a file tool (Edit, Write, MultiEdit,
// NotebookEdit; CheckFileWrite). Reads stay allowed.

// ProtectedFiles is the set of files the guard reads: adhoc's config.toml
// and hosts.toml, the ssh config and every file it Includes (the Include
// patterns too, so a new file matching one counts), the hosts cache, and
// the adhoc plugin directory (its hooks.json and bin/adhoc implement the
// guard). Each entry matches as written and with symlinks resolved; a
// missing file is protected by its path (creating hosts.toml asks too).
// The zero value and nil protect nothing.
type ProtectedFiles struct {
	home  string
	files []string
	dirs  []string
	globs []string

	// adhoc's own state (v0.11: its database, spool and runtime
	// directory) and Claude Code's settings (hooks, permission rules):
	// protected too, but they are not guard inputs (Files, Dirs, Paths).
	stateFiles  []string
	stateDirs   []string
	claudeFiles []string
	claudeTails bool // any path ending in /.claude/settings.json or settings.local.json

	once  sync.Once
	ents  []protEntry
	infos []os.FileInfo // the existing protected files, for hard links
	named []string      // ... and how reasons name them
}

type protKind uint8

const (
	protFile protKind = iota
	protDir           // the directory and everything under it
	protGlob          // a pattern (filepath.Match)
	protTail          // any absolute path ending in path ("/.claude/settings.json")
)

// protRole is why a protected file matters; reasons say it.
type protRole uint8

const (
	roleGuard          protRole = iota // a guard input
	roleAdhocState                     // adhoc's database, spool, runtime directory
	roleClaudeSettings                 // Claude Code's settings
)

func (r protRole) text() string {
	switch r {
	case roleAdhocState:
		return "is adhoc's own state"
	case roleClaudeSettings:
		return "holds Claude Code's hooks and permission rules"
	}
	return "controls the remote guard"
}

// claudeSettingsTails are the Claude Code settings files of any project
// (and the user's): a write to one may turn hooks or the plugin off, or
// allow what asks.
var claudeSettingsTails = []string{"/.claude/settings.json", "/.claude/settings.local.json"}

type protEntry struct {
	path  string
	kind  protKind
	shown string
	role  protRole
}

// NewProtectedFiles returns the set of the given absolute files,
// directories (protected with everything under them) and glob patterns;
// home shortens paths shown in reasons to ~/... Relative and empty paths
// are ignored.
func NewProtectedFiles(home string, files, dirs, globs []string) *ProtectedFiles {
	clean := func(in []string) []string {
		var out []string
		for _, p := range in {
			if p == "" || !filepath.IsAbs(p) {
				continue
			}
			if p = filepath.Clean(p); !slices.Contains(out, p) {
				out = append(out, p)
			}
		}
		return out
	}
	return &ProtectedFiles{home: filepath.Clean(home), files: clean(files), dirs: clean(dirs), globs: clean(globs)}
}

// absClean keeps the absolute paths of in, cleaned.
func absClean(in []string) []string {
	var out []string
	for _, p := range in {
		if p != "" && filepath.IsAbs(p) {
			out = append(out, filepath.Clean(p))
		}
	}
	return out
}

// WithSelf adds adhoc's own state (files and directories) and Claude
// Code's settings (files, plus every path ending in
// claudeSettingsTails) to p, which it returns. It must be called before
// p is used.
func (p *ProtectedFiles) WithSelf(stateFiles, stateDirs, claudeFiles []string) *ProtectedFiles {
	if p == nil {
		return nil
	}
	p.stateFiles, p.stateDirs, p.claudeFiles = absClean(stateFiles), absClean(stateDirs), absClean(claudeFiles)
	p.claudeTails = true
	return p
}

// Role is the reason wording for the protected entry shown names (as
// Match, protectedTarget or describe give it): "controls the remote
// guard", "is adhoc's own state" or "holds Claude Code's hooks and
// permission rules".
func (p *ProtectedFiles) Role(shown string) string {
	if p == nil {
		return roleGuard.text()
	}
	best, bestLen := roleGuard, -1
	for _, e := range p.entries() {
		if e.kind == protTail {
			continue
		}
		k := e.shown
		if (shown == k || strings.HasPrefix(shown, k+" (") || strings.HasPrefix(shown, k+"/")) && len(k) > bestLen {
			best, bestLen = e.role, len(k)
		}
	}
	if bestLen < 0 && p.claudeTails {
		for _, t := range claudeSettingsTails {
			if strings.Contains(shown, strings.TrimPrefix(t, "/")) {
				return roleClaudeSettings.text()
			}
		}
	}
	return best.text()
}

// Files returns the protected files as configured (not symlink-resolved).
func (p *ProtectedFiles) Files() []string {
	if p == nil {
		return nil
	}
	return slices.Clone(p.files)
}

// Dirs returns the protected directories.
func (p *ProtectedFiles) Dirs() []string {
	if p == nil {
		return nil
	}
	return slices.Clone(p.dirs)
}

// Globs returns the protected Include patterns.
func (p *ProtectedFiles) Globs() []string {
	if p == nil {
		return nil
	}
	return slices.Clone(p.globs)
}

// Paths returns every configured entry: files, then directories, then
// patterns.
func (p *ProtectedFiles) Paths() []string {
	if p == nil {
		return nil
	}
	return slices.Concat(p.files, p.dirs, p.globs)
}

// Shown is how reasons name path: ~-shortened under the home directory,
// sanitized.
func (p *ProtectedFiles) Shown(path string) string {
	if p != nil && p.home != "" && p.home != "." && p.home != "/" {
		if path == p.home {
			return "~"
		}
		if rest, ok := strings.CutPrefix(path, p.home+"/"); ok {
			return sanitizeText("~/" + rest)
		}
	}
	return sanitizeText(path)
}

// entries resolves the configured entries once: each as written and with
// symlinks resolved (of the file, or of its parent when it is missing).
func (p *ProtectedFiles) entries() []protEntry {
	p.once.Do(func() {
		role := roleGuard
		add := func(path string, kind protKind, shown string) {
			for _, e := range p.ents {
				if e.path == path && e.kind == kind {
					return
				}
			}
			p.ents = append(p.ents, protEntry{path: path, kind: kind, shown: shown, role: role})
		}
		addFiles := func(files []string) {
			for _, f := range files {
				add(f, protFile, p.Shown(f))
				if r := resolvePath(f); r != "" {
					add(r, protFile, p.Shown(f))
				}
			}
		}
		addDirs := func(dirs []string) {
			for _, d := range dirs {
				add(d, protDir, p.Shown(d))
				if r := resolvePath(d); r != "" {
					add(r, protDir, p.Shown(d))
				}
			}
		}
		addFiles(p.files)
		addDirs(p.dirs)
		for _, g := range p.globs {
			add(g, protGlob, p.Shown(g))
			if r := resolvePath(filepath.Dir(g)); r != "" {
				add(filepath.Join(r, filepath.Base(g)), protGlob, p.Shown(g))
			}
		}
		role = roleAdhocState
		addFiles(p.stateFiles)
		addDirs(p.stateDirs)
		role = roleClaudeSettings
		addFiles(p.claudeFiles)
		if p.claudeTails {
			for _, t := range claudeSettingsTails {
				add(t, protTail, t)
			}
		}
		for _, f := range slices.Concat(p.files, p.stateFiles, p.claudeFiles) {
			if fi, err := os.Stat(f); err == nil && fi.Mode().IsRegular() {
				p.infos = append(p.infos, fi)
				p.named = append(p.named, p.Shown(f))
			}
		}
	})
	return p.ents
}

// sameInode reports a protected file that the existing file abs is (a
// hard link to it, or a symlink resolving to it).
func (p *ProtectedFiles) sameInode(v *fsView, abs string) (string, bool) {
	p.entries()
	if len(p.infos) == 0 {
		return "", false
	}
	fi, err := v.stat(abs)
	if err != nil || !fi.Mode().IsRegular() {
		return "", false
	}
	for i, pf := range p.infos {
		if os.SameFile(fi, pf) {
			return p.named[i], true
		}
	}
	return "", false
}

// MentionedPath reports a protected file or directory whose absolute path
// (or ~/ form) appears in text: program text an interpreter runs
// (python3 -c "open('/home/u/.config/adhoc/hosts.toml', 'w')").
func (p *ProtectedFiles) MentionedPath(text string) (string, bool) {
	if p == nil || text == "" {
		return "", false
	}
	for _, e := range p.entries() {
		if e.kind == protGlob || e.kind == protTail {
			continue
		}
		if strings.Contains(text, e.path) || (strings.HasPrefix(e.shown, "~/") && strings.Contains(text, e.shown)) {
			return e.shown, true
		}
	}
	return "", false
}

// resolvePath is p with symlinks resolved: of p itself when it exists,
// else of its parent directory ("" when neither resolves or nothing
// changes).
func resolvePath(p string) string { return (*fsView)(nil).resolve(p) }

// spellings are the forms of an absolute path a match compares: cleaned,
// and with symlinks resolved.
func spellings(v *fsView, abs string) []string {
	clean := filepath.Clean(abs)
	out := []string{clean}
	for _, p := range []string{clean, abs} {
		if r := v.resolve(p); r != "" && !contains(out, r) {
			out = append(out, r)
		}
		if p == abs || !hasDotDot(abs) {
			break
		}
	}
	return out
}

func (e protEntry) covers(p string) bool {
	switch e.kind {
	case protDir:
		return p == e.path || under(p, e.path)
	case protGlob:
		ok, _ := filepath.Match(e.path, p)
		return ok
	case protTail:
		return strings.HasSuffix(p, e.path)
	}
	return p == e.path
}

// Match reports whether writing the absolute path abs changes a protected
// file, and names that file.
func (p *ProtectedFiles) Match(abs string) (shown string, ok bool) { return p.matchIn(nil, abs) }

// matchIn is Match with v's lookups.
func (p *ProtectedFiles) matchIn(v *fsView, abs string) (shown string, ok bool) {
	if p == nil || !filepath.IsAbs(abs) {
		return "", false
	}
	ents := p.entries()
	for _, s := range spellings(v, abs) {
		for _, e := range ents {
			if e.covers(s) {
				if e.kind == protTail {
					return p.Shown(filepath.Clean(abs)), true
				}
				return e.shown, true
			}
		}
	}
	return p.sameInode(v, abs)
}

// MatchTree is Match for an operation on a whole tree (rm -r, mv, chmod
// -R of a directory): it also reports a protected entry under abs.
func (p *ProtectedFiles) MatchTree(abs string) (shown string, ok bool) {
	return p.matchTreeIn(nil, abs)
}

// matchTreeIn is MatchTree with v's lookups.
func (p *ProtectedFiles) matchTreeIn(v *fsView, abs string) (shown string, ok bool) {
	if shown, ok := p.matchIn(v, abs); ok || p == nil || !filepath.IsAbs(abs) {
		return shown, ok
	}
	ents := p.entries()
	for _, s := range spellings(v, abs) {
		for _, e := range ents {
			path := e.path
			if e.kind == protTail {
				// rm -r proj/.claude: the settings in it go too.
				if strings.HasSuffix(s+"/", filepath.Dir(path)+"/") {
					return p.Shown(filepath.Join(s, filepath.Base(path))), true
				}
				continue
			}
			if e.kind == protGlob {
				path = filepath.Dir(path)
			}
			if path == s || under(path, s) {
				return e.shown, true
			}
		}
	}
	return "", false
}

// MatchPattern reports a protected entry that the absolute glob pattern
// pat (as a shell expands it: rm ~/.config/adhoc/*.toml) may name; with
// tree, also one under a directory it may name.
func (p *ProtectedFiles) MatchPattern(pat string, tree bool) (shown string, ok bool) {
	if p == nil || !filepath.IsAbs(pat) {
		return "", false
	}
	pat = filepath.Clean(pat)
	for _, e := range p.entries() {
		if e.kind == protTail {
			// rm proj/.claude/*.json
			cand := filepath.Join(filepath.Dir(pat), filepath.Base(e.path))
			if m, _ := filepath.Match(pat, cand); m && strings.HasSuffix(cand, e.path) {
				return p.Shown(cand), true
			}
			continue
		}
		if e.kind == protGlob {
			continue
		}
		for q := e.path; q != "/" && q != "."; q = filepath.Dir(q) {
			if m, _ := filepath.Match(pat, q); m && (q == e.path || tree || e.kind == protDir) {
				return e.shown, true
			}
			if !tree && e.kind == protFile {
				break
			}
		}
	}
	return "", false
}

// genericBases are protected base names too common to match without a
// parent directory when the directory of a write is unknown.
var genericBases = map[string]bool{"config": true, "config.toml": true, "settings.json": true, "settings.local.json": true}

// MatchSuffix reports a protected entry whose path ends with tail, for a
// write whose directory is unknown (a relative name after cd "$X", or
// "$HOME/.config/adhoc/hosts.toml"). A tail of only a common base name
// (config, config.toml) does not match; a directory entry matches when
// tail starts with at least its last two path components.
func (p *ProtectedFiles) MatchSuffix(tail string) (shown string, ok bool) {
	if p == nil {
		return "", false
	}
	tail = strings.TrimPrefix(path.Clean("/"+tail), "/")
	if tail == "" || tail == "." {
		return "", false
	}
	for _, e := range p.entries() {
		switch e.kind {
		case protFile:
			if (e.path == tail || strings.HasSuffix(e.path, "/"+tail)) && (strings.Contains(tail, "/") || !genericBases[tail]) {
				return e.shown, true
			}
		case protTail:
			if strings.HasSuffix("/"+tail, e.path) {
				return sanitizeText(tail), true
			}
		case protDir:
			for i := 0; i <= len(tail); i++ {
				if i < len(tail) && tail[i] != '/' {
					continue
				}
				head := tail[:i]
				if strings.Contains(head, "/") && strings.HasSuffix(e.path, "/"+head) {
					return e.shown, true
				}
			}
		}
	}
	return "", false
}

// MatchTreeSuffix is MatchSuffix for a directory tree: a protected entry
// whose path has tail as a whole run of names (tail "adhoc" or ".ssh"
// holds ~/.config/adhoc/hosts.toml or ~/.ssh/config).
func (p *ProtectedFiles) MatchTreeSuffix(tail string) (shown string, ok bool) {
	if p == nil {
		return "", false
	}
	tail = strings.TrimPrefix(path.Clean("/"+tail), "/")
	if tail == "" || tail == "." {
		return "", false
	}
	for _, e := range p.entries() {
		if strings.Contains(e.path+"/", "/"+tail+"/") {
			return e.shown, true
		}
	}
	return "", false
}

// MentionedIn reports a protected file whose base name appears in text
// (for hook input the guard cannot parse); common base names do not
// count.
func (p *ProtectedFiles) MentionedIn(text string) (shown string, ok bool) {
	if p == nil {
		return "", false
	}
	for _, f := range p.files {
		if b := filepath.Base(f); !genericBases[b] && strings.Contains(text, b) {
			return p.Shown(f), true
		}
	}
	for _, d := range p.dirs {
		if strings.Contains(text, d) {
			return p.Shown(d), true
		}
	}
	for _, f := range p.stateFiles {
		if b := filepath.Base(f); strings.Contains(text, b) {
			return p.Shown(f), true
		}
	}
	for _, d := range p.stateDirs {
		if strings.Contains(text, d) || strings.Contains(text, "ctl.sock") {
			return p.Shown(d), true
		}
	}
	if p.claudeTails {
		for _, t := range claudeSettingsTails {
			if strings.Contains(text, strings.TrimPrefix(t, "/")) {
				return sanitizeText(strings.TrimPrefix(t, "/")), true
			}
		}
	}
	return "", false
}

// GuardInputFiles returns the files the guard reads for the user's
// environment: p.ConfigFile (honouring ADHOC_CONFIG and ADHOC_HOME), the
// ssh config and hosts.toml InventoryPaths names (ADHOC_SSH_CONFIG,
// ADHOC_HOSTS), every file the ssh config Includes and each Include
// pattern, the hosts cache, and the plugin directory (p.PluginDir and
// $CLAUDE_PLUGIN_ROOT). The ssh config is parsed to find its Includes;
// when that or InventoryPaths fails, the set still holds the rest and
// the error is returned too.
func GuardInputFiles(p paths.Paths, getenv func(string) string) (*ProtectedFiles, error) {
	sshConfig, hostsTOML, err := InventoryPaths(p, getenv)
	var sources, globs []string
	if err == nil && sshConfig != "" {
		home := p.Home
		if home == "" {
			home, _ = os.UserHomeDir()
		}
		sc, perr := parseSSHConfig(sshConfig, home)
		if perr == nil {
			sources, globs = sc.files, sc.globs
		} else {
			err = perr
		}
	}
	return ProtectedFor(p, getenv, sshConfig, hostsTOML, sources, globs), err
}

// ProtectedFor builds the protected set from known inventory sources
// (e.g. the hosts cache's Sources and Globs) without parsing the ssh
// config.
func ProtectedFor(p paths.Paths, getenv func(string) string, sshConfig, hostsTOML string, sources, globs []string) *ProtectedFiles {
	files := []string{p.ConfigFile, hostsTOML, sshConfig}
	files = append(files, sources...)
	if p.StateDir != "" {
		files = append(files, HostsCacheFile(p.StateDir))
	}
	dirs := []string{p.PluginDir}
	if getenv != nil {
		dirs = append(dirs, getenv("CLAUDE_PLUGIN_ROOT"))
	}
	// The plugin's bin/adhoc is a symlink to the adhoc executable: that
	// program is the guard, so replacing it disables every check.
	for _, d := range dirs {
		if d == "" {
			continue
		}
		if exe, err := filepath.EvalSymlinks(filepath.Join(d, "bin", "adhoc")); err == nil {
			files = append(files, exe)
		}
	}
	set := NewProtectedFiles(p.Home, files, dirs, globs)
	var state, claude []string
	if p.DBFile != "" {
		state = append(state, p.DBFile, p.DBFile+"-wal", p.DBFile+"-shm", p.DBFile+"-journal")
	}
	state = append(state, p.SpoolFile)
	if p.ClaudeHome != "" {
		claude = append(claude, filepath.Join(p.ClaudeHome, "settings.json"), filepath.Join(p.ClaudeHome, "settings.local.json"))
	}
	return set.WithSelf(state, []string{p.RuntimeDir}, claude)
}

// CheckFileWrite is the guard's decision on a file tool (Edit, Write,
// MultiEdit, NotebookEdit) writing path (relative to cwd): ask when it is
// a protected file, deny when unattended, allow otherwise.
func CheckFileWrite(path, cwd string, prot *ProtectedFiles, unattended bool) Decision {
	if path == "" || prot == nil {
		return Decision{Action: ActionAllow}
	}
	var shown, abs string
	var ok bool
	switch {
	case strings.HasPrefix(path, "~/"):
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			abs = filepath.Join(home, path[2:])
		}
	case filepath.IsAbs(path):
		abs = path
	case filepath.IsAbs(cwd):
		abs = filepath.Join(cwd, path)
	default:
		shown, ok = prot.MatchSuffix(path)
	}
	var role string
	if abs != "" {
		if shown, ok = prot.Match(abs); ok {
			role = prot.Role(shown)
			shown = prot.describe(abs, shown)
		}
	} else if ok {
		role = prot.Role(shown)
	}
	if !ok {
		return Decision{Action: ActionAllow}
	}
	return protectedDecision(shown, role, unattended)
}

// protectedDecision is the decision on a file tool writing the protected
// file shown.
func protectedDecision(shown, role string, unattended bool) Decision {
	d := Decision{Action: ActionAsk, Pattern: PatternGuardInput,
		Reason: sanitizeText("adhoc guard: " + shown + " " + role + "; confirm this change.")}
	if unattended {
		d.Action = ActionDeny
		d.Reason = sanitizeText("adhoc guard: unattended session, so not run: " + shown + " " + role +
			"; change it from an interactive session.")
	}
	d.Findings = []string{sanitizeText("changes " + shown + ", which " + role)}
	return d
}

// literalTail is the literal path after the last expansion of a word the
// guard could not resolve ("$HOME/.config/adhoc/hosts.toml" →
// ".config/adhoc/hosts.toml"); "" when no "/" follows the expansion.
func literalTail(text string) string {
	i := strings.LastIndexAny(text, "$`)}")
	if i < 0 {
		return ""
	}
	rest := text[i+1:]
	j := strings.IndexByte(rest, '/')
	if j < 0 {
		return ""
	}
	return strings.TrimPrefix(path.Clean("/"+rest[j+1:]), "/")
}

// protectedTarget reports whether the word w, a path the command writes
// (tree: the whole tree under it), names a protected file.
func (g *guardRun) protectedTarget(w eword, tree bool) (string, bool) {
	p := g.protected
	if p == nil {
		return "", false
	}
	if w.dynamic {
		if tail := literalTail(w.text); tail != "" {
			if shown, ok := p.MatchSuffix(tail); ok {
				return shown, true
			}
		}
		// ~/.config/adhoc/${X:-}hosts.toml: each expansion may be
		// anything within its path component.
		if pat := dynamicGlob(w.text); pat != "" && strings.Trim(pat, "*/") != "" {
			cands, _ := g.execCandidates(pat)
			for _, c := range cands {
				if shown, ok := p.MatchPattern(c, tree); ok {
					return shown, true
				}
			}
		}
		return "", false
	}
	t := w.text
	if t == "" || t == "-" || harmlessTargets[t] {
		return "", false
	}
	cands, known := g.execCandidates(t)
	if !known && !filepath.IsAbs(t) {
		if shown, ok := p.MatchSuffix(t); ok {
			return shown, true
		}
		for _, tail := range g.dirTails {
			if shown, ok := p.MatchSuffix(tail + "/" + t); ok {
				return shown, true
			}
		}
	}
	glob := strings.ContainsAny(t, "*?[")
	for _, c := range cands {
		rest, made, unknown := g.dotDotTarget(c)
		if unknown && rest != "" {
			// ln -s /mnt lk && echo x > lk/../home/u/.config/adhoc/x: the
			// directory ".." leaves is not known, so the literal path
			// after it is matched as for a dynamic target.
			if shown, ok := p.MatchSuffix(rest); ok {
				return shown, true
			}
		}
		if unknown && tree {
			// rm -rf lk/../adhoc, chmod -R 000 lk/..: a tree that may
			// hold guard inputs.
			if rest == "" {
				return sanitizeText(t), true
			}
			if shown, ok := p.MatchTreeSuffix(rest); ok {
				return shown, true
			}
		}
		if made != "" {
			// mkdir -p lk/../nd && echo x > lk/../nd/../x: x is in lk's
			// parent once nd is made.
			var shown string
			var ok bool
			switch {
			case glob:
				shown, ok = p.MatchPattern(made, tree)
			case tree:
				shown, ok = p.matchTreeIn(g.fs, made)
			default:
				shown, ok = p.matchIn(g.fs, made)
			}
			if ok {
				return p.describe(made, shown), true
			}
			if rest != "" && g.dotDotLinkRisk() {
				if shown, ok := p.MatchSuffix(rest); ok {
					return shown, true
				}
			}
		}
		var shown string
		var ok bool
		switch {
		case glob:
			shown, ok = p.MatchPattern(c, tree)
		case tree:
			shown, ok = p.matchTreeIn(g.fs, c)
		default:
			shown, ok = p.matchIn(g.fs, c)
		}
		if ok {
			return p.describe(c, shown), true
		}
	}
	return "", false
}

// describe names the file a write changes: the protected entry shown, or,
// when the entry is a directory or an Include pattern holding the target,
// the target with the entry in parentheses.
func (p *ProtectedFiles) describe(target, shown string) string {
	t := p.Shown(filepath.Clean(target))
	switch {
	case t == shown:
		return shown
	case strings.HasPrefix(t, shown+"/"):
		return t + " (in " + shown + ")"
	}
	if ok, _ := filepath.Match(shown, t); ok {
		return t + " (matches " + shown + ")"
	}
	return shown
}

// protect records a write to a protected file.
func (g *guardRun) protect(shown, cmd string) {
	g.add(finding{kind: findProtected, pattern: PatternGuardInput, cmd: cmd, path: shown})
}

// protectedRedirs checks the redirections of a local command (cmd as
// typed, for the reason) for writes to protected files, and in a flow
// worker for writes to Claude configuration or git internals.
func (g *guardRun) protectedRedirs(rs []eredir, cmd string) {
	if g.protected == nil && !g.flowMode {
		return
	}
	var ts []writeTarget
	for _, r := range rs {
		switch r.op {
		case ">", ">>", ">|", "<>", "&>", "&>>":
		case ">&":
			if isDigits(r.target) || r.target == "-" {
				continue
			}
		default:
			continue
		}
		ts = append(ts, writeTarget{w: eword{text: r.target, dynamic: r.dynamic}, cmd: strings.TrimSpace(cmd + " " + r.op + " " + r.target)})
	}
	g.checkWriteTargets(ts)
}

// writeTarget is a path a local command writes (tree: it may write
// anything under it).
type writeTarget struct {
	w    eword
	tree bool
	cmd  string // the command, for the reason
}

// editors are interactive editors: an operand naming a protected file is
// a write.
var editors = setOf("vi", "vim", "nvim", "ex", "ed", "nano", "emacs", "micro", "pico", "gvim", "vimdiff", "sudoedit", "rvim", "joe", "mcedit", "kak", "hx", "code")

// fileReaders only read the files their arguments name: a protected file
// among them is no write.
var fileReaders = setOf("cat", "tac", "less", "more", "most", "head", "tail", "grep", "egrep", "fgrep", "zgrep",
	"rg", "ag", "ack", "diff", "colordiff", "cmp", "comm", "wc", "stat", "ls", "exa", "eza", "lsd", "file",
	"md5sum", "sha1sum", "sha224sum", "sha256sum", "sha384sum", "sha512sum", "b2sum", "cksum", "sum", "bat",
	"batcat", "jq", "yq", "readlink", "realpath", "basename", "dirname", "test", "[", "[[", "echo", "printf",
	"od", "hexdump", "strings", "nl", "column", "fold", "fmt", "expand", "unexpand", "tr", "cut", "paste",
	"join", "look", "du", "df", "tree", "namei", "getfacl", "lsattr", "source", ".", "cd", "pushd", "popd",
	"type", "which", "whereis", "ssh", "sftp", "mosh", "view", "true", "false", ":", "export", "local",
	"declare", "typeset", "readonly", "read", "unset", "eval", "trap", "alias", "unalias", "set", "shopt",
	"if", "then", "else", "elif", "fi", "do", "done", "while", "until", "for", "case", "esac", "!", "{", "}",
	"sort", "uniq", "xxd", "awk", "gawk", "mawk", "nawk", "sed", "perl", "tee", "dd", "cp", "mv", "ln",
	"install", "rsync", "rm", "unlink", "shred", "srm", "wipe", "truncate", "chmod", "chown", "chgrp",
	"chattr", "setfacl", "find", "tar", "bsdtar", "unzip", "scp", "git", "curl", "wget", "base64", "base32",
	"basenc", "openssl", "zip", "7z", "7za", "7zr", "cpio", "gzip", "gunzip", "pigz", "bzip2", "bunzip2",
	"pbzip2", "xz", "unxz", "lzma", "unlzma", "zstd", "unzstd", "lz4", "brotli", "compress")

// wrapperNames are the commands run() unwraps: their arguments are
// another command, checked at the next stage.
var wrapperNames = setOf("sudo", "doas", "env", "nice", "nohup", "setsid", "chronic", "unbuffer", "busybox",
	"toybox", "catchsegv", "torsocks", "tsocks", "builtin", "caffeinate", "proxychains", "proxychains4",
	"stdbuf", "ionice", "chrt", "taskset", "numactl", "time", "timeout", "command", "exec", "sshpass",
	"strace", "ltrace", "nsenter", "chroot", "systemd-run", "flock", "watch", "script", "pkexec", "firejail",
	"fakeroot", "unshare", "faketime", "su", "runuser", "sg", "xargs", "parallel", "ip", "uv", "poetry", "pipenv",
	"pdm", "hatch", "rye", "conda", "mamba", "micromamba", "pixi")

// gitReaders are git subcommands that do not write the paths they name.
var gitReaders = setOf("diff", "show", "log", "blame", "annotate", "status", "ls-files", "grep", "cat-file",
	"add", "shortlog", "whatchanged", "check-ignore", "ls-tree", "rev-parse", "describe")

// protectedWrite checks a local command (at each unwrap stage) for writes
// to protected files and, in a flow worker, to Claude configuration and
// git internals (writeTargets).
func (g *guardRun) protectedWrite(name string, args []eword, env *evalEnv) {
	if g.protected == nil && !g.flowMode {
		return
	}
	g.checkWriteTargets(g.writeTargets(name, args, env))
	if !isCodeRunner(name) && name != "sed" {
		return
	}
	text, cmd := joinText(args), strings.TrimSpace(name+" "+joinText(args))
	switch i := interpScriptArg(name, args); {
	case name == "sed":
		text = sedScripts(args)
		if shown, ok := g.protected.MentionedPath(text); ok {
			g.protect(shown, cmd)
		}
	case isInterpreter(name) && i >= 0:
		// python3 tool.py ARGS: the script's text decides (interpScript);
		// a protected path among its arguments asks only when the script
		// may write (or cannot be read, or uses its arguments in a way
		// not known to be read-only).
		if ts := argTargets(args[i+1:], cmd); g.anyWriteTarget(ts) && g.scriptMayWrite(args[i]) {
			g.checkWriteTargets(ts)
		}
		text = joinText(args[:i])
	default:
		text = programText(name, args, text)
		g.programProtected(text, cmd, nil)
		switch fam := interpFamily(name); {
		case fam == "awk" || fam == "gawk" || fam == "mawk" || fam == "nawk":
			// the input files are read (gawk -i inplace: writeTargets)
		case !isInterpreter(name) || mayWrite(text) || argvMayWrite(text):
			// python3 -c CODE FILE that may write; a code runner whose
			// script the guard does not read (deno, Rscript ...): any
			// path argument, as for any other program.
			g.checkWriteTargets(argTargets(args, cmd))
		}
	}
	if g.flowMode {
		g.flowConfigText(name, text)
	}
}

// argTargets are the path arguments of a command as write targets.
func argTargets(args []eword, cmd string) []writeTarget {
	var out []writeTarget
	for _, w := range pathArgs(args) {
		out = append(out, writeTarget{w: w, cmd: cmd})
	}
	return out
}

// programProtected asks when program text (python3 -c, awk, a followed
// interpreter script f, nil for inline text) names a protected file, by
// its path or as joined path components (Path.home() / '.ssh' /
// 'config'), in a statement that is not known to be read-only, directly
// or through what is derived from it (unsafeProgramUse, v0.10.1:
// fail-closed). Reading hosts.toml or ~/.ssh/config and writing another
// file stays allowed; the reason names the statement.
func (g *guardRun) programProtected(text, cmd string, f *scriptFrame) {
	if g.protected == nil {
		return
	}
	if db := g.protected.stateDB(); db != "" && strings.Contains(text, filepath.Base(db)) &&
		dbConnectRE.MatchString(text) && !dbReadOnlyRE.MatchString(text) {
		// sqlite3.connect('.../adhoc.db').execute('delete ...'): a
		// database connection may write whatever its statements say.
		g.protect(g.protected.Shown(db), cmd)
		return
	}
	shown, line, ok := unsafeProgramUse(text, func(stmt string) (string, bool) {
		if s, ok := g.protected.MentionedPath(stmt); ok {
			return s, true
		}
		return g.protected.MentionedJoined(stmt)
	}, "")
	if !ok {
		return
	}
	if f != nil {
		saved := f.line
		f.line = line
		defer func() { f.line = saved }()
	}
	g.protect(shown, cmd)
}

// dbConnectRE is program text that opens a database (or a file);
// dbReadOnlyRE one that opens it read-only.
var (
	dbConnectRE  = regexp.MustCompile(`\b(?:sqlite3?\.connect|connect|Database|open)\s*\(`)
	dbReadOnlyRE = regexp.MustCompile(`mode=ro\b|immutable=1|readonly\s*[:=]\s*(?:true|True|1)|SQLITE_OPEN_READONLY`)
)

// stateDB is adhoc's database among the protected state files ("" =
// none).
func (p *ProtectedFiles) stateDB() string {
	if p == nil {
		return ""
	}
	for _, f := range p.stateFiles {
		if strings.HasSuffix(f, ".db") {
			return f
		}
	}
	return ""
}

// sqliteValueOpts are sqlite3's options that take a value.
var sqliteValueOpts = setOf("cmd", "init", "separator", "newline", "nullvalue", "vfs", "maxsize", "mmap", "heap",
	"nonce", "escape", "A")

// sqliteWrites returns the database a sqlite3 command line may write: its
// first operand, unless -readonly is given, the URI asks for mode=ro or
// immutable=1, or every SQL statement it is given (operands and -cmd) is
// read-only (sqliteReadOnly). With no statement (an interactive shell, or
// SQL on stdin) the database counts as written.
func sqliteWrites(args []eword) []eword {
	var db *eword
	var sql []eword
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a.dynamic && db == nil {
			return []eword{a}
		}
		if db == nil && strings.HasPrefix(a.text, "-") && len(a.text) > 1 {
			name := strings.TrimLeft(a.text, "-")
			switch {
			case name == "readonly":
				return nil
			case name == "lookaside" || name == "pagecache":
				i += 2
			case sqliteValueOpts[name] && i+1 < len(args):
				if name == "cmd" {
					sql = append(sql, args[i+1])
				}
				i++
			}
			continue
		}
		if db == nil {
			w := a
			db = &w
			continue
		}
		sql = append(sql, a)
	}
	if db == nil {
		return nil
	}
	path := db.text
	if rest, ok := strings.CutPrefix(path, "file:"); ok {
		var q string
		path, q, _ = strings.Cut(rest, "?")
		if strings.Contains(q, "mode=ro") || strings.Contains(q, "immutable=1") {
			return nil
		}
	}
	if len(sql) > 0 && sqliteReadOnly(sql) {
		return nil
	}
	return []eword{{text: path, dynamic: db.dynamic}}
}

// sqliteReadPragmas are pragmas that only report.
var sqliteReadPragmas = setOf("table_info", "table_xinfo", "table_list", "index_list", "index_info", "index_xinfo",
	"foreign_key_list", "database_list", "schema_version", "user_version", "journal_mode", "page_count", "page_size",
	"integrity_check", "quick_check", "compile_options", "function_list", "collation_list", "freelist_count")

// sqliteReadDots are sqlite3 dot commands that only read or set output
// formatting.
var sqliteReadDots = setOf(".schema", ".tables", ".dump", ".indexes", ".indices", ".headers", ".header", ".mode",
	".width", ".timer", ".databases", ".help", ".show", ".separator", ".print", ".stats", ".eqp", ".explain",
	".fullschema", ".dbinfo", ".nullvalue", ".changes", ".echo", ".bail")

// sqliteWriteWordRE is a word of SQL that changes a database.
var sqliteWriteWordRE = regexp.MustCompile(`(?i)\b(?:insert|update|delete|replace|drop|alter|create|attach|detach|vacuum|reindex|analyze|begin|commit|savepoint|release|rollback|load_extension|writefile|edit)\b`)

// sqliteReadOnly reports whether every statement of sql (sqlite3's SQL
// operands) only reads: SELECT, WITH ... SELECT, EXPLAIN, a reporting
// pragma without "=", or a reading dot command.
func sqliteReadOnly(sql []eword) bool {
	for _, w := range sql {
		if w.dynamic {
			return false
		}
		for _, st := range strings.Split(w.text, ";") {
			st = strings.TrimSpace(st)
			if st == "" {
				continue
			}
			low := strings.ToLower(st)
			first := strings.Fields(low)[0]
			switch {
			case strings.HasPrefix(first, "."):
				if !sqliteReadDots[first] {
					return false
				}
			case first == "select" || first == "with" || first == "explain" || first == "values":
				if sqliteWriteWordRE.MatchString(low) {
					return false
				}
			case first == "pragma":
				name := strings.TrimSpace(strings.TrimPrefix(low, "pragma"))
				if strings.Contains(name, "=") {
					return false
				}
				if i := strings.IndexAny(name, "( "); i >= 0 {
					name = name[:i]
				}
				if j := strings.LastIndexByte(name, '.'); j >= 0 {
					name = name[j+1:]
				}
				if !sqliteReadPragmas[name] {
					return false
				}
			default:
				return false
			}
		}
	}
	return true
}

// codeStmt is a statement of program text and the line it starts on.
type codeStmt struct {
	line int
	text string
}

// docStartRE is a line that starts a Python docstring (or any
// triple-quoted string standing as a statement of its own).
var docStartRE = regexp.MustCompile(`^\s*[rRuU]?("""|''')`)

// docstringLines marks the lines of program text that belong to a
// triple-quoted string standing alone as a statement (a docstring, or any
// such no-op string): its prose ("Requires: pip install paramiko") is no
// code. Only one that starts a statement counts: not inside brackets
// (an argument, a parenthesised value), not after a line that continues
// (a trailing backslash, =, an operator, a comma), and with nothing but a
// comment after its closing quotes (""".format(...) is a value). The
// other triple-quoted strings are followed through, so a closing """ is
// never taken for an opening one (v0.10.1).
func docstringLines(lines []string) []bool {
	doc := make([]bool, len(lines))
	depth := 0    // open brackets
	cont := false // the previous line continues onto this one
	var tq string // the closing quotes of a triple-quoted string that is code, being read
	var b []byte  // the code of the current line outside strings (for cont)
	for i := 0; i < len(lines); i++ {
		l := lines[i]
		j := 0
		if tq != "" {
			k := strings.Index(l, tq)
			if k < 0 {
				continue // still inside the string
			}
			j, tq = k+len(tq), ""
		} else if m := docStartRE.FindStringSubmatchIndex(l); m != nil && depth == 0 && !cont {
			q := l[m[2]:m[3]]
			end, last := -1, i
			if k := strings.Index(l[m[3]:], q); k >= 0 {
				end = m[3] + k + len(q)
			} else {
				for last = i + 1; last < len(lines); last++ {
					if k := strings.Index(lines[last], q); k >= 0 {
						end = k + len(q)
						break
					}
				}
			}
			if end >= 0 && last < len(lines) {
				if rest := strings.TrimSpace(lines[last][end:]); rest == "" || strings.HasPrefix(rest, "#") {
					for k := i; k <= last; k++ {
						doc[k] = true
					}
					i = last
					cont = false
					continue
				}
			}
		}
		// Code: follow strings, brackets and comments to the end of the line.
		b = b[:0]
		for ; j < len(l); j++ {
			c := l[j]
			switch {
			case c == '#':
				j = len(l)
				continue
			case c == '"' || c == '\'':
				if strings.HasPrefix(l[j:], strings.Repeat(string(c), 3)) {
					q := strings.Repeat(string(c), 3)
					k := strings.Index(l[j+3:], q)
					if k < 0 {
						tq = q
						j = len(l)
						continue
					}
					j += 3 + k + 2
					b = append(b, 's')
					continue
				}
				for j++; j < len(l) && l[j] != c; j++ {
					if l[j] == '\\' {
						j++
					}
				}
				b = append(b, 's')
				continue
			case c == '(' || c == '[' || c == '{':
				depth++
			case c == ')' || c == ']' || c == '}':
				if depth > 0 {
					depth--
				}
			}
			if c != ' ' && c != '\t' && c != '\r' {
				b = append(b, c)
			}
		}
		if tq != "" {
			continue
		}
		cont = len(b) > 0 && strings.IndexByte(`\=+-*/%,|&<>`, b[len(b)-1]) >= 0
	}
	return doc
}

// codeStatements splits program text into statements: comment lines (#,
// //) and docstrings dropped, lines joined while a bracket is open (a call
// over several lines), and ; outside quotes and brackets ending one.
func codeStatements(text string) []codeStmt {
	lines := strings.Split(text, "\n")
	doc := docstringLines(lines)
	var out []codeStmt
	var cur strings.Builder
	start, depth := 0, 0
	flush := func() {
		if t := strings.TrimSpace(cur.String()); t != "" {
			out = append(out, codeStmt{line: start + 1, text: t})
		}
		cur.Reset()
	}
	for i, l := range lines {
		t := strings.TrimSpace(l)
		if doc[i] || (depth == 0 && (strings.HasPrefix(t, "#") || strings.HasPrefix(t, "//"))) {
			continue
		}
		if cur.Len() == 0 {
			start = i
		}
		var quote byte
		for j := 0; j < len(l); j++ {
			c := l[j]
			switch {
			case quote != 0:
				if c == '\\' {
					j++
				} else if c == quote {
					quote = 0
				}
				cur.WriteByte(c)
				continue
			case c == '"' || c == '\'' || c == '`':
				quote = c
			case c == '(' || c == '[' || c == '{':
				depth++
			case c == ')' || c == ']' || c == '}':
				if depth > 0 {
					depth--
				}
			case c == ';' && depth == 0:
				flush()
				start = i
				continue
			}
			cur.WriteByte(c)
		}
		if depth > 0 && cur.Len() < 8192 {
			cur.WriteByte('\n')
			continue
		}
		depth = 0
		flush()
	}
	flush()
	return out
}

// stmtAssignRE is an assignment statement and the variable it assigns
// (HOSTS = ..., const p = ..., my $p = ..., X: Path = ...).
var stmtAssignRE = regexp.MustCompile(`^(?:(?:const|let|var|my|our|local|export)\s+)?[$@]?([A-Za-z_]\w*)\s*(?::\s*[\w.\[\]]+\s*)?=[^=]`)

// readCallRE is a call that reads a file or parses its content: a
// variable assigned from it holds content, not the path.
var readCallRE = regexp.MustCompile(`\b(?:open|read\w*|load\w*|from_\w+|parse\w*|safe_load|check_output|getoutput)\s*\(`)

// writtenMention walks the statements of program text and returns the
// first path mention(stmt) names in a statement that may write
// (stmtMayWrite), directly or through a variable assigned from it in an
// earlier statement, with the line of the writing statement.
func writtenMention(text string, mention func(stmt string) (string, bool)) (string, int, bool) {
	type tainted struct {
		re    *regexp.Regexp
		shown string
	}
	var vars []tainted
	for _, st := range codeStatements(text) {
		shown, hit := mention(st.text)
		writes := stmtMayWrite(st.text)
		if hit && writes {
			return shown, st.line, true
		}
		if writes {
			for _, v := range vars {
				if v.re.MatchString(st.text) {
					return v.shown, st.line, true
				}
			}
		}
		if hit && len(vars) < 16 {
			if m := stmtAssignRE.FindStringSubmatch(st.text); m != nil {
				if _, rhs, _ := strings.Cut(st.text, "="); !readCallRE.MatchString(rhs) {
					vars = append(vars, tainted{re: regexp.MustCompile(`\b` + m[1] + `\b`), shown: shown})
				}
			}
		}
	}
	return "", 0, false
}

// shellWriteRE is a writing shell command at the start of a string
// literal (os.system('cp x ~/.ssh/config'), ['tee', path]).
var shellWriteRE = regexp.MustCompile(`^(?:sudo\s+)?(?:cp|mv|rm|ln|tee|install|sponge|truncate|sed\s+-i)\s|[;&|]\s*(?:sudo\s+)?(?:cp|mv|rm|ln|tee|install|sponge|truncate)\s`)

// stmtMayWrite reports whether one statement of program text may write a
// file: a write mode, a write/rename/remove call (codeWriteRE), or a
// string literal (or the literals of an argument list joined) that is a
// writing shell command.
func stmtMayWrite(stmt string) bool {
	if codeWriteRE.MatchString(stmt) {
		return true
	}
	lits := lineLiterals(stmt)
	for _, l := range lits {
		if shellWriteRE.MatchString(l) {
			return true
		}
	}
	return len(lits) > 1 && shellWriteRE.MatchString(strings.Join(lits, " "))
}

// mayWrite reports whether program text may write a file: one of its
// statements may (comments and docstrings do not count).
func mayWrite(text string) bool {
	for _, st := range codeStatements(text) {
		if stmtMayWrite(st.text) {
			return true
		}
	}
	return false
}

// scriptMayWrite reports whether the interpreter script w may write
// files: its text has a write call, or it cannot be read.
func (g *guardRun) scriptMayWrite(w eword) bool {
	if w.dynamic {
		return true
	}
	cands, known := g.execCandidates(w.text)
	if !known {
		return true
	}
	for _, c := range cands {
		r := g.readExec(c)
		switch r.kind {
		case readMissing:
			continue
		case readText, readScan:
			// A write anywhere, or the arguments used in a way not known
			// to be read-only (open(sys.argv[1], mode), a helper of a
			// local module given them).
			if mayWrite(r.text) || argvMayWrite(r.text) {
				return true
			}
		default:
			return true
		}
	}
	return false
}

// codeWriteRE finds program text that may write a file: a write mode
// string, a write/rename/remove call of the common languages, a
// redirection to a path, sed -i. A writing shell command counts only in a
// string literal (stmtMayWrite), so prose ("pip install paramiko") does
// not.
var codeWriteRE = regexp.MustCompile(`(?i)` + strings.Join([]string{
	`,\s*(?:mode\s*=\s*)?[rbu]?['"][rbt]*[wax+]`,
	`['"]\+?>{1,2}`,
	`>>?\s*['"]?(?:[~/$]|\w+/)`,
	`\bwrite(?:_text|_bytes|lines|FileSync|File|Sync|v)?\s*\(`,
	`\bappendFile(?:Sync)?\b`, `\bcreateWriteStream\b`, `\bcopyFile(?:Sync)?\b`, `\bfile_put_contents\b`,
	`\bf(?:write|puts)\s*\(`, `\bshutil\.`, `\bFileUtils\.`, `\bFile\.(?:write|open|delete|unlink|rename|symlink|chmod)`,
	`\bIO\.write`, `\bos\.(?:remove|unlink|rename|replace|chmod|chown|symlink|link|truncate|rmdir|removedirs)\b`,
	`\.(?:unlink|rename|touch|chmod|symlink_to|hardlink_to|rmdir)\s*\(`,
	`\b(?:unlink|rename|rmSync|unlinkSync|renameSync|rmdirSync|truncateSync|sysopen|truncate|chmod)\b`,
	`\bsed\s+-i`, `\bopen\s+\S+\s+[wa]\b`,
}, "|"))

// MentionedJoined reports a protected file or directory under the home
// directory whose home-relative path appears in program text when the
// string literals of a line are joined as path components:
// Path.home() / '.config' / 'adhoc' / 'hosts.toml',
// os.path.join(os.environ['HOME'], '.ssh', 'config').
func (p *ProtectedFiles) MentionedJoined(text string) (string, bool) {
	if p == nil || p.home == "" || p.home == "/" {
		return "", false
	}
	var joined []string
	for _, l := range strings.Split(text, "\n") {
		if lits := lineLiterals(l); len(lits) > 0 {
			joined = append(joined, path.Clean("/"+strings.Join(lits, "/")))
		}
	}
	if len(joined) == 0 {
		return "", false
	}
	all := strings.Join(joined, "\n") + "\n"
	for _, e := range p.entries() {
		if e.kind == protGlob {
			continue
		}
		rel, ok := strings.CutPrefix(e.path, p.home+"/")
		if !ok || rel == "" {
			continue
		}
		for i := 0; ; {
			j := strings.Index(all[i:], "/"+rel)
			if j < 0 {
				break
			}
			end := i + j + 1 + len(rel)
			if c := all[end]; c == '/' || c == '\n' || !(c == '.' || c == '_' || c == '-' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
				return e.shown, true
			}
			i = end
		}
	}
	return "", false
}

// anyWriteTarget reports whether checkWriteTargets would record one of ts.
func (g *guardRun) anyWriteTarget(ts []writeTarget) bool {
	for _, t := range ts {
		if g.protected != nil {
			if _, ok := g.protectedTarget(t.w, t.tree); ok {
				return true
			}
		}
		if g.flowMode && g.flowConfigWrite(t.w) != "" {
			return true
		}
	}
	return false
}

// checkWriteTargets records the protected and (flow) Claude-config
// writes among ts.
func (g *guardRun) checkWriteTargets(ts []writeTarget) {
	if g.protected != nil {
		for _, t := range ts {
			if shown, ok := g.protectedTarget(t.w, t.tree); ok {
				g.protect(shown, t.cmd)
				break
			}
		}
	}
	if g.flowMode {
		for _, t := range ts {
			if pat := g.flowConfigWrite(t.w); pat != "" {
				g.add(finding{kind: findLocal, pattern: PatternLocal + pat, cmd: t.cmd})
				break
			}
		}
	}
}

// writeTargets returns the paths a local command writes: tee, sed -i,
// perl -i, cp/install/ln/rsync destinations (and the sources of a hard or
// symbolic link, cp -l and rsync --link-dest, which share or point at the
// file), mv destinations and sources, rm/unlink/truncate/shred,
// chmod/chown/chgrp, dd of=, curl -o, wget -O, sort -o, tar -f/-C,
// unzip -d, find -delete/-exec, editors; and for any other command that is
// not known to only read (fileReaders) every path argument (patch, sponge,
// touch, mkdir, a program of its own). A destination the guard cannot
// resolve ($b) only counts when its literal parts name a protected file.
func (g *guardRun) writeTargets(name string, args []eword, env *evalEnv) []writeTarget {
	cmd := strings.TrimSpace(name + " " + joinText(args))
	var out []writeTarget
	add := func(ws []eword, tree bool) {
		for _, w := range ws {
			out = append(out, writeTarget{w: w, tree: tree, cmd: cmd})
		}
	}
	switch {
	case name == "tee" || name == "sponge":
		add(operandsWith(args, "", nil), false)
	case name == "sed":
		add(sedInPlaceFiles(args), false)
	case name == "perl":
		add(perlInPlaceFiles(args), false)
	case name == "cp" || name == "install" || name == "ln" || name == "rsync" || name == "mv":
		var ops []eword
		switch name {
		case "cp", "mv", "ln":
			ops = operandsWith(args, "St", []string{"--suffix", "--target-directory"})
		case "install":
			ops = operandsWith(args, "gmoSt", []string{"--group", "--mode", "--owner", "--suffix", "--target-directory", "--strip-program"})
		case "rsync":
			ops = operandsWith(args, "efBTMT", []string{"--rsh", "--filter", "--exclude", "--include", "--exclude-from",
				"--include-from", "--files-from", "--block-size", "--temp-dir", "--compare-dest", "--copy-dest",
				"--link-dest", "--partial-dir", "--log-file", "--password-file", "--port", "--remote-option", "--chmod", "--rsync-path"})
		}
		add(g.copyDests(name, args, ops), true)
		srcs := ops
		if targetDirOpt(name, args) == nil && len(ops) > 1 {
			srcs = ops[:len(ops)-1]
		}
		switch {
		case name == "mv":
			add(srcs, true)
		case name == "ln" && (hasOpt(args, "-s", "--symbolic") || shortFlag(args, 's')):
			// A symlink to a protected file or a directory holding one:
			// a later write through it on the same line is not resolved.
			if len(ops) > 1 || targetDirOpt(name, args) != nil {
				add(srcs, true)
			}
		case name == "ln" && len(ops) > 0:
			add(srcs, false) // a hard link shares the protected file
		case name == "cp" && (hasOpt(args, "--link") || shortFlag(args, 'l')) && len(ops) > 1:
			add(srcs, recursiveFlag(args, true) || shortFlag(args, 'a'))
		case name == "rsync":
			add(optArgs(args, nil, []string{"--link-dest"}), true)
		}
	case name == "rm" || name == "unlink" || name == "shred" || name == "srm" || name == "wipe":
		add(operandsWith(args, "n", []string{"--iterations", "--random-source", "--size", "--interactive"}), recursiveFlag(args, true))
	case name == "truncate":
		add(operandsWith(args, "sr", []string{"--size", "--reference"}), false)
	case name == "chmod" || name == "chown" || name == "chgrp" || name == "chattr" || name == "setfacl":
		ops := operandsWith(args, "", nil)
		if !hasOpt(args, "--reference") && name != "setfacl" && len(ops) > 0 {
			ops = ops[1:] // the mode or owner
		}
		add(ops, recursiveFlag(args, false))
	case name == "dd":
		for _, a := range args {
			if v, ok := strings.CutPrefix(a.text, "of="); ok {
				add([]eword{{text: v, dynamic: a.dynamic}}, false)
			}
		}
	case editors[name] || name == "view" || name == "rview":
		if !readOnlyEditor(name, args) || editorEnv(env) {
			add(editorFiles(name, args), false)
		}
		if vimLaunchers[name] {
			add(vimOptionWrites(args), false)
		}
	case name == "yq" && (hasOpt(args, "--inplace") || shortFlag(args, 'i')):
		add(pathArgs(args), false) // yq -i EXPR FILE rewrites FILE
	case (name == "awk" || name == "gawk") && awkInPlace(args):
		add(awkInputs(args), false)
	case isCodeRunner(name):
		// python3 tool.py FILE, perl -e CODE FILE: whether FILE is written
		// depends on the program, which protectedWrite checks
		// (programProtected, scriptMayWrite).
	case name == "curl":
		add(optArgs(args, nil, []string{"--output", "--cookie-jar", "--dump-header", "--trace", "--trace-ascii", "--stderr"}), false)
		add(clusterOpts(args, "ocD"), false)
		add(optArgs(args, nil, []string{"--output-dir"}), true)
	case name == "wget":
		add(optArgs(args, nil, []string{"--output-document", "--output-file", "--append-output"}), false)
		add(clusterOpts(args, "Ooa"), false)
		add(optArgs(args, nil, []string{"--directory-prefix"}), true)
		add(clusterOpts(args, "P"), true)
	case name == "sort":
		add(optArgs(args, []string{"-o"}, []string{"--output"}), false)
	case name == "uniq" || name == "xxd":
		if ops := operandsWith(args, "fswcgl", nil); len(ops) > 1 {
			add(ops[1:2], false) // INPUT OUTPUT
		}
	case name == "tar" || name == "bsdtar":
		add(optArgs(args, []string{"-f"}, []string{"--file"}), false)
		if tarExtracts(args) {
			add(optArgs(args, []string{"-C"}, []string{"--directory"}), true)
		}
	case name == "unzip":
		add(optArgs(args, []string{"-d"}, nil), true)
	case name == "openssl":
		add(singleDashOpts(args, "-out", "-keyout"), false)
	case name == "zip":
		if ops := operandsWith(args, "bntO", nil); len(ops) > 0 {
			add(ops[:1], false) // the archive; the files are read
		}
	case name == "7z" || name == "7za" || name == "7zr":
		ops := operandsWith(args, "", nil)
		if len(ops) > 1 {
			switch ops[0].text {
			case "a", "u", "d", "rn":
				add(ops[1:2], false) // the archive changes
			case "x", "e":
				for _, a := range args {
					if v, ok := strings.CutPrefix(a.text, "-o"); ok && v != "" {
						add([]eword{{text: v, dynamic: a.dynamic}}, true)
					}
				}
			}
		}
	case name == "cpio":
		if !hasOpt(args, "-o", "--create") && !shortFlag(args, 'o') {
			add(pathArgs(args), false)
		}
	case compressors[name]:
		add(compressorWrites(name, args), false)
	case name == "find":
		if hasAnyFlag(args, "-delete", "-exec", "-execdir", "-ok", "-okdir", "-fprint", "-fprintf", "-fls") {
			add(findRoots(args), true)
		}
	case name == "scp":
		// Like cp: into a directory, scp writes DIR/<base name of each
		// source> (with -r that tree), else the destination itself.
		if ops := operandsWith(args, "cFiJlPoSDX", nil); len(ops) > 1 {
			dest, srcs := ops[len(ops)-1], ops[:len(ops)-1]
			if _, _, remote := remoteSpec(dest.text, false); !remote {
				rec := shortFlag(args, 'r')
				if !dest.dynamic && (strings.HasSuffix(dest.text, "/") || g.isLocalDir(dest.text)) {
					var bases []eword
					for _, src := range srcs {
						p := src.text
						if _, rp, ok := remoteSpec(src.text, false); ok {
							p = rp
						}
						bases = append(bases, eword{text: p, dynamic: src.dynamic})
					}
					add(joinBases(dest, bases), rec)
					if remoteBaseExpands(srcs) {
						add(g.remoteNamed(dest, rec), rec)
					}
				} else {
					add([]eword{dest}, rec)
				}
			}
		}
	case name == "git":
		add(gitWrites(args), false)
	case name == "sqlite3" || name == "sqlite":
		add(sqliteWrites(args), false)
	case !fileReaders[name] && !wrapperNames[name] && !shells[name] && name != "":
		add(pathArgs(args), false)
	}
	return out
}

// compressors replace the files they compress or decompress (gzip FILE
// leaves FILE.gz) unless told to write to stdout or keep them; zstd, lz4
// and brotli keep them unless --rm is given.
var compressors = setOf("gzip", "gunzip", "pigz", "bzip2", "bunzip2", "pbzip2", "xz", "unxz", "lzma", "unlzma",
	"compress", "zstd", "unzstd", "lz4", "brotli")

// compressorWrites returns the files a compressor command line replaces
// or writes (-o FILE).
func compressorWrites(name string, args []eword) []eword {
	out := optArgs(args, []string{"-o"}, []string{"--output"})
	keeps := name == "zstd" || name == "unzstd" || name == "lz4" || name == "brotli"
	if keeps {
		if hasOpt(args, "--rm") {
			return append(out, operandsWith(args, "o", []string{"--output"})...)
		}
		return out
	}
	for _, a := range args {
		t := a.text
		switch {
		case t == "--":
		case strings.HasPrefix(t, "--"):
			for _, l := range []string{"--stdout", "--to-stdout", "--keep", "--test", "--list"} {
				if longAbbrev(t, l) {
					return out
				}
			}
		case strings.HasPrefix(t, "-") && strings.ContainsAny(t[1:], "cktl"):
			return out
		}
	}
	return append(out, operandsWith(args, "o", []string{"--output"})...)
}

// singleDashOpts returns the values of single-dash long options (openssl
// -out FILE), given as the next word.
func singleDashOpts(args []eword, opts ...string) []eword {
	var out []eword
	for i := 0; i+1 < len(args); i++ {
		if contains(opts, args[i].text) {
			out = append(out, args[i+1])
			i++
		}
	}
	return out
}

// clusterOpts returns the values of the short options in valued, also
// inside a cluster of flags (wget -qO FILE, curl -sSo FILE, -oFILE).
func clusterOpts(args []eword, valued string) []eword {
	var out []eword
	for i := 0; i < len(args); i++ {
		a := args[i].text
		if a == "--" {
			break
		}
		if len(a) < 2 || a[0] != '-' || a[1] == '-' || args[i].dynamic {
			continue
		}
		for j := 1; j < len(a); j++ {
			if strings.IndexByte(valued, a[j]) < 0 {
				continue
			}
			if j+1 < len(a) {
				out = append(out, eword{text: a[j+1:]})
			} else if i+1 < len(args) {
				out = append(out, args[i+1])
				i++
			}
			break
		}
	}
	return out
}

// tarExtracts reports whether a tar command line extracts (x in its first
// old-style cluster or in a -cluster, --extract, --get).
func tarExtracts(args []eword) bool {
	for i, a := range args {
		t := a.text
		switch {
		case t == "--":
			return false
		case strings.HasPrefix(t, "--"):
			if longAbbrev(t, "--extract") || longAbbrev(t, "--get") {
				return true
			}
		case strings.HasPrefix(t, "-") || i == 0:
			if strings.ContainsRune(strings.TrimPrefix(t, "-"), 'x') {
				return true
			}
		}
	}
	return false
}

// pathArgs are the arguments of a command that may name files: every
// word, and the value of --opt=VALUE.
func pathArgs(args []eword) []eword {
	out := make([]eword, 0, len(args))
	for _, a := range args {
		if strings.HasPrefix(a.text, "-") {
			if _, v, ok := strings.Cut(a.text, "="); ok && v != "" {
				out = append(out, eword{text: v, dynamic: a.dynamic})
			}
			continue
		}
		out = append(out, a)
	}
	return out
}

// gitWrites returns the paths a git command line may write: for git
// config the --file/-f file unless it only reads (--get*, --list/-l,
// git config get/list), for subcommands not known to only read
// (gitReaders) every path argument. Relative paths are resolved against
// the --work-tree or -C directory (cumulative, as git does).
func gitWrites(args []eword) []eword {
	var base, work eword
	i := 0
	for ; i < len(args); i++ {
		a := args[i].text
		if !strings.HasPrefix(a, "-") || args[i].dynamic {
			break
		}
		switch {
		case a == "-C" && i+1 < len(args):
			i++
			base = joinPathWord(base, args[i])
		case a == "--work-tree" && i+1 < len(args):
			i++
			work = args[i]
		case strings.HasPrefix(a, "--work-tree="):
			work = eword{text: strings.TrimPrefix(a, "--work-tree="), dynamic: args[i].dynamic}
		case a == "-c" || a == "--git-dir" || a == "--namespace" || a == "--exec-path" || a == "--config-env":
			i++
		}
	}
	if i >= len(args) {
		return nil
	}
	if work.text != "" || work.dynamic {
		base = joinPathWord(base, work)
	}
	cmd, rest := args[i].text, args[i+1:]
	var out []eword
	switch {
	case args[i].dynamic:
		out = pathArgs(rest)
	case cmd == "config":
		if gitConfigReads(rest) {
			return nil
		}
		out = append(clusterOpts(rest, "f"), optArgs(rest, nil, []string{"--file"})...)
	case gitReaders[cmd]:
		return nil
	default:
		out = pathArgs(rest)
	}
	if base.text == "" && !base.dynamic {
		return out
	}
	for k, w := range out {
		out[k] = joinPathWord(base, w)
	}
	return out
}

// joinPathWord is the path p relative to the directory dir (p itself when
// absolute, ~-relative or dir is empty).
func joinPathWord(dir, p eword) eword {
	if (dir.text == "" && !dir.dynamic) || filepath.IsAbs(p.text) || strings.HasPrefix(p.text, "~") {
		return p
	}
	return eword{text: strings.TrimSuffix(dir.text, "/") + "/" + p.text, dynamic: dir.dynamic || p.dynamic}
}

// gitConfigReads reports whether git config arguments only read.
func gitConfigReads(args []eword) bool {
	for _, a := range args {
		t := a.text
		switch {
		case t == "get" || t == "list":
			return true // git config get/list (git 2.46)
		case t == "-l" || strings.HasPrefix(t, "--get") || longAbbrev(t, "--list"):
			return true
		}
	}
	return false
}

// sedScripts is the program text of a sed command line: its -e/--expression
// values, or else its first operand.
func sedScripts(args []eword) string {
	if es := optArgs(args, []string{"-e"}, []string{"--expression"}); len(es) > 0 {
		return joinText(es)
	}
	for _, a := range args {
		if !strings.HasPrefix(a.text, "-") {
			return a.text
		}
	}
	return ""
}

// dynamicGlob turns a word with expansions the guard could not resolve
// into a glob pattern: every expansion becomes "*" ("" when nothing is
// literal but the expansions).
func dynamicGlob(text string) string {
	var b strings.Builder
	for i := 0; i < len(text); i++ {
		c := text[i]
		switch {
		case c == '$' && i+1 < len(text) && (text[i+1] == '{' || text[i+1] == '('):
			open, close := text[i+1], byte('}')
			if open == '(' {
				close = ')'
			}
			depth := 0
			j := i + 1
			for ; j < len(text); j++ {
				if text[j] == open {
					depth++
				} else if text[j] == close {
					depth--
					if depth == 0 {
						break
					}
				}
			}
			i = j
			b.WriteByte('*')
		case c == '$' && i+1 < len(text) && (isNameByte(text[i+1], true) || strings.IndexByte("0123456789@*#?$!-", text[i+1]) >= 0):
			j := i + 1
			if isNameByte(text[j], true) {
				for j+1 < len(text) && isNameByte(text[j+1], false) {
					j++
				}
			}
			i = j
			b.WriteByte('*')
		case c == '`':
			j := strings.IndexByte(text[i+1:], '`')
			if j < 0 {
				i = len(text)
			} else {
				i += j + 1
			}
			b.WriteByte('*')
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// operandsWith returns the arguments that are not options, skipping the
// values of the short options in valueShort and the long options in
// valueLong (when not written --opt=value); everything after "--" is an
// operand.
func operandsWith(args []eword, valueShort string, valueLong []string) []eword {
	var out []eword
	for i := 0; i < len(args); i++ {
		a := args[i].text
		switch {
		case a == "--":
			return append(out, args[i+1:]...)
		case args[i].dynamic || a == "-" || !strings.HasPrefix(a, "-"):
			out = append(out, args[i])
		case strings.HasPrefix(a, "--"):
			if !strings.Contains(a, "=") && slices.Contains(valueLong, a) {
				i++
			}
		default:
			for j := 1; j < len(a); j++ {
				if strings.IndexByte(valueShort, a[j]) >= 0 {
					if j == len(a)-1 {
						i++
					}
					break
				}
			}
		}
	}
	return out
}

// targetDirOpt returns the value of -t DIR / --target-directory[=]DIR;
// for cp, mv, ln and install also -t bundled with other short options
// (cp -ft DIR, mv -ftDIR, ln -st DIR, install -Dt DIR).
func targetDirOpt(name string, args []eword) *eword {
	valueShort, valueLong := "", []string(nil)
	switch name {
	case "cp", "mv", "ln":
		valueShort, valueLong = "St", []string{"--suffix"}
	case "install":
		valueShort, valueLong = "gmoSt", []string{"--group", "--mode", "--owner", "--suffix", "--strip-program"}
	default:
		if v := optArgs(args, []string{"-t"}, []string{"--target-directory"}); len(v) > 0 {
			return &v[len(v)-1]
		}
		return nil
	}
	var out *eword
	for i := 0; i < len(args); i++ {
		a := args[i].text
		switch {
		case a == "--":
			return out
		case a == "-" || !strings.HasPrefix(a, "-"):
		case strings.HasPrefix(a, "--"):
			n, v, eq := strings.Cut(a, "=")
			switch {
			case len(n) > 2 && longAbbrev(n, "--target-directory"):
				if eq {
					out = &eword{text: v, dynamic: args[i].dynamic}
				} else if i+1 < len(args) {
					i++
					w := args[i]
					out = &w
				}
			case !eq && slices.Contains(valueLong, n):
				i++
			}
		default:
			for j := 1; j < len(a); j++ {
				if strings.IndexByte(valueShort, a[j]) < 0 {
					continue
				}
				switch {
				case j < len(a)-1 && a[j] == 't':
					out = &eword{text: a[j+1:], dynamic: args[i].dynamic}
				case j == len(a)-1 && i+1 < len(args):
					i++
					if a[j] == 't' {
						w := args[i]
						out = &w
					}
				}
				break
			}
		}
	}
	return out
}

// copyDests are the paths cp, mv, install, ln and rsync write: DIR/<base
// of each source> with -t DIR or when the last operand is an existing
// directory (or ends in /), else the last operand itself. rsync's remote
// destinations (host:path) are not local.
func (g *guardRun) copyDests(name string, args []eword, ops []eword) []eword {
	if dir := targetDirOpt(name, args); dir != nil {
		return joinBases(*dir, ops)
	}
	if len(ops) == 0 {
		return nil
	}
	if len(ops) == 1 {
		if name == "ln" { // ln -s TARGET: a link named after it, here
			return []eword{{text: path.Base(ops[0].text), dynamic: ops[0].dynamic}}
		}
		return nil
	}
	dest, srcs := ops[len(ops)-1], ops[:len(ops)-1]
	if _, _, remote := remoteSpec(dest.text, false); name == "rsync" && remote {
		return nil
	}
	if dest.dynamic && literalTail(dest.text) != "" {
		// "$XDG_CONFIG_HOME/adhoc/", "$X/adhoc": DIR/<base> may be a
		// protected file (its literal tail adhoc/hosts.toml is matched);
		// so may DIR. A bare "$D/" has no tail to match.
		return append(joinBases(dest, srcs), dest)
	}
	if !dest.dynamic && (strings.HasSuffix(dest.text, "/") || g.isLocalDir(dest.text)) {
		out := joinBases(dest, srcs)
		if name == "rsync" && remoteBaseExpands(srcs) {
			// The remote side picks the names.
			out = append(out, g.remoteNamed(dest, shortFlag(args, 'r') || shortFlag(args, 'a') || hasOpt(args, "--recursive", "--archive"))...)
		}
		if name == "rsync" {
			for _, s := range srcs {
				if strings.HasSuffix(s.text, "/") {
					// rsync SRC/ DEST copies SRC's contents into DEST.
					out = append(out, dest)
					break
				}
			}
		}
		return out
	}
	return []eword{dest}
}

// remoteBaseExpands reports a remote source (host:path) whose base name
// is not a literal file name: the remote shell expands globs, braces,
// variables, command substitutions and quotes in it (scp -O/-T, rsync's
// remote shell), so the copy may land under any name in the local
// directory, which then counts as written as a whole.
func remoteBaseExpands(srcs []eword) bool {
	for _, s := range srcs {
		_, rp, ok := remoteSpec(s.text, false)
		if !ok {
			continue
		}
		if s.dynamic || strings.ContainsAny(path.Base(strings.TrimSuffix(rp, "/")), "*?[]{}$`\\'\" \t~") {
			return true
		}
	}
	return false
}

// remoteNamed is what a copy into directory dir writes when the remote
// side picks the names: recursive, the whole tree under dir (a tree write
// target); else any file directly in dir, so each protected file (or
// Include pattern) whose directory is dir.
func (g *guardRun) remoteNamed(dir eword, recursive bool) []eword {
	if recursive || dir.dynamic {
		return []eword{dir}
	}
	if g.protected == nil {
		return nil
	}
	cands, _ := g.execCandidates(dir.text)
	var out []eword
	for _, c := range cands {
		r := g.fs.resolve(c)
		c = filepath.Clean(c)
		for _, e := range g.protected.entries() {
			if e.kind == protDir {
				continue
			}
			if d := filepath.Dir(e.path); d == c || (r != "" && d == r) {
				out = append(out, eword{text: e.path})
			}
		}
	}
	return out
}

func joinBases(dir eword, srcs []eword) []eword {
	out := make([]eword, 0, len(srcs))
	for _, s := range srcs {
		base := path.Base(strings.TrimSuffix(s.text, "/"))
		out = append(out, eword{text: strings.TrimSuffix(dir.text, "/") + "/" + base, dynamic: dir.dynamic || s.dynamic})
	}
	return out
}

// isLocalDir reports whether the path p (relative to any candidate
// working directory) is an existing directory.
func (g *guardRun) isLocalDir(p string) bool {
	cands, _ := g.execCandidates(p)
	for _, c := range cands {
		if st, err := g.fs.stat(c); err == nil && st.IsDir() {
			return true
		}
	}
	return false
}

// sedInPlaceFiles returns the files sed -i / --in-place edits (none
// without in-place editing).
func sedInPlaceFiles(args []eword) []eword {
	inPlace, script := false, false
	var ops []eword
	for i := 0; i < len(args); i++ {
		a := args[i].text
		switch {
		case a == "--":
			ops = append(ops, args[i+1:]...)
			i = len(args)
		case a == "--in-place" || strings.HasPrefix(a, "--in-place="):
			inPlace = true
		case a == "--expression" || a == "--file":
			script = true
			i++
		case strings.HasPrefix(a, "--expression=") || strings.HasPrefix(a, "--file="):
			script = true
		case a == "--line-length":
			i++
		case strings.HasPrefix(a, "--"):
		case strings.HasPrefix(a, "-") && len(a) > 1 && !args[i].dynamic:
			for j := 1; j < len(a); j++ {
				c := a[j]
				if c == 'i' {
					inPlace = true
					break // the rest is the backup suffix
				}
				if c == 'e' || c == 'f' || c == 'l' {
					script = script || c != 'l'
					if j == len(a)-1 {
						i++
					}
					break
				}
			}
		default:
			ops = append(ops, args[i])
		}
	}
	if !inPlace {
		return nil
	}
	if !script && len(ops) > 0 {
		ops = ops[1:] // the script
	}
	return ops
}

// perlInPlaceFiles returns the files perl -i edits.
func perlInPlaceFiles(args []eword) []eword {
	inPlace, code := false, false
	var ops []eword
	for i := 0; i < len(args); i++ {
		a := args[i].text
		switch {
		case a == "--":
			ops = append(ops, args[i+1:]...)
			i = len(args)
		case strings.HasPrefix(a, "-") && len(a) > 1 && !args[i].dynamic:
			for j := 1; j < len(a); j++ {
				c := a[j]
				if c == 'i' {
					inPlace = true
					break
				}
				if c == 'e' || c == 'E' {
					code = true
					if j == len(a)-1 {
						i++
					}
					break
				}
				if strings.IndexByte("IMmlx0dDC", c) >= 0 {
					break
				}
			}
		default:
			ops = append(ops, args[i])
		}
	}
	if !inPlace {
		return nil
	}
	if !code && len(ops) > 0 {
		ops = ops[1:] // the script file
	}
	return ops
}

// editorFiles are an editor's file operands (vim's -c/--cmd/-S/-u/-i/-T
// values and +commands skipped). In Ex mode (ex, -e, -E, -es, -Es) vim's
// -s is the silent flag, not "-s SCRIPTIN": the next word is the file
// (ex -s FILE <<EOF ... wq), so it is not skipped there.
func editorFiles(name string, args []eword) []eword {
	exMode := name == "ex"
	for _, a := range args {
		switch a.text {
		case "-e", "-E", "-es", "-Es":
			exMode = true
		}
	}
	var out []eword
	for i := 0; i < len(args); i++ {
		a := args[i].text
		switch {
		case a == "--":
			return append(out, args[i+1:]...)
		case a == "-s" && exMode:
		case a == "-c" || a == "--cmd" || a == "-S" || a == "-u" || a == "-U" || a == "-i" || a == "-T" || a == "-w" || a == "-W" || a == "-s" || a == "-t" || a == "-q" || a == "--eval" || a == "-l" || a == "--load":
			i++
		case strings.HasPrefix(a, "+"), strings.HasPrefix(a, "-") && a != "-":
		default:
			out = append(out, args[i])
		}
	}
	return out
}

// readOnlyEditor reports an editor started read-only (vim -R/-M, view,
// nano -v) with nothing else that could run commands or write: every
// option is one known to be harmless (an allowlist: -R, -M, -m, -n, +N
// line numbers, --; nano -v), so -u/-U/-i/-e/-E/-y/-q/-t/--remote, any
// option the guard does not know and ex (Ex commands on stdin) are not
// read-only, nor is an editor whose startup commands the environment
// sets (VIMINIT, EXINIT, MYVIMRC on the command line: editorEnv).
func readOnlyEditor(name string, args []eword) bool {
	ro := name == "view" || name == "rview"
	if name == "ex" {
		return false
	}
	for _, a := range args {
		t := a.text
		switch {
		case a.dynamic:
			return false
		case t == "--":
			return ro
		case t == "-R" || t == "-M" || (name == "nano" && (t == "-v" || t == "--view")):
			ro = true
		case t == "-m" || t == "-n" || t == "+" || (strings.HasPrefix(t, "+") && isDigits(t[1:])):
		case strings.HasPrefix(t, "-") || strings.HasPrefix(t, "+"):
			return false
		}
	}
	return ro
}

// vimEnvVars are environment variables that give vim startup commands.
var vimEnvVars = []string{"VIMINIT", "EXINIT", "MYVIMRC", "GVIMINIT", "MYGVIMRC"}

// editorEnv reports whether env (the variables the command line sets)
// gives vim startup commands.
func editorEnv(env *evalEnv) bool {
	if env == nil {
		return false
	}
	for _, k := range vimEnvVars {
		if _, ok := env.vars[k]; ok {
			return true
		}
	}
	return false
}

// vimOptionWrites are the files a vi-family command line writes through
// its options: -i VIMINFO (the viminfo file is written on exit) and
// -w/-W SCRIPTOUT (typed keys are recorded there).
func vimOptionWrites(args []eword) []eword {
	return optArgs(args, []string{"-i", "-w", "-W"}, nil)
}

// protectedFallback is the text check for a command line the parser
// cannot read: a write-looking line (a redirection or a writing command)
// that names a protected file asks.
func (g *guardRun) protectedFallback(raw string) {
	if g.protected == nil {
		return
	}
	if !protectedWriteRE.MatchString(raw) {
		return
	}
	for _, f := range g.protected.files {
		b := filepath.Base(f)
		if genericBases[b] || b == "adhoc" {
			// A common name, or adhoc's executable (also a word, a
			// directory such as ~/workspace/adhoc and part of names such
			// as adhoc-test.log): with its directory (bin/adhoc).
			if strings.Contains(raw, filepath.Base(filepath.Dir(f))+"/"+b) {
				g.protect(g.protected.Shown(f), raw)
				return
			}
			continue
		}
		if containsName(raw, b) {
			g.protect(g.protected.Shown(f), raw)
			return
		}
	}
	for _, d := range g.protected.dirs {
		if strings.Contains(raw, filepath.Base(filepath.Dir(d))+"/"+filepath.Base(d)) {
			g.protect(g.protected.Shown(d), raw)
			return
		}
	}
}

// containsName reports whether text has the name b not glued to a longer
// name (hosts.toml, not hosts.toml.example or my-hosts.toml).
func containsName(text, b string) bool {
	glued := func(c byte) bool {
		return c == '-' || c == '_' || c == '.' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
	}
	for i := 0; i <= len(text)-len(b); {
		j := strings.Index(text[i:], b)
		if j < 0 {
			return false
		}
		j += i
		if (j == 0 || !glued(text[j-1])) && (j+len(b) == len(text) || !glued(text[j+len(b)])) {
			return true
		}
		i = j + 1
	}
	return false
}

var protectedWriteRE = regexp.MustCompile(`>|(?:^|[^\w.-])(?:tee|sed|perl|cp|mv|install|ln|rsync|rm|unlink|truncate|shred|chmod|chown|chgrp|dd|vi|vim|nvim|nano|emacs|ed)(?:$|[^\w-])`)
