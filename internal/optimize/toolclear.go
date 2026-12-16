package optimize

import (
	"context"
	"fmt"
)

// OptimizerToolClear is the name of the optimizer that clears old tool results with context editing (technique C33).
const OptimizerToolClear = "tool_clear"

// Context editing's tool-result clearing (platform.claude.com/docs/en/build-with-claude/context-editing, read
// 2026-12-13; the first 40% of the page verbatim, the rest in summary form). Verbatim: "The clear_tool_uses_20250919
// strategy clears tool results when conversation context grows beyond your configured threshold." "When activated,
// the API automatically clears the oldest tool results in chronological order. The API replaces each cleared result
// with placeholder text indicating to Claude that it was removed." "By default, only tool results are cleared."
// Parameters, from the page's example: trigger {"type":"input_tokens"}, keep {"type":"tool_uses"}, clear_at_least
// {"type":"input_tokens"}, exclude_tools. On caching, verbatim: it "Invalidates cached prompt prefixes when content
// is cleared. To account for this, clear enough tokens to make the cache invalidation worthwhile. Use the
// clear_at_least parameter to ensure a minimum number of tokens is cleared each time. You'll incur cache write costs
// each time content is cleared". "Context editing is applied server-side ... Your client application maintains the
// full, unmodified conversation history." The beta is ContextManagementBeta, the same as clear_thinking's.
//
// Not stated verbatim, so not relied on: the defaults, whether clear_thinking must come first when both are used, the
// response's applied_edits, and how the cleared set changes from one request to the next.
//
// Placeholders, not set by a benchmark: a large trigger and a large clear_at_least, because every clear rewrites the
// cache after the first cleared result.
const (
	ToolClearTrigger      = 150_000 // input tokens
	ToolClearKeep         = 5       // most recent tool uses kept
	ToolClearAtLeast      = 50_000  // input tokens a clear must remove
	toolClearStrategyType = "clear_tool_uses_20250919"
)

// ToolClear adds the clear_tool_uses_20250919 strategy to requests of sessions past ToolClearTrigger. It is shadow
// only (pin.go turns "on" into "shadow"): it records, per request, what the clearing would save and what it would
// cost in cache rewrites (ClearEstimate), and the measure package weighs the totals (measure.ContextClearShadow).
//
// The estimate assumes the server works out the cleared set afresh on each request from the history it is sent:
// the oldest tool results, outside the last ToolClearKeep, until at least ToolClearAtLeast tokens and enough to bring
// the request under the trigger are removed. That is the cautious reading: the cleared set then grows with the
// history, and each time it grows the cache after the first newly cleared result is written again. A server that
// clears in larger steps would rewrite less often, so the estimate is at worst too pessimistic.
//
// It never acts on a request that already has a context_management field (one the agent set, or thinking_clear's):
// merging two edit lists needs the order rule the page states only in a part not read verbatim.
//
// It is a pure function of the request: the same history gives the same bytes and the same estimate (rule 5).
type ToolClear struct{}

// Name implements Optimizer.
func (ToolClear) Name() string { return OptimizerToolClear }

// Tier implements Optimizer: the model no longer sees old tool results.
func (ToolClear) Tier() Tier { return TierBehavior }

// Points implements Capable.
func (ToolClear) Points() []Point { return []Point{PointRequest} }

// OverheadTokens implements Capable: a request parameter, not text the model reads. The placeholders the server puts
// in place of cleared results are inside what they replace.
func (ToolClear) OverheadTokens() int { return 0 }

// Caveat implements Caveater.
func (ToolClear) Caveat() string {
	return "API-key gateway traffic only; shadow only: estimates what clearing old tool results past a large trigger would save against the cache it would rewrite"
}

// Applies implements Optimizer.
func (ToolClear) Applies(r *Request, s Session) bool {
	return r.ContextManagement.Len() == 0 && !r.RootEmpty && int64(float64(len(r.Raw))/s.bytesPerToken()) >= ToolClearTrigger
}

// Transform implements Optimizer.
func (t ToolClear) Transform(ctx context.Context, r *Request) (*Request, Report) {
	return t.TransformSession(ctx, r, Session{})
}

// ToolClearField is the context_management field the optimizer adds.
func ToolClearField() string {
	return fmt.Sprintf(`,"context_management":{"edits":[{"type":%q,"trigger":{"type":"input_tokens","value":%d},"keep":{"type":"tool_uses","value":%d},"clear_at_least":{"type":"input_tokens","value":%d}}]}`,
		toolClearStrategyType, ToolClearTrigger, ToolClearKeep, ToolClearAtLeast)
}

// TransformSession implements SessionTransformer: the session's bytes-per-token ratio scales the estimate only.
func (t ToolClear) TransformSession(_ context.Context, r *Request, s Session) (*Request, Report) {
	if err := r.Ensure(); err != nil {
		return r, Report{Err: err.Error()}
	}
	if !t.Applies(r, s) {
		return r, Report{}
	}
	est := toolClearEstimate(r, s.bytesPerToken())
	if est.ClearedToolUses == 0 {
		return r, Report{}
	}
	out, err := r.Apply([]Edit{{Span: Span{r.RootClose, r.RootClose}, New: []byte(ToolClearField())}})
	if err != nil {
		return r, Report{Err: err.Error()}
	}
	return out, Report{Name: OptimizerToolClear, Clear: &est, Betas: []string{ContextManagementBeta}}
}

// clearedPrefix is how many of the oldest candidate results the assumed server clears for a request of input
// tokens, and the tokens they hold. Nothing is cleared under the trigger, or when the candidates cannot reach the
// amount needed.
func clearedPrefix(sizes []int64, input int64) (int, int64) {
	if input < ToolClearTrigger {
		return 0, 0
	}
	need := max(int64(ToolClearAtLeast), input-ToolClearTrigger+1)
	var sum int64
	for i, n := range sizes {
		sum += n
		if sum >= need {
			return i + 1, sum
		}
	}
	return 0, 0
}

// toolClearEstimate sizes the tool results this request would have cleared, and, against the request before it (the
// same history without its last exchange), the cache it would have written again.
func toolClearEstimate(r *Request, bpt float64) ClearEstimate {
	type result struct {
		start int   // byte offset of the block
		size  int64 // tokens
		msg   int
	}
	var all []result
	for mi, m := range r.Messages {
		for _, b := range m.Blocks {
			if b.Type == "tool_result" {
				all = append(all, result{start: b.Span.S, size: int64(float64(b.Span.Len())/bpt + 0.5), msg: mi})
			}
		}
	}
	est := ClearEstimate{Model: r.Model, Label: "estimated"}
	candidates := func(upto int) []int64 { // sizes of the results in messages before upto, minus the last ToolClearKeep
		var sizes []int64
		for _, x := range all {
			if x.msg < upto {
				sizes = append(sizes, x.size)
			}
		}
		if len(sizes) <= ToolClearKeep {
			return nil
		}
		return sizes[:len(sizes)-ToolClearKeep]
	}
	input := int64(float64(len(r.Raw))/bpt + 0.5)
	n, saved := clearedPrefix(candidates(len(r.Messages)), input)
	est.ClearedToolUses, est.Saved = n, saved
	if n == 0 {
		return est
	}
	// The request before this one ended two messages earlier (the agent's reply and this user message are new).
	prevEnd := len(r.Messages) - 2
	if prevEnd < 1 {
		est.Lost = input
		return est
	}
	prevInput := int64(float64(r.Messages[prevEnd].Span.S)/bpt + 0.5)
	prevN, _ := clearedPrefix(candidates(prevEnd), prevInput)
	if n > prevN {
		// Everything after the first newly cleared result, up to the end of the previous request, was cached and is
		// written again.
		first := all[prevN].start
		est.Lost = int64(float64(r.Messages[prevEnd].Span.S-first)/bpt + 0.5)
	}
	return est
}
