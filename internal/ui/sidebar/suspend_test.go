package sidebar

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/status"
	"github.com/ChahwanSong/adhoc/internal/testutil"
)

// suspendHandler records calls and answers session.suspend with res.
type suspendHandler struct {
	mu    sync.Mutex
	calls []call
	res   rpc.SuspendResult
}

func (h *suspendHandler) Handle(_ context.Context, method string, params json.RawMessage) (any, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, call{method, string(params)})
	if method == rpc.MethodSessionSuspend {
		return h.res, nil
	}
	return nil, nil
}

func (h *suspendHandler) Subscribe() (<-chan rpc.Snapshot, func()) {
	return make(chan rpc.Snapshot), func() {}
}

func (h *suspendHandler) taken() []call {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := h.calls
	h.calls = nil
	return out
}

func suspendDaemon(t *testing.T) (*rpc.Client, *suspendHandler) {
	t.Helper()
	h := &suspendHandler{}
	sock := filepath.Join(testutil.ShortTempDir(t), "ctl.sock")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = rpc.Serve(ctx, sock, h)
	}()
	t.Cleanup(func() { cancel(); <-done })
	deadline := time.Now().Add(5 * time.Second)
	for {
		c, err := rpc.Dial(sock, time.Second)
		if err == nil {
			t.Cleanup(func() { c.Close() })
			return c, h
		}
		if time.Now().After(deadline) {
			t.Fatalf("dial fake daemon: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// keyMsg runs one key press and returns the message its command produced
// (nil without a command).
func keyMsg(m *model, key string) tea.Msg {
	r := []rune(key)[0]
	_, cmd := m.Update(tea.KeyPressMsg{Code: r, Text: key})
	if cmd == nil {
		return nil
	}
	return cmd()
}

// TestSidebarSuspendKey: z (and its jamo ㅋ) calls session.suspend with
// the selected session; a refusal is flashed; other tabs ignore it.
func TestSidebarSuspendKey(t *testing.T) {
	c, h := suspendDaemon(t)
	m := newModel(t, c, 34, 30)
	s := sampleSnapshot()
	m.apply(s)

	m.move(3)
	if msg := keyMsg(m, "z"); msg != (infoMsg{"suspended · Enter resumes"}) {
		t.Errorf("z: message %#v, want the success flash", msg)
	}
	m.move(2)
	keyMsg(m, "ㅋ")
	want := []call{
		{rpc.MethodSessionSuspend, `{"ids":["` + s.Sessions[3].ID + `"]}`},
		{rpc.MethodSessionSuspend, `{"ids":["` + s.Sessions[2].ID + `"]}`},
	}
	if got := h.taken(); len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("calls = %+v, want %+v", got, want)
	}

	h.res = rpc.SuspendResult{Refused: []rpc.SuspendRefusal{{ID: s.Sessions[0].ID, Name: "api-refactor",
		Reason: `session "api-refactor" is working;` + "\x1b[2J" + ` only an idle session can be suspended`}}}
	m.move(0)
	msg, ok := keyMsg(m, "z").(actionErrMsg)
	if !ok || strings.ContainsRune(msg.err.Error(), '\x1b') ||
		!strings.Contains(msg.err.Error(), `session "api-refactor" is working`) {
		t.Fatalf("refusal message = %#v", msg)
	}
	m.Update(msg)
	if !strings.Contains(m.flash, "only an idle session can be suspended") {
		t.Errorf("flash = %q", m.flash)
	}
	// The short form, when the daemon sends one, fits the footer.
	h.res.Refused[0].Short = "working: idle only"
	if msg, ok := keyMsg(m, "z").(actionErrMsg); !ok || msg.err.Error() != "working: idle only" {
		t.Errorf("short refusal = %#v", msg)
	}
	h.res = rpc.SuspendResult{Already: []string{"api-refactor"}}
	if msg := keyMsg(m, "z"); msg != (infoMsg{"already suspended · Enter resumes"}) {
		t.Errorf("already: %#v", msg)
	}
	h.taken()

	m.setTab(rpc.TabHosts)
	keyMsg(m, "z")
	if got := h.taken(); len(got) != 0 {
		t.Errorf("z on the Hosts tab called %+v", got)
	}
}

// TestSidebarSuspendedDetail: a row the user suspended reads "suspended —
// show to resume" when selected, and keeps its width for the cwd
// otherwise (like a restore's suspended row).
func TestSidebarSuspendedDetail(t *testing.T) {
	m := newModel(t, nil, 40, 30)
	s := sampleSnapshot()
	s.Sessions[3].State, s.Sessions[3].Detail, s.Sessions[3].Dead = string(status.Suspended), status.DetailSuspended, true
	m.apply(s)
	m.move(3)
	if out := plain(m.View().Content); !strings.Contains(out, "suspended — show to resume") {
		t.Errorf("selected suspended row lacks its detail:\n%s", out)
	}
	// At the default width (34) too: the detail wins over the cwd.
	m34 := newModel(t, nil, 34, 30)
	m34.apply(s)
	m34.move(3)
	if out := plain(m34.View().Content); !strings.Contains(out, "suspended — show to resume") {
		t.Errorf("34 columns: selected suspended row cut:\n%s", out)
	}
	m.move(0)
	if out := plain(m.View().Content); strings.Contains(out, "suspended — show") {
		t.Errorf("unselected suspended row shows its detail:\n%s", out)
	}
}
