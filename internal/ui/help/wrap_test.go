package help

import (
	"strings"
	"testing"
	"time"

	"charm.land/lipgloss/v2"
)

// TestHelpWideShowsWholeDescriptions: on a wide terminal (two columns)
// long descriptions wrap under themselves instead of being cut, so the
// widest help shows as much as a narrow one.
func TestHelpWideShowsWholeDescriptions(t *testing.T) {
	out := plain(strings.Join(screen(t, newModel(t, nil, 160, 400)), "\n"))
	for _, want := range []string{"orchestration on/off", "Claude BG: attach the session in the slot", "ask claude again"} {
		if !strings.Contains(out, want) {
			t.Errorf("wide help lacks %q:\n%s", want, out)
		}
	}
	for _, l := range strings.Split(out, "\n") {
		if strings.HasSuffix(strings.TrimRight(l, " │"), "…") {
			t.Errorf("cut description at 160 columns: %q", l)
		}
	}
}

func TestWrap(t *testing.T) {
	for _, c := range []struct {
		s    string
		w    int
		want string // lines joined by "|"
	}{
		{"short", 10, "short"},
		{"one two three four", 9, "one two|three|four"},
		{"abcdefghij", 4, "abcd|efgh|ij"},
		{"한글 설명이 길게 이어집니다 정말로", 10, "한글|설명이|길게 이어…"},
	} {
		got := wrap(c.s, c.w)
		if strings.Join(got, "|") != c.want {
			t.Errorf("wrap(%q, %d) = %q, want %q", c.s, c.w, got, c.want)
		}
		for _, l := range got {
			if lipgloss.Width(l) > c.w {
				t.Errorf("wrap(%q, %d) line %q wider than %d", c.s, c.w, l, c.w)
			}
		}
		if len(got) > wrapLines {
			t.Errorf("wrap(%q, %d) = %d lines, cap %d", c.s, c.w, len(got), wrapLines)
		}
	}
}

// TestWrapNarrowerThanWideRune: a width narrower than one wide rune
// (w == 1) must still return, with every line at most w cells; the rune
// that cannot be drawn shows as "…".
func TestWrapNarrowerThanWideRune(t *testing.T) {
	for _, c := range []struct {
		s    string
		want string
	}{
		{"give ㅓ/ㅏ/ㅎ again", "g|i|…"},
		{"ㅓ ab", "…|a|b"},
		{"ㅓㅏ", "…|…"},
	} {
		done := make(chan []string, 1)
		go func() { done <- wrap(c.s, 1) }()
		select {
		case got := <-done:
			if strings.Join(got, "|") != c.want {
				t.Errorf("wrap(%q, 1) = %q, want %q", c.s, got, c.want)
			}
			for _, l := range got {
				if lipgloss.Width(l) > 1 {
					t.Errorf("wrap(%q, 1) line %q wider than 1", c.s, l)
				}
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("wrap(%q, 1) did not return", c.s)
		}
	}
}
