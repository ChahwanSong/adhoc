package form

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/ChahwanSong/adhoc/internal/claude"
	"github.com/ChahwanSong/adhoc/internal/gitx"
	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/ui/fuzzy"
)

// NewDefaults pre-fills the new-session form.
type NewDefaults struct {
	Cwd      string   // initial directory field
	Profiles []string // selectable profiles; Profiles[0] is preselected
	// Summaries describes each profile in one line (model, permission
	// mode, MCP, orchestrate), shown under the profile choice.
	Summaries map[string]string
	// Recent lists directories to offer, best first (session.recentDirs
	// frecency). nil makes RunNew ask the daemon.
	Recent []string
	// Names are the existing session names: the suggested name (the
	// directory's base name) gets a "-2", "-3"… suffix to stay unique.
	// nil makes RunNew ask the daemon.
	Names []string
	// ClaudeJSON is the claude.json path read (never written) by
	// claude.IsTrusted to decide whether to ask the trust question; ""
	// skips the question.
	ClaudeJSON string
	// WorktreeRoot is the [worktree] root the daemon puts worktrees in
	// ("" = inside the repository, <repo>/.adhoc/worktrees). The worktree
	// row shows <root>/<repo>-…/<slug> until WorktreeDir answers.
	WorktreeRoot string
	// WorktreeDir, when set, returns the directory the worktrees of dir's
	// repository go into (gitx.Layout.Dir); it runs off the UI goroutine
	// with the repository check.
	WorktreeDir func(dir string) (string, error)
}

// RunNew shows the new-session form and sends session.new to the daemon
// at sock. The form has a name (suggested from the directory), a
// directory ("~" expansion, must exist; Tab completes, ↑/↓ pick a recent
// directory), a profile with its summary, and the trust prompt when the
// directory is untrusted. Cancelling returns nil.
func RunNew(sock string, defaults NewDefaults) error {
	if defaults.Recent == nil || defaults.Names == nil {
		fillFromDaemon(sock, &defaults)
	}
	home, _ := os.UserHomeDir()
	m := newNew(defaults, home)
	if defaults.ClaudeJSON != "" {
		m.trusted = func(dir string) (bool, error) { return claude.IsTrusted(defaults.ClaudeJSON, dir) }
	}
	m.repoCheck = gitRoot
	m.create = newCreate(sock)
	_, err := run(m)
	return err
}

// newCreate sends session.new to the daemon at sock. A worktree session
// that comes back without a worktree (a daemon from before v0.6 ignores
// the parameter and starts claude in the checkout itself) is stopped
// again and reported as rpc.ErrNoWorktree.
func newCreate(sock string) func(rpc.NewParams) error {
	return func(p rpc.NewParams) error {
		timeout := callTimeout
		if p.Worktree {
			timeout = rpc.NewWorktreeTimeout // the checkout takes a while in a big repository
		}
		var res rpc.NewResult
		if err := sendTimeout(sock, rpc.MethodSessionNew, p, &res, timeout); err != nil {
			return err
		}
		if p.Worktree && res.Worktree == "" {
			var kerr error
			if res.ID != "" {
				kerr = send(sock, rpc.MethodSessionKill, rpc.IDParams{ID: res.ID}, nil)
			}
			return errors.Join(rpc.ErrNoWorktree, kerr)
		}
		return nil
	}
}

// recentLimit is how many recent directories the form asks for.
const recentLimit = 30

// fillFromDaemon fills the missing Recent and Names from the daemon. A
// daemon without session.recentDirs (older than v0.4) yields the sessions'
// directories, most recently active first. Errors leave the fields empty:
// the form works without them.
func fillFromDaemon(sock string, d *NewDefaults) {
	c, err := rpc.Dial(sock, time.Second)
	if err != nil {
		return
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var snap rpc.Snapshot
	snapOK := c.Call(ctx, rpc.MethodStateGet, nil, &snap) == nil
	if d.Names == nil && snapOK {
		d.Names = []string{}
		for _, v := range snap.Sessions {
			d.Names = append(d.Names, v.Name)
		}
	}
	if d.Recent != nil {
		return
	}
	var res rpc.RecentDirsResult
	if err := c.Call(ctx, rpc.MethodSessionRecentDirs, rpc.RecentDirsParams{Limit: recentLimit}, &res); err == nil {
		d.Recent = []string{}
		for _, r := range res.Dirs {
			d.Recent = append(d.Recent, r.Path)
		}
		return
	}
	if snapOK {
		d.Recent = snapshotDirs(snap)
	}
}

// snapshotDirs returns the distinct session directories, most recently
// active first.
func snapshotDirs(s rpc.Snapshot) []string {
	vs := append([]rpc.SessionView(nil), s.Sessions...)
	sort.SliceStable(vs, func(i, j int) bool { return vs[i].Since.After(vs[j].Since) })
	seen := map[string]bool{}
	out := []string{}
	for _, v := range vs {
		if v.Cwd != "" && !seen[v.Cwd] {
			seen[v.Cwd] = true
			out = append(out, v.Cwd)
		}
	}
	return out
}

// expandDir turns the directory field into an absolute, cleaned path
// without touching the filesystem: "~" and "~/..." expand to home,
// relative paths are taken from base.
func expandDir(input, home, base string) (string, error) {
	in := strings.TrimSpace(input)
	if in == "" {
		return "", errors.New("directory is required")
	}
	if in == "~" || strings.HasPrefix(in, "~/") {
		if home == "" {
			return "", errors.New("cannot expand ~: HOME is not set")
		}
		in = filepath.Join(home, in[1:])
	}
	if !filepath.IsAbs(in) {
		if base == "" {
			return "", fmt.Errorf("not an absolute path: %s", input)
		}
		in = filepath.Join(base, in)
	}
	return filepath.Clean(in), nil
}

// resolveDir is expandDir for a directory that must exist.
func resolveDir(input, home, base string) (string, error) {
	in, err := expandDir(input, home, base)
	if err != nil {
		return "", err
	}
	fi, err := os.Stat(in)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return "", fmt.Errorf("no such directory: %s", strings.TrimSpace(input))
	case err != nil:
		return "", err
	case !fi.IsDir():
		return "", fmt.Errorf("not a directory: %s", strings.TrimSpace(input))
	}
	return in, nil
}

// tildePath shortens home to "~" for display.
func tildePath(p, home string) string {
	if home != "" && home != "/" {
		if p == home {
			return "~"
		}
		if strings.HasPrefix(p, home+"/") {
			return "~" + p[len(home):]
		}
	}
	return p
}

// uniqueName returns name, or name-2, name-3… whichever is not taken.
func uniqueName(name string, taken map[string]bool) string {
	if !taken[name] {
		return name
	}
	for i := 2; ; i++ {
		if c := fmt.Sprintf("%s-%d", name, i); !taken[c] {
			return c
		}
	}
}

// suggestName is the name an empty name field stands for: the base name
// of the directory field, made unique among taken; "" while the field
// does not name an existing directory.
func suggestName(dirValue, home, base string, taken map[string]bool) string {
	p, err := resolveDir(dirValue, home, base)
	if err != nil {
		return ""
	}
	b := filepath.Base(p)
	if b == "/" || b == "." {
		return ""
	}
	return uniqueName(b, taken)
}

// completion is the result of Tab in the directory field.
type completion struct {
	value   string   // the new field value
	matches []string // candidate field values when ambiguous, sorted
}

// maxMatches bounds the completion candidates listed.
const maxMatches = 100

// completeDir completes the last path element of the directory field in
// (shell style): one matching directory completes to it plus "/", several
// extend to their common prefix and are returned as matches. Hidden
// directories match only a prefix starting with "."; when no name has the
// exact prefix, a case-insensitive prefix is tried. ok is false when there
// is nothing to complete: the field ends in "/", is empty or "~", or
// already names the only matching directory (Tab then moves on).
func completeDir(in, home, base string) (c completion, ok bool) {
	if in == "" || in == "~" {
		return completion{}, false
	}
	i := strings.LastIndex(in, "/")
	dirPart, prefix := in[:i+1], in[i+1:]
	if prefix == "" {
		return completion{}, false
	}
	none := completion{value: in}
	fsDir := dirPart
	switch {
	case strings.HasPrefix(dirPart, "~/"):
		if home == "" {
			return none, true
		}
		fsDir = filepath.Join(home, dirPart[2:])
	case dirPart == "" || !filepath.IsAbs(dirPart):
		if base == "" {
			return none, true
		}
		fsDir = filepath.Join(base, dirPart)
	}
	entries, err := os.ReadDir(fsDir)
	if err != nil {
		return none, true
	}
	var exact, fold []string
	lp := strings.ToLower(prefix)
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") && !strings.HasPrefix(prefix, ".") {
			continue
		}
		isDir := e.IsDir()
		if !isDir && e.Type()&os.ModeSymlink != 0 {
			fi, err := os.Stat(filepath.Join(fsDir, name))
			isDir = err == nil && fi.IsDir()
		}
		if !isDir {
			continue
		}
		switch {
		case strings.HasPrefix(name, prefix):
			exact = append(exact, name)
		case strings.HasPrefix(strings.ToLower(name), lp):
			fold = append(fold, name)
		}
	}
	names := exact
	if len(names) == 0 {
		names = fold
	}
	sort.Strings(names)
	switch len(names) {
	case 0:
		return none, true
	case 1:
		if names[0] == prefix {
			return completion{}, false
		}
		return completion{value: dirPart + names[0] + "/"}, true
	}
	c.value = in
	if cp := commonPrefix(names); len([]rune(cp)) > len([]rune(prefix)) {
		c.value = dirPart + cp
	}
	for _, n := range names[:min(len(names), maxMatches)] {
		c.matches = append(c.matches, dirPart+n+"/")
	}
	return c, true
}

// commonPrefix is the longest rune prefix shared by every name.
func commonPrefix(names []string) string {
	p := []rune(names[0])
	for _, n := range names[1:] {
		r := []rune(n)
		k := 0
		for k < len(p) && k < len(r) && p[k] == r[k] {
			k++
		}
		p = p[:k]
	}
	return string(p)
}

type step int

const (
	stepForm step = iota
	stepTrust
	stepBusy
)

const (
	fieldName = iota
	fieldDir
	fieldProfile
	fieldWorktree // shown when the directory is in a git work tree
	fieldBase     // shown while fieldWorktree is on
)

const (
	labelWidth = 12
	// maxListRows is how many directory rows the form shows at most.
	maxListRows = 6
)

// listKind is what the rows under the directory field show.
type listKind int

const (
	listRecent  listKind = iota // recent directories (filtered by typing)
	listMatches                 // Tab completion candidates
)

// entry is one row of the directory list.
type entry struct {
	value string // the directory field value it stands for
	text  string // displayed text (NFC; positions index its runes)
	pos   []int  // fuzzy-matched rune positions in text
}

type newModel struct {
	st        styles
	home      string
	base      string
	name      textinput.Model
	dir       textinput.Model
	profiles  []string
	summaries map[string]string
	profile   int
	field     int
	step      step
	err       string
	pending   rpc.NewParams // filled when asking the trust question
	width     int           // popup size; 0 height = unknown (no fitting)
	height    int

	recent     []string        // absolute directories, best first
	taken      map[string]bool // existing session names
	suggestion string          // name used when the name field is empty

	// The directory list: recent directories, or completion matches.
	// sel is the highlighted row (-1 = none: the field holds typed);
	// moving the highlight puts the row's value in the field.
	kind  listKind
	list  []entry
	sel   int
	typed string
	dirty bool // the user edited the field: the recent list is filtered
	// pristine: the directory field still holds the pre-filled default.
	// The first character typed (or a paste) replaces it and Backspace
	// clears it, so typing a new path does not append to the default;
	// moving the cursor first (←/→, Home/End) keeps it for editing.
	pristine bool

	trusted func(dir string) (bool, error) // nil = never ask
	create  func(rpc.NewParams) error

	// The worktree option (v0.6): offered when the directory is inside a
	// git work tree. repoFor is the directory the last check was for and
	// repoRoot its work tree top ("" = not a repository, or not known
	// yet); repoCheck (nil = never offer) runs off the UI goroutine.
	repoCheck   func(dir string) string
	repoFor     string
	repoRoot    string
	repoPending bool // the check for repoFor has not answered yet
	worktree    bool
	baseRef     textinput.Model // the worktree's start ("" = HEAD)
	// Where the worktree goes (v0.10): wtRoot is the [worktree] root
	// ("" = in the repository); wtDirFn (nil = never asked) finds the
	// directory of repoFor's repository's worktrees, wtDir (""= not
	// known) is its answer.
	wtRoot  string
	wtDirFn func(dir string) (string, error)
	wtDir   string
}

// repoMsg is the result of checking whether dir is in a git work tree,
// and where that repository's worktrees go (wtDir, "" = not known).
type repoMsg struct{ dir, root, wtDir string }

// gitRoot is the default repoCheck: the work tree top of dir, or "".
func gitRoot(dir string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	root, err := gitx.Root(ctx, dir)
	if err != nil {
		return ""
	}
	return root
}

// inRepo reports whether the directory field names a directory known to
// be in a git work tree.
func (m *newModel) inRepo() bool {
	if m.repoCheck == nil || m.repoRoot == "" {
		return false
	}
	dir, err := resolveDir(m.dir.Value(), m.home, m.base)
	return err == nil && dir == m.repoFor
}

// checkRepo starts a repository check when the directory field names a
// directory not checked yet.
func (m *newModel) checkRepo() tea.Cmd {
	if m.repoCheck == nil {
		return nil
	}
	dir, err := resolveDir(m.dir.Value(), m.home, m.base)
	if err != nil || dir == m.repoFor {
		return nil
	}
	m.repoFor, m.repoRoot, m.repoPending, m.wtDir = dir, "", true, ""
	check, wtDirFn := m.repoCheck, m.wtDirFn
	return func() tea.Msg {
		msg := repoMsg{dir: dir, root: check(dir)}
		if msg.root != "" && wtDirFn != nil {
			if d, err := wtDirFn(dir); err == nil {
				msg.wtDir = d
			}
		}
		return msg
	}
}

// worktreeTarget is where the worktree named slug would go, for the
// worktree row and the trust question: the real path (~-shortened) once
// known, else <root>/<repo>-…/<slug>, or .adhoc/worktrees/<slug> when
// worktrees stay in the repository.
func (m *newModel) worktreeTarget(slug string) string {
	switch {
	case m.wtDir != "":
		return cleanText(tildePath(filepath.Join(m.wtDir, slug), m.home))
	case m.wtRoot != "":
		repo := filepath.Base(m.repoRoot)
		if m.repoRoot == "" {
			repo = "<repo>"
		}
		return cleanText(tildePath(m.wtRoot, m.home) + "/" + repo + "-…/" + slug)
	}
	return ".adhoc/worktrees/" + slug
}

// order lists the fields shown, in focus order.
func (m *newModel) order() []int {
	f := []int{fieldName, fieldDir}
	if len(m.profiles) > 0 {
		f = append(f, fieldProfile)
	}
	if m.inRepo() {
		f = append(f, fieldWorktree)
		if m.worktree {
			f = append(f, fieldBase)
		}
	}
	return f
}

// worktreeSlug is the worktree name the session would get (the daemon
// makes it unique with a -2, -3... suffix).
func (m *newModel) worktreeSlug() string {
	name := strings.TrimSpace(m.name.Value())
	if name == "" {
		name = m.suggestion
	}
	if s := gitx.Slugify(name); s != "" {
		return s
	}
	if s := gitx.Slugify(filepath.Base(m.repoFor)); s != "" {
		return s // like the daemon: the directory's name
	}
	return "session"
}

func newNew(d NewDefaults, home string) *newModel {
	st := newStyles(popupTheme)
	m := &newModel{
		st:        st,
		home:      home,
		base:      d.Cwd,
		name:      st.input("", "session name"),
		dir:       st.input(tildePath(d.Cwd, home), "~/path/to/project"),
		profiles:  d.Profiles,
		summaries: d.Summaries,
		recent:    d.Recent,
		taken:     map[string]bool{},
		sel:       -1,
		pristine:  d.Cwd != "",
		baseRef:   st.input("", "HEAD"),
		wtRoot:    d.WorktreeRoot,
		wtDirFn:   d.WorktreeDir,
	}
	for _, n := range d.Names {
		m.taken[n] = true
	}
	m.typed = m.dir.Value()
	m.name.Focus()
	m.setSize(64, 0)
	m.refreshList()
	m.suggest()
	return m
}

func (m *newModel) setSize(w, h int) {
	m.width, m.height = w, h
	iw := max(w-labelWidth-3, 8)
	m.name.SetWidth(iw)
	m.dir.SetWidth(iw)
	m.baseRef.SetWidth(iw)
}

// focus moves the focus to field f (the name field when f is not shown).
func (m *newModel) focus(f int) {
	if !slices.Contains(m.order(), f) {
		f = fieldName
	}
	m.field = f
	m.name.Blur()
	m.dir.Blur()
	m.baseRef.Blur()
	switch m.field {
	case fieldName:
		m.name.Focus()
	case fieldDir:
		m.dir.Focus()
	case fieldBase:
		m.baseRef.Focus()
	}
}

// move moves the focus delta fields along order(), wrapping around.
func (m *newModel) move(delta int) {
	o := m.order()
	i := slices.Index(o, m.field)
	if i < 0 {
		i = 0
	}
	n := len(o)
	m.focus(o[((i+delta)%n+n)%n])
}

// suggest recomputes the suggested name from the directory field; it is
// the name field's placeholder.
func (m *newModel) suggest() {
	m.suggestion = suggestName(m.dir.Value(), m.home, m.base, m.taken)
	m.name.Placeholder = "session name"
	if m.suggestion != "" {
		m.name.Placeholder = m.suggestion
	}
}

// refreshList rebuilds the recent list: every recent directory, or, once
// the user typed in the field, those fuzzy-matching the text, best first.
func (m *newModel) refreshList() {
	m.kind, m.sel = listRecent, -1
	m.list = m.list[:0]
	texts := make([]string, len(m.recent))
	for i, d := range m.recent {
		texts[i] = fuzzy.NFC(cleanText(tildePath(d, m.home)))
	}
	q := ""
	if m.dirty {
		q = strings.TrimSpace(m.dir.Value())
	}
	for _, r := range fuzzy.Rank(q, texts) {
		m.list = append(m.list, entry{value: tildePath(m.recent[r.Index], m.home), text: texts[r.Index], pos: r.Positions})
	}
}

// setDir puts v in the directory field (cursor at the end).
func (m *newModel) setDir(v string) {
	m.dir.SetValue(v)
	m.dir.CursorEnd()
	m.pristine = false
	m.suggest()
}

// dirEdited follows a change the user typed into the directory field.
func (m *newModel) dirEdited() {
	m.dirty, m.err, m.pristine = true, "", false
	m.typed = m.dir.Value()
	m.refreshList()
	m.suggest()
}

// moveList moves the highlight by delta. Moving above the list restores
// the typed text and then leaves for the previous field; moving below its
// end leaves for the next field.
func (m *newModel) moveList(delta int) {
	n := len(m.list)
	switch {
	case delta > 0 && m.sel+1 >= n:
		m.move(1)
		return
	case delta < 0 && m.sel < 0:
		m.move(-1)
		return
	}
	m.sel += delta
	if m.sel < 0 {
		m.setDir(m.typed)
		return
	}
	m.setDir(m.list[m.sel].value)
}

// completedMsg is the result of completing the directory field's input.
type completedMsg struct {
	input string
	c     completion
	ok    bool
}

// tab cycles through ambiguous matches, or completes the directory field:
// completeDir reads the directory (on WSL a /mnt/c folder goes over 9P and
// can take long), so it runs as a command and completed applies the
// result.
func (m *newModel) tab() tea.Cmd {
	if m.kind == listMatches && len(m.list) > 1 {
		m.sel = (m.sel + 1) % len(m.list)
		m.setDir(m.list[m.sel].value)
		return nil
	}
	in, home, base := m.dir.Value(), m.home, m.base
	return func() tea.Msg {
		c, ok := completeDir(in, home, base)
		return completedMsg{input: in, c: c, ok: ok}
	}
}

// completed applies a completion, unless the field changed meanwhile (the
// user kept typing or left it). With nothing to complete Tab moves to the
// next field.
func (m *newModel) completed(msg completedMsg) {
	if m.field != fieldDir || m.step != stepForm || msg.input != m.dir.Value() {
		return
	}
	c, ok := msg.c, msg.ok
	if !ok {
		m.move(1)
		return
	}
	if c.value == m.dir.Value() && len(c.matches) == 0 {
		m.err = "no matching directory"
		return
	}
	m.err = ""
	m.setDir(c.value)
	m.dirty, m.typed = true, c.value
	if len(c.matches) == 0 {
		m.refreshList()
		return
	}
	m.kind, m.sel, m.list = listMatches, -1, m.list[:0]
	for _, v := range c.matches {
		m.list = append(m.list, entry{value: v, text: fuzzy.NFC(cleanText(v))})
	}
}

// browsing reports whether Esc should first undo list browsing or
// completion rather than cancel the form.
func (m *newModel) browsing() bool {
	return m.field == fieldDir && (m.sel >= 0 || m.kind == listMatches)
}

func (m *newModel) Init() tea.Cmd { return m.checkRepo() }

// Update handles msg, then checks whether a newly named directory is in a
// git work tree (for the worktree option).
func (m *newModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if r, ok := msg.(repoMsg); ok {
		if r.dir == m.repoFor {
			m.repoRoot, m.repoPending, m.wtDir = r.root, false, r.wtDir
		}
		if !slices.Contains(m.order(), m.field) {
			m.focus(fieldDir)
		}
		return m, nil
	}
	model, cmd := m.update(msg)
	if c := m.checkRepo(); c != nil {
		cmd = tea.Batch(cmd, c)
	}
	return model, cmd
}

func (m *newModel) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.setSize(msg.Width, msg.Height)
		return m, nil
	case doneMsg:
		if msg.err != nil {
			m.step, m.err = stepForm, msg.err.Error()
			return m, nil
		}
		return m, tea.Quit
	case completedMsg:
		m.completed(msg)
		return m, nil
	case tea.KeyPressMsg:
		if msg.String() == "ctrl+c" {
			return m, tea.Quit
		}
		switch m.step {
		case stepBusy:
			return m, nil
		case stepTrust:
			return m, m.trustKey(msg)
		}
		switch msg.String() {
		case "esc":
			if m.browsing() {
				m.setDir(m.typed)
				m.refreshList()
				return m, nil
			}
			return m, tea.Quit
		case "enter":
			return m, m.submit()
		case "shift+tab":
			m.move(-1)
			return m, nil
		}
		switch m.field {
		case fieldName:
			switch msg.String() {
			case "tab", "down":
				m.move(1)
				return m, nil
			case "up":
				m.move(-1)
				return m, nil
			case "right":
				if m.name.Value() == "" && m.suggestion != "" {
					m.name.SetValue(m.suggestion)
					m.name.CursorEnd()
					return m, nil
				}
			}
		case fieldDir:
			switch msg.String() {
			case "tab":
				return m, m.tab()
			case "down", "ctrl+n":
				m.moveList(1)
				return m, nil
			case "up", "ctrl+p":
				m.moveList(-1)
				return m, nil
			}
		case fieldProfile:
			switch msg.String() {
			case "tab", "down":
				m.move(1)
			case "up":
				m.move(-1)
			case "left", "h":
				m.profile = (m.profile + len(m.profiles) - 1) % len(m.profiles)
			case "right", "l", "space":
				m.profile = (m.profile + 1) % len(m.profiles)
			}
			return m, nil
		case fieldWorktree:
			switch msg.String() {
			case "tab", "down":
				m.move(1)
			case "up":
				m.move(-1)
			case "left", "right", "h", "l", "space", "x":
				m.worktree = !m.worktree
			}
			return m, nil
		case fieldBase:
			switch msg.String() {
			case "tab", "down":
				m.move(1)
				return m, nil
			case "up":
				m.move(-1)
				return m, nil
			}
		}
	}
	var cmd tea.Cmd
	switch m.field {
	case fieldName:
		m.name, cmd = m.name.Update(msg)
	case fieldBase:
		m.baseRef, cmd = m.baseRef.Update(msg)
	case fieldDir:
		if m.pristine && m.replacePristine(msg) {
			return m, nil
		}
		before := m.dir.Value()
		m.dir, cmd = m.dir.Update(msg)
		if m.dir.Value() != before {
			m.dirEdited()
		}
	}
	return m, cmd
}

// replacePristine handles the first key or paste in the directory field
// while it holds the pre-filled default: a printable key or a paste
// replaces the value (the field is emptied before msg is applied),
// Backspace clears it (and is consumed: done is true), and any other key
// (cursor movement) keeps it for editing.
func (m *newModel) replacePristine(msg tea.Msg) (done bool) {
	switch k := msg.(type) {
	case tea.PasteMsg:
		m.pristine = false
		m.dir.SetValue("")
	case tea.KeyPressMsg:
		m.pristine = false
		switch {
		case k.String() == "backspace":
			m.dir.SetValue("")
			m.dirEdited()
			return true
		case k.Text != "" && k.Mod&^tea.ModShift == 0:
			m.dir.SetValue("")
		}
	}
	return false
}

// submit validates the form and either asks the trust question or sends
// session.new. An empty name stands for the suggestion: the directory's
// base name, made unique.
func (m *newModel) submit() tea.Cmd {
	dir, err := resolveDir(m.dir.Value(), m.home, m.base)
	if err != nil {
		m.err = err.Error()
		m.focus(fieldDir)
		return nil
	}
	name := strings.TrimSpace(m.name.Value())
	if name == "" {
		name = uniqueName(filepath.Base(dir), m.taken)
	} else if _, alt := m.takenName(); alt != "" {
		name = alt // status() said so
	}
	p := rpc.NewParams{Name: name, Cwd: dir}
	if len(m.profiles) > 0 {
		p.Profile = m.profiles[m.profile]
	}
	if m.worktree && m.repoCheck != nil && (m.repoPending || m.repoFor != dir) {
		// The check for this directory has not answered yet: wait for it
		// rather than silently dropping the worktree.
		m.repoFor, m.repoRoot, m.repoPending, m.wtDir = dir, m.repoCheck(dir), false, ""
	}
	if m.worktree && !m.inRepo() {
		m.worktree = false
		m.err = "not in a git repository, so no worktree; enter again to start the session in the directory itself"
		return nil
	}
	if m.worktree {
		p.Worktree, p.Base = true, strings.TrimSpace(m.baseRef.Value())
	}
	if m.trusted != nil {
		// A claude.json we cannot read counts as untrusted: asking is safe.
		if ok, err := m.trusted(dir); err != nil || !ok {
			m.pending, m.step, m.err = p, stepTrust, ""
			return nil
		}
	}
	return m.send(p)
}

func (m *newModel) send(p rpc.NewParams) tea.Cmd {
	m.step, m.err = stepBusy, ""
	create := m.create
	return func() tea.Msg { return doneMsg{create(p)} }
}

// trustKey handles the trust question (spec §6.3). "y" (or Enter, the
// highlighted answer) creates the session with Trust, and the daemon then
// accepts claude's trust dialog for it (Down, Enter, once per launch);
// "n" creates it without, leaving the dialog to the user; Esc goes back.
// ~/.claude.json is never written either way.
func (m *newModel) trustKey(k tea.KeyPressMsg) tea.Cmd {
	switch letter(k) {
	case "y", "enter":
		p := m.pending
		p.Trust = true
		return m.send(p)
	case "n":
		return m.send(m.pending)
	case "esc":
		m.step = stepForm
	}
	return nil
}

// Row ids of the form layout.
const (
	rowTitle = iota
	rowBlank1
	rowName
	rowDir
	rowList
	rowProfile
	rowSummary
	rowWorktree
	rowTarget
	rowBase
	rowBlank2
	rowStatus
	rowHints
)

func (m *newModel) View() tea.View {
	st := m.st
	if m.step == stepTrust {
		// Paths are fitted to the popup, cut in the middle so the root
		// and the repository/slug tail both stay readable.
		inner := max(m.width-2, labelWidth+8)
		where := []string{st.text.Render(middleCells(tildePath(m.pending.Cwd, m.home), inner))}
		if m.pending.Worktree {
			// claude runs in the new worktree, a git root of its own: the
			// answer applies to it.
			where = append(where,
				st.muted.Render("(the session runs in its new worktree:"),
				st.muted.Render("  "+middleCells(m.worktreeTarget(m.worktreeSlug()), inner-3)+")"))
		}
		return screen(append(append([]string{
			st.warning.Render("Trust this folder?"),
			"",
		}, where...), []string{
			"",
			st.muted.Render("Claude does not trust it yet and will ask first."),
			st.muted.Render(`y: adhoc answers "Yes, I trust this folder" for you.`),
			st.muted.Render(`n: you answer Claude's prompt ("No, exit" ends it).`),
			"",
			st.hints("y", "trust", "n", "don't", "esc", "back"),
		}...), nil)
	}

	inner := max(m.width-2, labelWidth+8) // screen() adds a one-cell margin
	clip := lipgloss.NewStyle().MaxWidth(inner)
	label := func(f int, text string) string {
		if m.field == f && m.step == stepForm {
			return st.focus.Render(lipgloss.NewStyle().Width(labelWidth).Render("› " + text))
		}
		return st.label.Render(lipgloss.NewStyle().Width(labelWidth).Render("  " + text))
	}

	status := m.status()
	summary, hasSummary := "", false
	if len(m.profiles) > 0 && m.summaries != nil {
		summary, hasSummary = m.summaries[m.profiles[m.profile]], true
	}
	inRepo := m.inRepo()
	keep := map[int]bool{rowTitle: true, rowBlank1: true, rowBlank2: true, rowStatus: true, rowHints: true,
		rowSummary: hasSummary, rowProfile: len(m.profiles) > 0,
		rowWorktree: inRepo, rowTarget: inRepo && m.worktree, rowBase: inRepo && m.worktree}
	listN := min(len(m.list), maxListRows)
	count := func() int {
		n := 2 + listN // name and directory rows
		for _, k := range keep {
			if k {
				n++
			}
		}
		return n
	}
	// Fit the popup: drop spacing, the summary and directory rows first,
	// then the hints (an error takes their place), the title, the status.
	if avail := m.height - 2; m.height > 0 {
	fit:
		for count() > avail {
			switch {
			case keep[rowStatus] && status == "":
				keep[rowStatus] = false
			case listN > 2:
				listN--
			case keep[rowBlank2]:
				keep[rowBlank2] = false
			case keep[rowBlank1]:
				keep[rowBlank1] = false
			case keep[rowSummary]:
				keep[rowSummary] = false
			case keep[rowTarget]:
				keep[rowTarget] = false
			case listN > 0:
				listN--
			case keep[rowHints] && keep[rowStatus]:
				keep[rowHints] = false
			case keep[rowTitle]:
				keep[rowTitle] = false
			case keep[rowHints]:
				keep[rowHints] = false
			case keep[rowStatus]:
				keep[rowStatus] = false
			default:
				break fit
			}
		}
	}

	var lines []string
	nameY, dirY := -1, -1
	add := func(id int, s string) {
		if id == rowName || id == rowDir || keep[id] {
			lines = append(lines, clip.Render(s))
		}
	}
	add(rowTitle, st.title.Render("New session"))
	add(rowBlank1, "")
	nameY = len(lines)
	add(rowName, label(fieldName, "Name")+m.name.View())
	dirY = len(lines)
	dirView := m.dir.View()
	if v := m.dir.Value(); m.field != fieldDir && lipgloss.Width(v) > m.dir.Width() {
		// Unfocused, a long path shows its tail, the part that tells
		// folders apart (the input would show its head).
		dirView = st.text.Render(tailCells(v, m.dir.Width()))
	}
	add(rowDir, label(fieldDir, "Directory")+dirView)
	lines = append(lines, m.listRows(listN, inner)...)
	if keep[rowProfile] {
		// The value starts in the same column as the text inputs.
		val := st.text.Render(m.profiles[m.profile])
		if m.field == fieldProfile && len(m.profiles) > 1 {
			val += st.key.Render("  ← →")
		}
		add(rowProfile, label(fieldProfile, "Profile")+val)
	}
	add(rowSummary, strings.Repeat(" ", labelWidth)+st.muted.Render(fitSummary(summary, inner-labelWidth)))
	baseY := -1
	if keep[rowWorktree] {
		val := st.muted.Render("[ ] off: run in the directory itself")
		key := ""
		if m.field == fieldWorktree {
			key = st.key.Render("  space")
		}
		if m.worktree {
			branch := "[x] on adhoc/" + m.worktreeSlug()
			room := inner - labelWidth - lipgloss.Width(key)
			val = st.text.Render(tailCells(branch, max(room, 8)))
			if more := " (-2, -3… if taken)"; lipgloss.Width(branch+more) <= room {
				val += st.muted.Render(more)
			}
		}
		add(rowWorktree, label(fieldWorktree, "Worktree")+val+key)
		// The target directory on its own line, the full width: where the
		// worktree goes is what the user needs to see (v0.10 moved it out
		// of the repository).
		add(rowTarget, strings.Repeat(" ", labelWidth)+st.muted.Render("→ "+
			middleCells(m.worktreeTarget(m.worktreeSlug()), inner-labelWidth-2)))
	}
	if keep[rowBase] {
		baseY = len(lines)
		add(rowBase, label(fieldBase, "Base")+m.baseRef.View())
	}
	add(rowBlank2, "")
	add(rowStatus, status)
	add(rowHints, m.hints(inner))

	var cur *tea.Cursor
	if m.step == stepForm {
		var c *tea.Cursor
		switch m.field {
		case fieldName:
			if c = m.name.Cursor(); c != nil {
				c.Y = nameY
			}
		case fieldDir:
			if c = m.dir.Cursor(); c != nil {
				c.Y = dirY
			}
		case fieldBase:
			if c = m.baseRef.Cursor(); c != nil && baseY >= 0 {
				c.Y = baseY
			}
		}
		if c != nil {
			c.X += labelWidth
			cur = c
		}
	}
	return screen(lines, cur)
}

func (m *newModel) status() string {
	switch {
	case m.step == stepBusy && m.worktree && m.inRepo():
		return m.st.muted.Render("creating the worktree and starting the session…")
	case m.step == stepBusy:
		return m.st.muted.Render("starting session…")
	case m.err != "":
		return m.st.err.Render("✗ " + m.err)
	}
	if typed, alt := m.takenName(); alt != "" {
		return m.st.err.Render("! " + cleanText(typed) + " is taken; enter creates " + cleanText(alt))
	}
	return ""
}

// takenName returns the typed name and the free name submit uses
// instead when another session already has it ("", "" otherwise).
// Session names are unique: the daemon refuses a taken one.
func (m *newModel) takenName() (typed, alt string) {
	typed = strings.TrimSpace(m.name.Value())
	if typed == "" || !m.taken[typed] {
		return "", ""
	}
	return typed, uniqueName(typed, m.taken)
}

// hints are the key hints for the focused field, fitted to w cells.
func (m *newModel) hints(w int) string {
	var pairs []string
	switch {
	case m.field == fieldName && m.name.Value() == "" && m.suggestion != "":
		pairs = []string{"enter", "create", "tab", "next", "→", "use name", "esc", "cancel"}
	case m.field == fieldDir && m.kind == listMatches:
		pairs = []string{"enter", "create", "tab", "next match", "esc", "back"}
	case m.field == fieldDir && m.pristine:
		pairs = []string{"enter", "create", "type", "replaces", "→", "edit", "tab", "complete", "esc", "cancel"}
	case m.field == fieldDir && len(m.list) > 0:
		pairs = []string{"enter", "create", "tab", "complete", "↑↓", "recent", "ctrl+u", "clear", "esc", "cancel"}
	case m.field == fieldDir:
		pairs = []string{"enter", "create", "tab", "complete", "ctrl+u", "clear", "esc", "cancel"}
	case m.field == fieldProfile && len(m.profiles) > 1:
		pairs = []string{"enter", "create", "← →", "profile", "esc", "cancel"}
	case m.field == fieldWorktree:
		pairs = []string{"enter", "create", "space", "isolated worktree on/off", "esc", "cancel"}
	case m.field == fieldBase:
		pairs = []string{"enter", "create", "type", "branch or commit (empty = HEAD)", "esc", "cancel"}
	default:
		pairs = []string{"enter", "create", "tab", "next", "esc", "cancel"}
	}
	return m.st.fitHints(w, pairs...)
}

// listRows renders n rows of the directory list under the field, scrolled
// so the highlighted row shows. The label column names the list ("recent"
// or "matches") and counts rows scrolled out of view.
func (m *newModel) listRows(n, inner int) []string {
	if n == 0 {
		return nil
	}
	st := m.st
	start := 0
	if m.sel >= n {
		start = m.sel - n + 1
	}
	pathW := max(inner-labelWidth-2, 4)
	focused := m.field == fieldDir && m.step == stepForm
	hl := lipgloss.NewStyle().Foreground(st.th.Accent).Bold(true).Underline(true)
	rows := make([]string, 0, n)
	for i := start; i < start+n; i++ {
		e := m.list[i]
		lbl := ""
		switch {
		case i == start && start > 0:
			lbl = fmt.Sprintf("↑ %d more", start)
		case i == start+n-1 && start+n < len(m.list) && n > 1:
			lbl = fmt.Sprintf("↓ %d more", len(m.list)-start-n)
		case i == start && m.kind == listMatches:
			lbl = "matches"
		case i == start:
			lbl = "recent"
		}
		lblCell := st.muted.Render(lipgloss.NewStyle().Width(labelWidth).Render("  " + lbl))
		if i == m.sel && focused {
			sel := lipgloss.NewStyle().Foreground(st.th.Fg).Background(st.th.SelBg).Bold(true)
			text := renderPath(e.text, e.pos, pathW, sel, sel.Foreground(st.th.Accent).Underline(true))
			pad := max(pathW-lipgloss.Width(text), 0)
			rows = append(rows, lblCell+st.key.Render("▌")+sel.Render(" ")+text+sel.Render(strings.Repeat(" ", pad)))
			continue
		}
		base := st.muted
		if i == m.sel {
			base = st.text
		}
		rows = append(rows, lblCell+"  "+renderPath(e.text, e.pos, pathW, base, hl))
	}
	return rows
}

// renderPath draws text in at most w cells, cutting from the left (the
// end of a path matters most) and highlighting the runes at pos.
func renderPath(text string, pos []int, w int, base, hl lipgloss.Style) string {
	rs := []rune(text)
	skip := 0
	if lipgloss.Width(text) > w {
		used := 1 // the "…"
		skip = len(rs)
		for skip > 0 {
			rw := lipgloss.Width(string(rs[skip-1]))
			if used+rw > w {
				break
			}
			used += rw
			skip--
		}
	}
	mark := make(map[int]bool, len(pos))
	for _, p := range pos {
		mark[p] = true
	}
	var b strings.Builder
	if skip > 0 {
		b.WriteString(base.Render("…"))
	}
	for i := skip; i < len(rs); {
		j := i
		for j < len(rs) && mark[j] == mark[i] {
			j++
		}
		s := base
		if mark[i] {
			s = hl
		}
		b.WriteString(s.Render(string(rs[i:j])))
		i = j
	}
	return b.String()
}

// summaryShort are fitSummary's abbreviations, applied in order until the
// profile summary fits.
var summaryShort = []struct{ long, short string }{
	{"permissions ", "perm "},
	{"orchestration ", "orch "},
	{" · ", "·"},
}

// fitSummary shortens a profile summary ("model haiku · permissions
// default · no MCP · orchestration off") to w cells by abbreviating its
// words, so the end (orchestration on/off) is not cut off at the 74-column
// popup (field demo core I5); what still does not fit is clipped.
func fitSummary(s string, w int) string {
	for _, a := range summaryShort {
		if lipgloss.Width(s) <= w {
			return s
		}
		s = strings.ReplaceAll(s, a.long, a.short)
	}
	return s
}

// middleCells fits s into w cells by cutting its middle: a path keeps its
// head (the root) and, preferably, its last three components (for a
// worktree: "worktrees/<repository key>/<slug>" or ".adhoc/worktrees/
// <slug>", which tells the two layouts apart; field demo git I3), else
// its last two.
func middleCells(s string, w int) string {
	if lipgloss.Width(s) <= w || w < 8 {
		return tailCells(s, max(w, 1))
	}
	tail := s
	if i := strings.LastIndexByte(s, '/'); i > 0 {
		if j := strings.LastIndexByte(s[:i], '/'); j >= 0 {
			tail = s[j:]
			if k := strings.LastIndexByte(s[:j], '/'); k > 0 && lipgloss.Width(s[k:]) <= w*3/4 {
				tail = s[k:]
			}
		} else {
			tail = s[i:]
		}
	}
	tw := lipgloss.Width(tail)
	if tw > w*3/4 {
		tw = w * 3 / 4
		tail = strings.TrimPrefix(tailCells(tail, tw), "…")
		tw = lipgloss.Width(tail)
	}
	head := []rune(s)
	hw := w - tw - 1 // the ellipsis
	var b strings.Builder
	used := 0
	for _, r := range head {
		cw := lipgloss.Width(string(r))
		if used+cw > hw {
			break
		}
		b.WriteRune(r)
		used += cw
	}
	return b.String() + "…" + tail
}

// tailCells keeps the end of s within w cells, led by "…" when cut.
func tailCells(s string, w int) string {
	if lipgloss.Width(s) <= w {
		return s
	}
	rs := []rune(s)
	from, used := len(rs), 1 // the ellipsis
	for from > 0 && used+lipgloss.Width(string(rs[from-1])) <= w {
		from--
		used += lipgloss.Width(string(rs[from]))
	}
	return "…" + string(rs[from:])
}
