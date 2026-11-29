package tmux

import (
	_ "embed"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"text/template"
)

//go:embed conf.tmpl
var confTemplate string

var confTmpl = template.Must(template.New("tmux.conf").Parse(confTemplate))

// ConfData is the input of RenderConf and RenderStyles.
type ConfData struct {
	AdhocBin     string // absolute path of the adhoc binary used in hooks/bindings
	SidebarWidth int
	Colors       ConfColors
	Bindings     []Binding
	// PrevKeys are the keys the running server's last conf bound
	// (OptKeys; nil for a new server). RenderConf unbinds them, and every
	// default key adhoc could have bound, before binding Bindings.
	PrevKeys []string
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
// Command is inserted verbatim (already tmux-quoted); Key is quoted for the
// config file as needed (e.g. M-; or M-#).
type Binding struct {
	Key     string // e.g. "M-j", "M-ㅓ"
	Command string // e.g. "run-shell -b '/path/adhoc nav next'"
	Action  string // Actions name, e.g. "next"; "" for a hand-made binding
	Alias   bool   // the automatic Hangul duplicate of another binding's key
}

// confView is what conf.tmpl sees: ConfData with colours defaulted, the
// shell-quoted binary path, config-quoted keys and the resume key hint.
type confView struct {
	Bin          string
	SidebarWidth int
	C            ConfColors
	Bindings     []Binding
	ResumeHint   string // " - press M-r to resume", "" when resume is unbound
	// GridHint is the status-line hint while the grid is up ("M-w
	// leave"), "" when the grid action is unbound.
	GridHint string
	Unbind   []string // config-quoted keys to unbind before binding
	KeyList  string   // config-quoted OptKeys value: the keys bound
}

// RenderConf renders the generated tmux.conf: every option from spec §6.1,
// the theme lines (see RenderStyles), the pane-died hook and d.Bindings. It
// never emits `set -g window-size`.
func RenderConf(d ConfData) (string, error) {
	if d.AdhocBin == "" {
		return "", errors.New("tmux conf: AdhocBin is empty")
	}
	if err := checkBin(d.AdhocBin); err != nil {
		return "", err
	}
	v, err := newConfView(d)
	if err != nil {
		return "", err
	}
	v.Bin = shellWord(d.AdhocBin)
	out, err := execConf("", v)
	if err != nil {
		return "", err
	}
	if strings.Contains(out, "set -g window-size") {
		// Guard against a template edit reintroducing the 3.4 crash.
		return "", errors.New("tmux conf: refusing to emit set -g window-size")
	}
	return out, nil
}

// RenderStyles renders only the theme lines of the tmux.conf (status line,
// messages, copy mode, pane borders, popups, menus and the exited-pane text)
// for d.Colors. `source-file` of the result restyles a running server,
// attached clients included, without touching other options, hooks or
// bindings. d.Bindings supplies the resume key named in the exited-pane
// text; AdhocBin and SidebarWidth are ignored.
func RenderStyles(d ConfData) (string, error) {
	v, err := newConfView(d)
	if err != nil {
		return "", err
	}
	return execConf("styles", v)
}

func newConfView(d ConfData) (confView, error) {
	bs := make([]Binding, 0, len(d.Bindings))
	resume, grid := "", ""
	bound := map[string]bool{}
	var keyList []string
	for _, b := range d.Bindings {
		if b.Key == "" || strings.ContainsAny(b.Key, " \t\r\n") || ReservedKey(b.Key) != "" {
			return confView{}, fmt.Errorf("tmux conf: invalid or forbidden key %q", b.Key)
		}
		if b.Command == "" || strings.ContainsAny(b.Command, "\r\n") {
			return confView{}, fmt.Errorf("tmux conf: invalid command for key %s", b.Key)
		}
		// The hint sits inside a single-quoted option value.
		if b.Action == "resume" && !b.Alias && resume == "" && !strings.Contains(b.Key, "'") {
			resume = b.Key
		}
		// The hint sits inside a #{?...} branch of the single-quoted
		// status-left.
		if b.Action == "grid" && !b.Alias && grid == "" && !strings.ContainsAny(b.Key, "',{}") {
			grid = b.Key
		}
		if !bound[b.Key] {
			bound[b.Key] = true
			keyList = append(keyList, b.Key)
		}
		b.Key = confWord(b.Key)
		bs = append(bs, b)
	}
	c := d.Colors
	for _, p := range []*string{&c.Fg, &c.Muted, &c.Accent, &c.Working, &c.NeedsInput,
		&c.Done, &c.Error, &c.Idle, &c.Exited, &c.SelBg} {
		if *p == "" {
			*p = "default"
		}
		if !isHexColour(*p) && !isColourName(*p) {
			return confView{}, fmt.Errorf("tmux conf: invalid colour %q", *p)
		}
	}
	v := confView{SidebarWidth: d.SidebarWidth, C: c, Bindings: bs, KeyList: confWord(strings.Join(keyList, " "))}
	if resume != "" {
		v.ResumeHint = " - press " + FormatLiteral(resume) + " to resume"
	}
	if grid != "" {
		v.GridHint = FormatLiteral(grid) + " leave"
	}
	for _, k := range unbindKeys(d.PrevKeys, bound) {
		v.Unbind = append(v.Unbind, confWord(k))
	}
	return v, nil
}

// unbindKeys lists, sorted, the keys a re-sourced conf unbinds before it
// binds its own (bound): prev (the running server's OptKeys), every
// action's default keys and their Hangul duplicates. Keys that do not
// parse, are reserved or are bound again are left out.
func unbindKeys(prev []string, bound map[string]bool) []string {
	set := map[string]bool{}
	add := func(raw string) {
		k, err := ParseKey(raw)
		if err != nil || ReservedKey(k) != "" || bound[k] {
			return
		}
		set[k] = true
	}
	for _, k := range prev {
		add(k)
	}
	for _, a := range actions {
		for _, k := range a.Keys {
			add(k)
			if h, ok := HangulKey(k); ok {
				add(h)
			}
		}
	}
	return slices.Sorted(maps.Keys(set))
}

// execConf executes the whole template (name "") or one defined in it.
func execConf(name string, v confView) (string, error) {
	var sb strings.Builder
	var err error
	if name == "" {
		err = confTmpl.Execute(&sb, v)
	} else {
		err = confTmpl.ExecuteTemplate(&sb, name, v)
	}
	if err != nil {
		return "", fmt.Errorf("tmux conf: %w", err)
	}
	return sb.String(), nil
}

func isHexColour(s string) bool {
	if len(s) != 7 || s[0] != '#' {
		return false
	}
	_, err := strconv.ParseUint(s[1:], 16, 32)
	return err == nil
}

// isColourName accepts tmux colour names such as "default", "red" or
// "colour75": ASCII letters and digits only, so the value cannot break out
// of a style or a #[...] format.
func isColourName(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

// confWord quotes a key name for a tmux config line: bare when every ASCII
// character in it is one the config parser takes literally, otherwise
// single-quoted (double-quoted, with \ " $ escaped, when it contains a
// single quote). Bare, tmux parses `M-;` as a command separator and `M-#`
// as a comment.
func confWord(s string) string {
	safe := true
	for _, r := range s {
		if r < 0x80 && !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-+_/?.,!@%^&*=<>|:", r)) {
			safe = false
			break
		}
	}
	switch {
	case safe:
		return s
	case !strings.Contains(s, "'"):
		return "'" + s + "'"
	default:
		return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `\$`).Replace(s) + `"`
	}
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
