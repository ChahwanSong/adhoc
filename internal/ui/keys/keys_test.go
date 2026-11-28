package keys

import "testing"

func TestLatinMapping(t *testing.T) {
	cases := map[rune]rune{
		'ㅂ': 'q', 'ㅈ': 'w', 'ㄷ': 'e', 'ㄱ': 'r', 'ㅅ': 't', 'ㅛ': 'y', 'ㅕ': 'u',
		'ㅑ': 'i', 'ㅐ': 'o', 'ㅔ': 'p', 'ㅁ': 'a', 'ㄴ': 's', 'ㅇ': 'd', 'ㄹ': 'f',
		'ㅎ': 'g', 'ㅗ': 'h', 'ㅓ': 'j', 'ㅏ': 'k', 'ㅣ': 'l', 'ㅋ': 'z', 'ㅌ': 'x',
		'ㅊ': 'c', 'ㅍ': 'v', 'ㅠ': 'b', 'ㅜ': 'n', 'ㅡ': 'm',
		'ㅃ': 'Q', 'ㅉ': 'W', 'ㄸ': 'E', 'ㄲ': 'R', 'ㅆ': 'T', 'ㅒ': 'O', 'ㅖ': 'P',
	}
	if len(cases) != 33 {
		t.Fatalf("test table has %d entries, want 26+7", len(cases))
	}
	seen := map[rune]bool{}
	for in, want := range cases {
		if got := Latin(in); got != want {
			t.Errorf("Latin(%q) = %q, want %q", in, got, want)
		}
		seen[want] = true
	}
	for r := 'a'; r <= 'z'; r++ {
		if !seen[r] {
			t.Errorf("no jamo maps to %q", r)
		}
	}
	for _, r := range []rune{'a', 'Z', '1', '한', 'ㅄ', '\n', ' '} {
		if got := Latin(r); got != r {
			t.Errorf("Latin(%q) = %q, want unchanged", r, got)
		}
	}
}
