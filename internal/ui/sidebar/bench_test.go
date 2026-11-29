package sidebar

import (
	"fmt"
	"image/color"
	"testing"
	"time"

	"charm.land/lipgloss/v2"

	"github.com/ChahwanSong/adhoc/internal/rpc"
	"github.com/ChahwanSong/adhoc/internal/ui/theme"
)

// benchSnapshot is a busy sidebar: n sessions in mixed states, Korean and
// Latin names, long folders, a last message on each, subagents and pins.
func benchSnapshot(n int) rpc.Snapshot {
	states := []string{"working", "needs_input", "done", "idle", "exited", "suspended"}
	s := rpc.Snapshot{Focus: rpc.FocusSidebar, Counts: map[string]int{}}
	for i := range n {
		name := fmt.Sprintf("api-refactor-%02d", i)
		if i%3 == 1 {
			name = fmt.Sprintf("리포트-gpu-분석-%02d", i)
		}
		st := states[i%len(states)]
		v := rpc.SessionView{
			ID: fmt.Sprintf("%08d-0000-4000-8000-000000000000", i), Short: fmt.Sprintf("%08d", i),
			Name: name, Cwd: fmt.Sprintf("/home/u/src/project-%02d/services/backend/api", i),
			State: st, Detail: "Bash", Index: i + 1, Since: t0.Add(-time.Duration(i) * 7 * time.Minute),
			Unread:      i%4 == 2,
			Pinned:      i%7 == 0,
			Subagents:   i % 3,
			LastMessage: "작업을 마쳤습니다. 테스트 42개가 모두 통과했고 README의 설치 절차를 갱신했습니다. Next: review the diff.",
		}
		s.Sessions = append(s.Sessions, v)
		s.Counts[st]++
	}
	s.Shown = s.Sessions[3].ID
	return s
}

// BenchmarkRender20 is one sidebar frame (layout + styling) with 20
// sessions in a 34x48 pane: what every snapshot and spinner tick costs.
func BenchmarkRender20(b *testing.B) {
	s := benchSnapshot(20)
	th, ic := theme.ByName("tokyonight"), theme.IconSet("unicode")
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		_ = render(s, 3, 34, 48, th, ic, i, renderOpts{})
	}
}

// BenchmarkView20 is the model's View (visible rows, filter, layout) with
// 20 sessions: the full per-frame cost Bubble Tea pays.
func BenchmarkView20(b *testing.B) {
	for _, bc := range []struct {
		name   string
		groups bool
		filter string
	}{{"plain", false, ""}, {"groups", true, ""}, {"filter", false, "ap"}} {
		b.Run(bc.name, func(b *testing.B) {
			m := New(nil, theme.ByName("tokyonight"), theme.IconSet("unicode"), 34, GroupByStatus(bc.groups)).(*model)
			m.width, m.height = 34, 48
			m.online = true
			m.apply(benchSnapshot(20))
			if bc.filter != "" {
				m.filter.SetValue(bc.filter)
			}
			b.ReportAllocs()
			for b.Loop() {
				m.frame++
				_ = m.View()
			}
		})
	}
}

// TestPaintMatchesLipgloss pins paint, textWidth and runeWidth to the
// lipgloss calls they replace.
func TestPaintMatchesLipgloss(t *testing.T) {
	th := theme.ByName("tokyonight")
	texts := []string{"", " ", "api-refactor", "리포트-gpu", " ⠹ ", "a\tb", "x\ny", "é", "👩‍💻 dev", "~/src/api · Bash"}
	colors := []color.Color{nil, th.Accent, th.SelBg}
	for _, txt := range texts {
		if got, want := textWidth(txt), lipgloss.Width(txt); got != want {
			t.Errorf("textWidth(%q) = %d, want %d", txt, got, want)
		}
		for _, r := range txt {
			if got, want := runeWidth(r), lipgloss.Width(string(r)); got != want {
				t.Errorf("runeWidth(%q) = %d, want %d", r, got, want)
			}
		}
		for _, fg := range colors {
			for _, bg := range colors {
				for _, bold := range []bool{false, true} {
					for _, ul := range []bool{false, true} {
						got := paint(txt, fg, bg, bold, ul)
						want := style(fg, bg, bold).Underline(ul).Render(txt)
						if got != want {
							t.Errorf("paint(%q, %v, %v, %v, %v) = %q, want %q", txt, fg, bg, bold, ul, got, want)
						}
					}
				}
			}
		}
	}
}
