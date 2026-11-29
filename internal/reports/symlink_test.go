package reports

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestSymlinkedRoots covers roots that are themselves symlinks: a
// configured root may point anywhere (the user chose it) and is listed
// and served through its link; a session root (<cwd>/reports) is used only
// when its link stays strictly below the session's cwd; a registered file
// is never served through a symlink.
func TestSymlinkedRoots(t *testing.T) {
	base := t.TempDir()
	// Configured ~/reports -> win/reports (WSL: /mnt/c/Users/me/reports).
	win := filepath.Join(base, "win", "reports")
	writeFile(t, filepath.Join(win, "a.html"), "<title>A</title>WIN-REPORT", time.Time{})
	home := filepath.Join(base, "home")
	must(t, os.MkdirAll(home, 0o755))
	cfgRoot := filepath.Join(home, "reports")
	must(t, os.Symlink(win, cfgRoot))

	// Session repos: evil ships reports -> .. (the parent of its cwd),
	// dot ships reports -> . (its cwd), abs ships reports -> / and good
	// ships reports -> docs/out (inside its cwd).
	writeFile(t, filepath.Join(home, "Documents", "secret.html"), "SECRET", time.Time{})
	writeFile(t, filepath.Join(home, "Documents", "secret.txt"), "SECRET", time.Time{})
	evil := filepath.Join(home, "evil")
	writeFile(t, filepath.Join(evil, "top.html"), "SECRET-CWD", time.Time{})
	must(t, os.Symlink("..", filepath.Join(evil, "reports")))
	dot := filepath.Join(home, "dot")
	writeFile(t, filepath.Join(dot, "top.html"), "SECRET-CWD", time.Time{})
	must(t, os.Symlink(".", filepath.Join(dot, "reports")))
	abs := filepath.Join(home, "abs")
	must(t, os.MkdirAll(abs, 0o755))
	must(t, os.Symlink("/", filepath.Join(abs, "reports")))
	dotgit := filepath.Join(home, "dotgit")
	writeFile(t, filepath.Join(dotgit, ".git", "config"), "SECRET-TOKEN", time.Time{})
	writeFile(t, filepath.Join(dotgit, ".git", "x.html"), "SECRET-GIT", time.Time{})
	must(t, os.Symlink(".git", filepath.Join(dotgit, "reports")))
	good := filepath.Join(home, "good")
	writeFile(t, filepath.Join(good, "docs", "out", "g.html"), "<title>G</title>GOOD-REPORT", time.Time{})
	must(t, os.Symlink("docs/out", filepath.Join(good, "reports")))

	// A registered file that is a symlink to a sibling secret.
	regDir := filepath.Join(base, "proj")
	writeFile(t, filepath.Join(regDir, "id_rsa"), "KEY", time.Time{})
	regLink := filepath.Join(regDir, "r.html")
	must(t, os.Symlink("id_rsa", regLink))

	ix := NewIndex([]string{cfgRoot})
	ix.SetSessionDirs(map[string]string{"s-evil": evil, "s-dot": dot, "s-abs": abs, "s-dotgit": dotgit, "s-good": good})
	must(t, ix.Register(regLink, "s-good"))

	got := paths(ix.Scan())
	want := []string{filepath.Join(cfgRoot, "a.html"), filepath.Join(good, "reports", "g.html")}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("Scan = %q, want %q", got, want)
	}

	s := NewServer(ix, 0)
	startServer(t, s)
	addr := s.ln.Addr().String()
	tok := "/" + s.token
	allowed := map[string]string{
		filepath.Join(cfgRoot, "a.html"):           "WIN-REPORT",
		filepath.Join(good, "reports", "g.html"):   "GOOD-REPORT",
		filepath.Join(good, "reports", "nope.css"): "", // missing: 404 below
	}
	for target, want := range allowed {
		code, body := rawGet(t, addr, tok+target, addr)
		if want == "" {
			if code != http.StatusNotFound {
				t.Errorf("GET %q = %d, want 404", target, code)
			}
			continue
		}
		if code != http.StatusOK || !strings.Contains(body, want) {
			t.Errorf("GET %q = %d %q, want 200 with %q", target, code, body, want)
		}
	}
	for _, target := range []string{
		filepath.Join(evil, "reports", "Documents", "secret.txt"),
		filepath.Join(evil, "reports", "Documents", "secret.html"),
		filepath.Join(evil, "reports", "evil", "top.html"),
		filepath.Join(dot, "reports", "top.html"),
		filepath.Join(abs, "reports", "etc", "passwd"),
		filepath.Join(abs, "reports", "etc", "hostname"),
		filepath.Join(dotgit, "reports", "config"),
		filepath.Join(dotgit, "reports", "x.html"),
		regLink,
	} {
		code, body := rawGet(t, addr, tok+target, addr)
		if code != http.StatusNotFound || strings.Contains(body, "SECRET") || strings.Contains(body, "KEY") {
			t.Errorf("GET %q = %d %q, want 404", target, code, body)
		}
	}
}

// TestScanTimeoutKeepsLastListing checks that a root whose walk hangs
// keeps its previous listing, does not delay Scan past the timeout, and
// is not walked again while its first walk is still running.
func TestScanTimeoutKeepsLastListing(t *testing.T) {
	ix := NewIndex([]string{"/r/fast", "/r/slow"})
	ix.scanTimeout = 50 * time.Millisecond
	release := make(chan struct{})
	var slowWalks atomic.Int32
	hang := false
	ix.walk = func(r Root) []Report {
		if r.Dir == "/r/slow" {
			slowWalks.Add(1)
			if hang {
				<-release
			}
		}
		return []Report{{Path: r.Dir + "/x.html"}}
	}
	if got := paths(ix.Scan()); len(got) != 2 {
		t.Fatalf("first Scan = %q, want both roots", got)
	}
	hang = true
	for range 3 {
		start := time.Now()
		got := paths(ix.Scan())
		if d := time.Since(start); d > time.Second {
			t.Fatalf("Scan took %v with a hung root", d)
		}
		if !slices.Contains(got, "/r/slow/x.html") || !slices.Contains(got, "/r/fast/x.html") {
			t.Fatalf("Scan with a hung root = %q, want the previous listing kept", got)
		}
	}
	if n := slowWalks.Load(); n != 2 {
		t.Fatalf("slow root walked %d times, want 2 (no second walk while one hangs)", n)
	}
	close(release)
}

// TestScanCachesTitles checks that an unchanged file's title is not read
// again, and that a changed one is.
func TestScanCachesTitles(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "a.html")
	mt := time.Now().Add(-time.Hour).Truncate(time.Second)
	writeFile(t, p, "<title>one</title>", mt)
	ix := NewIndex([]string{dir})
	if r := ix.Scan(); len(r) != 1 || r[0].Title != "one" {
		t.Fatalf("Scan = %+v", r)
	}
	// Same size and mtime: the cached title stays (proves no re-read).
	writeFile(t, p, "<title>two</title>", mt)
	if r := ix.Scan(); len(r) != 1 || r[0].Title != "one" {
		t.Fatalf("Scan with unchanged size/mtime = %+v, want cached title", r)
	}
	writeFile(t, p, "<title>three</title>", mt.Add(time.Minute))
	if r := ix.Scan(); len(r) != 1 || r[0].Title != "three" {
		t.Fatalf("Scan after a change = %+v, want new title", r)
	}
}

// TestScanTimeoutCoversRegistered checks that a registered file whose stat
// hangs (a stalled /mnt/c) does not delay Scan past the timeout, keeps its
// previous listing, and is not statted again while the first stat still
// runs; once it answers, the next Scan sees the new state.
func TestScanTimeoutCoversRegistered(t *testing.T) {
	dir := t.TempDir()
	fast, slow := filepath.Join(dir, "fast.html"), filepath.Join(dir, "slow.html")
	writeFile(t, fast, "<title>Fast</title>", time.Time{})
	writeFile(t, slow, "<title>Slow</title>", time.Time{})
	ix := NewIndex(nil)
	ix.scanTimeout = 50 * time.Millisecond
	must(t, ix.Register(fast, "s1"))
	must(t, ix.Register(slow, "s2"))
	release := make(chan struct{})
	var hang atomic.Bool
	var slowStats atomic.Int32
	ix.lstat = func(p string) (os.FileInfo, error) {
		if p == slow {
			slowStats.Add(1)
			if hang.Load() {
				<-release
			}
		}
		return os.Lstat(p)
	}
	if got := paths(ix.Scan()); len(got) != 2 || !slices.Contains(got, fast) || !slices.Contains(got, slow) {
		t.Fatalf("first Scan = %q, want both registered files", got)
	}
	hang.Store(true)
	for range 3 {
		start := time.Now()
		reps := ix.Scan()
		if d := time.Since(start); d > time.Second {
			t.Fatalf("Scan took %v with a hung registered file", d)
		}
		got := paths(reps)
		if !slices.Contains(got, slow) || !slices.Contains(got, fast) {
			t.Fatalf("Scan with a hung registered file = %q, want the previous listing kept", got)
		}
		for _, r := range reps {
			if !r.Registered || (r.Path == slow && (r.Session != "s2" || r.Title != "Slow")) {
				t.Fatalf("kept report = %+v", r)
			}
		}
	}
	if n := slowStats.Load(); n != 2 {
		t.Fatalf("slow file statted %d times, want 2 (no second stat while one hangs)", n)
	}
	// The hung stat answers after fast.html was removed: a later stat
	// forgets it.
	must(t, os.Remove(fast))
	hang.Store(false)
	close(release)
	deadline := time.Now().Add(5 * time.Second)
	for {
		got := paths(ix.Scan())
		if slices.Equal(got, []string{slow}) && !slices.Contains(ix.Registered(), fast) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("Scan after the stat answered = %q, registered %q; want only %q", got, ix.Registered(), slow)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
