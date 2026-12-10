package hooks

import "github.com/usetrove/trove/internal/routine"

// knownLabel and knownBucket are the only words a label line may hold; the journal reader drops any other line.
var (
	knownLabel  = setOf(routine.Labels...)
	knownBucket = setOf("tiny", "short", "medium", "long", "huge")
)

func setOf(words ...string) map[string]bool {
	m := make(map[string]bool, len(words))
	for _, w := range words {
		m[w] = true
	}
	return m
}

// notePromptLabel records the prompt's label and length bucket in the session journal. The prompt is read in memory
// only; the two fixed words are all that is written (PRINCIPLES.md rule 7). Agents whose input carries no prompt
// text record nothing.
func (h *handler) notePromptLabel(in Input, key string) error {
	if in.PromptText == "" {
		return nil
	}
	st := loadSession(h.dir, key)
	st.do(op{T: "label", L: routine.PromptLabel(in.PromptText) + " " + routine.LengthBucket(len(in.PromptText))})
	return st.save(h.dir, key)
}
