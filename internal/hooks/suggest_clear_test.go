package hooks

import (
	"testing"

	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/notify"
)

func (r *suggestRig) resume(tokens int64) {
	r.t.Helper()
	r.hook(EventReset, map[string]any{"hook_event_name": "SessionStart", "source": "resume", "model": "claude-sonnet-5-5",
		"prompt_cache_likely_expired": true, "context_tokens": tokens, "estimated_cache_write_usd": 1.25})
}

func TestClearInsteadOnAColdLargeResume(t *testing.T) {
	r := newSuggestRig(t, true, false, "")
	r.snapshot(Snapshot{States: map[string]string{config.OptimizerHookColdResume: "off"}})
	r.resume(100_000)
	if _, ok := r.pending(notify.KindClear); ok {
		t.Fatal("offered for a context under the guard's size")
	}
	r.resume(200_000)
	s, ok := r.pending(notify.KindClear)
	if !ok || s.Action.Command != "/clear" || s.Saving.Text != "skips rewriting about 200k tokens to the cache, about $1.25" || s.Saving.Label != "estimated" {
		t.Fatalf("%+v %v", s, ok)
	}
	// The first prompt rebuilds the cache: the suggestion is over.
	r.hook(EventPromptSubmit, map[string]any{"hook_event_name": "UserPromptSubmit", "prompt": "go on"})
	if _, ok := r.pending(notify.KindClear); ok {
		t.Error("still queued after a prompt")
	}

	// With the cold-resume guard on, the guard tells the user at the first prompt: not twice.
	g := newSuggestRig(t, true, false, "")
	g.snapshot(Snapshot{States: map[string]string{config.OptimizerHookColdResume: "on"}})
	g.resume(200_000)
	if _, ok := g.pending(notify.KindClear); ok {
		t.Error("offered beside the guard")
	}
}
