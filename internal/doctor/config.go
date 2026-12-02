package doctor

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/ChahwanSong/adhoc/internal/config"
	"github.com/ChahwanSong/adhoc/internal/orchestrate"
	"github.com/ChahwanSong/adhoc/internal/remote"
	"github.com/ChahwanSong/adhoc/internal/tmux"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

// ConfigProblems lists the configuration problems adhoc skips instead of
// failing on: entries config.Load ignored (cfg.Warnings), the [keys]
// problems keyErrs from tmux.Bindings, an unknown ui.theme and an
// orchestration.protocol_file that cannot be used (the built-in protocol is
// injected instead). The launcher prints them, the daemon logs them and
// doctor reports them (checks "keys", "theme" and "config").
func ConfigProblems(cfg config.Config, keyErrs []error) []string {
	ws := append([]string(nil), cfg.Warnings...)
	ws = append(ws, remote.VendorConfigWarnings(cfg.Remote.Vendors)...)
	for _, err := range keyErrs {
		ws = append(ws, err.Error())
	}
	if msg := themeProblem(cfg.UI.Theme); msg != "" {
		ws = append(ws, msg)
	}
	if _, err := orchestrate.Load(cfg.Orchestration.MaxParallel, cfg.Orchestration.ProtocolFile); err != nil {
		ws = append(ws, "[orchestration] "+err.Error())
	}
	return ws
}

func themeProblem(name string) string {
	if _, ok := theme.Lookup(name); ok {
		return ""
	}
	return fmt.Sprintf("[ui] theme %q is unknown (using %s; themes: %s)",
		name, theme.DefaultName, strings.Join(theme.Names(), ", "))
}

// keysWarning reports whether a config.Load warning is about [keys]
// (checkKeys); the others belong to checkConfig.
func keysWarning(w string) bool { return strings.HasPrefix(w, "[keys]") }

// checkKeys validates the [keys] table the way the launcher binds it:
// unknown actions, malformed, reserved and doubly claimed keys (skipped)
// and keys that shadow a Claude Code or Windows Terminal shortcut (bound
// anyway) are warnings, as are [keys] entries config.Load skipped.
func checkKeys(_ context.Context, r *runner) Check {
	cfg := r.env.Config
	bindings, errs := tmux.Bindings(cfg.Keys, "adhoc")
	var skipped, shadowing []string
	for _, w := range cfg.Warnings {
		if keysWarning(w) {
			skipped = append(skipped, w)
		}
	}
	for _, err := range errs {
		var ke *tmux.KeyError
		if errors.As(err, &ke) && ke.Bound {
			shadowing = append(shadowing, err.Error())
		} else {
			skipped = append(skipped, err.Error())
		}
	}
	keys := 0
	for _, b := range bindings {
		if !b.Alias {
			keys++
		}
	}
	summary := fmt.Sprintf("%d keys bound (+ Hangul duplicates)", keys)
	if len(cfg.Keys) == 0 {
		summary = "defaults, " + summary
	} else {
		summary = fmt.Sprintf("%d [keys] entries, %s", len(cfg.Keys), summary)
	}
	if len(skipped)+len(shadowing) == 0 {
		return pass(summary)
	}
	hint := "fix [keys] in " + r.tilde(r.env.Paths.ConfigFile) + "; 'adhoc help --popup' (M-/) shows the keys in effect"
	if len(skipped) == 0 {
		hint = "keys that shadow a Claude Code or Windows Terminal shortcut take it away from that program; " + hint
	}
	return warn(strings.Join(append(skipped, shadowing...), "; "), hint)
}

// checkConfig reports the config.Load warnings outside [keys] (checkKeys
// has those): values of [limits], [flow], [reports], [worktree], [guard],
// [remote], [roles] … that adhoc replaced with a default or ignored.
func checkConfig(_ context.Context, r *runner) Check {
	var ws []string
	for _, w := range r.env.Config.Warnings {
		if !keysWarning(w) {
			ws = append(ws, w)
		}
	}
	file := r.tilde(r.env.Paths.ConfigFile)
	if len(ws) == 0 && len(r.env.Config.Deprecated) == 0 {
		return pass(file)
	}
	if len(ws) == 0 {
		// Only old names that still work.
		return warn(strings.Join(r.env.Config.Deprecated, "; "), "rename them in "+file+" (README \"설정 레퍼런스\")")
	}
	hint := "fix the named settings in " + file + " (until then adhoc does what each says: uses the default, the newer setting, or skips the entry; README \"설정 레퍼런스\")"
	if len(r.env.Config.Deprecated) > 0 {
		ws = append(ws, r.env.Config.Deprecated...)
		hint += "; rename the old names, which still work"
	}
	return warn(strings.Join(ws, "; "), hint)
}

// checkTheme reports an unknown ui.theme (adhoc falls back to the default)
// and a theme chosen at runtime that overrides the configured one.
func checkTheme(_ context.Context, r *runner) Check {
	name := r.env.Config.UI.Theme
	if msg := themeProblem(name); msg != "" {
		return warn(msg, "set [ui] theme in "+r.tilde(r.env.Paths.ConfigFile)+", or pick one in the palette (M-x, \"Theme: …\")")
	}
	if active := r.env.Theme; active != "" && active != theme.ByName(name).Name {
		return pass(fmt.Sprintf("%s, chosen at runtime (config: %s; editing ui.theme takes over again)", active, name))
	}
	return pass(name + " (switch at runtime with the palette, M-x)")
}
