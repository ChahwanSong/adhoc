package tmux

import (
	_ "embed"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"text/template"
)

//go:embed conf.tmpl
var confTemplate string

var confTmpl = template.Must(template.New("tmux.conf").Parse(confTemplate))

// ConfData is the input of RenderConf.
type ConfData struct {
	AdhocBin     string // absolute path of the adhoc binary used in hooks/bindings
	SidebarWidth int
	Colors       ConfColors
	Bindings     []Binding
}

// ConfColors are the theme colours used by the tmux.conf template (status
// bar, pane borders, popup and menu styles).
//
// Decision: plain strings in tmux colour syntax ("#7aa2f7", "colour75",
// "default") rather than theme.Theme, so package tmux does not depend on the
// UI packages; theme.Theme.TmuxColors converts. The fields mirror
// theme.Theme. An empty field renders as "default".
type ConfColors struct {
	Fg         string
	Muted      string
	Accent     string
	Working    string
	NeedsInput string
	Done       string
	Error      string
	Idle       string
	Exited     string
	SelBg      string
}

// Binding is one root-table key binding: `bind -n <Key> <Command>`.
// Command is inserted verbatim (already tmux-quoted).
type Binding struct {
	Key     string // e.g. "M-j", "M-ㅓ"
	Command string // e.g. "run-shell -b '/path/adhoc nav next'"
}

// forbiddenKeys must never be bound: claude uses Alt+Enter for newline, and
// M-[ / M-] start escape sequences.
var forbiddenKeys = map[string]bool{"M-Enter": true, "M-[": true, "M-]": true}

// confView is what conf.tmpl sees: ConfData with colours defaulted and the
// shell-quoted binary path.
type confView struct {
	Bin          string
	SidebarWidth int
	C            ConfColors
	Bindings     []Binding
}

// RenderConf renders the generated tmux.conf: every option from spec §6.1,
// theme lines, the pane-died hook and d.Bindings. It never emits
// `set -g window-size`.
func RenderConf(d ConfData) (string, error) {
	if d.AdhocBin == "" {
		return "", errors.New("tmux conf: AdhocBin is empty")
	}
	if err := checkBin(d.AdhocBin); err != nil {
		return "", err
	}
	for _, b := range d.Bindings {
		if b.Key == "" || strings.ContainsAny(b.Key, " \t\r\n") || forbiddenKeys[b.Key] {
			return "", fmt.Errorf("tmux conf: invalid or forbidden key %q", b.Key)
		}
		if b.Command == "" || strings.ContainsAny(b.Command, "\r\n") {
			return "", fmt.Errorf("tmux conf: invalid command for key %s", b.Key)
		}
	}
	c := d.Colors
	for _, p := range []*string{&c.Fg, &c.Muted, &c.Accent, &c.Working, &c.NeedsInput,
		&c.Done, &c.Error, &c.Idle, &c.Exited, &c.SelBg} {
		if *p == "" {
			*p = "default"
		}
		if strings.ContainsAny(*p, " ,'\"#\r\n") && !isHexColour(*p) {
			return "", fmt.Errorf("tmux conf: invalid colour %q", *p)
		}
	}
	var sb strings.Builder
	err := confTmpl.Execute(&sb, confView{
		Bin:          shellWord(d.AdhocBin),
		SidebarWidth: d.SidebarWidth,
		C:            c,
		Bindings:     d.Bindings,
	})
	if err != nil {
		return "", fmt.Errorf("tmux conf: %w", err)
	}
	out := sb.String()
	if strings.Contains(out, "set -g window-size") {
		// Guard against a template edit reintroducing the 3.4 crash.
		return "", errors.New("tmux conf: refusing to emit set -g window-size")
	}
	return out, nil
}

func isHexColour(s string) bool {
	if len(s) != 7 || s[0] != '#' {
		return false
	}
	_, err := strconv.ParseUint(s[1:], 16, 32)
	return err == nil
}

// checkBin rejects binary paths that cannot be embedded safely inside a
// single-quoted tmux string that run-shell hands to sh (and format-expands,
// hence '#').
func checkBin(bin string) error {
	for _, r := range bin {
		if r < 0x20 || r == 0x7f || strings.ContainsRune("'\"\\`$#", r) {
			return fmt.Errorf("tmux conf: unsupported character %q in adhoc binary path %q", r, bin)
		}
	}
	return nil
}

// shellWord double-quotes bin for sh when it contains characters other than
// a conservative safe set (e.g. spaces); checkBin has already excluded
// everything that would need escaping inside double quotes.
func shellWord(bin string) string {
	for _, r := range bin {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("/._-+,:=@%", r)) {
			return `"` + bin + `"`
		}
	}
	return bin
}

// quietShell makes a run-shell command silent: run-shell (even with -b)
// shows any output, or "'cmd' returned N", in view-mode over the active
// pane, which makes the slot look frozen. adhoc logs errors itself.
func quietShell(cmd string) string {
	return cmd + " >/dev/null 2>&1 || true"
}

// runShell is a non-blocking, silent `run-shell -b '<cmd>'` binding command.
func runShell(cmd string) string {
	return "run-shell -b '" + quietShell(cmd) + "'"
}

// DefaultBindings returns the v0.1 root-table bindings with their Hangul
// 2-beolsik duplicates, as `adhoc` subcommands run via run-shell -b:
//
//	M-j/M-ㅓ nav next        M-k/M-ㅏ nav prev       M-1..M-9 nav jump N
//	M-u/M-ㅕ nav attention   M-s/M-ㄴ focus toggle   M-r/M-ㄱ resume (no arg = shown session)
//	M-n/M-ㅜ display-popup -E -w 60% -h 50% -T ' new session ' '<bin> form new'
//	M-q/M-ㅂ detach-client   M-z/M-ㅋ resize-pane -Z -t "#{@adhoc_shown}"
//
// adhocBin is single-quoted inside the commands, e.g.
// "run-shell -b '<bin> nav next >/dev/null 2>&1 || true'" (the redirect
// keeps failures out of view-mode). M-Enter, M-[ and M-] are never bound.
//
// tmux 3.4 does not format-expand -t, so zoom goes through `run-shell -C`,
// which expands the format and runs the result as a tmux command.
func DefaultBindings(adhocBin string) []Binding {
	bin := shellWord(adhocBin)
	pair := func(latin, hangul, cmd string) []Binding {
		return []Binding{{Key: "M-" + latin, Command: cmd}, {Key: "M-" + hangul, Command: cmd}}
	}
	var bs []Binding
	bs = append(bs, pair("j", "ㅓ", runShell(bin+" nav next"))...)
	bs = append(bs, pair("k", "ㅏ", runShell(bin+" nav prev"))...)
	for i := 1; i <= 9; i++ {
		n := strconv.Itoa(i)
		bs = append(bs, Binding{Key: "M-" + n, Command: runShell(bin + " nav jump " + n)})
	}
	bs = append(bs, pair("u", "ㅕ", runShell(bin+" nav attention"))...)
	bs = append(bs, pair("s", "ㄴ", runShell(bin+" focus toggle"))...)
	bs = append(bs, pair("n", "ㅜ", "display-popup -E -w 60% -h 50% -T ' new session ' '"+bin+" form new'")...)
	bs = append(bs, pair("r", "ㄱ", runShell(bin+" resume"))...)
	bs = append(bs, pair("q", "ㅂ", "detach-client")...)
	bs = append(bs, pair("z", "ㅋ", `run-shell -C 'resize-pane -Z -t "#{`+OptShown+`}"'`)...)
	return bs
}
