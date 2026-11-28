// Package screen detects claude UI states from a pane capture
// (`capture-pane -p`, no escapes), the last-resort status source used when
// hooks and the sessions json are missing or stale (spec §6.4 source 3).
// Patterns come from an embedded table (patterns.json) built from
// testdata/fixtures/status/screen_patterns.json.
package screen

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Match kinds.
const (
	KindTrust       = "trust"       // workspace trust dialog ("Yes, I trust this folder")
	KindPermission  = "permission"  // permission prompt ("Do you want to proceed?")
	KindQuestion    = "question"    // AskUserQuestion ("Enter to select · ↑/↓ to navigate")
	KindBusy        = "busy"        // turn in progress ("esc to interrupt")
	KindInterrupted = "interrupted" // "Interrupted · What should Claude do instead?" (e.g. permission denied with Esc)
	KindDialog      = "dialog"      // any other modal dialog (e.g. the auto mode default nudge)
)

// Match is one detected screen state.
type Match struct {
	// Kind is one of the Kind constants.
	Kind string
	// Text is the matched screen line, trimmed, for details and logs.
	Text string
}

// NeedsInput reports whether the matched screen waits for the user to
// answer (trust, permission, question or another dialog).
func (m Match) NeedsInput() bool {
	switch m.Kind {
	case KindTrust, KindPermission, KindQuestion, KindDialog:
		return true
	}
	return false
}

// Detect looks for a known state in capture (the visible pane text). When
// several patterns match, dialogs win over busy and interrupted. An idle
// prompt, including one showing ghost suggestion text, matches nothing.
//
// The input box line (the prompt glyph '❯' followed by NBSP, or a '❯' line
// between two horizontal rules) is never matched against: it holds typed
// text or dim ghost suggestions that capture-pane cannot tell apart. While
// the input box is visible only its footer (busy) and the newest
// transcript line above it (spinner, interrupted) count; dialog rules apply
// only when no input box is visible, since a modal dialog replaces it.
// Screens without the real layout (e.g. fakeclaude, whose prompt is a plain
// "❯ " last line) fall back to plain text matching.
func Detect(capture string) (Match, bool) {
	sc := parse(capture)
	for i := range table.Rules {
		r := &table.Rules[i]
		if text, ok := r.match(sc.region(r.Region)); ok {
			return Match{Kind: r.Kind, Text: text}, true
		}
	}
	return Match{}, false
}

// Prompt glyph and the NBSP that follows it in the input box.
const (
	promptGlyph = "❯"
	nbsp        = "\u00a0"
	ruleText    = "───"
)

// Region names used by patterns.json.
const (
	regionDialog = "dialog"
	regionFooter = "footer"
	regionAbove  = "above"
)

//go:embed patterns.json
var patternsJSON []byte

// table is the embedded pattern table, validated at init.
var table = mustLoad(patternsJSON)

// patternTable is the shape of patterns.json.
type patternTable struct {
	// DialogTail is how many trailing non-blank lines dialog rules see.
	DialogTail int    `json:"dialog_tail"`
	Rules      []rule `json:"rules"`
}

// rule matches when any Contains phrase is a substring of, or any Regex
// matches, one line of its region. Phrases are tried before regexes, each
// in order, so the table decides which line becomes Match.Text. In
// addition every Require regex must match some line of the region and no
// line may contain an Exclude phrase.
type rule struct {
	Kind     string   `json:"kind"`
	Region   string   `json:"region"`
	Contains []string `json:"contains"`
	Regex    []string `json:"regex"`
	Require  []string `json:"require"`
	Exclude  []string `json:"exclude"`

	res, req []*regexp.Regexp
}

func mustLoad(data []byte) patternTable {
	t, err := loadTable(data)
	if err != nil {
		panic("screen: bad patterns.json: " + err.Error())
	}
	return t
}

// loadTable parses and validates a pattern table.
func loadTable(data []byte) (patternTable, error) {
	var t patternTable
	if err := json.Unmarshal(data, &t); err != nil {
		return t, err
	}
	if t.DialogTail <= 0 {
		return t, fmt.Errorf("dialog_tail must be positive, got %d", t.DialogTail)
	}
	if len(t.Rules) == 0 {
		return t, fmt.Errorf("no rules")
	}
	for i := range t.Rules {
		r := &t.Rules[i]
		switch r.Kind {
		case KindTrust, KindPermission, KindQuestion, KindBusy, KindInterrupted, KindDialog:
		default:
			return t, fmt.Errorf("rule %d: unknown kind %q", i, r.Kind)
		}
		switch r.Region {
		case regionDialog, regionFooter, regionAbove:
		default:
			return t, fmt.Errorf("rule %d: unknown region %q", i, r.Region)
		}
		if len(r.Contains)+len(r.Regex) == 0 {
			return t, fmt.Errorf("rule %d (%s): no contains or regex", i, r.Kind)
		}
		for _, c := range r.Contains {
			if strings.TrimSpace(c) == "" {
				return t, fmt.Errorf("rule %d (%s): empty contains phrase", i, r.Kind)
			}
		}
		for _, c := range r.Exclude {
			if strings.TrimSpace(c) == "" {
				return t, fmt.Errorf("rule %d (%s): empty exclude phrase", i, r.Kind)
			}
		}
		for _, expr := range r.Regex {
			re, err := regexp.Compile(expr)
			if err != nil {
				return t, fmt.Errorf("rule %d (%s): %w", i, r.Kind, err)
			}
			r.res = append(r.res, re)
		}
		for _, expr := range r.Require {
			re, err := regexp.Compile(expr)
			if err != nil {
				return t, fmt.Errorf("rule %d (%s): require: %w", i, r.Kind, err)
			}
			r.req = append(r.req, re)
		}
	}
	return t, nil
}

// structureOK checks a rule's Require and Exclude against its region.
func (r *rule) structureOK(lines []string) bool {
	for _, l := range lines {
		for _, c := range r.Exclude {
			if strings.Contains(l, c) {
				return false
			}
		}
	}
	for _, re := range r.req {
		if !slices.ContainsFunc(lines, re.MatchString) {
			return false
		}
	}
	return true
}

func (r *rule) match(lines []string) (string, bool) {
	if !r.structureOK(lines) {
		return "", false
	}
	for _, c := range r.Contains {
		for _, l := range lines {
			if strings.Contains(l, c) {
				return strings.TrimSpace(l), true
			}
		}
	}
	for _, re := range r.res {
		for _, l := range lines {
			if re.MatchString(l) {
				return strings.TrimSpace(l), true
			}
		}
	}
	return "", false
}

// screen is a parsed capture.
type screen struct {
	// lines are the capture lines with NBSP turned into spaces, CR removed
	// and trailing blanks trimmed.
	lines []string
	// prompt is the index of the input box line, or -1.
	prompt int
	// boxed reports that prompt is a real input box (NBSP after the glyph,
	// or framed by rules) rather than a plain trailing "❯ " line.
	boxed bool
}

func parse(capture string) screen {
	raw := strings.Split(strings.ReplaceAll(capture, "\r", ""), "\n")
	sc := screen{lines: make([]string, len(raw)), prompt: -1}
	for i, l := range raw {
		sc.lines[i] = strings.TrimRight(strings.ReplaceAll(l, nbsp, " "), " \t")
	}
	// The input box: the glyph followed by NBSP (capture-pane keeps it).
	for i := len(raw) - 1; i >= 0; i-- {
		if strings.HasPrefix(strings.TrimLeft(raw[i], " "), promptGlyph+nbsp) {
			sc.prompt, sc.boxed = i, true
			return sc
		}
	}
	// NBSP lost (another terminal or a copy): a prompt line framed by rules.
	for i := len(sc.lines) - 1; i >= 0; i-- {
		if isPromptLine(sc.lines[i]) && isRule(sc.neighbour(i, -1)) && isRule(sc.neighbour(i, 1)) {
			sc.prompt, sc.boxed = i, true
			return sc
		}
	}
	// Plain layout: a trailing prompt line. Real dialogs always end with a
	// footer or another option below their cursor line, so a cursor is
	// never the last line.
	if i := sc.lastNonBlank(len(sc.lines)); i >= 0 && isPromptLine(sc.lines[i]) {
		sc.prompt = i
	}
	return sc
}

// isPromptLine reports a line starting with the prompt glyph at column 0,
// followed by a space or nothing.
func isPromptLine(l string) bool {
	rest, ok := strings.CutPrefix(l, promptGlyph)
	return ok && (rest == "" || rest[0] == ' ')
}

// isRule reports a horizontal rule (optionally labelled, as in
// "──── name ─").
func isRule(l string) bool {
	return strings.HasPrefix(strings.TrimLeft(l, " "), ruleText)
}

// neighbour returns the nearest non-blank line before (dir -1) or after
// (dir 1) line i, or "".
func (sc *screen) neighbour(i, dir int) string {
	for j := i + dir; j >= 0 && j < len(sc.lines); j += dir {
		if sc.lines[j] != "" {
			return sc.lines[j]
		}
	}
	return ""
}

// lastNonBlank returns the index of the last non-blank line before end, or -1.
func (sc *screen) lastNonBlank(end int) int {
	for i := end - 1; i >= 0; i-- {
		if sc.lines[i] != "" {
			return i
		}
	}
	return -1
}

// region returns the lines a rule of the named region looks at. The input
// box line itself is never part of any region.
func (sc *screen) region(name string) []string {
	switch name {
	case regionDialog:
		if sc.boxed {
			return nil
		}
		end := len(sc.lines)
		if sc.prompt >= 0 {
			end = sc.prompt
		}
		var out []string
		for i := end - 1; i >= 0 && len(out) < table.DialogTail; i-- {
			if sc.lines[i] != "" {
				out = append(out, sc.lines[i])
			}
		}
		// Restore screen order so earlier lines win ties within a rule.
		for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
			out[i], out[j] = out[j], out[i]
		}
		return out
	case regionFooter:
		if sc.boxed {
			return sc.lines[sc.prompt+1:]
		}
		var out []string
		for i, l := range sc.lines {
			if i != sc.prompt && !isPromptLine(l) {
				out = append(out, l)
			}
		}
		return out
	case regionAbove:
		end := len(sc.lines)
		if sc.prompt >= 0 {
			end = sc.prompt
		}
		for i := end - 1; i >= 0; i-- {
			if l := sc.lines[i]; l != "" && !isRule(l) {
				return []string{l}
			}
		}
	}
	return nil
}
