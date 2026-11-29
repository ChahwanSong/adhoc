package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

// Exec error classes (ExecResult.ErrClass).
const (
	ExecOK       = "ok"
	ExecTimeout  = "timeout"  // no answer within ConnectTimeout, or the command outlived Timeout
	ExecDNS      = "dns"      // the host name does not resolve
	ExecAuth     = "auth"     // authentication failed (BatchMode: no password/OTP prompts)
	ExecHostKey  = "hostkey"  // host key unknown or changed
	ExecExit     = "exit"     // the remote command exited non-zero (ExitCode)
	ExecConnect  = "connect"  // any other ssh-level failure (refused, unreachable, closed, ...)
	ExecCanceled = "canceled" // the caller's context was canceled
	// ExecCLIError: a switch CLI printed its error marker ("% Invalid
	// input", "syntax error"): the session exited 0 but the device
	// rejected the command.
	ExecCLIError = "cli-error"
)

// Exec defaults (spec §6.12).
const (
	DefaultExecTimeout     = 30 * time.Second
	DefaultExecParallel    = 16
	DefaultMaxOutput       = 64 << 10
	DefaultConnectTimeout  = 5 * time.Second
	DefaultControlPersist  = "10m"
	MaxExecParallel        = 256
	MaxOutputLimit         = 64 << 20
	controlSocketPrefix    = "ssh-"
	execWaitDelay          = 300 * time.Millisecond
	maxErrorLen            = 240
	truncatedMarkerPattern = "\n[adhoc: output truncated: first %d of %d bytes shown]"
)

// SourceCommandLine marks a host named on the command line (`exec -H x`)
// that is not in the inventory, such as one matched only by a wildcard
// ssh Host pattern. ssh resolves it from its own config.
const SourceCommandLine = "command-line"

// ExecOpts configures Exec. Zero values take the defaults above.
type ExecOpts struct {
	// Timeout bounds each host's whole run (connect + command).
	Timeout time.Duration
	// Parallel is the maximum number of concurrent ssh processes.
	Parallel int
	// MaxOutput caps the bytes kept from each of stdout and stderr per
	// host; the rest is read and discarded.
	MaxOutput int
	// ConnectTimeout is ssh's ConnectTimeout (whole seconds, at least 1).
	ConnectTimeout time.Duration
	// ControlDir holds the ControlMaster sockets (<ControlDir>/ssh-%C);
	// normally paths.RuntimeDir, shared with adhoc's SSH windows so exec
	// reuses a connection the user opened there (password/OTP hosts).
	// "" disables connection sharing.
	ControlDir string
	// ControlPersist is how long an idle master stays up ("" = 10m).
	ControlPersist string
	// SSHConfig is passed as `ssh -F` ("" = ssh's default files).
	SSHConfig string
	// SSHBinary is the ssh executable ("" = "ssh" from PATH).
	SSHBinary string
	// Env is the ssh process environment (nil = this process's).
	Env []string
	// OnResult, when set, receives each host's result as soon as it is
	// known (calls are serialized), so callers can stream progress.
	OnResult func(ExecResult)
	// TimeoutHint replaces the hint of a timed-out host ("" = one about
	// --timeout; the exec popup has no such flag).
	TimeoutHint string
}

func (o ExecOpts) withDefaults() ExecOpts {
	if o.Timeout <= 0 {
		o.Timeout = DefaultExecTimeout
	}
	if o.Parallel <= 0 {
		o.Parallel = DefaultExecParallel
	}
	o.Parallel = min(o.Parallel, MaxExecParallel)
	if o.MaxOutput <= 0 {
		o.MaxOutput = DefaultMaxOutput
	}
	o.MaxOutput = min(o.MaxOutput, MaxOutputLimit)
	if o.ConnectTimeout <= 0 {
		o.ConnectTimeout = DefaultConnectTimeout
	}
	if o.ControlPersist == "" {
		o.ControlPersist = DefaultControlPersist
	}
	if o.SSHBinary == "" {
		o.SSHBinary = "ssh"
	}
	return o
}

// ExecResult is the outcome of a command on one host. Stdout and Stderr
// are sanitized (no control characters or escape sequences, valid UTF-8)
// and safe to draw; Truncated reports that either was cut at MaxOutput (a
// marker line says so in the text).
type ExecResult struct {
	Host      string
	ExitCode  int // remote exit status; -1 when there is none (killed, never started)
	Stdout    string
	Stderr    string
	Truncated bool
	ErrClass  string // ExecOK, ExecTimeout, ExecDNS, ExecAuth, ExecHostKey, ExecExit, ExecConnect, ExecCanceled, ExecCLIError
	Error     string // one-line description when ErrClass is not ExecOK
	Hint      string // what the user can do about it, when known
	Note      string // about the host, e.g. NoteNotInInventory
	Duration  time.Duration
}

// NoteNotInInventory is ExecResult.Note for a host named on the command
// line that is not in the inventory (ssh resolved it from its own config).
const NoteNotInInventory = "not in inventory"

// OK reports whether the command ran and exited 0.
func (r ExecResult) OK() bool { return r.ErrClass == ExecOK }

// MarshalJSON writes the result for `adhoc exec --json` with snake_case
// keys and the duration in milliseconds.
func (r ExecResult) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Host       string `json:"host"`
		ErrClass   string `json:"err_class"`
		ExitCode   int    `json:"exit_code"`
		DurationMS int64  `json:"duration_ms"`
		Stdout     string `json:"stdout"`
		Stderr     string `json:"stderr"`
		Truncated  bool   `json:"truncated"`
		Error      string `json:"error,omitempty"`
		Hint       string `json:"hint,omitempty"`
		Note       string `json:"note,omitempty"`
	}{r.Host, r.ErrClass, r.ExitCode, r.Duration.Milliseconds(), r.Stdout, r.Stderr, r.Truncated, r.Error, r.Hint, r.Note})
}

// Selector picks hosts for Exec: the union of Groups and Hosts, narrowed
// to hosts carrying any of Tags; Tags alone selects every host with one
// of them. Names match case-insensitively.
type Selector struct {
	Groups []string
	Hosts  []string
	Tags   []string
}

// Select returns the hosts sel names, in inventory order followed by
// command-line hosts in the order given. A host name not in the inventory
// is accepted when it is a plausible ssh destination (ssh may know it from
// a wildcard Host block) and returned with Source SourceCommandLine; an
// unknown group, an invalid name or an empty result is an error.
func Select(inv []Host, sel Selector) ([]Host, error) {
	if len(sel.Groups) == 0 && len(sel.Hosts) == 0 && len(sel.Tags) == 0 {
		return nil, errors.New("no hosts selected (use -g group, -H host or -t tag)")
	}
	picked := make([]bool, len(inv))
	for _, g := range sel.Groups {
		found := false
		for i, h := range inv {
			if strings.EqualFold(h.Group, g) {
				picked[i], found = true, true
			}
		}
		if !found {
			return nil, fmt.Errorf("unknown group %q (known: %s)", sanitizeText(g), strings.Join(groupNames(inv), ", "))
		}
	}
	var extra []Host
	for _, n := range sel.Hosts {
		i := slices.IndexFunc(inv, func(h Host) bool { return strings.EqualFold(h.Name, n) })
		switch {
		case i >= 0:
			picked[i] = true
		case !validName(n):
			return nil, fmt.Errorf("invalid host name %q", sanitizeText(n))
		case !slices.ContainsFunc(extra, func(h Host) bool { return strings.EqualFold(h.Name, n) }):
			extra = append(extra, Host{Name: n, Address: n, Port: DefaultSSHPort, Type: TypeLinux, Risk: RiskNormal, Source: SourceCommandLine})
		}
	}
	all := len(sel.Groups) == 0 && len(sel.Hosts) == 0
	var out []Host
	for i, h := range append(slices.Clone(inv), extra...) {
		if (all || i >= len(inv) || picked[i]) && hasAnyTag(h, sel.Tags) {
			out = append(out, h)
		}
	}
	if len(out) == 0 {
		if len(sel.Tags) > 0 {
			return nil, fmt.Errorf("no hosts match the selection (known tags: %s)", strings.Join(tagNames(inv), ", "))
		}
		return nil, errors.New("no hosts match the selection")
	}
	return out, nil
}

func tagNames(inv []Host) []string {
	var out []string
	for _, h := range inv {
		for _, t := range h.Tags {
			if !slices.Contains(out, t) {
				out = append(out, sanitizeText(t))
			}
		}
	}
	slices.Sort(out)
	if len(out) == 0 {
		return []string{"none"}
	}
	return out
}

func hasAnyTag(h Host, tags []string) bool {
	if len(tags) == 0 {
		return true
	}
	return slices.ContainsFunc(tags, func(t string) bool {
		return slices.ContainsFunc(h.Tags, func(ht string) bool { return strings.EqualFold(ht, t) })
	})
}

func groupNames(inv []Host) []string {
	var out []string
	for _, h := range inv {
		if !slices.Contains(out, h.Group) {
			out = append(out, h.Group)
		}
	}
	slices.Sort(out)
	if len(out) == 0 {
		return []string{"none"}
	}
	return out
}

// maxSunPath is the longest unix socket path (sun_path minus the NUL).
const maxSunPath = 107

// controlPathRoom is what ssh adds to <ControlDir>: "/ssh-" + the 40-hex
// %C hash, plus ".XXXXXXXXXXXXXXXX" for the temporary name it binds
// before renaming the master socket into place.
const controlPathRoom = 1 + len(controlSocketPrefix) + 40 + 17

// ControlDirUsable reports whether dir can hold ssh ControlMaster sockets:
// absolute, short enough for a unix socket path (ssh refuses to run at
// all otherwise) and free of characters ssh's -o parser would mangle.
func ControlDirUsable(dir string) error {
	switch {
	case dir == "":
		return errors.New("no control directory")
	case !filepath.IsAbs(dir):
		return fmt.Errorf("control directory %q is not absolute", dir)
	case len(dir)+controlPathRoom > maxSunPath:
		return fmt.Errorf("control directory %q is too long for a unix socket path (max %d bytes)", dir, maxSunPath-controlPathRoom)
	case strings.ContainsAny(dir, "\"'\\ \t\n\r"):
		return fmt.Errorf("control directory %q contains quotes, backslashes or spaces", dir)
	}
	return nil
}

// MuxOptions returns the ssh options of an SSH window's connection, which
// later execs share: ControlMaster=auto (reuse a master if one exists,
// else become one), ControlPath=<dir>/ssh-%C and ControlPersist, plus a
// keepalive (ServerAliveInterval). A connection opened interactively
// (password/OTP) thus serves later execs. These override the user's
// ControlMaster/ControlPath/ControlPersist settings for the window. It
// returns nil when dir is unusable (see ControlDirUsable).
func MuxOptions(dir, persist string) []string {
	if ControlDirUsable(dir) != nil {
		return nil
	}
	if persist == "" {
		persist = DefaultControlPersist
	}
	return []string{
		"-o", "ControlMaster=auto",
		"-o", "ControlPath=" + controlPath(dir),
		"-o", "ControlPersist=" + persist,
		// A master whose peer went silent (sleep, VPN drop) must notice
		// and exit, or every later exec and reconnect attaches to it and
		// hangs.
		"-o", "ServerAliveInterval=" + strconv.Itoa(serverAliveInterval),
		"-o", "ServerAliveCountMax=" + strconv.Itoa(serverAliveCountMax),
	}
}

// MuxClientOptions returns the ssh options exec uses: an SSH window's
// connection in dir is reused when there is one (ControlMaster=no still
// connects to an existing ControlPath), but exec never becomes a master
// itself. A master started by exec (agent and X11 forwarding off) would
// otherwise serve the user's later SSH windows, which then silently lack
// the forwarding their ssh config asks for. nil when dir is unusable.
func MuxClientOptions(dir string) []string {
	if ControlDirUsable(dir) != nil {
		return nil
	}
	return []string{
		"-o", "ControlMaster=no",
		"-o", "ControlPath=" + controlPath(dir),
		"-o", "ServerAliveInterval=" + strconv.Itoa(serverAliveInterval),
		"-o", "ServerAliveCountMax=" + strconv.Itoa(serverAliveCountMax),
	}
}

// controlPath is the ControlPath of the shared connections in dir.
func controlPath(dir string) string {
	// '%' starts an ssh token; a literal one is written "%%".
	return strings.ReplaceAll(filepath.Clean(dir), "%", "%%") + "/" + controlSocketPrefix + "%C"
}

// Keepalive of the shared connections: a master gives up on a peer that
// has not answered for serverAliveInterval*serverAliveCountMax seconds
// (variables so tests can shorten them).
var (
	serverAliveInterval = 15
	serverAliveCountMax = 3
)

// explicitConnArgs passes the connection fields hosts.toml sets for h
// (-o HostName, -l, -p); none for fields it leaves to the ssh config.
func explicitConnArgs(h Host) []string {
	var args []string
	e := h.explicit
	if e.Address != "" && !strings.EqualFold(e.Address, h.Name) && validAddress(e.Address) {
		// ssh expands % tokens in HostName (an IPv6 zone is "%eth0").
		addr := strings.ReplaceAll(strings.Trim(e.Address, "[]"), "%", "%%")
		args = append(args, "-o", "HostName="+addr)
	}
	if e.User != "" && validUser(e.User) {
		args = append(args, "-l", e.User)
	}
	if e.Port > 0 && e.Port <= 65535 {
		args = append(args, "-p", strconv.Itoa(e.Port))
	}
	return args
}

// switchScript reports whether h's command is typed into an interactive
// CLI session instead of sent as an ssh exec request: switches whose
// vendor needs a pager-off command first (Arista EOS, Cisco, Junos). Their
// CLIs run one command per exec request at most, so exec opens a shell
// with a pty (-tt) and feeds "<no-paging>\n<command>\nexit\n" on stdin.
func switchScript(h Host) (noPaging string, ok bool) {
	np := NoPagingCommand(h)
	return np, np != ""
}

// ExecArgs returns the ssh argument list (without the program name) and
// the stdin script that run cmd on h with opts. Linux hosts get `-T` and
// cmd as the remote command (stdin is /dev/null); switches get `-tt`, and
// those with a no-paging command get it prepended in the stdin script
// (see switchScript). Connection fields hosts.toml sets (address, user,
// port) are passed explicitly; everything else ssh resolves from the
// alias with its own config (Match, ProxyJump, /etc/ssh/ssh_config).
// Agent, X11 and port forwarding and LocalCommand are turned off for
// connections exec opens itself: a batch run started by an agent never
// needs them. Over an SSH window's connection (MuxClientOptions) the
// window's settings apply instead: sshd keeps a forwarded agent per
// connection, so if the user's config forwards the agent to that host,
// commands exec runs there see it too, as with a plain `ssh host cmd`.
func ExecArgs(h Host, cmd string, opts ExecOpts) (args []string, stdin string) {
	opts = opts.withDefaults()
	if opts.SSHConfig != "" {
		args = append(args, "-F", opts.SSHConfig)
	}
	secs := max(1, int((opts.ConnectTimeout+time.Second-1)/time.Second))
	args = append(args,
		"-o", "BatchMode=yes",
		"-o", "ConnectTimeout="+strconv.Itoa(secs),
		"-a", "-x",
		"-o", "ClearAllForwardings=yes",
		"-o", "PermitLocalCommand=no")
	args = append(args, MuxClientOptions(opts.ControlDir)...)
	args = append(args, explicitConnArgs(h)...)
	if h.IsSwitch() {
		args = append(args, "-tt")
	} else {
		args = append(args, "-T")
	}
	args = append(args, "--", h.Name)
	if np, ok := switchScript(h); ok {
		return args, np + "\n" + strings.TrimRight(cmd, "\n") + "\nexit\n"
	}
	return append(args, cmd), ""
}

// Exec runs cmd on every host through the system ssh binary, at most
// opts.Parallel at a time, and returns one result per host in the order
// of hosts. It never prompts (BatchMode) and never hangs past
// opts.Timeout per host; canceling ctx stops everything promptly, with
// the unfinished hosts reported as ExecCanceled.
func Exec(ctx context.Context, hosts []Host, cmd string, opts ExecOpts) []ExecResult {
	opts = opts.withDefaults()
	if opts.ControlDir != "" {
		// Masters live in a private directory: anyone who can connect to
		// the socket can run commands as the user on the remote host.
		if ControlDirUsable(opts.ControlDir) != nil || os.MkdirAll(opts.ControlDir, 0o700) != nil {
			opts.ControlDir = ""
		}
	}
	results := make([]ExecResult, len(hosts))
	sem := make(chan struct{}, opts.Parallel)
	var (
		wg sync.WaitGroup
		mu sync.Mutex
	)
	report := func(i int, r ExecResult) {
		mu.Lock()
		defer mu.Unlock()
		results[i] = r
		if opts.OnResult != nil {
			opts.OnResult(r)
		}
	}
	for i, h := range hosts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				report(i, ExecResult{Host: h.Name, ExitCode: -1, ErrClass: ExecCanceled, Error: "canceled before it started"})
				return
			}
			defer func() { <-sem }()
			report(i, runOne(ctx, h, cmd, opts))
		}()
	}
	wg.Wait()
	return results
}

func runOne(ctx context.Context, h Host, cmd string, opts ExecOpts) ExecResult {
	start := time.Now()
	res := ExecResult{Host: h.Name, ExitCode: -1}
	if h.Source == SourceCommandLine {
		res.Note = NoteNotInInventory
	}
	if err := ctx.Err(); err != nil {
		res.ErrClass, res.Error = ExecCanceled, "canceled before it started"
		return res
	}
	args, stdin := ExecArgs(h, cmd, opts)
	hctx, cancel := context.WithTimeout(ctx, opts.Timeout)
	defer cancel()

	c := exec.CommandContext(hctx, opts.SSHBinary, args...)
	c.Env = opts.Env
	if stdin != "" {
		c.Stdin = strings.NewReader(stdin)
	}
	stdout := &capWriter{max: opts.MaxOutput}
	stderr := &capWriter{max: opts.MaxOutput}
	c.Stdout, c.Stderr = stdout, stderr
	// On timeout ssh gets SIGTERM so it can shut down cleanly; WaitDelay
	// later it is killed and our pipe ends are closed regardless. That
	// bound matters: a ControlMaster client hands its stdout/stderr to the
	// master, which keeps them until the remote command ends (and does not
	// exit on SIGTERM), and a ProxyCommand child may inherit them too. It
	// is short, so a timeout reports soon after the limit. (Without a pty,
	// sshd does not stop the remote command when the client goes away; it
	// runs to completion on the host, as with plain ssh.)
	c.Cancel = func() error { return c.Process.Signal(syscall.SIGTERM) }
	c.WaitDelay = execWaitDelay
	err := c.Run()
	res.Duration = time.Since(start)

	res.Stdout = stdout.text()
	res.Stderr = dropSSHNotices(stderr.text())
	res.Truncated = stdout.truncated() || stderr.truncated()

	var ee *exec.ExitError
	switch {
	case ctx.Err() != nil:
		res.ErrClass, res.Error = ExecCanceled, "canceled: adhoc stopped waiting; the command may still be running on the host"
		res.Hint = "check on the host before running it again"
	case errors.Is(hctx.Err(), context.DeadlineExceeded):
		res.ErrClass = ExecTimeout
		res.Error = fmt.Sprintf("no result after %s; adhoc stopped waiting, the command may still be running on the host", opts.Timeout)
		res.Hint = opts.TimeoutHint
		if res.Hint == "" {
			res.Hint = "check on the host before running it again; for long commands raise --timeout"
		}
	case err == nil:
		res.ExitCode, res.ErrClass = 0, ExecOK
		if _, ok := switchScript(h); ok {
			if line, bad := cliError(h, res.Stdout); bad {
				res.ErrClass = ExecCLIError
				res.Error = "the device rejected the command: " + truncateUTF8(line, maxErrorLen)
				res.Hint = "check the command against the switch's CLI (" + h.Vendor + ")"
			}
		}
	case errors.As(err, &ee):
		res.ExitCode = ee.ExitCode()
		if res.ExitCode == 255 {
			if class, line, ok := classifySSHError(res.Stderr, res.Stdout != ""); ok {
				res.ErrClass, res.Error = class, line
				res.Hint = hintFor(class, line, opts)
				break
			}
		}
		if res.ExitCode < 0 {
			res.ErrClass, res.Error = ExecConnect, "ssh "+sanitizeText(ee.String())
			break
		}
		res.ErrClass = ExecExit
		res.Error = fmt.Sprintf("exit status %d", res.ExitCode)
	default:
		// ssh could not be started at all (not installed, not executable).
		res.ErrClass = ExecConnect
		res.Error = truncateUTF8(sanitizeText(err.Error()), maxErrorLen)
		if errors.Is(err, exec.ErrNotFound) {
			res.Hint = "install the OpenSSH client (sudo apt install openssh-client)"
		}
	}
	return res
}

// sshErrorRules classify ssh's own failure messages (exit status 255),
// most specific first. Each pattern is matched against one stderr line.
var sshErrorRules = []struct {
	class string
	re    *regexp.Regexp
}{
	{ExecHostKey, regexp.MustCompile(`(?i)^host key verification failed|remote host identification has changed|^host key for .* has changed|^no \S+ host key is known for|^host key mismatch`)},
	{ExecDNS, regexp.MustCompile(`(?i)^ssh: could not resolve hostname|^(?:ssh|channel \d+: open failed): .*(?:name or service not known|temporary failure in name resolution|nodename nor servname|no address associated with hostname|non-recoverable failure in name resolution)`)},
	{ExecAuth, regexp.MustCompile(`(?i)^(?:\S+@\S+: )?permission denied \((?:publickey|password|keyboard-interactive|gssapi|hostbased)|^(?:received disconnect from .*: )?too many authentication failures|^no (?:more|supported) authentication methods`)},
	{ExecTimeout, regexp.MustCompile(`(?i)^ssh: connect to host .*: (?:connection|operation) timed out|timed out during banner exchange|^connection timed out`)},
	{ExecConnect, regexp.MustCompile(`(?i)^ssh: |^connection (?:closed|reset) by |^connection to \S+ closed by remote host|^kex_exchange_identification|^ssh_exchange_identification|^unable to negotiate|^control ?socket|^controlpath|^unix_listener|^mux_client|: bad configuration option|^can't open user config file|^stdio forwarding failed|^channel \d+: open failed|^client_loop: |^\S+: line \d+: `)},
}

// classifySSHError finds ssh's own error in stderr. ok is false when
// stderr holds nothing ssh would print (patterns are anchored to ssh's
// message shapes, so a remote "rm: ...: Permission denied" does not
// count), in which case exit status 255 came from the remote command.
// With gotOutput (the remote command printed something, so ssh
// connected and authenticated) only connection-level failures count.
func classifySSHError(stderr string, gotOutput bool) (class, line string, ok bool) {
	lines := strings.Split(stderr, "\n")
	for _, rule := range sshErrorRules {
		if gotOutput && rule.class != ExecConnect {
			continue
		}
		for _, l := range lines {
			if l = strings.TrimSpace(l); l != "" && rule.re.MatchString(l) {
				return rule.class, truncateUTF8(l, maxErrorLen), true
			}
		}
	}
	return "", "", false
}

func hintFor(class, line string, opts ExecOpts) string {
	switch class {
	case ExecAuth:
		if opts.ControlDir == "" {
			return "exec never prompts (BatchMode): add the key to ssh-agent, or use key authentication"
		}
		return "exec never prompts (BatchMode): add the key to ssh-agent, or for password/OTP hosts open an adhoc SSH window to the host once — exec reuses that connection (ControlMaster) for " + opts.ControlPersist
	case ExecHostKey:
		return "the host key is unknown or changed: verify the new key out of band before updating known_hosts (connect once with plain ssh)"
	case ExecDNS:
		return "check the host name, or its HostName in the ssh config / address in hosts.toml"
	case ExecTimeout:
		return fmt.Sprintf("no answer within ConnectTimeout (%s): check the host is up and reachable", opts.ConnectTimeout)
	case ExecConnect:
		low := strings.ToLower(line)
		switch {
		case strings.Contains(low, "unix domain socket"):
			return "the ControlMaster socket path is too long; set XDG_RUNTIME_DIR to a short directory"
		case strings.Contains(low, "connection refused"):
			return "nothing listens on that port: is sshd running there, and is the port right (port in hosts.toml, Port in the ssh config)?"
		case strings.Contains(low, "no route to host"), strings.Contains(low, "network is unreachable"):
			return "no route to the host: check its address and the network or VPN"
		}
	}
	return ""
}

// sshNoticeRE matches informational lines ssh itself adds to a successful
// run's stderr: the end of a pty session ("Shared connection to h
// closed.") and a concurrent first connection losing the race to become
// the ControlMaster ("ControlSocket ... already exists, disabling
// multiplexing"; that run still works, just unshared).
var sshNoticeRE = regexp.MustCompile(`^(?:(?:Shared connection|Connection) to \S+ closed\.|ControlSocket \S+ already exists, disabling multiplexing)$`)

func dropSSHNotices(s string) string {
	if !strings.Contains(s, "onnection to ") && !strings.Contains(s, "ControlSocket ") {
		return s
	}
	lines := strings.Split(s, "\n")
	out := lines[:0]
	for _, l := range lines {
		if !sshNoticeRE.MatchString(strings.TrimSpace(l)) {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

// capWriter keeps the first max bytes written and counts the rest.
type capWriter struct {
	max   int
	buf   []byte
	total int64
}

func (w *capWriter) Write(p []byte) (int, error) {
	w.total += int64(len(p))
	if room := w.max - len(w.buf); room > 0 {
		w.buf = append(w.buf, p[:min(room, len(p))]...)
	}
	return len(p), nil
}

func (w *capWriter) truncated() bool { return w.total > int64(len(w.buf)) }

// text returns the kept bytes cut at a rune boundary (a multi-byte
// character split by the cap is dropped, not mangled), sanitized, with a
// marker line when output was cut.
func (w *capWriter) text() string {
	b := w.buf
	if w.truncated() {
		b = cutAtRuneBoundary(b)
	}
	s := sanitizeOutput(string(b))
	if w.truncated() {
		s += fmt.Sprintf(truncatedMarkerPattern, len(b), w.total)
	}
	return s
}

// cutAtRuneBoundary drops a trailing incomplete UTF-8 sequence.
func cutAtRuneBoundary(b []byte) []byte {
	for i := len(b) - 1; i >= 0 && i >= len(b)-utf8.UTFMax; i-- {
		if utf8.RuneStart(b[i]) {
			if !utf8.FullRune(b[i:]) {
				return b[:i]
			}
			break
		}
	}
	return b
}

// sanitizeOutput makes remote output safe to print or draw: escape
// sequences (CSI, OSC, DCS, ...) are removed whole, CRLF becomes LF, other
// control characters (C0 except newline and tab, DEL, C1), line/paragraph
// separators and bidi controls are dropped, and invalid UTF-8 (binary
// output) becomes U+FFFD. A lone CR (a pty redrawing a prompt or progress
// line) is dropped too. Nothing left can drive a terminal.
func sanitizeOutput(s string) string {
	if isPlainText(s) {
		return s
	}
	s = strings.ToValidUTF8(s, "\uFFFD")
	var b bytes.Buffer
	b.Grow(len(s))
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == 0x1b:
			i += escapeLen(s[i:])
			continue
		case r == 0x9b: // C1 CSI
			i += size + csiBodyLen(s[i+size:])
			continue
		case r == 0x9d || r == 0x90 || r == 0x98 || r == 0x9e || r == 0x9f: // C1 OSC/DCS/SOS/PM/APC
			i += size + stringBodyLen(s[i+size:])
			continue
		case r == '\n' || r == '\t':
			b.WriteRune(r)
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0),
			r == 0x2028 || r == 0x2029,
			r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069,
			r == 0x200e || r == 0x200f || r == 0x061c:
			// dropped (CR included: CRLF becomes LF)
		default:
			b.WriteString(s[i : i+size])
		}
		i += size
	}
	return b.String()
}

func isPlainText(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; (c < 0x20 && c != '\n' && c != '\t') || c >= 0x7f {
			return false
		}
	}
	return true
}

// escapeLen is the length of the escape sequence at the start of s
// (s[0] == ESC), including unterminated ones up to the end of s.
func escapeLen(s string) int {
	if len(s) < 2 {
		return len(s)
	}
	switch c := s[1]; {
	case c == '[':
		return 2 + csiBodyLen(s[2:])
	case c == ']' || c == 'P' || c == 'X' || c == '^' || c == '_':
		return 2 + stringBodyLen(s[2:])
	case c >= 0x20 && c <= 0x2f: // intermediate bytes, then a final byte
		j := 2
		for j < len(s) && s[j] >= 0x20 && s[j] <= 0x2f {
			j++
		}
		if j < len(s) && s[j] >= 0x30 && s[j] <= 0x7e {
			j++
		}
		return j
	case c >= 0x30 && c <= 0x7e:
		return 2
	}
	return 1 // ESC followed by a control or non-ASCII byte: drop ESC alone
}

// csiBodyLen is the length of a CSI sequence's parameters, intermediates
// and final byte.
func csiBodyLen(s string) int {
	j := 0
	for j < len(s) && s[j] >= 0x20 && s[j] <= 0x3f {
		j++
	}
	if j < len(s) && s[j] >= 0x40 && s[j] <= 0x7e {
		j++
	}
	return j
}

// stringBodyLen is the length of an OSC/DCS/... string body through its
// terminator (BEL, ESC \ or C1 ST), or the rest of s when unterminated.
func stringBodyLen(s string) int {
	for j := 0; j < len(s); j++ {
		switch {
		case s[j] == 0x07:
			return j + 1
		case s[j] == 0x1b && j+1 < len(s) && s[j+1] == '\\':
			return j + 2
		case s[j] == 0xc2 && j+1 < len(s) && s[j+1] == 0x9c: // U+009C ST
			return j + 2
		}
	}
	return len(s)
}
