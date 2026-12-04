package tmux

import (
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Action is one configurable global (root-table) key action: the name used
// in config.toml's [keys] table, its default keys and a one-line
// description for the help overlay.
type Action struct {
	Name string   // [keys] name, e.g. "next"
	Keys []string // default tmux keys, e.g. ["M-j"]
	Desc string   // e.g. "next session"

	command func(bin string) string // bin is already shell-quoted
}

// Command returns the tmux command bound for the action, with adhocBin as
// the adhoc binary (see Bindings).
func (a Action) Command(adhocBin string) string { return a.command(shellWord(adhocBin)) }

// Popup geometry of the key-bound popups. Percentages clamp to the client,
// so the popups stay usable on small terminals (60x15 gives 48x12).
const (
	popupPalette = "-w 70% -h 60% -T ' commands '"
	popupHelp    = "-w 80% -h 80% -T ' help '"
	popupGit     = "-w 90% -h 85% -T ' git '"
)

// The new-session form is a fixed popupNewW x popupNewH where the client
// has room for it (a percentage of a large terminal leaves most of the
// popup empty), else popupNewSmall of the client.
const (
	popupNewW     = 74
	popupNewH     = 20
	popupNewSmall = "-w 90% -h 90%"
	popupNewTitle = "-T ' new session '"
)

// The maintenance-window popup (v0.11): popupWinW x popupWinH, else
// popupWinSmall of the client.
const (
	popupWinW     = 76
	popupWinH     = 26
	popupWinSmall = "-w 95% -h 95%"
	popupWinTitle = "-T ' maintenance window '"
)

func popup(geometry, sub string) func(string) string {
	return func(bin string) string { return "display-popup -E " + geometry + " '" + bin + " " + sub + "'" }
}

// popupFit opens a w x h popup when the client has room for it (with a
// cell to spare each way), else one sized by small. tmux 3.4 expands no
// formats in display-popup -w/-h and refuses a popup larger than the
// client, so the choice is an if-shell -F format condition (no shell runs).
func popupFit(w, h int, small, title, sub string) func(string) string {
	return func(bin string) string {
		cond := fmt.Sprintf("#{&&:#{e|>=:#{client_width},%d},#{e|>=:#{client_height},%d}}", w+2, h+2)
		big := popup(fmt.Sprintf("-w %d -h %d %s", w, h, title), sub)(bin)
		return "if-shell -F '" + cond + "' { " + big + " } { " + popup(small+" "+title, sub)(bin) + " }"
	}
}

func shell(sub string) func(string) string {
	return func(bin string) string { return runShell(bin + " " + sub) }
}

func fixed(cmd string) func(string) string { return func(string) string { return cmd } }

// actions is the global key table in help/binding order.
//
// Key choices (spec §6.8, docs/research/spikes/status.md). Every default is
// free in Claude Code's defaults and Windows Terminal's defaults; the new
// v0.4 keys were re-checked on 2026-11-29:
//
//   - Claude Code (https://code.claude.com/docs/en/keybindings and
//     .../interactive-mode): default Meta bindings are only Meta+P (model
//     picker), Meta+O (fast mode), Meta+T (thinking), Meta+V (image paste on
//     WSL), Meta+M (mode cycle without VT input), Meta+Up/Down (diff/agent
//     lists) and the readline keys Alt+B/F/D/Y. Meta+X, Meta+/, Meta+?
//     (Alt+Shift+/) and Meta+W are unbound.
//   - Windows Terminal (src/cascadia/TerminalSettingsModel/defaults.json and
//     learn.microsoft.com/windows/terminal/customize-settings/actions): the
//     Alt defaults are alt+enter, alt+space, alt+f4, alt+arrows,
//     alt+shift+arrows, alt+shift+-, alt+shift+plus/=, alt+shift+d and
//     ctrl+alt+1..9/,/left. alt+x, alt+/, alt+shift+/ (M-?) and alt+w are
//     not bound, so they reach tmux.
//   - v0.5 M-a (orchestration toggle, spec §6.6(a)): Meta+A is in neither
//     list above (Claude Code's readline set is Alt+B/F/D/Y; Ctrl+A, not
//     Alt+A, is start of line), and Windows Terminal does not bind alt+a.
//   - v0.6 M-g (git view, spec §6.11): Meta+G is in neither list above
//     (Ctrl+G, not Alt+G, is Claude Code's external editor), and Windows
//     Terminal does not bind alt+g.
//   - v0.7 M-h (Hosts tab, spec §6.8/§6.12), re-checked 2026-11-29 against
//     the same sources: Meta+H is not a Claude Code default (Ctrl+H, not
//     Alt+H, is Backspace; the readline set is Alt+B/F/D/Y), and Windows
//     Terminal binds no alt+h (its Alt defaults are listed above). The
//     Hangul duplicate M-ㅗ follows from HangulKey.
//   - v0.9 M-e (Reports tab, spec §6.13), re-checked 2026-11-30 against
//     the same sources: Meta+E is not a Claude Code default (Ctrl+E, not
//     Alt+E, is end of line; the readline set is Alt+B/F/D/Y) and not a
//     Windows Terminal default (none of its Alt bindings above uses e).
//     The Hangul duplicate is M-ㄷ.
//   - v0.11 M-i (maintenance window, guardwin), re-checked 2026-12-04
//     against the same sources: Meta+I is not a Claude Code default
//     (Ctrl+I, not Alt+I, is Tab; the readline set is Alt+B/F/D/Y), not a
//     Windows Terminal default (none of its Alt bindings above uses i)
//     and not in readline's emacs map. The key only opens the popup,
//     which needs a code only the popup shows. Shift+Tab is not used: it
//     is Claude Code's permission-mode cycle inside the pane. The Hangul
//     duplicate is M-ㅑ.
var actions = []Action{
	{Name: "next", Keys: []string{"M-j"}, Desc: "next session", command: shell("nav next")},
	{Name: "prev", Keys: []string{"M-k"}, Desc: "previous session", command: shell("nav prev")},
	jump(1), jump(2), jump(3), jump(4), jump(5), jump(6), jump(7), jump(8), jump(9),
	{Name: "attention", Keys: []string{"M-u"}, Desc: "next session needing attention", command: shell("nav attention")},
	{Name: "focus", Keys: []string{"M-s"}, Desc: "toggle sidebar / session focus", command: shell("focus toggle")},
	{Name: "new", Keys: []string{"M-n"}, Desc: "new session", command: popupFit(popupNewW, popupNewH, popupNewSmall, popupNewTitle, "form new")},
	{Name: "palette", Keys: []string{"M-x"}, Desc: "command palette", command: popup(popupPalette, "palette")},
	{Name: "help", Keys: []string{"M-/", "M-?"}, Desc: "keys and tips (this help)", command: popup(popupHelp, "help --popup")},
	{Name: "grid", Keys: []string{"M-w"}, Desc: "grid view of up to 4 sessions", command: shell("grid toggle")},
	// v0.5: like resume, it acts on the active tile's session in the grid.
	{Name: "orchestrate", Keys: []string{"M-a"}, Desc: "orchestration on/off for the shown session (from its next prompt)",
		command: shell(`orchestrate toggle "` + FocusedSessionFormat + `"`)},
	// v0.11: the maintenance-window popup of the shown session (the active
	// tile's in the grid; `form window --focused` asks tmux for
	// FocusedSessionFormat like git --popup). The key grants nothing: the
	// popup asks for a code only it shows.
	{Name: "window", Keys: []string{"M-i"}, Desc: "maintenance window of the shown session (asks for a code)",
		command: popupFit(popupWinW, popupWinH, popupWinSmall, popupWinTitle, "form window --focused")},
	// v0.6: the git view of the shown session. tmux 3.4 does not
	// format-expand a popup's command, so `adhoc git --popup` asks tmux for
	// FocusedSessionFormat itself (the active tile's session in the grid).
	{Name: "git", Keys: []string{"M-g"}, Desc: "git status, diff, log, commit and push of the shown session",
		command: popup(popupGit, "git --popup")},
	// v0.7: the sidebar's Hosts tab (remote nodes, spec §6.12), focused.
	{Name: "hosts", Keys: []string{"M-h"}, Desc: "hosts tab: remote nodes, SSH windows, quick exec",
		command: shell("focus hosts")},
	// v0.9: the sidebar's Reports tab (HTML reports, spec §6.13), focused.
	{Name: "reports", Keys: []string{"M-e"}, Desc: "reports tab: HTML reports, open in the browser, local server",
		command: shell("focus reports")},
	// run-shell expands the format: in the grid window it names the
	// active tile's session (a live pane's @adhoc_sid, or the exited
	// session a tile stands in for), elsewhere "" (the shown session).
	{Name: "resume", Keys: []string{"M-r"}, Desc: "resume the shown session (the active tile's in the grid)",
		command: shell(`resume "` + FocusedSessionFormat + `"`)},
	// tmux 3.4 does not format-expand -t, so zoom goes through
	// `run-shell -C`, which expands the format and runs the result. In the
	// grid window it zooms the active tile, elsewhere the slot.
	{Name: "zoom", Keys: []string{"M-z"}, Desc: "zoom the session pane (the active tile in the grid)",
		command: fixed(`run-shell -C 'resize-pane -Z -t "` + ZoomTargetFormat + `"'`)},
	{Name: "detach", Keys: []string{"M-q"}, Desc: "detach (sessions keep running)", command: fixed("detach-client")},
}

// FocusedSessionFormat expands, for the client's active pane, to the session
// id of the active grid tile while the grid window is current (the tiled
// session pane's OptSID, or the OptTileSID of a tile standing in for an
// exited session), and to "" elsewhere, where actions on "the shown
// session" mean the slot's.
const FocusedSessionFormat = "#{?#{==:#{window_id},#{" + OptGridWindow + "}},#{?#{" + OptSID + "},#{" + OptSID + "},#{" + OptTileSID + "}},}"

// ZoomTargetFormat expands to the pane the zoom action toggles: the active
// tile while the grid window is current, else the slot (OptShown).
const ZoomTargetFormat = "#{?#{==:#{window_id},#{" + OptGridWindow + "}},#{pane_id},#{" + OptShown + "}}"

// PrimaryKeys maps every bound action to its first own (non-alias) key,
// the one key hints name. Unbound actions have no entry.
func PrimaryKeys(bs []Binding) map[string]string {
	out := map[string]string{}
	for _, b := range bs {
		if b.Action == "" || b.Alias {
			continue
		}
		if _, ok := out[b.Action]; !ok {
			out[b.Action] = b.Key
		}
	}
	return out
}

func jump(n int) Action {
	s := strconv.Itoa(n)
	return Action{Name: "jump" + s, Keys: []string{"M-" + s}, Desc: "show session " + s, command: shell("nav jump " + s)}
}

// Actions returns the configurable global actions in display order, with
// their default keys.
func Actions() []Action {
	out := slices.Clone(actions)
	for i := range out {
		out[i].Keys = slices.Clone(out[i].Keys)
	}
	return out
}

// KeyError reports a [keys] problem. Bound is true for a warning (the key
// was bound anyway, e.g. it shadows a Claude Code shortcut) and false when
// the entry was ignored.
type KeyError struct {
	Action string // "" for a problem with the table itself
	Key    string
	Reason string
	Bound  bool
}

func (e *KeyError) Error() string {
	var b strings.Builder
	b.WriteString("[keys]")
	if e.Action != "" {
		b.WriteString(" " + e.Action)
		if e.Key != "" {
			fmt.Fprintf(&b, " = %q", e.Key)
		}
	}
	b.WriteString(": " + e.Reason)
	if e.Bound {
		b.WriteString(" (bound anyway)")
	} else if e.Key != "" {
		b.WriteString(" (not bound)")
	}
	return b.String()
}

// reserved keys are never bound: claude's newline (Alt+Enter, also Windows
// Terminal's fullscreen), the escape-sequence introducers Alt+[ (CSI) and
// Alt+] (OSC) that tmux delays or swallows, and Ctrl keys claude cannot
// work without (Ctrl+C/D are hardcoded, Ctrl+M/I/[/H are Enter, Tab,
// Escape and Backspace, Ctrl+J is the portable newline).
var reserved = map[string]string{
	"M-Enter": "Alt+Enter is claude's newline (and Windows Terminal fullscreen)",
	"M-[":     "Alt+[ starts an escape sequence (CSI)",
	"M-]":     "Alt+] starts an escape sequence (OSC)",
	"C-c":     "Ctrl+C is claude's interrupt",
	"C-d":     "Ctrl+D is claude's exit",
	"C-m":     "Ctrl+M is Enter",
	"C-i":     "Ctrl+I is Tab",
	"C-[":     "Ctrl+[ is Escape",
	"C-h":     "Ctrl+H is Backspace",
	"C-j":     "Ctrl+J is claude's newline",
}

// conflicts are keys that can be bound but shadow a Claude Code default or
// are swallowed by Windows Terminal or tmux before adhoc sees them.
var conflicts = map[string]string{
	"M-p": "Claude Code model picker (Meta+P)", "M-o": "Claude Code fast mode (Meta+O)",
	"M-t": "Claude Code thinking toggle (Meta+T)", "M-v": "Claude Code image paste on WSL (Alt+V)",
	"M-m": "Claude Code mode cycle (Meta+M)", "M-b": "Claude Code word left (Alt+B)",
	"M-f": "Claude Code word right (Alt+F)", "M-d": "Claude Code delete word (Alt+D)",
	"M-y":    "Claude Code yank-pop (Alt+Y)",
	"M-Up":   "Windows Terminal pane focus and Claude Code lists (Alt+Up)",
	"M-Down": "Windows Terminal pane focus and Claude Code lists (Alt+Down)",
	"M-Left": "Windows Terminal pane focus (Alt+Left)", "M-Right": "Windows Terminal pane focus (Alt+Right)",
	"M-Space": "Windows Terminal system menu (Alt+Space)", "M-F4": "Windows close window (Alt+F4)",
	"M-Tab":  "OS window switcher (Alt+Tab)",
	"M-S-Up": "Windows Terminal pane resize", "M-S-Down": "Windows Terminal pane resize",
	"M-S-Left": "Windows Terminal pane resize", "M-S-Right": "Windows Terminal pane resize",
	"M-D": "Windows Terminal duplicate pane (Alt+Shift+D)", "M-_": "Windows Terminal split pane (Alt+Shift+-)",
	"M-+": "Windows Terminal split pane (Alt+Shift+Plus)",
	"C-b": "tmux prefix and Claude Code background task (Ctrl+B)", "C-a": "GNU screen prefix / start of line",
	"C-r": "Claude Code history search (Ctrl+R)", "C-o": "Claude Code transcript (Ctrl+O)",
	"C-t": "Claude Code to-do list (Ctrl+T)", "C-s": "Claude Code stash (Ctrl+S)",
	"C-g": "Claude Code external editor (Ctrl+G)", "C-l": "Claude Code redraw (Ctrl+L)",
	"C-v": "Claude Code image paste (Ctrl+V)", "C-x": "Claude Code chord prefix (Ctrl+X)",
	"C-e": "end of line in claude's input", "C-_": "Claude Code undo (Ctrl+_)",
	"C-z": "suspend (SIGTSTP)",
}

// namedKeys are tmux's key names (key-string.c), keyed by lower case, with
// the canonical spelling.
var namedKeys = func() map[string]string {
	m := map[string]string{}
	for _, k := range []string{"Up", "Down", "Left", "Right", "Home", "End", "Insert", "Delete",
		"IC", "DC", "PageUp", "PageDown", "PgUp", "PgDn", "PPage", "NPage", "Tab", "BTab",
		"Space", "BSpace", "Enter", "Escape"} {
		m[strings.ToLower(k)] = k
	}
	for i := 1; i <= 12; i++ {
		k := "F" + strconv.Itoa(i)
		m[strings.ToLower(k)] = k
	}
	return m
}()

// ParseKey validates a tmux key name for a root-table binding and returns
// its canonical spelling (modifiers "C-", "M-", "S-" in that order, named
// keys as tmux spells them). Keys must carry Ctrl or Alt, except function
// keys: a bare key would stop that character reaching claude.
func ParseKey(key string) (string, error) {
	rest := strings.TrimSpace(key)
	if rest == "" {
		return "", fmt.Errorf("empty key")
	}
	var ctrl, meta, shift bool
	for len(rest) > 2 && rest[1] == '-' {
		switch rest[0] {
		case 'C', 'c':
			ctrl = true
		case 'M', 'm':
			meta = true
		case 'S', 's':
			shift = true
		default:
			return "", fmt.Errorf("unknown modifier %q in %q", rest[:2], key)
		}
		rest = rest[2:]
	}
	base, function := "", false
	if n, ok := namedKeys[strings.ToLower(rest)]; ok {
		base, function = n, n[0] == 'F' && len(n) > 1
	} else if r, size := utf8.DecodeRuneInString(rest); size == len(rest) && r != utf8.RuneError &&
		unicode.IsGraphic(r) && !unicode.IsSpace(r) {
		base = rest
		if ctrl && r < utf8.RuneSelf && unicode.IsLetter(r) {
			base = strings.ToLower(base) // C-J is C-j to a terminal
		}
	} else {
		return "", fmt.Errorf("unknown key %q", key)
	}
	if !ctrl && !meta && !function {
		return "", fmt.Errorf("key %q needs a C- or M- modifier (it would stop the key reaching claude)", key)
	}
	var b strings.Builder
	if ctrl {
		b.WriteString("C-")
	}
	if meta {
		b.WriteString("M-")
	}
	if shift {
		b.WriteString("S-")
	}
	b.WriteString(base)
	return b.String(), nil
}

// ReservedKey reports why key (canonical, see ParseKey) is never bound, or
// "" if it may be. Any Alt combination of Enter, [ or ] is reserved.
func ReservedKey(key string) string {
	if r, ok := reserved[key]; ok {
		return r
	}
	if mods, base := splitMods(key); strings.Contains(mods, "M-") {
		if r, ok := reserved["M-"+base]; ok {
			return r
		}
	}
	return ""
}

// KeyConflict names the Claude Code, Windows Terminal or tmux shortcut that
// key (canonical) shadows or loses to, or "" if none is known.
func KeyConflict(key string) string { return conflicts[key] }

func splitMods(key string) (mods, base string) {
	i := 0
	for i+2 < len(key) && key[i+1] == '-' && strings.IndexByte("CMS", key[i]) >= 0 {
		i += 2
	}
	return key[:i], key[i:]
}

// hangulFor maps a QWERTY key to the Hangul 2-beolsik jamo the Korean IME
// produces on it in Hangul mode (the inverse of ui/keys.Latin; letters whose
// shifted key gives the same jamo have no upper-case entry).
var hangulFor = map[rune]rune{
	'q': 'ㅂ', 'w': 'ㅈ', 'e': 'ㄷ', 'r': 'ㄱ', 't': 'ㅅ',
	'y': 'ㅛ', 'u': 'ㅕ', 'i': 'ㅑ', 'o': 'ㅐ', 'p': 'ㅔ',
	'a': 'ㅁ', 's': 'ㄴ', 'd': 'ㅇ', 'f': 'ㄹ', 'g': 'ㅎ',
	'h': 'ㅗ', 'j': 'ㅓ', 'k': 'ㅏ', 'l': 'ㅣ',
	'z': 'ㅋ', 'x': 'ㅌ', 'c': 'ㅊ', 'v': 'ㅍ', 'b': 'ㅠ',
	'n': 'ㅜ', 'm': 'ㅡ',
	'Q': 'ㅃ', 'W': 'ㅉ', 'E': 'ㄸ', 'R': 'ㄲ', 'T': 'ㅆ',
	'O': 'ㅒ', 'P': 'ㅖ',
}

// HangulKey returns the Hangul duplicate of an Alt+letter key ("M-j" ->
// "M-ㅓ"), which tmux receives instead while the Korean IME is in Hangul
// mode, and whether there is one. Only plain "M-<letter>" keys have one:
// Ctrl combinations reach the terminal as control codes either way.
func HangulKey(key string) (string, bool) {
	rest, ok := strings.CutPrefix(key, "M-")
	if !ok || utf8.RuneCountInString(rest) != 1 {
		return "", false
	}
	h, ok := hangulFor[[]rune(rest)[0]]
	if !ok {
		return "", false
	}
	return "M-" + string(h), true
}

// Bindings returns the root-table bindings for the [keys] table keys
// (action name -> tmux key) over the defaults of Actions, with adhocBin as
// the binary run by the commands.
//
// A value may list several keys separated by spaces ("M-/ M-?"); "" or
// "none" unbinds the action. Every plain Alt+letter key also gets its
// Hangul 2-beolsik duplicate (HangulKey, Binding.Alias). Explicit [keys]
// entries take precedence: a default key that an entry claims is dropped
// from its action (reported). Unknown actions, malformed keys, reserved keys
// (ReservedKey) and keys claimed twice are reported and skipped (an entry
// left with no usable key keeps the action's defaults); keys that
// shadow a known Claude Code or Windows Terminal shortcut are bound and
// reported (KeyError.Bound). The result is deterministic.
func Bindings(keys map[string]string, adhocBin string) ([]Binding, []error) {
	var errs []error
	explicit := map[string][]string{}
	var unknown []string
	names := make([]string, 0, len(keys))
	for name := range keys {
		names = append(names, name)
	}
	sort.Strings(names) // "Next" and "next": the same one wins every time
	for _, name := range names {
		val := keys[name]
		n := strings.ToLower(strings.TrimSpace(name))
		if !slices.ContainsFunc(actions, func(a Action) bool { return a.Name == n }) {
			unknown = append(unknown, name)
			continue
		}
		v := strings.TrimSpace(val)
		if strings.EqualFold(v, "none") {
			v = ""
		}
		explicit[n] = strings.Fields(v)
	}
	for _, name := range unknown {
		errs = append(errs, &KeyError{Action: name, Reason: "unknown action (known: " + actionNames() + ")"})
	}

	type claim struct {
		action string
		user   bool
	}
	claimed := map[string]claim{}
	primary := make([][]string, len(actions)) // canonical keys per action
	resolve := func(user bool) {
		for i, a := range actions {
			ks, isUser := explicit[a.Name]
			// An entry whose keys were all refused falls back to the
			// defaults: a typo must not leave the action without a key.
			isUser = isUser && (len(ks) == 0 || len(primary[i]) > 0 || user)
			if isUser != user {
				continue
			}
			if !user {
				ks = a.Keys
			}
			for _, raw := range ks {
				k, err := ParseKey(raw)
				if err != nil {
					errs = append(errs, &KeyError{Action: a.Name, Key: raw, Reason: err.Error()})
					continue
				}
				if r := ReservedKey(k); r != "" {
					errs = append(errs, &KeyError{Action: a.Name, Key: k, Reason: "reserved: " + r})
					continue
				}
				if c, dup := claimed[k]; dup {
					reason := "already bound to " + c.action
					if !user && c.user {
						reason = "default key taken by [keys] " + c.action + "; set [keys] " + a.Name + " to rebind it"
					}
					if c.action != a.Name {
						errs = append(errs, &KeyError{Action: a.Name, Key: k, Reason: reason})
					}
					continue
				}
				if user {
					if r := KeyConflict(k); r != "" {
						errs = append(errs, &KeyError{Action: a.Name, Key: k, Reason: "shadows " + r, Bound: true})
					}
				}
				claimed[k] = claim{a.Name, user}
				primary[i] = append(primary[i], k)
			}
		}
	}
	resolve(true)
	resolve(false)

	var bs []Binding
	for i, a := range actions {
		cmd := a.Command(adhocBin)
		for _, k := range primary[i] {
			bs = append(bs, Binding{Key: k, Command: cmd, Action: a.Name})
			if h, ok := HangulKey(k); ok {
				if _, taken := claimed[h]; !taken {
					claimed[h] = claim{a.Name, false}
					bs = append(bs, Binding{Key: h, Command: cmd, Action: a.Name, Alias: true})
				}
			}
		}
	}
	return bs, errs
}

func actionNames() string {
	names := make([]string, 0, len(actions))
	for _, a := range actions {
		switch {
		case a.Name == "jump1":
			names = append(names, "jump1..jump9")
		case !strings.HasPrefix(a.Name, "jump"):
			names = append(names, a.Name)
		}
	}
	return strings.Join(names, ", ")
}

// DefaultBindings returns the bindings of the default key table (Bindings
// with no [keys] entries) with their Hangul 2-beolsik duplicates:
//
//	M-j/M-ㅓ nav next        M-k/M-ㅏ nav prev       M-1..M-9 nav jump N
//	M-u/M-ㅕ nav attention   M-s/M-ㄴ focus toggle   M-r/M-ㄱ resume (shown session)
//	M-n/M-ㅜ popup form new  M-x/M-ㅌ popup palette  M-/ M-? popup help --popup
//	M-w/M-ㅈ grid toggle     M-q/M-ㅂ detach-client  M-z/M-ㅋ zoom the shown pane
//	M-a/M-ㅁ orchestrate toggle (shown session)
//	M-g/M-ㅎ popup git --popup (shown session)
//	M-h/M-ㅗ focus hosts (the sidebar's Hosts tab)
//	M-e/M-ㄷ focus reports (the sidebar's Reports tab)
//
// adhocBin is single-quoted inside the commands, e.g.
// "run-shell -b '<bin> nav next >/dev/null 2>&1 || true'" (the redirect
// keeps failures out of view-mode). M-Enter, M-[ and M-] are never bound.
func DefaultBindings(adhocBin string) []Binding {
	bs, _ := Bindings(nil, adhocBin)
	return bs
}
