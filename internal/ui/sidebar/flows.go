package sidebar

// This file is the sidebar's Flows tab (plan v0.8 Task 4): the flows of
// the flow engine, newest first, each with its state, a progress bar of
// its finished tasks and its age, unfolding to its tasks (role, state,
// attempt; a task waiting for a permission approval stands out). Enter
// follows the flow in a popup (`adhoc flow show <id> --follow`: the live
// task list and the selected task's log), 'a' approves the selected
// task's denied calls, 'c' cancels the flow (asks first), 'P' promotes
// a task's worker to an interactive session, 'R' resumes a stopped flow
// and 'N' opens the new-flow form. The journal operations run in popup
// forms (`adhoc form flow <verb>`), which show what they do and any error.

import (
	"fmt"
	"image/color"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"

	"github.com/ChahwanSong/adhoc/internal/flow"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/tmux"
	"github.com/ChahwanSong/adhoc/internal/ui/fuzzy"
)

// progressCells is the width of a flow's progress bar.
const progressCells = 5

// flowGlyphs are the Flows tab marks in the unicode and ascii icon sets.
type flowGlyphs struct {
	full, empty, folded, unfolded, pending, blocked, skipped, cancelled, approval string
}

func (p painter) flowGlyphs() flowGlyphs {
	if p.ic.ASCII {
		return flowGlyphs{full: "#", empty: "-", folded: "+", unfolded: "-", pending: "o", blocked: "/",
			skipped: ">", cancelled: "=", approval: "!"}
	}
	return flowGlyphs{full: "▰", empty: "▱", folded: "▸", unfolded: "▾", pending: "○", blocked: "⊘",
		skipped: "↷", cancelled: "■", approval: "!"}
}

// flowRow is one row of the Flows list: a flow (task -1; index into
// Snapshot.Flows) or one of its tasks, with the goal's match positions.
type flowRow struct {
	flow, task int
	match      []int
}

func (r flowRow) key(s rpc.Snapshot) string {
	v := s.Flows[r.flow]
	if r.task < 0 {
		return "f:" + v.ID
	}
	return "t:" + v.ID + "/" + v.Tasks[r.task].ID
}

// flowExpanded reports whether flow v shows its tasks: as the user folded
// it, else unfolded while it is not done or cancelled.
func flowExpanded(v rpc.FlowView, open map[string]bool) bool {
	if on, ok := open[v.ID]; ok {
		return on
	}
	return v.State != flow.FlowDone && v.State != flow.FlowCancelled
}

// flowRowsOf lists the visible rows: each flow followed by its tasks
// while unfolded. With a query only the flows it matches show (term by
// term: the goal, highlighted, else the id, folder or a task id).
func flowRowsOf(s rpc.Snapshot, q string, open map[string]bool) []flowRow {
	rows := make([]flowRow, 0, len(s.Flows)*4)
	for i, v := range s.Flows {
		var pos []int
		if q != "" {
			var ok bool
			if pos, ok = matchFlow(q, v); !ok {
				continue
			}
		}
		rows = append(rows, flowRow{flow: i, task: -1, match: pos})
		if flowExpanded(v, open) {
			for k := range v.Tasks {
				rows = append(rows, flowRow{flow: i, task: k})
			}
		}
	}
	return rows
}

func matchFlow(q string, v rpc.FlowView) ([]int, bool) {
	goal := flowGoal(v)
	others := []string{v.ID, shortPath(v.Cwd), v.State}
	for _, t := range v.Tasks {
		others = append(others, t.ID, t.Role)
	}
	var goalPos []int
	for _, term := range strings.Fields(q) {
		if _, pos, ok := fuzzy.Match(term, goal); ok {
			goalPos = append(goalPos, pos...)
			continue
		}
		if !slices.ContainsFunc(others, func(o string) bool {
			_, _, ok := fuzzy.Match(term, o)
			return o != "" && ok
		}) {
			return nil, false
		}
	}
	slices.Sort(goalPos)
	return slices.Compact(goalPos), true
}

// flowGoal is a flow's goal as drawn (and filtered): one clean line.
func flowGoal(v rpc.FlowView) string {
	if g := fuzzy.NFC(cleanLine(v.Goal)); g != "" {
		return g
	}
	return "flow " + v.ID
}

// --- model ---

func (m *model) flowRows() []flowRow { return flowRowsOf(m.snap, m.query(), m.flowOpen) }

// flowIndex is the cursor's row in rows. When its row is gone (a task
// folded away, a flow deleted) the cursor falls back to its flow, then to
// the first row.
func (m *model) flowIndex(rows []flowRow) int {
	parent := ""
	if rest, ok := strings.CutPrefix(m.flowCursor, "t:"); ok {
		id, _, _ := strings.Cut(rest, "/")
		parent = "f:" + id
	}
	at := 0
	for i, r := range rows {
		switch r.key(m.snap) {
		case m.flowCursor:
			return i
		case parent:
			at = i
		}
	}
	return at
}

// selectedFlow is the row under the cursor.
func (m *model) selectedFlow() (flowRow, bool) {
	rows := m.flowRows()
	if len(rows) == 0 {
		return flowRow{}, false
	}
	return rows[m.flowIndex(rows)], true
}

func (m *model) flowMove(rows []flowRow, i int) {
	if len(rows) == 0 {
		m.flowCursor = ""
		return
	}
	m.flowCursor = rows[min(max(i, 0), len(rows)-1)].key(m.snap)
}

func (m *model) flowStep(delta int) {
	rows := m.flowRows()
	m.flowMove(rows, m.flowIndex(rows)+delta)
}

// foldFlow folds (on true) or unfolds flow v, leaving the cursor on the
// flow when one of its tasks was selected.
func (m *model) foldFlow(v rpc.FlowView, on bool) {
	if m.flowOpen == nil {
		m.flowOpen = map[string]bool{}
	}
	m.flowOpen[v.ID] = !on
	if on && strings.HasPrefix(m.flowCursor, "t:"+v.ID+"/") {
		m.flowCursor = "f:" + v.ID
	}
}

// approvalTask is the task 'a' approves on row r: the task itself, or on
// a flow row its first task waiting for approval (-1 = none).
func approvalTask(v rpc.FlowView, r flowRow) int {
	if r.task >= 0 {
		if v.Tasks[r.task].State == flow.TaskNeedsApproval {
			return r.task
		}
		return -1
	}
	return slices.IndexFunc(v.Tasks, func(t rpc.FlowTaskView) bool { return t.State == flow.TaskNeedsApproval })
}

// flowKey handles a key in the Flows tab (the filter input aside).
func (m *model) flowKey(k tea.KeyPressMsg) tea.Cmd {
	switch keyName(k) {
	case "j", "down":
		m.flowStep(1)
	case "k", "up":
		m.flowStep(-1)
	case "home":
		m.flowMove(m.flowRows(), 0)
	case "G", "end":
		rows := m.flowRows()
		m.flowMove(rows, len(rows)-1)
	case "tab":
		m.cycleTab(1)
	case "shift+tab":
		m.cycleTab(-1)
	case "/":
		m.editing = true
		m.filter.CursorEnd()
		return m.filter.Focus()
	case "esc":
		if m.query() != "" {
			m.clearFilter()
			return nil
		}
		return m.call(rpc.MethodUIFocus, rpc.FocusParams{Target: rpc.FocusSlot})
	case "q":
		return m.call(rpc.MethodUIFocus, rpc.FocusParams{Target: rpc.FocusSlot})
	case "?":
		return m.pop.open(popupHelp())
	case "n":
		return m.pop.open(popupNew())
	case "N":
		return m.pop.open(popupFlowNew())
	case "enter":
		if r, ok := m.selectedFlow(); ok {
			return m.pop.open(popupFlowFollow(m.snap, r))
		}
	case " ", "space":
		if r, ok := m.selectedFlow(); ok {
			v := m.snap.Flows[r.flow]
			m.foldFlow(v, flowExpanded(v, m.flowOpen))
		}
	case "left", "h":
		if r, ok := m.selectedFlow(); ok {
			m.foldFlow(m.snap.Flows[r.flow], true)
		}
	case "right", "l":
		if r, ok := m.selectedFlow(); ok {
			m.foldFlow(m.snap.Flows[r.flow], false)
		}
	case "a": // also ㅁ
		return m.approveFlowTask()
	case "c": // also ㅊ
		r, ok := m.selectedFlow()
		if !ok {
			return nil
		}
		v := m.snap.Flows[r.flow]
		if flow.Final(v.State) && !v.Running {
			return m.setFlash("flow " + v.ID + " is " + stateWords(v.State))
		}
		return m.pop.open(popupFlowAction("cancel", v, ""))
	case "R":
		r, ok := m.selectedFlow()
		if !ok {
			return nil
		}
		v := m.snap.Flows[r.flow]
		switch {
		case v.State == flow.FlowDone:
			return m.setFlash("flow " + v.ID + " is done")
		case v.Running:
			return m.setFlash("flow " + v.ID + " is running")
		}
		return m.pop.open(popupFlowAction("resume", v, ""))
	case "P":
		r, ok := m.selectedFlow()
		if !ok {
			return nil
		}
		v := m.snap.Flows[r.flow]
		if r.task < 0 {
			return m.setFlash("select a task to promote its worker")
		}
		t := v.Tasks[r.task]
		switch {
		case !t.Session:
			return m.setFlash("task " + cleanLine(t.ID) + " has no worker session yet")
		case t.State == flow.TaskRunning && v.Running:
			return m.setFlash("! task " + cleanLine(t.ID) + " is running; promote it once it stops")
		}
		return m.pop.open(popupFlowAction("promote", v, t.ID))
	}
	return nil
}

// approveFlowTask is 'a': the approve form for the selected task (or the
// flow's first task waiting for approval), which shows the rules it adds.
func (m *model) approveFlowTask() tea.Cmd {
	r, ok := m.selectedFlow()
	if !ok {
		return nil
	}
	v := m.snap.Flows[r.flow]
	i := approvalTask(v, r)
	if i < 0 {
		return m.setFlash("nothing waits for approval here")
	}
	t := v.Tasks[i]
	if t.NeedsRule || len(t.Approve) == 0 {
		return m.setFlash(fmt.Sprintf("! name the rule: adhoc flow approve %s %s --rule …", v.ID, cleanLine(t.ID)))
	}
	return m.pop.open(popupFlowAction("approve", v, t.ID))
}

// clickFlow handles a click on Flows row i: select it, follow it when it
// was already clicked within doubleClick.
func (m *model) clickFlow(i int) tea.Cmd {
	rows := m.flowRows()
	if i < 0 || i >= len(rows) {
		return nil
	}
	key := rows[i].key(m.snap)
	t := now()
	double := m.clickID == key && t.Sub(m.clickAt) <= doubleClick
	m.flowMove(rows, i)
	if double {
		m.clickID, m.clickAt = "", time.Time{}
		return m.flowKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	}
	m.clickID, m.clickAt = key, t
	return nil
}

// --- popups ---

// popupFlowNew opens the new-flow form (goal, folder, max-par, in-place,
// model).
func popupFlowNew() popupSpec {
	return popupSpec{title: " new flow ", width: 80, height: 24, steps: [][]string{{"form", "flow-new"}}}
}

// popupFlowFollow follows the flow of row r (`adhoc flow show --follow`:
// the live task list and the selected task's log), with r's task
// selected. The view exits on q, which closes the popup (-E).
func popupFlowFollow(s rpc.Snapshot, r flowRow) popupSpec {
	v := s.Flows[r.flow]
	args := []string{"flow", "show", v.ID, "--follow"}
	if r.task >= 0 {
		args = append(args, "--task", v.Tasks[r.task].ID)
	}
	return popupSpec{
		title:  tmux.FormatLiteral(" flow " + v.ID + " " + truncate(flowGoal(v), 40, "…") + " "),
		width:  90,
		height: 85,
		pct:    true,
		steps:  [][]string{args},
	}
}

// popupFlowAction runs a journal operation of flow v in its form (`adhoc
// form flow <verb> <id> [task]`): approve and cancel ask first; every
// verb shows its result or error.
func popupFlowAction(verb string, v rpc.FlowView, task string) popupSpec {
	args := []string{"form", "flow", verb, v.ID}
	if task != "" {
		args = append(args, task)
	}
	return popupSpec{
		title:  tmux.FormatLiteral(" " + verb + " flow " + v.ID + " "),
		width:  76,
		height: 22,
		steps:  [][]string{args},
	}
}

// --- rendering ---

// stateWords spells a flow or task state for people ("needs approval").
func stateWords(state string) string { return strings.ReplaceAll(state, "_", " ") }

// shortStateWords is stateWords for a narrow row: one short word.
func shortStateWords(state string) string {
	switch state {
	case flow.FlowBudgetExhausted:
		return "budget"
	case flow.FlowNeedsApproval:
		return "approve"
	case flow.FlowCancelled:
		return "cancel"
	}
	return stateWords(state)
}

// flowIcon is the glyph and colour of a flow or task state.
func (p painter) flowIcon(state string) (string, color.Color) {
	g := p.flowGlyphs()
	switch state {
	case flow.FlowPlanning, flow.FlowRunning: // == flow.TaskRunning
		if n := len(p.ic.Working); n > 0 {
			return p.ic.Working[((p.frame%n)+n)%n], p.th.Working
		}
		return p.ic.Busy, p.th.Working
	case flow.FlowDone:
		return p.ic.Done, p.th.Done
	case flow.FlowFailed:
		return p.ic.Error, p.th.Error
	case flow.FlowNeedsApproval:
		return g.approval, p.pulse()
	case flow.FlowBudgetExhausted:
		return "$", p.th.NeedsInput
	case flow.FlowCancelled:
		return g.cancelled, p.th.Exited
	case flow.TaskBlocked:
		return g.blocked, p.th.Muted
	case flow.TaskSkipped:
		return g.skipped, p.th.Muted
	case taskInterrupted:
		return g.cancelled, p.th.Exited
	}
	return g.pending, p.th.Idle
}

// taskInterrupted is how a task shows that is stored running while no
// runner holds its flow: R (adhoc flow resume) continues it.
const taskInterrupted = flow.TaskInterrupted

// shownTaskState is task t's state as the Flows tab shows it: running
// only while a runner holds flow v, else interrupted (field demo flow
// I6: a cancelled flow's task kept its spinner and a growing time).
func shownTaskState(v rpc.FlowView, t rpc.FlowTaskView) string {
	return flow.ShownTaskState(t.State, v.Running)
}

// stateColor colours a state word.
func (p painter) stateColor(state string) color.Color {
	switch state {
	case flow.FlowPlanning, flow.FlowRunning:
		return p.th.Working
	case flow.FlowDone:
		return p.th.Done
	case flow.FlowFailed:
		return p.th.Error
	case flow.FlowNeedsApproval:
		return p.pulse()
	case flow.FlowBudgetExhausted:
		return p.th.NeedsInput
	}
	return p.th.Muted
}

// flowSpendChip is the short spend of flow v for its row: against the
// cost budget ("$0.41/$1.00"), else the token budget ("182.4k/500k"), else
// the cost or the tokens alone ("" before any claude call).
func flowSpendChip(v rpc.FlowView) string {
	switch {
	case v.BudgetUSD > 0:
		return flow.FormatUSD(v.CostUSD) + "/" + flow.FormatUSD(v.BudgetUSD)
	case v.BudgetTokens > 0:
		return flow.FormatTokens(v.Tokens) + "/" + flow.FormatTokens(v.BudgetTokens)
	case v.CostUSD > 0:
		return flow.FormatUSD(v.CostUSD)
	case v.Tokens > 0:
		return flow.FormatTokens(v.Tokens) + " tok"
	}
	return ""
}

// flowSpendLine is the detail panel's account of flow v's spending and
// liveness events ("" when there is nothing to tell).
func flowSpendLine(v rpc.FlowView) string {
	if v.CostUSD == 0 && v.Tokens == 0 && v.BudgetUSD == 0 && v.BudgetTokens == 0 && v.Stalls+v.Timeouts == 0 {
		return ""
	}
	o := flow.Options{BudgetUSD: v.BudgetUSD, BudgetTokens: v.BudgetTokens}
	line := "spent " + flow.SpendText(o, flow.Spend{CostUSD: v.CostUSD, Usage: flow.Usage{Input: v.Tokens}})
	if v.Stalls > 0 {
		line += fmt.Sprintf(" · %d stalled", v.Stalls)
	}
	if v.Timeouts > 0 {
		line += fmt.Sprintf(" · %d timed out", v.Timeouts)
	}
	return line
}

// progressBar draws "▰▰▰▱▱" for done of total tasks.
func (p painter) progressBar(done, total int) []seg {
	g := p.flowGlyphs()
	n := 0
	if total > 0 {
		n = min((done*progressCells+total/2)/total, progressCells)
		if done > 0 && n == 0 {
			n = 1
		}
		if done < total && n == progressCells {
			n = progressCells - 1
		}
	}
	col := p.th.Accent
	if done == total && total > 0 {
		col = p.th.Done
	}
	return []seg{{text: strings.Repeat(g.full, n), fg: col}, {text: strings.Repeat(g.empty, progressCells-n), fg: p.th.Muted}}
}

// flowAge is how long flow v has been running, or ran for when it
// stopped.
func flowAge(v rpc.FlowView) string {
	end := now()
	if flow.Final(v.State) && !v.Running && !v.Updated.IsZero() {
		end = v.Updated
	}
	if v.Created.IsZero() {
		return ""
	}
	return fmtDur(end.Sub(v.Created))
}

// fmtDur formats a duration compactly: "45s", "12m", "3h", "2d".
func fmtDur(d time.Duration) string {
	switch {
	case d < time.Minute:
		return strconv.Itoa(max(int(d/time.Second), 0)) + "s"
	case d < time.Hour:
		return strconv.Itoa(int(d/time.Minute)) + "m"
	case d < 48*time.Hour:
		return strconv.Itoa(int(d/time.Hour)) + "h"
	}
	return strconv.Itoa(int(d/(24*time.Hour))) + "d"
}

// flowLines draws a flow row: in the full layout
//
//	▌ ▾ ⠋ README에 사용법을 추가하고 add…
//	      ▰▰▰▱▱ 3/5 · running · 2m
//
// and in the compact layout the first line with "3/5" at its end.
func (p painter) flowLines(s rpc.Snapshot, v rpc.FlowView, selected, expanded bool, match []int) []string {
	g := p.flowGlyphs()
	var bg color.Color
	bar := " "
	if selected {
		bg, bar = p.th.SelBg, p.ic.Bar
	}
	barCol := p.th.Accent
	if s.Focus == rpc.FocusSlot {
		barCol = p.th.Muted
	}
	mark := g.folded
	if expanded {
		mark = g.unfolded
	}
	icon, iconCol := p.flowIcon(v.State)
	count := fmt.Sprintf("%d/%d", v.Done, v.Total)
	lead := []seg{{text: bar, fg: barCol}, {text: " " + mark + " ", fg: p.th.Muted}, {text: icon, fg: iconCol}, {text: " "}}
	flex := p.w - segsWidth(lead) - 1
	if p.compact {
		flex -= 1 + textWidth(count)
	}
	full := flowGoal(v)
	goal := truncate(full, max(flex, 0), p.ic.Ellipsis)
	keep := utf8.RuneCountInString(goal)
	if goal != full {
		keep -= utf8.RuneCountInString(p.ic.Ellipsis)
	}
	nameCol := p.th.Fg
	if v.State == flow.FlowDone || v.State == flow.FlowCancelled {
		nameCol = p.th.Muted
	}
	first := append(lead, highlight(goal, match, keep, seg{fg: nameCol, bold: v.State == flow.FlowNeedsApproval}, p.th.Accent)...)
	if p.compact {
		gap := max(flex-textWidth(goal), 0) + 1
		first = append(first, seg{text: strings.Repeat(" ", gap)}, seg{text: count, fg: p.th.Muted})
		return []string{p.line(bg, first...)}
	}
	second := []seg{{text: bar, fg: barCol}, {text: "     "}}
	second = append(second, p.progressBar(v.Done, v.Total)...)
	second = append(second, seg{text: " " + count, fg: p.th.Fg})
	sep := " " + p.ic.Dot + " "
	rest := p.w - segsWidth(second) - 1
	words := stateWords(v.State)
	if textWidth(sep)+textWidth(words) > rest {
		// The default 34-cell sidebar: a short word rather than none
		// (field demo flow I7: "budget exhausted" fell off, the age stayed).
		words = shortStateWords(v.State)
	}
	age := flowAge(v)
	if w := textWidth(sep) + textWidth(words); w <= rest {
		second = append(second, seg{text: sep, fg: p.th.Muted}, seg{text: words, fg: p.stateColor(v.State)})
		rest -= w
	}
	if w := textWidth(sep) + textWidth(age); age != "" && w <= rest {
		second = append(second, seg{text: sep, fg: p.th.Muted}, seg{text: age, fg: p.th.Muted})
		rest -= w
	}
	if chip := flowSpendChip(v); chip != "" && textWidth(sep)+textWidth(chip) <= rest {
		col := p.th.Muted
		if v.State == flow.FlowBudgetExhausted {
			col = p.th.NeedsInput
		}
		second = append(second, seg{text: sep, fg: p.th.Muted}, seg{text: chip, fg: col})
	}
	return []string{p.line(bg, first...), p.line(bg, second...)}
}

// flowTaskLine draws a task row:
//
//	▌     ✓ scan-readme explorer
//	▌     ! rm-build implementer ×2 approve
//
// "×2" is the attempt after a failed review; a task waiting for approval
// is drawn in the needs-input colour with an "approve" chip.
func (p painter) flowTaskLine(s rpc.Snapshot, v rpc.FlowView, t rpc.FlowTaskView, selected bool) string {
	t.State = shownTaskState(v, t)
	var bg color.Color
	bar := " "
	if selected {
		bg, bar = p.th.SelBg, p.ic.Bar
	}
	barCol := p.th.Accent
	if s.Focus == rpc.FocusSlot {
		barCol = p.th.Muted
	}
	icon, iconCol := p.flowIcon(t.State)
	waiting := t.State == flow.TaskNeedsApproval
	segs := []seg{{text: bar, fg: barCol}, {text: "     "}, {text: icon, fg: iconCol}, {text: " "}}
	flex := p.w - segsWidth(segs) - 1
	id := cleanLine(t.ID)
	var chips []seg
	// The approve chip may shorten the task id (to 6 cells); the attempt
	// and the role only take the room the id leaves.
	addChip := func(text string, col color.Color, bold, required bool) {
		need := 1 + textWidth(text)
		floor := textWidth(id)
		if required {
			floor = min(floor, 6)
		}
		if flex-need < floor {
			return
		}
		flex -= need
		chips = append(chips, seg{text: " "}, seg{text: text, fg: col, bold: bold})
	}
	if waiting {
		addChip("approve", p.pulse(), true, true)
	}
	if t.Attempt > 1 {
		addChip("×"+strconv.Itoa(t.Attempt), p.th.NeedsInput, false, false)
	}
	if role := cleanLine(t.Role); role != "" {
		addChip(role, p.th.Muted, false, false)
	}
	nameCol := p.th.Fg
	switch t.State {
	case flow.TaskNeedsApproval:
		nameCol = p.pulse()
	case flow.TaskFailed:
		nameCol = p.th.Error
	case flow.TaskPending, flow.TaskBlocked, flow.TaskSkipped:
		nameCol = p.th.Muted
	}
	name := truncate(id, max(flex, 1), p.ic.Ellipsis)
	segs = append(segs, seg{text: name, fg: nameCol, bold: waiting})
	return p.line(bg, append(segs, chips...)...)
}

// flowPanel is the detail panel of the selected row, at most room lines:
// for a flow its goal, folder, state and stage or error; for a task its
// title, role and attempt, state and detail, and for a task waiting for
// approval the rules 'a' adds.
func (p painter) flowPanel(s rpc.Snapshot, r flowRow, room int) []string {
	room = min(room, panelMaxLines)
	if room < 2 || p.w < 8 {
		return nil
	}
	text := func(t string, col color.Color) string {
		return p.line(nil, seg{text: " " + truncate(t, p.w-2, p.ic.Ellipsis), fg: col})
	}
	wrapped := func(t string, col color.Color, n int) []string {
		var out []string
		for _, l := range wrap(t, p.w-2, n, p.ic.Ellipsis) {
			out = append(out, text(l, col))
		}
		return out
	}
	v := s.Flows[r.flow]
	var out []string
	if r.task < 0 {
		out = append(out, p.rule(" flow "+v.ID+" "))
		out = append(out, wrapped(v.Goal, p.th.Fg, 2)...)
		out = append(out, text(truncateLeft(shortPath(cleanLine(v.Cwd)), p.w-2, p.ic.Ellipsis), p.th.Muted))
		state := stateWords(v.State)
		if v.Running && flow.Final(v.State) {
			state += " (runner stopping)"
		}
		out = append(out, text(fmt.Sprintf("%s %s %d/%d tasks %s %s", state, p.ic.Dot, v.Done, v.Total, p.ic.Dot, flowAge(v)), p.stateColor(v.State)))
		if line := flowSpendLine(v); line != "" {
			col := p.th.Muted
			if v.State == flow.FlowBudgetExhausted || v.Stalls+v.Timeouts > 0 {
				col = p.th.NeedsInput
			}
			out = append(out, wrapped(line, col, 2)...)
		}
		switch {
		case v.Error != "":
			col := p.th.Error
			switch v.State {
			case flow.FlowNeedsApproval:
				col = p.pulse() // the runner's note, not a failure
			case flow.FlowBudgetExhausted:
				col = p.th.NeedsInput
			}
			out = append(out, wrapped(v.Error, col, max(room-len(out), 1))...)
		case v.Detail != "":
			out = append(out, wrapped(v.Detail, p.th.Muted, max(room-len(out), 1))...)
		}
		return out[:min(len(out), room)]
	}
	t := v.Tasks[r.task]
	out = append(out, p.rule(" "+truncate(cleanLine(t.ID), max(p.w-6, 1), p.ic.Ellipsis)+" "))
	if t.Title != "" {
		out = append(out, wrapped(t.Title, p.th.Fg, 2)...)
	}
	info := cleanLine(t.Role) + " " + p.ic.Dot + " " + cleanLine(t.Kind)
	if t.Attempt > 0 {
		info += fmt.Sprintf(" %s try %d", p.ic.Dot, t.Attempt)
	}
	out = append(out, text(info, p.th.Muted))
	t.State = shownTaskState(v, t)
	state := stateWords(t.State)
	if !t.Started.IsZero() {
		end := now()
		if !t.Ended.IsZero() && t.State != flow.TaskRunning {
			end = t.Ended
		} else if t.State == taskInterrupted && !v.Updated.IsZero() {
			end = v.Updated // stopped with the flow: no growing elapsed time
		}
		state += " " + p.ic.Dot + " " + fmtDur(end.Sub(t.Started))
	}
	out = append(out, text(state, p.stateColor(t.State)))
	if t.State == flow.TaskNeedsApproval {
		if t.NeedsRule || len(t.Approve) == 0 {
			out = append(out, wrapped("a needs a rule: adhoc flow approve "+v.ID+" "+t.ID+" --rule …", p.pulse(), 2)...)
		} else {
			out = append(out, wrapped("a allows "+strings.Join(t.Approve, ", "), p.pulse(), 2)...)
		}
	}
	if t.Detail != "" {
		out = append(out, wrapped(t.Detail, p.th.Muted, max(room-len(out), 1))...)
	}
	return out[:min(len(out), room)]
}

// flowsEmpty is the list when there are no flows.
func (p painter) flowsEmpty(budget int) []string {
	out := []string{
		p.line(nil),
		p.center(seg{text: "no flows yet", fg: p.th.Muted}),
		p.center(seg{text: "press ", fg: p.th.Muted}, seg{text: "N", fg: p.th.Accent, bold: true}, seg{text: " for a new flow", fg: p.th.Muted}),
		p.center(seg{text: `or adhoc flow new "<goal>"`, fg: p.th.Muted}),
	}
	if budget > 0 && len(out) > budget {
		out = out[len(out)-budget:]
	}
	return out
}

// flowsFooter is the key hints of the Flows tab.
func (p painter) flowsFooter(s rpc.Snapshot, flash string, editing bool, r flowRow, haveRow bool) []string {
	// In priority order: the keys that apply to the selected row first.
	hints := []hint{{"enter", "follow"}}
	if haveRow {
		v := s.Flows[r.flow]
		if i := approvalTask(v, r); i >= 0 {
			hints = append(hints, hint{"a", "approve"})
		}
		if r.task >= 0 && v.Tasks[r.task].Session {
			hints = append(hints, hint{"P", "promote"})
		}
		switch {
		case !flow.Final(v.State) || v.Running:
			hints = append(hints, hint{"c", "cancel"})
		case v.State != flow.FlowDone:
			hints = append(hints, hint{"R", "resume"})
		}
	}
	hints = append(hints, hint{"N", "new"}, hint{"/", "filter"}, hint{"tab", tabName(nextTab(s, rpc.TabFlows, 1))},
		hint{"?", "keys"}, hint{"q", "back"})
	switch {
	case editing:
		hints = editingHints
	case s.Focus == rpc.FocusSlot:
		hints = globalHints(s)
	case !haveRow:
		hints = []hint{{"N", "new flow"}, {"tab", tabName(nextTab(s, rpc.TabFlows, 1))}, {"?", "keys"}, {"q", "back"}}
	}
	return p.footerWith(flash, hints)
}

// flowsLayout composes the Flows tab: header, tab line, filter, the flow
// list, the detail panel and the key hints, in at most height lines
// (0 = unlimited).
func flowsLayout(s rpc.Snapshot, rows []flowRow, cursor, height int, open map[string]bool, o renderOpts, p painter) frame {
	var f frame
	head := p.header(s)
	tl, tabHits := p.tabLine(s, rpc.TabFlows)
	for _, h := range tabHits {
		h.y = len(head)
		f.hits = append(f.hits, h)
	}
	head = append(head, tl)
	if o.banner != "" {
		head = append(head, p.line(nil, seg{text: " " + o.banner, fg: p.th.Error, bold: true}))
	}
	if o.filter != nil {
		line, cx := p.filterLine(*o.filter)
		head = append(head, line)
		if cx >= 0 {
			f.cursor = tea.NewCursor(cx, len(head)-1)
		}
	}
	var sel flowRow
	haveRow := cursor >= 0 && cursor < len(rows)
	if haveRow {
		sel = rows[cursor]
	}
	foot := p.flowsFooter(s, o.flash, o.filter != nil && o.filter.cursorX >= 0, sel, haveRow)
	budget := 0
	if height > 0 {
		budget = height - len(head) - len(foot)
		if budget < 2 {
			foot = nil
			budget = max(height-len(head), 1)
		}
	}
	entries := make([]entry, len(rows))
	need := 0
	for i, r := range rows {
		n := 1
		if r.task < 0 && !p.compact {
			n = 2
		}
		entries[i] = entry{n: n, session: i}
		need += n
	}
	var panel []string
	if !p.compact && haveRow {
		room := panelMaxLines
		if budget > 0 {
			room = min(room, budget-min(need, minListLines)-1)
		}
		panel = p.flowPanel(s, sel, room)
		budget = max(budget-len(panel), 0)
	}
	var list []string
	var rowAt []int
	switch {
	case len(s.Flows) == 0:
		list = p.flowsEmpty(budget)
	case len(rows) == 0:
		list = p.noMatch(budget, "flow")
	default:
		list, rowAt = p.window(entries, cursor, budget, func(e entry) []string {
			r := rows[e.session]
			v := s.Flows[r.flow]
			if r.task < 0 {
				return p.flowLines(s, v, e.session == cursor, flowExpanded(v, open), r.match)
			}
			return []string{p.flowTaskLine(s, v, v.Tasks[r.task], e.session == cursor)}
		})
	}
	lines := head
	top := len(lines)
	for i, row := range rowAt {
		if row >= 0 {
			f.hits = append(f.hits, hit{y: top + i, x0: 0, x1: p.w, session: row})
		}
	}
	lines = append(lines, list...)
	if height > 0 {
		for len(lines) < height-len(foot)-len(panel) {
			lines = append(lines, p.line(nil))
		}
	}
	lines = append(lines, panel...)
	lines = append(lines, foot...)
	if height > 0 && len(lines) > height {
		lines = lines[:height]
	}
	f.lines = lines
	return f
}

// flowsAnimating is the animation step the Flows tab needs: 1 while a
// flow or task spins, pulseFrames while one only waits for approval.
func flowsAnimating(s rpc.Snapshot) int {
	steps := 0
	for _, v := range s.Flows {
		switch v.State {
		case flow.FlowPlanning, flow.FlowRunning:
			return 1
		case flow.FlowNeedsApproval:
			steps = pulseFrames
		}
		for _, t := range v.Tasks {
			switch t.State {
			case flow.TaskRunning:
				if v.Running {
					return 1
				}
			case flow.TaskNeedsApproval:
				steps = pulseFrames
			}
		}
	}
	return steps
}

// flowAlerts counts the flows with a task waiting for approval (the tab
// line's mark).
func flowAlerts(s rpc.Snapshot) int {
	n := 0
	for _, v := range s.Flows {
		if v.State == flow.FlowNeedsApproval ||
			slices.ContainsFunc(v.Tasks, func(t rpc.FlowTaskView) bool { return t.State == flow.TaskNeedsApproval }) {
			n++
		}
	}
	return n
}
