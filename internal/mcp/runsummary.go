package mcp

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/usetrove/trove/internal/optimize"
)

// RunSummaryName is the technique registry's name for trove_run's summary of big output (C16).
const RunSummaryName = "trove_run_summary"

// Summary limits for trove_run (technique C16). An output over summaryMinBytes is not returned, even condensed:
// trove_run stores it whole and returns a summary built by rules, with no model call (the idea from context-mode's
// public description, survey row 27; its code is Elastic License v2 and was not read). The agent fetches the rest
// with trove_fetch_full, whole or by line range.
const (
	// summaryMinBytes is N: the output size from which trove_run summarizes. It is maxInlineBytes, the most it ever
	// returned inline before, so smaller output is returned as it was.
	summaryMinBytes = maxInlineBytes
	// summaryTailLines is how many last lines the summary shows: runners print their result there.
	summaryTailLines = 15
	// summaryErrorLines bounds the first error's block (context and stack trace).
	summaryErrorLines = 40
	// summaryLineBytes clips each line the summary shows.
	summaryLineBytes = 300
)

var (
	// warnLine marks a line that reports a warning.
	warnLine = regexp.MustCompile(`(?i)\bwarn(?:ing)?s?\b`)
	// Per-test result lines of runners that print one line per test.
	goPass    = regexp.MustCompile(`^\s*--- PASS: `)
	goFail    = regexp.MustCompile(`^\s*--- FAIL: `)
	goSkip    = regexp.MustCompile(`^\s*--- SKIP: `)
	cargoPass = regexp.MustCompile(`^test \S+ \.\.\. ok$`)
	cargoFail = regexp.MustCompile(`^test \S+ \.\.\. FAILED$`)
	cargoSkip = regexp.MustCompile(`^test \S+ \.\.\. ignored$`)
	// runnerSummary is a result line runners print at the end (pytest, jest, vitest, cargo, mocha, rspec): quoted
	// as it is, the last one found.
	runnerSummary = regexp.MustCompile(`(?i)^\s*(?:=+ .*\b\d+ (?:passed|failed|errors?)\b.* =+|Tests?:\s+.*\d+ (?:passed|failed|total)|test result: |\d+ (?:passing|examples?, \d+ failures?)\b)`)
)

// runSummary is the body trove_run returns for an output of summaryMinBytes or more, stored under id: what was
// stored, counts (all counted from the output itself), the first error with its context and trace, and the last
// lines. It is a pure function of the text and the id.
func runSummary(text, id string) string {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	var b strings.Builder
	fmt.Fprintf(&b, "[Trove: the output was %d lines, %d bytes, so it was stored and summarized; trove_fetch_full output_id=%s returns all of it, or a line range with start and end]\n",
		len(lines), len(text), id)

	fails, warns := 0, 0
	var pass, fail, skip int
	summary := ""
	for _, l := range lines {
		switch {
		case optimize.IsFailureLine(l):
			fails++
		case warnLine.MatchString(l):
			warns++
		}
		switch {
		case goPass.MatchString(l), cargoPass.MatchString(l):
			pass++
		case goFail.MatchString(l), cargoFail.MatchString(l):
			fail++
		case goSkip.MatchString(l), cargoSkip.MatchString(l):
			skip++
		}
		if len(l) <= summaryLineBytes && runnerSummary.MatchString(l) {
			summary = strings.TrimSpace(l)
		}
	}
	fmt.Fprintf(&b, "counts: %d lines report a failure, %d a warning", fails, warns)
	if pass+fail+skip > 0 {
		fmt.Fprintf(&b, "; tests: %d passed, %d failed, %d skipped", pass, fail, skip)
	}
	b.WriteString("\n")
	if summary != "" {
		fmt.Fprintf(&b, "runner summary: %s\n", clipRunLine(summary))
	}

	tailFrom := max(0, len(lines)-summaryTailLines)
	if from, at, to, ok := optimize.FirstFailure(lines); ok && at < tailFrom {
		to = min(to, from+summaryErrorLines, tailFrom)
		fmt.Fprintf(&b, "first error (line %d):\n", at+1)
		for _, l := range lines[from:to] {
			b.WriteString(clipRunLine(l) + "\n")
		}
	} else if ok {
		fmt.Fprintf(&b, "first error (line %d): in the last lines below\n", at+1)
	} else {
		b.WriteString("first error: none found\n")
	}
	fmt.Fprintf(&b, "last %d lines:\n", len(lines)-tailFrom)
	for _, l := range lines[tailFrom:] {
		b.WriteString(clipRunLine(l) + "\n")
	}
	return b.String()
}

// clipRunLine shortens a line to summaryLineBytes on a rune boundary, saying how much was cut.
func clipRunLine(l string) string {
	l = strings.TrimRight(l, "\r")
	if len(l) <= summaryLineBytes {
		return l
	}
	cut := summaryLineBytes
	for cut > 0 && !utf8.RuneStart(l[cut]) {
		cut--
	}
	return fmt.Sprintf("%s[… %d bytes]", l[:cut], len(l)-cut)
}
