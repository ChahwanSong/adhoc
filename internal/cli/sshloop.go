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
	return a.call(method, rpc.SSHParams{Host: args[0]}, nil)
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
	critical := 0
	for i, h := range selected {
		names[i] = h.Name
		if h.IsCritical() {
			critical++
		}
	}
	target := execTarget(groups, hosts, tags)
	note := ""
	if critical > 0 {
		note = fmt.Sprintf("%d critical host(s): anything but read-only commands asks first", critical)
	}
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
	if len(names) == 1 && len(groups)+len(tags) == 0 {
		shownHosts = nil // the title already names the one host
	}
	logFile := filepath.Join(p.StateDir, execLogName)
	last := ""
	for {
		cmd, ok, err := execprompt.Run(execprompt.Options{Theme: th, Target: target, Hosts: shownHosts, Value: last, Note: note})
		if err != nil || !ok {
			return err
		}
		last = cmd
		line := claude.ShellQuote(append(append([]string{"adhoc", "exec"}, sel...), "--", cmd))
		if d := remote.Check(line, inv, false, cfg.Guard); d.Action != remote.ActionAllow {
			// The whole reason, wrapped by the form: this is where a human
			// confirms a dangerous remote command.
			yes, err := form.RunConfirm(oneLineText(d.Reason, 1200) + "\nRun anyway?")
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
		stdout := a.stdout
		a.stdout = w
		err = a.cmdExec(append(append(append([]string{"--popup"}, sel...), "--"), cmd))
		a.stdout = stdout
		var ee exitError
		if err != nil && !errors.As(err, &ee) {
			fmt.Fprintf(w, "\nadhoc: %s\n", cleanErrorText(err.Error()))
		}
		saved := writeExecLog(logFile, out.Bytes()) == nil
		if !a.afterExec(logFile, saved) {
			return nil
		}
	}
}

// execLogName is the file under StateDir that keeps the last quick-exec
// output, so it can be paged (a popup has no scrollback).
const execLogName = "exec-last.log"

func writeExecLog(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}

// afterExec waits for the user's choice after a quick-exec round: Enter
// starts another command (true), v pages the output with less (the popup
// cannot scroll), q, Esc or Ctrl+C closes (false). Other keys, scrolling
// attempts included, do nothing, so the results are never lost by
// accident.
func (a *app) afterExec(logFile string, saved bool) bool {
	in, ok := a.stdin.(*os.File)
	if !ok {
		return false
	}
	for {
		hint := "\nenter: another command · q/esc: close"
		if saved {
			hint = "\nenter: another command · v: view output (scroll) · q/esc: close"
		}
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
				if !saved {
					continue
				}
				pager := exec.Command("less", "-R", "-S", "+G", "--", logFile)
				pager.Stdin, pager.Stdout, pager.Stderr = in, a.stdout, a.stderr
				if err := pager.Run(); err != nil {
					fmt.Fprintf(a.stdout, "\nadhoc: less: %s (output saved in %s)", cleanErrorText(err.Error()), logFile)
				}
			default:
				continue
			}
			break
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
