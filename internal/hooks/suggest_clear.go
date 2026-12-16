package hooks

import (
	"fmt"

	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/notify"
	"github.com/usetrove/trove/internal/store"
)

// itemClear offers /clear when a large session is resumed after its cache expired, by Claude Code's own SessionStart
// fields (the same the cold-resume guard reads). While the guard is on for the session (warn or ask), it tells the
// user at the first prompt, so this item is not offered: the user is not told twice.
func (h *handler) itemClear(in Input, key string) {
	if in.PromptCacheLikelyExpired == nil || !*in.PromptCacheLikelyExpired || in.ContextTokens == nil {
		return
	}
	tokens := *in.ContextTokens
	if tokens < h.snap.ColdResume.settings().minTokens {
		return
	}
	st := loadSession(h.dir, key)
	if s := h.snap.State(config.OptimizerHookColdResume, st.Pins[config.OptimizerHookColdResume], h.dir, h.getenv); s != stateOff && s != stateShadow {
		return
	}
	r := rebuild{tokens: tokens, ttl: coldDefaultTTL}
	if store.ValidModelID(in.Model) {
		r.model = in.Model
	}
	if v := in.EstimatedCacheWriteUSD; v != nil && *v > 0 && *v < 1e6 {
		r.usd, r.usdBy = *v, "Claude Code"
	}
	if t, ok := lastMainRequest(in.TranscriptPath); ok && t.ttl > 0 {
		r.ttl = t.ttl
	}
	h.priceRebuild(&r)
	saving := "skips rewriting about " + kTokens(tokens) + " tokens to the cache"
	if r.usd > 0 {
		saving += fmt.Sprintf(", about $%.2f", r.usd)
	}
	b := &batch{key: key}
	b.offer(notify.Suggestion{Kind: notify.KindClear, Title: "Start fresh with /clear instead of going on",
		Body: fmt.Sprintf("This session's cache has expired and its context is %s tokens (Claude Code's figures). Your next "+
			"prompt rewrites all of it to the cache, and a /compact would send all of it uncached too. /clear starts an empty "+
			"conversation instead: you lose the conversation, not your files.", kTokens(tokens)),
		Saving: notify.Saving{Text: saving, Label: "estimated"},
		Action: notify.Action{Type: notify.ActionCopyCommand, Command: "/clear"},
	})
	h.commit(b, h.now())
}
