// Package sshloop implements `adhoc ssh-loop <host>`, the program an SSH
// window runs (spec §6.12, v0.7): ssh to the host with the ControlMaster
// options `adhoc exec` shares, and when ssh exits a prompt
//
//	── disconnected from gpu1 (exit 255) ──  Enter reconnect · q close
//
// that reconnects on Enter and closes the window on q (through the
// daemon's ssh.close, which also gives the slot back to the placeholder).
//
// ssh runs in a process group of its own in the terminal's foreground;
// ssh-loop takes the foreground back when ssh exits. The daemon reads the
// window's state from that (connected while the foreground group is not
// the pane's), so no extra channel is needed.
package sshloop

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/term"

	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/paths"
	"github.com/ChahwanSong/adhoc/internal/remote"
	"github.com/ChahwanSong/adhoc/internal/rpc"
)

const (
	closeTimeout = 3 * time.Second
	pollInterval = 200 * time.Millisecond
	maxAuto      = time.Hour
	minAuto      = time.Second
)

// Auto-reconnect limits. A run of ssh that lasted minSession counts as a
// session that connected and was lost; only that starts automatic
// reconnects. Each failed attempt doubles the wait (up to maxBackoff),
// and after maxAutoTries the window asks again. So a host that refuses
// the login (wrong key, changed host key, an account a TACACS server
// locks after a few failures) is never retried in a loop.
var (
	minSession   = 10 * time.Second
	maxBackoff   = 5 * time.Minute
	maxAutoTries = 5
)

// Config is one ssh-loop run.
type Config struct {
	Host string   // canonical host name (for messages and ssh.close)
	Argv []string // the ssh command line, program first
	// AutoReconnect, when > 0, reconnects that long after a connected
	// session was lost (ssh exit status 255 after at least minSession)
	// unless a key is pressed first; failed attempts back off and stop
	// after maxAutoTries.
	AutoReconnect time.Duration
	// Refresh, when set, rebuilds Argv before each reconnect, so a fixed
	// hosts.toml or ssh config applies without reopening the window. An
	// error keeps the previous Argv.
	Refresh func() ([]string, error)
	// Close is called on q (ssh.close); nil just returns.
	Close func() error

	In  *os.File // the window's terminal (or a pipe in tests)
	Out io.Writer
	Env []string // ssh's environment (nil = this process's)
}

// Main is `adhoc ssh-loop [--auto-reconnect D] [--] <host>`; it returns
// the exit status.
func Main(args []string, in *os.File, out, errOut io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("ssh-loop", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	auto := fs.Duration("auto-reconnect", -1, "reconnect this long after a lost connection (0 = ask; default: config remote.auto_reconnect)")
	if err := fs.Parse(args); err != nil || fs.NArg() != 1 || *auto < -1 || *auto > maxAuto || (*auto > 0 && *auto < minAuto) {
		fmt.Fprintln(errOut, "usage: adhoc ssh-loop [--auto-reconnect 5s] [--] <host> (auto-reconnect: 0, or 1s to 1h)")
		return 2
	}
	cfg, err := Prepare(fs.Arg(0), getenv)
	if err != nil {
		fmt.Fprintf(errOut, "adhoc ssh-loop: %v\n", err)
		// Keep the message on screen: the window closes when we exit.
		waitAnyKey(in, out)
		return 1
	}
	if *auto >= 0 {
		cfg.AutoReconnect = *auto
	}
	cfg.In, cfg.Out = in, out
	if err := Run(context.Background(), cfg); err != nil {
		fmt.Fprintf(errOut, "adhoc ssh-loop: %v\n", err)
		return 1
	}
	return 0
}

// Prepare resolves host against the inventory (remote.FindHost) and
// builds the interactive ssh command (remote.InteractiveArgs): the ssh
// config adhoc reads (-F under test isolation), and the ControlMaster
// socket directory <RuntimeDir> shared with `adhoc exec`, with config.toml's
// remote.control_persist and remote.auto_reconnect. Refresh rebuilds the
// command the same way before a reconnect. Close sends ssh.close to the
// daemon.
func Prepare(name string, getenv func(string) string) (Config, error) {
	p, err := paths.Resolve(getenv)
	if err != nil {
		return Config{}, err
	}
	rc, _ := config.Load(p.ConfigFile) // defaults when missing or malformed
	argv := func() (string, []string, error) {
		sshCfg, hostsTOML, err := remote.InventoryPaths(p, getenv)
		if err != nil {
			return "", nil, err
		}
		// A malformed hosts.toml may hold this host's address, user and
		// port: connecting by the bare alias could reach another machine
		// as another user. Say so instead (a reconnect keeps the last good
		// command, see Run).
		inv, err := remote.LoadInventory(sshCfg, hostsTOML)
		if err != nil {
			return "", nil, fmt.Errorf("%w\nthe SSH window does not connect until it is fixed (adhoc doctor shows the problem); plain ssh still works", err)
		}
		h, ok := remote.FindHost(inv, name)
		if !ok {
			return "", nil, fmt.Errorf("invalid host name %q", name)
		}
		opts := remote.ExecOpts{SSHConfig: remote.SSHConfigFlag(getenv, sshCfg), ControlPersist: rc.Remote.ControlPersist}
		if remote.ControlDirUsable(p.RuntimeDir) == nil && os.MkdirAll(p.RuntimeDir, 0o700) == nil {
			opts.ControlDir = p.RuntimeDir
		}
		bin, err := exec.LookPath("ssh")
		if err != nil {
			return "", nil, errors.New("ssh not found on PATH (install the OpenSSH client)")
		}
		return h.Name, append([]string{bin}, remote.InteractiveArgs(h, opts)...), nil
	}
	host, args, err := argv()
	if err != nil {
		return Config{}, err
	}
	sock := p.CtlSocket
	return Config{
		Host:          host,
		Argv:          args,
		AutoReconnect: rc.Remote.AutoReconnectDuration(),
		Refresh: func() ([]string, error) {
			_, args, err := argv()
			return args, err
		},
		Close: func() error {
			c, err := rpc.Dial(sock, time.Second)
			if err != nil {
				return err
			}
			defer c.Close()
			ctx, cancel := context.WithTimeout(context.Background(), closeTimeout)
			defer cancel()
			return c.Call(ctx, rpc.MethodSSHClose, rpc.SSHParams{Host: host}, nil)
		},
	}, nil
}

// Run connects, and after every disconnect asks whether to reconnect,
// until the user closes the window (q, Ctrl+D, end of input).
func Run(ctx context.Context, c Config) error {
	if len(c.Argv) == 0 {
		return errors.New("no ssh command")
	}
	tty := c.In != nil && term.IsTerminal(int(c.In.Fd()))
	if tty {
		// Terminal signals reach ssh-loop only while it holds the
		// foreground (the prompt, in raw mode); never die of them.
		sigs := make(chan os.Signal, 1)
		signal.Notify(sigs, syscall.SIGINT, syscall.SIGQUIT, syscall.SIGTSTP)
		defer signal.Stop(sigs)
	}
	tries := -1 // auto-reconnects since the last connected session (-1: none allowed)
	for {
		fmt.Fprintf(c.Out, "\r\n\x1b[2m── ssh %s ──\x1b[0m\r\n", c.Host)
		start := time.Now()
		code := runSSH(c, tty)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var auto time.Duration
		var gaveUp bool
		auto, tries, gaveUp = nextAuto(c.AutoReconnect, tries, code, time.Since(start))
		if gaveUp {
			fmt.Fprintf(c.Out, "\r\nadhoc ssh-loop: %d automatic reconnects failed; reconnecting asks now\r\n", maxAutoTries)
		}
		act := prompt(ctx, c, tty, code, time.Since(start) >= minSession, auto)
		if act != actionAutoReconnect {
			tries = -1 // the user decides from here
		}
		switch act {
		case actionClose:
			fmt.Fprintf(c.Out, "\r\nclosing%s\r\n", "…")
			if c.Close != nil {
				// The daemon kills this pane; if it is not running the
				// pane dies when we return and the daemon reaps it later.
				_ = c.Close()
			}
			return nil
		case actionReconnect, actionAutoReconnect:
			if c.Refresh != nil {
				if argv, err := c.Refresh(); err == nil && len(argv) > 0 {
					c.Argv = argv
				} else if err != nil {
					fmt.Fprintf(c.Out, "\r\nadhoc ssh-loop: %v (reconnecting as before)\r\n", err)
				}
			}
		}
	}
}

// nextAuto decides the automatic reconnect after a run of ssh that ended
// with code after ran: the wait (0 = ask), the new attempt count (-1 =
// none allowed until a session connects again), and whether the attempts
// just ran out. Only a lost session that had connected (status 255 after
// minSession) starts attempts; each failed one doubles the wait.
func nextAuto(base time.Duration, tries, code int, ran time.Duration) (wait time.Duration, next int, gaveUp bool) {
	switch {
	case base <= 0 || code != 255:
		return 0, -1, false
	case ran >= minSession:
		tries = 0 // a session that connected was lost
	}
	switch {
	case tries < 0:
		return 0, -1, false
	case tries >= maxAutoTries:
		return 0, -1, true
	}
	return min(base<<tries, maxBackoff), tries + 1, false
}

// runSSH runs ssh in the foreground of the terminal and returns its exit
// status (-1 when it could not start or died of a signal).
func runSSH(c Config, tty bool) int {
	cmd := exec.Command(c.Argv[0], c.Argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = c.In, c.Out, c.Out
	cmd.Env = c.Env
	if tty {
		// Ctty is the child's descriptor of the terminal (its stdin).
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Foreground: true, Ctty: 0}
	}
	err := cmd.Run()
	if tty {
		takeForeground(c.In)
	}
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	fmt.Fprintf(c.Out, "\r\nadhoc ssh-loop: %v\r\n", err)
	return -1
}

// takeForeground makes ssh-loop's process group the terminal's foreground
// group again. A background group changing it would get SIGTTOU, which is
// ignored for the call.
func takeForeground(f *os.File) {
	signal.Ignore(syscall.SIGTTOU)
	defer signal.Reset(syscall.SIGTTOU)
	pgrp := syscall.Getpgrp()
	_, _, _ = syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), uintptr(syscall.TIOCSPGRP), uintptr(unsafe.Pointer(&pgrp)))
}

type action int

const (
	actionReconnect action = iota
	actionClose
	actionAutoReconnect // the countdown ran out
)

// prompt shows the disconnect line and waits for the user's choice:
// Enter or r reconnects, q (ㅂ in Hangul mode), Q, Ctrl+D or the end of
// input closes. With auto > 0 (see Run) it counts down and reconnects
// unless a key other than Enter/q stops it. connected says the session
// lasted long enough to have connected (minSession): status 255 then means
// the connection was lost, not that it or the login failed.
func prompt(ctx context.Context, c Config, tty bool, code int, connected bool, auto time.Duration) action {
	what := fmt.Sprintf("disconnected from %s (exit %d)", c.Host, code)
	switch {
	case code < 0:
		what = fmt.Sprintf("disconnected from %s: ssh could not run", c.Host)
	case code == 0:
		what = fmt.Sprintf("disconnected from %s: session ended", c.Host)
	case code == 255 && connected:
		what = fmt.Sprintf("disconnected from %s: connection lost (ssh exited 255)", c.Host)
	case code == 255:
		what = fmt.Sprintf("disconnected from %s: ssh exited 255 (connection or login failed)", c.Host)
	}
	fmt.Fprintf(c.Out, "\r\n\x1b[1m── %s ──\x1b[0m  Enter reconnect · q close\r\n", what)
	if !tty {
		return promptLines(c.In)
	}
	fd := int(c.In.Fd())
	st, err := term.MakeRaw(fd)
	if err != nil {
		return promptLines(c.In)
	}
	defer term.Restore(fd, st)
	var deadline time.Time
	if auto > 0 {
		deadline = time.Now().Add(auto)
		fmt.Fprintf(c.Out, "reconnecting in %s (any other key waits)\r\n", auto.Round(time.Second))
	}
	buf := make([]byte, 64)
	for {
		if ctx.Err() != nil {
			return actionClose
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			return actionAutoReconnect
		}
		ready, err := readable(fd, pollInterval)
		if err != nil {
			return actionClose
		}
		if !ready {
			continue
		}
		n, err := c.In.Read(buf)
		if err != nil || n == 0 {
			return actionClose
		}
		switch keyAction(buf[:n]) {
		case actionReconnect:
			return actionReconnect
		case actionClose:
			return actionClose
		default:
			deadline = time.Time{} // any other key stops the countdown
		}
	}
}

// keyAction maps one read of key bytes to an action, or -1 for none.
func keyAction(b []byte) action {
	s := string(b)
	switch {
	case s == "\r" || s == "\n" || s == "\r\n" || s == "r" || s == "R" || s == "ㄱ":
		return actionReconnect
	case s == "q" || s == "Q" || s == "ㅂ" || s == "\x04":
		return actionClose
	}
	return -1
}

// promptLines is the prompt without a terminal (tests, pipes): an empty
// line or "r" reconnects, "q" or the end of input closes.
func promptLines(in io.Reader) action {
	if in == nil {
		return actionClose
	}
	var line []byte
	b := make([]byte, 1)
	for {
		n, err := in.Read(b)
		if n == 1 {
			if b[0] == '\n' {
				switch strings.TrimSpace(string(line)) {
				case "", "r", "R":
					return actionReconnect
				case "q", "Q":
					return actionClose
				}
				line = line[:0]
				continue
			}
			line = append(line, b[0])
		}
		if err != nil {
			return actionClose
		}
	}
}

// readable waits up to d for fd to have input.
func readable(fd int, d time.Duration) (bool, error) {
	var set syscall.FdSet
	set.Bits[fd/64] |= 1 << (uint(fd) % 64)
	tv := syscall.NsecToTimeval(d.Nanoseconds())
	n, err := syscall.Select(fd+1, &set, nil, nil, &tv)
	if errors.Is(err, syscall.EINTR) {
		return false, nil
	}
	return n > 0, err
}

// waitAnyKey keeps an error on screen until a key is pressed (or the
// input ends), so a window whose ssh-loop cannot start says why.
func waitAnyKey(in *os.File, out io.Writer) {
	if in == nil || !term.IsTerminal(int(in.Fd())) {
		return
	}
	fmt.Fprint(out, "press any key to close\r\n")
	if st, err := term.MakeRaw(int(in.Fd())); err == nil {
		defer term.Restore(int(in.Fd()), st)
	}
	var b [16]byte
	_, _ = in.Read(b[:])
}
