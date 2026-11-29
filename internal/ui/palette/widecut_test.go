package palette

import (
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
)

// TestWideTitleCutKeepsColumns: a Korean title cut before a double-width
// rune (one cell short) still lines its subtitle up with the others, at
// every width.
func TestWideTitleCutKeepsColumns(t *testing.T) {
	for w := 80; w <= 83; w++ {
		rec := &recorder{}
		s := sampleSnapshot()
		s.Sessions[1].Name = "아주아주긴세션이름입니다-정말로아주아주긴세션이름입니다-끝"
		m := testModel(t, Items(s, rec.env()), w, 24)
		out, _ := m.render()
		lines := checkBox(t, out, w, 24)
		col := func(sub string) int {
			l := plain(lineWith(t, lines, sub))
			return lipgloss.Width(l[:strings.Index(l, sub)])
		}
		if a, b := col("~/src/api · working"), col("~/ops · needs input"); a != b {
			t.Errorf("width %d: subtitle columns %d (short title) and %d (wide title) differ:\n%s", w, a, b, plain(out))
		}
	}
}
