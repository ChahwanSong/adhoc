package fuzzy

import (
	"fmt"
	"slices"
	"testing"
)

func TestFuzzyBasics(t *testing.T) {
	for _, c := range []struct {
		query, target string
		ok            bool
		pos           []int
	}{
		{"", "anything", true, nil},
		{"   ", "anything", true, nil},
		{"api", "api-refactor", true, []int{0, 1, 2}},
		{"API", "api-refactor", true, []int{0, 1, 2}},
		{"arf", "api-refactor", true, []int{0, 4, 6}},
		{"ns", "New session", true, []int{0, 4}},
		{"new sess", "New session", true, []int{0, 1, 2, 4, 5, 6, 7}},
		{"sess new", "New session", true, []int{0, 1, 2, 4, 5, 6, 7}},
		{"xyz", "api-refactor", false, nil},
		{"rotcafer", "refactor", false, nil}, // order matters within a term
		{"refactorx", "refactor", false, nil},
		{"new zzz", "New session", false, nil}, // every term must match
	} {
		s, pos, ok := Match(c.query, c.target)
		if ok != c.ok || !slices.Equal(pos, c.pos) {
			t.Errorf("Match(%q, %q) = %d %v %v; want ok=%v pos=%v", c.query, c.target, s, pos, ok, c.ok, c.pos)
		}
	}

	// Prefix and word starts beat scattered and mid-word matches.
	better := []struct{ query, hi, lo string }{
		{"api", "api-refactor", "rapid"},
		{"api", "api-refactor", "a_p_i"},
		{"ns", "New session", "notes"},
		{"gpu", "report-gpu", "debug-pump"},
		{"doc", "Doctor", "ad-hoc docs"},
		{"rf", "ReFactor", "reform"},
	}
	for _, c := range better {
		hs, _, hok := Match(c.query, c.hi)
		ls, _, lok := Match(c.query, c.lo)
		if !hok || !lok || hs <= ls {
			t.Errorf("Match(%q): %q scored %d (ok %v), %q scored %d (ok %v); want the first higher",
				c.query, c.hi, hs, hok, c.lo, ls, lok)
		}
	}

	// Positions are rune indices, also after wide runes.
	if _, pos, ok := Match("gpu", "리포트-gpu"); !ok || !slices.Equal(pos, []int{4, 5, 6}) {
		t.Errorf("Match(gpu, 리포트-gpu) positions = %v, %v", pos, ok)
	}
}

func TestFuzzyChoseong(t *testing.T) {
	for _, c := range []struct {
		query, target string
		ok            bool
		pos           []int
	}{
		{"ㄹㅍ", "리포트-gpu", true, []int{0, 1}},
		{"ㄹㅍㅌ", "리포트", true, []int{0, 1, 2}},
		{"ㅇㅍㄹ", "api-리팩터", false, nil},
		{"ㄹㅍ", "api-리팩터", true, []int{4, 5}},
		{"리포", "리포트-gpu", true, []int{0, 1}},
		{"리ㅍ", "리포트", true, []int{0, 1}}, // composed text then an initial
		{"ㄿ", "리포트", true, []int{0, 1}},  // IME compound ㄹ+ㅍ
		{"ㅄ", "버스", true, []int{0, 1}},   // ㅂ+ㅅ
		{"gpu ㄹㅍ", "리포트-gpu", true, []int{0, 1, 4, 5, 6}},
		{"ㄱ", "까치", false, nil}, // plain and tense consonants differ
		{"ㄲ", "까치", true, []int{0}},
		{"ㄱ", "go", false, nil}, // jamo never match Latin letters
		{"ㅏ", "아", false, nil},  // vowels are not initials
		{"ㅎ", "ㅎㅎ", true, []int{0}},
	} {
		s, pos, ok := Match(c.query, c.target)
		if ok != c.ok || !slices.Equal(pos, c.pos) {
			t.Errorf("Match(%q, %q) = %d %v %v; want ok=%v pos=%v", c.query, c.target, s, pos, ok, c.ok, c.pos)
		}
	}

	// Decomposed (conjoining jamo) targets and queries match precomposed
	// text; positions index the composed runes.
	nfd := "리포트-gpu" // 리포트-gpu
	if got := NFC(nfd); got != "리포트-gpu" {
		t.Fatalf("NFC(nfd) = %q", got)
	}
	if _, pos, ok := Match("ㄹㅍ", nfd); !ok || !slices.Equal(pos, []int{0, 1}) {
		t.Errorf("Match(ㄹㅍ, nfd) = %v %v", pos, ok)
	}
	if _, pos, ok := Match("리포", "리포트"); !ok || !slices.Equal(pos, []int{0, 1}) {
		t.Errorf("Match(nfd 리포, 리포트) = %v %v", pos, ok)
	}
	// An initial matches its syllable whether typed alone or as a word start.
	if _, _, ok := Match("ㅌ", "api-리팩터"); !ok {
		t.Error("ㅌ should match 터")
	}
}

func TestNFC(t *testing.T) {
	for in, want := range map[string]string{
		"":            "",
		"plain ascii": "plain ascii",
		"한글":          "한글",
		"한":         "한",  // L+V+T
		"한":          "한",  // LV+T
		"한ᄀ":        "한ᄀ", // trailing lone L stays
		"각ᅡ":        "각ᅡ", // T is not reused as a new L
		"ㄱㅏ":          "ㄱㅏ", // compatibility jamo never compose
		"한ᆫ":          "한ᆫ", // LVT + T stays
	} {
		if got := NFC(in); got != want {
			t.Errorf("NFC(%q) = %q, want %q", in, got, want)
		}
	}
	// Every syllable round-trips through its decomposition.
	for s := rune(sBase); s < sBase+sCount; s += 97 {
		l := lBase + (s-sBase)/nCount
		v := vBase + (s-sBase)%nCount/tCount
		str := string([]rune{l, v})
		if tt := (s - sBase) % tCount; tt != 0 {
			str += string(tBase + tt)
		}
		if got := NFC(str); got != string(s) {
			t.Fatalf("NFC(decomposed %q) = %q", string(s), got)
		}
	}
}

func TestRankStable(t *testing.T) {
	items := []string{"beta", "alpha", "gamma", "alpha", "delta", "alpha"}
	got := Rank("alpha", items)
	if idx := indexes(got); !slices.Equal(idx, []int{1, 3, 5}) {
		t.Errorf("equal scores reordered: %v", idx)
	}

	all := Rank("", items)
	if idx := indexes(all); !slices.Equal(idx, []int{0, 1, 2, 3, 4, 5}) {
		t.Errorf("empty query = %v, want input order", idx)
	}
	for _, r := range all {
		if r.Score != 0 || r.Positions != nil {
			t.Errorf("empty query result %+v, want score 0 and no positions", r)
		}
	}

	names := []string{"notes", "New session", "infra-check", "리포트-gpu", "api-리팩터", "report-gpu", "nightly-snapshot"}
	first := fmt.Sprint(Rank("ns", names))
	for i := 0; i < 20; i++ {
		if again := fmt.Sprint(Rank("ns", names)); again != first {
			t.Fatalf("Rank not deterministic: %s vs %s", again, first)
		}
	}
	r := Rank("ns", names)
	if len(r) == 0 || names[r[0].Index] != "New session" {
		t.Errorf("Rank(ns) = %v, want New session first", r)
	}
	for i := 1; i < len(r); i++ {
		if r[i-1].Score < r[i].Score {
			t.Errorf("not sorted by score: %v", r)
		}
	}
	if r := Rank("ㄹㅍ", names); len(r) != 2 || names[r[0].Index] != "리포트-gpu" || names[r[1].Index] != "api-리팩터" {
		t.Errorf("Rank(ㄹㅍ) = %v", r)
	}
}

func indexes(rs []Result) []int {
	out := make([]int, len(rs))
	for i, r := range rs {
		out[i] = r.Index
	}
	return out
}

// BenchmarkRank200 measures a 200-session palette keystroke.
func BenchmarkRank200(b *testing.B) {
	items := make([]string, 200)
	for i := range items {
		items[i] = fmt.Sprintf("session-%03d-리팩터-~/src/project/%d", i, i)
	}
	for b.Loop() {
		Rank("ㄹㅍ src 1", items)
	}
}
