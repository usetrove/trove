// Package optimize rewrites outgoing requests to remove waste, safely.
//
// The contract every optimizer follows (PRINCIPLES.md rules 4, 5 and 6):
//
//   - Pure and deterministic. Transform's output depends only on the request
//     bytes it is given. The agent resends its whole history every turn, so
//     every historical block must be transformed identically each time, or the
//     provider's cached prefix is invalidated. No clocks, randomness, maps in
//     iteration order, or state that survives between requests.
//   - Fail open. Any panic, error, malformed request or time-budget overrun
//     makes the engine forward the original request, unmodified.
//   - Session-boundary switching. An optimizer's state is pinned when a session
//     starts and never changes until the next session.
//   - Prove before acting. off = does nothing, shadow = runs and reports what it
//     would remove but forwards the original, on = forwards the result.
//
// Pipeline order is fixed; see Pipeline.
package optimize

import (
	"context"
	"encoding/json"
	"time"

	"github.com/usetrove/trove/internal/config"
)

// Tier says how much an optimizer risks losing.
type Tier string

const (
	// TierLossless means the model receives the same information.
	TierLossless Tier = "lossless"
	// TierRecoverable means information is removed but can be fetched back.
	TierRecoverable Tier = "recoverable"
	// TierLossy means information is removed for good.
	TierLossy Tier = "lossy"
	// TierBehavior means nothing is removed but the model is asked to act differently
	// (technique tier T2): judged only by session A/B, never by bytes removed.
	TierBehavior Tier = "behavior"
	// TierRouting means the request is sent to a different model (technique tier
	// T3). Bytes it changes are never counted as tokens removed.
	TierRouting Tier = "routing"
)

// Session is what an optimizer may know about the session a request is in.
type Session struct {
	Key string
	// Agent is the label from gateway/agent: claude_code, codex, sdk or other.
	Agent string
	// Custom is true only if the user explicitly marked this agent label as a
	// custom agent in config. Optimizers that change prompt layout require it.
	Custom bool
	// CacheTTL is the per-marker cache lifetime cache_breakpoints uses, pinned
	// when the session starts. The zero value means 5 minutes everywhere.
	CacheTTL config.CacheTTL
	// Verbosity is the level verbosity_steer uses, pinned when the session starts.
	// Empty means concise.
	Verbosity string
	// RouteTo is the cheaper model model_router may step down to, pinned when the
	// session starts. Empty leaves model_router idle.
	RouteTo string
	// RouteAt is model_router's mode, pinned with RouteTo (config.RouteAtTaskBreaks or tool turns).
	RouteAt string
	// PinnedAt is when the session's pin was made. model_router prices both
	// models at this instant, so a price change never flips a decision mid-session.
	PinnedAt time.Time
	// State resolves an optimizer's state (off, shadow, on) for the tool-level
	// entry points. The adapter supplies it because pins, guardrail rollbacks
	// and the kill switch are resolved differently per adapter. Nil means off.
	State func(optimizer string) string
	// Mode is the state (shadow or on) the engine is running the current
	// optimizer in. The engine sets it; adapters leave it empty.
	Mode string
	// Now is the call's time; the engine fills it in when zero.
	Now time.Time
	// Ledger is the session's read memory, for repeat_read. Nil disables it.
	Ledger ReadLedger
	// Context names the context window inside the session that made the call: "" for the main conversation,
	// or a hash of the subagent's id. A subagent has its own context, so what one of them read is not in the
	// other's, and repeat_read only judges a read against earlier reads from the same context.
	Context string
	// Stat describes the file a Read call is about, for repeat_read and read_limit. Nil means StatFile, which
	// looks at the file on disk now; a replay of a session log supplies the file as the log recorded it.
	Stat func(path string, limit int, hash bool) (FileStat, bool)
	// TroveRun is true when Trove's MCP server is registered with the agent, so
	// trove_run exists to be suggested.
	TroveRun bool
	// Tuning holds per-session optimizer parameters (see Tuning). The adapter fills
	// it from the session's pin; nil means every optimizer uses its shipped values.
	// It never changes during a session.
	Tuning Tuning
	// Raw returns the text of span i (a request's text span, or a tool output's
	// part) as it was BEFORE any optimizer ran. The engine sets it. An optimizer
	// that stores what it shortens must store Raw(i), the text the tool actually
	// produced, and not its input, which an earlier optimizer may already have
	// changed (for example by removing ANSI codes). Nil means the optimizer's own
	// input is the original.
	Raw func(i int) string
	// BytesPerToken is the ratio, learned from the user's own session logs for the session's model
	// family, that turns bytes into estimated tokens (see measure.LearnBytesPerToken). Zero means the
	// default, DefaultBytesPerToken. BytesPerTokenN is the number of samples behind it. The ratio only
	// scales estimates; it never changes what an optimizer does.
	BytesPerToken  float64
	BytesPerTokenN int
	// Passthrough lists the tools whose whole output must reach the model (optimize.preview_passthrough): a tool
	// name, or a prefix ending in "*". hook_output_preview never acts on them.
	Passthrough []string
	// CommandFilters is the rule set hook_command_filter uses: the built-in one with the user's
	// ~/.trove/command-filters.toml over it (LoadFilters). Nil means the built-in set.
	CommandFilters *FilterSet
	// SearchMaxPerFile and SearchMaxTotal are hook_search_group's limits (optimize.search_max_per_file and
	// search_max_total). Zero means the default (SearchLimits).
	SearchMaxPerFile, SearchMaxTotal int
	// MCPTrimTools and MCPTrimMaxDepth are hook_mcp_trim's settings (optimize.mcp_trim_tools and mcp_trim_max_depth).
	// Nil and zero mean the defaults (MCPTrimSettings).
	MCPTrimTools    []string
	MCPTrimMaxDepth int
	// SubagentRules are hook_subagent_model's [[subagent_model]] rules; PromptLabel is the label of the prompt the
	// call belongs to ("" when none was recorded); MainModel returns the main conversation's model alias, or "" when
	// it is unknown. Nil MainModel means unknown.
	SubagentRules []config.SubagentModelRule
	PromptLabel   string
	MainModel     func() string
	// Outcome is how the call ended, OutcomeSucceeded or OutcomeFailed, when the adapter knows it; "" otherwise.
	// hook_repeat_failure acts only when it is set: the hooks set it from post_tool_test_result, which sees every
	// Bash call once, so the other output hooks leave it empty and it never counts a call twice.
	Outcome string
	// Keep stores a text in the recovery store whatever the optimizer's state and returns its id; Recall returns a
	// stored text by id. hook_delta_reread keeps each version of a file the agent read with them, so it can diff a
	// later read, in shadow too. Nil means no store: it then does nothing.
	Keep   func(text string) (string, error)
	Recall func(id string) (string, bool)
}

// bytesPerToken is the ratio this session's estimates use.
func (s Session) bytesPerToken() float64 {
	if s.BytesPerToken > 0 {
		return s.BytesPerToken
	}
	return DefaultBytesPerToken
}

// SessionTransformer is implemented by optimizers whose request-level transform
// depends on per-session tuning. The engine calls it instead of Transform. It must
// stay a pure function of the request and the session's Tuning.
type SessionTransformer interface {
	TransformSession(ctx context.Context, r *Request, s Session) (*Request, Report)
}

// Report says what one optimizer did to one request.
type Report struct {
	Name  string `json:"name"`
	State string `json:"state"`
	// Changed is true if the optimizer's output differs from its input.
	Changed bool `json:"changed"`
	// BytesRemoved is how much smaller the request body became (never negative).
	BytesRemoved int `json:"bytes_removed"`
	// TokensRemoved is an estimate: BytesRemoved divided by the session's pinned
	// bytes-per-token ratio. It is the same in shadow and on mode.
	TokensRemoved int64 `json:"tokens_removed"`
	// Err is set when the optimizer could not finish; the engine then forwards
	// the original request.
	Err string `json:"error,omitempty"`
	// OverheadTokens is what the optimizer itself costs the model per request
	// while on (see Capable). Net savings are TokensRemoved - OverheadTokens.
	OverheadTokens int `json:"overhead_tokens,omitempty"`
	// Decision is set by tool-input optimizers that ask the adapter to deny a
	// call or add advice.
	Decision *Decision `json:"decision,omitempty"`
	// Originals holds the full text of every output the optimizer shortened, so
	// the engine can store it before the shortened request is forwarded. It is
	// never recorded or serialized.
	Originals []string `json:"-"`
	// Route is model_router's estimate for this request; nil for other optimizers.
	Route *RouteEstimate `json:"route,omitempty"`
	// Clear is thinking_clear's estimate for this request; nil for other optimizers.
	Clear *ClearEstimate `json:"clear,omitempty"`
	// Betas are anthropic-beta values the changed request needs. The engine passes them on only when the change
	// is forwarded (state on, changed, nothing failed), and the gateway adds them to the request's header.
	Betas []string `json:"-"`
}

// NetTokens is the estimated saving after the optimizer's own overhead.
func (r Report) NetTokens() int64 { return r.TokensRemoved - int64(r.OverheadTokens) }

// Optimizer is one request transformation.
type Optimizer interface {
	Name() string
	Tier() Tier
	// Applies reports whether Transform could change this request. It must be
	// cheap and must not modify anything.
	Applies(r *Request, s Session) bool
	// Transform returns the new request and a report. It must return r itself
	// (same bytes) when there is nothing to change. It should stop early when
	// ctx is done.
	Transform(ctx context.Context, r *Request) (*Request, Report)
}

// Failure records an optimizer that did not complete. Only the optimizer name
// and a class are kept, never request content.
type Failure struct {
	Optimizer string `json:"optimizer"`
	// Class is one of: panic, timeout, error, malformed.
	Class string `json:"class"`
}

// Applied is the per-request record stored in optimizations_applied.
type Applied struct {
	Name           string `json:"name"`
	State          string `json:"state"`
	BytesRemoved   int    `json:"bytes_removed"`
	TokensRemoved  int64  `json:"tokens_removed"`
	OverheadTokens int    `json:"overhead_tokens,omitempty"`
	Failed         string `json:"failed,omitempty"`
	// Route is model_router's estimate (its money figures are estimates).
	Route *RouteEstimate `json:"route,omitempty"`
	// Clear is thinking_clear's estimate (token counts, estimated).
	Clear *ClearEstimate `json:"clear,omitempty"`
}

// AppliedJSON encodes the applied list for the optimizations_applied column.
// Token numbers are estimates and the column says so by name.
func AppliedJSON(reports []Report, failures []Failure) []byte {
	if len(reports) == 0 && len(failures) == 0 {
		return nil
	}
	out := make([]Applied, 0, len(reports)+len(failures))
	for _, r := range reports {
		out = append(out, Applied{Name: r.Name, State: r.State, BytesRemoved: r.BytesRemoved, TokensRemoved: r.TokensRemoved, OverheadTokens: r.OverheadTokens, Route: r.Route, Clear: r.Clear})
	}
	for _, f := range failures {
		out = append(out, Applied{Name: f.Optimizer, State: "failed", Failed: f.Class})
	}
	b, err := json.Marshal(struct {
		Label     string    `json:"label"`
		Optimizer []Applied `json:"optimizers"`
	}{Label: "estimated", Optimizer: out})
	if err != nil {
		return nil
	}
	return b
}

// Pipeline returns the optimizers in their fixed run order:
//
//  1. model_router               picks the model first, so later steps see the final one
//  2. effort_tool_turns          lowers effort on tool turns, for the model chosen above
//     2b. effort_routine_prompts    per-message low effort after routine prompts, for the same model
//  3. volatile_prefix_mover      system prompt layout, before anything reads it
//  4. noise_normalizer           clean tool output first...
//     4b. result_compactor          ...make it smaller without losing anything (a pure function of each text)...
//     4c. json_tables               ...write uniform arrays of objects as tables (also a pure function)...
//  5. output_trimmer             ...then trim what is left...
//  6. duplicate_result_collapser ...then compare cleaned results for exact repeats
//  7. verbosity_steer            a fixed note at the very end of the system prompt
//  8. thinking_clear             a context_management field at the end of the request, outside the prompt
//     8b. tool_clear                the same field for old tool results, only when there is none yet (shadow only)
//  9. cache_breakpoints          last, so the size check sees the final prompt
//
// The order is part of the cache-safety contract: changing it changes bytes.
func Pipeline() []Optimizer {
	return []Optimizer{
		ModelRouter{},
		EffortToolTurns{},
		EffortRoutinePrompts{},
		VolatilePrefixMover{},
		NoiseNormalizer{memo: newSpanMemo()},
		ResultCompactor{memo: newSpanMemo()},
		JSONTables{memo: newSpanMemo()},
		newOutputTrimmer(),
		DuplicateCollapser{},
		VerbositySteer{},
		ThinkingClear{},
		ToolClear{},
		CacheBreakpoints{},
	}
}

// GatewayNames are behaviors of the gateway itself that carry an optimizer state like the
// pipeline's do. They act on which requests reach the provider, not on the bytes of one,
// so they are not in the pipeline and a session does not pin them.
var GatewayNames = config.GatewayBehaviors

// PipelineNames is the fixed order of names, for documentation and status output.
var PipelineNames = []string{
	OptimizerModelRouter,
	OptimizerEffortToolTurns,
	OptimizerEffortRoutinePrompts,
	"volatile_prefix_mover",
	"noise_normalizer",
	config.OptimizerResultCompactor,
	config.OptimizerJSONTables,
	config.OptimizerOutputTrimmer,
	"duplicate_result_collapser",
	OptimizerVerbositySteer,
	OptimizerThinkingClear,
	OptimizerToolClear,
	"cache_breakpoints",
}
