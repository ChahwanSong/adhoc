package cli

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"golang.org/x/term"

	"github.com/ChahwanSong/adhoc/internal/claude"
	"github.com/ChahwanSong/adhoc/internal/remote"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/sshloop"
	"github.com/ChahwanSong/adhoc/internal/ui/execprompt"
	"github.com/ChahwanSong/adhoc/internal/ui/form"
)

// cmdSSH implements `adhoc ssh <host>`: the daemon opens (or shows) the
// host's SSH window in the slot; `adhoc ssh --close <host>` closes it
// (the Hosts tab's 'c' after its confirmation).
func (a *app) cmdSSH(args []string) error {
	method := rpc.MethodSSHOpen
	if len(args) == 2 && args[0] == "--close" {
		method, args = rpc.MethodSSHClose, args[1:]
	}
	if len(args) != 1 || strings.HasPrefix(args[0], "-") {
		return usagef("ssh: want a host name (adhoc ssh [--close] <host>)")
	}
	if method == rpc.MethodSSHOpen {
		a.noteNotInInventory(args[0])
	}
	return a.call(method, rpc.SSHParams{Host: args[0]}, nil)
}

// noteNotInInventory says so when host is not in the inventory (a typo
// opens a window whose ssh then fails to resolve it), as exec does.
func (a *app) noteNotInInventory(host string) {
	p, err := a.paths()
	if err != nil {
		return
	}
	sshCfg, hostsTOML, err := remote.InventoryPaths(p, a.getenv)
	if err != nil {
		return
	}
	inv, err := remote.LoadInventory(sshCfg, hostsTOML)
	if err != nil {
		return
	}
	if h, ok := remote.FindHost(inv, host); ok && h.Source == remote.SourceCommandLine {
		fmt.Fprintf(a.stderr, "adhoc: note: %s is not in the inventory; ssh resolves it from its own config\n", cleanErrorText(host))
	}
}

// cmdSSHLoop implements `adhoc ssh-loop [--auto-reconnect D] [--] <host>`
// (internal), the program of an SSH window (package sshloop).
func (a *app) cmdSSHLoop(args []string) error {
	in, _ := a.stdin.(*os.File)
	if code := sshloop.Main(args, in, a.stdout, a.stderr, a.getenv); code != 0 {
		return exitError(code)
	}
	return nil
}

// cmdExecPopup implements `adhoc exec-popup [-g group]... [-H host,...]
// [-t tag]` (internal): the quick-exec popup of the Hosts tab ('x') and
// the palette. It asks for a command (execprompt), checks it with the
// remote guard (a dangerous or critical-host command needs a yes), runs
// it with `adhoc exec` streaming the results, then offers another round.
func (a *app) cmdExecPopup(args []string) error {
	fs := flag.NewFlagSet("exec-popup", flag.ContinueOnError)
	var groups, hosts, tags listFlag
	fs.Var(&groups, "g", "host group")
	fs.Var(&hosts, "H", "host name")
	fs.Var(&tags, "t", "host tag")
	title := fs.String("title", "", "what the prompt says the command runs on (default: the selectors)")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return usagef("exec-popup: unexpected argument %q", pos[0])
	}
	if len(groups)+len(hosts)+len(tags) == 0 {
		return usagef("exec-popup: name hosts with -g, -H or -t")
	}
	p, err := a.paths()
	if err != nil {
		return err
	}
	cfg := a.loadConfig(p)
	th := activeTheme(p, cfg)
	form.UseTheme(th)
	sshCfg, hostsTOML, err := remote.InventoryPaths(p, a.getenv)
	if err != nil {
		return a.holdError(err)
	}
	inv, err := remote.LoadInventory(sshCfg, hostsTOML)
	if err != nil {
		return a.holdError(fmt.Errorf("%w\n\nquick exec refuses to run until hosts.toml is fixed (adhoc doctor shows the problem); "+
			"the Hosts tab and the guard keep using the last inventory that loaded", err))
	}
	selected, err := remote.Select(inv, remote.Selector{Groups: groups, Hosts: hosts, Tags: tags})
	if err != nil {
		return a.holdError(err)
	}
	names := make([]string, len(selected))
	// The guard's view of risk: an alias of a critical host (same
	// address and port) is critical too.
	effective := map[string]bool{}
	for _, h := range remote.ShareCriticalRisk(inv) {
		if h.IsCritical() {
			effective[strings.ToLower(h.Name)] = true
		}
	}
	critical := 0
	for i, h := range selected {
		names[i] = h.Name
		if effective[strings.ToLower(h.Name)] {
			critical++
		}
	}
	target := execTarget(groups, hosts, tags)
	if *title != "" {
		target = *title
	}
	var notes []string
	if critical > 0 {
		notes = append(notes, fmt.Sprintf("%d critical host(s): anything but read-only commands asks first", critical))
	}
	if ws := remoteConfigWarnings(cfg); len(ws) > 0 {
		notes = append(notes, fmt.Sprintf("config: %d warning(s) about [guard]/[remote], see adhoc doctor", len(ws)))
	}
	note := strings.Join(notes, " · ")
	// The selectors as `adhoc exec` takes them (also what the guard reads).
	var sel []string
	for _, g := range groups {
		sel = append(sel, "-g", g)
	}
	if len(hosts) > 0 {
		sel = append(sel, "-H", strings.Join(hosts, ","))
	}
	for _, t := range tags {
		sel = append(sel, "-t", t)
	}
	shownHosts := names
	if len(groups)+len(tags) == 0 && *title == "" {
		shownHosts = nil // the title already names the hosts
	}
	// One log per popup: two popups (two clients, the palette and the
	// Hosts tab) must not show each other's output.
	logFile := filepath.Join(p.StateDir, fmt.Sprintf("exec-last-%d.log", os.Getpid()))
	defer os.Remove(logFile)
	color := a.useColor()
	last := ""
	for {
		cmd, ok, err := execprompt.Run(execprompt.Options{Theme: th, Target: target, Hosts: shownHosts, Value: last, Note: note})
		if err != nil || !ok {
			return err
		}
		last = cmd
		line := claude.ShellQuote(append(append([]string{"adhoc", "exec"}, sel...), "--", cmd))
		if d := remote.Check(line, inv, false, cfg.Guard); d.Action != remote.ActionAllow {
			// The whole reason and every finding, wrapped by the form:
			// this is where a human confirms a dangerous remote command.
			yes, err := form.RunConfirm(oneLineText(d.Reason, 1200) + "\n" + findingsText(d, cmd) + "Run anyway?")
			if err != nil {
				return err
			}
			if !yes {
				continue
			}
		}
		// A fresh screen per round, so an old prompt never reads as active.
		fmt.Fprint(a.stdout, "\x1b[H\x1b[2J")
		var out bytes.Buffer
		w := io.MultiWriter(a.stdout, &out)
		fmt.Fprintf(w, "$ %s   %s\n", cleanErrorText(cmd), cleanErrorText(target))
		fmt.Fprintf(a.stdout, "\x1b[2mrunning on %s… C-c stops waiting\x1b[0m\n\n", plural(len(names), "host"))
		// Notes and warnings on stderr belong in the saved log too; the
		// colours follow the popup's terminal, not the tee.
		stdout, stderr := a.stdout, a.stderr
		a.stdout, a.stderr = w, io.MultiWriter(a.stderr, &out)
		a.color = &color
		err = a.cmdExec(append(append(append([]string{"--popup"}, sel...), "--"), cmd))
		a.stdout, a.stderr, a.color = stdout, stderr, nil
		var ee exitError
		if err != nil && !errors.As(err, &ee) {
			fmt.Fprintf(w, "\nadhoc: %s\n", cleanErrorText(err.Error()))
		}
		a.markExecFinished(bytes.Count(out.Bytes(), []byte("\n")), len(names))
		saved := writeExecLog(logFile, out.Bytes()) == nil
		if !a.afterExec(logFile, saved) {
			return nil
		}
	}
}

// markExecFinished replaces the "running on N hosts… C-c stops waiting"
// line (row 2 of the cleared screen) with "finished on N hosts" once the
// round is over, when the output still fits on the screen (lines rows
// were written below the command line); otherwise row 2 has scrolled
// away and is left alone (field demo remote I5: the running line stayed).
func (a *app) markExecFinished(lines, hosts int) {
	f, ok := a.stdout.(*os.File)
	if !ok || !term.IsTerminal(int(f.Fd())) {
		return
	}
	_, h, err := term.GetSize(int(f.Fd()))
	if err != nil || lines+3 >= h { // the blank line, the prompt to come
		return
	}
	fmt.Fprintf(a.stdout, "\x1b7\x1b[2;1H\x1b[2K\x1b[2mfinished on %s\x1b[0m\x1b8", plural(hosts, "host"))
}

// writeExecLog saves a quick-exec round's output (owner-only, replaced
// atomically, so a pager never reads half of it).
func writeExecLog(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".exec-last-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, werr := f.Write(data)
	if err := errors.Join(werr, f.Chmod(0o600), f.Close()); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// pagerCommand is the pager for the saved output: $PAGER, else less (with
// colours, from the end), else more; nil when none is installed.
func (a *app) pagerCommand(logFile string) *exec.Cmd {
	if p := strings.Fields(a.getenv("PAGER")); len(p) > 0 {
		if bin, err := exec.LookPath(p[0]); err == nil {
			return exec.Command(bin, append(p[1:], logFile)...)
		}
	}
	if bin, err := exec.LookPath("less"); err == nil {
		return exec.Command(bin, "-R", "-S", "+G", "--", logFile)
	}
	if bin, err := exec.LookPath("more"); err == nil {
		return exec.Command(bin, logFile)
	}
	return nil
}

// afterExec waits for the user's choice after a quick-exec round: Enter
// starts another command (true), v pages the output (the popup cannot
// scroll), q, Esc or Ctrl+C closes (false). Other keys, scrolling
// attempts included, do nothing, so the results are never lost by
// accident.
func (a *app) afterExec(logFile string, saved bool) bool {
	in, ok := a.stdin.(*os.File)
	if !ok {
		return false
	}
	canView := saved && a.pagerCommand(logFile) != nil
	hint := "\nenter: another command · q/esc: close"
	if canView {
		hint = "\nenter: another command · v: view output (scroll) · q/esc: close"
	}
	// Once: a pager on the alternate screen leaves this screen as it was.
	fmt.Fprint(a.stdout, hint)
	for {
		key, ok := readKey(in)
		if !ok {
			return false
		}
		switch key {
		case "\r", "\n":
			return true
		case "q", "Q", "ㅂ", "\x1b", "\x03", "\x04":
			return false
		case "v", "V", "ㅍ":
			pager := a.pagerCommand(logFile)
			if !canView || pager == nil {
				continue
			}
			pager.Stdin, pager.Stdout, pager.Stderr = in, a.stdout, a.stderr
			if err := pager.Run(); err != nil {
				fmt.Fprintf(a.stdout, "\r\x1b[2K\nadhoc: %s: %s (output saved in %s)%s", filepath.Base(pager.Path),
					cleanErrorText(err.Error()), logFile, hint)
			}
		}
	}
}

// execTarget names the selection for the prompt title.
func execTarget(groups, hosts, tags []string) string {
	var parts []string
	if len(groups) > 0 {
		parts = append(parts, "group "+strings.Join(groups, ", "))
	}
	if len(hosts) > 0 {
		parts = append(parts, strings.Join(hosts, ", "))
	}
	if len(tags) > 0 {
		parts = append(parts, "tag "+strings.Join(tags, ", "))
	}
	return strings.Join(parts, " + ")
}

// holdError shows err in the popup until a key is pressed (a popup that
// closes at once would hide it).
func (a *app) holdError(err error) error {
	fmt.Fprintf(a.stdout, "adhoc: %s\n\npress any key to close", cleanErrorText(err.Error()))
	waitKey(a.stdin)
	return nil
}

// oneLineText collapses s to one line of at most n runes.
func oneLineText(s string, n int) string {
	s = strings.Join(strings.Fields(cleanErrorText(s)), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// readKey reads one key press (its bytes) from a terminal in raw mode.
func readKey(f *os.File) (string, bool) {
	fd := int(f.Fd())
	if !term.IsTerminal(fd) {
		return "", false
	}
	if st, err := term.MakeRaw(fd); err == nil {
		defer term.Restore(fd, st)
	}
	var b [16]byte
	n, err := f.Read(b[:])
	if err != nil || n == 0 {
		return "", false
	}
	return string(b[:n]), true
}
