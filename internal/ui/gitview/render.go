package gitview

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"charm.land/lipgloss/v2"

	"github.com/ChahwanSong/adhoc/internal/gitx"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

// tabWidth is the tab stop used when expanding tabs in diff and log text.
const tabWidth = 4

// styles are the git view's lipgloss styles, derived from the theme.
type styles struct {
	th      theme.Theme
	title   lipgloss.Style
	text    lipgloss.Style
	muted   lipgloss.Style
	key     lipgloss.Style
	err     lipgloss.Style
	ok      lipgloss.Style
	warning lipgloss.Style
	tab     lipgloss.Style
	tabOn   lipgloss.Style
	// diff
	add, del, hunk, meta lipgloss.Style
	// status sections
	staged, unstaged, conflict, untracked lipgloss.Style
	// log
	hash, graph lipgloss.Style
}

func newStyles(th theme.Theme) styles {
	s := lipgloss.NewStyle()
	return styles{
		th:        th,
		title:     s.Foreground(th.Accent).Bold(true),
		text:      s.Foreground(th.Fg),
		muted:     s.Foreground(th.Muted),
		key:       s.Foreground(th.Accent),
		err:       s.Foreground(th.Error),
		ok:        s.Foreground(th.Done),
		warning:   s.Foreground(th.NeedsInput).Bold(true),
		tab:       s.Foreground(th.Muted).Padding(0, 1),
		tabOn:     s.Foreground(th.Fg).Background(th.SelBg).Bold(true).Padding(0, 1),
		add:       s.Foreground(th.Done),
		del:       s.Foreground(th.Error),
		hunk:      s.Foreground(th.Working),
		meta:      s.Foreground(th.Accent).Bold(true),
		staged:    s.Foreground(th.Done).Bold(true),
		unstaged:  s.Foreground(th.NeedsInput).Bold(true),
		conflict:  s.Foreground(th.Error).Bold(true),
		untracked: s.Foreground(th.Muted).Bold(true),
		hash:      s.Foreground(th.NeedsInput),
		graph:     s.Foreground(th.Muted),
	}
}

// hints renders "c commit · q close" style key help.
func (st styles) hints(pairs ...string) string {
	var parts []string
	for i := 0; i+1 < len(pairs); i += 2 {
		parts = append(parts, st.key.Render(pairs[i])+" "+st.muted.Render(pairs[i+1]))
	}
	return strings.Join(parts, st.muted.Render(" · "))
}

// fitHints is hints for pairs fitted to w cells: pairs before the last
// one are dropped from the end until the line fits.
func (st styles) fitHints(w int, pairs ...string) string {
	for len(pairs) > 4 && lipgloss.Width(st.hints(pairs...)) > w {
		pairs = append(pairs[:len(pairs)-4:len(pairs)-4], pairs[len(pairs)-2:]...)
	}
	return st.hints(pairs...)
}

// clean makes one line of untrusted text (file contents, paths, commit
// messages, git's errors) safe to draw: tabs are expanded, C0/C1 control
// characters (escape sequences included) are shown in caret notation or
// as '?', bidi overrides become '?', and invalid UTF-8 becomes U+FFFD.
// Nothing in the result can drive the terminal.
func clean(s string) string {
	if isPlain(s) {
		return s
	}
	s = strings.ToValidUTF8(s, "�")
	var b strings.Builder
	col := 0
	for _, r := range s {
		switch {
		case r == '\t':
			n := tabWidth - col%tabWidth
			b.WriteString(strings.Repeat(" ", n))
			col += n
			continue
		case r < 0x20:
			b.WriteByte('^')
			b.WriteByte(byte(r) + '@')
			col += 2
			continue
		case r == 0x7f:
			b.WriteString("^?")
			col += 2
			continue
		case (r >= 0x80 && r < 0xa0) || isBidiControl(r):
			b.WriteByte('?')
			col++
			continue
		}
		b.WriteRune(r)
		col += lipgloss.Width(string(r))
	}
	return b.String()
}

// Clean is clean for other packages printing git text (`adhoc git diff`).
func Clean(s string) string { return clean(s) }

// isPlain reports whether s is printable ASCII (the common case).
func isPlain(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c < 0x20 || c >= 0x7f {
			return false
		}
	}
	return true
}

func isBidiControl(r rune) bool {
	return (r >= 0x202A && r <= 0x202E) || (r >= 0x2066 && r <= 0x2069) || r == 0x200E || r == 0x200F || r == 0x061C
}

// oneLine is clean for text that must stay on one line (newlines become
// spaces, whitespace runs collapse).
func oneLine(s string) string {
	return clean(strings.Join(strings.FieldsFunc(s, unicode.IsSpace), " "))
}

// splitLines splits text into lines without the trailing empty one.
func splitLines(s string) []string {
	s = strings.TrimSuffix(s, "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// colorDiff renders a unified diff with the internal colorizer: file
// headers bold, hunk headers in the working colour, additions green,
// deletions red. Every line is cleaned first.
func (st styles) colorDiff(diff string) []string {
	lines := splitLines(diff)
	out := make([]string, 0, len(lines))
	inHeader := false
	// parents is the number of +/- columns of the current file: 1, or
	// more in a combined diff ("diff --cc" of a conflicted merge).
	parents := 1
	for _, raw := range lines {
		l := clean(raw)
		if !inHeader && parents > 1 && len(raw) >= parents && !strings.HasPrefix(raw, "@@") && !strings.HasPrefix(raw, "diff ") {
			cols := raw[:parents]
			switch {
			case strings.Contains(cols, "+"):
				out = append(out, st.add.Render(l))
				continue
			case strings.Contains(cols, "-"):
				out = append(out, st.del.Render(l))
				continue
			}
		}
		switch {
		case strings.HasPrefix(raw, "diff --cc ") || strings.HasPrefix(raw, "diff --combined "):
			inHeader, parents = true, 2
			out = append(out, st.meta.Render(l))
		case strings.HasPrefix(raw, "diff --git "):
			inHeader, parents = true, 1
			out = append(out, st.meta.Render(l))
		case inHeader && !strings.HasPrefix(raw, "@@"):
			// index, mode, rename, similarity, ---/+++ and binary lines
			out = append(out, st.meta.Render(l))
		case strings.HasPrefix(raw, "@@"):
			inHeader = false
			// "@@ -1,2 +1,3 @@ func ctx": the range coloured, the context muted.
			if strings.HasPrefix(raw, "@@@") {
				parents = max(strings.Count(strings.Fields(raw)[0], "@")-1, 2)
			}
			if end := strings.Index(l[2:], "@@"); end >= 0 {
				out = append(out, st.hunk.Render(l[:end+4])+st.muted.Render(l[end+4:]))
			} else {
				out = append(out, st.hunk.Render(l))
			}
		case strings.HasPrefix(raw, "+"):
			out = append(out, st.add.Render(l))
		case strings.HasPrefix(raw, "-"):
			out = append(out, st.del.Render(l))
		case strings.HasPrefix(raw, `\`):
			out = append(out, st.muted.Render(l))
		case raw == strings.TrimSpace(gitx.DiffTruncatedNote):
			out = append(out, st.warning.Render(l))
		default:
			out = append(out, st.text.Render(l))
		}
	}
	return out
}

// logLine matches one `git log --graph --format="%h %ad %an%d %s"` line:
// the graph, the abbreviated hash, the date and the rest.
var logLine = regexp.MustCompile(`^([*|/\\ _.-]*?)([0-9a-f]{4,64}) (\d{4}-\d{2}-\d{2}) (.*)$`)

// colorLog renders gitx.Log output: graph muted, hash and date coloured.
func (st styles) colorLog(text string) []string {
	lines := splitLines(text)
	out := make([]string, 0, len(lines))
	for _, raw := range lines {
		l := clean(raw)
		m := logLine.FindStringSubmatch(l)
		if m == nil {
			out = append(out, st.graph.Render(l))
			continue
		}
		out = append(out, st.graph.Render(m[1])+st.hash.Render(m[2])+" "+st.muted.Render(m[3])+" "+st.text.Render(m[4]))
	}
	return out
}

// statusLines renders the Status tab: the counts, then the changed files
// grouped as staged, unstaged, conflicts and untracked (the branch is in
// the view's title line).
func (st styles) statusLines(s gitx.Status, files []gitx.Change, more bool) []string {
	var out []string
	counts := fmt.Sprintf("%d staged · %d unstaged · %d untracked", s.Staged, s.Unstaged, s.Untracked)
	if s.Conflicts > 0 {
		counts += fmt.Sprintf(" · %d %s", s.Conflicts, plural(s.Conflicts, "conflict", "conflicts"))
	}
	out = append(out, st.muted.Render(counts), "")
	if !s.Dirty() {
		return append(out, st.ok.Render("✓ working tree clean"))
	}
	section := func(title string, style lipgloss.Style, pick func(gitx.Change) (string, bool)) {
		var rows []string
		for _, c := range files {
			if code, ok := pick(c); ok {
				rows = append(rows, "  "+style.UnsetBold().Render(code)+"  "+st.text.Render(changePath(c)))
			}
		}
		if len(rows) > 0 {
			out = append(out, style.Render(title))
			out = append(out, rows...)
			out = append(out, "")
		}
	}
	tracked := func(c gitx.Change) bool {
		return c.Kind == gitx.ChangeOrdinary || c.Kind == gitx.ChangeRenamed
	}
	section("Staged", st.staged, func(c gitx.Change) (string, bool) {
		return string(c.Index), tracked(c) && c.Staged()
	})
	section("Unstaged", st.unstaged, func(c gitx.Change) (string, bool) {
		return string(c.Work), tracked(c) && c.Unstaged()
	})
	section("Conflicts", st.conflict, func(c gitx.Change) (string, bool) {
		return string([]byte{c.Index, c.Work}), c.Kind == gitx.ChangeUnmerged
	})
	section("Untracked", st.untracked, func(c gitx.Change) (string, bool) {
		return "?", c.Kind == gitx.ChangeUntracked
	})
	if more {
		out = append(out, st.muted.Render(fmt.Sprintf("… more than %d files; showing the first %d", gitx.MaxFiles, gitx.MaxFiles)))
	}
	return out
}

func changePath(c gitx.Change) string {
	if c.Kind == gitx.ChangeRenamed {
		return oneLine(c.Orig) + " → " + oneLine(c.Path)
	}
	return oneLine(c.Path)
}

// branchLine is "⎇ main → origin/main ↑1 ↓2", "⎇ detached at 1a2b3c4" or
// "⎇ main (no commits yet)".
func (st styles) branchLine(s gitx.Status) string {
	var b strings.Builder
	b.WriteString(st.title.Render("⎇ "))
	switch {
	case s.Detached:
		b.WriteString(st.warning.Render("detached at " + shortHash(s.Head)))
	default:
		b.WriteString(st.title.Render(oneLine(s.Branch)))
		if s.Head == "" {
			b.WriteString(st.muted.Render(" (no commits yet)"))
		}
	}
	if s.Upstream != "" {
		b.WriteString(st.muted.Render(" → " + oneLine(s.Upstream)))
	} else if !s.Detached && s.Head != "" {
		b.WriteString(st.muted.Render(" (no upstream)"))
	}
	if s.Ahead > 0 {
		b.WriteString(st.ok.Render(" ↑" + strconv.Itoa(s.Ahead)))
	}
	if s.Behind > 0 {
		b.WriteString(st.unstaged.UnsetBold().Render(" ↓" + strconv.Itoa(s.Behind)))
	}
	return b.String()
}

func shortHash(h string) string {
	if len(h) > 7 {
		return h[:7]
	}
	return h
}

// wrap splits untrusted text into cleaned lines of at most w cells.
func wrap(text string, w int) []string {
	var out []string
	for _, l := range splitLines(text) {
		l = clean(l)
		for lipgloss.Width(l) > w && w > 0 {
			cut := cutCells(l, w)
			out = append(out, l[:cut])
			l = l[cut:]
		}
		out = append(out, l)
	}
	return out
}

// cutCells returns the byte length of the longest prefix of s that fits in
// w cells (at least one rune, so wrapping always progresses).
func cutCells(s string, w int) int {
	used, i := 0, 0
	for i < len(s) {
		r, size := utf8.DecodeRuneInString(s[i:])
		rw := lipgloss.Width(string(r))
		if used+rw > w && i > 0 {
			break
		}
		used += rw
		i += size
	}
	return i
}

// deltaTimeout bounds one delta run; a slower one falls back to the
// internal colorizer.
const deltaTimeout = 10 * time.Second

// deltaMaxOut caps delta's output.
const deltaMaxOut = 32 << 20

// runDelta renders diff with delta at bin (no pager, the given width) and
// returns its lines with everything but SGR colour sequences removed
// (sanitizeANSI), so neither delta nor the diff's contents can drive the
// terminal.
func runDelta(ctx context.Context, bin, diff string, width int) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, deltaTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "--paging=never", "--width="+strconv.Itoa(max(width, 20)))
	cmd.Stdin = strings.NewReader(diff)
	cmd.Env = append(os.Environ(), "PAGER=cat", "DELTA_PAGER=cat", "GIT_TERMINAL_PROMPT=0", "GIT_PAGER=cat")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	var out capBuffer
	out.max = deltaMaxOut
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("delta: %w", err)
	}
	lines := splitLines(out.b.String())
	for i, l := range lines {
		lines[i] = sanitizeANSI(l)
	}
	return lines, nil
}

// capBuffer keeps the first max bytes written and discards the rest.
type capBuffer struct {
	b   strings.Builder
	max int
}

func (c *capBuffer) Write(p []byte) (int, error) {
	if room := c.max - c.b.Len(); room > 0 {
		c.b.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

// sanitizeANSI keeps the SGR sequences (ESC [ params m) of one line of
// coloured output and drops every other escape sequence (cursor movement,
// OSC titles and hyperlinks, DCS …); remaining control characters are
// shown as in clean. Tabs are expanded.
func sanitizeANSI(s string) string {
	s = strings.ToValidUTF8(s, "�")
	var b strings.Builder
	col := 0
	for i := 0; i < len(s); {
		c := s[i]
		if c == 0x1b {
			i = skipEscape(s, i, &b)
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		i += size
		switch {
		case r == '\t':
			n := tabWidth - col%tabWidth
			b.WriteString(strings.Repeat(" ", n))
			col += n
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || isBidiControl(r):
			b.WriteByte('?')
			col++
		default:
			b.WriteRune(r)
			col += lipgloss.Width(string(r))
		}
	}
	return b.String()
}

// skipEscape consumes the escape sequence at s[i] (s[i] == ESC), writing
// it to b only when it is an SGR sequence, and returns the index after it.
func skipEscape(s string, i int, b *strings.Builder) int {
	if i+1 >= len(s) {
		return len(s)
	}
	switch s[i+1] {
	case '[': // CSI: parameters 0x30-0x3f, intermediates 0x20-0x2f, final 0x40-0x7e
		j := i + 2
		for j < len(s) && s[j] >= 0x30 && s[j] <= 0x3f {
			j++
		}
		params := s[i+2 : j]
		for j < len(s) && s[j] >= 0x20 && s[j] <= 0x2f {
			j++
		}
		if j >= len(s) {
			return len(s)
		}
		if s[j] == 'm' && strings.Trim(params, "0123456789;:") == "" && j == i+2+len(params) {
			b.WriteString(s[i : j+1])
		}
		return j + 1
	case ']', 'P', 'X', '^', '_': // OSC, DCS, SOS, PM, APC: up to BEL or ST
		for j := i + 2; j < len(s); j++ {
			if s[j] == 0x07 {
				return j + 1
			}
			if s[j] == 0x1b && j+1 < len(s) && s[j+1] == '\\' {
				return j + 2
			}
		}
		return len(s)
	default: // two-byte sequence (ESC c, ESC 7, ...)
		return i + 2
	}
}
