package routine

// Per-prompt nudges (plan Phase 4, group B): one short text added beside a prompt, after the cached prefix, chosen
// only from the prompt's label. This is the pure part: which nudge a label gets and its text. The hooks adapter
// decides the state (off, shadow, on, held out) and sends it.
//
// The labels a nudge acts on are fixed here, not in config: a trigger may narrow them ([triggers]), never widen
// them, so no setting can put the terse-reply nudge on a request to change code.

// The nudges.
const (
	// NudgeNone: the label gets no nudge.
	NudgeNone = ""
	// NudgeShortThinking asks for less deliberation (hook_routine_steer, technique B24).
	NudgeShortThinking = "short_thinking"
	// NudgeTerse asks for a short reply (hook_terse_reply, technique C21).
	NudgeTerse = "terse"
)

// ShortThinkingText is the phrase the adaptive-thinking page gives for per-message steering towards less thinking
// (platform.claude.com/docs/en/build-with-claude/adaptive-thinking, "Steering thinking", read 2026-11-24).
const ShortThinkingText = "Answer directly without deliberating."

// TerseText asks for a short reply to a question. Trove's own words, written from the public descriptions of terse
// reply rules (tool survey rows 36 and 37); no other tool's text is used. It asks for brevity only: it never tells
// the agent to skip a check, a file or a step.
const TerseText = "Keep this reply short: answer the question directly, in a few sentences. Skip any preamble, restating the question and a closing summary."

// nudgeLabels maps each label to its nudge. A label not listed (fix, refactor, explore, other) gets none.
var nudgeLabels = map[string]string{
	LabelConfirm:  NudgeShortThinking,
	LabelRunTests: NudgeShortThinking,
	LabelQuestion: NudgeTerse,
}

// NudgeFor is the nudge a prompt with this label gets, NudgeNone for most.
func NudgeFor(label string) string { return nudgeLabels[label] }

// NudgeText is the text of a nudge, "" for NudgeNone.
func NudgeText(nudge string) string {
	switch nudge {
	case NudgeShortThinking:
		return ShortThinkingText
	case NudgeTerse:
		return TerseText
	}
	return ""
}
