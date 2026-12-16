package hooks

import (
	"fmt"
	"time"

	"github.com/usetrove/trove/internal/notify"
)

// The press-Enter items (plan Phase 5.2, group C). Each one is found by a hook, queued with notify.Offer and shown at
// the next task break (suggest.go). They read only metadata: token counts from the transcript's usage fields, the
// status line's limit and cache figures, prompt labels, test exit codes and file sizes. What they queue is built from
// fixed words and numbers (PRINCIPLES.md rule 7), and every number in it is labelled measured or estimated (rule 6),
// or left out when it cannot be known (rule 9). Nothing here changes the session: the user presses Enter, and then
// pastes a command or lets Trove apply a `trove fix` change for the next session (rule 5).

// batch is what one hook call found: suggestions to queue and kinds to take back for this session.
type batch struct {
	key      string
	offers   []notify.Suggestion
	withdraw []string
}

func (b *batch) offer(s notify.Suggestion) {
	s.Session = b.key
	b.offers = append(b.offers, s)
}

func (b *batch) drop(kind string) { b.withdraw = append(b.withdraw, kind) }

// commit writes the batch in one update of the queue, and touches it only when there is something to do.
func (h *handler) commit(b *batch, now time.Time) {
	if len(b.offers) == 0 {
		st, err := notify.Load(h.dir)
		if err != nil {
			return
		}
		found := false
		for _, s := range st.Pending {
			if s.Session == b.key && has(b.withdraw, s.Kind) {
				found = true
			}
		}
		if !found {
			return
		}
	}
	err := notify.Update(h.dir, func(st *notify.State) error {
		for _, k := range b.withdraw {
			st.Withdraw(k, b.key)
		}
		for _, s := range b.offers {
			if _, err := st.Offer(s, now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		logf(h.dir, EventStop, "could not queue a suggestion: %v", err)
	}
}

// produceAtStop runs the items whose trigger is a finished turn. A failure in one costs only that item.
func (h *handler) produceAtStop(in Input, key string) {
	defer func() { _ = recover() }()
	st := loadSession(h.dir, key)
	defer func() { _ = st.save(h.dir, key) }()
	now := h.now()
	b := &batch{key: key}
	t, ok := lastMainRequest(in.TranscriptPath)
	h.itemCompact(b, in, key, st, t, ok, now)
	h.itemSwitch(b, key, st, t, ok)
	h.itemBackground(b, key, st)
	h.itemShrink(b, in, st)
	h.commit(b, now)
}

// kTokens writes a token count the way the dialogs show it: "128k", or the number under a thousand.
func kTokens(n int64) string {
	if n < 1000 {
		return fmt.Sprintf("%d", n)
	}
	return fmt.Sprintf("%dk", (n+500)/1000)
}
