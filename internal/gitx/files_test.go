package gitx

import (
	"path/filepath"
	"testing"
)

func TestFiles(t *testing.T) {
	repo := newRepo(t)
	write(t, filepath.Join(repo, "a.txt"), "changed\n")              // unstaged
	write(t, filepath.Join(repo, "새 파일.txt"), "new\n")               // staged add
	write(t, filepath.Join(repo, "dir", "untracked one.txt"), "u\n") // untracked
	g(t, repo, "add", "--", "새 파일.txt")
	g(t, repo, "mv", "b.txt", "이름 b.txt") // staged rename

	cs, truncated, err := Files(tctx(t), repo)
	if err != nil || truncated {
		t.Fatalf("Files: %v (truncated %v)", err, truncated)
	}
	got := map[string]Change{}
	for _, c := range cs {
		got[c.Path] = c
	}
	if c := got["a.txt"]; c.Kind != ChangeOrdinary || c.Index != '.' || c.Work != 'M' || c.Staged() || !c.Unstaged() {
		t.Errorf("a.txt = %+v", c)
	}
	if c := got["새 파일.txt"]; c.Index != 'A' || !c.Staged() || c.Unstaged() {
		t.Errorf("새 파일.txt = %+v", c)
	}
	if c := got["이름 b.txt"]; c.Kind != ChangeRenamed || c.Orig != "b.txt" || c.Index != 'R' {
		t.Errorf("rename = %+v", c)
	}
	if c := got["dir/untracked one.txt"]; c.Kind != ChangeUntracked || c.Staged() || c.Unstaged() {
		t.Errorf("untracked = %+v", c)
	}
	if len(cs) != 4 {
		t.Errorf("%d changes, want 4: %+v", len(cs), cs)
	}
}

func TestParseFiles(t *testing.T) {
	out := "1 .M N... 100644 100644 100644 aaa aaa a b.txt\x00" +
		"2 R. N... 100644 100644 100644 aaa aaa R100 new name\x00old name\x00" +
		"u UU N... 100644 100644 100644 100644 aaa bbb ccc conf.txt\x00" +
		"? x y\x00"
	cs, _, err := parseFiles(out)
	if err != nil {
		t.Fatal(err)
	}
	want := []Change{
		{Kind: '1', Index: '.', Work: 'M', Path: "a b.txt"},
		{Kind: '2', Index: 'R', Work: '.', Path: "new name", Orig: "old name"},
		{Kind: 'u', Index: 'U', Work: 'U', Path: "conf.txt"},
		{Kind: '?', Index: '?', Work: '?', Path: "x y"},
	}
	if len(cs) != len(want) {
		t.Fatalf("got %+v", cs)
	}
	for i := range want {
		if cs[i] != want[i] {
			t.Errorf("entry %d = %+v, want %+v", i, cs[i], want[i])
		}
	}
	for _, bad := range []string{"1 .M short\x00", "2 R. N... 1 2 3 a b R100 p\x00", "z what\x00"} {
		if _, _, err := parseFiles(bad); err == nil {
			t.Errorf("parseFiles(%q) accepted", bad)
		}
	}
}
