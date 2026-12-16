package technique

// registry is the code form of the tables in docs/techniques.md. Every ID there
// must be here and the other way round; TestRegistryMatchesTheDocument checks it.
// Sources and licences were verified on 2026-11-13 (docs/techniques.md, "What was
// verified"). When an entry changes, change the document in the same commit.
//
// SwitchPoint, Reads, TextKept and Origin were added on 2026-12-09. Each switch point is what the technique could do
// under rule 5, not what runs today: every technique is still pinned per session. Origin "trove" on the B and C
// entries that existed then comes from the registry's own notes, which name no source tool for any of them; the W
// entries that existed then name their project and its public page. Rows of the owner's tool survey were added the
// same day (see survey).

// init derives every entry's Tier from its Class, so an entry with no class has no tier and a test fails, and adds
// the tool_call checkpoint a hook capability need implies, so an entry cannot need a tool rewrite and leave it out.
func init() {
	for i := range registry {
		registry[i].Tier = TierOfClass(registry[i].Class)
		if len(registry[i].HookNeeds) > 0 && !registry[i].hasCheckpoint(hookNeedCheckpoint) {
			registry[i].Checkpoints = append(registry[i].Checkpoints, hookNeedCheckpoint)
		}
	}
}

// Agent support. Tested means docs/supported-agents.md records a real run with the technique on. The only such run is
// launch-3 (2026-11-18, Claude Code 2.1.319: gateway, model routing, plugin hooks and the MCP server), and launch-3 had
// on: the hooks hook_repeat_read, hook_read_limit, hook_quiet_commands, noise_normalizer, hook_output_dedup,
// hook_read_outline, hook_large_output and output_trimmer, and in the gateway noise_normalizer,
// duplicate_result_collapser, verbosity_steer and model_router (trovebench/conditions.py in usetrove/trove-data, at
// the study's locked commit 72caa71, a Trove commit from before the lab moved there). Every other technique is documented at best. Codex, Cursor and Gemini CLI follow what their hook
// adapters can express (internal/hooks/agents.go, internal/cli/hooks.go); OpenCode follows docs/opencode.md.
var (
	claudeTested = AgentSupport{Agent: AgentClaudeCode, MinVersion: "2.1.319", MaxVersion: "2.1.319", Status: SupportTested}
	claudeDoc    = AgentSupport{Agent: AgentClaudeCode, Status: SupportDocumented}
	claudeNone   = AgentSupport{Agent: AgentClaudeCode, Status: SupportNone}
	// OpenCode 2.x can rewrite an Anthropic request body; 1.x has no hook for it (docs/opencode.md).
	openCodeRequest = AgentSupport{Agent: AgentOpenCode, MinVersion: "2.0.0", Status: SupportDocumented}
)

// agents is the support list for a hook technique: Claude Code as given, then Codex, Cursor and Gemini CLI, and
// OpenCode when it is not "" (left out where docs/opencode.md does not say).
func agents(claude AgentSupport, codex, cursor, gemini, opencode SupportStatus) []AgentSupport {
	out := []AgentSupport{claude, {Agent: AgentCodex, Status: codex}, {Agent: AgentCursor, Status: cursor}, {Agent: AgentGemini, Status: gemini}}
	if opencode != "" {
		out = append(out, AgentSupport{Agent: AgentOpenCode, Status: opencode})
	}
	return out
}

// claudeOnly is the support list for a hook only Claude Code's hooks carry: the other adapters do not wire its event.
func claudeOnly() []AgentSupport {
	return agents(claudeDoc, SupportNone, SupportNone, SupportNone, "")
}

const (
	doc  = SupportDocumented
	nope = SupportNone
)

// Guardrail rules (internal/measure). sessionRules judge every optimizer the gateway pins for a session.
const (
	gRetries        = "retries"
	gToolErrors     = "tool_errors"
	gTurns          = "turn_inflation"
	gRefetch        = "refetch"
	gFetchBack      = "hook_fetch_back"
	gNetValue       = "hook_net_value"
	gExtraRead      = "hook_extra_read"
	gNetCost        = "net_cost"
	gCodeEditFails  = "code_edit_failures"
	gCodeTestsAfter = "code_tests_after"
	gRedoRate       = "redo_rate"
	gTaskCost       = "task_cost"
)

var sessionRules = []string{gRetries, gToolErrors, gTurns, gRefetch, gRedoRate, gTaskCost}

func rules(extra ...string) []string { return append(append([]string{}, sessionRules...), extra...) }

var (
	cpTool    = []Checkpoint{CheckpointToolCall}
	cpStart   = []Checkpoint{CheckpointSessionStart}
	cpRequest = []Checkpoint{CheckpointPromptSubmit, CheckpointToolCall} // a gateway technique that acts on every request
)

var zero = 0

func none() *int { return &zero }

func use(n int) *int { return &n }

// trimmerToolDefTokens is what the Trove MCP server's four tool definitions add to the context in a session
// that has it registered, which the output trimmer cannot work without (it needs trove_fetch_full). It is charged
// to the trimmer in full, even for a user who registered the server for other reasons, so a promotion never rests
// on a saving the definitions already ate. A test in internal/mcp keeps it equal to `trove mcp schema-size`.
const trimmerToolDefTokens = 351

// SharedMCPToolDefs is the OverheadShared key of the techniques that rely on the Trove MCP server's tool
// definitions. Each declares trimmerToolDefTokens in full; a session that runs several pays it once.
const SharedMCPToolDefs = "trove_mcp_tool_definitions"

// mcpSnippetTokens is the estimated size of the MCP tool-preference snippet, sent with every request once it is in
// CLAUDE.md. A test in internal/fixer keeps it equal to mcp.SnippetTokens().
const mcpSnippetTokens = 70

// verbositySteerTokens is the most verbosity_steer adds to a request (its longest note as a new system block). A
// test in internal/optimize keeps it equal to VerbositySteer{}.OverheadTokens().
const verbositySteerTokens = 85

// coldResumeNoteTokens is the most the cold-resume guard's note can cost if the user pastes it after /clear: its
// 1,500-byte cap at 3.5 bytes per token, rounded up. Tests in internal/hooks and internal/measure keep them in step.
const coldResumeNoteTokens = 450

// coldWarnTokens is the most a rebuild warning (a systemMessage) can cost if it reaches the model: its 400-byte cap
// at 3.5 bytes per token, rounded up. A test in internal/hooks keeps the cap and this in step.
const coldWarnTokens = 120

// routineSteerTokens is the most hook_routine_steer adds each time it steers a prompt: the 37-byte phrase plus up to
// 68 bytes of the system-reminder wrapper Claude Code puts around additionalContext, at 3.5 bytes per token, rounded
// up. The text stays in the transcript, so later requests carry it too (as cached input). A test in internal/hooks
// keeps the phrase and this in step.
const routineSteerTokens = 30

// terseReplyTokens is the most hook_terse_reply adds each time it nudges a prompt: the 137-byte text plus up to 68
// bytes of the system-reminder wrapper, at 3.5 bytes per token, rounded up. Like the steer's phrase it stays in the
// transcript. A test in internal/hooks keeps the text and this in step.
const terseReplyTokens = 60

// writeToEditTokens and editBatchTokens are the most hook_write_to_edit's deny reason and hook_edit_batch's note
// cost each time they are sent: the text (at most 280 bytes with the numbers filled in) plus up to 68 bytes of
// Claude Code's wrapper, at 3.5 bytes per token, rounded up. A test in internal/optimize keeps the texts and these in
// step.
const (
	writeToEditTokens = 100
	editBatchTokens   = 100
)

// repeatFailureTokens is the most hook_repeat_failure's note costs each time it is sent: the 85-byte note plus up to
// 68 bytes of Claude Code's wrapper, at 3.5 bytes per token, rounded up with room to spare. A test in
// internal/optimize keeps the note and this in step.
const repeatFailureTokens = 50

// sessionCheckpointTokens is the most hook_session_checkpoint adds at one /compact or /clear: its 2,000-byte cap
// plus up to 68 bytes of Claude Code's wrapper, at 3.5 bytes per token, rounded up. A test in internal/hooks keeps
// hooks.RestoreTokens, the cap and this in step.
const sessionCheckpointTokens = 600

const (
	urlRTK       = "https://github.com/rtk-ai/rtk"
	urlHeadroom  = "https://github.com/headroomlabs-ai/headroom"
	urlCaveman   = "https://github.com/JuliusBrussee/caveman"
	urlLLMLingua = "https://github.com/microsoft/LLMLingua"
	urlSavior    = "https://github.com/Mibayy/token-savior"
	urlSuperComp = "https://github.com/Supercompress/Supercompress"
	urlCCUsage   = "https://github.com/ccusage/ccusage"
	urlPonytail  = "https://github.com/DietrichGebert/ponytail"
	urlZTK       = "https://github.com/codejunkie99/ztk"
	ownerTrove   = "trove"
	tierLossless = "lossless"
	tierRecover  = "recoverable"
	tierBehavior = "behavior"
	// tierRouting sends the request to another model (optimize.TierRouting).
	tierRouting   = "routing"
	noticeInCount = "the text it adds is counted inside the tokens it removes"
)

var gatewayClaim = []Claim{{ResourceBaseURL, ownerTrove}}

// surveyPrefix starts an Origin taken from the owner's token tool survey (77 rows, received 2026-12-09). The sources
// after each row are as the survey lists them; nobody has read those pages for Trove yet. Read the public page (never
// the code, rule 11) and add its link before building on the idea (rule 8).
const surveyPrefix = "tool survey (2026-12-09) "

func survey(rows string) string { return surveyPrefix + rows }

// alsoSurvey appends survey rows to the origin of an entry that already existed when the survey arrived.
func alsoSurvey(origin, rows string) string { return origin + "; " + survey(rows) }

var registry = []Technique{
	// ---- Built ---------------------------------------------------------------
	{ID: "B1", SwitchPoint: SwitchSessionStart, Reads: []Read{ReadToolOutput}, Origin: OriginTrove,
		Class: ClassLossless, Title: "Strip colour codes, progress frames and repeated blank lines", Names: []string{"noise_normalizer"},
		Layers: []Layer{LayerToolBoundary, LayerRequest}, Route: RouteNative, Status: StatusBuilt, Effect: tierLossless,
		Subscription: true, Auto: true, Overhead: none(), HookNeeds: []string{"Bash:output"}, Claims: []Claim{{ResourceShellCompressor, ownerTrove}},
		Licence: "Trove project", Note: "lossless; acts on new tool results only",
		Apply: []ApplyMethod{ApplyHook, ApplyGateway}, Guardrails: rules(),
		Agents: agents(claudeTested, nope, nope, doc, doc)},
	{ID: "B2", SwitchPoint: SwitchPerRequestGateway, Reads: []Read{ReadRequest}, Origin: OriginTrove,
		Class: ClassLossless, Title: "Replace a repeated identical tool result with a pointer", Names: []string{"duplicate_result_collapser"},
		Layers: []Layer{LayerRequest}, Route: RouteNative, Status: StatusBuilt, Effect: tierLossless,
		Gateway: true, Auto: true, Overhead: none(), OverheadNote: noticeInCount, Claims: gatewayClaim,
		Licence: "Trove project", Note: "deterministic, so a resent history gives the same bytes",
		Apply: []ApplyMethod{ApplyGateway}, Checkpoints: cpTool, Guardrails: rules(),
		Agents: []AgentSupport{claudeTested, openCodeRequest}},
	{ID: "B3", SwitchPoint: SwitchSessionStart, Reads: []Read{ReadToolOutput}, Origin: OriginTrove,
		Class: ClassRecoverable, Title: "Keep failures and the first and last lines of long test and build output", Names: []string{"output_trimmer"},
		Layers: []Layer{LayerToolBoundary, LayerRequest}, Route: RouteNative, Status: StatusBuilt, Effect: tierRecover,
		Subscription: true, AddsText: true, Overhead: use(trimmerToolDefTokens), UseOverhead: none(), UseNetted: true, OverheadShared: SharedMCPToolDefs,
		OverheadNote: noticeInCount + "; the four MCP tool definitions it relies on (about 351 tokens, `trove mcp schema-size`) are charged to it as a per-session cost, although the server is also B9's",
		HookNeeds:    []string{"Bash:output"},
		Requires:     []string{CapMCPServer, CapRecoveryStore}, Claims: []Claim{{ResourceShellCompressor, ownerTrove}},
		Licence: "Trove project", Note: "full output is kept locally and can be fetched back; Bash output only in hooks",
		Apply: []ApplyMethod{ApplyHook, ApplyGateway}, Guardrails: rules(gFetchBack, gNetValue),
		Agents: agents(claudeTested, nope, nope, doc, doc)},
	{ID: "B4", SwitchPoint: SwitchPerRequestGateway, Reads: []Read{ReadRequest}, Origin: OriginTrove,
		Class: ClassCacheControl, Title: "Move changing lines out of the stable prompt", Names: []string{"volatile_prefix_mover"},
		Layers: []Layer{LayerRequest}, Route: RouteNative, Status: StatusBuilt, Effect: tierLossless, Prefix: true,
		Gateway: true, Overhead: none(), Requires: []string{CapCustomAgent}, Claims: gatewayClaim,
		Licence: "Trove project", Note: "custom agents only",
		Apply: []ApplyMethod{ApplyGateway}, Checkpoints: cpRequest, Guardrails: rules(),
		Agents: []AgentSupport{claudeNone, openCodeRequest}},
	{ID: "B5", SwitchPoint: SwitchPerRequestGateway, Reads: []Read{ReadRequest}, Origin: alsoSurvey(OriginTrove, "row 68: autocache (awesome-llm-token-optimization)"),
		Class: ClassCacheControl, Title: "Place cache markers on the final prompt layout", Names: []string{"cache_breakpoints"},
		Layers: []Layer{LayerRequest}, Route: RouteNative, Status: StatusBuilt, Effect: tierLossless, Prefix: true,
		Gateway: true, Overhead: none(), Requires: []string{CapCustomAgent}, Claims: gatewayClaim,
		Licence: "Trove project", Note: "custom agents only; at most 3 of the 4 allowed markers",
		Apply: []ApplyMethod{ApplyGateway}, Checkpoints: cpRequest, Guardrails: rules(),
		Agents: []AgentSupport{claudeNone, openCodeRequest}},
	{ID: "B6", SwitchPoint: SwitchPerCall, Reads: []Read{ReadToolInput, ReadRepoFiles}, Origin: alsoSurvey(OriginTrove, "row 33: ooples token-optimizer-mcp (computingforgeeks); row 34: alexgreensh Token Optimizer, repeat reads (GitHub README)"),
		Class: ClassRecoverable, Title: "Deny a repeat read of an unchanged file", Names: []string{"hook_repeat_read"},
		Layers: []Layer{LayerToolBoundary}, Route: RouteNative, Status: StatusBuilt, Effect: tierRecover,
		Subscription: true, AddsText: true, Overhead: none(), UseOverhead: use(68), OverheadNote: "a one-line denial (about 68 tokens) each time it blocks a read; the saving estimate does not subtract it",
		Licence: "Trove project",
		Apply:   []ApplyMethod{ApplyHook}, Checkpoints: cpTool, Guardrails: []string{"hook_reread", gNetValue},
		Agents: agents(claudeTested, nope, doc, doc, nope)},
	{ID: "B7", SwitchPoint: SwitchPerCall, Reads: []Read{ReadToolInput, ReadRepoFiles}, Origin: OriginTrove,
		Class: ClassRecoverable, Title: "Add a line limit to a large file read", Names: []string{"hook_read_limit"},
		Layers: []Layer{LayerToolBoundary}, Route: RouteNative, Status: StatusBuilt, Effect: tierRecover,
		HookNeeds:    []string{"Read:input"},
		Subscription: true, AddsText: true, Overhead: none(), UseOverhead: use(42), UseNetted: true, OverheadNote: "a short note (about 42 tokens) that the read was partial; the saving estimate already subtracts it",
		Licence: "Trove project", Note: "rewrites the whole tool input (updatedInput replaces it)",
		Apply: []ApplyMethod{ApplyHook}, Guardrails: []string{gExtraRead, gNetValue},
		Agents: agents(claudeTested, nope, nope, nope, doc)},
	{ID: "B8", SwitchPoint: SwitchPerCall, Reads: []Read{ReadToolInput}, Origin: OriginTrove,
		Class: ClassLossless, Title: "Hint to use trove_run for known-noisy commands", Names: []string{"hook_large_output"},
		Layers: []Layer{LayerToolBoundary}, Route: RouteNative, Status: StatusBuilt, Effect: tierLossless,
		Subscription: true, AddsText: true, NoSavingEstimate: true, Overhead: none(), UseOverhead: use(54), OverheadNote: "one hint (about 54 tokens) per noisy command; it has no saving estimate, so none is netted",
		Requires: []string{CapMCPServer}, Claims: []Claim{{ResourceShellCompressor, ownerTrove}},
		Licence: "Trove project",
		Apply:   []ApplyMethod{ApplyHook}, Checkpoints: cpTool, Guardrails: []string{"hook_unused_advice"},
		Agents: agents(claudeTested, doc, nope, nope, "")},
	{ID: "B15", SwitchPoint: SwitchPerCall, Reads: []Read{ReadToolInput}, Origin: OriginTrove,
		Class: ClassRecoverable, Title: "Add one output-quieting flag to an allowlisted command", Names: []string{"hook_quiet_commands"},
		Layers: []Layer{LayerToolBoundary}, Route: RouteNative, Status: StatusBuilt, Effect: tierRecover, NoSavingEstimate: true,
		HookNeeds:    []string{"Bash:input"},
		Subscription: true, Overhead: none(), Claims: []Claim{{ResourceShellCompressor, ownerTrove}}, Licence: "Trove project",
		Note:  "rewrites the Bash command the way RTK and ZTK do, so it holds the shell-compressor slot: one owner per Bash call (plan 9.1)",
		Apply: []ApplyMethod{ApplyHook}, Guardrails: []string{"hook_rerun"},
		Agents: agents(claudeTested, doc, doc, doc, doc)},
	{ID: "B17", SwitchPoint: SwitchPerCall, Reads: []Read{ReadToolOutput}, Origin: OriginTrove,
		Class: ClassRecoverable, Title: "Replace a repeated identical tool output with a pointer at the hook", Names: []string{"hook_output_dedup"},
		Layers: []Layer{LayerToolBoundary}, Route: RouteNative, Status: StatusBuilt, Effect: tierRecover,
		Subscription: true, AddsText: true, Overhead: use(trimmerToolDefTokens), UseOverhead: none(), UseNetted: true, OverheadShared: SharedMCPToolDefs,
		OverheadNote: noticeInCount + "; the four MCP tool definitions it relies on (about 351 tokens) are charged to it as a per-session cost, as they are to B3",
		HookNeeds:    []string{"Bash:output"},
		Requires:     []string{CapMCPServer, CapRecoveryStore},
		Licence:      "Trove project", Note: "the full output is kept locally and can be fetched back; Bash, Grep and Glob; no time-based expiry",
		Apply: []ApplyMethod{ApplyHook}, Guardrails: []string{gFetchBack, gNetValue},
		Agents: agents(claudeTested, nope, nope, doc, "")},
	{ID: "B18", SwitchPoint: SwitchPerCall, Reads: []Read{ReadToolInput, ReadToolOutput}, Origin: alsoSurvey(OriginTrove, "row 34: alexgreensh Token Optimizer, structure maps (GitHub README)"),
		Class: ClassRecoverable, Title: "Show the outline of a very large file read instead of the whole file", Names: []string{"hook_read_outline"},
		Layers: []Layer{LayerToolBoundary}, Route: RouteNative, Status: StatusBuilt, Effect: tierRecover,
		Subscription: true, AddsText: true, Overhead: use(trimmerToolDefTokens), UseOverhead: none(), UseNetted: true, OverheadShared: SharedMCPToolDefs,
		OverheadNote: noticeInCount + "; the four MCP tool definitions it relies on (about 351 tokens) are charged to it as a per-session cost, as they are to B3",
		HookNeeds:    []string{"Read:output"},
		Requires:     []string{CapMCPServer, CapRecoveryStore},
		Licence:      "Trove project", Note: "full reads of 40 KB or more of a file the outliner knows; the full text is kept locally and a second full Read goes through; stays in shadow until a live probe sees Read honour updatedToolOutput",
		Apply: []ApplyMethod{ApplyHook}, Guardrails: []string{gExtraRead, gNetValue},
		Agents: agents(claudeTested, nope, nope, nope, "")},
	{ID: "B30", SwitchPoint: SwitchPerCall, Reads: []Read{ReadToolOutput}, Origin: OriginTrove,
		Class: ClassRecoverable, Title: "Replace a long tool output with a short preview; the whole output stays fetchable", Names: []string{"hook_output_preview"},
		Layers: []Layer{LayerToolBoundary}, Route: RouteNative, Status: StatusBuilt, Effect: tierRecover,
		Subscription: true, AddsText: true, Overhead: use(trimmerToolDefTokens), UseOverhead: none(), UseNetted: true, OverheadShared: SharedMCPToolDefs,
		OverheadNote: noticeInCount + "; the four MCP tool definitions it relies on (about 351 tokens) are charged to it as a per-session cost, as they are to B3",
		HookNeeds:    []string{"Bash:output"},
		Requires:     []string{CapMCPServer, CapRecoveryStore},
		Licence:      "Trove project", Note: "Bash, PowerShell, Grep text and MCP tools; at most 2,000 bytes; output past the agent's own inline limit is left to the agent; fetch-backs are charged against its saving",
		Apply: []ApplyMethod{ApplyHook}, Guardrails: []string{gFetchBack, gNetValue},
		Agents: agents(claudeDoc, nope, nope, doc, "")},
	{ID: "B21", SwitchPoint: SwitchPerPrompt, Reads: []Read{ReadPrompt, ReadReply}, TextKept: TextKeptLabel, Origin: OriginTrove,
		Class: ClassGuard, Title: "Warn, or ask once, before a prompt rebuilds a large session's expired cache", Names: []string{"hook_cold_resume"},
		Layers: []Layer{LayerToolBoundary}, Route: RouteNative, Status: StatusPartial, Effect: tierLossless, NoSavingEstimate: true,
		Subscription: true, AddsText: true, Overhead: none(), UseOverhead: use(coldResumeNoteTokens),
		OverheadNote: "nothing reaches the model unless the user pastes the resume note after /clear (at most about 450 tokens, once); the block reason is shown to the user and not added to context (code.claude.com/docs/en/hooks, 2026-11-23)",
		Licence:      "Trove project",
		Note:         "built: shadow, warn, and ask on the first prompt after a cold resume. Ask acts as warn until a live check or the user's own session shows a block reaches a typed prompt and print-mode runs can be told apart; a mid-session idle gap is only ever warned about, because self-started turns cannot be told from typed ones",
		Apply:        []ApplyMethod{ApplyHook}, Checkpoints: []Checkpoint{CheckpointPromptSubmit}, Guardrails: []string{"cold_resume_override"}, Agents: claudeOnly()},
	{ID: "B22", SwitchPoint: SwitchUserAction, Origin: OriginTrove,
		Class: ClassGuard, Title: "Add the cost of a model switch on a large, warm context to the switch confirmation", Names: []string{"hook_model_switch"},
		Layers: []Layer{LayerToolBoundary}, Route: RouteNative, Status: StatusBuilt, Effect: tierLossless, NoSavingEstimate: true,
		Subscription: true, AddsText: true, Overhead: none(), UseOverhead: use(coldWarnTokens),
		OverheadNote: "one systemMessage shown to the user beside Claude Code's own confirmation (code.claude.com/docs/en/hooks, 2026-11-24); whether it reaches the model is not documented, so its length (at most about 120 tokens) is declared per warning",
		Licence:      "Trove project", Note: "warn only: it never answers allow, deny or ask, so Claude Code's own confirmation decides; the opusplan plan-mode toggles are a report finding instead",
		Apply: []ApplyMethod{ApplyHook}, Checkpoints: []Checkpoint{CheckpointModelSwitch}, Guardrails: []string{"model_switch_override"}, Agents: claudeOnly()},
	{ID: "B23", SwitchPoint: SwitchUserAction, Reads: []Read{ReadPrompt, ReadReply}, TextKept: TextKeptLabel, Origin: alsoSurvey(OriginTrove, "row 9: manual /compact at task boundaries (Claude Code docs: prompt caching and costs)"),
		Class: ClassGuard, Title: "Stop a manual /compact once when the cache is cold and the history large", Names: []string{"hook_cold_compact"},
		Layers: []Layer{LayerToolBoundary}, Route: RouteNative, Status: StatusBuilt, Effect: tierLossless, NoSavingEstimate: true,
		Subscription: true, AddsText: true, Overhead: none(), UseOverhead: use(coldResumeNoteTokens),
		OverheadNote: "the stop message is stderr shown to the user (code.claude.com/docs/en/hooks, 2026-11-24); the resume note costs its tokens once if the user pastes it after /clear (at most about 450)",
		Licence:      "Trove project", Note: "manual compaction only: a blocked auto compaction can fail the current request; the second /compact of a session goes through",
		Apply: []ApplyMethod{ApplyHook}, Checkpoints: []Checkpoint{CheckpointPreCompaction}, Guardrails: []string{"cold_compact_override"}, Agents: claudeOnly()},
	{ID: "B24", SwitchPoint: SwitchPerPrompt, Reads: []Read{ReadPrompt}, TextKept: TextKeptLabel, Origin: alsoSurvey(OriginTrove, "row 13: effort level and thinking budget (Claude Code docs: costs)"),
		Class: ClassBehavior, Title: "Ask for a direct answer, without deliberating, on routine prompts", Names: []string{"hook_routine_steer"},
		Layers: []Layer{LayerToolBoundary}, Route: RouteNative, Status: StatusPartial, Effect: tierBehavior, NoSavingEstimate: true,
		Subscription: true, AddsText: true, Overhead: none(), UseOverhead: use(routineSteerTokens),
		OverheadNote: "the phrase \"Answer directly without deliberating.\" as UserPromptSubmit additionalContext on each routine prompt it steers (at most about 30 tokens with Claude Code's wrapper, estimated); it stays in the transcript, so every later request of the session carries it as cached input",
		Licence:      "Trove project",
		Note:         "built: on prompts labelled confirm or run_tests; shadow counts, the per-call holdout and rollback per prompt label (it may come on mid-session, rule 5), and the session A/B trial; acts only on Claude Opus 5.5, where the per-message phrase is documented to reduce thinking without touching earlier cache breakpoints (platform.claude.com/docs/en/build-with-claude/adaptive-thinking, 2026-11-24); never on Haiku 5.5 or Fable 5.2, where it is documented as unreliable, or on an unknown model; on and the trial act as shadow until a live check records that the text lands after the cached prefix",
		Apply:        []ApplyMethod{ApplyHook}, Checkpoints: []Checkpoint{CheckpointPromptSubmit}, Agents: claudeOnly()},
	{ID: "B9", SwitchPoint: SwitchSessionStart, Reads: []Read{ReadToolInput, ReadToolOutput, ReadRepoFiles}, Origin: OriginTrove,
		Class: ClassLossless, Title: "Trove MCP tools: trove_read, trove_search, trove_run, trove_fetch_full", Names: []string{"trove_mcp"},
		Layers: []Layer{LayerToolBoundary}, Route: RouteNative, Status: StatusBuilt, Effect: tierLossless,
		Subscription: true, AddsText: true, OverheadNote: "tool definitions go into every request; measured by `trove mcp schema-size`",
		Claims: []Claim{{ResourceCodeNav, ownerTrove}}, Licence: "Trove project",
		Apply: []ApplyMethod{ApplySetting}, Checkpoints: []Checkpoint{CheckpointSessionStart, CheckpointToolCall}, Agents: []AgentSupport{claudeDoc}},
	{ID: "B10", SwitchPoint: SwitchSessionStart, Reads: []Read{ReadToolInput, ReadRepoFiles}, Origin: alsoSurvey(OriginTrove, "row 16: lean CLAUDE.md (Claude Code docs: costs)"),
		Class: ClassConfig, Title: "Config fixes with a diff and an undo", Names: []string{"mcp_prune", "context_slim", "cache_breaker_fix", "model_default", "retyped_command"},
		Layers: []Layer{LayerConfig}, Route: RouteConfig, Status: StatusBuilt, Effect: tierBehavior,
		Subscription: true, Overhead: none(), Licence: "Trove project", Note: "each fix shows its evidence and is applied only on a yes",
		Apply: []ApplyMethod{ApplySetting, ApplyContextText}, Checkpoints: cpStart,
		Agents: []AgentSupport{claudeDoc, {Agent: AgentCodex, Status: doc}}},
	{ID: "B16", SwitchPoint: SwitchSessionStart, Reads: []Read{ReadRepoFiles}, Origin: OriginTrove,
		Class: ClassBehavior, Title: "Remove generic context-file sections that duplicate nothing", Names: []string{"context_slim_generic"},
		Layers: []Layer{LayerConfig}, Route: RouteConfig, Status: StatusBuilt, Effect: tierBehavior,
		Subscription: true, Overhead: none(), Licence: "Trove project",
		Note:  "split from context_slim, which now removes only provable duplicates; a suggestion only, never part of --all",
		Apply: []ApplyMethod{ApplyContextText}, Checkpoints: cpStart, Agents: []AgentSupport{claudeDoc}},
	{ID: "B19", SwitchPoint: SwitchSessionStart, Reads: []Read{ReadRepoFiles}, Origin: OriginTrove,
		Class: ClassBehavior, Title: "MCP tool-preference snippet in CLAUDE.md, with consent", Names: []string{"mcp_snippet"},
		Layers: []Layer{LayerInstructions}, Route: RouteConfig, Status: StatusBuilt, Effect: tierBehavior,
		Subscription: true, AddsText: true, Overhead: use(mcpSnippetTokens),
		OverheadNote: "the snippet is sent with every request (about 70 tokens, estimated); `trove fix` multiplies it by the project's measured requests per session",
		Licence:      "Trove project", Note: "offered only when Trove's MCP server is registered; a suggestion applied by id, never part of --all; adoption before and after is shown by `trove fix`",
		Apply: []ApplyMethod{ApplyContextText}, Checkpoints: cpStart, Agents: []AgentSupport{claudeDoc}},
	{ID: "B20", SwitchPoint: SwitchPerRequestGateway, Reads: []Read{ReadRequest}, Origin: OriginTrove,
		Class: ClassBehavior, Title: "Ask for shorter replies with a fixed note at the end of the system prompt", Names: []string{"verbosity_steer"},
		Layers: []Layer{LayerRequest}, Route: RouteNative, Status: StatusBuilt, Effect: tierBehavior,
		Gateway: true, AddsText: true, Overhead: use(verbositySteerTokens), UseOverhead: none(),
		OverheadNote: "the note is sent with every request (at most about 85 tokens, estimated); each request records the exact figure",
		Claims:       append([]Claim{{ResourceBehaviorRules, ownerTrove}}, gatewayClaim...),
		Licence:      "Trove project", Note: "API-key gateway only, Anthropic Messages; appended after every existing system byte, so each turn stays the previous one's prefix; levels concise and terse",
		Apply: []ApplyMethod{ApplyGateway}, Checkpoints: cpRequest, Guardrails: rules(), Agents: []AgentSupport{claudeTested}},
	{ID: "B11", SwitchPoint: SwitchSessionStart, Origin: OriginTrove,
		Class: ClassSubagentRouting, Title: "Scout subagent and test-gated cascade", Names: []string{"task_scout", "task_cascade"},
		Layers: []Layer{LayerInstructions, LayerConfig}, Route: RouteNative, Status: StatusBuilt, Effect: tierBehavior,
		Subscription: true, AddsText: true, OverheadNote: "shown by `trove tasks plan`", Licence: "Trove project",
		Apply: []ApplyMethod{ApplySubagentFile}, Checkpoints: []Checkpoint{CheckpointSubagentSpawn}, Agents: []AgentSupport{claudeDoc}},
	{ID: "B25", SwitchPoint: SwitchSessionStart, Origin: OriginTrove,
		Class: ClassSubagentRouting, Title: "Routine subagents (tests, lint) and an Explore override on a cheaper model at low effort", Names: []string{"task_routine_agents", "task_explore"},
		Layers: []Layer{LayerConfig}, Route: RouteNative, Status: StatusBuilt, Effect: tierRouting, NoSavingEstimate: true,
		Subscription: true, AddsText: true, OverheadNote: "the subagent and skill descriptions are in every request; shown by `trove tasks plan agents|explore`",
		Licence: "Trove project",
		Note:    "on subscriptions under T3's one exception for a subagent's model the user chose (PRINCIPLES.md, technique tiers, amended 2026-12-13): the subagents are ones the user installed; files written with consent through the Fixer, never over a user's file; the subagent's effort field does not override CLAUDE_CODE_EFFORT_LEVEL (code.claude.com/docs/en/sub-agents, 2026-11-24); a session A/B declines the routine agents in the off arm, and gives the Explore override the main model back there",
		Apply:   []ApplyMethod{ApplySubagentFile}, Checkpoints: []Checkpoint{CheckpointSubagentSpawn}, Agents: []AgentSupport{claudeDoc}},
	{ID: "B26", SwitchPoint: SwitchPerCall, Reads: []Read{ReadToolInput, ReadRepoFiles}, Origin: OriginTrove,
		Class: ClassBehavior, Title: "Deny once a Write that rewrites a large file to change a few lines: use Edit", Names: []string{"hook_write_to_edit"},
		Layers: []Layer{LayerToolBoundary}, Route: RouteNative, Status: StatusBuilt, Effect: tierBehavior,
		Subscription: true, AddsText: true, Overhead: none(), UseOverhead: use(writeToEditTokens),
		OverheadNote: "the deny reason, shown to Claude (PreToolUse permissionDecisionReason, code.claude.com/docs/en/hooks, 2026-11-24), at most about 100 tokens per deny (estimated)",
		Licence:      "Trove project",
		Note:         "off by default, explicit opt-in; the optimize policy names it in shadow only and never turns it on; judges a Write on a file of at least 300 lines whose content differs in at most 10% of lines (both placeholders), diffed in memory; once per file per session, and the same Write sent again goes through; saving estimated from the Write's size against the changed lines; guardrails: the same Write sent again, Edit failures and failing tests right after",
		Apply:        []ApplyMethod{ApplyHook}, Checkpoints: cpTool, Guardrails: []string{"code_write_retry", gCodeEditFails, gCodeTestsAfter}, Agents: claudeOnly()},
	{ID: "B27", SwitchPoint: SwitchPerCall, Reads: []Read{ReadToolInput}, Origin: OriginTrove,
		Class: ClassBehavior, Title: "Suggest one Write or a sed on the third Edit to a file in one turn", Names: []string{"hook_edit_batch"},
		Layers: []Layer{LayerToolBoundary}, Route: RouteNative, Status: StatusBuilt, Effect: tierBehavior, NoSavingEstimate: true,
		Subscription: true, AddsText: true, Overhead: none(), UseOverhead: use(editBatchTokens),
		OverheadNote: "a note added beside the Edit's result (PreToolUse additionalContext, code.claude.com/docs/en/hooks, 2026-11-24), at most about 100 tokens per note (estimated)",
		Licence:      "Trove project",
		Note:         "off by default, explicit opt-in; the optimize policy names it in shadow only and never turns it on; never denies; its shadow count carries the Edit input already spent on that file in that turn, an upper bound and not a saving; guardrails: Edit failures and failing tests right after",
		Apply:        []ApplyMethod{ApplyHook}, Checkpoints: cpTool, Guardrails: []string{gCodeEditFails, gCodeTestsAfter}, Agents: claudeOnly()},
	{ID: "B31", SwitchPoint: SwitchSessionStart, Reads: []Read{ReadPrompt, ReadReply, ReadToolInput, ReadToolOutput, ReadRepoFiles}, TextKept: TextKeptRecovery, Origin: alsoSurvey(OriginTrove, "row 34: alexgreensh Token Optimizer, checkpoints around compaction (GitHub README)"),
		Class: ClassBehavior, Title: "Keep a session note across /compact and /clear, and add it back fenced as recovered data", Names: []string{"hook_session_checkpoint"},
		Layers: []Layer{LayerToolBoundary}, Route: RouteNative, Status: StatusBuilt, Effect: tierBehavior, NoSavingEstimate: true,
		Subscription: true, AddsText: true, Overhead: none(), UseOverhead: use(sessionCheckpointTokens),
		OverheadNote: "the restored note as SessionStart additionalContext after /compact or /clear (code.claude.com/docs/en/hooks, 2026-11-26), at most 2,000 bytes, about 600 tokens with Claude Code's wrapper (estimated), once per boundary; the one-line pointer used without the recovery store is about 70 tokens",
		Licence:      "Trove project",
		Note:         "off by default, explicit opt-in; no Autopilot policy names it; notes are kept only in the recovery store with recovery.session_checkpoints on (0600, 8 KB each, 1 MB total, 3 days), built from the transcript tail and .git/HEAD with no model call; on is a session A/B split by a hash of the session key; measured on the 20 tool calls after each boundary: re-reads of unchanged files, repeated failed commands, calls to the first edit; guardrails: those windows against sessions without the restore, and failing tests right after a restore",
		Apply:        []ApplyMethod{ApplyHook}, Checkpoints: []Checkpoint{CheckpointSessionStart, CheckpointPreCompaction},
		Guardrails: []string{"checkpoint_windows", "checkpoint_tests_after"}, Agents: claudeOnly()},
	{ID: "B28", SwitchPoint: SwitchPerRequestGateway, Reads: []Read{ReadRequest, ReadPrompt}, TextKept: TextKeptLabel, Origin: OriginTrove,
		Class: ClassEffort, Title: "Low effort for the turn after a routine prompt, with per-message effort", Names: []string{"effort_routine_prompts"},
		Layers: []Layer{LayerRequest}, Route: RouteNative, Status: StatusPartial, Effect: tierBehavior, NoSavingEstimate: true,
		Overhead: none(), Licence: "Trove project",
		OverheadNote: "an empty system message (about 20 tokens of JSON, no text) where the level changes; nothing the model reads as instructions",
		Note:         "gateway only (API key); per-message effort (beta mid-conversation-output-config-2026-07-01, platform.claude.com/docs/en/build-with-claude/effort-per-message, verified 2026-11-24) keeps the top-level value, so the cached prefix still matches; a tool-result turn is not new input, so it acts per prompt, not per tool turn; models documented to support it only; off by default, needs a benchmark verdict",
		Apply:        []ApplyMethod{ApplyGateway}, Checkpoints: []Checkpoint{CheckpointPromptSubmit}, Guardrails: rules(), Agents: []AgentSupport{claudeDoc}},
	{ID: "B29", SwitchPoint: SwitchPerRequestGateway, Reads: []Read{ReadRequest}, Origin: alsoSurvey(OriginTrove, "row 7: context editing, thinking-block clearing (Anthropic docs: context editing)"),
		Class: ClassEffort, Title: "Clear old thinking in very long sessions (context editing)", Names: []string{"thinking_clear"},
		Layers: []Layer{LayerRequest}, Route: RouteNative, Status: StatusPartial, Effect: tierBehavior, NoSavingEstimate: true,
		Overhead: none(), Licence: "Trove project", Prefix: true,
		OverheadNote: "a context_management request parameter, no text; each new turn rewrites the cache after the thinking it newly clears, which its estimate charges",
		Note:         "gateway only (API key); clear_thinking_20251015 with keep 2 turns (beta context-management-2025-06-27, platform.claude.com/docs/en/build-with-claude/context-editing, verified 2026-11-24); shadow estimate of context saved against cache rewritten, weighed with the plan-limit fit or API prices; promoted only when net positive; whether clearing acts on preserved-thinking models (Opus, Sonnet, Haiku 5.5) is not documented",
		Apply:        []ApplyMethod{ApplyGateway}, Checkpoints: cpRequest, Guardrails: rules(), Agents: []AgentSupport{claudeDoc}},
	{ID: "B12", SwitchPoint: SwitchSessionStart, Origin: OriginTrove,
		Class: ClassGuard, Title: "Autopilot: promotion and rollback at session boundaries", Names: []string{"autopilot"},
		Layers: []Layer{LayerConfig, LayerToolBoundary, LayerRequest}, Route: RouteNative, Status: StatusBuilt,
		Subscription: true, Overhead: none(), Licence: "Trove project", Note: "a controller, not a saving of its own",
		Apply: []ApplyMethod{ApplySetting, ApplyHook, ApplyGateway}, Checkpoints: cpStart, Agents: []AgentSupport{claudeDoc}},
	{ID: "B13", SwitchPoint: SwitchSessionStart, Reads: []Read{ReadRepoFiles}, Origin: OriginTrove,
		Class: ClassConfig, Title: "Flag and remove a cost-raising setting you already have", Names: []string{"settings_check"},
		Layers: []Layer{LayerConfig}, Route: RouteConfig, Status: StatusBuilt, Effect: tierBehavior,
		Subscription: true, Overhead: none(), Licence: "Trove project", Note: "a suggestion only, never part of --all",
		Apply: []ApplyMethod{ApplySetting}, Checkpoints: cpStart, Agents: []AgentSupport{claudeDoc}},
	{ID: "B14", SwitchPoint: SwitchSessionStart, Reads: []Read{ReadRepoFiles}, Origin: OriginTrove,
		Class: ClassConfig, Title: "Catalog of the agent's documented token controls, with version checks and profiles", Names: []string{"settings"},
		Layers: []Layer{LayerConfig}, Route: RouteConfig, Status: StatusBuilt, Effect: tierBehavior,
		Subscription: true, Overhead: none(), Licence: "Trove project",
		Apply: []ApplyMethod{ApplySetting}, Checkpoints: cpStart, Agents: []AgentSupport{claudeDoc, {Agent: AgentCodex, Status: doc}}},

	// ---- Candidates and partly built -----------------------------------------
	{ID: "C1", SwitchPoint: SwitchSessionStart, Origin: alsoSurvey(OriginTrove, "row 2: 1-hour cache TTL (Claude Code docs: prompt caching)"),
		Class: ClassCacheControl, Title: "Cache lifetime: 5 minutes or 1 hour", Names: []string{"cache_ttl", "cache_ttl_main", "cache_ttl_subagents", "repo_cache_ttl"},
		Layers: []Layer{LayerConfig, LayerRequest}, Route: RouteConfig, Status: StatusPartial, Effect: tierBehavior,
		Subscription: true, Overhead: none(), Licence: "Trove project",
		Note:  "built: a per-user estimate (the cache_ttl suggestion), a `trove fix` that writes the verified setting, and the subagent one-hour lifetime under Autopilot's settings-v1 policy with a 14-day tripwire (docs/autopilot.md), and the main conversation's one-hour lifetime per repo, API key only, under repo-settings-v1 (repo_cache_ttl, decided at a session end for the next session, written to the repo's .claude/settings.local.json, taken back after 14 days if it no longer pays); not built: a per-breakpoint split in the gateway. A blanket downgrade is not a default (docs/techniques.md, finding 2)",
		Apply: []ApplyMethod{ApplySetting, ApplyGateway}, Checkpoints: cpStart, Agents: []AgentSupport{claudeDoc}},
	{ID: "C2", SwitchPoint: SwitchPerRequestGateway, Reads: []Read{ReadRequest}, Origin: OriginTrove,
		Class: ClassCacheControl, Title: "Hold sibling subagent requests until the first cache entry exists", Names: []string{"fan_out"},
		Layers: []Layer{LayerRequest}, Route: RouteNative, Status: StatusCandidate, Effect: tierLossless,
		Gateway: true, Claims: gatewayClaim, Licence: "Trove project",
		Note:  "verified 2026-11-14 and not recommended now: the provider mechanism is real, Claude Code already holds same-prefix siblings in workflow fan-outs, and on real data the remaining saving was tiny against the latency it adds.",
		Apply: []ApplyMethod{ApplyGateway}, Checkpoints: []Checkpoint{CheckpointSubagentSpawn}},
	{ID: "C3", SwitchPoint: SwitchPerRequestGateway, Reads: []Read{ReadRequest}, Origin: OriginTrove,
		Class: ClassLossless, Title: "Let identical simultaneous requests share one upstream call", Names: []string{"inflight_dedup"},
		Layers: []Layer{LayerRequest}, Route: RouteNative, Status: StatusPartial, Effect: tierLossless,
		Gateway: true, Overhead: none(), Claims: gatewayClaim, Licence: "Trove project",
		Note:  "built: shadow mode, which counts identical requests that arrive while one is still waiting for the provider and estimates the saving; not built: sharing the call, so \"on\" runs as shadow. Design and exit criteria in docs/inflight-dedup.md",
		Apply: []ApplyMethod{ApplyGateway}, Checkpoints: cpRequest, Agents: []AgentSupport{claudeDoc}},
	{ID: "C4", SwitchPoint: SwitchPerRequestGateway, Reads: []Read{ReadRequest}, Origin: alsoSurvey(OriginTrove, "row 64: Cloudflare AI Gateway, exact-match cache (truefoundry.com)"),
		Class: ClassBehavior, Title: "Answer identical requests from a local response cache", Names: []string{"exact_cache"},
		Layers: []Layer{LayerRequest}, Route: RouteNone, Status: StatusExcluded, Effect: tierBehavior,
		Gateway: true, Claims: gatewayClaim, Licence: "Trove project", Note: "needs conversation content stored (the model's replies, keyed by request); rule 7. Excluded by the owner on 2026-12-09, with the response caches of the tool survey; it was also a correctness risk with agents",
		Apply: []ApplyMethod{ApplyGateway}, Checkpoints: cpRequest},
	{ID: "C5", SwitchPoint: SwitchPerRequestGateway, Reads: []Read{ReadRequest}, Origin: alsoSurvey(OriginTrove, "row 76: codeburn guard (leogallego/claude-skills-tokens)"),
		Class: ClassGuard, Title: "Hard spend cap checked against the ledger", Names: []string{"spend_cap"},
		Layers: []Layer{LayerRequest}, Route: RouteNative, Status: StatusPartial, Effect: tierBehavior,
		Gateway: true, Overhead: none(), Claims: gatewayClaim, Licence: "Trove project",
		Note:  "built: shadow mode, which marks requests made after spending reached the budget cap and estimates what a hard cap would have stopped; not built: refusing anything, so \"on\" runs as shadow. Design and exit criteria in docs/spend-cap.md",
		Apply: []ApplyMethod{ApplyGateway}, Checkpoints: cpRequest, Agents: []AgentSupport{claudeDoc}},
	{ID: "C14", SwitchPoint: SwitchPerRequestGateway, Reads: []Read{ReadRequest}, Origin: OriginTrove,
		Class: ClassCacheControl, Title: "Keep an idle API-key session's 5-minute cache warm with pings", Names: []string{"keep_warm"},
		Layers: []Layer{LayerRequest}, Route: RouteNative, Status: StatusPartial, Effect: tierLossless,
		Gateway: true, Overhead: none(), Claims: gatewayClaim, Licence: "Trove project",
		Note:  "built: shadow estimates and on-mode pings (max_tokens 0, the documented pre-warm request), each recorded as its own billed row, with a ping cap, a daily spend cap and a spend guardrail. Approved with its limits in docs/decisions/keep-warm.md; checked live 2026-11-17 on one model with curl (docs/keep-warm.md); not yet checked inside a real agent session",
		Apply: []ApplyMethod{ApplyGateway}, Checkpoints: []Checkpoint{CheckpointPromptSubmit}, Agents: []AgentSupport{claudeDoc}},
	{ID: "C6", SwitchPoint: SwitchSessionStart, Origin: alsoSurvey(OriginTrove, "row 13: effort level and thinking budget (Claude Code docs: costs)"),
		Class: ClassEffort, Title: "Effort level per task", Names: []string{"effortLevel", "effort_tool_turns", "repo_effort"},
		Layers: []Layer{LayerConfig}, Route: RouteConfig, Status: StatusPartial, Effect: tierBehavior, Prefix: true,
		Subscription: true, Overhead: none(), Licence: "Trove project",
		Note:  "the setting is verified and writable; no profile sets a value without a benchmark. A change of effort can invalidate cached message blocks, so it applies to new sessions only. repo_effort (Phase 6.1, repo-settings-v1): a default effortLevel per repo from its prompt-label mix, API key only, shadow only until a benchmark verdict (it records what it would set and writes nothing)",
		Apply: []ApplyMethod{ApplySetting, ApplyGateway}, Checkpoints: []Checkpoint{CheckpointSessionStart, CheckpointToolCall}, Guardrails: rules(),
		Agents: []AgentSupport{claudeDoc}},
	{ID: "C7", SwitchPoint: SwitchPerCall, Reads: []Read{ReadToolInput, ReadPrompt, ReadRepoFiles}, TextKept: TextKeptLabel,
		Origin: alsoSurvey(OriginTrove, "rows 12, 14: subagents for verbose work, model choice per task (Claude Code docs: costs)"),
		Class:  ClassSubagentRouting, Title: "Choose the model per subagent", Names: []string{"hook_subagent_model"},
		Layers: []Layer{LayerToolBoundary}, Route: RouteNative, Status: StatusBuilt, Effect: tierRouting, NoSavingEstimate: true,
		Subscription: true, Overhead: none(), Licence: "Trove project",
		Note:  "on subscriptions under T3's one exception (PRINCIPLES.md, technique tiers, amended 2026-12-13): it sets only a subagent's model, through the documented per-call model or a subagent file, and only from a rule the user wrote or a trial they started, never by default; the session's login is pinned at its start for reporting (plan limit share or API cost), not as a gate; per spawn: the first [[subagent_model]] rule matching the Agent call's subagent type and the label of the prompt it belongs to sets the call's per-invocation model, which takes an alias and wins over the subagent's file (code.claude.com/docs/en/sub-agents, read 2026-12-13); no default rule; never a fork (it shares the parent's cache), a teammate, a call that names a model, a nested spawn, a file with a model the user wrote, or a spawn under CLAUDE_CODE_SUBAGENT_MODEL_FORCE; a spawn within 5 minutes of the last of its type keeps that one's model (cache stickiness); measured per call against the per-call holdout, not a session trial; the optimize policy names it in shadow only and never turns it on; stays out of spawns the task_subagent_model, task_explore and routine-agent session trials still measure; the file-based setting (`trove tasks apply subagent-model`) and the scout and cascade (B11) are unchanged; guardrail: failing tests right after, at a 5-point margin",
		Apply: []ApplyMethod{ApplyHook, ApplySubagentFile}, Checkpoints: cpTool, Guardrails: []string{gCodeTestsAfter},
		Agents: claudeOnly()},
	{ID: "C8", SwitchPoint: SwitchPerRequestGateway, Reads: []Read{ReadRequest}, Origin: alsoSurvey(OriginTrove, "row 58: claude-code-router (computingforgeeks); row 66: RouteLLM (arXiv 2406.18665); row 67: NotDiamond, Martian, vLLM Semantic Router, LLMRouter (awesome-llm-token-optimization)"),
		Class: ClassModelRouting, Title: "Step down to a cheaper model on tool turns in the gateway, with a stickiness rule", Names: []string{"model_router"},
		Layers: []Layer{LayerRequest}, Route: RouteNative, Status: StatusPartial, Effect: tierRouting, Prefix: true,
		Gateway: true, Overhead: none(), Claims: gatewayClaim, Licence: "Trove project",
		Note:  "built: shadow estimates of each switch's cache-write cost and the stickiness rule (stay at least k = (W-R_to)/(R_from-R_to) turns, about 11.5r/(1-r)); not done: the session A/B under the T3 guardrails, which needs live API-key sessions (docs/model-router.md). Phase 7.4 (2026-12-13): optimize.route_at = \"task_breaks\" changes the model only on the first request of a new task (a new typed prompt: the request-visible part of the Phase 5.1 break), stepping down when that prompt is routine (internal/routine) and holding the model for the whole task; idea from row 58's description, routing by the kind of work, no code read. That mode runs in shadow (optimize.ClampForMode) until a benchmark verdict covers it; tool turns keep the launch-3 verdict",
		Apply: []ApplyMethod{ApplyGateway}, Checkpoints: cpRequest, Guardrails: rules(), Agents: []AgentSupport{claudeTested}},
	{ID: "C9", SwitchPoint: SwitchSessionStart, Origin: OriginTrove,
		Class: ClassConfig, Title: "Output size limits for commands, MCP results and file reads",
		Names:  []string{"bashOutputMaxChars", "MAX_MCP_OUTPUT_TOKENS", "CLAUDE_CODE_FILE_READ_MAX_OUTPUT_TOKENS"},
		Layers: []Layer{LayerConfig}, Route: RouteConfig, Status: StatusPartial, Effect: tierBehavior,
		Subscription: true, Overhead: none(), Licence: "Trove project", Note: "verified and writable; no profile sets a value without a benchmark",
		Apply: []ApplyMethod{ApplySetting}, Checkpoints: cpTool, Agents: []AgentSupport{claudeDoc}},
	{ID: "C10", SwitchPoint: SwitchSessionStart, Origin: alsoSurvey(OriginTrove, "row 8: auto-compaction (Claude Code docs: prompt caching and costs)"),
		Class: ClassConfig, Title: "Compaction timing", Names: []string{"autoCompactWindow", "idleCompaction"},
		Layers: []Layer{LayerConfig}, Route: RouteConfig, Status: StatusPartial, Effect: tierBehavior, Prefix: true,
		Subscription: true, Overhead: none(), Licence: "Trove project", Note: "compaction rewrites history by design, so earlier cached prefixes are lost",
		Apply: []ApplyMethod{ApplySetting}, Checkpoints: []Checkpoint{CheckpointPreCompaction}, Agents: []AgentSupport{claudeDoc}},
	{ID: "C11", SwitchPoint: SwitchSessionStart, Origin: alsoSurvey(OriginTrove, "row 3: MCP tool search (Claude Code docs: MCP); row 32: mcp-compressor (awesome-llm-token-optimization)"),
		Class: ClassConfig, Title: "Tool search for MCP tool definitions", Names: []string{"ENABLE_TOOL_SEARCH"},
		Layers: []Layer{LayerConfig}, Route: RouteConfig, Status: StatusPartial, Effect: tierBehavior,
		Subscription: true, Overhead: none(), Licence: "Trove project", Note: "verified and writable; settings_check flags a stray =false",
		Apply: []ApplyMethod{ApplySetting}, Checkpoints: cpStart, Agents: []AgentSupport{claudeDoc}},
	{ID: "C12", SwitchPoint: SwitchPerCall, Reads: []Read{ReadToolOutput}, Origin: OriginTrove,
		Class: ClassRecoverable, Title: "Replace tool output for more tools than Bash", Names: []string{"tool_output_rewrite"},
		Layers: []Layer{LayerToolBoundary}, Route: RouteNative, Status: StatusCandidate, Effect: tierRecover,
		Subscription: true, Licence: "Trove project", Note: "the hooks reference says updatedToolOutput applies to any tool; Trove's hooks use it for Bash, Grep and Glob",
		Apply: []ApplyMethod{ApplyHook}, Checkpoints: cpTool},
	{ID: "C13", SwitchPoint: SwitchSessionStart, Origin: alsoSurvey(OriginTrove, "row 36: Caveman (JetBrains blog); row 37: claude-token-efficient (computingforgeeks)"),
		Class: ClassBehavior, Title: "Ask for terse replies and minimal code", Names: []string{"terse_replies"},
		Layers: []Layer{LayerInstructions}, Route: RouteNative, Status: StatusCandidate, Effect: tierBehavior,
		Subscription: true, AddsText: true, OverheadNote: "the rules text is carried in every session; its effect must be measured, not assumed",
		Claims: []Claim{{ResourceBehaviorRules, ownerTrove}}, Licence: "Trove project",
		Apply: []ApplyMethod{ApplyContextText}, Checkpoints: cpStart},

	// ---- Candidates from the owner's tool survey (2026-12-09) ------------------
	// Trove's own versions, written from each tool's public description only. Groups follow the working plan: A per
	// call, B per prompt, C a notification the user applies, D at session start, E in the gateway.
	{ID: "C15", SwitchPoint: SwitchPerCall, Reads: []Read{ReadToolInput, ReadToolOutput},
		Origin: survey("row 17: PreToolUse hook filters (Claude Code docs: costs); row 23: RTK (rtk-ai README); row 24: snip (awesome-llm-token-optimization)"),
		Class:  ClassRecoverable, Title: "Filter command output by a declarative rule file, keeping the first failure and the tail", Names: []string{"hook_command_filter"},
		Layers: []Layer{LayerToolBoundary}, Route: RouteNative, Status: StatusBuilt, Effect: tierRecover,
		Subscription: true, AddsText: true, Overhead: use(trimmerToolDefTokens), UseOverhead: none(), UseNetted: true, OverheadShared: SharedMCPToolDefs,
		OverheadNote: noticeInCount + " (one note line per filtered output); the four MCP tool definitions it relies on (about 351 tokens) are charged to it as a per-session cost, as they are to B3 and B30",
		HookNeeds:    []string{"Bash:output"},
		Requires:     []string{CapMCPServer, CapRecoveryStore}, Claims: []Claim{{ResourceShellCompressor, ownerTrove}},
		Licence: "Trove project", Note: "group A: failing tests only, one-line git log, grouped search hits, no progress bars, from an embedded rule file the user can override in ~/.trove/command-filters.toml; always keeps the first failure and the last 20 lines; acts after the command ran (PostToolUse), never on a failed call or a command whose exit status is handled; shadow only under Autopilot until its shadow numbers are reviewed; one owner per Bash call with B3, B15, B30, W1 and W10",
		Apply: []ApplyMethod{ApplyHook}, Guardrails: []string{gFetchBack},
		Agents: agents(claudeDoc, nope, nope, nope, "")},
	{ID: "C16", SwitchPoint: SwitchPerCall, Reads: []Read{ReadToolInput, ReadToolOutput},
		Origin: survey("row 27: context-mode (dev.to, nagell; computingforgeeks)"),
		Class:  ClassRecoverable, Title: "Run a large command elsewhere and return a summary and the id of the full output", Names: []string{"trove_run_summary"},
		Layers: []Layer{LayerToolBoundary}, Route: RouteNative, Status: StatusBuilt, Effect: tierRecover,
		Subscription: true, AddsText: true, OverheadNote: "the summary replaces the output; the tool definitions are B9's",
		Requires: []string{CapMCPServer}, Licence: "Trove project",
		Note:  "group A: an extension of trove_run (B9): an output of 12 KB or more is stored whole and the agent gets a summary built by rules (exit status, counts, the first error with its trace, the last 15 lines) and its output_id, no model call; the source tool is Elastic License v2, so only its public description is used",
		Apply: []ApplyMethod{ApplySetting}, Checkpoints: cpTool, Agents: []AgentSupport{claudeDoc}},
	{ID: "C17", SwitchPoint: SwitchPerCall, Reads: []Read{ReadToolInput, ReadToolOutput},
		Origin: survey("row 34: alexgreensh Token Optimizer, delta re-reads (GitHub README)"),
		Class:  ClassRecoverable, Title: "Answer a re-read of a changed file with the diff from the version the agent saw", Names: []string{"hook_delta_reread"},
		Layers: []Layer{LayerToolBoundary}, Route: RouteNative, Status: StatusBuilt, Effect: tierRecover,
		Subscription: true, AddsText: true, Overhead: use(trimmerToolDefTokens), UseOverhead: none(), UseNetted: true, OverheadShared: SharedMCPToolDefs,
		OverheadNote: noticeInCount + " (a one-line note and the diff instead of the file); the four MCP tool definitions it relies on (about 351 tokens) are charged to it as a per-session cost, as they are to B3 and B30",
		HookNeeds:    []string{"Read:output"},
		Requires:     []string{CapMCPServer, CapRecoveryStore},
		Licence:      "Trove project", Note: "group A: extends B6, which denies an unchanged re-read; a whole-file Read of a changed file gets a unified diff from the last version the agent saw in that context when the diff is under 40% of the file, else the whole file; each version read is kept in the recovery store and the ledger holds only hashes (rule 7); forgotten at compaction, /clear, resume and when the file is gone",
		Apply: []ApplyMethod{ApplyHook}, Checkpoints: cpTool, Guardrails: []string{gFetchBack},
		Agents: agents(claudeDoc, nope, nope, nope, "")},
	{ID: "C18", SwitchPoint: SwitchPerCall, Reads: []Read{ReadToolInput, ReadToolOutput},
		Origin: survey("row 34: alexgreensh Token Optimizer, search compression (GitHub README)"),
		Class:  ClassRecoverable, Title: "Group search hits by file, cap them per file and keep the counts", Names: []string{"hook_search_group"},
		Layers: []Layer{LayerToolBoundary}, Route: RouteNative, Status: StatusBuilt, Effect: tierRecover,
		Subscription: true, AddsText: true, Overhead: use(trimmerToolDefTokens), UseOverhead: none(), UseNetted: true, OverheadShared: SharedMCPToolDefs,
		OverheadNote: noticeInCount + " (one note line, a heading per file or directory and a count line per capped file); the four MCP tool definitions it relies on (about 351 tokens) are charged to it as a per-session cost, as they are to B3 and B30",
		HookNeeds:    []string{"Grep:output", "Glob:output"},
		Requires:     []string{CapMCPServer, CapRecoveryStore},
		Licence:      "Trove project", Note: "group A: Grep content hits grouped by file, at most optimize.search_max_per_file (default 5) per file and optimize.search_max_total (default 50) in all, with counts of the rest; Grep and Glob file lists grouped by directory, at most search_max_total paths; never with context lines, multiline or count mode; Grep content stays in shadow until a probe sees a replaced content result reach the model (GrepContent)",
		Apply: []ApplyMethod{ApplyHook}, Checkpoints: cpTool, Guardrails: []string{gFetchBack},
		Agents: agents(claudeDoc, nope, nope, nope, "")},
	{ID: "C19", SwitchPoint: SwitchPerCall, Reads: []Read{ReadToolInput, ReadToolOutput},
		Origin: survey("row 34: alexgreensh Token Optimizer, loop detection (GitHub README)"),
		Class:  ClassBehavior, Title: "Add a short note when the same command fails the same way three times", Names: []string{"hook_repeat_failure"},
		Layers: []Layer{LayerToolBoundary}, Route: RouteNative, Status: StatusBuilt, Effect: tierBehavior, NoSavingEstimate: true,
		Subscription: true, AddsText: true, Overhead: none(), UseOverhead: use(repeatFailureTokens),
		OverheadNote: "a one-line note beside the third failure in a row (PostToolUseFailure additionalContext, code.claude.com/docs/en/hooks, 2026-12-13), at most about 50 tokens per note with Claude Code's wrapper (estimated); once per streak",
		Licence:      "Trove project",
		Note:         "group A: off by default, explicit opt-in, shadow until a benchmark verdict; the optimize policy names it in shadow only and never turns it on; a Bash command (whitespace collapsed) failing with the same error (digits and hex ids normalized) three times in a row in one context gets the note once; a success or a different failure ends the streak, other tools between do not; only hashes and a count in the session ledger (rule 7); counts failed_again when the streak goes on past the note; guardrail: failing tests right after; also the trigger for the rewind notice (C23)",
		Apply:        []ApplyMethod{ApplyHook}, Checkpoints: cpTool, Guardrails: []string{gCodeTestsAfter}, Agents: claudeOnly()},
	{ID: "C20", SwitchPoint: SwitchPerCall, Reads: []Read{ReadToolOutput},
		Origin: survey("row 26: lean-ctx (awesome-llm-token-optimization); row 70: browser and web-fetch output format (awesome-llm-token-optimization; firecrawl.dev)"),
		Class:  ClassRecoverable, Title: "Trim browser accessibility trees and other large MCP tool output", Names: []string{"hook_mcp_trim"},
		Layers: []Layer{LayerToolBoundary}, Route: RouteNative, Status: StatusBuilt, Effect: tierRecover,
		Subscription: true, AddsText: true, Overhead: use(trimmerToolDefTokens), UseOverhead: none(), UseNetted: true, OverheadShared: SharedMCPToolDefs,
		OverheadNote: noticeInCount + " (one note line and a count line per collapsed run or cut subtree); the four MCP tool definitions it relies on (about 351 tokens) are charged to it as a per-session cost, as they are to B3 and B30",
		HookNeeds:    []string{"mcp:output"},
		Requires:     []string{CapMCPServer, CapRecoveryStore},
		Licence:      "Trove project", Note: "group A: MCP tools named in optimize.mcp_trim_tools (browser servers by default); an accessibility tree or a JSON document of at least 6,000 bytes loses hidden nodes and empty wrappers, keeps the first 3 and last 1 of each run of 6 or more similar siblings, and is cut below optimize.mcp_trim_max_depth (default 12); used only when at least 25% shorter; replaced with updatedToolOutput, which the hooks reference prefers to updatedMCPToolOutput (code.claude.com/docs/en/hooks, read 2026-12-13); stays in shadow until a probe sees a replaced MCP result reach the model; the agent's built-in web fetch cannot be changed; runs before B30, which leaves a trimmed output alone",
		Apply: []ApplyMethod{ApplyHook}, Checkpoints: cpTool, Guardrails: []string{gFetchBack},
		Agents: agents(claudeDoc, nope, nope, nope, "")},
	{ID: "C21", SwitchPoint: SwitchPerPrompt, Reads: []Read{ReadPrompt}, TextKept: TextKeptLabel,
		Origin: survey("row 36: Caveman (JetBrains blog; computingforgeeks); row 37: claude-token-efficient (computingforgeeks)"),
		Class:  ClassBehavior, Title: "Ask for a terse reply on question and explanation prompts, never on code-writing ones", Names: []string{"hook_terse_reply"},
		Layers: []Layer{LayerToolBoundary}, Route: RouteNative, Status: StatusBuilt, Effect: tierBehavior, NoSavingEstimate: true,
		Subscription: true, AddsText: true, Overhead: none(), UseOverhead: use(terseReplyTokens),
		OverheadNote: "two sentences asking for a short reply, as UserPromptSubmit additionalContext on each prompt labelled question (at most about 60 tokens with Claude Code's wrapper, estimated); it stays in the transcript, so every later request of the session carries it as cached input",
		Claims:       []Claim{{ResourceBehaviorRules, ownerTrove}}, Licence: "Trove project",
		Note:  "group B: off by default, explicit opt-in, shadow until a benchmark verdict; only on prompts labelled question, never fix, refactor, explore or other (a trigger can narrow that, not widen it); Trove's own text, written from the public descriptions only; measured per prompt against the per-call holdout (the output of the turn after it, against held-out prompts') and rolled back per prompt label; may come on mid-session (rule 5); on acts as shadow until a live check records that the text lands after the cached prefix (`trove hooks verify --prompt-context`); guardrail: failing tests right after",
		Apply: []ApplyMethod{ApplyHook}, Checkpoints: []Checkpoint{CheckpointPromptSubmit}, Guardrails: []string{gCodeTestsAfter}, Agents: claudeOnly()},
	{ID: "C22", SwitchPoint: SwitchPerPrompt, Reads: []Read{ReadPrompt}, TextKept: TextKeptLabel,
		Origin: survey("row 41: tokensave (docs.rs/crate/tokensave)"),
		Class:  ClassBehavior, Title: "Point the agent at the code index on exploration prompts",
		Layers: []Layer{LayerToolBoundary}, Route: RouteNative, Status: StatusCandidate, Effect: tierBehavior,
		Subscription: true, AddsText: true, OverheadNote: "the nudge on each prompt it is added to, to be declared as a per-use cost",
		Licence: "Trove project", Note: "group B: only once the code index (C32) exists; never blocks the agent's own exploration",
		Apply: []ApplyMethod{ApplyHook}, Checkpoints: []Checkpoint{CheckpointPromptSubmit}},
	{ID: "C23", SwitchPoint: SwitchUserAction, Reads: []Read{ReadToolOutput},
		Origin: survey("row 11: /rewind (Claude Code docs: prompt caching)"),
		Class:  ClassGuard, Title: "After several failed attempts at the same thing, suggest a rewind", Names: []string{"rewind_hint"},
		Layers: []Layer{LayerToolBoundary}, Route: RouteNative, Status: StatusBuilt, Effect: tierLossless,
		Subscription: true, Overhead: none(), Licence: "Trove project",
		Note:  "built (Phase 5.2): a press-Enter notice queued when hook_repeat_failure's streak reaches its mark, on or in shadow, and shown at the next task break; Enter dismisses it. No saving figure: a rewind's saving cannot be known (rule 9)",
		Apply: []ApplyMethod{ApplyHook}, Checkpoints: []Checkpoint{CheckpointPromptSubmit}, Agents: claudeOnly()},
	{ID: "C24", SwitchPoint: SwitchUserAction,
		Origin: survey("row 9: manual /compact at task boundaries (Claude Code docs: prompt caching and costs)"),
		Class:  ClassGuard, Title: "At a task break with a warm cache and a full context, offer a compact with a focus", Names: []string{"compact_now"},
		Layers: []Layer{LayerToolBoundary}, Route: RouteNative, Status: StatusBuilt, Effect: tierLossless,
		Subscription: true, Overhead: none(), Licence: "Trove project",
		Note:  "built (Phase 5.2): queued at the Stop hook when the context is over 60% and the cache is warm; Enter copies /compact with a focus built from the prompt label and the test outcome, never from text; saving estimated from the transcript's usage",
		Apply: []ApplyMethod{ApplyHook}, Checkpoints: []Checkpoint{CheckpointPreCompaction}, Agents: claudeOnly()},
	{ID: "C25", SwitchPoint: SwitchUserAction,
		Origin: survey("row 9: manual /compact at task boundaries; row 10: /clear between unrelated tasks (Claude Code docs: costs)"),
		Class:  ClassGuard, Title: "When resuming a large session after its cache expired, offer a clear instead of going on or compacting", Names: []string{"clear_instead"},
		Layers: []Layer{LayerToolBoundary}, Route: RouteNative, Status: StatusBuilt, Effect: tierLossless,
		Subscription: true, Overhead: none(), Licence: "Trove project",
		Note:  "built (Phase 5.2): from Claude Code's own SessionStart figures; Enter copies /clear (no summary: the queue holds no text); not offered while B21 is on for the session, which tells the user at the first prompt; withdrawn at the first prompt",
		Apply: []ApplyMethod{ApplyHook}, Checkpoints: []Checkpoint{CheckpointSessionStart}, Agents: claudeOnly()},
	{ID: "C26", SwitchPoint: SwitchUserAction, Reads: []Read{ReadPrompt}, TextKept: TextKeptLabel,
		Origin: survey("row 13: effort level and thinking budget; row 14: model choice per task (Claude Code docs: costs and prompt caching)"),
		Class:  ClassGuard, Title: "When the recent prompts were simple, offer a model or effort switch with its cache rebuild cost", Names: []string{"switch_model_effort"},
		Layers: []Layer{LayerToolBoundary}, Route: RouteNative, Status: StatusBuilt, Effect: tierLossless,
		Subscription: true, Overhead: none(), Licence: "Trove project",
		Note:  "built (Phase 5.2): after 3 prompts labelled confirm, run_tests or question; /model sonnet only with an API key (T3) on Opus, else /effort low; the notice states the estimated rebuild cost; no saving figure (rule 9)",
		Apply: []ApplyMethod{ApplyHook}, Checkpoints: []Checkpoint{CheckpointModelSwitch}, Agents: claudeOnly()},
	{ID: "C27", SwitchPoint: SwitchUserAction, Reads: []Read{ReadRepoFiles},
		Origin: survey("row 38: caveman-compress (dev.to, andrew-ooo); row 16: lean CLAUDE.md; row 15: skills instead of a long CLAUDE.md (Claude Code docs: costs); row 35: nadimtuhin claude-token-optimizer (dev.to, Phasu Yeneng; computingforgeeks; the survey says skip it)"),
		Class:  ClassBehavior, Title: "Offer a shorter CLAUDE.md written by rules (repeated lines, empty sections, blank runs), applied on Enter with an undo kept", Names: []string{"shrink_claude_md", "context_tidy"},
		Layers: []Layer{LayerInstructions}, Route: RouteConfig, Status: StatusBuilt, Effect: tierBehavior,
		Subscription: true, Overhead: none(), Licence: "Trove project",
		Note:  "built (Phase 5.2): the context_tidy fix, deletions only and no model call, offered once per session when the file is over 2,000 tokens; T2, never in --all; moving workflow sections into skills is not built; overlaps B10's context_slim and B16",
		Apply: []ApplyMethod{ApplyContextText}, Checkpoints: cpStart, Agents: claudeOnly()},
	{ID: "C28", SwitchPoint: SwitchSessionStart,
		Origin: survey("row 21: background token settings (Claude Code docs: costs)"),
		Class:  ClassConfig, Title: "Turn off background requests (prompt suggestions, session recap) in a repo whose sessions end near the usage limit", Names: []string{"repo_background_off"},
		Layers: []Layer{LayerConfig}, Route: RouteConfig, Status: StatusBuilt, Effect: tierBehavior,
		Subscription: true, Overhead: none(), Licence: "Trove project",
		Note:  "built (Phase 6.1): group D under Autopilot's repo-settings-v1; when 2 of the repo's last 3 sessions ended at 80% of the 5-hour or 90% of the weekly limit (measured, status line), promptSuggestionEnabled and awaySummaryEnabled are set to false in the repo's .claude/settings.local.json for the next session; taken back once none of the last 3 did; idle compaction is left alone; no saving figure (rule 9). The group C notice is C34",
		Apply: []ApplyMethod{ApplySetting}, Checkpoints: cpStart, Agents: claudeOnly()},
	{ID: "C34", SwitchPoint: SwitchUserAction,
		Origin: survey("row 21: background token settings (Claude Code docs: costs)"),
		Class:  ClassConfig, Title: "Near the usage limit, offer to turn off background requests (prompt suggestions, session recap)", Names: []string{"background_off"},
		Layers: []Layer{LayerConfig}, Route: RouteConfig, Status: StatusBuilt, Effect: tierBehavior,
		Subscription: true, Overhead: none(), Licence: "Trove project",
		Note:  "built (Phase 5.2): the group C notice of C28; the background_off fix sets promptSuggestionEnabled and awaySummaryEnabled to false in the user's settings on Enter, with undo; offered once per session at 80% of the 5-hour or 90% of the weekly limit; no saving figure (rule 9)",
		Apply: []ApplyMethod{ApplySetting}, Checkpoints: cpStart, Agents: claudeOnly()},
	{ID: "C29", SwitchPoint: SwitchSessionStart,
		Origin: survey("row 14: model choice per task (Claude Code docs: costs and prompt caching)"),
		Class:  ClassModelRouting, Title: "Choose the default model per repo, between sessions", Names: []string{"repo_model"},
		Layers: []Layer{LayerConfig}, Route: RouteConfig, Status: StatusBuilt, Effect: tierRouting,
		Overhead: none(), Licence: "Trove project",
		Note:  "built in shadow (Phase 6.1, repo-settings-v1): API key only; a repo whose main conversation runs mostly on Opus and whose prompts are mostly short follow-ups would get model = sonnet in its .claude/settings.local.json. It records what it would set and writes nothing until a benchmark verdict (T3); no saving figure (rule 9). The default effort per repo is C6",
		Apply: []ApplyMethod{ApplySetting}, Checkpoints: cpStart, Agents: claudeOnly()},
	{ID: "C30", SwitchPoint: SwitchPerRequestGateway, Reads: []Read{ReadRequest},
		Origin: survey("row 28: Tamp (sliday/tamp); row 29: Headroom (README, PyPI); row 30: Kompact (pypi.org/project/kompact); row 31: llmtrim (awesome-llm-token-optimization)"),
		Class:  ClassLossless, Title: "Compress each new tool result once: minify JSON, strip line-number prefixes, collapse repeats", Names: []string{"result_compactor"},
		Layers: []Layer{LayerRequest}, Route: RouteNative, Status: StatusBuilt, Effect: tierLossless,
		Gateway: true, Overhead: none(), OverheadNote: noticeInCount, Claims: gatewayClaim, Licence: "Trove project",
		Note:  "built (Phase 7.1): group E, API key only (the gateway refuses subscription logins; the plugin keeps it in shadow for any other login). A pure function of each tool-result text: JSON minified, a leading run of 20+ numbered lines stripped under a note naming the first and last line, groups of 2-8 lines repeated 3+ times counted; noise_normalizer keeps single repeated lines. A resent history gives the same bytes, so the cached prefix stays valid. Off by default; the user turns it on (shadow or on), Autopilot does not; the guardrail sets it back to shadow",
		Apply: []ApplyMethod{ApplyGateway}, Checkpoints: cpTool, Guardrails: rules(),
		Agents: []AgentSupport{claudeDoc, openCodeRequest}},
	{ID: "C31", SwitchPoint: SwitchPerRequestGateway, Reads: []Read{ReadRequest},
		Origin: survey("row 51: TOON (awesome-llm-token-optimization)"),
		Class:  ClassLossless, Title: "Re-encode uniform arrays of objects in new tool results in a compact table format", Names: []string{"json_tables"},
		Layers: []Layer{LayerRequest}, Route: RouteNative, Status: StatusBuilt, Effect: tierLossless,
		Gateway: true, Overhead: none(), OverheadNote: noticeInCount, Claims: gatewayClaim, Licence: "Trove project",
		Note:  "built (Phase 7.2): group E, API key only like C30. In a tool result that is one JSON document (1 KB or more), every array of 3+ objects with the same keys and only plain values becomes a table: keys once, one line per object, every key and cell a JSON value, so a row decodes as \"[\" + row + \"]\"; the document stays as minified JSON with \"@table N\" in the table's place, under a one-line note. Only when the result is at most 85% of the minified JSON. Trove's own encoding, from the public description of a table notation (MIT spec), no code read. A pure function of the text, so a resent history keeps the same bytes. Off by default; the user turns it on, Autopilot does not",
		Apply: []ApplyMethod{ApplyGateway}, Checkpoints: cpTool, Guardrails: rules(),
		Agents: []AgentSupport{claudeDoc, openCodeRequest}},
	{ID: "C33", SwitchPoint: SwitchPerRequestGateway, Reads: []Read{ReadRequest}, Prefix: true,
		Origin: survey("row 6: context editing, tool-result clearing (Anthropic docs: context editing); row 7: the same page's thinking-block clearing, built as B29"),
		Class:  ClassBehavior, Title: "Clear old tool results with context editing past a large trigger", Names: []string{"tool_clear"},
		Layers: []Layer{LayerRequest}, Route: RouteNative, Status: StatusPartial, Effect: tierBehavior, NoSavingEstimate: true,
		Gateway: true, Overhead: none(), Claims: gatewayClaim, Licence: "Trove project",
		OverheadNote: "a context_management request parameter, no text; every time the cleared set grows the cache after the first newly cleared result is written again, which its estimate charges",
		Note:         "shadow only (Phase 7.3): gateway only (API key); clear_tool_uses_20250919 with trigger 150k input tokens, keep 5 tool uses, clear_at_least 50k (placeholders; beta context-management-2025-06-27, platform.claude.com/docs/en/build-with-claude/context-editing, read 2026-12-13, 40% verbatim). Never over an existing context_management field. Each request records the results it would clear and the cache it would rewrite (estimated), assuming the server recomputes the cleared set every request, the cautious reading; weighed like B29 and shown in trove report. It cannot run on: pin.go turns on into shadow until the response's applied edits are checked",
		Apply:        []ApplyMethod{ApplyGateway}, Checkpoints: cpRequest, Guardrails: rules(), Agents: []AgentSupport{claudeDoc}},
	{ID: "C32", SwitchPoint: SwitchSessionStart, Reads: []Read{ReadRepoFiles},
		Origin: survey("rows 39-46, 49: Token Savior, code-review-graph, tokensave, codebase-memory-mcp, jCodeMunch, claude-context, LeanKG, Aider repo map, Stacklit (computingforgeeks; botmonster.com; docs.rs; arXiv 2603.27277; VirtusLab; aider.chat; GitHub); row 18: code intelligence (LSP) plugins (Claude Code docs: costs and prompt caching)"),
		Class:  ClassLossless, Title: "A local symbol index with a small MCP tool set, registered only where it pays",
		Layers: []Layer{LayerToolBoundary}, Route: RouteNative, Status: StatusCandidate, Effect: tierLossless,
		Subscription: true, AddsText: true, OverheadNote: "its tool definitions go into every request; about 3 tools, measured when built",
		Requires: []string{CapMCPServer}, Claims: []Claim{{ResourceCodeNav, ownerTrove}}, Licence: "Trove project",
		Note:  "plan Phase 8: needs a rule 7 decision before it is built (an index of symbols and paths is more than metadata); for large, typed repos",
		Apply: []ApplyMethod{ApplySetting}, Checkpoints: []Checkpoint{CheckpointSessionStart, CheckpointToolCall}},

	// ---- Other people's tools ------------------------------------------------
	{ID: "W1", SwitchPoint: SwitchSessionStart, Reads: []Read{ReadToolInput, ReadToolOutput}, Origin: alsoSurvey("RTK: "+urlRTK, "row 23"),
		Class: ClassRecoverable, Title: "RTK: rewrite shell commands so their output is smaller", Names: []string{"rtk"},
		Layers: []Layer{LayerToolBoundary}, Route: RouteWrap, Status: StatusWrapped, Effect: tierBehavior,
		Subscription: true, OverheadNote: "declared in its manifest (`trove external show rtk`)",
		Claims:  []Claim{{ResourceShellCompressor, "rtk"}},
		Licence: "Apache-2.0 (Apache-only build); BUSL-1.1 in the default build", Source: urlRTK,
		Note:  "Trove installs only the Apache-only build at a pinned tag",
		Apply: []ApplyMethod{ApplyWrappedTool, ApplyHook}, Checkpoints: cpTool, Guardrails: rules(gNetCost), Agents: []AgentSupport{claudeDoc}},
	{ID: "W2", SwitchPoint: SwitchSessionStart, Reads: []Read{ReadRepoFiles}, Origin: alsoSurvey("token-savior: "+urlSavior, "row 39"),
		Class: ClassRecoverable, Title: "token-savior: MCP server for code navigation", Names: []string{"token-savior"},
		Layers: []Layer{LayerToolBoundary}, Route: RouteWrap, Status: StatusWrapped, Effect: tierBehavior,
		Subscription: true, AddsText: true, OverheadNote: "declared in its manifest (`trove external show token-savior`)",
		Claims:  []Claim{{ResourceCodeNav, "token-savior"}},
		Licence: "MIT", Source: urlSavior, Note: "its benchmark is self-reported and its harness is not public",
		Apply: []ApplyMethod{ApplyWrappedTool}, Checkpoints: []Checkpoint{CheckpointSessionStart, CheckpointToolCall}, Guardrails: rules(gNetCost),
		Agents: []AgentSupport{claudeDoc}},
	{ID: "W3", SwitchPoint: SwitchSessionStart, Origin: OriginTrove,
		Class: ClassBehavior, Title: "terse-rules: a short rules block", Names: []string{"terse-rules"},
		Layers: []Layer{LayerInstructions}, Route: RouteWrap, Status: StatusWrapped, Effect: tierBehavior,
		Subscription: true, AddsText: true, OverheadNote: "declared in its manifest (`trove external show terse-rules`)",
		Claims: []Claim{{ResourceBehaviorRules, "terse-rules"}}, Licence: "Trove project",
		Apply: []ApplyMethod{ApplyWrappedTool, ApplyContextText}, Checkpoints: cpStart, Guardrails: rules(gNetCost), Agents: []AgentSupport{claudeDoc}},
	{ID: "W4", SwitchPoint: SwitchSessionStart, Origin: alsoSurvey("Caveman: "+urlCaveman, "row 36"),
		Class: ClassBehavior, Title: "Caveman: a skill that makes replies terse", Names: []string{"caveman"},
		Layers: []Layer{LayerInstructions}, Route: RouteWrap, Status: StatusWrapped, Effect: tierBehavior,
		Subscription: true, AddsText: true, OverheadNote: "counted from the rules block it adds (`trove external show caveman`)",
		Claims:  []Claim{{ResourceBehaviorRules, "caveman"}},
		Licence: "Apache-2.0 (the skill text at v4.1.0)", Source: urlCaveman,
		Note:  "wraps its skill text at a pinned tag only, never its proxy, CLI or Auto mode; \"Caveman\" is that project's trademark",
		Apply: []ApplyMethod{ApplyWrappedTool, ApplyContextText}, Checkpoints: cpStart, Guardrails: rules(gNetCost), Agents: []AgentSupport{claudeDoc}},
	{ID: "W5", SwitchPoint: SwitchPerRequestGateway, Reads: []Read{ReadRequest, ReadToolOutput}, Origin: alsoSurvey("Headroom: "+urlHeadroom, "row 29"),
		Class: ClassRecoverable, Title: "Headroom: compress tool output, logs and files", Names: []string{"headroom"},
		Layers: []Layer{LayerRequest, LayerToolBoundary}, Route: RouteIdeas, Status: StatusReference,
		Claims:  []Claim{{ResourceBaseURL, "headroom"}},
		Licence: "Apache-2.0", Source: urlHeadroom,
		Note:  "its proxy and `headroom wrap` claim the agent's API endpoint, so they are never chained with Trove's gateway; its Python library (`compress()`, in a custom agent's own code) and MCP server do not, and Trove does not install them. It has no CLI that shortens Bash output without its proxy, and its usage beacon is on by default (verified 2026-11-18)",
		Apply: []ApplyMethod{ApplyGateway}, Checkpoints: cpRequest},
	{ID: "W6", SwitchPoint: SwitchPerRequestGateway, Reads: []Read{ReadRequest}, Origin: alsoSurvey("LLMLingua: "+urlLLMLingua, "row 50"),
		Class: ClassBehavior, Title: "LLMLingua: prompt compression with a model", Names: []string{"llmlingua"},
		Layers: []Layer{LayerRequest}, Route: RouteIdeas, Status: StatusReference,
		Licence: "MIT", Source: urlLLMLingua, Note: "Python and a model; prompt-level compression is not Autopilot-eligible",
		Apply: []ApplyMethod{ApplyGateway}, Checkpoints: cpRequest},
	{ID: "W7", SwitchPoint: SwitchPerRequestGateway, Reads: []Read{ReadRequest}, Origin: "SuperCompress: " + urlSuperComp,
		Class: ClassBehavior, Title: "SuperCompress: query-aware context compression, hosted", Names: []string{"supercompress"},
		Layers: []Layer{LayerRequest}, Route: RouteNone, Status: StatusExcluded,
		Licence: "MIT repository; the hosted API receives your text", Source: urlSuperComp,
		Note:  "it sends your prompts off the machine, which PRINCIPLES.md rule 1 does not allow (name match not fully verified)",
		Apply: []ApplyMethod{ApplyGateway}, Checkpoints: cpRequest},
	{ID: "W8", Origin: alsoSurvey("ccusage: "+urlCCUsage, "row 73"),
		Class: ClassConfig, Title: "ccusage: usage analysis from local logs", Names: []string{"ccusage"},
		Layers: []Layer{LayerConfig}, Route: RouteIdeas, Status: StatusReference,
		Licence: "MIT", Source: urlCCUsage, Note: "`trove logs` and `trove report` already do this"},
	{ID: "W9", SwitchPoint: SwitchSessionStart, Origin: "Ponytail: " + urlPonytail,
		Class: ClassBehavior, Title: "Ponytail: rules that make the agent write less code", Names: []string{"ponytail"},
		Layers: []Layer{LayerInstructions}, Route: RouteWrap, Status: StatusWrapped, Effect: tierBehavior,
		Subscription: true, AddsText: true, OverheadNote: "counted from the rules block it adds (`trove external show ponytail`)",
		Claims:  []Claim{{ResourceBehaviorRules, "ponytail"}},
		Licence: "MIT", Source: urlPonytail,
		Note:  "wraps its AGENTS.md rules text at a pinned tag only, never its plugin, skill or hooks",
		Apply: []ApplyMethod{ApplyWrappedTool, ApplyContextText}, Checkpoints: cpStart, Guardrails: rules(gNetCost), Agents: []AgentSupport{claudeDoc}},
	{ID: "W10", SwitchPoint: SwitchSessionStart, Reads: []Read{ReadToolInput, ReadToolOutput}, Origin: "ZTK: " + urlZTK,
		Class: ClassRecoverable, Title: "ZTK: rewrite shell commands so their output is smaller", Names: []string{"ztk"},
		Layers: []Layer{LayerToolBoundary}, Route: RouteWrap, Status: StatusWrapped, Effect: tierBehavior,
		Subscription: true, OverheadNote: "declared in its manifest (`trove external show ztk`)",
		Claims:  []Claim{{ResourceShellCompressor, "ztk"}},
		Licence: "MIT", Source: urlZTK,
		Note:  "Trove writes its PreToolUse Bash hook itself at a pinned version and never runs `ztk init`",
		Apply: []ApplyMethod{ApplyWrappedTool, ApplyHook}, Checkpoints: cpTool, Guardrails: rules(gNetCost), Agents: []AgentSupport{claudeDoc}},
	// ---- From the owner's tool survey (2026-12-09): excluded (group F) and reference (group G) ----
	{ID: "W11", Origin: survey("row 54: claude-mem; row 55: Mem0; row 57: agentmemory (agentmemory comparison; mem0.ai; computingforgeeks)"),
		Class: ClassBehavior, Title: "Persistent memory: store conversation facts and retrieve them in later sessions",
		Layers: []Layer{LayerInstructions}, Route: RouteNone, Status: StatusExcluded,
		Licence: "not checked", Note: "needs conversation content stored; rule 7"},
	{ID: "W12", Origin: survey("row 65: semantic response caching; rows 59-62: LiteLLM, Portkey, Bifrost, Helicone (dev.to; braintrust.dev)"),
		Class: ClassBehavior, Title: "Semantic response cache: answer a similar request with a stored reply",
		Layers: []Layer{LayerRequest}, Route: RouteNone, Status: StatusExcluded,
		Licence: "not checked", Note: "needs conversation content stored; rule 7"},
	{ID: "W13", Origin: survey("row 4: programmatic tool calling (Anthropic advanced tool use)"),
		Class: ClassLossless, Title: "Programmatic tool calling: the model writes code that calls tools in a sandbox",
		Layers: []Layer{LayerProvider}, Route: RouteIdeas, Status: StatusReference,
		Licence: "not checked", Note: "does not apply inside a Claude Code session"},
	{ID: "W14", Origin: survey("row 5: dynamic filtering for web search and fetch (mintlify.com summary)"),
		Class: ClassRecoverable, Title: "Dynamic filtering of web search and fetch results",
		Layers: []Layer{LayerProvider}, Route: RouteIdeas, Status: StatusReference,
		Licence: "not checked", Note: "does not apply inside a Claude Code session"},
	{ID: "W15", Origin: survey("row 19: Message Batches API (Anthropic docs: batch processing)"),
		Class: ClassConfig, Title: "Batch requests at half price, answered asynchronously",
		Layers: []Layer{LayerProvider}, Route: RouteIdeas, Status: StatusReference,
		Licence: "not checked", Note: "does not apply inside a Claude Code session"},
	{ID: "W16", Origin: survey("row 47: Repomix; row 48: code2prompt (repomix docs; awesome-llm-token-optimization)"),
		Class: ClassRecoverable, Title: "Pack a repository into one prompt",
		Layers: []Layer{LayerInstructions}, Route: RouteIdeas, Status: StatusReference,
		Licence: "not checked", Note: "does not apply inside a Claude Code session"},
	{ID: "W17", Origin: survey("row 52: OpenProvence (awesome-llm-token-optimization)"),
		Class: ClassBehavior, Title: "Prune off-topic sentences from retrieved documents",
		Layers: []Layer{LayerRequest}, Route: RouteIdeas, Status: StatusReference,
		Licence: "not checked", Note: "does not apply inside a Claude Code session"},
	{ID: "W18", Origin: survey("row 56: Letta (agentmemory comparison; Letta forum)"),
		Class: ClassBehavior, Title: "A stateful agent framework that pages context out and back in",
		Layers: []Layer{LayerRequest}, Route: RouteIdeas, Status: StatusReference,
		Licence: "not checked", Note: "does not apply inside a Claude Code session"},
	{ID: "W19", Origin: survey("rows 59-63: LiteLLM, Portkey, Bifrost, Helicone, OpenRouter as gateways (braintrust.dev; dev.to; awesome-llm-token-optimization)"),
		Class: ClassModelRouting, Title: "Multi-provider gateways with budgets, routing and fallbacks",
		Layers: []Layer{LayerRequest}, Route: RouteIdeas, Status: StatusReference,
		Licence: "not checked", Note: "does not apply inside a Claude Code session: Trove's own gateway already covers routing, and a second one would claim the agent's endpoint"},
	{ID: "W20", Origin: survey("row 71: vLLM, SGLang, LMCache, kvpress (awesome-llm-token-optimization)"),
		Class: ClassCacheControl, Title: "KV-cache reuse and compression for self-hosted models",
		Layers: []Layer{LayerProvider}, Route: RouteIdeas, Status: StatusReference,
		Licence: "not checked", Note: "does not apply inside a Claude Code session"},
	{ID: "W21", Origin: survey("row 20: token-efficient tool use, Claude 3.7 beta (Anthropic: token-saving updates)"),
		Class: ClassLossless, Title: "Token-efficient tool use: a beta header for cheaper tool-call output on one older model",
		Layers: []Layer{LayerRequest}, Route: RouteIdeas, Status: StatusReference,
		Licence: "not checked", Note: "does not apply inside a Claude Code session: tied to Claude 3.7 Sonnet and its beta header"},
	{ID: "W22", SwitchPoint: SwitchPerRequestGateway, Reads: []Read{ReadRequest}, Origin: survey("row 53: PromptThrift MCP (dev.to, Phasu Yeneng; Thoughtworks radar)"),
		Class: ClassBehavior, Title: "PromptThrift: compress conversation history with a local model",
		Layers: []Layer{LayerRequest}, Route: RouteIdeas, Status: StatusReference,
		Licence: "not checked", Note: "rewrites history, so it breaks cached prefixes (rule 5); like W6, not for agent sessions",
		Apply: []ApplyMethod{ApplyGateway}, Checkpoints: cpRequest},
	{ID: "W23", Origin: survey("row 69: free-claude-code (deployhq.com)"),
		Class: ClassModelRouting, Title: "free-claude-code: run the agent against other providers' models",
		Layers: []Layer{LayerRequest}, Route: RouteNone, Status: StatusExcluded,
		Licence: "AGPL (per the survey)", Note: "AGPL code, and it moves the agent to another provider's models; Trove forwards only to the provider the user configured and never substitutes one"},
	{ID: "W24", Origin: survey("row 72: /usage, /context and status line (Claude Code docs: costs); row 74: Claude-Code-Usage-Monitor (deployhq.com); row 75: claude-usage, cc-token-usage, agenttrace (deployhq.com; docs.rs); row 77: OpenTelemetry export, Langfuse, LiteLLM spend tracking, tokencost (Claude Code docs: costs)"),
		Class: ClassConfig, Title: "Usage measurement: built-in usage views, monitors, dashboards and telemetry export",
		Layers: []Layer{LayerProvider}, Route: RouteIdeas, Status: StatusReference,
		Licence: "not checked", Note: "`trove report`, `trove logs` and `trove status` already measure this; Trove reads the status line's fields as signals"},
}
