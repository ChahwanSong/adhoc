package gitx

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestWorkTreeChanges(t *testing.T) {
	ctx := tctx(t)
	repo := newRepo(t)
	commitFile(t, repo, "c.txt", "c\n", "c")
	commitFile(t, repo, "old name.txt", "o\n", "o")
	if got, err := WorkTreeChanges(ctx, repo); err != nil || got != nil {
		t.Fatalf("clean work tree = %q, %v", got, err)
	}
	write(t, filepath.Join(repo, "a.txt"), "changed\n")                    // modified, unstaged
	write(t, filepath.Join(repo, "dir", "sub", "new.txt"), "n\n")          // untracked, in a new directory
	write(t, filepath.Join(repo, "staged.txt"), "s\n")                     // added
	write(t, filepath.Join(repo, ".gitignore"), "ignored.log\n")           // untracked
	write(t, filepath.Join(repo, "ignored.log"), "x\n")                    // ignored: git add -A skips it
	write(t, filepath.Join(repo, "tab\tand\nnewline.txt"), "weird name\n") // -z keeps it whole
	g(t, repo, "add", "staged.txt")
	if err := os.Remove(filepath.Join(repo, "b.txt")); err != nil { // deleted
		t.Fatal(err)
	}
	g(t, repo, "rm", "-q", "--cached", "c.txt") // deleted in the index, still on disk (untracked)
	g(t, repo, "mv", "old name.txt", "new name.txt")
	got, err := WorkTreeChanges(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{".gitignore", "a.txt", "b.txt", "c.txt", "dir/sub/new.txt", "new name.txt", "old name.txt", "staged.txt", "tab\tand\nnewline.txt"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("WorkTreeChanges = %q\nwant %q", got, want)
	}
}

func TestWorkTreeChangesMerge(t *testing.T) {
	ctx := tctx(t)
	repo := newRepo(t)
	g(t, repo, "checkout", "-q", "-b", "side")
	commitFile(t, repo, "a.txt", "side\n", "side a")
	commitFile(t, repo, "side.txt", "s\n", "side file")
	g(t, repo, "checkout", "-q", "main")
	commitFile(t, repo, "a.txt", "main\n", "main a")
	cmd := []string{"merge", "-q", "--no-ff", "--no-edit", "side"}
	if _, err := run(ctx, repo, opts{}, cmd...); err == nil {
		t.Fatal("setup: the merge did not conflict")
	}
	got, err := WorkTreeChanges(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a.txt", "side.txt"}; !reflect.DeepEqual(got, want) {
		t.Errorf("WorkTreeChanges during a merge = %q, want %q", got, want)
	}
}

func TestBranchChanges(t *testing.T) {
	ctx := tctx(t)
	repo := newRepo(t)
	g(t, repo, "checkout", "-q", "-b", "task")
	commitFile(t, repo, "task.txt", "t\n", "task adds")
	g(t, repo, "rm", "-q", "b.txt")
	g(t, repo, "mv", "a.txt", "moved.txt")
	g(t, repo, "commit", "-q", "-m", "task deletes and renames")
	g(t, repo, "checkout", "-q", "main")
	// The base moves on after the branch was made: its change is not part
	// of what a merge of task brings.
	commitFile(t, repo, "main.txt", "m\n", "main adds")

	got, err := BranchChanges(ctx, repo, "task")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a.txt", "b.txt", "moved.txt", "task.txt"}; !reflect.DeepEqual(got, want) {
		t.Errorf("BranchChanges(task) = %q, want %q", got, want)
	}
	// The reverse direction: what main brings into task.
	g(t, repo, "checkout", "-q", "task")
	if got, err := BranchChanges(ctx, repo, "main"); err != nil || !reflect.DeepEqual(got, []string{"main.txt"}) {
		t.Errorf("BranchChanges(main) from task = %q, %v", got, err)
	}
	// A branch already merged brings nothing.
	g(t, repo, "merge", "-q", "--no-edit", "main")
	if got, err := BranchChanges(ctx, repo, "main"); err != nil || got != nil {
		t.Errorf("BranchChanges of a merged branch = %q, %v", got, err)
	}
	if _, err := RangeChanges(ctx, repo, "--output=/tmp/x", "HEAD"); err == nil {
		t.Error("RangeChanges accepted an option as a revision")
	}
	if _, err := BranchChanges(ctx, repo, "no-such-branch"); err == nil {
		t.Error("BranchChanges of a missing branch succeeded")
	}
}

func TestParsePorcelainV1(t *testing.T) {
	got, err := parsePorcelainV1("R  new\x00old\x00 M x\x00!! ign\x00?? u\x00")
	if err != nil || !reflect.DeepEqual(got, []string{"new", "old", "u", "x"}) {
		t.Errorf("parse = %q, %v", got, err)
	}
	for _, bad := range []string{"XY", "R  new\x00", "MMxpath\x00"} {
		if _, err := parsePorcelainV1(bad); err == nil {
			t.Errorf("parse(%q) accepted", bad)
		}
	}
}

// TestChangesSince: the net change from a base commit to the work tree,
// commits since base included, paths changed back excluded.
func TestChangesSince(t *testing.T) {
	ctx := tctx(t)
	repo := newRepo(t)
	base := g(t, repo, "rev-parse", "HEAD")
	commitFile(t, repo, ".mcp.json", "{}\n", "sneak it in")
	commitFile(t, repo, "kept.txt", "k\n", "kept")
	if err := os.Remove(filepath.Join(repo, ".mcp.json")); err != nil { // restored, uncommitted
		t.Fatal(err)
	}
	write(t, filepath.Join(repo, "a.txt"), "changed\n")
	write(t, filepath.Join(repo, "dir", "new.txt"), "n\n")
	write(t, filepath.Join(repo, ".gitignore"), "*.log\n")
	write(t, filepath.Join(repo, "x.log"), "ignored\n")
	got, err := ChangesSince(ctx, repo, base)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{".gitignore", "a.txt", "dir/new.txt", "kept.txt"}; !reflect.DeepEqual(got, want) {
		t.Errorf("ChangesSince = %q, want %q", got, want)
	}
	if _, err := ChangesSince(ctx, repo, "--output=/tmp/x"); err == nil {
		t.Error("ChangesSince accepted an option as a commit")
	}
}
