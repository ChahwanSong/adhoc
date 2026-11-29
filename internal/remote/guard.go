package remote

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/ChahwanSong/adhoc/internal/config"
)

// Guard actions (Decision.Action).
//
// ActionAllow means only that the guard has no objection: the hook must
// then stay silent and leave the decision to Claude Code's normal
// permission flow. It never means "approve without asking".
const (
	ActionAllow = "allow"
	ActionAsk   = "ask"
	ActionDeny  = "deny"
)

// Decision is the guard's verdict on one Bash command (spec §6.12).
type Decision struct {
	Action  string `json:"action"`            // ActionAllow | ActionAsk | ActionDeny
	Host    string `json:"host,omitempty"`    // affected host(s), comma-separated
	Pattern string `json:"pattern,omitempty"` // the rule that fired, e.g. "rm -rf"
	Reason  string `json:"reason,omitempty"`  // one line for the permission prompt
}

// Pattern names of the guard's own (non-pattern-table) rules.
const (
	PatternCriticalWrite = "non-read-only command on critical host"
	PatternOpaque        = "unreadable remote command on critical host"
	PatternDynamic       = "dynamic command"
	PatternObfuscated    = "decoded script piped to shell"
	PatternDiskRedirect  = "> /dev/<disk>"
	PatternSysrq         = "write to /proc/sysrq-trigger"
	PatternTooLong       = "command too long to check"
	// PatternUnreadableScript: a remote shell reads a script on stdin
	// that the guard cannot read (a missing local file, a program's
	// output).
	PatternUnreadableScript = "script the guard cannot read"
)

// Limits that keep Check fast (the hook's p95 budget is 20 ms) on hostile
// input: longer commands go to the text fallback, and evaluation stops
// after maxGuardSteps simple commands or maxEvalDepth nested evaluations.
const (
	maxGuardInput   = 64 << 10
	maxGuardSteps   = 4000
	maxEvalDepth    = 24
	maxStaticOutput = 64 << 10
	maxShownHosts   = 5
	maxShownCommand = 160
)

// guardExtraLinux are dangerous patterns the guard adds to LinuxDangerous:
// storage, GPU and BMC operations relevant to the user's nodes.
var guardExtraLinux = []Pattern{
	{"find -delete", `(?i)` + wb + `find\s+` + anyArgs + `-delete` + we},
	{"shred", `(?i)` + wb + `shred` + we},
	{"blkdiscard", `(?i)` + wb + `blkdiscard` + we},
	{"sgdisk --zap", wb + `sgdisk\s+` + anyArgs + `(?:-Z|-o|--zap\S*|--clear)` + we},
	{"lvremove|vgremove|pvremove", `(?i)` + wb + `(?:lv|vg|pv)remove` + we},
	{"mdadm --stop|--fail|--remove|--zero-superblock", wb + `mdadm\s+` + anyArgs + `(?:--stop|-S|--fail|-f|--remove|-r|--zero-superblock)` + we},
	{"nvme format|sanitize", `(?i)` + wb + `nvme\s+(?:format|sanitize|delete-ns|detach-ns)` + we},
	{"nvidia-smi --gpu-reset", wb + `nvidia-smi\s+` + anyArgs + `(?:-r|--gpu-reset)` + we},
	{"ipmitool power off|cycle|reset", `(?i)` + wb + `ipmitool\s+` + anyArgs + `(?:(?:chassis\s+)?power\s+(?:off|cycle|reset|soft)|mc\s+reset)` + we},
	{"interface down", `(?i)` + wb + `(?:ip\s+` + anyArgs + `link\s+set\s+` + anyArgs + `down|ifdown|ifconfig\s+\S+\s+down|nmcli\s+` + anyArgs + `(?:down|disconnect))` + we},
	{"crontab -r", wb + `crontab\s+` + anyArgs + `-r` + we},
}

// servicePattern is the "service <unit> stop" form of the systemctl rule.
func servicePattern(units []string) Pattern {
	return Pattern{"service <critical> stop|restart", `(?i)` + wb + `service\s+(?:` + strings.Join(units, "|") +
		`)(?:\.service)?\s+(?:stop|restart|force-reload)` + we}
}

// systemctlPattern is LinuxDangerous' systemctl rule for extra units.
func systemctlPattern(units []string) Pattern {
	return Pattern{"systemctl stop|restart|disable <critical>", `(?i)` + wb + `systemctl\s+` + anyArgs +
		`(?:stop|restart|disable|mask|kill)\s+` + anyArgs + `(?:` + strings.Join(units, "|") + `)(?:\.service)?` + we}
}

// unitRegexp turns a configured unit name ("*" = any name characters)
// into a regexp fragment.
func unitRegexp(name string) string {
	parts := strings.Split(name, "*")
	for i, p := range parts {
		parts[i] = regexp.QuoteMeta(p)
	}
	return strings.Join(parts, `[\w@.:-]*`)
}

var reCache sync.Map // regexp source -> *regexp.Regexp (nil when invalid)

func compileCached(src string) *regexp.Regexp {
	if v, ok := reCache.Load(src); ok {
		return v.(*regexp.Regexp)
	}
	re, err := regexp.Compile(src)
	if err != nil {
		re = nil
	}
	reCache.Store(src, re)
	return re
}

type rule struct {
	name string
	re   *regexp.Regexp
}

// Finding kinds, most severe first.
type findingKind uint8

const (
	findDanger     findingKind = iota // matches a dangerous pattern
	findObfuscated                    // builds or decodes what it runs
	findWrite                         // non-read-only on a critical host
	findOpaque                        // cannot see what runs on a critical host
)

type finding struct {
	kind    findingKind
	host    string // target label
	pattern string
	cmd     string // excerpt of the offending command
	note    string // extra context for the reason
}

// targetKind says how a remote command is interpreted.
type targetKind uint8

const (
	tkLinux   targetKind = iota // a shell: Linux hosts, Linux-shell switches
	tkCLI                       // a known switch CLI (Arista, Cisco, Junos)
	tkUnknown                   // not in the inventory, unknown vendor, or unresolved
)

// target is a remote host a command runs on.
type target struct {
	label   string // host name as written (sanitized)
	host    Host   // inventory entry (zero when unknown)
	known   bool   // in the inventory
	dynamic bool   // the host could not be resolved (e.g. ssh "$h")
	kind    targetKind
}

// critical reports whether write findings on t matter: t is critical, or
// t is unresolved and could be any host while some host is critical.
func (g *guardRun) critical(t *target) bool {
	return t.host.IsCritical() || (t.dynamic && g.anyCritical)
}

// guardRun is the state of one Check call.
type guardRun struct {
	cfg         config.Guard
	hosts       []Host
	byName      map[string]int
	byAddr      map[string]int
	groups      map[string][]int
	anyCritical bool
	criticals   []string
	allow       []*regexp.Regexp
	disabled    map[string]bool
	rules       map[string][]rule // target cache key -> rules
	findings    []finding
	seen        map[string]bool
	steps       int
	exhausted   bool
	quiet       int // >0 while evaluating for static output only
	matchMemo   map[matchKey][]int
	sawRemote   bool

	raw     string               // the whole command line (for local fallbacks)
	cwd     string               // the command's working directory ("" = unknown)
	inherit *stdinInfo           // stdin of the remote script being evaluated
	written map[string]*fileText // files the command line itself writes
	rawDone bool                 // rawFallback ran
}

func newGuardRun(hosts []Host, cfg config.Guard) *guardRun {
	orig := hosts
	hosts = shareCriticalRisk(hosts)
	g := &guardRun{
		cfg:      cfg,
		hosts:    hosts,
		byName:   make(map[string]int, len(hosts)),
		byAddr:   make(map[string]int, len(hosts)),
		groups:   map[string][]int{},
		disabled: map[string]bool{},
		rules:    map[string][]rule{},
		seen:     map[string]bool{},
	}
	for i, h := range hosts {
		name := strings.ToLower(h.Name)
		if _, dup := g.byName[name]; !dup && name != "" {
			g.byName[name] = i
		}
		if a := strings.ToLower(strings.Trim(h.Address, "[]")); a != "" {
			// Several aliases may share an address: a critical one owns it.
			if j, dup := g.byAddr[a]; !dup || (orig[i].IsCritical() && !orig[j].IsCritical()) {
				g.byAddr[a] = i
			}
		}
		if h.Group != "" {
			g.groups[strings.ToLower(h.Group)] = append(g.groups[strings.ToLower(h.Group)], i)
		}
		if h.IsCritical() {
			g.anyCritical = true
			g.criticals = append(g.criticals, h.Name)
		}
	}
	for _, a := range cfg.Allow {
		// An entry matches a whole command: `allow = ['df']` must not
		// exempt `rm -rf /df`.
		if re := compileCached(`^(?:` + a + `)$`); re != nil {
			g.allow = append(g.allow, re)
		}
	}
	for _, d := range cfg.Disable {
		g.disabled[strings.ToLower(strings.TrimSpace(d))] = true
	}
	return g
}

// shareCriticalRisk returns hosts (a copy when anything changes) where
// every host that reaches the same machine as a risk = "critical" host is
// critical too: a host whose address or name equals a critical host's
// address or name (another ssh alias with the same HostName, or an alias
// whose HostName is the critical host's name). Otherwise `ssh s1` or
// `ssh 10.0.1.11` would bypass the rule that `ssh stor1` triggers.
func shareCriticalRisk(hosts []Host) []Host {
	keys := map[string]bool{}
	for _, h := range hosts {
		if h.IsCritical() {
			for _, k := range []string{h.Name, h.Address} {
				if k = strings.ToLower(strings.Trim(k, "[]")); k != "" {
					keys[k] = true
				}
			}
		}
	}
	if len(keys) == 0 {
		return hosts
	}
	var out []Host
	for i, h := range hosts {
		if h.IsCritical() || (!keys[strings.ToLower(h.Name)] && !keys[strings.ToLower(strings.Trim(h.Address, "[]"))]) {
			continue
		}
		if out == nil {
			out = slices.Clone(hosts)
		}
		out[i].Risk = RiskCritical
	}
	if out == nil {
		return hosts
	}
	return out
}

// CheckOptions are the inputs of CheckWith besides the command line.
type CheckOptions struct {
	// Unattended: nobody can answer a prompt (claude -p, flows), so what
	// would ask is denied.
	Unattended bool
	// Config is the [guard] configuration.
	Config config.Guard
	// Cwd is the directory the command runs in (the hook payload's cwd);
	// relative local script files are read from it. "" reads only
	// absolute paths.
	Cwd string
}

// Check is CheckWith without a working directory.
func Check(command string, hosts []Host, unattended bool, cfg config.Guard) Decision {
	return CheckWith(command, hosts, CheckOptions{Unattended: unattended, Config: cfg})
}

// CheckWith decides whether a Bash command line may run without extra
// confirmation. It finds the commands that run on remote hosts (through
// ssh, scp, rsync, sftp, pdsh, clush, ansible, adhoc exec, ipmitool -H,
// including wrappers like sudo/env/timeout, bash -c nesting, eval,
// command substitution and decodable base64/hex/rot13 pipelines) and
// checks each against the host's dangerous patterns.
//
//   - a dangerous remote command, a remote command that builds or decodes
//     what it runs, or (on a risk = "critical" host) any command not known
//     to be read-only, or one the guard cannot read: ask;
//   - the same when unattended (claude -p, flows; nobody can answer): deny;
//   - everything else, including any purely local command: allow.
//
// A local script fed to a remote shell (ssh host bash < script.sh, cat
// script.sh | ssh host bash, or a file the same command line writes with
// a here-document) is read, at most maxLocalScript bytes, and checked as
// the remote script; one the guard cannot read makes it ask.
//
// hosts is the inventory.
func CheckWith(command string, hosts []Host, o CheckOptions) (d Decision) {
	cfg, unattended := o.Config, o.Unattended
	g := newGuardRun(hosts, cfg)
	g.raw, g.cwd = command, o.Cwd
	defer func() {
		// A bug in the analysis must not take the hook down or wave the
		// command through: fall back to the conservative text scan.
		if v := recover(); v != nil {
			if guardPanicHook != nil {
				guardPanicHook(v)
			}
			g = newGuardRun(hosts, cfg)
			g.fallback(command)
			d = g.decide(unattended)
		}
	}()
	if len(command) > maxGuardInput {
		// Too long to analyse within the hook's budget: a remote tool
		// anywhere in it is enough to ask.
		if remoteToolRE.MatchString(command) {
			g.add(finding{kind: findOpaque, host: "?", pattern: PatternTooLong, cmd: command[:200]})
		}
	} else if s, err := parseShell(command); err != nil {
		g.fallback(command)
	} else {
		g.script(s, nil, newEnv(), 0)
		if g.exhausted {
			g.fallback(command)
		}
	}
	return g.decide(unattended)
}

// guardPanicHook lets tests see panics Check recovers from.
var guardPanicHook func(v any)

// add records a finding (once per kind, host and pattern).
func (g *guardRun) add(f finding) {
	if g.quiet > 0 {
		return
	}
	if f.kind == findWrite || f.kind == findOpaque {
		f.note = g.dynamicNote(f)
	}
	key := fmt.Sprintf("%d\x00%s\x00%s", f.kind, f.host, f.pattern)
	if g.seen[key] {
		return
	}
	g.seen[key] = true
	g.findings = append(g.findings, f)
}

func (g *guardRun) dynamicNote(f finding) string {
	if !strings.HasPrefix(f.note, "unresolved") {
		return f.note
	}
	names := g.criticals
	more := ""
	if len(names) > maxShownHosts {
		names, more = names[:maxShownHosts], fmt.Sprintf(" +%d more", len(g.criticals)-maxShownHosts)
	}
	return fmt.Sprintf("host %q is not known before it runs and may be a critical host (%s%s)",
		f.host, strings.Join(names, ", "), more)
}

func (g *guardRun) decide(unattended bool) Decision {
	if len(g.findings) == 0 {
		return Decision{Action: ActionAllow}
	}
	best := g.findings[0]
	for _, f := range g.findings[1:] {
		if f.kind < best.kind {
			best = f
		}
	}
	var hosts []string
	for _, f := range g.findings {
		if f.kind == best.kind && f.pattern == best.pattern && !slices.Contains(hosts, f.host) {
			hosts = append(hosts, f.host)
		}
	}
	shown := hosts
	more := ""
	if len(shown) > maxShownHosts {
		shown, more = shown[:maxShownHosts], fmt.Sprintf(" +%d more", len(hosts)-maxShownHosts)
	}
	hostList := strings.Join(shown, ", ") + more
	reason := findingText(best, hostList)
	if best.note != "" {
		reason += " (" + best.note + ")"
	}
	reason += "."
	if others := len(g.findings) - len(hosts); others > 0 {
		// Name the most severe other finding, count the rest.
		var next *finding
		for i := range g.findings {
			f := &g.findings[i]
			if f.kind == best.kind && f.pattern == best.pattern {
				continue
			}
			if next == nil || f.kind < next.kind {
				next = f
			}
		}
		if next != nil {
			reason += " Also: " + shortFinding(*next) + "."
			if others > 1 {
				reason += fmt.Sprintf(" (+%d more finding(s))", others-1)
			}
		} else {
			reason += fmt.Sprintf(" (+%d more finding(s))", others)
		}
	}
	d := Decision{Action: ActionAsk, Host: strings.Join(hosts, ","), Pattern: best.pattern}
	if unattended {
		d.Action = ActionDeny
		reason = "unattended session, so not run: " + reason + " Run it from an interactive session to confirm it."
	}
	d.Reason = sanitizeText("adhoc guard: " + reason)
	return d
}

// findingText is the main sentence of a reason (without the final period).
func findingText(f finding, hostList string) string {
	cmd := "`" + excerpt(f.cmd) + "`"
	switch f.kind {
	case findDanger:
		return fmt.Sprintf("remote command on %s matches dangerous pattern %q: %s", hostList, f.pattern, cmd)
	case findObfuscated:
		if f.pattern == PatternUnreadableScript {
			return fmt.Sprintf("a remote shell on %s reads a script the guard cannot read (%s): %s", hostList, f.pattern, cmd)
		}
		return fmt.Sprintf("remote command on %s builds or decodes what it runs (%s), so the guard cannot check it: %s",
			hostList, f.pattern, cmd)
	case findWrite:
		return fmt.Sprintf("%s: critical host and this remote command is not known to be read-only: %s", hostList, cmd)
	}
	if f.pattern == PatternTooLong {
		return fmt.Sprintf("the command is too long (over %d KB) for the guard to check and it uses a remote tool: %s",
			maxGuardInput>>10, cmd)
	}
	return fmt.Sprintf("%s: critical host and the guard cannot read what runs there: %s", hostList, cmd)
}

// shortFinding is a few words about a secondary finding.
func shortFinding(f finding) string {
	switch f.kind {
	case findDanger:
		return fmt.Sprintf("%s matches %q", f.host, f.pattern)
	case findObfuscated:
		return fmt.Sprintf("%s: %s", f.host, f.pattern)
	case findWrite:
		return fmt.Sprintf("%s is a critical host and the command is not read-only", f.host)
	}
	return fmt.Sprintf("%s is a critical host and the guard cannot read what runs there", f.host)
}

// excerpt shortens and sanitizes a command for a reason line.
func excerpt(s string) string {
	s = strings.Join(strings.Fields(sanitizeText(s)), " ")
	if utf8.RuneCountInString(s) <= maxShownCommand {
		return s
	}
	r := []rune(s)
	return string(r[:maxShownCommand-1]) + "…"
}

// rulesFor returns the dangerous-pattern rules for t.
func (g *guardRun) rulesFor(t *target) []rule {
	key := "?"
	if t.known && !t.dynamic {
		key = "h:" + t.host.Name + "\x00" + t.host.Type
	}
	if r, ok := g.rules[key]; ok {
		return r
	}
	var pats []Pattern
	linuxish := true
	switch {
	case key == "?":
		pats = DangerousFor(Host{Type: TypeSwitch}) // every vendor + Linux
	default:
		pats = DangerousFor(t.host)
		if t.host.IsSwitch() {
			v, ok := LookupVendor(t.host.Vendor)
			linuxish = !ok || v.LinuxShell
		}
	}
	if linuxish {
		pats = append(pats, guardExtraLinux...)
		units := CriticalServices()
		pats = append(pats, servicePattern(units))
		if len(g.cfg.CriticalServices) > 0 {
			var extra []string
			for _, u := range g.cfg.CriticalServices {
				extra = append(extra, unitRegexp(u))
			}
			pats = append(pats, systemctlPattern(extra), servicePattern(extra))
		}
	}
	var out []rule
	for _, p := range pats {
		if g.disabled[strings.ToLower(p.Name)] {
			continue
		}
		if re := compileCached(p.Regexp); re != nil {
			out = append(out, rule{p.Name, re})
		}
	}
	for _, p := range g.cfg.Patterns {
		if !g.userPatternApplies(p.Target, t, key == "?") {
			continue
		}
		if re := compileCached(p.Regexp); re != nil {
			out = append(out, rule{p.Name, re})
		}
	}
	g.rules[key] = out
	return out
}

func (g *guardRun) userPatternApplies(tgt string, t *target, unknown bool) bool {
	switch tgt = strings.ToLower(tgt); {
	case tgt == "" || tgt == config.GuardTargetAll || unknown:
		return true
	case tgt == config.GuardTargetLinux:
		if !t.host.IsSwitch() {
			return true
		}
		v, ok := LookupVendor(t.host.Vendor)
		return !ok || v.LinuxShell
	case tgt == config.GuardTargetSwitch:
		return t.host.IsSwitch()
	}
	return t.host.IsSwitch() && strings.EqualFold(t.host.Vendor, tgt)
}

// allowed reports whether a configured allow regexp exempts text.
func (g *guardRun) allowed(text string) bool {
	for _, re := range g.allow {
		if re.MatchString(text) {
			return true
		}
	}
	return false
}

// matchRules adds a danger finding for each rule matching text. With
// anchored set (the command is one whose arguments are only data, like
// echo or grep), a match must start at the command itself.
func (g *guardRun) matchRules(t *target, text string, anchored bool, suffix string) bool {
	hit := false
	for _, r := range g.rulesFor(t) {
		loc := g.find(r.re, text)
		if loc == nil || (anchored && loc[0] != 0) {
			continue
		}
		g.add(finding{kind: findDanger, host: t.label, pattern: r.name + suffix, cmd: text})
		hit = true
	}
	return hit
}

type matchKey struct {
	re   *regexp.Regexp
	text string
}

// find is re.FindStringIndex(text), memoized: targets share most rules,
// and the fallback checks the same text for every host it names.
func (g *guardRun) find(re *regexp.Regexp, text string) []int {
	if len(text) < 256 {
		return re.FindStringIndex(text)
	}
	if g.matchMemo == nil {
		g.matchMemo = map[matchKey][]int{}
	}
	k := matchKey{re, text}
	if loc, ok := g.matchMemo[k]; ok {
		return loc
	}
	loc := re.FindStringIndex(text)
	g.matchMemo[k] = loc
	return loc
}

// fallback is the conservative text scan for command lines the parser
// cannot read: when the text mentions a remote tool, every inventory host
// named in it (or an unresolved host when none is) is checked with
// unanchored patterns, and critical hosts get an "unreadable" finding.
func (g *guardRun) fallback(raw string) {
	if !remoteToolRE.MatchString(raw) {
		return
	}
	g.sawRemote = true
	text := strings.Join(strings.Fields(raw), " ")
	lower := strings.ToLower(raw)
	var targets []*target
	for i, h := range g.hosts {
		if mentions(lower, strings.ToLower(h.Name)) || (h.Address != "" && mentions(lower, strings.ToLower(h.Address))) {
			targets = append(targets, g.knownTarget(i))
		}
	}
	if len(targets) == 0 {
		targets = append(targets, &target{label: "?", dynamic: true, kind: tkUnknown})
	}
	for _, t := range targets {
		g.matchRules(t, text, false, "")
		g.scanBase64(t, raw)
		if g.critical(t) {
			g.add(finding{kind: findOpaque, host: t.label, pattern: PatternOpaque, cmd: raw, note: unresolvedNote(t)})
		}
	}
}

// MentionsRemoteTool reports whether text names a remote tool (ssh, scp,
// rsync, pdsh, ansible, adhoc, ...) as a word.
func MentionsRemoteTool(text string) bool { return remoteToolRE.MatchString(text) }

var remoteToolRE = regexp.MustCompile(`(?i)(?:^|[^\w.-])(?:ssh|scp|sftp|rsync|pdsh|pdcp|clush|ansible(?:-playbook|-console|-pull)?|adhoc|mosh|autossh|sshpass|ipmitool)(?:$|[^\w-])`)

// mentions reports whether word appears in s delimited by non-name
// characters.
func mentions(s, word string) bool {
	if len(word) < 2 {
		return false
	}
	for i := 0; ; {
		j := strings.Index(s[i:], word)
		if j < 0 {
			return false
		}
		start, end := i+j, i+j+len(word)
		if (start == 0 || !hostByte(s[start-1])) && (end == len(s) || !hostByte(s[end])) {
			return true
		}
		i = start + 1
	}
}

func hostByte(c byte) bool {
	return c == '-' || c == '_' || c == '.' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

func unresolvedNote(t *target) string {
	if t.dynamic {
		return "unresolved"
	}
	return ""
}

// knownTarget builds the target for inventory host i.
func (g *guardRun) knownTarget(i int) *target {
	h := g.hosts[i]
	t := &target{label: sanitizeText(h.Name), host: h, known: true, kind: tkLinux}
	if h.IsSwitch() {
		v, ok := LookupVendor(h.Vendor)
		switch {
		case !ok:
			t.kind = tkUnknown
		case !v.LinuxShell:
			t.kind = tkCLI
		}
	}
	return t
}

// resolveHost turns a destination as written ("user@host", "host",
// "ssh://user@host:22") into a target. dynamic marks a destination built
// from an expansion the guard could not resolve.
func (g *guardRun) resolveHost(dest string, dynamic bool) *target {
	h := dest
	if rest, ok := strings.CutPrefix(strings.ToLower(h), "ssh://"); ok {
		h = rest
		if i := strings.IndexByte(h, '/'); i >= 0 {
			h = h[:i]
		}
		if i := strings.LastIndexByte(h, '@'); i >= 0 {
			h = h[i+1:]
		}
		if strings.HasPrefix(h, "[") {
			if i := strings.IndexByte(h, ']'); i > 0 {
				h = h[1:i]
			}
		} else if i := strings.LastIndexByte(h, ':'); i >= 0 {
			h = h[:i]
		}
	} else if i := strings.LastIndexByte(h, '@'); i >= 0 {
		h = h[i+1:]
	}
	h = strings.TrimSuffix(strings.TrimPrefix(h, "["), "]")
	if dynamic || h == "" || strings.ContainsAny(h, "$`{}*?[]") {
		label := sanitizeText(dest)
		if label == "" {
			label = "?"
		}
		return &target{label: label, dynamic: true, kind: tkUnknown}
	}
	lower := strings.ToLower(h)
	if i, ok := g.byName[lower]; ok {
		return g.knownTarget(i)
	}
	if i, ok := g.byAddr[lower]; ok {
		return g.knownTarget(i)
	}
	return &target{label: sanitizeText(h), kind: tkUnknown}
}

// allHosts returns targets for the whole inventory plus an unresolved one
// (for tools whose own inventory may hold more hosts than adhoc's).
func (g *guardRun) allHosts(label string, withUnknown bool) []*target {
	out := make([]*target, 0, len(g.hosts)+1)
	for i := range g.hosts {
		out = append(out, g.knownTarget(i))
	}
	if withUnknown {
		out = append(out, &target{label: label, dynamic: true, kind: tkUnknown})
	}
	return out
}
