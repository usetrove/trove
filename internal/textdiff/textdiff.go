// Package textdiff renders line-based unified diffs. It has no dependencies inside Trove, so the config fixer and
// the hook optimizers can both use it.
package textdiff

import (
	"fmt"
	"sort"
	"strings"
)

// fallbackCells bounds the LCS table (changed old lines times changed new lines). Past it, Unified lists the whole
// changed middle as removed and then added instead of aligning it.
const fallbackCells = 16_000_000

// Lines splits src into lines, each keeping its "\n".
func Lines(src []byte) []string {
	if len(src) == 0 {
		return nil
	}
	ls := strings.SplitAfter(string(src), "\n")
	if ls[len(ls)-1] == "" {
		ls = ls[:len(ls)-1]
	}
	return ls
}

// Unified renders a diff of old to updated with 3 lines of context, under the name given. Both are compared line
// by line, so a changed line ending shows up as a change. It is "" when they are equal.
func Unified(name string, old, updated []byte) string {
	d, _ := unified(name, old, updated, fallbackCells)
	return d
}

// UnifiedWithin is Unified with a smaller bound on the work: ok is false, and nothing is computed, when aligning the
// changed middle would need more than maxCells table cells. A hook with a time budget uses it.
func UnifiedWithin(name string, old, updated []byte, maxCells int) (string, bool) {
	return unified(name, old, updated, maxCells)
}

// unified renders the diff. maxCells below fallbackCells makes a large changed middle a refusal instead of a
// remove-then-add listing.
func unified(name string, old, updated []byte, maxCells int) (string, bool) {
	a, b := Lines(old), Lines(updated)
	if string(old) == string(updated) {
		return "", true
	}
	type op struct {
		kind byte // ' ', '-', '+'
		text string
	}
	pre := 0
	for pre < len(a) && pre < len(b) && a[pre] == b[pre] {
		pre++
	}
	suf := 0
	for suf < len(a)-pre && suf < len(b)-pre && a[len(a)-1-suf] == b[len(b)-1-suf] {
		suf++
	}
	ma, mb := a[pre:len(a)-suf], b[pre:len(b)-suf]
	var ops []op
	for _, l := range a[:pre] {
		ops = append(ops, op{' ', l})
	}
	// LCS over the differing middle.
	n, m := len(ma), len(mb)
	if n*m > maxCells && maxCells < fallbackCells {
		return "", false
	}
	if n*m > fallbackCells {
		for _, l := range ma {
			ops = append(ops, op{'-', l})
		}
		for _, l := range mb {
			ops = append(ops, op{'+', l})
		}
	} else {
		dp := make([][]int32, n+1)
		for i := range dp {
			dp[i] = make([]int32, m+1)
		}
		for i := n - 1; i >= 0; i-- {
			for j := m - 1; j >= 0; j-- {
				if ma[i] == mb[j] {
					dp[i][j] = dp[i+1][j+1] + 1
				} else if dp[i+1][j] >= dp[i][j+1] {
					dp[i][j] = dp[i+1][j]
				} else {
					dp[i][j] = dp[i][j+1]
				}
			}
		}
		i, j := 0, 0
		for i < n || j < m {
			switch {
			case i < n && j < m && ma[i] == mb[j]:
				ops = append(ops, op{' ', ma[i]})
				i++
				j++
			case i < n && (j >= m || dp[i+1][j] >= dp[i][j+1]):
				ops = append(ops, op{'-', ma[i]})
				i++
			default:
				ops = append(ops, op{'+', mb[j]})
				j++
			}
		}
	}
	for _, l := range a[len(a)-suf:] {
		ops = append(ops, op{' ', l})
	}

	// Group changes into hunks with 3 lines of context.
	const ctx = 3
	var changed []int
	for i, o := range ops {
		if o.kind != ' ' {
			changed = append(changed, i)
		}
	}
	sort.Ints(changed)
	var sb strings.Builder
	sb.WriteString("--- " + name + "\n+++ " + name + "\n")
	for h := 0; h < len(changed); {
		start := max(changed[h]-ctx, 0)
		end := changed[h]
		k := h
		for k+1 < len(changed) && changed[k+1]-end <= 2*ctx+1 {
			k++
			end = changed[k]
		}
		stop := min(end+ctx+1, len(ops))
		var oldStart, newStart, oldN, newN int
		for i := 0; i < start; i++ {
			if ops[i].kind != '+' {
				oldStart++
			}
			if ops[i].kind != '-' {
				newStart++
			}
		}
		var body strings.Builder
		for _, o := range ops[start:stop] {
			if o.kind != '+' {
				oldN++
			}
			if o.kind != '-' {
				newN++
			}
			t := strings.TrimRight(o.text, "\r\n")
			body.WriteString(string(o.kind) + t + "\n")
			if !strings.HasSuffix(o.text, "\n") {
				body.WriteString("\\ No newline at end of file\n")
			}
		}
		// An empty side is numbered by the line before it, as unified diff does.
		from, to := oldStart+1, newStart+1
		if oldN == 0 {
			from--
		}
		if newN == 0 {
			to--
		}
		fmt.Fprintf(&sb, "@@ -%d,%d +%d,%d @@\n", from, oldN, to, newN)
		sb.WriteString(body.String())
		h = k + 1
	}
	return sb.String(), true
}
