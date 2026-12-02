package sidebar

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

// footerText is the hint line of the footer, without styling.
func footerText(p painter, s rpc.Snapshot) string {
	lines := p.footer(s, "", false, 0)
	return strings.TrimRight(ansi.Strip(lines[len(lines)-1]), " ")
}

// TestKillHintFits: the kill key shows in the footer at the default
// sidebar width (34) and at 20 columns, with the sidebar focused (x kill)
// and with the session focused (<focus key> x kill), a tab hint present
// or not.
func TestKillHintFits(t *testing.T) {
	th, ic := theme.ByName("tokyonight"), theme.IconSet("unicode")
	sessions := []rpc.SessionView{{ID: "a", Name: "a", State: "idle"}}
	withTab := rpc.Snapshot{Sessions: sessions, Hosts: []rpc.HostView{{Name: "n1"}}}
	for _, w := range []int{34, 20} {
		p := painter{th: th, ic: ic, w: w}
		for _, s := range []rpc.Snapshot{{Sessions: sessions}, withTab} {
			if got := footerText(p, s); !strings.Contains(got, "x kill") {
				t.Errorf("width %d, sidebar focus: footer %q lacks x kill", w, got)
			}
			s.Focus = rpc.FocusSlot
			if got := footerText(p, s); !strings.HasPrefix(got, " M-s x kill") {
				t.Errorf("width %d, slot focus: footer %q does not start with M-s x kill", w, got)
			}
		}
	}
	p := painter{th: th, ic: ic, w: 34}
	if got := footerText(p, rpc.Snapshot{Sessions: sessions}); got != " enter show  x kill  ? keys  n new" {
		t.Errorf("sidebar footer at 34 = %q", got)
	}
	if got := footerText(p, rpc.Snapshot{Sessions: sessions, Focus: rpc.FocusSlot}); got != " M-s x kill  M-x cmds  M-n new" {
		t.Errorf("slot footer at 34 = %q", got)
	}
	// [keys] rebinds focus: the hint follows; unbound, no kill hint.
	keys := map[string]string{"focus": "M-p", "palette": "M-x", "new": "M-n"}
	if got := footerText(p, rpc.Snapshot{Sessions: sessions, Focus: rpc.FocusSlot, Keys: keys}); !strings.HasPrefix(got, " M-p x kill") {
		t.Errorf("rebound focus: %q", got)
	}
	delete(keys, "focus")
	if got := footerText(p, rpc.Snapshot{Sessions: sessions, Focus: rpc.FocusSlot, Keys: keys}); strings.Contains(got, "kill") {
		t.Errorf("unbound focus still hints kill: %q", got)
	}
	// Wider, the focus key itself follows.
	p.w = 60
	if got := footerText(p, rpc.Snapshot{Sessions: sessions, Focus: rpc.FocusSlot}); !strings.Contains(got, "M-s focus") {
		t.Errorf("slot footer at 60 = %q", got)
	}
}

func TestKillQuestionCopy(t *testing.T) {
	q := killQuestion(rpc.SessionView{ID: "0123456789", Name: "api", Cwd: "/srv/api", LastMessage: "done"})
	if q[0] != "Kill api?" || !strings.Contains(q[1], "removes the session from the list") ||
		!strings.Contains(q[1], "adhoc restore 01234567") || !strings.HasPrefix(q[1], "01234567 · /srv/api\n") {
		t.Errorf("kill question = %q", q)
	}
	// The popup grows with a long name, so the key hints stay inside it.
	short := popupKill(rpc.SessionView{ID: "0123456789", Name: "api", Cwd: "/srv/api", LastMessage: "done"})
	long := popupKill(rpc.SessionView{ID: "0123456789", Name: strings.Repeat("a-really-long-session-name-", 3), Cwd: "/srv/api"})
	if short.height != 12 || long.height <= short.height {
		t.Errorf("kill popup heights: %d (short name), %d (long name)", short.height, long.height)
	}
}
