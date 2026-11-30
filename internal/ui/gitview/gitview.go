// Package gitview is the git popup (`adhoc git`, M-g; spec §6.11): tabs
// Status | Diff | Log for one session's work tree, with commit (a message
// editor, an optional `claude -p` suggestion, always confirmed), push
// (never prompts: gitx runs git with GIT_TERMINAL_PROMPT=0 and ssh
// BatchMode), and tig or lazygit run inside the popup when installed.
//
// Every git call goes through internal/gitx and runs as a tea.Cmd, so the
// view never blocks on git; untrusted text (file names, diff contents,
// commit messages, git's errors) is cleaned before it is drawn.
package gitview

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/ChahwanSong/adhoc/internal/gitx"
	"github.com/ChahwanSong/adhoc/internal/ui/keys"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

// Tab is one view of the popup.
type Tab int

// The tabs, in display order.
const (
	TabStatus Tab = iota
	TabDiff
	TabLog
	numTabs
)

var tabNames = [numTabs]string{"Status", "Diff", "Log"}

func (t Tab) String() string {
	if t >= 0 && t < numTabs {
		return tabNames[t]
	}
	return "Tab(" + strconv.Itoa(int(t)) + ")"
}

// ParseTab maps "status", "diff" or "log" to its tab.
func ParseTab(s string) (Tab, bool) {
	for i, n := range tabNames {
		if strings.EqualFold(s, n) {
			return Tab(i), true
		}
	}
	return 0, false
}

// Actions the popup can open with (Options.Action).
const (
	ActionCommit = "commit" // open the commit message editor
	ActionPush   = "push"   // ask to push the current branch
)

// LogCount is how many commits the Log tab shows.
const LogCount = 200

// loadTimeout bounds one refresh (status, files, diffs and log; each git
// call also has gitx's own limit).
const loadTimeout = 30 * time.Second

// Options configure the popup.
type Options struct {
	Title string // session name, shown in the title
	Dir   string // the session's working directory
	// Remote is the push remote given on the command line ("" = the
	// branch's own configuration, then RemoteFor, then the only remote or
	// origin; see gitx.ResolvePush).
	Remote string
	// RemoteFor is the configured push remote for a work tree (config
	// [git] remote); nil = none. It runs off the UI goroutine.
	RemoteFor func(repo string) string
	// Refresh tells the daemon the repository changed (git.refresh), so
	// the session badges update at once instead of on the next poll; nil
	// = nothing to tell.
	Refresh func(cwd, repo string)
	Tab     Tab    // initial tab
	Action  string // "" | ActionCommit | ActionPush: started once loaded
	Theme   theme.Theme
	// Suggest proposes commit messages (ctrl+g in the editor); nil leaves
	// the key out.
	Suggest Suggester
	// Delta, Tig and Lazygit are the tools' paths ("" = not installed; see
	// LookTools). Without delta the diff uses the internal colorizer.
	Delta, Tig, Lazygit string
	// Err is shown instead of a repository (e.g. no session is shown).
	Err error
}

// LookTools fills Delta, Tig and Lazygit from PATH.
func (o *Options) LookTools() {
	look := func(name string) string {
		p, err := exec.LookPath(name)
		if err != nil {
			return ""
		}
		return p
	}
	o.Delta, o.Tig, o.Lazygit = look("delta"), look("tig"), look("lazygit")
}

// Run shows the popup on the terminal until it is closed.
func Run(o Options) error {
	_, err := tea.NewProgram(newModel(o), theme.ProgramColorProfile()).Run()
	return err
}

type mode int

const (
	modeBrowse mode = iota
	modeEdit
	modeConfirmCommit
	modeConfirmPush
	modeBusy
	modeResult
)

// data is one refresh's result.
type data struct {
	status       gitx.Status
	files        []gitx.Change
	more         bool // files truncated
	staged, work string
	log          string
	op           string // operation in progress (gitx.InProgress)
	// diffLines is the Diff tab, rendered by delta when it is installed
	// (nil = use the internal colorizer).
	diffLines []string
}

type loadedMsg struct {
	seq int
	d   data
	err error
}

type commitDoneMsg struct {
	subject string
	err     error
	// moved: the work tree changed after the confirmation; nothing was
	// committed and this is what it holds now.
	moved *commitSnap
}

// commitSnap is what a commit would record, read when the user asks to
// commit and again right before committing.
type commitSnap struct {
	status       gitx.Status
	files        []gitx.Change
	more         bool
	staged, work string // the diffs (work only matters for commit -a)
	// indexTree / allTree are the full-state identities of what `git commit`
	// and `git commit -a` record (gitx.CommitTrees). The diffs above are
	// capped for display, so they alone cannot detect a change beyond the
	// cap between the confirmation and the commit.
	indexTree, allTree string
}

// digest identifies what a commit (with all: commit -a) would record.
func (s commitSnap) digest(all bool) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00%d %d %d\x00", s.status.Head, s.status.Branch, s.status.Staged, s.status.Unstaged, s.status.Conflicts)
	fmt.Fprintf(h, "index=%s\x00", s.indexTree)
	if all {
		fmt.Fprintf(h, "all=%s\x00", s.allTree)
	}
	for _, c := range s.files {
		if c.Kind != gitx.ChangeUntracked {
			fmt.Fprintf(h, "%c%c%c %s\x00%s\x00", c.Kind, c.Index, c.Work, c.Path, c.Orig)
		}
	}
	h.Write([]byte(s.staged))
	if all {
		h.Write([]byte{0})
		h.Write([]byte(s.work))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// committed lists the changes a commit (with all: commit -a) records.
func (s commitSnap) committed(all bool) []gitx.Change {
	var out []gitx.Change
	for _, c := range s.files {
		tracked := c.Kind == gitx.ChangeOrdinary || c.Kind == gitx.ChangeRenamed
		if tracked && (c.Staged() || (all && c.Unstaged())) {
			out = append(out, c)
		}
	}
	return out
}

// untracked lists the untracked files (never committed).
func (s commitSnap) untracked() []string {
	var out []string
	for _, c := range s.files {
		if c.Kind == gitx.ChangeUntracked {
			out = append(out, c.Path)
		}
	}
	return out
}

// takeSnap reads what a commit in dir would record.
func takeSnap(ctx context.Context, dir string) (commitSnap, error) {
	var s commitSnap
	var err error
	if s.status, err = gitx.GetStatus(ctx, dir); err != nil {
		return s, err
	}
	if s.files, s.more, err = gitx.Files(ctx, dir); err != nil {
		return s, err
	}
	if s.staged, err = gitx.Diff(ctx, dir, true); err != nil {
		return s, err
	}
	if s.work, err = gitx.Diff(ctx, dir, false); err != nil {
		return s, err
	}
	s.indexTree, s.allTree, err = gitx.CommitTrees(ctx, dir)
	return s, err
}

// CommitState reads what a commit in dir (with all: commit -a) would
// record: a digest that changes whenever that does, and the untracked
// files it leaves out. The CLI compares digests taken before and after
// its question, like the view does.
func CommitState(ctx context.Context, dir string, all bool) (digest string, untracked []string, err error) {
	s, err := takeSnap(ctx, dir)
	if err != nil {
		return "", nil, err
	}
	return s.digest(all), s.untracked(), nil
}

type commitCheckMsg struct {
	snap commitSnap
	err  error
}

type pushTargetMsg struct {
	t   gitx.PushTarget
	err error
}

type pushDoneMsg struct {
	branch, remote string
	err            error
}

type suggestMsg struct {
	seq  int
	text string
	err  error
}

type toolDoneMsg struct {
	name string
	err  error
}

type model struct {
	o    Options
	st   styles
	w, h int

	tab  Tab
	mode mode
	off  [numTabs]int // first body line shown, per tab
	hoff int          // horizontal scroll in cells

	seq     int // latest refresh
	loading bool
	loaded  bool
	d       data
	lines   [numTabs][]string
	loadErr string

	note    string // footer message until the next key
	noteErr bool

	// commit
	editor     textarea.Model
	all        bool // commit -a
	edMsg      string
	edErr      bool
	suggestSeq int
	suggesting bool
	cancel     context.CancelFunc // stops the suggestion or the push

	busy    string   // modeBusy text
	result  []string // modeResult text (raw, wrapped when drawn)
	resOK   bool
	pending string // Options.Action, started after the first load

	snap        commitSnap      // what the confirmed commit records
	confirmWarn string          // shown on the commit confirmation
	target      gitx.PushTarget // the confirmed push
	marks       []int           // Diff tab lines starting a file (n/N)
}

func newModel(o Options) *model {
	st := newStyles(o.Theme)
	m := &model{o: o, st: st, w: 80, h: 24, tab: o.Tab, pending: o.Action}
	if m.tab < 0 || m.tab >= numTabs {
		m.tab = TabStatus
	}
	m.editor = newEditor(st)
	return m
}

func newEditor(st styles) textarea.Model {
	ed := textarea.New()
	ed.Prompt = ""
	ed.ShowLineNumbers = false
	// One line: a multi-line placeholder draws only its first line muted.
	ed.Placeholder = "summary line, then a blank line and an optional body"
	ed.CharLimit = 0
	// A real terminal cursor lets the Korean IME draw its preedit in place.
	ed.SetVirtualCursor(false)
	ts := textarea.DefaultStyles(true)
	for _, s := range []*textarea.StyleState{&ts.Focused, &ts.Blurred} {
		s.Text = st.text
		s.Placeholder = st.muted
		s.CursorLine = st.text
		s.EndOfBuffer = st.muted
	}
	ed.SetStyles(ts)
	return ed
}

func (m *model) Init() tea.Cmd {
	if m.o.Err != nil {
		return nil
	}
	return m.reload()
}

// reload starts a refresh; results of older refreshes are dropped.
func (m *model) reload() tea.Cmd {
	m.seq++
	m.loading = true
	seq, dir, delta, width := m.seq, m.o.Dir, m.o.Delta, m.bodyWidth()
	return func() tea.Msg {
		d, err := load(dir, delta, width)
		return loadedMsg{seq: seq, d: d, err: err}
	}
}

// load reads everything the tabs show.
func load(dir, delta string, width int) (data, error) {
	ctx, cancel := context.WithTimeout(context.Background(), loadTimeout)
	defer cancel()
	var d data
	var err error
	if d.status, err = gitx.GetStatus(ctx, dir); err != nil {
		return d, err
	}
	if d.op, err = gitx.InProgress(ctx, dir); err != nil {
		return d, err
	}
	if d.files, d.more, err = gitx.Files(ctx, dir); err != nil {
		return d, err
	}
	if d.staged, err = gitx.Diff(ctx, dir, true); err != nil {
		return d, err
	}
	if d.work, err = gitx.Diff(ctx, dir, false); err != nil {
		return d, err
	}
	if d.log, err = gitx.Log(ctx, dir, LogCount); err != nil {
		return d, err
	}
	if delta != "" {
		d.diffLines = deltaSections(ctx, delta, d.staged, d.work, width)
	}
	return d, nil
}

// deltaSections renders both diffs with delta, or returns nil when delta
// fails (the internal colorizer is used then).
func deltaSections(ctx context.Context, bin, staged, work string, width int) []string {
	var out []string
	for _, sec := range []struct{ title, diff string }{{"staged", staged}, {"unstaged", work}} {
		if sec.diff == "" {
			continue
		}
		lines, err := runDelta(ctx, bin, sec.diff, width)
		if err != nil {
			return nil
		}
		out = append(out, "\x00"+sec.title) // section marker, styled in render
		out = append(out, lines...)
		out = append(out, "")
	}
	if out == nil {
		out = []string{}
	}
	return out
}

func (m *model) bodyWidth() int  { return max(m.w-2, 10) }
func (m *model) bodyHeight() int { return max(m.h-4, 1) }

// render rebuilds the tabs' lines from m.d.
func (m *model) render() {
	st := m.st
	m.lines[TabStatus] = st.statusLines(m.d.status, m.d.files, m.d.more)

	var diff []string
	section := func(title string) string {
		return st.title.Render("── " + title + " changes ──")
	}
	if m.d.diffLines != nil {
		for _, l := range m.d.diffLines {
			if t, ok := strings.CutPrefix(l, "\x00"); ok {
				l = section(t)
			}
			diff = append(diff, l)
		}
	} else {
		for _, sec := range []struct{ title, diff string }{{"staged", m.d.staged}, {"unstaged", m.d.work}} {
			if sec.diff == "" {
				continue
			}
			diff = append(diff, section(sec.title))
			diff = append(diff, st.colorDiff(sec.diff)...)
			diff = append(diff, "")
		}
	}
	m.marks = m.marks[:0]
	for i, l := range diff {
		if p := ansi.Strip(l); strings.HasPrefix(p, "diff --git ") || strings.HasPrefix(p, "diff --cc ") || strings.HasPrefix(p, "diff --combined ") {
			m.marks = append(m.marks, i)
		}
	}
	if len(diff) == 0 {
		diff = append(diff, st.ok.Render("✓ no changes to tracked files"))
	}
	if n := m.d.status.Untracked; n > 0 {
		diff = append(diff, st.muted.Render(fmt.Sprintf("%d untracked %s not shown (see Status)", n, plural(n, "file", "files"))))
	}
	m.lines[TabDiff] = diff

	if logLines := st.colorLog(m.d.log); len(logLines) > 0 {
		m.lines[TabLog] = logLines
	} else {
		m.lines[TabLog] = []string{st.muted.Render("no commits yet")}
	}
	for t := range m.off {
		m.off[t] = m.clampOff(Tab(t), m.off[t])
	}
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func (m *model) clampOff(t Tab, off int) int {
	return min(max(off, 0), max(len(m.lines[t])-m.bodyHeight(), 0))
}

func (m *model) setNote(s string, isErr bool) { m.note, m.noteErr = s, isErr }

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		oldW := m.w
		m.w, m.h = msg.Width, msg.Height
		m.editor.SetWidth(m.bodyWidth())
		m.editor.SetHeight(max(m.h-7, 3)) // room for the untracked-files note
		for t := range m.off {
			m.off[t] = m.clampOff(Tab(t), m.off[t])
		}
		// delta lays the diff out for a width: render it again.
		if m.o.Delta != "" && m.w != oldW && m.o.Err == nil {
			return m, m.reload()
		}
		return m, nil
	case loadedMsg:
		return m.onLoaded(msg)
	case commitDoneMsg:
		return m.commitDone(msg)
	case commitCheckMsg:
		return m.commitChecked(msg)
	case pushTargetMsg:
		return m.pushResolved(msg)
	case pushDoneMsg:
		return m.pushDone(msg)
	case suggestMsg:
		if msg.seq != m.suggestSeq || !m.suggesting {
			return m, nil
		}
		m.suggesting, m.cancel = false, nil
		if msg.err != nil {
			m.edMsg, m.edErr = "✗ suggestion failed: "+oneLine(msg.err.Error()), true
			return m, nil
		}
		m.editor.SetValue(msg.text)
		m.edMsg, m.edErr = "suggested by claude: edit it, then ctrl+s", false
		return m, nil
	case toolDoneMsg:
		if msg.err != nil {
			m.setNote("✗ "+msg.name+": "+oneLine(msg.err.Error()), true)
		}
		return m, tea.Batch(m.reload(), m.tellDaemon())
	case tea.KeyPressMsg:
		return m.key(msg)
	case tea.PasteMsg:
		if m.mode == modeEdit {
			var cmd tea.Cmd
			m.editor, cmd = m.editor.Update(msg)
			return m, cmd
		}
	}
	return m, nil
}

func (m *model) onLoaded(msg loadedMsg) (tea.Model, tea.Cmd) {
	if msg.seq != m.seq {
		return m, nil
	}
	m.loading = false
	if msg.err != nil {
		m.loadErr = loadError(msg.err, m.o.Dir)
		m.loaded = false
		m.pending = ""
		return m, nil
	}
	m.loadErr, m.loaded, m.d = "", true, msg.d
	m.render()
	if a := m.pending; a != "" {
		m.pending = ""
		switch a {
		case ActionCommit:
			return m, m.startCommit()
		case ActionPush:
			return m, m.startPush()
		}
	}
	return m, nil
}

// tellDaemon sends git.refresh for the work tree (Options.Refresh), so the
// badges show a commit, a push or tig's work at once.
func (m *model) tellDaemon() tea.Cmd {
	if m.o.Refresh == nil {
		return nil
	}
	fn, dir, repo := m.o.Refresh, m.o.Dir, m.d.status.Repo
	return func() tea.Msg {
		fn(dir, repo)
		return nil
	}
}

// quit closes the view, telling the daemon to re-check the badges first
// (the user may have changed the repository from here).
func (m *model) quit() tea.Cmd {
	if m.o.Refresh != nil && m.o.Err == nil {
		m.o.Refresh(m.o.Dir, m.d.status.Repo)
	}
	return tea.Quit
}

func loadError(err error, dir string) string {
	switch {
	case errors.Is(err, gitx.ErrNotRepo):
		return oneLine(dir) + " is not inside a git work tree"
	case errors.Is(err, context.DeadlineExceeded):
		return "git did not answer in time (" + loadTimeout.String() + "); press r to retry"
	}
	return oneLine(err.Error())
}

// letter returns the Latin key of a printable key press (Hangul jamo
// mapped, so the keys work in the Korean IME's Hangul mode), or tea's key
// name for special keys.
func letter(k tea.KeyPressMsg) string {
	if rs := []rune(k.Text); len(rs) == 1 && k.Mod&^tea.ModShift == 0 {
		return string(keys.Latin(rs[0]))
	}
	return k.String()
}

func (m *model) key(k tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if k.String() == "ctrl+c" {
		if m.cancel != nil {
			m.cancel()
		}
		return m, m.quit()
	}
	switch m.mode {
	case modeEdit:
		return m.editKey(k)
	case modeConfirmCommit:
		switch letter(k) {
		case "y":
			return m, m.commit()
		case "n", "esc", "q":
			m.mode, m.confirmWarn = modeEdit, ""
			return m, m.editor.Focus()
		}
		return m, nil
	case modeConfirmPush:
		switch letter(k) {
		case "y":
			return m, m.push()
		case "n", "esc", "q":
			m.mode = modeBrowse
		}
		return m, nil
	case modeBusy:
		if k.String() == "esc" && m.cancel != nil { // only a push can be stopped
			m.cancel()
		}
		return m, nil
	case modeResult:
		m.mode, m.result = modeBrowse, nil
		return m, nil
	}
	return m.browseKey(k)
}

func (m *model) browseKey(k tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	m.note = ""
	body := m.bodyHeight()
	switch l := letter(k); l {
	case "q", "esc":
		return m, m.quit()
	case "n":
		m.jump(1)
	case "N":
		m.jump(-1)
	case "tab":
		m.switchTab(1)
	case "shift+tab":
		m.switchTab(-1)
	case "1", "2", "3":
		m.tab, m.hoff = Tab(l[0]-'1'), 0
	case "s":
		m.tab, m.hoff = TabStatus, 0
	case "d":
		m.tab, m.hoff = TabDiff, 0
	case "o":
		m.tab, m.hoff = TabLog, 0
	case "j", "down":
		m.scroll(1)
	case "k", "up":
		m.scroll(-1)
	case "pgdown", "space", "f", "ctrl+d":
		m.scroll(body)
	case "pgup", "b", "ctrl+u":
		m.scroll(-body)
	case "g", "home":
		m.off[m.tab] = 0
	case "G", "end":
		m.off[m.tab] = m.clampOff(m.tab, len(m.lines[m.tab]))
	case "right":
		m.hoff = min(m.hoff+8, max(m.maxWidth()-m.bodyWidth(), 0))
	case "left":
		m.hoff = max(m.hoff-8, 0)
	case "r":
		m.setNote("refreshing…", false)
		return m, m.reload()
	case "c":
		return m, m.startCommit()
	case "p":
		return m, m.startPush()
	case "t":
		return m, m.tool("tig", m.o.Tig)
	case "l":
		return m, m.tool("lazygit", m.o.Lazygit)
	}
	return m, nil
}

func (m *model) switchTab(d int) {
	m.tab = Tab((int(m.tab) + d + int(numTabs)) % int(numTabs))
	m.hoff = 0
}

func (m *model) scroll(n int) { m.off[m.tab] = m.clampOff(m.tab, m.off[m.tab]+n) }

// jump scrolls the Diff tab to the next (dir 1) or previous (-1) file.
func (m *model) jump(dir int) {
	if len(m.marks) == 0 {
		return
	}
	m.tab = TabDiff
	cur := m.off[TabDiff]
	target := -1
	if dir > 0 {
		for _, i := range m.marks {
			if i > cur {
				target = i
				break
			}
		}
	} else {
		for j := len(m.marks) - 1; j >= 0; j-- {
			if m.marks[j] < cur {
				target = m.marks[j]
				break
			}
		}
	}
	if target >= 0 {
		m.off[TabDiff] = m.clampOff(TabDiff, target)
	}
}

// maxWidth is the widest line of the current tab, in cells.
func (m *model) maxWidth() int {
	w := 0
	for _, l := range m.lines[m.tab] {
		w = max(w, ansi.StringWidth(l))
	}
	return w
}

// tool runs tig or lazygit on the popup's terminal in the work tree.
func (m *model) tool(name, path string) tea.Cmd {
	if path == "" {
		m.setNote(name+" is not installed", true)
		return nil
	}
	if !m.loaded {
		m.setNote("no git work tree here", true)
		return nil
	}
	cmd := exec.Command(path)
	cmd.Dir = m.d.status.Repo
	return tea.ExecProcess(cmd, func(err error) tea.Msg { return toolDoneMsg{name, err} })
}

// startCommit opens the message editor when there is something to commit.
func (m *model) startCommit() tea.Cmd {
	if !m.loaded {
		m.setNote("no git work tree here", true)
		return nil
	}
	s := m.d.status
	switch {
	case s.Conflicts > 0:
		m.setNote(fmt.Sprintf("resolve the %d %s first", s.Conflicts, plural(s.Conflicts, "conflict", "conflicts")), true)
		return nil
	case s.Staged == 0 && s.Unstaged == 0:
		note := "nothing to commit"
		if s.Untracked > 0 {
			note += " (untracked files are never added: git add them first)"
		}
		m.setNote(note, true)
		return nil
	}
	m.all = s.Staged == 0
	m.mode = modeEdit
	m.edMsg, m.edErr = "", false
	return m.editor.Focus()
}

// commitWhat describes what a commit records.
func (m *model) commitWhat() string {
	s := m.d.status
	if m.all {
		return fmt.Sprintf("all tracked changes (%d staged, %d unstaged; commit -a)", s.Staged, s.Unstaged)
	}
	return fmt.Sprintf("%d staged %s", s.Staged, plural(s.Staged, "change", "changes"))
}

func (m *model) branchName() string {
	if m.d.status.Detached {
		return "detached HEAD"
	}
	return oneLine(m.d.status.Branch)
}

func (m *model) editKey(k tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch k.String() {
	case "esc":
		if m.suggesting {
			m.cancel()
			m.suggesting, m.cancel = false, nil
			m.edMsg, m.edErr = "suggestion cancelled", false
			return m, nil
		}
		m.editor.Blur()
		m.mode = modeBrowse
		return m, nil
	case "ctrl+s", "alt+enter":
		if m.suggesting {
			return m, nil
		}
		if strings.TrimSpace(m.editor.Value()) == "" {
			m.edMsg, m.edErr = "✗ the message is empty", true
			return m, nil
		}
		m.editor.Blur()
		return m, m.checkCommit()
	case "ctrl+a":
		if m.d.status.Staged > 0 && m.d.status.Unstaged > 0 {
			m.all = !m.all
		} else if m.d.status.Staged == 0 {
			m.edMsg, m.edErr = "nothing is staged: commit -a records the tracked changes", false
		} else {
			m.edMsg, m.edErr = "no unstaged changes to add", false
		}
		return m, nil
	case "ctrl+g":
		if m.o.Suggest == nil || m.suggesting {
			return m, nil
		}
		return m, m.suggest()
	}
	if m.suggesting {
		return m, nil // the suggestion would overwrite what is typed
	}
	var cmd tea.Cmd
	m.editor, cmd = m.editor.Update(k)
	return m, cmd
}

// suggest asks the Suggester for a message describing what the commit
// would record (a fresh diff, truncated to SuggestMaxBytes).
func (m *model) suggest() tea.Cmd {
	m.suggestSeq++
	m.suggesting = true
	m.edMsg, m.edErr = "asking claude for a message… (esc cancels)", false
	ctx, cancel := context.WithCancel(context.Background())
	m.cancel = cancel
	seq, dir, all, fn := m.suggestSeq, m.o.Dir, m.all, m.o.Suggest
	return func() tea.Msg {
		defer cancel()
		diff, err := commitDiff(ctx, dir, all)
		if err != nil {
			return suggestMsg{seq: seq, err: err}
		}
		if strings.TrimSpace(diff) == "" {
			return suggestMsg{seq: seq, err: errors.New("the diff is empty")}
		}
		// Best effort: without subjects the suggestion just has no style
		// reference.
		subjects, _ := gitx.Subjects(ctx, dir, SuggestSubjects)
		text, err := fn(ctx, TruncateDiff(SuggestInput(subjects, diff), SuggestMaxBytes))
		return suggestMsg{seq: seq, text: text, err: err}
	}
}

// commitDiff is the diff a commit would record: the staged changes, plus
// the unstaged ones of tracked files with all (commit -a).
func commitDiff(ctx context.Context, dir string, all bool) (string, error) {
	staged, err := gitx.Diff(ctx, dir, true)
	if err != nil || !all {
		return staged, err
	}
	work, err := gitx.Diff(ctx, dir, false)
	if err != nil {
		return "", err
	}
	if staged != "" && !strings.HasSuffix(staged, "\n") {
		staged += "\n"
	}
	return staged + work, nil
}

// checkCommit reads what the commit would record (status, files, diffs)
// before asking: the session's claude may have changed the work tree
// since the view loaded.
func (m *model) checkCommit() tea.Cmd {
	m.mode, m.busy = modeBusy, "checking what the commit records…"
	dir := m.o.Dir
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), loadTimeout)
		defer cancel()
		snap, err := takeSnap(ctx, dir)
		return commitCheckMsg{snap: snap, err: err}
	}
}

// commitChecked shows the confirmation for the fresh snapshot, or goes back
// to the editor when there is nothing (left) to commit.
func (m *model) commitChecked(msg commitCheckMsg) (tea.Model, tea.Cmd) {
	back := func(text string) (tea.Model, tea.Cmd) {
		m.mode = modeEdit
		m.edMsg, m.edErr = "✗ "+text, true
		return m, m.editor.Focus()
	}
	if msg.err != nil {
		return back(oneLine(msg.err.Error()))
	}
	s := msg.snap.status
	switch {
	case s.Conflicts > 0:
		return back(fmt.Sprintf("resolve the %d %s first", s.Conflicts, plural(s.Conflicts, "conflict", "conflicts")))
	case s.Staged+s.Unstaged == 0:
		return back("nothing to commit any more (untracked files are never added)")
	case !m.all && s.Staged == 0:
		return back("nothing is staged any more: ctrl+a commits the tracked changes (commit -a)")
	}
	m.snap, m.mode = msg.snap, modeConfirmCommit
	return m, nil
}

// commit runs the confirmed commit after checking that the work tree still
// holds what the confirmation listed; when it changed, nothing is
// committed and the confirmation shows the new state. The commit itself
// cannot be cancelled (gitx stops a hung one gracefully at its timeout).
func (m *model) commit() tea.Cmd {
	msg, dir, all := m.editor.Value(), m.o.Dir, m.all
	want := m.snap.digest(all)
	m.mode, m.busy = modeBusy, "committing…"
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), gitx.LongTimeout+loadTimeout)
		defer cancel()
		now, err := takeSnap(ctx, dir)
		if err != nil {
			return commitDoneMsg{err: err}
		}
		if now.digest(all) != want {
			return commitDoneMsg{moved: &now}
		}
		err = gitx.Commit(ctx, dir, msg, all)
		subject, _, _ := strings.Cut(strings.TrimSpace(msg), "\n")
		return commitDoneMsg{subject: subject, err: err}
	}
}

func (m *model) commitDone(msg commitDoneMsg) (tea.Model, tea.Cmd) {
	if msg.moved != nil {
		m.snap, m.mode = *msg.moved, modeConfirmCommit
		m.confirmWarn = "the changes moved since you confirmed (nothing was committed): review again"
		return m, m.reload()
	}
	if msg.err != nil {
		m.mode, m.resOK = modeResult, false
		m.result = []string{"✗ commit failed (your message is kept: c to edit it again)", "", msg.err.Error()}
		return m, m.reload()
	}
	m.editor.Reset()
	m.mode, m.confirmWarn = modeBrowse, ""
	m.setNote("✓ committed: "+oneLine(msg.subject), false)
	return m, tea.Batch(m.reload(), m.tellDaemon())
}

// startPush resolves where the push would go, then asks.
func (m *model) startPush() tea.Cmd {
	if !m.loaded {
		m.setNote("no git work tree here", true)
		return nil
	}
	switch s := m.d.status; {
	case s.Detached:
		m.setNote("HEAD is detached: check out a branch to push", true)
		return nil
	case s.Head == "":
		m.setNote("no commits to push yet", true)
		return nil
	}
	m.mode, m.busy = modeBusy, "finding the push remote…"
	dir, explicit, repo, remoteFor := m.o.Dir, m.o.Remote, m.d.status.Repo, m.o.RemoteFor
	return func() tea.Msg {
		fallback := ""
		if remoteFor != nil {
			// Off the UI goroutine: it may ask git for the main worktree.
			fallback = remoteFor(repo)
		}
		ctx, cancel := context.WithTimeout(context.Background(), loadTimeout)
		defer cancel()
		t, err := gitx.ResolvePush(ctx, dir, explicit, fallback)
		return pushTargetMsg{t: t, err: err}
	}
}

func (m *model) pushResolved(msg pushTargetMsg) (tea.Model, tea.Cmd) {
	if msg.err != nil {
		m.mode = modeBrowse
		m.setNote("✗ "+oneLine(msg.err.Error()), true)
		return m, nil
	}
	m.target, m.mode = msg.t, modeConfirmPush
	return m, nil
}

// push runs the confirmed push (gitx.PushBranch refuses if HEAD moved to
// another branch meanwhile); esc stops waiting for it.
func (m *model) push() tea.Cmd {
	ctx, cancel := context.WithCancel(context.Background())
	m.cancel = cancel
	dir, t := m.o.Dir, m.target
	m.mode, m.busy = modeBusy, "pushing "+oneLine(t.Branch)+" to "+oneLine(t.Remote)+"… (esc stops)"
	return func() tea.Msg {
		defer cancel()
		return pushDoneMsg{branch: t.Branch, remote: t.Remote, err: gitx.PushBranch(ctx, dir, t)}
	}
}

func (m *model) pushDone(msg pushDoneMsg) (tea.Model, tea.Cmd) {
	m.cancel = nil
	if msg.err != nil {
		m.mode, m.resOK = modeResult, false
		text := msg.err.Error()
		if errors.Is(msg.err, context.Canceled) {
			text = "stopped"
		}
		m.result = []string{"✗ push to " + msg.remote + " failed", "", text}
		return m, m.reload()
	}
	m.mode = modeBrowse
	m.setNote("✓ pushed "+oneLine(msg.branch)+" to "+oneLine(msg.remote), false)
	return m, tea.Batch(m.reload(), m.tellDaemon())
}

func (m *model) View() tea.View {
	st := m.st
	w := m.bodyWidth()
	title := "Git"
	if m.o.Title != "" {
		title += " · " + oneLine(m.o.Title)
	}
	head := st.title.Render(clip(title, w/2))
	if m.loaded {
		head += "  " + st.branchLine(m.d.status)
		if m.d.op != "" {
			head += "  " + st.err.Render(m.d.op)
		}
	}
	lines := []string{clipLine(head, 0, w)}

	var cur *tea.Cursor
	switch m.mode {
	case modeEdit:
		lines = append(lines, m.editView(w, &cur)...)
	default:
		lines = append(lines, m.tabsLine(w), st.muted.Render(strings.Repeat("─", w)))
		body := m.body(w)
		for len(body) < m.bodyHeight() {
			body = append(body, "")
		}
		lines = append(lines, body...)
		lines = append(lines, m.footer(w))
	}
	v := tea.NewView(" " + strings.Join(lines, "\n "))
	if cur != nil {
		cur.X++
		v.Cursor = cur
	}
	v.AltScreen = true
	return v
}

func (m *model) tabsLine(w int) string {
	var parts []string
	for i, n := range tabNames {
		label := strconv.Itoa(i+1) + " " + n
		if Tab(i) == m.tab {
			parts = append(parts, m.st.tabOn.Render(label))
		} else {
			parts = append(parts, m.st.tab.Render(label))
		}
	}
	s := strings.Join(parts, " ")
	if m.loading {
		s += m.st.muted.Render("  loading…")
	}
	return clipLine(s, 0, w)
}

// body is the visible part of the current tab, or the panel of the
// current mode.
func (m *model) body(w int) []string {
	st := m.st
	h := m.bodyHeight()
	switch {
	case m.o.Err != nil:
		return wrapStyled(st.err, "✗ "+m.o.Err.Error(), w)
	case m.mode == modeResult:
		var out []string
		for i, l := range m.result {
			style := st.text
			if i == 0 {
				style = st.err.Bold(true)
				if m.resOK {
					style = st.ok.Bold(true)
				}
			}
			out = append(out, wrapStyled(style, l, w)...)
		}
		return head(out, h)
	case m.mode == modeConfirmCommit:
		return head(m.confirmCommitView(w, h), h)
	case m.mode == modeConfirmPush:
		return head(m.confirmPushView(w), h)
	case m.mode == modeBusy:
		return []string{st.warning.Render(clip(m.busy, w))}
	case m.loadErr != "":
		return wrapStyled(st.err, "✗ "+m.loadErr, w)
	case !m.loaded:
		return []string{st.muted.Render("loading…")}
	}
	lines := m.lines[m.tab]
	off := m.clampOff(m.tab, m.off[m.tab])
	end := min(off+h, len(lines))
	out := make([]string, 0, end-off)
	for _, l := range lines[off:end] {
		if ansi.StringWidth(l) > m.hoff+w {
			// The line goes on past the right edge (→ scrolls).
			out = append(out, clipLine(l, m.hoff, w-1)+st.muted.Render("›"))
			continue
		}
		out = append(out, clipLine(l, m.hoff, w))
	}
	return out
}

// confirmCommitView is the commit confirmation: what is recorded (the
// files of the snapshot read when the user asked), what is left out, and
// the message.
func (m *model) confirmCommitView(w, h int) []string {
	st := m.st
	s := m.snap
	files := s.committed(m.all)
	what := fmt.Sprintf("Commit %d %s on %s?", len(files), plural(len(files), "file", "files"), m.branchName())
	if m.all {
		what = fmt.Sprintf("Commit all %d changed tracked %s (commit -a) on %s?", len(files), plural(len(files), "file", "files"), m.branchName())
	}
	out := []string{st.warning.Render(clip(what, w))}
	if m.confirmWarn != "" {
		out = append(out, st.err.Render(clip("! "+m.confirmWarn, w)))
	}
	msgLines := wrap(m.editor.Value(), w-2)
	// Room for the files: what is left after the message and the notes.
	room := max(h-len(out)-len(msgLines)-4, 3)
	for i, c := range files {
		if i == room-1 && len(files) > room {
			out = append(out, st.muted.Render(fmt.Sprintf("  … and %d more", len(files)-i)))
			break
		}
		code := c.Index
		if m.all && c.Index == '.' {
			code = c.Work
		}
		out = append(out, "  "+st.staged.UnsetBold().Render(string(code))+"  "+st.text.Render(clip(changePath(c), w-5)))
	}
	if m.all && s.more {
		out = append(out, st.muted.Render(clip(fmt.Sprintf("  (only the first %d files are listed)", gitx.MaxFiles), w)))
	}
	if !m.all && s.status.Unstaged > 0 {
		out = append(out, st.muted.Render(clip(fmt.Sprintf("%d unstaged %s not included (ctrl+a in the editor: commit -a)", s.status.Unstaged, plural(s.status.Unstaged, "change", "changes")), w)))
	}
	if u := s.untracked(); len(u) > 0 {
		names := make([]string, 0, 3)
		for _, p := range u[:min(len(u), 3)] {
			names = append(names, oneLine(p))
		}
		more := ""
		if len(u) > 3 {
			more = ", …"
		}
		out = append(out, st.warning.Render(clip(fmt.Sprintf("%d untracked %s NOT included: %s%s (git add them first)",
			len(u), plural(len(u), "file", "files"), strings.Join(names, ", "), more), w)))
	}
	out = append(out, "")
	for _, l := range msgLines {
		out = append(out, st.muted.Render("│ ")+st.text.Render(l))
	}
	return out
}

// confirmPushView is the push confirmation for the resolved target.
func (m *model) confirmPushView(w int) []string {
	st := m.st
	t, s := m.target, m.d.status
	out := []string{st.warning.Render(clip("Push "+oneLine(t.Branch)+" to "+oneLine(t.Remote)+"?", w)), ""}
	switch {
	case t.Upstream != "" && s.Upstream == t.Upstream:
		out = append(out, st.text.Render(clip(fmt.Sprintf("upstream %s · %d ahead · %d behind (as of the last fetch)", oneLine(t.Upstream), s.Ahead, s.Behind), w)))
		if s.Behind > 0 {
			out = append(out, st.err.Render(clip(fmt.Sprintf("%d behind: the push will be rejected; pull or rebase first", s.Behind), w)))
		}
	case t.Upstream != "":
		out = append(out, st.text.Render(clip("upstream stays "+oneLine(t.Upstream), w)))
	default:
		out = append(out, st.text.Render(clip("no upstream yet: the push sets "+oneLine(t.Remote)+"/"+oneLine(t.Branch)+" as upstream", w)))
	}
	if s.Gone {
		out = append(out, st.muted.Render(clip("the upstream branch is gone on the remote: the push creates it again", w)))
	}
	out = append(out, st.muted.Render(clip("never forced; credentials are never prompted for (ssh BatchMode)", w)))
	return out
}

func (m *model) footer(w int) string {
	st := m.st
	if m.note != "" {
		style := st.ok
		if m.noteErr {
			style = st.err
		}
		return style.Render(clip(m.note, w))
	}
	switch m.mode {
	case modeConfirmCommit:
		return st.hints("y", "commit", "n", "edit", "esc", "back")
	case modeConfirmPush:
		return st.hints("y", "push", "n", "cancel")
	case modeBusy:
		return st.muted.Render("please wait")
	case modeResult:
		return st.hints("any key", "to continue")
	}
	if !m.loaded {
		return st.fitHints(w, "r", "retry", "q", "close")
	}
	pairs := []string{"c", "commit", "p", "push"}
	if m.tab == TabDiff && len(m.marks) > 1 {
		pairs = append(pairs, "n/N", "file")
	}
	if m.o.Tig != "" {
		pairs = append(pairs, "t", "tig")
	}
	if m.o.Lazygit != "" {
		pairs = append(pairs, "l", "lazygit")
	}
	pairs = append(pairs, "r", "refresh", "tab", "view", "j/k", "scroll")
	if m.maxWidth() > m.bodyWidth() {
		pairs = append(pairs, "←/→", "pan")
	}
	pairs = append(pairs, "q", "close")
	if len(m.lines[m.tab]) > m.bodyHeight() && m.loaded {
		pos := fmt.Sprintf("%d/%d", min(m.off[m.tab]+m.bodyHeight(), len(m.lines[m.tab])), len(m.lines[m.tab]))
		hint := st.fitHints(w-len(pos)-2, pairs...)
		return hint + strings.Repeat(" ", max(w-lipgloss.Width(hint)-len(pos), 1)) + st.muted.Render(pos)
	}
	return st.fitHints(w, pairs...)
}

// editView is the commit editor: what is committed, the message, a status
// line and the keys.
func (m *model) editView(w int, cur **tea.Cursor) []string {
	st := m.st
	lines := []string{st.warning.Render(clip("Commit "+m.commitWhat()+" on "+m.branchName(), w))}
	if n := m.d.status.Untracked; n > 0 {
		lines = append(lines, st.warning.Render(clip(fmt.Sprintf("%d untracked %s will NOT be committed (git add them first)", n, plural(n, "file", "files")), w)))
	}
	lines = append(lines, st.muted.Render(strings.Repeat("─", w)))
	top := len(lines) + 1 // +1: the view's first line is the title
	lines = append(lines, strings.Split(m.editor.View(), "\n")...)
	status := ""
	if m.edMsg != "" {
		style := st.muted
		if m.edErr {
			style = st.err
		}
		status = style.Render(clip(m.edMsg, w))
	}
	pairs := []string{"ctrl+s", "commit"}
	if m.o.Suggest != nil {
		pairs = append(pairs, "ctrl+g", "suggest")
	}
	if m.d.status.Staged > 0 && m.d.status.Unstaged > 0 {
		pairs = append(pairs, "ctrl+a", "staged/all")
	}
	pairs = append(pairs, "esc", "back")
	lines = append(lines, status, st.fitHints(w, pairs...))
	if c := m.editor.Cursor(); c != nil && !m.suggesting {
		c.Y += top
		*cur = c
	}
	return lines
}

func head(lines []string, n int) []string {
	if len(lines) > n {
		return lines[:n]
	}
	return lines
}

// wrapStyled wraps untrusted text to w cells and styles each line.
func wrapStyled(style lipgloss.Style, text string, w int) []string {
	var out []string
	for _, l := range wrap(text, w) {
		out = append(out, style.Render(l))
	}
	return out
}

// clip cuts plain (already cleaned) text to w cells with an ellipsis.
func clip(s string, w int) string {
	if w <= 0 {
		return ""
	}
	return ansi.Truncate(s, w, "…")
}

// clipLine returns cells [off, off+w) of a styled line.
func clipLine(s string, off, w int) string {
	if off == 0 {
		return ansi.Truncate(s, w, "")
	}
	return ansi.Cut(s, off, off+w)
}
