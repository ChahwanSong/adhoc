// Package keys maps Hangul 2-beolsik jamo to the QWERTY Latin keys they share
// a physical key with, so single-key sidebar commands work while the Korean
// IME is in Hangul mode (spec §6.8).
package keys

var jamo = map[rune]rune{
	'ㅂ': 'q', 'ㅈ': 'w', 'ㄷ': 'e', 'ㄱ': 'r', 'ㅅ': 't',
	'ㅛ': 'y', 'ㅕ': 'u', 'ㅑ': 'i', 'ㅐ': 'o', 'ㅔ': 'p',
	'ㅁ': 'a', 'ㄴ': 's', 'ㅇ': 'd', 'ㄹ': 'f', 'ㅎ': 'g',
	'ㅗ': 'h', 'ㅓ': 'j', 'ㅏ': 'k', 'ㅣ': 'l',
	'ㅋ': 'z', 'ㅌ': 'x', 'ㅊ': 'c', 'ㅍ': 'v', 'ㅠ': 'b',
	'ㅜ': 'n', 'ㅡ': 'm',
	// Shifted keys that produce a distinct jamo.
	'ㅃ': 'Q', 'ㅉ': 'W', 'ㄸ': 'E', 'ㄲ': 'R', 'ㅆ': 'T',
	'ㅒ': 'O', 'ㅖ': 'P',
}

// Latin returns the Latin key for a 2-beolsik jamo (ㅂ->q ... ㅡ->m,
// shifted ㅃ->Q ㅉ->W ㄸ->E ㄲ->R ㅆ->T ㅒ->O ㅖ->P); any other rune is
// returned unchanged. Jamo are Hangul Compatibility Jamo (U+3131..U+318E),
// which is what an IME delivers for a single uncomposed key press.
func Latin(r rune) rune {
	if l, ok := jamo[r]; ok {
		return l
	}
	return r
}
