package agent

import (
	"fmt"
	"strings"
)

// diffContext is how many unchanged lines frame each change.
const diffContext = 2

// diffMaxLines caps a preview; a whole-file rewrite would otherwise fill
// the screen with it.
const diffMaxLines = 80

// diffLCSLimit bounds the table the line matcher builds. Past it, the
// changed middle is shown as removed then added instead of matched up.
const diffLCSLimit = 4_000_000

type diffOp struct {
	kind byte // ' ', '-', '+'
	text string
	line int // in the old file for ' ' and '-', in the new one for '+'
}

// diff renders the change from a to b as numbered lines: "-   12  old",
// "+   12  new", "    13  same", with "⋯" between separate changes.
// Equal texts give "".
func diff(a, b string) string {
	if a == b {
		return ""
	}
	al, bl := splitLines(a), splitLines(b)

	// Common ends first: most edits touch a small middle.
	pre := 0
	for pre < len(al) && pre < len(bl) && al[pre] == bl[pre] {
		pre++
	}
	suf := 0
	for suf < len(al)-pre && suf < len(bl)-pre && al[len(al)-1-suf] == bl[len(bl)-1-suf] {
		suf++
	}

	var ops []diffOp
	for i := 0; i < pre; i++ {
		ops = append(ops, diffOp{' ', al[i], i + 1})
	}
	ops = append(ops, middle(al[pre:len(al)-suf], bl[pre:len(bl)-suf], pre)...)
	for i := len(al) - suf; i < len(al); i++ {
		ops = append(ops, diffOp{' ', al[i], i + 1})
	}
	return render(ops)
}

// middle matches up the changed middle by longest common subsequence.
func middle(a, b []string, offset int) []diffOp {
	var ops []diffOp
	if len(a)*len(b) > diffLCSLimit || len(a) == 0 || len(b) == 0 {
		for i, l := range a {
			ops = append(ops, diffOp{'-', l, offset + i + 1})
		}
		for j, l := range b {
			ops = append(ops, diffOp{'+', l, offset + j + 1})
		}
		return ops
	}
	n, m := len(a), len(b)
	lcs := make([][]int32, n+1)
	for i := range lcs {
		lcs[i] = make([]int32, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[i] == b[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else if lcs[i+1][j] >= lcs[i][j+1] {
				lcs[i][j] = lcs[i+1][j]
			} else {
				lcs[i][j] = lcs[i][j+1]
			}
		}
	}
	i, j := 0, 0
	for i < n || j < m {
		switch {
		case i < n && j < m && a[i] == b[j]:
			ops = append(ops, diffOp{' ', a[i], offset + i + 1})
			i++
			j++
		// Removals before additions, the way a reader expects a change.
		case i < n && (j == m || lcs[i+1][j] >= lcs[i][j+1]):
			ops = append(ops, diffOp{'-', a[i], offset + i + 1})
			i++
		default:
			ops = append(ops, diffOp{'+', b[j], offset + j + 1})
			j++
		}
	}
	return ops
}

// render keeps the changes and diffContext lines around each.
func render(ops []diffOp) string {
	keep := make([]bool, len(ops))
	for i, op := range ops {
		if op.kind == ' ' {
			continue
		}
		for k := maxInt(0, i-diffContext); k <= minInt(len(ops)-1, i+diffContext); k++ {
			keep[k] = true
		}
	}
	var lines []string
	gap := false
	for i, op := range ops {
		if !keep[i] {
			gap = len(lines) > 0
			continue
		}
		if gap {
			lines = append(lines, "      ⋯")
			gap = false
		}
		lines = append(lines, fmt.Sprintf("%c %4d  %s", op.kind, op.line, strings.ReplaceAll(op.text, "\t", "    ")))
	}
	if len(lines) > diffMaxLines {
		more := len(lines) - diffMaxLines
		lines = append(lines[:diffMaxLines], fmt.Sprintf("      … %d more lines", more))
	}
	return strings.Join(lines, "\n")
}

func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
}

// countChanges counts the added and removed lines in a rendered diff.
func countChanges(d string) (added, removed int) {
	for _, l := range strings.Split(d, "\n") {
		switch {
		case strings.HasPrefix(l, "+ "):
			added++
		case strings.HasPrefix(l, "- "):
			removed++
		}
	}
	return added, removed
}
