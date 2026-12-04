package daemon

// This file holds the v0.4 UX operations: pin (session.pin), manual
// reorder within the pinned or unpinned group (session.move), the session
// shown after the shown one is killed, the runtime theme switch (ui.theme:
// persisted in the store, tmux restyled with tmux.RenderStyles and
// source-file, pushed in Snapshot.Theme) and the key table from [keys].
// Functions on the Daemon run with d.mu held.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/doctor"
	"github.com/ChahwanSong/adhoc/internal/status"
	"github.com/ChahwanSong/adhoc/internal/store"
	"github.com/ChahwanSong/adhoc/internal/tmux"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

const (
	// kvTheme is the theme chosen at runtime (ui.theme); kvThemeConfig is
	// the config's ui.theme at that moment, so a later edit of
	// config.toml takes over again (ActiveTheme).
	kvTheme       = "ui/theme"
	kvThemeConfig = "ui/theme_config"
	// stylesFile (in DataDir) holds the rendered theme lines that
	// ui.theme sources into the running tmux server.
	stylesFile = "tmux-styles.conf"
)

// ActiveTheme returns the name of the theme in effect for the configured
// ui.theme cfgTheme: the last runtime switch persisted in st, unless
// config.toml's ui.theme changed since that switch (then the config wins
// again), else cfgTheme. Unknown names resolve like theme.ByName. st may be
// nil (no database yet).
func ActiveTheme(ctx context.Context, st *store.Store, cfgTheme string) string {
	cfgName := theme.ByName(cfgTheme).Name
	if st == nil {
		return cfgName
	}
	name, err := st.GetKV(ctx, kvTheme)
	if err != nil {
		return cfgName
	}
	if at, err := st.GetKV(ctx, kvThemeConfig); err != nil || at != cfgTheme {
		return cfgName
	}
	if th, ok := theme.Lookup(name); ok {
		return th.Name
	}
	return cfgName
}

// loadTheme sets d.theme at startup (ActiveTheme) and drops a runtime
// choice the config has since overridden. When a runtime choice is in
// effect the tmux styles are re-applied, in case the server was started
// from a conf with the configured theme.
func (d *Daemon) loadTheme(ctx context.Context) {
	d.theme = ActiveTheme(ctx, d.st, d.cfg.UI.Theme)
	cfgName := theme.ByName(d.cfg.UI.Theme).Name
	if d.theme == cfgName {
		if _, err := d.st.GetKV(ctx, kvTheme); err == nil {
			d.deleteKV(ctx, kvTheme)
			d.deleteKV(ctx, kvThemeConfig)
		}
		return
	}
	if err := d.applyStyles(ctx, theme.ByName(d.theme)); err != nil {
		d.log.Printf("theme %s: %v", d.theme, err)
	}
}

// setTheme switches the colour theme: tmux is restyled first (an error
// leaves everything as it was), then the choice is persisted and the next
// snapshot carries it, which the sidebar, placeholder and popups re-render
// with. Choosing the configured theme drops the runtime override.
func (d *Daemon) setTheme(ctx context.Context, name string) error {
	th, ok := theme.Lookup(name)
	if !ok {
		return fmt.Errorf("unknown theme %q (themes: %s)", strings.TrimSpace(name), strings.Join(theme.Names(), ", "))
	}
	if err := d.applyStyles(ctx, th); err != nil {
		return err
	}
	d.theme = th.Name
	if th.Name == theme.ByName(d.cfg.UI.Theme).Name {
		d.deleteKV(ctx, kvTheme)
		d.deleteKV(ctx, kvThemeConfig)
	} else {
		for k, v := range map[string]string{kvTheme: th.Name, kvThemeConfig: d.cfg.UI.Theme} {
			if err := d.st.SetKV(ctx, k, v); err != nil {
				d.log.Printf("persist theme: %v", err)
			}
		}
	}
	d.log.Printf("theme switched to %s", th.Name)
	return nil
}

// applyStyles renders the theme lines of the tmux.conf for th into
// DataDir/tmux-styles.conf and sources it: the status line, borders,
// popups and messages restyle on every attached client, while options,
// hooks and bindings stay untouched.
func (d *Daemon) applyStyles(ctx context.Context, th theme.Theme) error {
	conf, err := tmux.RenderStyles(tmux.ConfData{Colors: th.TmuxColors(), Bindings: d.bindings})
	if err != nil {
		return err
	}
	dir := d.p.DataDir
	if dir == "" {
		dir = filepath.Dir(d.p.TmuxConf)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("theme: %w", err)
	}
	path := filepath.Join(dir, stylesFile)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(conf), 0o644); err != nil {
		return fmt.Errorf("theme: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("theme: %w", err)
	}
	if _, err := d.tm.Run(ctx, "source-file", path); err != nil {
		return fmt.Errorf("theme: restyle tmux: %w", err)
	}
	return nil
}

// pin pins or unpins a session. Pinned sessions come first in the stable
// order. A newly pinned session goes to the end of the pinned group and an
// unpinned one to the top of the rest, so it moves as little as possible
// on screen.
func (d *Daemon) pin(ctx context.Context, id string, pinned bool) error {
	s, err := d.resolve(id)
	if err != nil {
		return err
	}
	if s.rec.Pinned == pinned {
		return nil
	}
	order, found := 0, false
	for _, x := range d.sessions {
		if x == s || x.rec.Pinned != pinned {
			continue
		}
		switch {
		case !found:
			order, found = x.rec.SortOrder, true
		case pinned:
			order = max(order, x.rec.SortOrder)
		default:
			order = min(order, x.rec.SortOrder)
		}
	}
	if found {
		if pinned {
			s.rec.SortOrder = order + 1
		} else {
			s.rec.SortOrder = order - 1
		}
	}
	s.rec.Pinned = pinned
	d.save(ctx, s)
	d.sortSessions()
	return nil
}

// move moves a session delta places (negative = up) within its group
// (pinned or unpinned), stopping at the group's ends. The group's sort
// orders are redistributed over the new order (made strictly increasing
// first, in case old rows share one) and stored in one transaction.
func (d *Daemon) move(ctx context.Context, id string, delta int) error {
	s, err := d.resolve(id)
	if err != nil {
		return err
	}
	var group []*session
	for _, x := range d.sessions {
		if x.rec.Pinned == s.rec.Pinned {
			group = append(group, x)
		}
	}
	i := slices.Index(group, s)
	j := min(max(i+delta, 0), len(group)-1)
	if i < 0 || i == j {
		return nil
	}
	orders := make([]int, len(group))
	for k, x := range group {
		orders[k] = x.rec.SortOrder
		if k > 0 && orders[k] <= orders[k-1] {
			orders[k] = orders[k-1] + 1
		}
	}
	moved := slices.Insert(slices.Delete(slices.Clone(group), i, i+1), j, s)
	changes := map[string]int{}
	for k, x := range moved {
		if x.rec.SortOrder != orders[k] {
			changes[x.rec.ID] = orders[k]
		}
	}
	if err := d.st.SetSortOrders(ctx, changes); err != nil {
		return err
	}
	for k, x := range moved {
		x.rec.SortOrder = orders[k]
	}
	d.sortSessions()
	return nil
}

// neighbour is the session to show after s (the shown one) is killed: the
// next showable session in the stable order, else the previous one, else
// nil (the placeholder). Showable means show can display it: it has a pane
// (an exited one too) or show starts it (suspended or queued). Sessions
// in avoid (about to be killed with s, v0.10.5) are never picked.
func (d *Daemon) neighbour(s *session, avoid map[*session]bool) *session {
	i := slices.Index(d.sessions, s)
	if i < 0 {
		return nil
	}
	showable := func(x *session) bool { return !avoid[x] && (!x.missing || awaitingLaunch(x)) }
	for k := i + 1; k < len(d.sessions); k++ {
		if showable(d.sessions[k]) {
			return d.sessions[k]
		}
	}
	for k := i - 1; k >= 0; k-- {
		if showable(d.sessions[k]) {
			return d.sessions[k]
		}
	}
	return nil
}

// shownAfterKill finishes showing nb after the killed session's swap
// chain: a pane already in the slot is recorded as shown (and seen); a
// session without a pane is started and shown (best effort: the
// placeholder stays on failure).
func (d *Daemon) shownAfterKill(ctx context.Context, nb *session) {
	if nb == nil {
		return
	}
	if d.isShown(nb) {
		d.recordShown(ctx, nb)
		if next := status.MarkSeen(nb.info); !next.Equal(nb.info) {
			nb.info = next
			d.save(ctx, nb)
		}
		return
	}
	if err := d.show(ctx, nb); err != nil {
		d.log.Printf("show %s after kill: %v", short(nb.rec.ID), err)
	}
}

// reload implements daemon.reload: it re-reads config.toml's ui.theme,
// [keys], [orchestration] (the protocol injected from the next prompt
// on) and [worktree] (the next worktree session). The launcher calls it
// right after re-sourcing tmux.conf, rendered
// from the same file, on a running server, so the theme the UIs draw with
// (Snapshot.Theme), their key hints (Snapshot.Keys) and the exited-pane
// resume hint agree with tmux again without a daemon restart. A config
// that does not parse counts as the defaults, as it does for the launcher.
// Other settings still take effect when the daemon restarts.
func (d *Daemon) reload(ctx context.Context) error {
	cfg, err := config.Load(d.p.ConfigFile)
	if err != nil {
		d.log.Printf("reload: %v (using defaults)", err)
	}
	d.cfg.UI.Theme = cfg.UI.Theme
	d.cfg.Keys = cfg.Keys
	// The orchestration protocol applies from the next prompt.
	d.cfg.Orchestration = cfg.Orchestration
	// Where the next worktree session's worktree goes.
	d.cfg.Worktree = cfg.Worktree
	// The maintenance window's limits and coverable patterns (open windows
	// close at the next tick when it is disabled). A file that does not
	// parse keeps the previous [guard] section: its defaults would turn
	// windows back on after enable = false.
	if err == nil {
		d.cfg.Guard = cfg.Guard
	} else {
		d.log.Printf("reload: keeping the previous [guard] settings")
	}
	d.loadProtocol()
	bindings, keyErrs := tmux.Bindings(cfg.Keys, d.adhocBin)
	d.bindings = bindings
	if problems := doctor.ConfigProblems(cfg, keyErrs); !slices.Equal(problems, d.problems) {
		d.problems = problems
		d.logConfigProblems(problems)
	}
	d.loadTheme(ctx)
	d.log.Printf("config reloaded (theme %s)", d.theme)
	return nil
}

// logConfigProblems logs the configuration problems skipped at startup
// ([keys] entries, config warnings, unknown theme), once per daemon.
func (d *Daemon) logConfigProblems(problems []string) {
	for _, p := range problems {
		d.log.Printf("config: %s", p)
	}
}
