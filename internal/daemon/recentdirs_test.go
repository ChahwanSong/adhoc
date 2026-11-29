package daemon

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/rpc"
)

func TestRankDirsFrecency(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	uses := []dirUse{
		// /often: four uses last week (1 each) tie with one use a minute ago.
		{"/often", ago(3 * 24 * time.Hour)},
		{"/often", ago(4 * 24 * time.Hour)},
		{"/often", ago(5 * 24 * time.Hour)},
		{"/often/", ago(6 * 24 * time.Hour)}, // cleaned: same dir, 4 uses = 4
		{"/now", ago(time.Minute)},           // 4, newer than /often: first
		{"/today", ago(2 * time.Hour)},       // 2
		{"/old", ago(90 * 24 * time.Hour)},   // 0.25
		{"/gone", ago(time.Second)},          // filtered by exists
		{"relative", ago(time.Second)},       // ignored
		{"", ago(time.Second)},               // ignored
	}
	asked := map[string]int{}
	exists := func(p string) bool { asked[p]++; return p != "/gone" }

	got := rankDirs(uses, now, 10, exists)
	want := []string{"/now", "/often", "/today", "/old"}
	if len(got) != len(want) {
		t.Fatalf("got %+v, want paths %v", got, want)
	}
	for i, w := range want {
		if got[i].Path != w {
			t.Errorf("rank %d = %s, want %s (%+v)", i, got[i].Path, w, got)
		}
	}
	if o := got[1]; o.Uses != 4 || o.Score != 4 || !o.Last.Equal(ago(3*24*time.Hour)) {
		t.Errorf("/often = %+v, want 4 uses, score 4, last 3 days ago", o)
	}
	for p, n := range asked {
		if n != 1 {
			t.Errorf("exists(%s) asked %d times", p, n)
		}
	}

	// The limit counts existing directories only, and stops asking.
	asked = map[string]int{}
	if got := rankDirs(uses, now, 2, exists); len(got) != 2 || got[0].Path != "/now" || got[1].Path != "/often" {
		t.Errorf("limit 2 = %+v", got)
	}
	if asked["/today"] != 0 || asked["/old"] != 0 {
		t.Errorf("exists asked beyond the limit: %v", asked)
	}
}

// TestRecentDirsRPC: session.recentDirs ranks live and killed (archived)
// sessions' directories and drops ones that no longer exist.
func TestRecentDirsRPC(t *testing.T) {
	e := newEnv(t)
	e.startDaemon()
	other := filepath.Join(e.root, "other")
	gone := filepath.Join(e.root, "gone")
	for _, d := range []string{other, gone} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	newIn := func(name, dir string) string {
		var res rpc.NewResult
		e.mustCall(rpc.MethodSessionNew, rpc.NewParams{Name: name, Cwd: dir}, &res)
		return res.ID
	}
	e.newSession("w1")
	e.newSession("w2")
	o := newIn("o", other)
	newIn("g", gone)
	e.mustCall(rpc.MethodSessionKill, rpc.IDParams{ID: o}, nil) // archived still counts
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}

	var res rpc.RecentDirsResult
	e.mustCall(rpc.MethodSessionRecentDirs, rpc.RecentDirsParams{}, &res)
	if len(res.Dirs) != 2 || res.Dirs[0].Path != e.cwd || res.Dirs[1].Path != other {
		t.Fatalf("recent dirs = %+v, want %s (2 uses) then %s", res.Dirs, e.cwd, other)
	}
	if res.Dirs[0].Uses != 2 || res.Dirs[1].Uses != 1 || res.Dirs[0].Last.IsZero() {
		t.Errorf("uses/last wrong: %+v", res.Dirs)
	}
	e.mustCall(rpc.MethodSessionRecentDirs, rpc.RecentDirsParams{Limit: 1}, &res)
	if len(res.Dirs) != 1 {
		t.Errorf("limit 1 gave %+v", res.Dirs)
	}
}
