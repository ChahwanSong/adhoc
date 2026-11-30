package remote

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// maxIncludeDepth mirrors OpenSSH's READCONF_MAX_DEPTH: nesting deeper
// than this (typically an Include cycle) is an error.
const maxIncludeDepth = 16

// maxConfigBytes caps how much of one ssh config file is read, so an
// Include of something huge cannot exhaust memory.
const maxConfigBytes = 4 << 20

// sshCond is one condition a config block depends on: the patterns of a
// Host line, or a Match line. Match criteria other than "all" (host, exec,
// user, ...) cannot be evaluated without running ssh, so such blocks never
// apply when resolving values.
type sshCond struct {
	patterns []string // Host patterns, lower-cased
	match    bool     // from a Match line
	matchAll bool     // "Match all"
}

func (c sshCond) holds(host string) bool {
	if c.match {
		return c.matchAll
	}
	return matchPatternList(host, c.patterns)
}

// sshBlock is a run of directives sharing the same conditions. Blocks are
// kept in file order with Includes expanded in place, which is the order
// OpenSSH consults them in.
type sshBlock struct {
	conds []sshCond         // all must hold; empty means "every host"
	opts  map[string]string // lower-cased keyword -> first value in the block
}

func (b *sshBlock) applies(host string) bool {
	for _, c := range b.conds {
		if !c.holds(host) {
			return false
		}
	}
	return true
}

// sshConfig is a parsed ssh client configuration.
type sshConfig struct {
	blocks  []*sshBlock
	aliases []string // concrete Host names in declaration order, deduplicated
	seen    map[string]bool
	// mates maps a lower-cased alias to the other concrete aliases
	// declared on a Host line with it.
	mates map[string][]string
	// files are the config files read or looked for (the top-level file
	// first, then every Include result); globs are the Include patterns
	// with wildcards, expanded to absolute paths. They are the inventory's
	// sources (Inventory.Files/Globs): the guard protects them and the
	// hosts cache goes stale when one changes.
	files []string
	globs []string
}

// sshHostOpts are the effective settings for one host name.
type sshHostOpts struct {
	HostName  string
	User      string
	Port      int
	ProxyJump string // ProxyJump value, or "command" for a ProxyCommand; "" when direct
}

// resolve computes the effective options for host with ssh's
// first-obtained-value-wins rule.
func (c *sshConfig) resolve(host string) sshHostOpts {
	var o sshHostOpts
	lh := strings.ToLower(host)
	got := map[string]bool{}
	for _, b := range c.blocks {
		if len(b.opts) == 0 || !b.applies(lh) {
			continue
		}
		for _, key := range []string{"hostname", "user", "port", "proxyjump", "proxycommand"} {
			v, ok := b.opts[key]
			if !ok || got[key] {
				continue
			}
			got[key] = true
			switch key {
			case "hostname":
				if hn, ok := expandHostToken(v, host); ok {
					o.HostName = hn
				}
			case "user":
				o.User = v
			case "port":
				if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 65535 {
					o.Port = n
				}
			// ssh keeps whichever of ProxyJump and ProxyCommand comes
			// first ("none" included) and ignores the other.
			case "proxyjump":
				got["proxycommand"] = true
				if !strings.EqualFold(v, "none") {
					o.ProxyJump = v
				}
			case "proxycommand":
				got["proxyjump"] = true
				if !strings.EqualFold(v, "none") {
					o.ProxyJump = "command"
				}
			}
		}
	}
	return o
}

// expandHostToken expands the HostName tokens that depend only on the
// alias (%h and %%). It reports false for any other token (%d, %u, ...),
// which needs ssh's runtime context.
func expandHostToken(v, alias string) (string, bool) {
	if !strings.Contains(v, "%") {
		return v, true
	}
	var b strings.Builder
	for i := 0; i < len(v); i++ {
		if v[i] != '%' {
			b.WriteByte(v[i])
			continue
		}
		if i+1 >= len(v) {
			return "", false
		}
		i++
		switch v[i] {
		case 'h':
			b.WriteString(alias)
		case '%':
			b.WriteByte('%')
		default:
			return "", false
		}
	}
	return b.String(), true
}

// parseSSHConfig reads the ssh client config at path, following Include
// directives; "~" expands to home. OpenSSH resolves a relative Include
// of a user config against ~/.ssh, whatever file it is in, and treats a
// config given with -F as a user config. So for <home>/.ssh/config they
// resolve against <home>/.ssh; any other file (ADHOC_SSH_CONFIG, the
// ADHOC_HOME isolated config, both passed to ssh with -F) may not use
// relative Includes: ssh would read them from the real ~/.ssh, so the
// inventory would describe other hosts than ssh connects to and an
// isolated run would see the user's real hosts. A missing top-level file
// yields an empty config.
func parseSSHConfig(path, home string) (*sshConfig, error) {
	c := &sshConfig{seen: map[string]bool{}, mates: map[string][]string{}}
	if path == "" {
		return c, nil
	}
	p := &sshParser{cfg: c, home: home, top: path}
	if home != "" && filepath.Dir(filepath.Clean(path)) == filepath.Join(home, ".ssh") {
		p.sshDir = filepath.Join(home, ".ssh")
	}
	if err := p.parseFile(path, nil, 0, true); err != nil {
		return nil, err
	}
	return c, nil
}

type sshParser struct {
	cfg    *sshConfig
	home   string
	sshDir string // where relative Includes resolve; "" forbids them
	top    string // the top-level file
}

func (p *sshParser) newBlock(conds []sshCond) *sshBlock {
	b := &sshBlock{conds: conds}
	p.cfg.blocks = append(p.cfg.blocks, b)
	return b
}

func (p *sshParser) parseFile(path string, parent []sshCond, depth int, top bool) error {
	if depth > maxIncludeDepth {
		return fmt.Errorf("ssh config %s: too many nested Includes (cycle?)", path)
	}
	if !slices.Contains(p.cfg.files, path) {
		p.cfg.files = append(p.cfg.files, path)
	}
	data, err := readConfigFile(path)
	if err != nil {
		if !top && (errors.Is(err, fs.ErrNotExist) || errors.Is(err, errNotRegular)) {
			return nil // OpenSSH skips unreadable glob results too
		}
		if top && errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("ssh config: %w", err)
	}

	cur := p.newBlock(parent)
	for line := range strings.Lines(data) {
		key, rest := splitKeyword(line)
		if key == "" {
			continue
		}
		args := splitArgs(rest)
		switch key {
		case "host":
			var pats, concrete []string
			for _, a := range args {
				pats = append(pats, strings.ToLower(a))
				if !isWildcardPattern(a) && validName(a) {
					concrete = append(concrete, strings.ToLower(a))
					if !p.cfg.seen[strings.ToLower(a)] {
						p.cfg.seen[strings.ToLower(a)] = true
						p.cfg.aliases = append(p.cfg.aliases, a)
					}
				}
			}
			for _, a := range concrete {
				for _, b := range concrete {
					if a != b && !slices.Contains(p.cfg.mates[a], b) {
						p.cfg.mates[a] = append(p.cfg.mates[a], b)
					}
				}
			}
			cur = p.newBlock(withCond(parent, sshCond{patterns: pats}))
		case "match":
			all := len(args) == 1 && strings.EqualFold(args[0], "all")
			cur = p.newBlock(withCond(parent, sshCond{match: true, matchAll: all}))
		case "include":
			for _, a := range args {
				files, err := p.globInclude(a)
				if err != nil {
					return fmt.Errorf("ssh config %s: %w", path, err)
				}
				for _, f := range files {
					if err := p.parseFile(f, cur.conds, depth+1, false); err != nil {
						return err
					}
				}
			}
			// Directives after the Include come after the included blocks.
			cur = p.newBlock(cur.conds)
		default:
			if len(args) == 0 {
				continue
			}
			if cur.opts == nil {
				cur.opts = map[string]string{}
			}
			if _, dup := cur.opts[key]; !dup {
				cur.opts[key] = args[0]
			}
		}
	}
	return nil
}

func withCond(parent []sshCond, c sshCond) []sshCond {
	out := make([]sshCond, 0, len(parent)+1)
	out = append(out, parent...)
	return append(out, c)
}

// globInclude expands one Include argument into sorted file paths.
func (p *sshParser) globInclude(arg string) ([]string, error) {
	switch {
	case arg == "~":
		arg = p.home
	case strings.HasPrefix(arg, "~/"):
		if p.home == "" {
			return nil, nil
		}
		arg = filepath.Join(p.home, arg[2:])
	case !filepath.IsAbs(arg):
		if p.sshDir == "" {
			return nil, fmt.Errorf("relative Include %q: ssh resolves it against ~/.ssh, not against %s's directory; use an absolute path (or ~/...)", arg, p.top)
		}
		arg = filepath.Join(p.sshDir, arg)
	}
	if strings.ContainsAny(arg, "*?[") && !slices.Contains(p.cfg.globs, arg) {
		p.cfg.globs = append(p.cfg.globs, filepath.Clean(arg))
	}
	matches, err := filepath.Glob(arg)
	if err != nil {
		return nil, nil
	}
	sort.Strings(matches)
	return matches, nil
}

var errNotRegular = errors.New("not a regular file")

func readConfigFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() {
		return "", fmt.Errorf("%s: %w", path, errNotRegular)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxConfigBytes+1))
	if err != nil {
		return "", err
	}
	if len(data) > maxConfigBytes {
		return "", fmt.Errorf("%s: larger than %d bytes", path, maxConfigBytes)
	}
	return string(data), nil
}

// splitKeyword splits a config line into its lower-cased keyword and the
// argument text, accepting "Key value", "Key=value" and "Key = value".
// Blank and comment lines yield "".
func splitKeyword(line string) (key, rest string) {
	line = strings.TrimSpace(line)
	if line == "" || line[0] == '#' {
		return "", ""
	}
	i := strings.IndexAny(line, " \t=")
	if i < 0 {
		return strings.ToLower(line), ""
	}
	key, rest = line[:i], strings.TrimLeft(line[i:], " \t")
	if strings.HasPrefix(rest, "=") {
		rest = strings.TrimLeft(rest[1:], " \t")
	}
	return strings.ToLower(key), rest
}

// splitArgs splits argument text like OpenSSH's argv_split: whitespace
// separated, with single/double quotes and backslash escapes; an unquoted
// "#" starting a word begins a comment. A dangling quote ends the word at
// end of line.
func splitArgs(s string) []string {
	var (
		args  []string
		cur   strings.Builder
		in    bool // inside a word
		quote byte
	)
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case quote != 0:
			if ch == quote {
				quote = 0
			} else if ch == '\\' && quote == '"' && i+1 < len(s) && (s[i+1] == '"' || s[i+1] == '\\') {
				i++
				cur.WriteByte(s[i])
			} else {
				cur.WriteByte(ch)
			}
		case ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n':
			if in {
				args = append(args, cur.String())
				cur.Reset()
				in = false
			}
		case ch == '#' && !in:
			return args
		case ch == '"' || ch == '\'':
			quote, in = ch, true
		case ch == '\\' && i+1 < len(s):
			i++
			cur.WriteByte(s[i])
			in = true
		default:
			cur.WriteByte(ch)
			in = true
		}
	}
	if in {
		args = append(args, cur.String())
	}
	return args
}

// isWildcardPattern reports whether a Host pattern is not a concrete host
// name: it contains a glob character or is negated.
func isWildcardPattern(p string) bool {
	return strings.ContainsAny(p, "*?") || strings.HasPrefix(p, "!")
}

// matchPatternList implements OpenSSH's match_pattern_list for an already
// lower-cased host: a matching negated pattern rejects outright, otherwise
// any matching positive pattern accepts.
func matchPatternList(host string, patterns []string) bool {
	found := false
	for _, p := range patterns {
		if neg, ok := strings.CutPrefix(p, "!"); ok {
			if globMatch(neg, host) {
				return false
			}
			continue
		}
		if globMatch(p, host) {
			found = true
		}
	}
	return found
}

// globMatch matches s against an ssh pattern where "*" matches any run of
// characters and "?" exactly one; nothing else is special.
func globMatch(pattern, s string) bool {
	// Iterative wildcard matching with single-star backtracking.
	p, i := 0, 0
	star, mark := -1, 0
	for i < len(s) {
		switch {
		case p < len(pattern) && (pattern[p] == '?' || pattern[p] == s[i]):
			p++
			i++
		case p < len(pattern) && pattern[p] == '*':
			star, mark = p, i
			p++
		case star >= 0:
			p = star + 1
			mark++
			i = mark
		default:
			return false
		}
	}
	for p < len(pattern) && pattern[p] == '*' {
		p++
	}
	return p == len(pattern)
}
