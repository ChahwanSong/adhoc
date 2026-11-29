// Package fuzzy is adhoc's in-house fuzzy matcher for the command palette
// and the sidebar filter (spec §6.9): case-insensitive subsequence matching
// scored like fzf (bonuses for the start of the text, word starts and
// consecutive runs; penalties for gaps), with Korean support:
//
//   - 초성 (initial consonant) search: a lone consonant in the query (ㄹ)
//     matches a syllable starting with it (리), so "ㄹㅍ" finds "리포트".
//     Compound consonants an IME may commit for two lone consonants (ㄿ)
//     count as both initials.
//   - Conjoining jamo in either string are composed first (NFC), so
//     decomposed text matches precomposed text.
//
// Whitespace separates query terms; every term must match (in any order).
package fuzzy

import (
	"slices"
	"sort"
	"strings"
	"unicode"
)

// Scoring. A match scores scoreMatch per rune plus its position bonus;
// a rune right after the previous match takes at least bonusConsecutive.
// A gap of g skipped runes between two matches costs gapStart+(g-1)*gapExtend,
// and runes before the first match cost leadPenalty each (capped).
const (
	scoreMatch       = 16
	bonusPrefix      = 12 // first rune of the target
	bonusBoundary    = 8  // first rune of a word ("new-|session", "src/|api")
	bonusCamel       = 6  // lower→upper ("fooBar") or script change ("api리팩터")
	bonusConsecutive = 6
	gapStart         = 3
	gapExtend        = 1
	leadPenalty      = 1
	maxLeadPenalty   = 6
)

const impossible = -1 << 30

// Result is one ranked item: its index in the input, its score and the
// matched rune positions (see Match).
type Result struct {
	Index     int
	Score     int
	Positions []int
}

// Match reports whether every whitespace-separated term of query is a
// fuzzy subsequence of target, with the total score (higher is better) and
// the matched positions: ascending, unique rune indices into NFC(target),
// which is what a caller highlighting matches should draw. An empty query
// matches everything with score 0.
func Match(query, target string) (score int, positions []int, ok bool) {
	terms := strings.Fields(expandClusters(NFC(query)))
	if len(terms) == 0 {
		return 0, nil, true
	}
	t := prepare(target)
	for _, term := range terms {
		s, pos, ok := t.match(lowerRunes(term))
		if !ok {
			return 0, nil, false
		}
		score += s
		positions = append(positions, pos...)
	}
	if len(terms) > 1 {
		slices.Sort(positions)
		positions = slices.Compact(positions)
	}
	return score, positions, true
}

// Rank matches query against every item and returns the matches ordered
// by descending score; equal scores keep the input order. An empty query
// returns every item in input order with score 0.
func Rank(query string, items []string) []Result {
	out := make([]Result, 0, len(items))
	for i, it := range items {
		if s, pos, ok := Match(query, it); ok {
			out = append(out, Result{Index: i, Score: s, Positions: pos})
		}
	}
	sort.SliceStable(out, func(a, b int) bool { return out[a].Score > out[b].Score })
	return out
}

// target is a normalized target: its runes, their lower-case forms and
// the position bonus of each rune.
type target struct {
	lower []rune
	bonus []int
}

func prepare(s string) target {
	rs := []rune(NFC(s))
	t := target{lower: make([]rune, len(rs)), bonus: make([]int, len(rs))}
	for i, r := range rs {
		t.lower[i] = unicode.ToLower(r)
		var prev rune
		if i > 0 {
			prev = rs[i-1]
		}
		t.bonus[i] = positionBonus(i, prev, r)
	}
	return t
}

// lowerRunes lower-cases rune by rune (strings.ToLower may change the rune
// count, e.g. for U+0130), matching how targets are folded.
func lowerRunes(s string) []rune {
	rs := []rune(s)
	for i, r := range rs {
		rs[i] = unicode.ToLower(r)
	}
	return rs
}

func isWordRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

func positionBonus(i int, prev, r rune) int {
	switch {
	case i == 0:
		return bonusPrefix
	case !isWordRune(r):
		return 0
	case !isWordRune(prev):
		return bonusBoundary
	case unicode.IsLower(prev) && unicode.IsUpper(r):
		return bonusCamel
	case unicode.IsLetter(prev) && unicode.IsLetter(r) && isHangulLetter(prev) != isHangulLetter(r):
		return bonusCamel
	}
	return 0
}

// eq reports whether query rune q (lower case) matches target rune r
// (lower case): equal, or q is a lone initial consonant and r a syllable
// (or conjoining initial) starting with it.
func eq(q, r rune) bool {
	return q == r || (isChoseong(q) && initialOf(r) == q)
}

// match finds the best-scoring alignment of q (one term, lower case) in t
// with a Smith-Waterman style dynamic programme in O(len(q)*len(t)): row i
// holds, for every target position j, the best score of q[:i+1] with q[i]
// matched at j. Gap costs are affine, so the best non-adjacent predecessor
// is carried along the row instead of searched for.
func (t target) match(q []rune) (int, []int, bool) {
	m, n := len(q), len(t.lower)
	if m == 0 {
		return 0, nil, true
	}
	if m > n || !t.subsequence(q) {
		return 0, nil, false
	}
	score := make([][]int, m)
	from := make([][]int, m) // predecessor column of (i, j)
	for i := range score {
		score[i] = make([]int, n)
		from[i] = make([]int, n)
	}
	for j := 0; j < n; j++ {
		score[0][j] = impossible
		if eq(q[0], t.lower[j]) {
			score[0][j] = scoreMatch + t.bonus[j] - min(j*leadPenalty, maxLeadPenalty)
		}
	}
	for i := 1; i < m; i++ {
		prev, cur := score[i-1], score[i]
		gapBest, gapFrom := impossible, -1 // best prev[k] - gap cost, k <= j-2
		for j := 0; j < n; j++ {
			if j >= 2 {
				gapBest -= gapExtend
				if c := prev[j-2] - gapStart; prev[j-2] > impossible && c > gapBest {
					gapBest, gapFrom = c, j-2
				}
			}
			cur[j] = impossible
			if j < i || !eq(q[i], t.lower[j]) {
				continue
			}
			best, bestFrom := impossible, -1
			if gapFrom >= 0 {
				best, bestFrom = gapBest+t.bonus[j], gapFrom
			}
			if j >= 1 && prev[j-1] > impossible {
				if c := prev[j-1] + max(t.bonus[j], bonusConsecutive); c >= best {
					best, bestFrom = c, j-1
				}
			}
			if bestFrom >= 0 {
				cur[j], from[i][j] = best+scoreMatch, bestFrom
			}
		}
	}
	end, best := -1, impossible
	for j, s := range score[m-1] {
		if s > best {
			end, best = j, s
		}
	}
	if end < 0 {
		return 0, nil, false
	}
	pos := make([]int, m)
	for i, j := m-1, end; i >= 0; i-- {
		pos[i] = j
		j = from[i][j]
	}
	return best, pos, true
}

// subsequence is a cheap greedy pre-check that q can match at all.
func (t target) subsequence(q []rune) bool {
	i := 0
	for _, r := range t.lower {
		if i < len(q) && eq(q[i], r) {
			i++
		}
	}
	return i == len(q)
}
