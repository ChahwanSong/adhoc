package remote

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/guardwin"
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
	// Findings names every rule that fired (host and pattern, most severe
	// first), for confirmations that can show more than one line.
	Findings []string `json:"findings,omitempty"`
	// Refs are the findings in structured form (kind, pattern, canonical
	// host), for the maintenance window's coverage rule (guardwin.Covers).
	// Never encoded: the hook sends them to the daemon itself.
	Refs []guardwin.Ref `json:"-"`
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
	// PatternTooComplex: the analysis ran out of its work budget (regexp
	// scanning, local file bytes, wall-clock time) on a command line that
	// uses a remote tool.
	PatternTooComplex = "command too complex to check"
	// PatternUnreadableScript: a remote shell reads a script on stdin
	// that the guard cannot read (a missing local file, a program's
	// output).
	PatternUnreadableScript = "script the guard cannot read"
	// PatternGuardInput: the command (or a file tool) changes one of the
	// files the guard itself reads (config.toml, hosts.toml, the ssh config
	// and its Includes, the hosts cache, the adhoc plugin).
	PatternGuardInput = "change to a guard input file"
	// PatternSlowFS: the path lookups the check needs did not finish
	// before its deadline (a slow network mount: sshfs, NFS; or very many
	// paths), so what the command's paths reach is not known.
	PatternSlowFS = "file system too slow to check"
	// PatternPaneKeys: keys whose effect depends on the pane (history,
	// completion, yank, Escape) are typed into what may be an SSH window.
	PatternPaneKeys = "pane-dependent keys typed into an SSH window"
)

// Limits that keep Check fast (the hook's p95 budget is 20 ms) on hostile
// input: longer commands go to the text fallback, and evaluation stops
// after maxGuardSteps simple commands or maxEvalDepth nested evaluations.
//
// The work budget bounds the rest, so a crafted command line can never
// keep the synchronous hook busy past its timeout (Claude Code runs the
// tool when a hook times out): at most maxScanBytes of text run through
// the dangerous-pattern regexps (counted once per regexp run), at most
// maxLocalBytes of local script files are read, and the whole check stops
// after guardDeadline. A check that runs out asks (PatternTooComplex)
// instead of scanning further.
const (
	maxScanBytes    = 16 << 20
	maxLocalBytes   = 128 << 10
	maxGuardInput   = 64 << 10
	maxGuardSteps   = 4000
	maxScriptSteps  = 16000 // once a local script is followed (guard_exec.go)
	maxEvalDepth    = 24
	maxStaticOutput = 64 << 10
	maxShownHosts   = 5
	maxShownCommand = 160
)

// guardDeadline is a variable for the tests (the file system deadline).
var guardDeadline = 2 * time.Second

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
	// v0.11.0: irreversible operations that asked nothing before (each
	// is on guardwin.Never too).
	{PatternForcedReboot, `(?i)` + wb + `(?:(?:reboot|halt|poweroff)\s+` + anyArgs + forceTwice +
		// systemctl options may stand before or after the verb.
		`|systemctl\s+` + anyArgs + `(?:` +
		forceTwiceTok + `\s+` + anyArgs + sysPowerVerb +
		`|` + forceFlag + `\s+` + anyArgs + forceFlag + `\s+` + anyArgs + sysPowerVerb +
		`|` + forceFlag + `\s+` + anyArgs + sysPowerVerb + `\s+` + anyArgs + forceFlag +
		`|` + sysPowerVerb + `\s+` + anyArgs + forceTwice +
		`))` + we},
	{"ceph-volume lvm zap", `(?i)` + wb + `ceph-volume\s+` + anyArgs + `lvm\s+zap` + we},
	{"sg_format --format", wb + `sg_format\s+` + anyArgs + `(?:--format|-F)` + we},
	{"hdparm --security-erase", wb + `hdparm\s+` + anyArgs + `--security-erase(?:-enhanced)?` + we},
	{"cryptsetup luksErase|erase", wb + `cryptsetup\s+` + anyArgs + `(?:luksErase|erase)` + we},
	{"zpool labelclear", `(?i)` + wb + `zpool\s+labelclear` + we},
	{"rbd rm|remove", wb + `rbd\s+` + anyArgs + `(?:rm|remove)` + we},
	{"rados purge", wb + `rados\s+` + anyArgs + `purge` + we},
	{"xfs_repair -L", wb + `xfs_repair\s+` + anyArgs + `-L` + we},
}

// PatternForcedReboot is a reboot, halt or power-off forced twice (-ff,
// -f -f, --force --force): immediate, without syncing disks or stopping
// services.
const PatternForcedReboot = "reboot|halt|poweroff -ff (no sync)"

// forceFlag is one force flag: a short-option token containing f (-f,
// -df) or --force. forceTwiceTok is one short-option token with two or
// more f (-ff, -dff, -fdf). forceTwice is either of those twice, in any
// order and spelling (-f ... -f, -f ... --force, --force ... --force) or
// one token forcing twice. sysPowerVerb is a systemctl verb that powers
// the machine down.
const (
	forceFlag     = `(?:-[a-zA-Z]*f[a-zA-Z]*|--force)`
	forceTwiceTok = `-[a-zA-Z]*f[a-zA-Z]*f[a-zA-Z]*`
	forceTwice    = `(?:` + forceTwiceTok + `|` + forceFlag + `\s+` + anyArgs + forceFlag + `)`
	sysPowerVerb  = `(?:reboot|halt|poweroff|kexec)`
)

// servicePattern is the "service <unit> stop" form of the systemctl rule.
func servicePattern(units []string) Pattern {
	return Pattern{"service <critical> stop|restart", `(?i)` + wb + `service\s+(?:` + strings.Join(units, "|") +
		`)(?:\.service)?\s+(?:stop|restart|force-reload)` + we}
}

// Names of the systemctl rules on critical units: stopping or restarting
// one (a maintenance step a window may cover), and disabling, masking or
// killing it (which can leave a node unreachable after its next reboot:
// never covered).
const (
	PatternSystemctlStop    = "systemctl stop|restart <critical>"
	PatternSystemctlDisable = "systemctl disable|mask|kill <critical>"
	// patternSystemctlV010 is the v0.10 name of both rules: [guard]
	// disable may still name it.
	patternSystemctlV010 = "systemctl stop|restart|disable <critical>"
)

// systemctlPatterns are LinuxDangerous' systemctl rules for units (stop
// or restart, then disable, mask or kill).
func systemctlPatterns(units []string) []Pattern {
	u := `(?:` + strings.Join(units, "|") + `)(?:\.service)?` + we
	return []Pattern{
		{PatternSystemctlStop, `(?i)` + wb + `systemctl\s+` + anyArgs + `(?:stop|restart)\s+` + anyArgs + u},
		{PatternSystemctlDisable, `(?i)` + wb + `systemctl\s+` + anyArgs + `(?:disable|mask|kill)\s+` + anyArgs + u},
	}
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
	findProtected                     // changes a file the guard reads (CheckOptions.Protected)
	findLocal                         // a flow worker's destructive local command (CheckOptions.Flow)
	findSelf                          // drives adhoc itself: its tmux server, CLI, socket (guard_self.go)
)

type finding struct {
	kind    findingKind
	host    string // target label
	pattern string
	cmd     string // excerpt of the offending command
	note    string // extra context for the reason
	path    string // PatternUnreadableScript: the local file ("" = a program's output); findProtected: the file as shown
	why     string // PatternUnreadableScript: why it could not be read
	loc     string // inside followed local scripts: "fix.sh:3 → lib/inner.sh:7"
	via     string // run by a launcher: "typed into tmux pane ssh-stor1", "run by vim -c"

	// The target of a findDanger finding (addAt): its canonical inventory
	// name ("" = unknown), whether it is known, unresolved or critical.
	// fallback: added by the text scan of an unparsed command line.
	canon                    string
	known, dynamic, critical bool
	fallback                 bool
	// mapped: the tool resolves the target through its own configuration
	// (target.mapped). indirectDup: the same finding was also raised
	// indirectly (a followed script, a launcher), deduplicated into this
	// one.
	mapped, indirectDup bool
	// interp: raised inside a followed interpreter script (or python -c
	// text): a "?" host there is one the program holds in a variable, and
	// a dynamic command gets the hint for program text (decide). python:
	// that program is Python (the hint's example is). send: raised for
	// what a Python ssh library sends (pySends): its host is the one the
	// client connected to.
	interp, python, send bool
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
	// mapped: the tool resolves this name through its own configuration
	// (ssh -F, an ansible inventory, a pdsh/clush group), so it may reach
	// another host, or more hosts, than adhoc's inventory says. It
	// changes no decision; no maintenance window covers such a target.
	mapped bool
}

// critical reports whether write findings on t matter: t is critical, or
// t is unresolved and could be any host while some host is critical.
func (g *guardRun) critical(t *target) bool {
	return t.host.IsCritical() || (t.dynamic && g.anyCritical)
}

// guardRun is the state of one Check call.
type guardRun struct {
	curScripts  []*shScript // the scripts being evaluated, innermost last (prefetchAfterCd)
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

	start      time.Time // when the check started
	deadline   time.Time // the check gives up after this (zero = never)
	timedOut   bool      // the deadline (not the byte budget) stopped the analysis
	fs         *fsView   // the check's file system lookups (nil: ask every time)
	scanBytes  int       // text bytes run through regexps so far
	overBudget bool      // the work budget ran out: stop scanning, ask

	// Local files read as scripts: their content must never be quoted in
	// a reason (the model reads deny reasons; the hook runs before Claude
	// Code's own Read rules).
	localReads int                  // contents taken from local files (or text derived from them)
	localBytes int                  // bytes read from disk
	localFiles []string             // their paths, for the reason
	localCache map[string]localRead // absolute path -> what reading it gave
	fsGen      int                  // local commands so far that may have changed files

	raw     string               // the whole command line (for local fallbacks)
	cwd     string               // the command's working directory ("" = unknown, e.g. after cd)
	inherit *stdinInfo           // stdin of the remote script being evaluated
	written map[string]*fileText // files the command line itself writes
	rawDone bool                 // rawFallback ran

	// linkRisk: a program evaluated so far may make or replace a file
	// system entry (fsRisk); linkRiskRaw: the line as typed names one.
	linkRisk, linkRiskRaw, linkRiskScanned bool
	// linkRiskPrior: linkRisk once the local command being evaluated has
	// expanded its words and redirections, before it runs (it resolves
	// its own paths before it can make a link).
	linkRiskPrior bool

	flowMode bool // CheckOptions.Flow: check destructive local commands too
	cdSeen   bool // the command line changes directory: relative paths are unknown

	// Local scripts the command line runs (guard_exec.go): the directories
	// a relative script name may be resolved in (nil = unknown), the
	// scripts being evaluated (innermost last), what reading each gave, and
	// the bytes read for text scans of oversized scripts.
	hookCwd       string // CheckOptions.Cwd as given (g.cwd forgets it after a cd)
	execDirs      []string
	dirsUnknown   bool     // the directory may also be one the guard cannot name (cd "$X", popd)
	dirTails      []string // literal tails of such directories ("adhoc" of cd "$X/adhoc")
	staticDir     string   // the directory of a static $(cd DIR && pwd) being computed
	tmuxBuffers   map[string]tmuxBuffer
	tmuxPanes     map[string]*keyEditor // the line editor of each pane typed into (tmuxType)
	scripts       []*scriptFrame
	execCache     map[string]execRead
	scanFileBytes int
	followed      int                  // local script files evaluated or scanned
	copies        map[string]string    // cp/mv/ln/install destination (cleaned) -> source, for scripts run after
	copyAlt       map[string][]string  // copies key -> every source it may be, when the guard cannot pair them (a cd it cannot pin down)
	madeEntries   map[string]madeEntry // cp/mv/ln/install destination (cleaned) -> what may be there afterwards (mayBeLink)
	linkDestDyn   bool                 // an ln whose destination the guard cannot name ran on the line
	linkDestTails []string             // the literal last names of ln destinations in a directory the guard cannot name
	madeDirs      map[string]bool      // directories mkdir on the line may make (cleaned), parents included
	runTimeRead   bool                 // a file was read through a link the line makes (lk/../x)
	altDepth      int                  // nesting of readExecAlt
	movedAway     map[string]bool      // mv sources on the line (cleaned)
	copySpell     map[string]string    // copies key -> the destination as spelled (sameSpelling)
	partialReads  []dirText            // texts of a file read in only some of the directories it may be in (readLocalWhy), or as it is now (staleRead)
	argv0         argv0Ctx             // $0 of a script a local shell reads on stdin (localSpecial)
	lastByDir     []dirText            // readLocalWhy's last fully read result, file by file with its directory (stdin)
	fdScopes      []fdScope            // redirections in effect for the local command being evaluated, outermost first (fdText)
	execRedirs    []eredir             // redirections exec made on the line (exec 9<file), all of which may be in effect
	fdDepth       int                  // nesting of fdText (a descriptor redirected to another, or to itself)
	cmdScopeBase  int                  // scopeBase of the command being run (its words were expanded outside its redirections)
	funcs         map[string]shElem    // functions defined in followed local scripts, evaluated when called
	inFunc        map[string]bool      // functions being evaluated (recursion)
	funcMemo      map[string]bool      // function calls already evaluated (name, definition, variables, directory)
	funcDefs      int                  // function definitions with a new body so far (part of the memo key)
	makeStack     []string             // make runs being evaluated (makefile, targets, variables)
	makeDry       bool                 // recipes of make -n are being evaluated (MAKEFLAGS: nested makes are dry too)
	remoteCopies  map[string]string    // host:path a local file was copied to (scp, rsync) -> the local source

	protected  *ProtectedFiles // CheckOptions.Protected (nil = none)
	scriptArgs string          // the arguments of the interpreter script about to be followed (scriptFrame.args)
	scriptLang string          // the interpreter family it is run by (scriptFrame.lang)
	scriptSafe bool            // it is run by python -I (pySafePath; scriptFrame.safePath)
	via        string          // the launcher whose text is being evaluated (finding.via)
	unattended bool            // decide's argument (reason wording)

	// Python literal bindings (guard_pybind.go): inlineInterp > 0 while
	// interpreter program text from the command line (python -c) is
	// evaluated.
	inlineInterp int
	// inlinePython > 0 while that text is Python's; inSend > 0 while
	// pySends checks what an ssh library sends (finding.python, .send).
	inlinePython, inSend int

	self      *SelfContext    // CheckOptions.Self (nil = no tmux-server or socket rules)
	tmuxCur   serverKind      // the server of the tmux invocation being evaluated (0 = none)
	tmuxInner serverKind      // the server of the tmux commands being evaluated for if-shell/run-shell -C (0 = none)
	tmuxMade  map[string]bool // tmux window and session names the command line creates

	inFallback int // >0 while fallbackScan matches (finding.fallback)

	// addCalls counts findings raised (deduplicated or not), and
	// remoteExtra the remote commands that raised none (guardwin.Ref
	// Bundled): a command evaluated on a remote target, a switch CLI
	// line, an upload or a command the guard cannot see.
	addCalls    int
	remoteExtra int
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
		name := normHost(h.Name)
		if _, dup := g.byName[name]; !dup && name != "" {
			g.byName[name] = i
		}
		if a := normHost(h.Address); a != "" {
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
		d = strings.ToLower(strings.TrimSpace(d))
		g.disabled[d] = true
		if d == patternSystemctlV010 {
			g.disabled[strings.ToLower(PatternSystemctlStop)] = true
			g.disabled[strings.ToLower(PatternSystemctlDisable)] = true
		}
	}
	return g
}

// ShareCriticalRisk returns hosts (a copy when anything changes) where
// every host that reaches the same machine as a risk = "critical" host is
// critical too: another ssh alias with the same address and port, an alias
// whose HostName is the critical host's name, or one named after the
// critical host's address (same port). Otherwise `ssh s1` or `ssh
// 10.0.1.11` would bypass the rule that `ssh stor1` triggers. Hosts on the
// same address but another port (devices behind one console server) stay
// as they are. Names and addresses compare as normHost does (case, one
// trailing dot, legacy IPv4 forms). The Hosts tab and the exec popup show
// this effective risk, so they agree with the guard.
func ShareCriticalRisk(hosts []Host) []Host { return shareCriticalRisk(hosts) }

func shareCriticalRisk(hosts []Host) []Host {
	keys := map[string]bool{}
	for _, h := range hosts {
		if h.IsCritical() {
			if k := normHost(h.Name); k != "" {
				keys["n:"+k] = true
			}
			if k := normHost(h.Address); k != "" {
				keys["a:"+k+":"+portKey(h.Port)] = true
			}
		}
	}
	if len(keys) == 0 {
		return hosts
	}
	shares := func(h Host) bool {
		name, addr, port := normHost(h.Name), normHost(h.Address), portKey(h.Port)
		return keys["n:"+name] || (addr != "" && keys["n:"+addr]) ||
			(addr != "" && keys["a:"+addr+":"+port]) || keys["a:"+name+":"+port]
	}
	var out []Host
	for i, h := range hosts {
		if h.IsCritical() || !shares(h) {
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

func portKey(p int) string {
	if p <= 0 {
		p = DefaultSSHPort
	}
	return strconv.Itoa(p)
}

// normHost is the form in which the guard compares host names and
// addresses: lower case without brackets or one trailing dot (`ssh
// stor1.example.net.` reaches the same machine), and IP addresses in
// canonical form, including the legacy IPv4 notations getaddrinfo accepts
// (0x0a00000b, 10.0.11, 012.0.0.11).
func normHost(s string) string {
	s = strings.ToLower(strings.Trim(strings.TrimSpace(s), "[]"))
	if len(s) > 1 {
		s = strings.TrimSuffix(s, ".")
	}
	if ip, ok := inetAton(s); ok {
		return ip
	}
	if ip := net.ParseIP(s); ip != nil {
		return ip.String()
	}
	return s
}

// inetAton parses s with inet_aton(3) rules (1 to 4 parts, each decimal,
// octal with a leading 0, or hex with 0x) into a dotted quad.
func inetAton(s string) (string, bool) {
	if s == "" || len(s) > 64 {
		return "", false
	}
	parts := strings.Split(s, ".")
	if len(parts) > 4 {
		return "", false
	}
	vals := make([]uint64, len(parts))
	for i, p := range parts {
		base := 10
		switch {
		case p == "":
			return "", false
		case len(p) > 2 && p[:2] == "0x":
			base, p = 16, p[2:]
		case len(p) > 1 && p[0] == '0':
			base, p = 8, p[1:]
		}
		v, err := strconv.ParseUint(p, base, 32)
		if err != nil {
			return "", false
		}
		vals[i] = v
	}
	var ip uint64
	last := len(vals) - 1
	for i := 0; i < last; i++ {
		if vals[i] > 0xff {
			return "", false
		}
		ip |= vals[i] << (24 - 8*uint(i))
	}
	if vals[last] >= 1<<(8*uint(4-last)) {
		return "", false
	}
	ip |= vals[last]
	return fmt.Sprintf("%d.%d.%d.%d", ip>>24, ip>>16&0xff, ip>>8&0xff, ip&0xff), true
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
	// Flow: the command runs in a worker of adhoc's flow engine
	// ($ADHOC_FLOW set). Destructive local commands are then checked as
	// well (guard_flow.go): rm outside the working directory, git
	// commands that discard work, rewrite branches, push or change
	// configuration, disk and process killers, tmux, go -exec/-toolexec.
	Flow bool
	// Protected are the files the guard itself reads (GuardInputFiles): a
	// command that writes, moves, deletes or changes the mode of one asks
	// (PatternGuardInput). nil checks nothing of the kind.
	Protected *ProtectedFiles
	// Self describes the adhoc instance whose own controls the guard
	// protects (guard_self.go): which tmux server is adhoc's, its control
	// socket, the caller's pane. nil turns off the tmux-server and socket
	// rules; the adhoc-verb rules always apply.
	Self *SelfContext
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
//   - in a flow worker (o.Flow), also a destructive local command: deny;
//   - everything else, including any other local command: allow.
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
	g.raw, g.cwd, g.flowMode, g.protected, g.self = command, o.Cwd, o.Flow, o.Protected, o.Self
	if filepath.IsAbs(o.Cwd) {
		g.hookCwd = filepath.Clean(o.Cwd)
		g.execDirs = []string{g.hookCwd}
	} else {
		g.dirsUnknown = true
	}
	g.start = time.Now()
	g.deadline = g.start.Add(guardDeadline)
	g.fs = newFSView(g.deadline)
	defer func() {
		// A bug in the analysis must not take the hook down or wave the
		// command through: fall back to the conservative text scan.
		if v := recover(); v != nil {
			if guardPanicHook != nil {
				guardPanicHook(v)
			}
			g = newGuardRun(hosts, cfg)
			g.raw, g.flowMode, g.protected, g.self = command, o.Flow, o.Protected, o.Self
			g.start = time.Now()
			g.deadline = g.start.Add(guardDeadline)
			g.fs = newFSView(g.deadline)
			g.fallback(command)
			g.protectedFallback(command)
			g.flowFallback(command)
			g.selfFallback(command)
			g.budgetFinding(command)
			d = g.decide(unattended)
		}
	}()
	if len(command) > maxGuardInput {
		// Too long to analyse within the hook's budget: a remote tool
		// anywhere in it is enough to ask.
		if remoteToolRE.MatchString(command) {
			g.add(finding{kind: findOpaque, host: "?", pattern: PatternTooLong, cmd: command[:200]})
		}
		if g.flowMode {
			g.add(finding{kind: findLocal, host: "", pattern: PatternLocal + PatternTooLong, cmd: command[:200]})
		}
		g.protectedFallback(command)
		g.selfFallback(command)
	} else if s, err := parseShell(command); err != nil {
		g.fallback(command)
		g.flowFallback(command)
		g.protectedFallback(command)
		g.selfFallback(command)
	} else {
		g.script(s, nil, newEnv(), 0)
		if g.exhausted && !g.overBudget {
			g.fallback(command)
			g.flowFallback(command)
		}
		if g.exhausted {
			// The analysis stopped (step limit, work budget, deadline):
			// what it did not reach is matched as text, as for a command
			// it could not parse. (v0.11.3 ran the tmux scan on a step-limit
			// cut only; a tmux -L of another server is not adhoc's.)
			g.protectedFallback(command)
			g.selfFallbackWith(command, !g.overBudget || !g.otherTmuxOnly(command))
		}
	}
	if g.flowMode && g.overBudget {
		g.flowFallback(command)
	}
	g.budgetFinding(command)
	return g.decide(unattended)
}

// budgetFinding asks when the work budget ran out on a command line that
// uses a remote tool, or that runs local scripts while the inventory is
// not empty: the guard did not finish checking it.
//
// Whatever the command, it asks when the deadline withheld a path lookup
// (the file system view expired): the self-protection and guard input
// rules could not see what the command's paths reach. And when the
// deadline stopped the analysis after it spent most of its time waiting
// for the file system, the reason says so (PatternSlowFS) and it asks
// whatever the command; when the time went to the analysis itself, it is
// PatternTooComplex. One such finding at most, so the reason still names
// a concrete finding (decide).
func (g *guardRun) budgetFinding(command string) {
	cut := g.fs.stopped()
	switch {
	case g.slowFS():
		g.add(finding{kind: findOpaque, host: "?", pattern: PatternSlowFS, cmd: command})
	case cut:
		g.add(finding{kind: findOpaque, host: "?", pattern: PatternTooComplex, note: notePathsCut, cmd: command})
	case g.overBudget && (g.sawRemote || remoteToolRE.MatchString(command) || (g.followed > 0 && len(g.hosts) > 0)):
		g.add(finding{kind: findOpaque, host: "?", pattern: PatternTooComplex, cmd: command})
	}
}

// notePathsCut marks a PatternTooComplex finding for path checks the
// deadline cut short on a file system that answered quickly.
const notePathsCut = "paths cut"

// noteRunTime marks a PatternTooComplex finding for a script file that is
// only chosen when the command runs (find -exec bash {}, a descriptor the
// guard cannot resolve, a ".." through a link the line makes).
const noteRunTime = "chosen at run time"

// slowFS reports whether the deadline stopped the check (a path lookup
// withheld, or the analysis) after it spent at least half its time
// waiting for the file system.
func (g *guardRun) slowFS() bool {
	if g.fs == nil || !g.fs.expired && !g.timedOut {
		return false
	}
	return g.fs.waited*2 >= time.Since(g.start)
}

// spend accounts for n bytes of regexp scanning and reports whether the
// work budget still allows it.
func (g *guardRun) spend(n int) bool {
	if g.overBudget {
		return false
	}
	g.scanBytes += n
	late := !g.deadline.IsZero() && time.Now().After(g.deadline)
	if g.scanBytes > maxScanBytes || late {
		g.overBudget, g.exhausted = true, true
		g.timedOut = g.timedOut || late
		return false
	}
	return true
}

// guardPanicHook lets tests see panics Check recovers from.
var guardPanicHook func(v any)

// add records a finding (once per kind, host and pattern).
func (g *guardRun) add(f finding) {
	if g.quiet > 0 {
		return
	}
	g.addCalls++
	key := fmt.Sprintf("%d\x00%s\x00%s", f.kind, f.host, f.pattern)
	if f.loc == "" {
		f.loc = g.scriptLoc()
	}
	if f.via == "" {
		f.via = g.via
	}
	if g.inFallback > 0 {
		f.fallback = true
	}
	if n := len(g.scripts); n > 0 {
		fr := g.scripts[n-1]
		f.interp = fr.interp
		f.python = fr.interp && (fr.python() || strings.HasPrefix(fr.lang, "python"))
	} else {
		f.interp = g.inlineInterp > 0
		f.python = g.inlinePython > 0
	}
	f.send = g.inSend > 0
	if g.seen[key] {
		// The same finding again, maybe through a path that makes it
		// uncoverable (ssh -F cfg gpu3 after ssh gpu3): keep the worst.
		for i := range g.findings {
			e := &g.findings[i]
			if e.kind != f.kind || e.host != f.host || e.pattern != f.pattern {
				continue
			}
			e.known = e.known && f.known
			e.dynamic = e.dynamic || f.dynamic
			e.critical = e.critical || f.critical
			e.fallback = e.fallback || f.fallback
			e.mapped = e.mapped || f.mapped
			e.indirectDup = e.indirectDup || f.loc != "" || f.via != "" || f.indirectDup
			if e.canon != f.canon {
				e.canon = ""
			}
			break
		}
		return
	}
	g.seen[key] = true
	g.findings = append(g.findings, f)
}

// addAt is add for a finding on target t: it records the target's
// canonical name and whether it is known, unresolved or critical (Refs).
func (g *guardRun) addAt(t *target, f finding) {
	if t != nil {
		f.known, f.dynamic, f.critical, f.mapped = t.known, t.dynamic, g.critical(t), t.mapped
		if t.known && !t.dynamic {
			f.canon = sanitizeText(t.host.Name)
		}
	}
	g.add(f)
}

// refKinds maps finding kinds to guardwin kinds.
var refKinds = map[findingKind]string{
	findDanger: guardwin.KindDanger, findObfuscated: guardwin.KindObfuscated, findWrite: guardwin.KindWrite,
	findOpaque: guardwin.KindOpaque, findProtected: guardwin.KindProtected, findLocal: guardwin.KindLocal,
	findSelf: guardwin.KindSelf,
}

// refs are g.findings as guardwin refs.
func (g *guardRun) refs() []guardwin.Ref {
	out := make([]guardwin.Ref, 0, len(g.findings))
	raw := collapse(g.raw)
	for _, f := range g.findings {
		// A remote command whose text is not on the command line as typed
		// was built, decoded or read by the guard (base64 piped to a
		// shell, a variable's value, a here-document fed by a program):
		// indirect, so no window covers it.
		literal := f.cmd != "" && strings.Contains(raw, collapse(f.cmd))
		kind := refKinds[f.kind]
		if kind == "" {
			kind = "unknown"
		}
		out = append(out, guardwin.Ref{
			Kind: kind, Pattern: f.pattern, Host: f.canon, Label: f.host,
			Known: f.known, Dynamic: f.dynamic, Critical: f.critical,
			Indirect: f.loc != "" || f.via != "" || f.indirectDup || g.localReads > 0 || !literal,
			Fallback: f.fallback, Mapped: f.mapped, Bundled: g.remoteExtra > 0,
		})
	}
	return out
}

func (g *guardRun) dynamicNote(f finding) string {
	if f.pattern == PatternPaneKeys && g.localReads > 0 {
		return "" // the pane may be named by a local file's content
	}
	if f.note == noteRunTime {
		return "" // the reason says it
	}
	if f.kind != findWrite && f.kind != findOpaque || !strings.HasPrefix(f.note, "unresolved") {
		return f.note
	}
	names := g.criticals
	more := ""
	if len(names) > maxShownHosts {
		names, more = names[:maxShownHosts], fmt.Sprintf(" +%d more", len(g.criticals)-maxShownHosts)
	}
	host := fmt.Sprintf("host %q", f.host)
	if f.host == hostHeldInVariable {
		host = "the host"
	}
	return fmt.Sprintf("%s is not known before it runs and may be a critical host (%s%s)",
		host, strings.Join(names, ", "), more)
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
		if h := g.hostShown(f); f.kind == best.kind && f.pattern == best.pattern && !slices.Contains(hosts, h) {
			hosts = append(hosts, h)
		}
	}
	shown := hosts
	more := ""
	if len(shown) > maxShownHosts {
		shown, more = shown[:maxShownHosts], fmt.Sprintf(" +%d more", len(hosts)-maxShownHosts)
	}
	hostList := strings.Join(shown, ", ") + more
	g.unattended = unattended
	reason := g.findingText(best, hostList)
	shownBest := best
	shownBest.host = g.hostShown(best)
	if note := g.dynamicNote(shownBest); note != "" {
		reason += " (" + note + ")"
	}
	reason += "."
	if best.kind == findObfuscated && best.pattern == PatternDynamic {
		// Say which form the guard can check.
		switch {
		case best.send:
			reason += " " + hintDynamicSend
		case best.python:
			reason += " " + hintDynamicProgram
		case best.interp:
			reason += " " + hintDynamicInterp
		default:
			reason += " " + hintDynamicShell
		}
	}
	if others := len(g.findings) - len(hosts); others > 0 {
		// Name the most severe other finding, count the rest: a finding
		// that says what the command does before one that says the guard
		// could not finish (a self-protection finding is not hidden
		// behind a slow file system).
		var next *finding
		for i := range g.findings {
			f := &g.findings[i]
			if f.kind == best.kind && f.pattern == best.pattern {
				continue
			}
			if next == nil || unfinished(*next) && !unfinished(*f) || unfinished(*next) == unfinished(*f) && f.kind < next.kind {
				next = f
			}
		}
		if next != nil {
			reason += " Also: " + g.shortFinding(*next) + "."
			if others > 1 {
				reason += fmt.Sprintf(" (+%d more finding(s))", others-1)
			}
		} else {
			reason += fmt.Sprintf(" (+%d more finding(s))", others)
		}
	}
	d := Decision{Action: ActionAsk, Host: strings.Join(hosts, ","), Pattern: best.pattern, Refs: g.refs()}
	// Every finding, most severe first, for the confirmations a human
	// answers (exec, the quick-exec popup): the reason names two at most.
	ordered := slices.Clone(g.findings)
	slices.SortStableFunc(ordered, func(a, b finding) int { return int(a.kind) - int(b.kind) })
	for _, f := range ordered {
		if line := sanitizeText(g.shortFinding(f)); !slices.Contains(d.Findings, line) {
			d.Findings = append(d.Findings, line)
		}
	}
	switch {
	case best.kind == findLocal:
		// Flow workers only; no approval lifts it.
		d.Action = ActionDeny
		reason = "flow worker, so not run: " + reason + " Do it another way, or leave it to the user (mention it in your report)."
	case unattended && best.kind == findProtected:
		d.Action = ActionDeny
		reason = "unattended session, so not run: " + reason + " Change it from an interactive session."
	case unattended:
		d.Action = ActionDeny
		reason = "unattended session, so not run: " + reason + " Run it from an interactive session to confirm it."
	}
	d.Reason = sanitizeText("adhoc guard: " + reason)
	return d
}

// The hints a dynamic-command reason ends with: the form that passes.
const (
	hintDynamicProgram = `Write the remote command as a string literal in the call, e.g. subprocess.run(["ssh", host, "uptime"]) (a constant or a literal table resolves when Python runs it with -I: python3 -I script.py), or use adhoc exec -H <hosts> -- '<cmd>'.`
	hintDynamicSend    = `Write the remote command as a string literal in the call, e.g. client.exec_command("uptime"), or use adhoc exec -H <hosts> -- '<cmd>'.`
	hintDynamicInterp  = `Write the remote command as a string literal in the call, or use adhoc exec -H <hosts> -- '<cmd>'.`
	hintDynamicShell   = `Write the remote command literally, e.g. ssh host 'uptime'.`
)

// hostHeldInVariable is how a reason names a host an interpreter program
// holds in a variable (the guard sees "$GUARD_ARG", or "?" in its text
// scan).
const hostHeldInVariable = "a host held in a variable"

// hostConnected is how a reason names the host a Python ssh library
// client sends a command to (pySends).
const hostConnected = "the connected host"

// hostShown is the label a reason shows for f's target. Not for the "?"
// of PatternOpaque: that is the text scan of a whole program, whose
// hosts may well be literals.
func (g *guardRun) hostShown(f finding) string {
	switch {
	case f.send && (f.host == "?" || strings.Contains(f.host, "GUARD_ARG")):
		return hostConnected
	case f.interp && f.host == "?" && f.pattern != PatternOpaque:
		return hostHeldInVariable
	}
	return g.showHost(f.host)
}

// unresolvedHost reports a finding whose host is not known: it may be a
// critical host, it is not known to be one.
func unresolvedHost(f finding) bool {
	return f.dynamic || f.host == "?" || f.host == "" || strings.Contains(f.host, "GUARD_ARG")
}

// showHost is the label a reason shows for a target. Once a local file was
// read, a label that is not an inventory host name may come from the
// file's content, so it is not shown.
func (g *guardRun) showHost(label string) string {
	if strings.Contains(label, "$GUARD_ARG") || strings.Contains(label, "${GUARD_ARG}") {
		return hostHeldInVariable // an expression of interpreter program text (callArgv)
	}
	if g.localReads == 0 || label == "?" || label == "" {
		return label
	}
	if i, ok := g.byName[normHost(label)]; ok && strings.EqualFold(sanitizeText(g.hosts[i].Name), label) {
		return label
	}
	return "an unlisted host"
}

// shownCmd is the command a reason quotes for f: its excerpt, or, once a
// local file was read (whose content may be secret, and which f.cmd may
// be built from), the command line as typed and the files it read. A
// finding inside a followed local script also names where ("at
// fix.sh:3"), never what the line says.
func (g *guardRun) shownCmd(f finding) string {
	at := ""
	if f.loc != "" {
		at = " at " + sanitizeText(f.loc)
	}
	if g.localReads == 0 {
		via := ""
		if f.via != "" {
			via = sanitizeText(f.via) + ": "
		}
		return via + "`" + excerpt(f.cmd) + "`" + at
	}
	// File names are shown (relative to the hook's cwd or ~-shortened),
	// never their lines.
	var files []string
	for _, p := range g.localFiles {
		if p = g.shortPath(p); !slices.Contains(files, p) {
			files = append(files, p)
		}
	}
	more := ""
	if len(files) > 3 {
		files, more = files[:3], fmt.Sprintf(" +%d more", len(files)-3)
	}
	return "`" + excerpt(g.raw) + "` (lines of " + strings.Join(files, ", ") + more + " are not shown)" + at
}

// shortPath is how a reason names a local file: relative to the hook's
// cwd when under it, else ~-shortened.
func (g *guardRun) shortPath(p string) string {
	if g.hookCwd != "" {
		if rel, err := filepath.Rel(g.hookCwd, p); err == nil && !strings.HasPrefix(rel, "..") {
			return sanitizeText(rel)
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" && home != "/" {
		if rest, ok := strings.CutPrefix(p, home+"/"); ok {
			return sanitizeText("~/" + rest)
		}
	}
	return sanitizeText(p)
}

// findingText is the main sentence of a reason (without the final period).
func (g *guardRun) findingText(f finding, hostList string) string {
	cmd := g.shownCmd(f)
	switch f.kind {
	case findDanger:
		if f.loc != "" && g.localReads > 0 {
			// A followed script: where, not what.
			last := f.loc
			if i := strings.LastIndex(last, " → "); i >= 0 {
				last = last[i+len(" → "):]
			}
			return fmt.Sprintf("`%s` runs a remote command on %s at %s that matches dangerous pattern %q (script lines are not shown; open %s to check)",
				excerpt(g.raw), hostList, sanitizeText(f.loc), f.pattern, sanitizeText(last))
		}
		return fmt.Sprintf("remote command on %s matches dangerous pattern %q: %s", hostList, f.pattern, cmd)
	case findObfuscated:
		if f.pattern == PatternUnreadableScript {
			src := "the output of a local command"
			if f.path != "" {
				src = "a local file"
				if strings.Contains(g.raw, f.path) {
					src = "`" + excerpt(f.path) + "`"
				}
			}
			why := ""
			if f.why != "" {
				why = " (" + f.why + ")"
			}
			return fmt.Sprintf("a remote shell on %s reads %s, a %s%s: %s", hostList, src, PatternUnreadableScript, why, cmd)
		}
		return fmt.Sprintf("remote command on %s builds or decodes what it runs (%s), so the guard cannot check it: %s",
			hostList, f.pattern, cmd)
	case findWrite:
		return fmt.Sprintf("%s: critical host and this remote command is not known to be read-only: %s", hostList, cmd)
	case findLocal:
		return fmt.Sprintf("a flow worker may not run this local command (%s): %s", strings.TrimPrefix(f.pattern, PatternLocal), cmd)
	case findProtected:
		role := g.protected.Role(f.path)
		if g.unattended {
			return fmt.Sprintf("%s %s: %s", f.path, role, cmd)
		}
		return fmt.Sprintf("%s %s; confirm this change: %s", f.path, role, cmd)
	case findSelf:
		return g.selfText(f)
	}
	if f.pattern == PatternPaneKeys {
		return fmt.Sprintf("%s: keys whose effect depends on the pane (history, completion, yank, Escape) are typed into what may be an SSH window, so the guard cannot tell what runs: %s",
			hostList, cmd)
	}
	if f.pattern == PatternTooLong {
		return fmt.Sprintf("the command is too long (over %d KB) for the guard to check and it uses a remote tool: %s",
			maxGuardInput>>10, cmd)
	}
	if f.pattern == PatternTooComplex && f.note == notePathsCut {
		return fmt.Sprintf("the command is too complex for the guard to finish checking in time: it ran out of time checking what the paths it names reach: %s", cmd)
	}
	if f.pattern == PatternTooComplex && f.note == noteRunTime {
		return fmt.Sprintf("the command runs a local script the guard cannot know before it runs (a file find or xargs picks, a descriptor it cannot resolve, or a path through a link the line makes): %s", cmd)
	}
	if f.pattern == PatternTooComplex {
		return fmt.Sprintf("the command is too complex for the guard to finish checking in time, and it uses a remote tool or runs local scripts that may: %s", cmd)
	}
	if f.pattern == PatternSlowFS {
		return fmt.Sprintf("the guard ran out of time resolving the paths this command names (the file system under them is slow, such as sshfs or NFS, or there are very many), so it could not check what they reach: %s", cmd)
	}
	if unresolvedHost(f) {
		return fmt.Sprintf("%s: may be a critical host and the guard cannot read what runs there: %s", hostList, cmd)
	}
	return fmt.Sprintf("%s: critical host and the guard cannot read what runs there: %s", hostList, cmd)
}

// unfinished reports whether f says only that the guard could not finish
// checking (too long, too complex, a file system too slow).
func unfinished(f finding) bool {
	return f.kind == findOpaque && (f.pattern == PatternTooLong || f.pattern == PatternTooComplex || f.pattern == PatternSlowFS)
}

// shortFinding is a few words about a secondary finding.
func (g *guardRun) shortFinding(f finding) string {
	unresolved := unresolvedHost(f)
	f.host = g.hostShown(f)
	switch f.kind {
	case findDanger:
		return fmt.Sprintf("%s matches %q", f.host, f.pattern)
	case findObfuscated:
		return fmt.Sprintf("%s: %s", f.host, f.pattern)
	case findWrite:
		if strings.HasPrefix(f.note, "unresolved") {
			// An unresolved target (a pane id, $WCOLL, a pattern) may be a
			// critical host; it is not known to be one.
			return fmt.Sprintf("%s may be a critical host and the command is not read-only", f.host)
		}
		return fmt.Sprintf("%s is a critical host and the command is not read-only", f.host)
	case findLocal:
		return f.pattern
	case findProtected:
		return fmt.Sprintf("changes %s, which %s", f.path, g.protected.Role(f.path))
	case findSelf:
		return f.pattern
	}
	switch f.pattern {
	case PatternTooLong, PatternTooComplex, PatternSlowFS, PatternPaneKeys:
		return f.pattern
	}
	if unresolved {
		return fmt.Sprintf("%s may be a critical host and the guard cannot read what runs there", f.host)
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
			linuxish = !ok || v.LinuxShell || !BuiltinVendor(t.host.Vendor)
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
			pats = append(pats, systemctlPatterns(extra)...)
			pats = append(pats, servicePattern(extra))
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
		return !ok || v.LinuxShell || !BuiltinVendor(t.host.Vendor)
	case tgt == config.GuardTargetSwitch:
		return t.host.IsSwitch()
	}
	return t.host.IsSwitch() && strings.EqualFold(t.host.Vendor, tgt)
}

// allowed reports whether a configured allow regexp exempts text.
func (g *guardRun) allowed(text string) bool {
	for _, re := range g.allow {
		if g.spend(len(text)) && re.MatchString(text) {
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
		loc, ok := g.find(r.re, text)
		if !ok {
			return hit // out of budget
		}
		if loc == nil || (anchored && loc[0] != 0) {
			continue
		}
		g.addAt(t, finding{kind: findDanger, host: t.label, pattern: r.name + suffix, cmd: text})
		hit = true
	}
	return hit
}

type matchKey struct {
	re   *regexp.Regexp
	text string
}

// find is re.FindStringIndex(text), memoized: targets share most rules,
// and the fallback checks the same text for every host it names. ok is
// false when the work budget does not allow the run (spend).
func (g *guardRun) find(re *regexp.Regexp, text string) (loc []int, ok bool) {
	if len(text) < 256 {
		if !g.spend(len(text)) {
			return nil, false
		}
		return re.FindStringIndex(text), true
	}
	if g.matchMemo == nil {
		g.matchMemo = map[matchKey][]int{}
	}
	k := matchKey{re, text}
	if loc, ok := g.matchMemo[k]; ok {
		return loc, true
	}
	if !g.spend(len(text)) {
		return nil, false
	}
	loc = re.FindStringIndex(text)
	g.matchMemo[k] = loc
	return loc, true
}

// fallback is the conservative text scan for command lines the parser
// cannot read: when the text mentions a remote tool, every inventory host
// named in it (or an unresolved host when none is) is checked with
// unanchored patterns, and critical hosts get an "unreadable" finding.
func (g *guardRun) fallback(raw string) {
	if !remoteToolRE.MatchString(raw) {
		return
	}
	g.fallbackScan(raw)
}

// fallbackScan is fallback without its remote-tool precondition: the
// hosts raw names (or an unresolved one) are matched against raw.
func (g *guardRun) fallbackScan(raw string) {
	g.inFallback++
	defer func() { g.inFallback-- }()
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

// remoteToolRE finds a remote tool's name as a word. A name followed by
// "/" is a directory (~/.config/adhoc/, ~/workspace/adhoc/go.mod), never
// a command (round 1: program text reading a file there asked).
var remoteToolRE = regexp.MustCompile(`(?i)(?:^|[^\w.-])(?:ssh|scp|sftp|rsync|pdsh|pdcp|clush|ansible(?:-playbook|-console|-pull)?|adhoc|mosh|autossh|sshpass|ipmitool)(?:$|[^\w/-])`)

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
		if end < len(s) && s[end] == '.' && (end+1 == len(s) || !hostByte(s[end+1])) {
			end++ // a fully qualified name's trailing dot
		}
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
		case !ok || !BuiltinVendor(h.Vendor):
			// Unknown, or defined only in config.toml: checked both as a
			// CLI and as a shell, with every vendor's patterns.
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
	lower := normHost(h)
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
