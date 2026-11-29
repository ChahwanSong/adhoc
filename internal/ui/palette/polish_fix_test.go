package palette

import (
	"strings"
	"testing"

	"github.com/ChahwanSong/adhoc/internal/rpc"
)

// TestGitActionsNeedARepo: the Git actions are offered only for a shown
// session in a git work tree (its git badge).
func TestGitActionsNeedARepo(t *testing.T) {
	rec := &recorder{}
	s := sampleSnapshot()
	s.Sessions[0].Git = nil
	for _, it := range Items(s, rec.env()) {
		if it.Kind == KindAction && strings.HasPrefix(it.Title, "Git:") {
			t.Errorf("non-repo session offers %q", it.Title)
		}
	}
	s.Sessions[0].Git = &rpc.GitView{Branch: "main"}
	find(t, Items(s, rec.env()), KindAction, "Git: status")
}

// TestReportPathCleanedLikeTitles: a report path with an escape is drawn
// the way the sidebar and the title draw it (the control character goes,
// it does not turn into a space).
func TestReportPathCleanedLikeTitles(t *testing.T) {
	rec := &recorder{}
	s := sampleSnapshot()
	s.Reports = []rpc.ReportView{{Path: "/srv/r/evil-\x1b[31mred.html"}}
	it := find(t, Items(s, rec.env()), KindAction, "Open report evil-[31mred.html")
	if !strings.Contains(it.Subtitle, "evil-[31mred.html") || strings.ContainsRune(it.Subtitle, 0x1b) {
		t.Errorf("subtitle = %q", it.Subtitle)
	}
}
