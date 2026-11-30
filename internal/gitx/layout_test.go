package gitx

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// extLayout is a root layout under a fresh temporary directory.
func extLayout(t *testing.T) Layout {
	t.Helper()
	return Layout{Root: filepath.Join(realpath(t, t.TempDir()), "worktrees")}
}

func TestResolveLayout(t *testing.T) {
	for _, c := range []struct {
		cfg, dir string
		want     Layout
	}{
		{"", "/data/worktrees", Layout{Root: "/data/worktrees"}},
		{"repo", "/data/worktrees", Layout{}},
		{"REPO", "/data/worktrees", Layout{}},
		{" Repo ", "/data/worktrees", Layout{}},
		{"/srv/wt/", "/data/worktrees", Layout{Root: "/srv/wt"}},
		{"", "", Layout{}},
	} {
		if got := ResolveLayout(c.cfg, c.dir); got != c.want {
			t.Errorf("ResolveLayout(%q, %q) = %+v, want %+v", c.cfg, c.dir, got, c.want)
		}
	}
	if !(Layout{}).InRepo() || (Layout{Root: "/x"}).InRepo() {
		t.Error("InRepo")
	}
}

// TestRepoKey: the key is the same from the main checkout and from a
// linked worktree, differs between two repositories with the same name,
// and a bare repository is keyed by its git directory.
func TestRepoKey(t *testing.T) {
	repo := newRepo(t)
	key, err := RepoKey(tctx(t), repo)
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^repo-[0-9a-f]{8}$`).MatchString(key) {
		t.Fatalf("RepoKey = %q", key)
	}
	linked := filepath.Join(t.TempDir(), "linked")
	g(t, repo, "worktree", "add", "-q", "-b", "other", linked)
	if k, err := RepoKey(tctx(t), filepath.Join(linked)); err != nil || k != key {
		t.Errorf("RepoKey from a linked worktree = %q, %v; want %q", k, err, key)
	}
	if err := os.MkdirAll(filepath.Join(repo, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if k, _ := RepoKey(tctx(t), filepath.Join(repo, "sub")); k != key {
		t.Errorf("RepoKey from a subdirectory = %q, want %q", k, key)
	}
	other := newRepo(t) // also named "repo"
	if k, _ := RepoKey(tctx(t), other); k == key || !strings.HasPrefix(k, "repo-") {
		t.Errorf("RepoKey of another repo named repo = %q (first %q)", k, key)
	}

	bare := filepath.Join(t.TempDir(), "proj.git")
	g(t, repo, "clone", "-q", "--bare", repo, bare)
	if k, err := RepoKey(tctx(t), bare); err != nil || !regexp.MustCompile(`^proj-[0-9a-f]{8}$`).MatchString(k) {
		t.Errorf("RepoKey of a bare repository = %q, %v", k, err)
	}
	wt := filepath.Join(t.TempDir(), "wt")
	g(t, bare, "worktree", "add", "-q", wt, "main")
	kb, _ := RepoKey(tctx(t), bare)
	if k, _ := RepoKey(tctx(t), wt); k != kb {
		t.Errorf("RepoKey from a bare repository's worktree = %q, want %q", k, kb)
	}
}

func TestLayoutOf(t *testing.T) {
	for _, c := range []struct {
		path string
		want Layout
		ok   bool
	}{
		{"/r/.adhoc/worktrees/x", Layout{}, true},
		{"/data/wt/proj-0123abcd/x", Layout{Root: "/data/wt"}, true},
		{"/data/wt/proj-0123abcd/x/", Layout{Root: "/data/wt"}, true},
		{"/data/wt/proj/x", Layout{}, false},
		{"/data/wt/proj-0123ABCD/x", Layout{}, false},
		{"", Layout{}, false},
	} {
		got, ok := LayoutOf(c.path)
		if got != c.want || ok != c.ok {
			t.Errorf("LayoutOf(%q) = %+v, %v; want %+v, %v", c.path, got, ok, c.want, c.ok)
		}
	}
}

func TestMainWorktree(t *testing.T) {
	repo := newRepo(t)
	l := extLayout(t)
	wt, _, err := AddWorktree(tctx(t), l, repo, "x", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{repo, wt} {
		if m, err := MainWorktree(tctx(t), dir); err != nil || m != realpath(t, repo) {
			t.Errorf("MainWorktree(%s) = %q, %v", dir, m, err)
		}
	}
	legacy, _, err := AddWorktree(tctx(t), Layout{}, repo, "y", "")
	if err != nil {
		t.Fatal(err)
	}
	if m, err := MainWorktree(tctx(t), legacy); err != nil || m != realpath(t, repo) {
		t.Errorf("MainWorktree(legacy) = %q, %v", m, err)
	}
	if _, err := MainWorktree(tctx(t), t.TempDir()); err == nil {
		t.Error("MainWorktree outside a repository succeeded")
	}
	bare := filepath.Join(t.TempDir(), "b.git")
	g(t, repo, "clone", "-q", "--bare", repo, bare)
	if _, err := MainWorktree(tctx(t), bare); err == nil {
		t.Error("MainWorktree of a bare repository succeeded")
	}
}

// TestAddWorktreeExternalLayout: <root>/<key>/<slug> on adhoc/<slug>, the
// marker names the repository, info/exclude is not touched, and a taken
// name gets the -2 suffix.
func TestAddWorktreeExternalLayout(t *testing.T) {
	repo := newRepo(t)
	l := extLayout(t)
	path, branch, err := AddWorktree(tctx(t), l, repo, "feat", "")
	if err != nil {
		t.Fatal(err)
	}
	key, _ := RepoKey(tctx(t), repo)
	if want := filepath.Join(l.Root, key, "feat"); path != want || branch != "adhoc/feat" {
		t.Fatalf("AddWorktree = %q, %q; want %q", path, branch, want)
	}
	if target, err := l.Target(tctx(t), repo, "feat"); err != nil || target != path {
		t.Errorf("Target = %q, %v", target, err)
	}
	marker, err := os.ReadFile(filepath.Join(l.Root, key, RepoMarker))
	if err != nil || string(marker) != realpath(t, filepath.Join(repo, ".git"))+"\n" {
		t.Errorf("marker = %q, %v", marker, err)
	}
	if st, err := os.Stat(filepath.Join(l.Root, key)); err != nil || st.Mode().Perm() != 0o700 {
		t.Errorf("key dir mode: %v, %v", st, err)
	}
	if data, _ := os.ReadFile(filepath.Join(repo, ".git", "info", "exclude")); strings.Contains(string(data), ".adhoc") {
		t.Errorf("info/exclude changed:\n%s", data)
	}
	if exists(filepath.Join(repo, ".adhoc")) {
		t.Error(".adhoc created inside the repository")
	}
	if st := mustStatus(t, repo); st.Dirty() {
		t.Errorf("main checkout dirty: %+v", st)
	}
	p2, b2, err := AddWorktree(tctx(t), l, repo, "feat", "")
	if err != nil || p2 != filepath.Join(l.Root, key, "feat-2") || b2 != "adhoc/feat-2" {
		t.Errorf("second AddWorktree = %q, %q, %v", p2, b2, err)
	}
	// From inside a worktree the same directory is used.
	p3, _, err := AddWorktree(tctx(t), l, path, "nested", "")
	if err != nil || filepath.Dir(p3) != filepath.Join(l.Root, key) {
		t.Errorf("AddWorktree from a worktree = %q, %v", p3, err)
	}
}

// TestAddWorktreeRepoLayout: the in-repository layout is v0.6's.
func TestAddWorktreeRepoLayout(t *testing.T) {
	repo := newRepo(t)
	path, branch, err := AddWorktree(tctx(t), ResolveLayout("repo", "/unused"), repo, "feat", "")
	if err != nil {
		t.Fatal(err)
	}
	if path != wtPath(realpath(t, repo), "feat") || branch != "adhoc/feat" {
		t.Errorf("AddWorktree = %q, %q", path, branch)
	}
	if data, _ := os.ReadFile(filepath.Join(repo, ".git", "info", "exclude")); !strings.Contains(string(data), "/.adhoc/") {
		t.Errorf("info/exclude lacks /.adhoc/:\n%s", data)
	}
	if exists(filepath.Join(filepath.Dir(path), RepoMarker)) {
		t.Error("marker written in the repository layout")
	}
	if err := removeWT(tctx(t), path, false); err != nil {
		t.Fatal(err)
	}
	if !exists(filepath.Join(repo, ".adhoc", "worktrees")) {
		t.Error("the in-repository worktrees directory was removed")
	}
}

// TestGitCleanKeepsExternalWorktrees is the data-loss regression of D4:
// `git clean -ffdx` in the main checkout deleted <repo>/.adhoc/worktrees
// with the other sessions' uncommitted work; a worktree in the root
// layout survives it.
func TestGitCleanKeepsExternalWorktrees(t *testing.T) {
	repo := newRepo(t)
	l := extLayout(t)
	path, _, err := AddWorktree(tctx(t), l, repo, "work", "")
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(path, "draft.txt"), "uncommitted work\n")
	write(t, filepath.Join(path, "a.txt"), "edited\n")
	write(t, filepath.Join(repo, "junk.o"), "x")
	g(t, repo, "clean", "-ffdx")
	if exists(filepath.Join(repo, "junk.o")) {
		t.Fatal("git clean did not run")
	}
	if b, err := os.ReadFile(filepath.Join(path, "draft.txt")); err != nil || string(b) != "uncommitted work\n" {
		t.Errorf("untracked work lost: %q, %v", b, err)
	}
	if b, _ := os.ReadFile(filepath.Join(path, "a.txt")); string(b) != "edited\n" {
		t.Errorf("edit lost: %q", b)
	}
	ue := unsafeErr(t, removeWT(tctx(t), path, false))
	if ue.Untracked != 1 || ue.Unstaged != 1 {
		t.Errorf("removal report = %+v", ue)
	}
}

// TestRemoveWorktreeBothLayouts: legacy and root-layout worktrees are
// removed safely (refused with work in them) and by force, with the
// branch kept.
func TestRemoveWorktreeBothLayouts(t *testing.T) {
	for _, c := range []struct {
		name string
		l    func(t *testing.T) Layout
	}{
		{"legacy", func(*testing.T) Layout { return Layout{} }},
		{"root", extLayout},
	} {
		t.Run(c.name, func(t *testing.T) {
			repo := newRepo(t)
			l := c.l(t)
			clean, _, err := AddWorktree(tctx(t), l, repo, "clean", "")
			if err != nil {
				t.Fatal(err)
			}
			dirty, _, err := AddWorktree(tctx(t), l, repo, "dirty", "")
			if err != nil {
				t.Fatal(err)
			}
			write(t, filepath.Join(dirty, "new.txt"), "x\n")
			if res, err := RemoveWorktree(tctx(t), clean, false); err != nil || res.Branch != "adhoc/clean" {
				t.Fatalf("safe removal: %+v, %v", res, err)
			}
			unsafeErr(t, removeWT(tctx(t), dirty, false))
			if !exists(dirty) {
				t.Fatal("refused removal removed the worktree")
			}
			commitFile(t, dirty, "c.txt", "c\n", "only here")
			write(t, filepath.Join(dirty, "more.txt"), "x\n")
			if res, err := RemoveWorktree(tctx(t), dirty, true); err != nil || res.Branch != "adhoc/dirty" {
				t.Fatalf("forced removal: %+v, %v", res, err)
			}
			if exists(clean) || exists(dirty) {
				t.Error("worktree left behind")
			}
			for _, b := range []string{"adhoc/clean", "adhoc/dirty"} {
				if g(t, repo, "branch", "--list", b) == "" {
					t.Errorf("branch %s deleted", b)
				}
			}
			if out := g(t, repo, "worktree", "list"); strings.Contains(out, "clean") || strings.Contains(out, "dirty") {
				t.Errorf("still registered:\n%s", out)
			}
		})
	}
}

// TestRemoveWorktreeRemovesEmptyRepoDir: the <root>/<key> directory goes
// with its last worktree (DiscardWorktree and RemoveSnapshot too), not
// before; the root stays.
func TestRemoveWorktreeRemovesEmptyRepoDir(t *testing.T) {
	repo := newRepo(t)
	l := extLayout(t)
	a, _, err := AddWorktree(tctx(t), l, repo, "a", "")
	if err != nil {
		t.Fatal(err)
	}
	b, _, err := AddWorktree(tctx(t), l, repo, "b", "")
	if err != nil {
		t.Fatal(err)
	}
	keyDir := filepath.Dir(a)
	if err := removeWT(tctx(t), a, false); err != nil {
		t.Fatal(err)
	}
	if !exists(filepath.Join(keyDir, RepoMarker)) {
		t.Fatal("key dir emptied while a worktree is left in it")
	}
	if err := removeWT(tctx(t), b, false); err != nil {
		t.Fatal(err)
	}
	if exists(keyDir) {
		t.Error("empty key dir left behind")
	}
	if !exists(l.Root) {
		t.Error("root removed")
	}

	// DiscardWorktree of a fresh worktree.
	c, _, err := AddWorktree(tctx(t), l, repo, "c", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := DiscardWorktree(tctx(t), c, mustStatus(t, c).Head); err != nil {
		t.Fatal(err)
	}
	if exists(keyDir) {
		t.Error("key dir left behind by DiscardWorktree")
	}

	// A stray file keeps the directory.
	d, _, err := AddWorktree(tctx(t), l, repo, "d", "")
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(keyDir, "notes.txt"), "mine\n")
	if err := removeWT(tctx(t), d, false); err != nil {
		t.Fatal(err)
	}
	if !exists(filepath.Join(keyDir, "notes.txt")) || !exists(filepath.Join(keyDir, RepoMarker)) {
		t.Error("a key dir with a foreign file was cleaned up")
	}
}

// TestRemoveMissingExternal: a root-layout worktree whose directory was
// deleted is unregistered through the marker, with no repository hint;
// the emptied key dir goes too.
func TestRemoveMissingExternal(t *testing.T) {
	repo := newRepo(t)
	l := extLayout(t)
	p, _, err := AddWorktree(tctx(t), l, repo, "gone", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(p); err != nil {
		t.Fatal(err)
	}
	res, err := RemoveWorktree(tctx(t), p, false)
	if err != nil || !res.Gone || res.Branch != "adhoc/gone" {
		t.Fatalf("missing worktree: %+v, %v", res, err)
	}
	if out := g(t, repo, "worktree", "list"); strings.Contains(out, "gone") {
		t.Errorf("still registered:\n%s", out)
	}
	if exists(filepath.Dir(p)) {
		t.Error("key dir left behind")
	}
	if res, err := RemoveWorktree(tctx(t), p, false); err == nil || res.Branch != "" {
		// The key dir and its marker are gone: nothing names the
		// repository any more, so this is an ordinary missing path.
		t.Errorf("second removal: %+v, %v", res, err)
	}
	// RemoveSnapshot of a missing snapshot in the root layout too.
	s, _, err := AddSnapshot(tctx(t), l, repo, "snap.v", "HEAD", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(s); err != nil {
		t.Fatal(err)
	}
	if err := RemoveSnapshot(tctx(t), s, false); err != nil {
		t.Fatalf("RemoveSnapshot of a missing snapshot: %v", err)
	}
	if out := g(t, repo, "worktree", "list"); strings.Contains(out, "snap.v") {
		t.Errorf("snapshot still registered:\n%s", out)
	}
}

// TestAdhocWorktreeRejectsForeign: a linked worktree elsewhere, one in a
// directory shaped like a key of another repository, the main checkout
// and a subdirectory of a worktree are all refused.
func TestAdhocWorktreeRejectsForeign(t *testing.T) {
	repo := newRepo(t)
	l := extLayout(t)
	own, _, err := AddWorktree(tctx(t), l, repo, "own", "")
	if err != nil {
		t.Fatal(err)
	}
	elsewhere := filepath.Join(t.TempDir(), "elsewhere")
	g(t, repo, "worktree", "add", "-q", "-b", "e", elsewhere)
	wrongKey := filepath.Join(t.TempDir(), "repo-00000000", "wt")
	g(t, repo, "worktree", "add", "-q", "-b", "w", wrongKey)
	if err := os.MkdirAll(filepath.Join(own, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{elsewhere, wrongKey, repo, filepath.Join(own, "sub")} {
		if _, err := RemoveWorktree(tctx(t), p, true); err == nil {
			t.Errorf("RemoveWorktree(%s) succeeded", p)
		}
		if !exists(p) {
			t.Errorf("%s was removed", p)
		}
	}
	if _, err := RemoveWorktree(tctx(t), elsewhere, true); err == nil || !strings.Contains(err.Error(), "not an adhoc worktree") {
		t.Errorf("foreign worktree error = %v", err)
	}
	// Another repository's key directory does not make this one's
	// worktree in it adhoc's.
	other := newRepo(t)
	okey, _ := RepoKey(tctx(t), other)
	sneaky := filepath.Join(l.Root, okey, "sneaky")
	g(t, repo, "worktree", "add", "-q", "-b", "s", sneaky)
	if _, err := RemoveWorktree(tctx(t), sneaky, true); err == nil {
		t.Error("removed a worktree in another repository's key directory")
	}
}

// TestFindWorktreeExternal: FindWorktree looks where the layout puts the
// slug, in both layouts.
func TestFindWorktreeExternal(t *testing.T) {
	repo := newRepo(t)
	for _, l := range []Layout{extLayout(t), {}} {
		if _, _, ok, err := FindWorktree(tctx(t), l, repo, "flow-x"); ok || err != nil {
			t.Fatalf("FindWorktree before AddWorktree = %v, %v", ok, err)
		}
		path, branch, err := AddWorktree(tctx(t), l, repo, "flow-x", "")
		if err != nil {
			t.Fatal(err)
		}
		p, b, ok, err := FindWorktree(tctx(t), l, repo, "flow-x")
		if err != nil || !ok || p != path || b != branch {
			t.Errorf("FindWorktree(%+v) = %q, %q, %v, %v; want %q", l, p, b, ok, err, path)
		}
		if err := removeWT(tctx(t), path, true); err != nil {
			t.Fatal(err)
		}
		g(t, repo, "branch", "-q", "-D", branch)
	}
	// Made in one layout, not found through the other.
	path, _, err := AddWorktree(tctx(t), Layout{}, repo, "only-legacy", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, ok, _ := FindWorktree(tctx(t), extLayout(t), repo, "only-legacy"); ok {
		t.Errorf("found %s through the root layout", path)
	}
}

// TestAddSnapshotExternal: snapshots go into the layout's directory, are
// replaced in place, and are removed with the key dir.
func TestAddSnapshotExternal(t *testing.T) {
	repo := newRepo(t)
	l := extLayout(t)
	first := mustStatus(t, repo).Head
	p, _, err := AddSnapshot(tctx(t), l, repo, "snap.v", first, false)
	if err != nil {
		t.Fatal(err)
	}
	key, _ := RepoKey(tctx(t), repo)
	if p != filepath.Join(l.Root, key, "snap.v") {
		t.Fatalf("snapshot at %s", p)
	}
	commitFile(t, repo, "c.txt", "c\n", "second")
	second := mustStatus(t, repo).Head
	p2, kept, err := AddSnapshot(tctx(t), l, repo, "snap.v", second, true)
	if err != nil || p2 != p || kept != "" {
		t.Fatalf("replace: %q, %q, %v", p2, kept, err)
	}
	if mustStatus(t, p2).Head != second {
		t.Error("snapshot not at the second commit")
	}
	if err := RemoveSnapshot(tctx(t), p2, false); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Dir(p)) {
		t.Error("key dir left behind")
	}
}

// TestWorktreeBareExternal: a bare repository with linked worktrees in
// the root layout: keyed by the git directory, removable.
func TestWorktreeBareExternal(t *testing.T) {
	src := newRepo(t)
	bare := filepath.Join(t.TempDir(), "repo.git")
	g(t, src, "clone", "-q", "--bare", src, bare)
	mainWT := filepath.Join(t.TempDir(), "main-wt")
	g(t, bare, "worktree", "add", "-q", mainWT, "main")
	l := extLayout(t)
	path, _, err := AddWorktree(tctx(t), l, mainWT, "x", "")
	if err != nil {
		t.Fatal(err)
	}
	key, _ := RepoKey(tctx(t), bare)
	if path != filepath.Join(l.Root, key, "x") {
		t.Fatalf("path = %s, want key %s", path, key)
	}
	if err := removeWT(tctx(t), path, false); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if exists(filepath.Dir(path)) {
		t.Error("key dir left behind")
	}
}
