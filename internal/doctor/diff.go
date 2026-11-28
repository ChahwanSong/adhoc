package doctor

import (
	"fmt"
	"strings"
)

// maxDiffCells bounds the LCS table; larger inputs are shown as a full
// replacement (a .wslconfig is a few dozen lines).
const maxDiffCells = 4_000_000

// diffContext is the number of unchanged lines shown around a change.
const diffContext = 3

// UnifiedDiff renders the line difference between a and b in unified diff
// format with 3 lines of context, labelled oldName and newName. It returns
// "" when the texts are equal. CRLF is shown as LF.
func UnifiedDiff(oldName, newName, a, b string) string {
	x, y := splitDisplayLines(a), splitDisplayLines(b)
	ops := diffOps(x, y)
	var out strings.Builder
	for i := 0; i < len(ops); {
		if ops[i].kind == ' ' {
			i++
			continue
		}
		start := max(0, i-diffContext)
		end := hunkEnd(ops, i)
		oldN, newN := 0, 0
		for _, op := range ops[start:end] {
			if op.kind != '+' {
				oldN++
			}
			if op.kind != '-' {
				newN++
			}
		}
		if out.Len() == 0 {
			fmt.Fprintf(&out, "--- %s\n+++ %s\n", oldName, newName)
		}
		fmt.Fprintf(&out, "@@ -%s +%s @@\n", hunkRange(ops[start].oldLine, oldN), hunkRange(ops[start].newLine, newN))
		for _, op := range ops[start:end] {
			out.WriteByte(op.kind)
			out.WriteString(op.text)
			out.WriteByte('\n')
		}
		i = end
	}
	return out.String()
}

// hunkEnd returns the end (exclusive) of the hunk whose first change is at
// i: changes separated by at most 2*diffContext unchanged lines share a
// hunk, which ends diffContext lines after its last change.
func hunkEnd(ops []diffOp, i int) int {
	end := i
	for end < len(ops) {
		if ops[end].kind != ' ' {
			end++
			continue
		}
		run := end
		for run < len(ops) && ops[run].kind == ' ' {
			run++
		}
		if run == len(ops) || run-end > 2*diffContext {
			return min(len(ops), end+diffContext)
		}
		end = run
	}
	return end
}

func hunkRange(start, n int) string {
	switch n {
	case 0:
		return fmt.Sprintf("%d,0", start)
	case 1:
		return fmt.Sprint(start + 1)
	default:
		return fmt.Sprintf("%d,%d", start+1, n)
	}
}

type diffOp struct {
	kind             byte // ' ', '-' or '+'
	text             string
	oldLine, newLine int // 0-based positions in a and b where the op applies
}

func splitDisplayLines(s string) []string {
	s = strings.TrimSuffix(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// diffOps computes a shortest edit script from an LCS table.
func diffOps(x, y []string) []diffOp {
	n, m := len(x), len(y)
	if (n+1)*(m+1) > maxDiffCells {
		ops := make([]diffOp, 0, n+m)
		for i, l := range x {
			ops = append(ops, diffOp{'-', l, i, 0})
		}
		for j, l := range y {
			ops = append(ops, diffOp{'+', l, n, j})
		}
		return ops
	}
	lcs := make([][]int, n+1)
	for i := range lcs {
		lcs[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if x[i] == y[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	var ops []diffOp
	i, j := 0, 0
	for i < n || j < m {
		switch {
		case i < n && j < m && x[i] == y[j]:
			ops = append(ops, diffOp{' ', x[i], i, j})
			i++
			j++
		case i < n && (j == m || lcs[i+1][j] >= lcs[i][j+1]):
			ops = append(ops, diffOp{'-', x[i], i, j})
			i++
		default:
			ops = append(ops, diffOp{'+', y[j], i, j})
			j++
		}
	}
	return ops
}
