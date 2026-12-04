package daemon

// The open-peer checks of the maintenance window (window.go): prepare and
// open answer only adhoc's own popup. The caller must be the adhoc
// program, started by adhoc's tmux server (a display-popup runs its
// command directly or through `<shell> -c`), outside every session
// claude's process tree, without session or flow environment, on a
// terminal that is no pane's (a popup's pty, with stdin, stdout and stderr
// all on it, whose master side the tmux server holds). Unless [guard.window] allow_nested, no attached client may
// run inside another terminal multiplexer, whose screen a session's claude
// could read from another server.
//
// This is a safety net against one unobfuscated tool call opening a
// window, not a proof against a same-uid process determined to: the Phase
// 0 guard rules ask for every command that would drive adhoc's tmux
// server or socket, and the code only exists inside the popup.

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// procStat is what the peer checks read from /proc/<pid>/stat.
type procStat struct {
	ppid  int
	ttyNr uint64
	start string // field 22, as pidStart
}

// winProc reads what the peer checks need (a fake in tests).
type winProc interface {
	stat(pid int) (procStat, bool)
	// isAdhoc reports whether pid runs the adhoc binary (exe).
	isAdhoc(pid int, exe string) bool
	exeBase(pid int) string
	cmdline(pid int) []string
	environ(pid int) []string
	fdLink(pid, fd int) string
	// ttyDev is the device number of a terminal path.
	ttyDev(path string) (uint64, bool)
	// paneTTYs are the ttys of every pane of adhoc's tmux server.
	paneTTYs(ctx context.Context) (map[string]bool, error)
	// clientPIDs are the pids of the attached clients, control-mode
	// clients left out.
	clientPIDs(ctx context.Context) ([]int, error)
	// holdsPTYMaster reports whether pid holds the master side of
	// /dev/pts/<n> (a ptmx fd whose fdinfo tty-index is n).
	holdsPTYMaster(pid, n int) bool
}

// peerInfo is the popup process that passed the checks.
type peerInfo struct {
	pid   int
	start string
	tty   string
}

// shells are the programs tmux may run a popup command through.
var popupShells = map[string]bool{"sh": true, "bash": true, "dash": true, "zsh": true, "ksh": true, "mksh": true, "fish": true}

// envDeny are the variables a popup must not carry: a session's or a flow
// worker's environment, or claude's.
var envDeny = []string{"ADHOC_SID", "ADHOC_FLOW", "CLAUDECODE", "CLAUDE_CODE_ENTRYPOINT"}

// checkOpenPeer runs the open-peer checks on the caller of ctx; refusal is
// the pinned reason of the first that fails ("" = passed). It never takes
// d.mu: it reads the published winIndex.
func (d *Daemon) checkOpenPeer(ctx context.Context) (peerInfo, string) {
	ws := d.wins
	if ws == nil {
		return peerInfo{}, refusePeer
	}
	ix := ws.ix.Load()
	peer, ok := rpc.PeerFrom(ctx)
	if !ok || peer.UID != os.Getuid() || ix == nil {
		return peerInfo{}, refusePeer
	}
	pr := ws.proc
	st, ok := pr.stat(peer.PID)
	if !ok {
		return peerInfo{}, refusePeer
	}
	pi := peerInfo{pid: peer.PID, start: st.start}
	if !pr.isAdhoc(peer.PID, d.adhocBin) {
		return pi, refuseNotAdhoc
	}
	srv := ix.serverPID
	if srv <= 1 {
		return pi, refuseNotPopup
	}
	if st.ppid != srv {
		parent := st.ppid
		pst, ok := pr.stat(parent)
		cmd := pr.cmdline(parent)
		if !ok || pst.ppid != srv || !popupShells[pr.exeBase(parent)] || len(cmd) != 3 || cmd[1] != "-c" {
			return pi, refuseNotPopup
		}
	}
	for pid, n := peer.PID, 0; pid > 1 && n < 64; n++ {
		if sid, ok := ix.claudePIDs[pid]; ok {
			return pi, fmt.Sprintf("runs under claude pid %d (session %s)", pid, short(sid))
		}
		s, ok := pr.stat(pid)
		if !ok {
			break
		}
		pid = s.ppid
	}
	for _, kv := range pr.environ(peer.PID) {
		name, _, _ := strings.Cut(kv, "=")
		for _, deny := range envDeny {
			if name == deny {
				return pi, refuseEnv
			}
		}
	}
	if st.ttyNr == 0 {
		return pi, refuseNoTTY
	}
	tty := pr.fdLink(peer.PID, 0)
	if !strings.HasPrefix(tty, "/dev/pts/") || pr.fdLink(peer.PID, 1) != tty || pr.fdLink(peer.PID, 2) != tty {
		return pi, refuseStdio
	}
	if dev, ok := pr.ttyDev(tty); !ok || !sameDev(dev, st.ttyNr) {
		return pi, refuseStdio
	}
	pi.tty = tty
	panes, err := pr.paneTTYs(ctx)
	if err != nil || panes[tty] {
		return pi, refusePaneTTY
	}
	// A popup's pty is one the tmux server opened: it holds the master
	// side. A pty claude (or a program it runs) made is not.
	if n, err := strconv.Atoi(strings.TrimPrefix(tty, "/dev/pts/")); err != nil || n < 0 || !pr.holdsPTYMaster(srv, n) {
		return pi, refuseNotServerTTY
	}
	if why := claudeClient(ctx, pr, ix); why != "" {
		return pi, why
	}
	if !ix.cfg.allowNested && d.nestedClient(ctx, pr, ix) {
		return pi, refuseNested
	}
	return pi, ""
}

// claudeClient says why an attached client of adhoc's tmux server may be
// driven by a session's claude ("" = none is): one running under a
// session claude's process tree or under adhoc's tmux server itself (a
// pane, run-shell or #() job started it: never a human's terminal), or
// carrying a session's or flow's environment. Such a client gets adhoc's
// key bindings and popups on a terminal claude may own, so claude could
// press the key itself and read the popup's code. Whatever allow_nested
// says.
func claudeClient(ctx context.Context, pr winProc, ix *winIndex) string {
	pids, err := pr.clientPIDs(ctx)
	if err != nil {
		return refuseClients
	}
	for _, pid := range pids {
		for p, n := pid, 0; p > 1 && n < 64; n++ {
			if sid, ok := ix.claudePIDs[p]; ok {
				return fmt.Sprintf("%s (under claude pid %d, session %s)", refuseClaudeClient, p, short(sid))
			}
			if p == ix.serverPID && ix.serverPID > 1 {
				return refuseClaudeClient + " (started by adhoc's own tmux server)"
			}
			s, ok := pr.stat(p)
			if !ok {
				break
			}
			p = s.ppid
		}
		for _, kv := range pr.environ(pid) {
			name, _, _ := strings.Cut(kv, "=")
			if name == "ADHOC_SID" || name == "ADHOC_FLOW" {
				return refuseClaudeClient + " (it has a session's environment)"
			}
		}
	}
	return ""
}

// nestedClient reports whether an attached client runs inside another
// tmux or screen: $TMUX naming another server or $STY in its environment,
// or a tmux or screen process among its ancestors.
func (d *Daemon) nestedClient(ctx context.Context, pr winProc, ix *winIndex) bool {
	pids, err := pr.clientPIDs(ctx)
	if err != nil {
		return true
	}
	for _, pid := range pids {
		for _, kv := range pr.environ(pid) {
			name, val, _ := strings.Cut(kv, "=")
			switch name {
			case "STY":
				if val != "" {
					return true
				}
			case "TMUX":
				sock, _, _ := strings.Cut(val, ",")
				if val != "" && filepath.Base(sock) != ix.sockName {
					return true
				}
			}
		}
		st, ok := pr.stat(pid)
		for p, n := st.ppid, 0; ok && p > 1 && n < 32; n++ {
			if p != ix.serverPID {
				if b := pr.exeBase(p); b == "tmux" || b == "screen" || strings.HasPrefix(b, "tmux:") {
					return true
				}
			}
			s, ok2 := pr.stat(p)
			if !ok2 {
				break
			}
			p = s.ppid
		}
	}
	return false
}

// sameDev compares a stat st_rdev with a /proc stat tty_nr: both decode to
// major and minor the same way (Linux new_encode_dev).
func sameDev(rdev, ttyNr uint64) bool {
	maj := func(d uint64) uint64 { return (d >> 8) & 0xfff }
	minr := func(d uint64) uint64 { return (d & 0xff) | ((d >> 12) & 0xfff00) }
	return maj(rdev) == maj(ttyNr) && minr(rdev) == minr(ttyNr)
}

// procWin is the /proc and tmux implementation of winProc.
type procWin struct{ d *Daemon }

func (procWin) stat(pid int) (procStat, bool) {
	if pid <= 0 {
		return procStat{}, false
	}
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return procStat{}, false
	}
	i := bytes.LastIndexByte(b, ')')
	if i < 0 {
		return procStat{}, false
	}
	f := strings.Fields(string(b[i+1:]))
	if len(f) <= 19 {
		return procStat{}, false
	}
	ppid, _ := strconv.Atoi(f[1])
	tty, _ := strconv.ParseUint(f[4], 10, 64)
	return procStat{ppid: ppid, ttyNr: tty, start: f[19]}, true
}

func (procWin) isAdhoc(pid int, exe string) bool {
	a, err := os.Stat("/proc/" + strconv.Itoa(pid) + "/exe")
	if err != nil || exe == "" {
		return false
	}
	b, err := os.Stat(exe)
	return err == nil && os.SameFile(a, b)
}

func (procWin) exeBase(pid int) string {
	l, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/exe")
	if err != nil {
		return ""
	}
	return filepath.Base(strings.TrimSuffix(l, " (deleted)"))
}

func (procWin) cmdline(pid int) []string {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	if err != nil {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(b), "\x00"), "\x00")
}

func (procWin) environ(pid int) []string {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/environ")
	if err != nil {
		// Unreadable: count it as carrying everything denied.
		return []string{"ADHOC_SID=?", "STY=?"}
	}
	return strings.Split(strings.TrimSuffix(string(b), "\x00"), "\x00")
}

func (procWin) fdLink(pid, fd int) string {
	l, _ := os.Readlink("/proc/" + strconv.Itoa(pid) + "/fd/" + strconv.Itoa(fd))
	return l
}

func (procWin) ttyDev(path string) (uint64, bool) {
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil {
		return 0, false
	}
	return uint64(st.Rdev), true
}

func (procWin) holdsPTYMaster(pid, n int) bool {
	dir := "/proc/" + strconv.Itoa(pid) + "/fd"
	ents, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	want := "tty-index:\t" + strconv.Itoa(n) + "\n"
	for _, e := range ents {
		l, err := os.Readlink(dir + "/" + e.Name())
		if err != nil || (l != "/dev/ptmx" && l != "/dev/pts/ptmx") {
			continue
		}
		b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/fdinfo/" + e.Name())
		if err == nil && strings.Contains(string(b), want) {
			return true
		}
	}
	return false
}

func (p procWin) paneTTYs(ctx context.Context) (map[string]bool, error) {
	// A dead pane (remain-on-exit) still reports the tty it had, whose
	// number a new pty (a popup's) may reuse: only live panes count.
	out, err := p.d.tm.Run(ctx, "list-panes", "-a", "-F", "#{pane_dead} #{pane_tty}")
	if err != nil {
		return nil, err
	}
	m := map[string]bool{}
	for _, l := range strings.Split(out, "\n") {
		dead, tty, ok := strings.Cut(strings.TrimSpace(l), " ")
		if ok && dead != "1" && tty != "" {
			m[tty] = true
		}
	}
	return m, nil
}

func (p procWin) clientPIDs(ctx context.Context) ([]int, error) {
	out, err := p.d.tm.Run(ctx, "list-clients", "-F", "#{client_pid} #{client_control_mode}")
	if err != nil {
		return nil, err
	}
	var pids []int
	for _, l := range strings.Split(out, "\n") {
		f := strings.Fields(l)
		if len(f) == 0 {
			continue
		}
		if len(f) > 1 && f[1] == "1" {
			continue
		}
		if n, err := strconv.Atoi(f[0]); err == nil && n > 1 {
			pids = append(pids, n)
		}
	}
	return pids, nil
}
