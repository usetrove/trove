package routine

import "testing"

// Each label gets exactly one nudge or none. The terse nudge is for questions only: never for a prompt that asks to
// change or explore code.
func TestNudgeForEachLabel(t *testing.T) {
	want := map[string]string{
		LabelConfirm:  NudgeShortThinking,
		LabelRunTests: NudgeShortThinking,
		LabelQuestion: NudgeTerse,
		LabelFix:      NudgeNone,
		LabelRefactor: NudgeNone,
		LabelExplore:  NudgeNone,
		LabelOther:    NudgeNone,
		"":            NudgeNone,
		"bogus":       NudgeNone,
	}
	for _, l := range Labels {
		if _, ok := want[l]; !ok {
			t.Errorf("label %q has no expectation: add it here", l)
		}
	}
	for l, n := range want {
		if got := NudgeFor(l); got != n {
			t.Errorf("NudgeFor(%q) = %q, want %q", l, got, n)
		}
	}
}

// From prompt to nudge, the way the hook runs it.
func TestPromptToNudge(t *testing.T) {
	cases := []struct {
		prompt, nudge string
	}{
		{"yes", NudgeShortThinking},
		{"continue", NudgeShortThinking},
		{"run the tests", NudgeShortThinking},
		{"what does the retry loop in the gateway do?", NudgeTerse},
		{"why is the cache read so low here?", NudgeTerse},
		{"explain how the holdout is drawn", NudgeTerse},
		{"can you fix the login bug?", NudgeNone},
		{"fix the failing test in store", NudgeNone},
		{"refactor the snapshot loader into two functions", NudgeNone},
		{"find where the label is written", NudgeNone},
		{"no, that's wrong", NudgeNone},
		{"add a --json flag to trove status", NudgeNone},
		{"¿qué hace esta función?", NudgeNone},
	}
	for _, c := range cases {
		if got := NudgeFor(PromptLabel(c.prompt)); got != c.nudge {
			t.Errorf("%q (label %s): nudge %q, want %q", c.prompt, PromptLabel(c.prompt), got, c.nudge)
		}
	}
}

func TestNudgeText(t *testing.T) {
	if NudgeText(NudgeNone) != "" || NudgeText("bogus") != "" {
		t.Error("no nudge must have no text")
	}
	if NudgeText(NudgeShortThinking) != ShortThinkingText || NudgeText(NudgeTerse) != TerseText {
		t.Error("texts")
	}
}
