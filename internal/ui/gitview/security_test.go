package gitview

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChahwanSong/adhoc/internal/gitx"
)

// TestDigestSeesChangesBeyondDiffCap pins the fix for a confirmation bypass:
// the display diffs are capped at gitx.DiffMaxBytes, so a digest over them
// missed edits past the cap made between "y" and the commit. The digest now
// includes the full index / work-tree trees.
func TestDigestSeesChangesBeyondDiffCap(t *testing.T) {
	dir := newRepo(t)
	big := filepath.Join(dir, "big.txt")
	line := strings.Repeat("x", 99) + "\n"
	n := gitx.DiffMaxBytes/len(line) + 2000 // well past the cap
	var b strings.Builder
	for i := 0; i < n; i++ {
		b.WriteString(line)
	}
	write(t, big, b.String())
	g(t, dir, "add", "big.txt")
	g(t, dir, "commit", "-q", "-m", "big")

	// Rewrite every line so the diff is far larger than the cap, then stage.
	edited := strings.ReplaceAll(b.String(), "x", "y")
	write(t, big, edited)
	g(t, dir, "add", "big.txt")

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	before, err := takeSnap(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(before.staged, gitx.DiffTruncatedNote) {
		t.Fatalf("test setup: staged diff should be truncated (len %d)", len(before.staged))
	}

	// Change only the LAST line (beyond the displayed part) and stage it.
	last := strings.LastIndex(edited, line[:0]+strings.Repeat("y", 99))
	changed := edited[:last] + "SNEAKY" + edited[last+6:]
	write(t, big, changed)
	g(t, dir, "add", "big.txt")
	after, err := takeSnap(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if before.staged != after.staged {
		t.Log("display diffs differ too (fine)")
	}
	for _, all := range []bool{false, true} {
		if before.digest(all) == after.digest(all) {
			t.Fatalf("digest(all=%v) unchanged after an edit beyond the diff cap", all)
		}
	}

	// Unstaged edit beyond the cap: the commit -a digest must change. (The
	// plain-commit digest may change too — it also covers the status counts —
	// which only means one extra, harmless re-confirmation.)
	write(t, big, changed[:len(changed)-10]+"TAILCHANGE")
	after2, err := takeSnap(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if after.digest(true) == after2.digest(true) {
		t.Fatal("commit -a digest unchanged after an unstaged edit beyond the cap")
	}
	if after2.indexTree != after.indexTree {
		t.Fatal("index tree changed although nothing new was staged")
	}
	if after2.allTree == after.allTree {
		t.Fatal("work-tree tree unchanged after an unstaged edit")
	}
}

// TestCommitTreesNoSideEffects: `git stash create` must not create
// refs/stash or alter the index/work tree.
func TestCommitTreesNoSideEffects(t *testing.T) {
	dir := newRepo(t)
	write(t, filepath.Join(dir, "a.txt"), "changed\n")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	idx, all, err := gitx.CommitTrees(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if idx == "" || all == "" || idx == all {
		t.Fatalf("trees: index=%q all=%q (want distinct non-empty)", idx, all)
	}
	if _, err := os.Stat(filepath.Join(dir, ".git", "refs", "stash")); err == nil {
		t.Fatal("refs/stash was created")
	}
	if got := g(t, dir, "status", "--porcelain"); got != "M a.txt" {
		t.Fatalf("status changed: %q", got)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "a.txt"))
	if string(data) != "changed\n" {
		t.Fatalf("work tree changed: %q", data)
	}
}
