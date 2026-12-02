package doctor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/ChahwanSong/adhoc/internal/claude"
	"github.com/ChahwanSong/adhoc/internal/envx"
	"github.com/ChahwanSong/adhoc/internal/plugin"
	"github.com/ChahwanSong/adhoc/internal/tmux"
)

// checks is the check table in report order (CheckIDs).
var checks = []checkDef{
	{id: "os", title: "OS", run: checkOS},
	{id: "wsl.version", title: "WSL version", run: checkWSLVersion},
	{id: "wsl.idle", title: "WSL idle timeout", run: checkWSLIdle},
	{id: "wsl.systemd", title: "WSL systemd", run: checkWSLSystemd},
	{id: "wsl.interop", title: "WSL interop", run: checkWSLInterop},
	{id: "tmp", title: "/tmp", run: checkTmp},
	{id: "tmux", title: "tmux", run: checkTmux},
	{id: "claude", title: "claude", run: checkClaude},
	{id: "gateway.env", title: "Gateway env", run: checkGatewayEnv},
	{id: "locale", title: "Locale", run: checkLocale},
	{id: "terminal", title: "Terminal", run: checkTerminal},
	{id: "memory", title: "Memory", run: checkMemory},
	{id: "disk", title: "Disk", run: checkDisk},
	{id: "plugin", title: "adhoc plugin", run: checkPlugin},
	{id: "ssh", title: "ssh", run: checkSSH},
	{id: "ssh.control", title: "SSH ControlPath", run: checkControlDir},
	{id: "hosts", title: "Remote hosts", run: checkHosts},
	{id: GuardInputsID, title: "Guard inputs", run: checkGuardInputs},
	{id: "keys", title: "Key bindings", run: checkKeys},
	{id: "theme", title: "Theme", run: checkTheme},
	{id: "config", title: "Config", run: checkConfig},
	{id: "trust", title: "Folder trust", run: checkTrust},
	{id: "leak", title: "Env leak", run: checkLeak},
	{id: "probe", title: "claude -p probe", run: checkProbe, probe: true},
	{id: "probe.schema", title: "Structured output probe", run: checkSchemaProbe, probe: true},
}

// Tunables of the resource checks.
const (
	sessionMemory = 0.4 * (1 << 30) // bytes per claude session (spec §3: 0.3 GB, more with MCP)
	// minSessionMemory floors the measured per-session memory: a session
	// that just started (or a test double) says little about a working one.
	minSessionMemory = 0.1 * (1 << 30)
	minDiskFree      = 1 << 30
	minClaudeText    = "2.1.332" // README requirement
	minRoomForMore   = 2
)

var minClaudeVersion = [4]int{2, 1, 332, 0}

func pass(detail string) Check { return Check{Status: LevelOK, Detail: detail} }
func skip(detail string) Check {
	return Check{Status: LevelSkip, Detail: detail}
}
func warn(detail, hint string) Check { return Check{Status: LevelWarn, Detail: detail, Hint: hint} }
func fail(detail, hint string) Check { return Check{Status: LevelFail, Detail: detail, Hint: hint} }

// tilde shortens a path under $HOME for display.
func (r *runner) tilde(p string) string {
	home := r.env.Paths.Home
	if home == "" || home == "/" {
		return p
	}
	if p == home {
		return "~"
	}
	if rest, found := strings.CutPrefix(p, home+"/"); found {
		return "~/" + rest
	}
	return p
}

func checkOS(_ context.Context, r *runner) Check {
	pretty := osPrettyName(r.env)
	if !r.wsl.is {
		return pass(joinNonEmpty(" · ", "Linux", pretty, "not WSL"))
	}
	label := "WSL" + strconv.Itoa(r.wsl.version)
	c := pass(joinNonEmpty(" · ", label, r.wsl.distro, pretty))
	if r.wsl.version == 1 {
		c = warn(c.Detail+": adhoc needs WSL2", "PowerShell: wsl --set-version "+orDefault(r.wsl.distro, "<distro>")+" 2")
	}
	return c
}

func osPrettyName(env Env) string {
	b, err := env.ReadFile("/etc/os-release")
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		if v, found := strings.CutPrefix(line, "PRETTY_NAME="); found {
			return strings.Trim(strings.TrimSpace(v), `"'`)
		}
	}
	return ""
}

func (r *runner) wslGate(needInterop bool) (Check, bool) {
	if !r.wsl.is {
		return skip("not WSL"), false
	}
	if needInterop && !r.wsl.interop {
		return skip("needs Windows interop (see wsl.interop)"), false
	}
	return Check{}, true
}

func checkWSLVersion(ctx context.Context, r *runner) Check {
	if c, cont := r.wslGate(true); !cont {
		return c
	}
	out, err := r.exec(ctx, "wsl.exe", "--version")
	if err != nil {
		return warn("cannot run 'wsl.exe --version': "+errText(err),
			"WSL "+minWSLVersionText+"+ from the Microsoft Store is needed: PowerShell: wsl --update")
	}
	text, found := ParseWSLVersion(DecodeWSLOutput(out))
	v, parsed := parseVersion(text)
	if !found || !parsed {
		return warn("cannot read the version from 'wsl.exe --version'", "PowerShell: wsl --version")
	}
	if versionLess(v, minWSLVersion) {
		return warn("WSL "+text+" < "+minWSLVersionText+": instanceIdleTimeout=-1 is not honoured, so WSL still stops after the terminal closes",
			"PowerShell: wsl --update, then wsl --shutdown")
	}
	return pass("WSL " + text)
}

const idleHint = "run 'adhoc setup-wsl', then once in PowerShell: wsl --shutdown"

func checkWSLIdle(ctx context.Context, r *runner) Check {
	if c, cont := r.wslGate(false); !cont {
		return c
	}
	path, err := wslConfigPath(ctx, r.env)
	if err != nil {
		return warn(err.Error(), "set "+EnvWSLConfig+"=/mnt/c/Users/<you>/.wslconfig and rerun")
	}
	b, err := r.env.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return fail(path+" does not exist: WSL stops ~15 s after the last terminal closes, killing every session", idleHint)
	}
	if err != nil {
		return warn("cannot read "+path+": "+errText(err), "")
	}
	v, found := IdleTimeout(b)
	switch {
	case found && v == wslIdleValue:
		return pass("[general] instanceIdleTimeout=-1 in " + path)
	case found:
		return fail(fmt.Sprintf("instanceIdleTimeout=%s in %s: WSL stops after the last terminal closes, killing every session", v, path), idleHint)
	default:
		return fail("instanceIdleTimeout is not set in "+path+": WSL stops ~15 s after the last terminal closes, killing every session", idleHint)
	}
}

func checkWSLSystemd(_ context.Context, r *runner) Check {
	if c, cont := r.wslGate(false); !cont {
		return c
	}
	b, err := r.env.ReadFile("/proc/1/comm")
	init := strings.TrimSpace(string(b))
	if err == nil && init == "systemd" {
		return pass("systemd is PID 1")
	}
	return warn("systemd is not running (PID 1 is "+orDefault(init, "unknown")+")",
		"add '[boot]' 'systemd=true' to /etc/wsl.conf, then PowerShell: wsl --shutdown")
}

func checkWSLInterop(_ context.Context, r *runner) Check {
	if c, cont := r.wslGate(false); !cont {
		return c
	}
	if !r.wsl.interop {
		return warn("Windows interop is off: wsl.exe, cmd.exe and Windows notifications cannot run",
			"set '[interop]' 'enabled=true' in /etc/wsl.conf, then PowerShell: wsl --shutdown")
	}
	return pass("enabled")
}

func checkTmp(_ context.Context, r *runner) Check {
	fstype := mountType(r.env, "/tmp")
	var detail string
	switch fstype {
	case "tmpfs":
		detail = "tmpfs, cleared at every boot"
	case "":
		detail = "on the root filesystem"
	default:
		detail = fstype
	}
	if fstype != "tmpfs" && r.wsl.is {
		detail += ", cleared at boot under systemd"
	}
	detail += "; adhoc keeps no state there"
	p := r.env.Paths
	for _, d := range []string{p.StateDir, p.DataDir, p.ConfigDir} {
		if under(d, "/tmp") {
			return warn(fmt.Sprintf("adhoc directory %s is under /tmp and is lost at boot (sessions cannot be restored)", d),
				"unset ADHOC_HOME or point it at a persistent directory")
		}
	}
	return pass(detail)
}

// mountType returns the filesystem type mounted at mountpoint ("" when it
// is not a separate mount).
func mountType(env Env, mountpoint string) string {
	b, err := env.ReadFile("/proc/mounts")
	if err != nil {
		return ""
	}
	fstype := ""
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) >= 3 && f[1] == mountpoint {
			fstype = f[2] // the last mount on a point wins
		}
	}
	return fstype
}

func under(p, dir string) bool {
	if p == "" {
		return false
	}
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
}

func checkTmux(ctx context.Context, r *runner) Check {
	// -L keeps even a version query away from any server but our own.
	out, err := r.exec(ctx, "tmux", "-L", r.env.Paths.Socket, "-V")
	if errors.Is(err, exec.ErrNotFound) {
		return fail("tmux is not installed", "sudo apt-get install -y tmux")
	}
	if err != nil {
		return warn("'tmux -V' failed: "+errText(err), "")
	}
	v := strings.TrimSpace(string(out))
	major, minor, parsed := tmux.ParseVersion(v)
	switch {
	case !parsed:
		return pass(v + " (unnumbered build)")
	case major < tmux.MinVersion[0] || major == tmux.MinVersion[0] && minor < tmux.MinVersion[1]:
		return fail(fmt.Sprintf("%s is too old: adhoc needs tmux %d.%d+", v, tmux.MinVersion[0], tmux.MinVersion[1]),
			"Ubuntu 24.04 ships tmux 3.4: sudo apt-get install -y tmux")
	case major == 3 && minor == 4:
		return pass(v + " (tested)")
	default:
		return pass(v + " (adhoc is tested with 3.4)")
	}
}

func checkClaude(ctx context.Context, r *runner) Check {
	bin := r.env.Paths.ClaudeBinary(r.env.Config.Claude.Binary)
	out, err := r.exec(ctx, bin, "--version")
	if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
		return fail(bin+" not found", "install Claude Code (https://claude.com/claude-code) or set claude.binary in the adhoc config")
	}
	if err != nil {
		return warn("'"+bin+" --version' failed: "+errText(err), "")
	}
	v := firstLine(string(out))
	if n, parsed := parseVersion(v); parsed && versionLess(n, minClaudeVersion) {
		return warn(v+": older than "+minClaudeText+" (adhoc's status sources were verified on it)", "claude update")
	}
	return pass(v)
}

// gatewayExtra are non-ANTHROPIC_* variables that matter behind a gateway.
var gatewayExtra = []string{"NODE_EXTRA_CA_CERTS"}

func isGatewayVar(k string) bool {
	return strings.HasPrefix(k, "ANTHROPIC_") || slices.Contains(gatewayExtra, k)
}

func checkGatewayEnv(_ context.Context, r *runner) Check {
	shell := map[string]bool{}
	for _, kv := range r.env.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if isGatewayVar(k) {
			shell[k] = true
		}
	}
	settingsPath := filepath.Join(r.env.Paths.ClaudeHome, "settings.json")
	inSettings := map[string]bool{}
	helper := false
	settingsNote := ""
	if b, err := r.env.ReadFile(settingsPath); err == nil {
		var s struct {
			Env          map[string]json.RawMessage `json:"env"`
			APIKeyHelper string                     `json:"apiKeyHelper"`
		}
		if err := json.Unmarshal(b, &s); err != nil {
			settingsNote = "; " + r.tilde(settingsPath) + " is not valid JSON"
		}
		for k := range s.Env {
			if isGatewayVar(k) {
				inSettings[k] = true
			}
		}
		helper = s.APIKeyHelper != ""
	}
	has := func(k string) bool { return shell[k] || inSettings[k] }

	var shellOnly []string
	for k := range shell {
		if !inSettings[k] {
			shellOnly = append(shellOnly, k)
		}
	}
	slices.Sort(shellOnly)
	var parts []string
	if len(inSettings) > 0 {
		parts = append(parts, r.tilde(settingsPath)+" env: "+strings.Join(sortedKeys(inSettings), ", "))
	}
	if len(shellOnly) > 0 {
		parts = append(parts, "shell only: "+strings.Join(shellOnly, ", "))
	}
	detail := strings.Join(parts, "; ") + settingsNote
	if detail == "" || detail == settingsNote {
		return pass("no ANTHROPIC_* variables (claude uses its own login)" + settingsNote)
	}
	credential := has("ANTHROPIC_AUTH_TOKEN") || has("ANTHROPIC_API_KEY") || helper
	switch {
	case has("ANTHROPIC_BASE_URL") && !credential:
		return warn(detail+"; ANTHROPIC_BASE_URL is set without ANTHROPIC_AUTH_TOKEN, ANTHROPIC_API_KEY or apiKeyHelper",
			"AUTH_TOKEN is sent as 'Authorization: Bearer', API_KEY as 'x-api-key': set the one your gateway expects")
	case len(shellOnly) > 0:
		return warn(detail, "move them into the \"env\" block of "+r.tilde(settingsPath)+
			" so every session gets them whichever shell starts adhoc (and after a reboot)")
	}
	return pass(detail)
}

func sortedKeys(m map[string]bool) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func checkLocale(_ context.Context, r *runner) Check {
	name, val := "LANG", r.env.Getenv("LANG")
	for _, k := range []string{"LC_ALL", "LC_CTYPE"} {
		if v := r.env.Getenv(k); v != "" {
			name, val = k, v
			break
		}
	}
	// Like every check, this reports variable names and a verdict, never
	// a value.
	l := strings.ToLower(val)
	switch {
	case strings.Contains(l, "utf-8") || strings.Contains(l, "utf8"):
		return pass("UTF-8 locale (from " + name + ")")
	case val == "":
		return warn("no locale set (LANG, LC_ALL and LC_CTYPE are empty): not UTF-8, so Korean text and the sidebar borders break",
			"export LANG=C.UTF-8 (system-wide: sudo update-locale LANG=C.UTF-8)")
	}
	return warn(name+" is not a UTF-8 locale: Korean text and the sidebar borders break",
		"export LANG=C.UTF-8 (system-wide: sudo update-locale LANG=C.UTF-8)")
}

func checkTerminal(_ context.Context, r *runner) Check {
	term := r.env.Getenv("TERM")
	ct := r.env.Getenv("COLORTERM")
	wt := r.env.Getenv("WT_SESSION") != ""
	// Verdicts only, no values (see checkLocale).
	var parts []string
	switch {
	case term == "":
		parts = append(parts, "TERM is not set")
	case term == "dumb":
		parts = append(parts, "TERM names a dumb terminal")
	case strings.Contains(term, "256color"):
		parts = append(parts, "256-colour TERM")
	default:
		parts = append(parts, "TERM set")
	}
	truecolor := ct == "truecolor" || ct == "24bit" || wt
	if truecolor && !wt {
		parts = append(parts, "truecolor (COLORTERM)")
	}
	if wt {
		parts = append(parts, "Windows Terminal")
	}
	if !truecolor {
		parts = append(parts, "no truecolor (theme colours approximated)")
	}
	detail := strings.Join(parts, ", ")
	switch {
	case term == "" || term == "dumb":
		return warn(detail, "run adhoc from a real terminal emulator")
	case r.wsl.is && !wt:
		return warn(detail+"; not inside Windows Terminal",
			"use Windows Terminal: Alt keys, truecolor and OSC 777 notifications work best there")
	}
	return pass(detail)
}

func checkMemory(ctx context.Context, r *runner) Check {
	b, err := r.env.ReadFile("/proc/meminfo")
	if err != nil {
		return warn("cannot read /proc/meminfo: "+errText(err), "")
	}
	total, avail := meminfo(b, "MemTotal"), meminfo(b, "MemAvailable")
	if total == 0 || avail == 0 {
		return warn("/proc/meminfo has no MemTotal/MemAvailable", "")
	}
	detail := fmt.Sprintf("%s available of %s", gb(avail), gb(total))
	sessions, serr := r.sessions(ctx)
	waiting := 0
	per := float64(sessionMemory)
	if serr == nil {
		running := 0
		var roots []int
		for _, s := range sessions {
			if s.Running {
				running++
				if s.PID > 0 {
					roots = append(roots, s.PID)
				}
			} else {
				waiting++
			}
		}
		detail += fmt.Sprintf("; %d running, %d stopped/suspended sessions", running, waiting)
		// The estimate per session is what the running ones use now (RSS
		// of each pane's process tree: claude, its MCP servers, tools).
		if used, n := treeRSS(r.env, roots); n > 0 {
			per = max(float64(used)/float64(n), minSessionMemory)
			detail += fmt.Sprintf(" (the running ones use %s, live RSS)", gb(used))
		}
	}
	room := int(float64(avail) / per)
	detail += fmt.Sprintf("; room for ~%d more at %.1f GB each", room, per/(1<<30))
	if limit := r.env.Config.Limits.MaxSessionsWarn; serr == nil && limit > 0 && len(sessions) > limit {
		return warn(fmt.Sprintf("%s; %d sessions, more than limits.max_sessions_warn = %d", detail, len(sessions), limit),
			"archive the sessions you no longer need (adhoc kill), or raise [limits] max_sessions_warn")
	}
	if room < minRoomForMore || room < waiting {
		hint := "use a profile with mcp = \"none\" (MCP servers add up to ~0.7 GB per session) and keep claude.restore = \"active\""
		if r.wsl.is {
			hint = "raise '[wsl2] memory=' in .wslconfig; " + hint
		}
		return warn(detail, hint)
	}
	return pass(detail)
}

// meminfo returns a /proc/meminfo field in bytes (0 when missing).
func meminfo(b []byte, field string) uint64 {
	for _, line := range strings.Split(string(b), "\n") {
		rest, found := strings.CutPrefix(line, field+":")
		if !found {
			continue
		}
		f := strings.Fields(rest)
		if len(f) == 0 {
			return 0
		}
		n, err := strconv.ParseUint(f[0], 10, 64)
		if err != nil {
			return 0
		}
		if len(f) > 1 && strings.EqualFold(f[1], "kB") {
			n *= 1024
		}
		return n
	}
	return 0
}

func gb(n uint64) string { return fmt.Sprintf("%.1f GB", float64(n)/(1<<30)) }

// treeRSS sums the resident memory (VmRSS) of every process in the trees
// rooted at roots, from one scan of /proc; it returns the bytes and how
// many roots were found alive. A process is counted once even when trees
// overlap.
func treeRSS(env Env, roots []int) (uint64, int) {
	if len(roots) == 0 {
		return 0, 0
	}
	stats, err := env.Glob("/proc/[0-9]*/stat")
	if err != nil {
		return 0, 0
	}
	children := map[int][]int{}
	alive := map[int]bool{}
	for _, path := range stats {
		b, err := env.ReadFile(path)
		if err != nil {
			continue // exited since the scan
		}
		pid, ppid, ok := statPIDs(string(b))
		if !ok {
			continue
		}
		alive[pid] = true
		children[ppid] = append(children[ppid], pid)
	}
	var total uint64
	n := 0
	seen := map[int]bool{}
	for _, root := range roots {
		if !alive[root] || seen[root] {
			continue
		}
		n++
		queue := []int{root}
		seen[root] = true
		for len(queue) > 0 {
			pid := queue[0]
			queue = queue[1:]
			if b, err := env.ReadFile(fmt.Sprintf("/proc/%d/status", pid)); err == nil {
				total += meminfo(b, "VmRSS")
			}
			for _, c := range children[pid] {
				if !seen[c] {
					seen[c] = true
					queue = append(queue, c)
				}
			}
		}
	}
	return total, n
}

// statPIDs parses the pid and the parent pid of a /proc/<pid>/stat line
// (the comm field may contain spaces and parentheses).
func statPIDs(stat string) (pid, ppid int, ok bool) {
	open, closing := strings.IndexByte(stat, '('), strings.LastIndexByte(stat, ')')
	if open < 1 || closing < open {
		return 0, 0, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(stat[:open]))
	if err != nil {
		return 0, 0, false
	}
	f := strings.Fields(stat[closing+1:])
	if len(f) < 2 {
		return 0, 0, false
	}
	ppid, err = strconv.Atoi(f[1])
	return pid, ppid, err == nil
}

func checkDisk(_ context.Context, r *runner) Check {
	dir := r.env.Paths.StateDir
	// The state dir may not exist yet: measure its nearest existing parent.
	for dir != "" && dir != "/" {
		if _, err := r.env.Stat(dir); err == nil {
			break
		}
		dir = filepath.Dir(dir)
	}
	if dir == "" {
		return skip("no state directory")
	}
	free, err := r.env.DiskFree(dir)
	if err != nil {
		return warn("cannot measure free space on "+r.tilde(dir)+": "+errText(err), "")
	}
	detail := gb(free) + " free on " + r.tilde(dir)
	if free < minDiskFree {
		return warn(detail+": the database and logs need room", "free some disk space (WSL: the distro's ext4.vhdx disk)")
	}
	return pass(detail)
}

func checkPlugin(_ context.Context, r *runner) Check {
	dir := r.env.Paths.PluginDir
	b, err := r.env.ReadFile(filepath.Join(dir, ".claude-plugin", "plugin.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return warn("not installed in "+r.tilde(dir)+" (status hooks off until adhoc starts)", "run 'adhoc' once; it installs the plugin")
	}
	if err != nil {
		return warn("cannot read the plugin manifest: "+errText(err), "")
	}
	var m struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return warn("plugin manifest is not valid JSON", "run 'adhoc' to reinstall the plugin")
	}
	if _, err := r.env.Stat(filepath.Join(dir, filepath.FromSlash(plugin.BinLink))); err != nil {
		return warn("hook link "+plugin.BinLink+" is broken (the adhoc binary moved?)", "run 'adhoc' to reinstall the plugin")
	}
	if r.env.Version != "" && m.Version != r.env.Version {
		return warn(fmt.Sprintf("installed %s, this binary is %s", m.Version, r.env.Version),
			"run 'adhoc' (it reinstalls the plugin); sessions started earlier keep the old hooks until resumed")
	}
	return pass(m.Version + " in " + r.tilde(dir))
}

func checkTrust(ctx context.Context, r *runner) Check {
	sessions, err := r.sessions(ctx)
	if errors.Is(err, ErrSessionsUnavailable) {
		return skip(errText(err))
	}
	if err != nil {
		return warn("cannot list sessions: "+errText(err), "")
	}
	if len(sessions) == 0 {
		return pass("no sessions")
	}
	checked := map[string]bool{}
	var untrusted, missing, unknown []string
	for _, s := range sessions {
		if s.Cwd == "" || checked[s.Cwd] {
			continue
		}
		checked[s.Cwd] = true
		label := s.Name + " (" + r.tilde(s.Cwd) + ")"
		if fi, err := r.env.Stat(s.Cwd); err != nil || !fi.IsDir() {
			missing = append(missing, label)
			continue
		}
		trusted, err := claude.IsTrusted(r.env.Paths.ClaudeJSON, s.Cwd)
		switch {
		case err != nil:
			unknown = append(unknown, label)
		case !trusted:
			untrusted = append(untrusted, label)
		}
	}
	var parts []string
	if len(untrusted) > 0 {
		parts = append(parts, "untrusted: "+strings.Join(untrusted, ", "))
	}
	if len(missing) > 0 {
		parts = append(parts, "missing: "+strings.Join(missing, ", "))
	}
	if len(unknown) > 0 {
		parts = append(parts, "unreadable "+r.tilde(r.env.Paths.ClaudeJSON)+" for: "+strings.Join(unknown, ", "))
	}
	if len(parts) == 0 {
		if len(checked) == 1 {
			return pass("the session folder is trusted")
		}
		return pass(fmt.Sprintf("all %d session folders are trusted", len(checked)))
	}
	return warn(strings.Join(parts, "; "),
		"claude asks 'Do you trust this folder?' when these sessions (re)start: show each once and accept; a missing folder cannot be restored")
}

// sessionMarkers are set inside a running Claude Code session; an adhoc
// launched from there starts its server from a polluted shell.
var sessionMarkers = []string{"CLAUDECODE", "CLAUDE_PID", "CLAUDE_JOB_DIR", "CLAUDE_CODE_ENTRYPOINT"}

func checkLeak(_ context.Context, r *runner) Check {
	var markers, dropped []string
	environ := r.env.Environ()
	settingsEnv := r.settingsEnv()
	for _, kv := range environ {
		k, _, _ := strings.Cut(kv, "=")
		switch {
		case slices.Contains(sessionMarkers, k):
			markers = append(markers, k)
		case k == plugin.EnvPluginDirs:
			// set by adhoc itself inside its panes
		case envx.Allowed(k, r.env.Config.Env.Passthrough):
		case strings.HasPrefix(k, "CLAUDE_CODE_"),
			slices.Contains(envx.ProviderCredentialNames, k) && providerOn(k, environ, settingsEnv):
			// Claude Code's gateway and model settings pass (envx.ClaudeConfigNames);
			// these are its identity variables, its OAuth token, other
			// CLAUDE_CODE_* switches and the credentials of a provider
			// (Bedrock, Vertex) that is switched on. Cloud keys in the
			// shell for other tools (S3 and the like) are no concern.
			dropped = append(dropped, k)
		}
	}
	slices.Sort(markers)
	slices.Sort(dropped)
	droppedNote := ""
	if len(dropped) > 0 {
		droppedNote = "not passed to sessions: " + strings.Join(dropped, ", ")
	}
	switch {
	case len(markers) > 0:
		// Inside Claude Code every CLAUDE_CODE_* is its own; listing them
		// would only bury the point.
		return warn("running inside a Claude Code session ("+strings.Join(markers, ", ")+")",
			"launch adhoc from a plain shell (adhoc strips these from sessions, but the launcher inherits them)")
	case len(dropped) > 0:
		hint := "put them in the \"env\" block of ~/.claude/settings.json, or list them in [env] passthrough of the adhoc config"
		if slices.ContainsFunc(dropped, func(k string) bool { return slices.Contains(envx.ProviderCredentialNames, k) }) {
			hint += " (the AWS_*/GOOGLE_* credentials are listed because Bedrock/Vertex is switched on; claude needs them only for that)"
		}
		return warn(droppedNote, hint)
	}
	return pass("no Claude Code variables in the environment")
}

// providerSwitches names the Claude Code switches under which a provider
// credential (envx.ProviderCredentialNames) is used.
func providerSwitches(credential string) []string {
	if strings.HasPrefix(credential, "AWS_") {
		return []string{"CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_ANTHROPIC_AWS"}
	}
	return []string{"CLAUDE_CODE_USE_VERTEX"}
}

// providerOn reports whether a provider that reads credential is switched
// on, in the environment or in the env block of ~/.claude/settings.json
// (which claude applies over it; any value but empty, 0 or false).
func providerOn(credential string, environ []string, settingsEnv map[string]string) bool {
	for _, name := range providerSwitches(credential) {
		v, ok := settingsEnv[name]
		if !ok {
			for _, kv := range environ {
				if k, val, _ := strings.Cut(kv, "="); k == name {
					v = val
				}
			}
		}
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "", "0", "false", "no", "off":
		default:
			return true
		}
	}
	return false
}

func checkProbe(ctx context.Context, r *runner) Check {
	if !r.probe {
		return skip("not run ('adhoc doctor --probe' sends one tiny request)")
	}
	bin := r.env.Paths.ClaudeBinary(r.env.Config.Claude.Binary)
	profile := r.env.Config.Claude.DefaultProfile
	model := r.env.Config.Profile(profile).Model
	environ := r.env.Environ()
	settingsEnv := r.settingsEnv()
	res := probeWith(ctx, r.env.ProbeExec, bin, model, SecretValues(environ, settingsEnv))
	c := probeCheck(res)
	if !res.OK && res.ErrorClass == ProbeModel {
		c.Hint = modelHint(profile, model, usesGateway(environ, settingsEnv))
	}
	return c
}

// settingsEnv returns the string values of the env block of
// ~/.claude/settings.json (nil when it cannot be read). Only used to mask
// them and to tell whether a gateway is configured; never printed.
func (r *runner) settingsEnv() map[string]string {
	b, err := r.env.ReadFile(filepath.Join(r.env.Paths.ClaudeHome, "settings.json"))
	if err != nil {
		return nil
	}
	var s struct {
		Env map[string]json.RawMessage `json:"env"`
	}
	if json.Unmarshal(b, &s) != nil {
		return nil
	}
	out := map[string]string{}
	for k, raw := range s.Env {
		var v string
		if json.Unmarshal(raw, &v) == nil {
			out[k] = v
		}
	}
	return out
}

// usesGateway reports whether claude talks to a gateway or uses an API key
// rather than its own login: ANTHROPIC_BASE_URL, ANTHROPIC_AUTH_TOKEN or
// ANTHROPIC_API_KEY in the environment or the settings env block.
func usesGateway(environ []string, settingsEnv map[string]string) bool {
	names := []string{"ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_API_KEY"}
	for _, kv := range environ {
		k, v, _ := strings.Cut(kv, "=")
		if v != "" && slices.Contains(names, k) {
			return true
		}
	}
	for _, k := range names {
		if settingsEnv[k] != "" {
			return true
		}
	}
	return false
}

// modelHint is the hint for a model the API does not know, built from where
// the model came from: the adhoc profile, or claude's default (which a
// gateway may not serve).
func modelHint(profile, model string, gateway bool) string {
	if model != "" {
		hint := fmt.Sprintf("profile %q sets model %q: fix [profiles.%s] model in the adhoc config.toml", profile, model, profile)
		if gateway {
			hint += aliasModelAdvice(model)
		}
		return hint
	}
	hint := fmt.Sprintf("claude's default model was rejected: set [profiles.%s] model in the adhoc config.toml to a model id the API serves (e.g. \"glm-5.3\" behind a gateway, \"sonnet\" on Anthropic)", profile)
	if gateway {
		hint += gatewayModelAdvice
	}
	return hint
}

// gatewayModelAdvice ends a model hint behind a gateway: claude's own
// default can be set once for every claude adhoc starts, and the haiku
// alias needs a mapping too since Claude Code's background calls use it.
const gatewayModelAdvice = ", or set ANTHROPIC_MODEL in the env block of ~/.claude/settings.json to a model your gateway serves " +
	"(and ANTHROPIC_DEFAULT_HAIKU_MODEL, which Claude Code's background calls use)"

// aliasModelAdvice ends the hint for a rejected configured model behind a
// gateway: an alias (haiku, sonnet, opus) can be mapped to a gateway model
// in the settings' env block; any other id has nothing to map, so it is
// checked against the gateway's model list instead.
func aliasModelAdvice(model string) string {
	if slices.Contains(modelAliases, strings.ToLower(model)) {
		return ", or map the alias in the env block of ~/.claude/settings.json (ANTHROPIC_DEFAULT_" + strings.ToUpper(model) + "_MODEL)"
	}
	return "; check the id against your gateway's model list (adhoc passes it to claude verbatim)"
}

// claudeModelAdvice is claude's own advice in a model error, which names a
// claude flag adhoc users do not type.
const claudeModelAdvice = "Run --model to pick a different model."

func probeCheck(res ProbeResult) Check {
	if !res.OK {
		detail := strings.TrimSpace(strings.ReplaceAll(res.Detail, claudeModelAdvice, ""))
		return fail(res.ErrorClass+": "+orDefault(detail, "no details"), probeHints[res.ErrorClass])
	}
	served := "unknown"
	if res.ServedByAnthropic != nil {
		served = map[bool]string{true: "yes", false: "no (gateway)"}[*res.ServedByAnthropic]
	}
	detail := fmt.Sprintf("replied via %s; Agent %s, Workflow %s; served by Anthropic: %s",
		orDefault(res.Model, "default model"), yesNo(res.HasAgent), yesNo(res.HasWorkflow), served)
	if !res.HasAgent {
		return warn(detail, "the Agent tool is missing: in-session orchestration needs it")
	}
	return pass(detail)
}

var probeHints = map[string]string{
	ProbeAuth:    "the credential was rejected: ANTHROPIC_AUTH_TOKEN is sent as 'Authorization: Bearer', ANTHROPIC_API_KEY as 'x-api-key'; try the other one",
	ProbeModel:   "unknown model: fix the profile model in the adhoc config.toml", // checkProbe adds context (modelHint)
	ProbeRate:    "rate limited or overloaded (429/529): retry later",
	ProbeNetwork: "check ANTHROPIC_BASE_URL, HTTPS_PROXY/NO_PROXY, and NODE_EXTRA_CA_CERTS when TLS is inspected",
	ProbeBeta:    "the gateway rejects beta fields: set CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS=1 in the env block of ~/.claude/settings.json",
	ProbeBudget:  "the probe hit a budget limit",
	ProbeUnknown: "run it by hand: claude -p --output-format json -- \"Reply with OK\" < /dev/null",
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func errText(err error) string {
	if errors.Is(err, errTimeout) {
		return "timed out"
	}
	return firstLine(err.Error())
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func joinNonEmpty(sep string, parts ...string) string {
	var keep []string
	for _, p := range parts {
		if p != "" {
			keep = append(keep, p)
		}
	}
	return strings.Join(keep, sep)
}
