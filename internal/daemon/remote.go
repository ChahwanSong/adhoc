package daemon

// This file holds the remote-node inventory of the Hosts tab (spec §6.12,
// v0.7): the hosts loop re-reads the ssh config and hosts.toml when their
// mtimes change (and at every probe), TCP-probes every host's ssh port on
// a schedule (remote.ProbeEach: every 30 s, at most 16 dials in flight, 3 s
// each; results are published while a round runs), keeps
// <StateDir>/hosts-cache.json up to date for the PreToolUse guard and
// hands the status loop ready-made rpc.HostViews.
//
// Concurrency: the loop never takes d.mu; it publishes through hostsState
// (its own mutex, taken after d.mu by buildSnapshot, never before) and
// kicks the status loop, which publishes the snapshot.

import (
	"context"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/ChahwanSong/adhoc/internal/remote"
	"github.com/ChahwanSong/adhoc/internal/rpc"
)

const (
	// hostsStatInterval is how often the hosts loop stats the inventory
	// files for changes.
	hostsStatInterval = 2 * time.Second
	// maxHostNotes caps HostView.Notes (runes): the sidebar shows one line.
	maxHostNotes = 200
	// hostsCacheRefresh is how often an unchanged inventory is written to
	// the hosts cache again (at the next reload: every probe round).
	hostsCacheRefresh = 20 * time.Second
)

// probeFlushEvery is how often results of a running probe round are
// published: a round over many SYN-dropping hosts lasts several timeouts
// (100 of them: about 21 s), the reachable hosts show up meanwhile.
const probeFlushEvery = 500 * time.Millisecond

// probeFunc is remote.ProbeEach's signature (tests replace it).
type probeFunc func(ctx context.Context, hosts []remote.Host, concurrency int, timeout time.Duration, each func(string, remote.Reach)) map[string]remote.Reach

// hostsState is the inventory and its reachability, shared by the hosts
// loop (writer) and buildSnapshot (reader).
type hostsState struct {
	mu     sync.Mutex
	loaded bool // an inventory was read at least once
	inv    remote.Inventory
	err    string // why the last (re)load failed; "" when it worked
	reach  map[string]remote.Reach
	views  []rpc.HostView // rebuilt by rebuildLocked; never modified in place
	groups []rpc.HostGroup

	refresh chan struct{} // cap 1: reload and probe now
	sources []string      // the inventory files, "~"-shortened (set once by the loop)

	// Settings (set before the loop starts).
	interval    time.Duration
	statEvery   time.Duration // how often the inventory files are stat'ed
	concurrency int
	timeout     time.Duration
	probe       probeFunc
	flushEvery  time.Duration // how often a running round's results are published
}

func newHostsState() *hostsState {
	return &hostsState{
		reach:       map[string]remote.Reach{},
		refresh:     make(chan struct{}, 1),
		interval:    remote.DefaultProbeInterval,
		statEvery:   hostsStatInterval,
		concurrency: remote.DefaultProbeConcurrency,
		timeout:     remote.DefaultProbeTimeout,
		probe:       remote.ProbeEach,
		flushEvery:  probeFlushEvery,
	}
}

// kick asks the hosts loop to reload and probe now.
func (h *hostsState) kick() {
	select {
	case h.refresh <- struct{}{}:
	default:
	}
}

// hosts returns the current inventory hosts (shared; do not modify).
func (h *hostsState) hosts() []remote.Host {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.inv.Hosts
}

// lookup resolves name like ssh does (remote.FindHost): an inventory host,
// or a valid alias ssh resolves itself.
func (h *hostsState) lookup(name string) (remote.Host, bool) {
	return remote.FindHost(h.hosts(), name)
}

// sourceList returns the inventory file names for a snapshot (shared).
func (h *hostsState) sourceList() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sources
}

// snapshot returns the host views, groups and load error for a snapshot.
// The slices are shared and must not be modified.
func (h *hostsState) snapshot() ([]rpc.HostView, []rpc.HostGroup, string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.views, h.groups, h.err
}

// setInventory installs a freshly loaded inventory, dropping the probe
// results of hosts that left it or whose address, port or proxy changed.
// It reports whether what a snapshot shows (host views, groups, the load
// error) changed.
func (h *hostsState) setInventory(inv remote.Inventory) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	hadErr := h.err != ""
	if h.loaded && reflect.DeepEqual(h.inv, inv) {
		h.err = ""
		return hadErr
	}
	prevViews, prevGroups := h.views, h.groups
	old := map[string]remote.Host{}
	for _, x := range h.inv.Hosts {
		old[x.Name] = x
	}
	keep := map[string]remote.Reach{}
	for _, x := range inv.Hosts {
		if o, ok := old[x.Name]; ok && o.Address == x.Address && o.Port == x.Port && o.Proxy == x.Proxy {
			if r, ok := h.reach[x.Name]; ok {
				keep[x.Name] = r
			}
		}
	}
	h.inv, h.reach, h.err, h.loaded = inv, keep, "", true
	h.rebuildLocked()
	return hadErr || !reflect.DeepEqual(prevViews, h.views) || !reflect.DeepEqual(prevGroups, h.groups)
}

// setError records a failed reload; the last good inventory stays.
func (h *hostsState) setError(msg string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.err == msg {
		return false
	}
	h.err = msg
	return true
}

// setReach merges probe results.
func (h *hostsState) setReach(r map[string]remote.Reach) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, x := range h.inv.Hosts {
		if v, ok := r[x.Name]; ok && v.Err != remote.ReachCanceled {
			h.reach[x.Name] = v
		}
	}
	h.rebuildLocked()
}

// rebuildLocked recomputes views and groups. Callers hold h.mu.
func (h *hostsState) rebuildLocked() {
	views := make([]rpc.HostView, 0, len(h.inv.Hosts))
	// The risk the guard applies: an alias of a critical host (same
	// address and port) shows as critical too.
	effective := remote.ShareCriticalRisk(h.inv.Hosts)
	for i, x := range h.inv.Hosts {
		v := rpc.HostView{
			Name: x.Name, Group: x.Group, Type: x.Type, Vendor: x.Vendor, Risk: effective[i].Risk,
			Address: x.Address, User: x.User, Port: x.Port, Tags: slices.Clone(x.Tags),
			Notes: capRunes(cleanLine(x.Notes), maxHostNotes), Proxy: x.Proxy,
		}
		if r, ok := h.reach[x.Name]; ok {
			v.Reach = &rpc.HostReach{OK: r.OK, Latency: r.Latency, Err: r.Err, At: r.At, Skipped: r.Skipped}
		}
		views = append(views, v)
	}
	groups := make([]rpc.HostGroup, 0, len(h.inv.Groups))
	used := map[string]bool{}
	for _, x := range h.inv.Hosts {
		used[x.Group] = true
	}
	for _, g := range h.inv.Groups {
		if used[g.Name] {
			groups = append(groups, rpc.HostGroup{Name: g.Name, Description: capRunes(cleanLine(g.Description), maxHostNotes)})
		}
	}
	if len(views) == 0 {
		views, groups = nil, nil
	}
	h.views, h.groups = views, groups
}

func capRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// fileStamp identifies one version of a file (missing files included).
type fileStamp struct {
	exists bool
	mod    time.Time
	size   int64
}

func stampOf(path string) fileStamp {
	if path == "" {
		return fileStamp{}
	}
	st, err := os.Stat(path)
	if err != nil {
		return fileStamp{}
	}
	return fileStamp{exists: true, mod: st.ModTime(), size: st.Size()}
}

// hostsLoop keeps d.hosts current until ctx ends: it (re)loads the
// inventory when a file changed, when a refresh is asked for and before
// every probe round (Include'd files are not stat'ed), probes every
// interval, writes the hosts cache when the inventory changed, and kicks
// the status loop after every change.
func (d *Daemon) hostsLoop(ctx context.Context) {
	h := d.hosts
	sshCfg, hostsTOML, err := remote.InventoryPaths(d.p, d.getenv)
	if err != nil {
		if h.setError(err.Error()) {
			d.kickTick()
		}
		d.log.Printf("hosts: %v", err)
		<-ctx.Done()
		return
	}
	h.mu.Lock()
	h.sources = nil
	for _, f := range []string{sshCfg, hostsTOML} {
		if f == "" {
			continue
		}
		if d.p.Home != "" && strings.HasPrefix(f, d.p.Home+"/") {
			f = "~" + f[len(d.p.Home):]
		}
		h.sources = append(h.sources, f)
	}
	h.mu.Unlock()
	cacheFile := remote.HostsCacheFile(d.p.StateDir)
	var (
		stamps    [2]fileStamp
		cached    []remote.Host
		wroteOnce bool
		wroteAt   time.Time
		nextProbe time.Time // zero: probe right after the first load
	)
	load := func() bool {
		started := time.Now()
		inv, err := remote.Load(sshCfg, hostsTOML)
		if err != nil {
			msg := oneLine(err.Error())
			if h.setError(msg) {
				d.log.Printf("hosts: %s (keeping the last good inventory)", msg)
				return true
			}
			return false
		}
		changed := h.setInventory(inv)
		// Rewritten when the inventory changed, and refreshed at least
		// every hostsCacheRefresh so the guard (which trusts a cache for
		// a minute) keeps using it instead of loading the files itself.
		if !wroteOnce || !reflect.DeepEqual(cached, inv.Hosts) || time.Since(wroteAt) >= hostsCacheRefresh {
			if err := remote.WriteHostsCacheAt(cacheFile, inv.Hosts, started); err != nil {
				d.logOnce("hosts: write %s: %v", cacheFile, err)
			} else {
				cached, wroteOnce, wroteAt = inv.Hosts, true, time.Now()
			}
		}
		if changed {
			d.log.Printf("hosts: inventory has %d hosts", len(inv.Hosts))
		}
		return changed
	}
	stat := time.NewTicker(h.statEvery)
	defer stat.Stop()
	force := true
	for {
		now := time.Now()
		cur := [2]fileStamp{stampOf(sshCfg), stampOf(hostsTOML)}
		probeDue := !now.Before(nextProbe)
		changed := false
		if force || probeDue || cur != stamps {
			stamps = cur
			changed = load()
		}
		if changed || force || probeDue {
			if hosts := h.hosts(); len(hosts) > 0 {
				if !d.probeRound(ctx, hosts) {
					return
				}
				changed = true
			}
			nextProbe = time.Now().Add(h.interval)
		}
		if changed {
			d.kickTick()
		}
		force = false
		select {
		case <-ctx.Done():
			return
		case <-stat.C:
		case <-h.refresh:
			force = true
		}
	}
}

// probeRound probes hosts once and merges the results, publishing those
// already known every flushEvery while the round runs (a host that drops
// SYNs holds its dial slot for the whole timeout). No lock is held while
// dialing. It reports false when ctx ended.
func (d *Daemon) probeRound(ctx context.Context, hosts []remote.Host) bool {
	h := d.hosts
	var (
		mu      sync.Mutex
		pending = map[string]remote.Reach{}
	)
	done := make(chan map[string]remote.Reach, 1)
	go func() {
		done <- h.probe(ctx, hosts, h.concurrency, h.timeout, func(name string, r remote.Reach) {
			mu.Lock()
			pending[name] = r
			mu.Unlock()
		})
	}()
	flush := time.NewTicker(h.flushEvery)
	defer flush.Stop()
	for {
		select {
		case r := <-done:
			if ctx.Err() != nil {
				return false
			}
			h.setReach(r)
			return true
		case <-flush.C:
			mu.Lock()
			batch := pending
			pending = map[string]remote.Reach{}
			mu.Unlock()
			if len(batch) > 0 {
				h.setReach(batch)
				d.kickTick()
			}
		}
	}
}

// hostsRefresh handles hosts.refresh: reload and probe soon.
func (d *Daemon) hostsRefresh() { d.hosts.kick() }

// focusTab focuses the sidebar on a tab (M-h: rpc.FocusHosts): the
// snapshot names the tab and bumps TabSeq, which the sidebar follows.
func (d *Daemon) focusTab(ctx context.Context, target string) error {
	if err := d.setFocus(ctx, rpc.FocusSidebar); err != nil {
		return err
	}
	switch target {
	case rpc.FocusHosts:
		d.tab = rpc.TabHosts
	case rpc.FocusFlows:
		d.tab = rpc.TabFlows
	case rpc.FocusReports:
		d.tab = rpc.TabReports
	default:
		d.tab = rpc.TabSessions
	}
	d.tabSeq++
	return nil
}

// hostViews returns the snapshot's host views with the SSH window states
// overlaid, the groups and the inventory error. Callers hold d.mu.
//
// SSH windows of hosts not in the inventory get a row of their own in
// group rpc.GroupOpenWindows, so they can be shown and closed from the
// Hosts tab. A window that connects or disconnects triggers a probe
// round, so the reachability column never contradicts it for long.
func (d *Daemon) hostViews() ([]rpc.HostView, []rpc.HostGroup, string) {
	views, groups, err := d.hosts.snapshot()
	wins := d.sshPanes()
	states := make(map[string]string, len(wins))
	for h, p := range wins {
		if !p.Dead {
			states[h] = sshPaneState(p)
		}
	}
	if !maps.Equal(states, d.sshSeen) {
		if len(d.sshSeen) > 0 || len(states) > 0 {
			d.hosts.kick()
		}
		d.sshSeen = states
	}
	if len(states) == 0 {
		return views, groups, err
	}
	out := slices.Clone(views)
	known := make(map[string]bool, len(out))
	for i := range out {
		known[out[i].Name] = true
		if st, ok := states[out[i].Name]; ok {
			out[i].SSH = sshShownState(st, out[i].Reach)
		}
	}
	var extra []string
	for h := range states {
		if !known[h] {
			extra = append(extra, h)
		}
	}
	if len(extra) > 0 {
		slices.Sort(extra)
		for _, h := range extra {
			out = append(out, rpc.HostView{Name: h, Group: rpc.GroupOpenWindows, Type: remote.TypeLinux,
				Risk: remote.RiskNormal, Address: h, SSH: states[h]})
		}
		groups = append(slices.Clone(groups), rpc.HostGroup{Name: rpc.GroupOpenWindows,
			Description: "SSH windows of hosts that are not in the inventory"})
	}
	return out, groups, err
}

// cleanLine puts configuration text on one line without control
// characters (they become spaces, runs of spaces collapse).
func cleanLine(s string) string {
	return oneLine(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s))
}
