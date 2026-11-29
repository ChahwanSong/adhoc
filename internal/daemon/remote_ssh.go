package daemon

// This file holds the SSH windows of the Hosts tab (spec §6.12, v0.7): a
// host's window runs `adhoc ssh-loop -- <host>` (ssh with the shared
// ControlMaster options, and a reconnect prompt when ssh exits) in a
// hidden window, and is put in the slot with the same swap chain as a
// session. tmux is the only record: the pane carries @adhoc_sid
// "ssh:<host>" (rpc.SSHPrefix), so the layout code treats it as a session
// pane, a restarted daemon finds it again, and no claude, hook or store
// row is involved. SSH windows are not restored after a reboot (a stale
// login is reopened with Enter on the host). Every function here runs with
// d.mu held.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/ChahwanSong/adhoc/internal/claude"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/tmux"
)

// sshWindowPrefix names an SSH window ("ssh-<host>"); host names are
// remote.Host names ([A-Za-z0-9_][A-Za-z0-9._-]*), safe in window names.
const sshWindowPrefix = "ssh-"

// EnvSSHHost names the host in an SSH window's environment.
const EnvSSHHost = "ADHOC_SSH_HOST"

// sshHost returns the host of an SSH window pane's @adhoc_sid.
func sshHost(sid string) (string, bool) {
	h, ok := strings.CutPrefix(sid, rpc.SSHPrefix)
	return h, ok && h != ""
}

// sshPanes maps each host with an SSH window to its pane (a live pane
// wins over a dead duplicate).
func (d *Daemon) sshPanes() map[string]tmux.Pane {
	var out map[string]tmux.Pane
	for _, p := range d.panes {
		h, ok := sshHost(p.SID)
		if !ok {
			continue
		}
		if out == nil {
			out = map[string]tmux.Pane{}
		}
		if old, dup := out[h]; !dup || (old.Dead && !p.Dead) {
			out[h] = p
		}
	}
	return out
}

// shownSSH is the host whose SSH window is in the slot, or "".
func (d *Daemon) shownSSH() string {
	if p, ok := paneByID(d.panes, d.lay.slot); ok {
		if h, ok := sshHost(p.SID); ok {
			return h
		}
	}
	return ""
}

// sshCommand is the pane command of host's SSH window.
func (d *Daemon) sshCommand(host string) string {
	return claude.ShellQuote([]string{d.adhocBin, "ssh-loop", "--", host})
}

// openSSH shows host's SSH window, creating it in a hidden, slot-sized
// window when there is none, and restarting ssh-loop in a dead one.
// Showing ends the grid like showing a session does.
func (d *Daemon) openSSH(ctx context.Context, name string) error {
	h, ok := d.hosts.lookup(strings.TrimSpace(name))
	if !ok {
		return fmt.Errorf("no host %q", name)
	}
	host := h.Name
	if p, ok := d.sshPanes()[host]; ok {
		if p.Dead {
			if _, err := d.tm.Run(ctx, "respawn-pane", "-k", "-t", p.ID, d.sshCommand(host)); err != nil {
				return fmt.Errorf("restart ssh window %s: %w", host, err)
			}
		}
		return d.showPane(ctx, p.ID)
	}
	pane, win, err := d.tm.NewWindow(ctx, tmux.WindowOpts{
		Session:  d.lay.session,
		Name:     sshWindowPrefix + host,
		Cwd:      d.p.Home,
		Command:  d.sshCommand(host),
		Env:      map[string]string{EnvSSHHost: host},
		Detached: true,
	})
	if err != nil {
		return fmt.Errorf("create ssh window %s: %w", host, err)
	}
	cmds := [][]string{setPaneCmd(pane, tmux.OptSID, rpc.SSHPrefix+host)}
	if w, hh, ok := d.slotSize(); ok {
		cmds = append(cmds, resizeWindowCmds(win, w, hh)...)
	} else {
		cmds = append(cmds, []string{"set-option", "-w", "-t", win, "window-size", "manual"})
	}
	if _, err := d.tm.Batch(ctx, cmds...); err != nil {
		_, _ = d.tm.Run(ctx, "kill-window", "-t", win)
		return fmt.Errorf("prepare ssh window %s: %w", host, err)
	}
	d.listPanes(ctx)
	d.log.Printf("ssh window %s opened (pane %s)", host, pane)
	return d.showPane(ctx, pane)
}

// showPane puts a non-session pane (an SSH window) in the slot and
// focuses it, leaving the grid first.
func (d *Daemon) showPane(ctx context.Context, pane string) error {
	if err := d.leaveGrid(ctx, false); err != nil {
		return err
	}
	switch s := d.shownSession(); {
	case s != nil:
		d.sshReturn, d.sshReturnPane = s.rec.ID, pane
	case d.sshReturn != "" && d.lay.slot == d.sshReturnPane:
		// One SSH window replaces another: the session behind the first
		// still comes back when this one closes.
		d.sshReturnPane = pane
	default:
		// From the placeholder (or a pane nobody returns from): closing
		// this window shows the placeholder again.
		d.sshReturn, d.sshReturnPane = "", ""
	}
	return d.putInSlot(ctx, pane, true)
}

// closeSSH kills host's SSH window (the host name matched ignoring case,
// as openSSH and ssh do). A shown one first gives the slot back to the
// placeholder and the focus to the sidebar, in the same tmux call. A host
// without a window is an error, so `adhoc ssh --close` never reports a
// close that did not happen.
func (d *Daemon) closeSSH(ctx context.Context, host string) error {
	host = strings.TrimSpace(host)
	panes := d.sshPanes()
	p, ok := panes[host]
	if !ok {
		for h, x := range panes {
			if strings.EqualFold(h, host) {
				p, ok = x, true
				break
			}
		}
	}
	if !ok {
		return fmt.Errorf("no SSH window for %q", host)
	}
	return d.killSSHPane(ctx, p)
}

func (d *Daemon) killSSHPane(ctx context.Context, p tmux.Pane) error {
	var cmds [][]string
	shown := p.ID == d.lay.slot
	if shown {
		cmds = append(d.chain(d.lay.placeholder), []string{"select-pane", "-t", d.lay.sidebar})
	}
	cmds = append(cmds, []string{"kill-pane", "-t", p.ID})
	_, err := d.tm.Batch(ctx, cmds...)
	if err != nil {
		if rerr := d.refresh(ctx); rerr != nil {
			return errors.Join(err, rerr)
		}
		if _, alive := paneByID(d.panes, p.ID); alive {
			return err
		}
	} else if shown {
		d.lay.slot = d.lay.placeholder
		d.focus = rpc.FocusSidebar
	}
	h, _ := sshHost(p.SID)
	d.log.Printf("ssh window %s closed (pane %s)", h, p.ID)
	d.listPanes(ctx)
	if p.ID == d.sshReturnPane {
		// Give the slot back to the session this window replaced, when
		// the window was still shown and the session is still there and
		// running (not a placeholder for no reason). A window closed
		// while hidden returns nobody, now or later.
		ret := d.sshReturn
		d.sshReturn, d.sshReturnPane = "", ""
		for _, s := range d.sessions {
			if shown && s.rec.ID == ret && !s.missing && !s.dead {
				if err := d.show(ctx, s); err != nil {
					d.logOnce("show %s after closing ssh window %s: %v", short(s.rec.ID), h, err)
				}
				break
			}
		}
	}
	return nil
}

// reapSSH closes SSH windows whose ssh-loop died (it exits by itself only
// after ssh.close, so this covers a crash or a kill from outside). A
// failure is flashed on the status line.
func (d *Daemon) reapSSH(ctx context.Context) {
	for host, p := range d.sshPanes() {
		if !p.Dead {
			continue
		}
		if p.DeadStatus != 0 || p.DeadSignal != 0 {
			d.flash(ctx, fmt.Sprintf("ssh window %s ended (status %d, signal %d)", host, p.DeadStatus, p.DeadSignal))
		}
		if err := d.killSSHPane(ctx, p); err != nil {
			d.logOnce("reap ssh window %s: %v", host, err)
		}
	}
}

// sshPaneState derives an SSH window's state from its pane: ssh-loop puts
// ssh in a process group of its own in the terminal's foreground and takes
// the foreground back when ssh exits, so ssh is running exactly when the
// terminal's foreground group (tpgid) is not the pane process's group.
// Without /proc it falls back to the pane's current command.
func sshPaneState(p tmux.Pane) string {
	if pgrp, tpgid, ok := procGroups(p.PID); ok {
		if tpgid > 0 && tpgid != pgrp {
			return rpc.SSHConnected
		}
		return rpc.SSHDisconnected
	}
	if p.CurrentCommand == "ssh" {
		return rpc.SSHConnected
	}
	return rpc.SSHDisconnected
}

// sshShownState is the state shown for an SSH window in pane state st
// (sshPaneState) of a host whose last probe is reach: while ssh runs but
// the host does not answer its probe, ssh is still trying to reach it
// (interactive ssh has no ConnectTimeout), so the window reads
// "connecting", not "connected", next to the "down" probe result.
func sshShownState(st string, reach *rpc.HostReach) string {
	if st == rpc.SSHConnected && reach != nil && !reach.OK && !reach.Skipped {
		return rpc.SSHConnecting
	}
	return st
}

// procGroups reads the process group (field 5) and the controlling
// terminal's foreground process group (field 8) of pid from
// /proc/<pid>/stat, counting fields after the last ')' because the comm
// field may contain spaces and parentheses.
func procGroups(pid int) (pgrp, tpgid int, ok bool) {
	if pid <= 0 {
		return 0, 0, false
	}
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, 0, false
	}
	return parseStatGroups(b)
}

func parseStatGroups(b []byte) (pgrp, tpgid int, ok bool) {
	i := bytes.LastIndexByte(b, ')')
	if i < 0 {
		return 0, 0, false
	}
	// After ')': state ppid pgrp session tty_nr tpgid ...
	f := strings.Fields(string(b[i+1:]))
	if len(f) < 6 {
		return 0, 0, false
	}
	pg, err1 := strconv.Atoi(f[2])
	tp, err2 := strconv.Atoi(f[5])
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	return pg, tp, true
}

// sshLabels adds the border labels of live SSH windows to want (pane id
// -> label as syncLabels keys it) and the commands that set changed ones.
func (d *Daemon) sshLabels(want map[string]string) [][]string {
	var cmds [][]string
	var reach map[string]*rpc.HostReach
	for host, p := range d.sshPanes() {
		if p.Dead {
			continue
		}
		if reach == nil {
			views, _, _ := d.hosts.snapshot()
			reach = make(map[string]*rpc.HostReach, len(views))
			for _, v := range views {
				reach[v.Name] = v.Reach
			}
		}
		name := tmux.FormatLiteral("ssh " + host)
		rest := tmux.FormatLiteral(" · " + sshShownState(sshPaneState(p), reach[host]))
		l := name + "\x00" + rest
		want[p.ID] = l
		if d.labels[p.ID] != l {
			cmds = append(cmds, setPaneCmd(p.ID, tmux.OptLabel, name), setPaneCmd(p.ID, tmux.OptLabelState, rest))
		}
	}
	return cmds
}
