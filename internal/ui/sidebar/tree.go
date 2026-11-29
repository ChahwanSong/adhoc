package sidebar

import (
	"image/color"
	"strconv"
	"strings"
	"time"

	"charm.land/lipgloss/v2"

	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

const (
	// maxTreeLines is the most agent-tree lines under a session row; a
	// larger team shows maxTreeLines-1 agents and "+n more".
	maxTreeLines = 4
	// panelAgentsMaxLines bounds the detail panel of a session with an
	// agent team (agents section plus last message).
	panelAgentsMaxLines = 2 * panelMaxLines
)

// treeLines is how many tree lines row draws under v (none in compact
// mode: the tree collapses into the row's subagent chip).
func (p painter) treeLines(v rpc.SessionView) int {
	if p.compact {
		return 0
	}
	return min(len(v.Agents), maxTreeLines)
}

// tree draws the agent team under a session row, running agents first
// (the snapshot's order), at most maxTreeLines lines:
//
//	▌  ├ ⠹ implementer        2m
//	▌  ├ ✓ reviewer
//	▌  └ +3 more
//
// The branch sits under the session's state icon; roles are drawn without
// the adhoc namespace in their role colour.
func (p painter) tree(v rpc.SessionView, bg color.Color, bar seg) []string {
	n := p.treeLines(v)
	if n == 0 {
		return nil
	}
	shown := v.Agents
	more := 0
	if len(shown) > n {
		shown, more = shown[:n-1], len(v.Agents)-(n-1)
	}
	out := make([]string, 0, n)
	for i, a := range shown {
		branch := p.ic.TreeMid
		if i == len(shown)-1 && more == 0 {
			branch = p.ic.TreeEnd
		}
		out = append(out, p.agentLine(a, bg, []seg{bar, {text: "  "}, {text: branch, fg: p.th.Muted}, {text: " "}}, false))
	}
	if more > 0 {
		out = append(out, p.line(bg, bar, seg{text: "  "}, seg{text: p.ic.TreeEnd, fg: p.th.Muted},
			seg{text: " +" + strconv.Itoa(more) + " more", fg: p.th.Muted}))
	}
	return out
}

// agentLine draws lead, then the agent's state icon, its role and, right
// aligned, how long it has run (running agents; done ones too when
// doneAge, as the time since they finished).
func (p painter) agentLine(a rpc.AgentView, bg color.Color, lead []seg, doneAge bool) string {
	icon, iconCol := p.agentIcon(a)
	el := ""
	switch {
	case a.State == rpc.AgentRunning:
		el = runTime(a.Since)
	case doneAge:
		el = elapsed(a.Since)
	}
	flex := p.w - segsWidth(lead) - lipgloss.Width(icon) - 1 - 1 // icon, space, trailing pad
	if el != "" {
		if flex-1-lipgloss.Width(el) < 4 {
			el = ""
		} else {
			flex -= 1 + lipgloss.Width(el)
		}
	}
	role := truncate(agentRole(a.Type), max(flex, 0), p.ic.Ellipsis)
	segs := append(lead, seg{text: icon, fg: iconCol}, seg{text: " "}, seg{text: role, fg: p.th.Role(a.Type)})
	if el != "" {
		gap := max(flex-lipgloss.Width(role), 0) + 1
		segs = append(segs, seg{text: strings.Repeat(" ", gap)}, seg{text: el, fg: p.th.Muted})
	}
	return p.line(bg, segs...)
}

// agentIcon is the spinner (running) or the done mark.
func (p painter) agentIcon(a rpc.AgentView) (string, color.Color) {
	if a.State == rpc.AgentRunning {
		if n := len(p.ic.Working); n > 0 {
			return p.ic.Working[((p.frame%n)+n)%n], p.th.Working
		}
		return p.ic.Busy, p.th.Working
	}
	return p.ic.Done, p.th.Done
}

// agentRole is the role as drawn: one clean line without the adhoc
// namespace ("agent" when claude reported no type).
func agentRole(agentType string) string {
	if r := cleanLine(theme.RoleName(agentType)); r != "" {
		return r
	}
	return "agent"
}

// agentsPanel is the agents section of the detail panel: a titled rule,
// then every agent of the team with its finished result (one line under
// it), in at most room lines. When not all fit, the last line says how
// many were left out. nil when there is no team or not even the first
// agent fits.
func (p painter) agentsPanel(v rpc.SessionView, room int) []string {
	if len(v.Agents) == 0 || room < 2 || p.w < 8 {
		return nil
	}
	out := []string{p.rule(" agents " + strconv.Itoa(len(v.Agents)) + " ")}
	for i, a := range v.Agents {
		block := []string{p.agentLine(a, nil, []seg{{text: " "}}, true)}
		if text := wrap(summaryLine(a.Summary), p.w-4, 1, p.ic.Ellipsis); len(text) > 0 {
			block = append(block, p.line(nil, seg{text: "   " + text[0], fg: p.th.Muted}))
		}
		need := len(block)
		if i < len(v.Agents)-1 {
			need++ // keep a line for "+n more" in case the next block does not fit
		}
		if len(out)+need > room {
			if i == 0 {
				return nil // not even one agent fits: the row's tree shows them
			}
			// The previous block kept that line free.
			return append(out, p.line(nil, seg{text: "   +" + strconv.Itoa(len(v.Agents)-i) + " more", fg: p.th.Muted}))
		}
		out = append(out, block...)
	}
	return out
}

// runTime is how long a running agent has run: seconds for the first
// minute ("42s"), then like elapsed.
func runTime(since time.Time) string {
	if since.IsZero() {
		return ""
	}
	if d := now().Sub(since); d >= 0 && d < time.Minute {
		return strconv.Itoa(int(d/time.Second)) + "s"
	}
	return elapsed(since)
}

// summaryLine is the line of an agent's result the panel shows: the first
// line with content, skipping blank lines and markdown headings (every
// role's report opens with "## Summary") and dropping emphasis markers,
// so "## Summary\n**FAIL.** two bugs" reads "FAIL. two bugs".
func summaryLine(msg string) string {
	for _, l := range strings.Split(msg, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		l = strings.TrimSpace(strings.NewReplacer("**", "", "__", "").Replace(l))
		if l != "" {
			return l
		}
	}
	return ""
}

// rule is a panel title rule: "── label ─────".
func (p painter) rule(label string) string {
	lead := p.ic.Border.Top + p.ic.Border.Top
	rest := max(p.w-lipgloss.Width(lead)-lipgloss.Width(label), 0)
	return p.line(nil,
		seg{text: lead, fg: p.th.Muted},
		seg{text: label, fg: p.th.Accent},
		seg{text: strings.Repeat(p.ic.Border.Top, rest), fg: p.th.Muted},
	)
}
