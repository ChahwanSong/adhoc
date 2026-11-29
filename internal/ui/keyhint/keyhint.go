// Package keyhint names the global keys in effect for the UIs' key hints
// (sidebar footer, placeholder, grid tiles, palette): the daemon's
// Snapshot.Keys, built from [keys], or the defaults of tmux.Actions before
// a snapshot arrives.
package keyhint

import "github.com/ChahwanSong/adhoc/internal/tmux"

// defaults maps every global action to its first default key.
var defaults = func() map[string]string {
	m := map[string]string{}
	for _, a := range tmux.Actions() {
		if len(a.Keys) > 0 {
			m[a.Name] = a.Keys[0]
		}
	}
	return m
}()

// Global returns the key that hints name for the global action (a
// tmux.Actions name: "palette", "next", "jump1", ...) from bound, the
// daemon's Snapshot.Keys, so [keys] overrides show up. A nil bound (no
// snapshot yet, or an older daemon) means the default keys. "" means the
// action is unbound: its hint is left out.
func Global(bound map[string]string, action string) string {
	if bound == nil {
		return defaults[action]
	}
	return bound[action]
}

// Pair joins the keys of two related actions for one hint ("M-j / M-k"),
// or returns the one that is bound, or "".
func Pair(bound map[string]string, a, b, sep string) string {
	ka, kb := Global(bound, a), Global(bound, b)
	switch {
	case ka != "" && kb != "":
		return ka + sep + kb
	case ka != "":
		return ka
	}
	return kb
}

// Jumps is the hint for the nine jump actions: "M-1 … M-9" when the first
// and the last are bound (with ellipsis between them), else the first
// bound one, else "".
func Jumps(bound map[string]string, ellipsis string) string {
	first, last := Global(bound, "jump1"), Global(bound, "jump9")
	switch {
	case first != "" && last != "":
		return first + " " + ellipsis + " " + last
	case first != "":
		return first
	}
	return last
}
