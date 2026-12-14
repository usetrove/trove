package hooks

import (
	"time"

	"github.com/usetrove/trove/internal/notify"
)

// rewindFor is how long a rewind notice stays true.
const rewindFor = 30 * time.Minute

// offerRewind is called when hook_repeat_failure's streak reaches its mark (on or in shadow): the same command failed
// the same way RepeatFailureAt times in a row. A notice only: Trove cannot choose the turn to go back to.
func (h *handler) offerRewind(key string) {
	if _, ok := h.suggestionsOn(); !ok {
		return
	}
	now := h.now()
	b := &batch{key: key}
	b.offer(notify.Suggestion{Kind: notify.KindRewind, Title: "The same command failed the same way 3 times",
		Body: "If the attempts are going in circles, /rewind takes the conversation, and the code if you choose, back to " +
			"before them, so the next try does not carry the failed ones. Trove cannot choose the point for you.",
		Action:  notify.Action{Type: notify.ActionNotice},
		UntilMS: now.Add(rewindFor).UnixMilli(),
	})
	h.commit(b, now)
}
