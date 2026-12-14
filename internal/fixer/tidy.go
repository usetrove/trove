package fixer

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// context_tidy (technique C27, plan Phase 5.2 item 6): a shorter CLAUDE.md or AGENTS.md written by rules, with no
// model call and no new text. Three rules, all deletions:
//
//   - a repeated instruction: a line that says what an earlier line of the same file already says (the same
//     letters and digits, at least tidyMinLine of them), outside code blocks and tables, is removed and the first
//     kept;
//   - an empty section: a heading with nothing under it (after the rule above) is removed;
//   - a run of blank lines outside code blocks is cut to one.
//
// A repeated line under a different heading can mean something there, so removing it changes what the agent is told:
// a behavioural (T2) suggestion, applied by id, never with --all, and offered at a task break only when the user
// presses Enter. `trove undo` restores the file byte for byte. Idea from the public descriptions in survey rows 38
// (caveman-compress), 16 (lean CLAUDE.md) and 15; nothing of theirs is used.

const (
	// tidyMinLine is the shortest comparable text a repeated line must have, so "- Go" or "---" never counts.
	tidyMinLine = 20
	// tidyMinTokens is the least a tidy must remove to be offered (estimated).
	tidyMinTokens = 25
)

// TidyThresholdTokens is the size over which a task break offers the tidy (estimated, about 4 bytes per token).
const TidyThresholdTokens = 2000

// tidyPlan is what the rules remove from one file.
type tidyPlan struct {
	drop                     []bool
	repeats, empties, blanks int
	evidence                 []string
}

// planTidy applies the three rules to ls.
func planTidy(ls []string) tidyPlan {
	p := tidyPlan{drop: make([]bool, len(ls))}
	inCode := make([]bool, len(ls))
	fence := ""
	for i, l := range ls {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
			mark := t[:3]
			switch fence {
			case "":
				fence = mark
			case mark:
				fence = ""
			}
			inCode[i] = true
			continue
		}
		inCode[i] = fence != ""
	}
	// Rule 1: repeated instructions.
	first := map[string]int{}
	for i, l := range ls {
		raw := strings.TrimRight(l, "\r\n")
		t := strings.TrimSpace(raw)
		if inCode[i] || t == "" || strings.HasPrefix(t, "|") || headingRe.MatchString(raw) {
			continue
		}
		n := normLine(raw)
		if len(n) < tidyMinLine {
			continue
		}
		if j, ok := first[n]; ok {
			p.drop[i] = true
			p.repeats++
			p.evidence = append(p.evidence, fmt.Sprintf("line %d repeats line %d: %s", i+1, j+1, clip(t, 80)))
			continue
		}
		first[n] = i
	}
	// Rule 2: empty sections, innermost first so a parent left with only empty children is empty too.
	secs := sections(ls)
	for k := len(secs) - 1; k >= 0; k-- {
		s := secs[k]
		empty := true
		for i := s.start + 1; i < s.end; i++ {
			if !p.drop[i] && strings.TrimSpace(ls[i]) != "" {
				empty = false
				break
			}
		}
		if empty && !p.drop[s.start] {
			p.drop[s.start] = true
			p.empties++
			p.evidence = append(p.evidence, fmt.Sprintf("line %d is a heading with nothing under it: %s", s.start+1, clip(strings.TrimSpace(ls[s.start]), 80)))
		}
	}
	// Rule 3: runs of blank lines, counted over what is kept.
	prevBlank := false
	for i, l := range ls {
		if p.drop[i] {
			continue
		}
		blank := !inCode[i] && strings.TrimSpace(l) == ""
		if blank && prevBlank {
			p.drop[i] = true
			p.blanks++
		}
		prevBlank = blank
	}
	return p
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func detectContextTidy(ctx context.Context, e *Env) ([]*Fix, error) {
	var out []*Fix
	for _, path := range contextCandidates(e) {
		b, err := os.ReadFile(path) //nolint:gosec // a context file in the project
		if err != nil || len(b) == 0 || len(b) > maxDocBytes {
			continue
		}
		ls := Lines(b)
		p := planTidy(ls)
		if p.repeats+p.empties == 0 {
			continue // blank lines alone are not worth a change
		}
		var drop []LineRange
		for i, d := range p.drop {
			if d {
				drop = append(drop, LineRange{i, i + 1})
			}
		}
		upd := DeleteLines(b, drop)
		per := estTokens(len(b)) - estTokens(len(upd))
		if per < tidyMinTokens {
			continue
		}
		name := filepath.Base(path)
		agent := "claude_code"
		if strings.EqualFold(name, "AGENTS.md") {
			agent = "codex"
		}
		f := &Fix{
			ID: fixID(ContextTidy, path), Kind: ContextTidy, Agent: agent, Path: path, Suggestion: true,
			Title: fmt.Sprintf("Tidy %s: remove %d repeated line(s), %d empty section(s) and %d extra blank line(s), about %d tokens",
				name, p.repeats, p.empties, p.blanks, per),
			Why: fmt.Sprintf("%s is about %d tokens and is sent with every request. Some lines say again what an earlier line already says, "+
				"and some headings have nothing under them. A repeated line under another heading can still mean something there, so this "+
				"changes what the agent is told: a behavioural (T2) change you apply by id, never with --all.", name, estTokens(len(b))),
			Evidence: p.evidence,
			Notes: []string{
				"Written by rules, with no model call: Trove only deletes lines and writes no new text. The first copy of each repeated line stays.",
				"`trove undo <id>` restores the file byte for byte. Token counts are estimates (about 4 bytes per token).",
			},
			old: b, updated: upd,
		}
		schema := e.schemaTokens(ctx)
		schema.setResent(f, per, "estimated", "the removed lines")
		f.TokensPerSession, f.USDPerSession = schema.priceTokens(e, per)
		out = append(out, f)
	}
	return out, nil
}
