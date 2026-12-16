package optimize

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/usetrove/trove/internal/config"
)

// ResultCompactor is the result_compactor optimizer (technique C30): it makes each tool result's text smaller without
// losing information, in the gateway, for API-key traffic (the gateway refuses subscription and OAuth credentials,
// internal/gateway/auth; rule 3).
//
// Ideas from the public descriptions of several tools (technique registry C30, survey rows 28-31); no code was looked
// at (rule 13). It does three things, each only where it clearly shrinks the text:
//
//   - JSON: a result whose whole text is one JSON object or array is minified (encoding/json.Compact: whitespace
//     between tokens goes; keys, their order, strings and numbers stay byte for byte).
//   - Line numbers: a leading run of at least compactMinNumbered lines that carry consecutive line numbers (digits
//     after optional spaces, then a tab or an arrow) loses the numbers, under a one-line note naming the first and
//     last line, so every number can still be worked out.
//   - Repeated groups: a group of 2 to 8 lines that repeats 3 or more times in a row is kept once, with a note saying
//     how many more times it repeated. Single repeated lines are noise_normalizer's, which runs first.
//
// Cache safety (rule 5): the output is a pure function of the block's text. A tool result is changed the first time
// it appears, and every later request that carries the same history gets the same bytes again, so the cached prefix
// stays valid. Like every pipeline optimizer, its state is pinned per session.
type ResultCompactor struct {
	memo *spanMemo
}

// Result compaction thresholds. Placeholders until a benchmark sets them.
const (
	compactMinNumbered = 20 // numbered lines a run needs before its numbers are removed
	compactMinSaving   = 64 // bytes a change must save
	compactMaxGroup    = 8  // longest group of lines checked for repeats
	compactMinRepeats  = 3  // times a group must appear in a row
	compactMaxBytes    = 4 << 20
)

// Note texts. They start with "[Trove:" like the other notes, so measure can tell an optimizer's note from content.
const (
	lineNumbersNote = "[Trove: line numbers removed from the next %d lines; they are lines %d to %d, in order.]"
	repeatGroupNote = "[Trove: the previous %d lines repeat %d more times.]"
)

// Name implements Optimizer.
func (ResultCompactor) Name() string { return config.OptimizerResultCompactor }

// Tier implements Optimizer.
func (ResultCompactor) Tier() Tier { return TierLossless }

// Points implements Capable: request-level only, in the gateway.
func (ResultCompactor) Points() []Point { return []Point{PointRequest} }

// OverheadTokens implements Capable: nothing is added to every request. Its notes replace more than they add.
func (ResultCompactor) OverheadTokens() int { return 0 }

// Applies implements Optimizer: any request with tool-result text.
func (ResultCompactor) Applies(r *Request, _ Session) bool {
	for _, m := range r.Messages {
		for _, b := range m.Blocks {
			if len(b.Texts) > 0 {
				return true
			}
		}
	}
	return false
}

// Transform implements Optimizer.
func (c ResultCompactor) Transform(ctx context.Context, r *Request) (*Request, Report) {
	if err := r.Ensure(); err != nil {
		return r, Report{Err: err.Error()}
	}
	var edits []Edit
	for _, m := range r.Messages {
		for _, b := range m.Blocks {
			for _, sp := range b.Texts {
				if ctx.Err() != nil {
					return r, Report{Err: "time budget exceeded"}
				}
				if sp.Len() < compactMinSaving || sp.Len() > compactMaxBytes {
					continue
				}
				key := memoKey(r.Raw[sp.S:sp.E])
				if repl, known := c.memo.get(key); known {
					if repl != nil {
						edits = append(edits, Edit{Span: sp, New: repl})
					}
					continue
				}
				var repl []byte
				if s, ok := r.DecodeString(sp); ok {
					if out := CompactResult(s); out != s {
						repl = EncodeString(out)
					}
				}
				c.memo.put(key, repl)
				if repl != nil {
					edits = append(edits, Edit{Span: sp, New: repl})
				}
			}
		}
	}
	out, err := r.Apply(edits)
	if err != nil {
		return r, Report{Err: err.Error()}
	}
	return out, Report{}
}

// CompactResult returns s made smaller without losing information, or s itself when nothing applies. It is a pure
// function: the same s always gives the same result.
func CompactResult(s string) string {
	if out, ok := compactJSON(s); ok {
		return out
	}
	if out, ok := stripLineNumbers(s); ok {
		return out
	}
	if out, ok := collapseGroups(s); ok {
		return out
	}
	return s
}

func saves(in, out string) bool { return len(in)-len(out) >= compactMinSaving }

// compactJSON minifies a text that is exactly one JSON object or array.
func compactJSON(s string) (string, bool) {
	t := strings.TrimSpace(s)
	if t == "" || (t[0] != '{' && t[0] != '[') || !json.Valid([]byte(t)) {
		return "", false
	}
	var buf bytes.Buffer
	if json.Compact(&buf, []byte(t)) != nil {
		return "", false
	}
	out := buf.String()
	return out, saves(s, out)
}

// numbered splits a line into its line number and the rest, for "   12\trest" and "12→rest".
func numbered(line string) (int, string, bool) {
	i := 0
	for i < len(line) && line[i] == ' ' {
		i++
	}
	j := i
	for j < len(line) && line[j] >= '0' && line[j] <= '9' {
		j++
	}
	if j == i || j-i > 9 {
		return 0, "", false
	}
	var rest string
	switch {
	case strings.HasPrefix(line[j:], "\t"):
		rest = line[j+1:]
	case strings.HasPrefix(line[j:], "→"):
		rest = line[j+len("→"):]
	default:
		return 0, "", false
	}
	n, err := strconv.Atoi(line[i:j])
	if err != nil {
		return 0, "", false
	}
	return n, rest, true
}

// stripLineNumbers removes the numbers from a leading run of consecutively numbered lines.
func stripLineNumbers(s string) (string, bool) {
	lines := strings.Split(s, "\n")
	first, rest, ok := numbered(lines[0])
	if !ok {
		return "", false
	}
	body := []string{rest}
	for i := 1; i < len(lines); i++ {
		n, r, ok := numbered(lines[i])
		if !ok || n != first+i {
			break
		}
		body = append(body, r)
	}
	k := len(body)
	if k < compactMinNumbered {
		return "", false
	}
	out := fmt.Sprintf(lineNumbersNote, k, first, first+k-1) + "\n" + strings.Join(body, "\n")
	if k < len(lines) {
		out += "\n" + strings.Join(lines[k:], "\n")
	}
	return out, saves(s, out)
}

// collapseGroups keeps one copy of a group of 2 to compactMaxGroup lines that repeats compactMinRepeats or more
// times in a row. At each line it takes the group that covers the most lines, the shortest on a tie.
func collapseGroups(s string) (string, bool) {
	lines := strings.Split(s, "\n")
	var out []string
	changed := false
	for i := 0; i < len(lines); {
		bestK, bestR := 0, 0
		for k := 2; k <= compactMaxGroup && i+2*k <= len(lines); k++ {
			r := 1
			for i+(r+1)*k <= len(lines) && sameLines(lines[i:i+k], lines[i+r*k:i+(r+1)*k]) {
				r++
			}
			if r >= compactMinRepeats && r*k > bestR*bestK {
				bestK, bestR = k, r
			}
		}
		if bestK == 0 {
			out = append(out, lines[i])
			i++
			continue
		}
		out = append(out, lines[i:i+bestK]...)
		out = append(out, fmt.Sprintf(repeatGroupNote, bestK, bestR-1))
		i += bestK * bestR
		changed = true
	}
	if !changed {
		return "", false
	}
	res := strings.Join(out, "\n")
	return res, saves(s, res)
}

func sameLines(a, b []string) bool {
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	// A group of identical lines is a single repeated line: noise_normalizer's.
	for i := 1; i < len(a); i++ {
		if a[i] != a[0] {
			return true
		}
	}
	return false
}
