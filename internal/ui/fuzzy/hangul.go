package fuzzy

import "strings"

// Hangul arithmetic (Unicode §3.12 "Conjoining Jamo Behavior"). A
// precomposed syllable is
//
//	0xAC00 + (L*21 + V)*28 + T
//
// with L (initial, 19), V (vowel, 21) and T (final, 28 including "none").
const (
	sBase  = 0xAC00
	lBase  = 0x1100 // conjoining choseong ᄀ
	vBase  = 0x1161 // conjoining jungseong ᅡ
	tBase  = 0x11A7 // one before the first jongseong ᆨ (T index 0 = none)
	lCount = 19
	vCount = 21
	tCount = 28
	nCount = vCount * tCount // 588
	sCount = lCount * nCount // 11172
)

// choseong lists the initial consonants in L order as Hangul Compatibility
// Jamo (U+3131..), which is what a Korean IME commits for a lone consonant.
var choseong = [lCount]rune{
	'ㄱ', 'ㄲ', 'ㄴ', 'ㄷ', 'ㄸ', 'ㄹ', 'ㅁ', 'ㅂ', 'ㅃ', 'ㅅ',
	'ㅆ', 'ㅇ', 'ㅈ', 'ㅉ', 'ㅊ', 'ㅋ', 'ㅌ', 'ㅍ', 'ㅎ',
}

// clusters splits the compound consonants an IME composes from two lone
// consonants (ㄹ then ㅍ shows as ㄿ) back into their initials, so typing
// "ㄹㅍ" finds "리포트" whichever form the IME commits.
var clusters = map[rune]string{
	'ㄳ': "ㄱㅅ", 'ㄵ': "ㄴㅈ", 'ㄶ': "ㄴㅎ", 'ㄺ': "ㄹㄱ", 'ㄻ': "ㄹㅁ", 'ㄼ': "ㄹㅂ",
	'ㄽ': "ㄹㅅ", 'ㄾ': "ㄹㅌ", 'ㄿ': "ㄹㅍ", 'ㅀ': "ㄹㅎ", 'ㅄ': "ㅂㅅ",
}

// isChoseong reports whether r is a compatibility jamo that can start a
// syllable (ㄱ ㄲ ㄴ … ㅎ).
func isChoseong(r rune) bool {
	if r < 'ㄱ' || r > 'ㅎ' {
		return false
	}
	for _, c := range choseong {
		if c == r {
			return true
		}
	}
	return false
}

// initialOf returns the initial consonant of a precomposed syllable or a
// conjoining choseong as a compatibility jamo, or 0.
func initialOf(r rune) rune {
	switch {
	case r >= sBase && r < sBase+sCount:
		return choseong[(r-sBase)/nCount]
	case r >= lBase && r < lBase+lCount:
		return choseong[r-lBase]
	}
	return 0
}

func isHangulLetter(r rune) bool {
	return (r >= sBase && r < sBase+sCount) || (r >= 0x1100 && r <= 0x11FF) || (r >= 0x3131 && r <= 0x318E)
}

// NFC returns s with conjoining Hangul jamo composed into precomposed
// syllables (L+V, L+V+T, LV+T), the only normalization adhoc's inputs
// need: macOS-style decomposed file names and some IMEs produce
// conjoining jamo, while titles are typed precomposed. Other text is
// returned unchanged. Compatibility jamo (ㄱ, ㅏ) are not conjoining and
// are never combined, as in Unicode NFC.
func NFC(s string) string {
	if !hasConjoining(s) {
		return s
	}
	rs := []rune(s)
	out := make([]rune, 0, len(rs))
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case r >= lBase && r < lBase+lCount && i+1 < len(rs) && isV(rs[i+1]):
			syl := sBase + ((r-lBase)*vCount+(rs[i+1]-vBase))*tCount
			i++
			if i+1 < len(rs) && isT(rs[i+1]) {
				syl += rs[i+1] - tBase
				i++
			}
			out = append(out, syl)
		case r >= sBase && r < sBase+sCount && (r-sBase)%tCount == 0 && i+1 < len(rs) && isT(rs[i+1]):
			out = append(out, r+rs[i+1]-tBase)
			i++
		default:
			out = append(out, r)
		}
	}
	return string(out)
}

func isV(r rune) bool { return r >= vBase && r < vBase+vCount }
func isT(r rune) bool { return r > tBase && r < tBase+tCount }

func hasConjoining(s string) bool {
	for _, r := range s {
		if r >= 0x1100 && r <= 0x11FF {
			return true
		}
	}
	return false
}

// expandClusters replaces compound consonants with their two initials.
func expandClusters(s string) string {
	if !strings.ContainsFunc(s, func(r rune) bool { _, ok := clusters[r]; return ok }) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if c, ok := clusters[r]; ok {
			b.WriteString(c)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}
