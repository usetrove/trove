package routine

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// The prompt labels. They are fixed words: a label is the only thing derived from a prompt's text that may be kept
// (PRINCIPLES.md rule 7), so it can never carry any of the text.
const (
	LabelConfirm  = "confirm"   // a confirmation or continuation: "yes", "go on", "commit and push"
	LabelRunTests = "run_tests" // run the tests, the build, the linter or another check
	LabelQuestion = "question"  // a question or a request for an explanation
	LabelFix      = "fix"       // fix a bug or a failure, or a correction of the previous reply
	LabelRefactor = "refactor"  // restructure code without changing what it does
	LabelExplore  = "explore"   // find, read or map code
	LabelOther    = "other"     // anything else, and anything not in English
)

// Labels lists every label, for tests and for code that keys numbers by label.
var Labels = []string{LabelConfirm, LabelRunTests, LabelQuestion, LabelFix, LabelRefactor, LabelExplore, LabelOther}

// labelScanBytes caps how much of a prompt the keyword rules read. The opening words decide the label; the cap keeps
// a 10 KB prompt well under a millisecond.
const labelScanBytes = 2048

// PromptLabel labels one prompt with one of Labels. It is a pure, deterministic function of the text with no model
// call, like Classify, whose rules it reuses: a prompt Classify calls routine is confirm or run_tests, and one it
// reads as a correction is fix. Only English is labelled; anything else is other.
//
// Code-writing labels win over question, so "can you fix the login bug?" is fix, never question: a nudge meant for
// questions must not land on a request to change code.
func PromptLabel(prompt string) string {
	if !utf8.ValidString(prompt) {
		return LabelOther
	}
	// Only the opening labelScanBytes are read, by Classify too: a confirmation is short, and a correction shows in
	// its first words. This keeps the label under its 1 ms budget on a long prompt.
	head := clip(strings.TrimSpace(prompt), labelScanBytes)
	c := Classify(head)
	if c.Routine {
		if hasAny(strings.Fields(normalise(head)), checkWords) {
			return LabelRunTests
		}
		return LabelConfirm
	}
	if c.Correction {
		return LabelFix
	}
	text := head
	words := labelWords(text)
	if len(words) == 0 || !looksEnglish(text, words) {
		return LabelOther
	}
	lead := skipLead(words)
	if len(lead) > 0 {
		switch {
		case fixVerbs[lead[0]]:
			return LabelFix
		case refactorVerbs[lead[0]] || lead[0] == "clean" && len(lead) > 1 && lead[1] == "up":
			return LabelRefactor
		case exploreVerbs[lead[0]] || lead[0] == "look" && len(lead) > 1 && (lead[1] == "at" || lead[1] == "into" || lead[1] == "for"):
			return LabelExplore
		case questionStarts[lead[0]]:
			return LabelQuestion
		}
	}
	question := strings.HasSuffix(strings.TrimRight(text, " \t\r\n.!"), "?") || len(words) > 0 && questionStarts[words[0]]
	if !question && hasAny(words, failureWords) {
		return LabelFix
	}
	if question {
		return LabelQuestion
	}
	return LabelOther
}

// clip cuts s to at most n bytes without cutting a rune in half.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// labelWords lower-cases the text and splits it into words of ASCII letters, apostrophes and hyphens; everything
// else separates words.
func labelWords(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return (r < 'a' || r > 'z') && r != '\'' && r != '-'
	})
}

// looksEnglish is a cheap test: most letters are ASCII, and at least one word is a common English word. It errs
// towards other, which no technique acts on.
func looksEnglish(text string, words []string) bool {
	var ascii, other int
	for _, r := range text {
		if !unicode.IsLetter(r) {
			continue
		}
		if r < unicode.MaxASCII {
			ascii++
		} else {
			other++
		}
	}
	if ascii == 0 || other*10 > ascii {
		return false
	}
	for _, w := range words {
		if englishWords[w] || fixVerbs[w] || refactorVerbs[w] || exploreVerbs[w] || questionStarts[w] {
			return true
		}
	}
	return false
}

// skipLead drops the polite and framing words a request often opens with, so "please can you fix..." and "ok now
// refactor..." are read by their verb.
func skipLead(words []string) []string {
	for len(words) > 0 {
		switch {
		case leadWords[words[0]]:
			words = words[1:]
		case len(words) > 1 && leadPairs[words[0]+" "+words[1]]:
			words = words[2:]
		default:
			return words
		}
	}
	return words
}

func hasAny(words []string, set map[string]bool) bool {
	for _, w := range words {
		if set[w] {
			return true
		}
	}
	return false
}

func set(words ...string) map[string]bool {
	m := make(map[string]bool, len(words))
	for _, w := range words {
		m[w] = true
	}
	return m
}

var (
	// checkWords mark a routine prompt that runs something: the tests, the build, the linter, a check.
	checkWords = set("run", "rerun", "re-run", "test", "tests", "suite", "build", "rebuild", "compile", "lint",
		"linter", "linters", "format", "formatter", "typecheck", "type", "check", "checks", "verify")
	leadWords = set("please", "pls", "plz", "ok", "okay", "so", "now", "then", "and", "also", "next", "first",
		"hey", "hi", "great", "thanks", "alright", "kindly", "just")
	leadPairs = set("can you", "could you", "would you", "will you", "let's", "lets", "let us", "i want",
		"i need", "you should", "go ahead", "help me", "try to", "we should", "we need", "need to", "want to",
		"you to", "and then", "ahead and", "me to")
	fixVerbs      = set("fix", "debug", "repair", "resolve", "patch", "troubleshoot", "diagnose", "unbreak")
	refactorVerbs = set("refactor", "rename", "restructure", "reorganize", "reorganise", "simplify", "extract",
		"inline", "tidy", "dedupe", "deduplicate", "modernize", "modernise", "decouple", "consolidate")
	exploreVerbs = set("explore", "find", "search", "locate", "grep", "list", "show", "investigate", "map",
		"survey", "trace", "scan", "read", "browse", "inspect", "skim", "audit")
	questionStarts = set("how", "why", "what", "explain", "where", "when", "which", "who", "describe",
		"is", "are", "does", "should", "would", "could", "can", "whats", "what's", "hows", "how's")
	failureWords = set("bug", "bugs", "error", "errors", "fails", "failing", "failed", "failure", "failures",
		"broken", "crash", "crashes", "crashing", "panic", "panics", "exception", "regression", "flaky")
	// englishWords is a short list of very common English words; one of them is enough to call a prompt English.
	englishWords = set("the", "a", "an", "and", "or", "to", "of", "in", "on", "for", "with", "is", "are", "it",
		"this", "that", "these", "be", "not", "no", "yes", "can", "you", "we", "i", "my", "our", "from", "by",
		"at", "as", "if", "so", "but", "all", "add", "make", "use", "write", "update", "change", "remove",
		"delete", "create", "implement", "test", "tests", "file", "files", "code", "function", "please", "run")
)

// LengthBucket is the size class of a prompt of n bytes: a fixed word, so the size can be kept without the text.
func LengthBucket(n int) string {
	switch {
	case n < MaxBytes:
		return "tiny" // short enough to be routine
	case n < 4*MaxBytes:
		return "short"
	case n < 16*MaxBytes:
		return "medium"
	case n < 64*MaxBytes:
		return "long"
	}
	return "huge"
}
