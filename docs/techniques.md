# Techniques: one list, one order, one way to combine them

Status: **inventory and plan, organised by tier** (updated 2026-11-18). It lists every token-saving technique Trove
has, could build, or could wrap; says where each one acts, how Trove would get it, and what it conflicts with; and sets
the rules for making them work together. Every external fact is marked with a source key (see "What was verified"),
and anything not verified is marked. Checked 2026-11-13.

## Three tiers: how much proof a technique needs

Every technique is in one of three tiers, by what it changes. The registry (`internal/technique/registry.go`) assigns the
tier from the technique's class and refuses an optimizer whose declared tier disagrees.

- **T1 Safe** (lossless or recoverable transforms, config overhead, cache control, guards): deterministic, with a
  visible diff, lossless or recoverable, and checked mechanically. Shadow first, then a session A/B. Autopilot may
  promote one after a shadow run and an A/B verdict.
- **T2 Behavioural** (instructions that ask the model to act differently: rule sets, verbosity steering): T1's rules,
  plus its per-request overhead is charged, the test-pass guardrail is on, a confounder tag is recorded, and the user
  opts in explicitly. Autopilot only after a benchmark verdict, and off by default.
- **T3 Routing** (which model, effort or agent does the work: model routing, effort, subagent routing, local offload):
  T2's rules, plus the cache-stickiness rule, a benchmark verdict per agent and model family, and the strictest
  rollback threshold. The gateway never sees subscription logins.

All tiers: measured on the real bill, undoable, and each records which quality signals were checked. Techniques that
change the model's behaviour or the model itself are not "out of scope"; they are T2 or T3, with the proof that tier
needs. Autopilot's trial thresholds per tier come from the benchmark once a study is published
(`internal/autopilot/thresholds.toml`, see [autopilot-eligibility.md](autopilot-eligibility.md)).

## Why this exists

"All the techniques should work together" is a composition problem, not a code-import problem. Techniques act at
different layers, some touch the cached prompt, some overlap, and two good ones can cost more together than apart.
Before choosing where code comes from, each technique needs the same few facts written down. This table is that.

## Routes: where a technique comes from

| Route | What it means | When to use it | Limits |
|---|---|---|---|
| **native** | Trove implements it in Go, in the optimizer engine, hooks or gateway | It must compose inside the request or tool path; it needs deterministic output (rule 5) | Most work |
| **config** | Trove sets a documented setting or environment variable of the agent, with a diff and an undo (`trove fix`, `trove settings`) | The agent already offers the control; works for subscription users | Only what the agent documents; applies at session start |
| **wrap** | Another project's tool, installed and judged by `trove external`, with the user's approval | The tool lives outside the request path (shell output, an MCP server, a rules block) | Needs its own runtime; Trove can detect conflicts but not control the tool's inside |
| **vendor** | Copy a small piece of someone else's code into this repository | Only a Go file under a permissive license, with attribution | You own it afterwards. Python or Rust cannot go into a pure-Go, no-cgo binary |

### Licence and provenance rules

1. Vendor or port only from MIT or Apache-2.0 sources, and keep the notice (`NOTICE` or a header comment naming
   source, version and licence). Never from GPL, AGPL, BUSL-1.1 or any source-available licence, or from anything whose
   licence is unclear or mixed.
2. A closed or hosted product is never copied. Rule 11 forbids reverse engineering. Public documentation and published
   benchmarks are for ideas only.
3. A hosted service that receives prompt or code text is out: rule 1 allows no other outbound call.
4. Pin a version and record where it was verified, as `trove external show` does.
5. Names: no "Claude", "Anthropic", "Codex" or "OpenAI" in any name we ship (rule 13). Other projects' names may be
   used as plain text; "Caveman" is that project's trademark, so it is never ours.
6. Techniques that need a model call of their own count that cost as overhead (rule 15).

## The layers, in the order they act

1. **Config** (before a session): settings and environment variables the agent reads at start.
2. **Instructions** (start of a session): rules text, skills, subagent definitions, output styles.
3. **Tool boundary** (during a session): hooks that rewrite a tool call or its output; MCP tools.
4. **Request** (the gateway): the API request body and its cache layout. API-key traffic only (rules 3 and 10).
5. **Provider**: caching and billing, which Trove observes but does not control.

A technique at an earlier layer cannot be undone by a later one, and every change at layers 3 and 4 can change bytes
the provider has cached. That is why layers 3 and 4 are session-pinned and deterministic.

## The matrix

"Prefix" means the technique can change bytes that are already part of the cached prompt. "Subscription" means it works
for a user with a Claude.ai login (no gateway). "Proxy" in the Route column means it needs the gateway.

The last seven columns come from the registry (`internal/technique`), and a test keeps them equal to it:

- **Agents**: per agent, `tested` where [supported-agents.md](supported-agents.md) records a real run with the technique
  on, `documented` where it was built from the agent's documentation and not run there yet, `none` where the agent's
  adapter cannot express it. The only recorded run is `launch-3` (Claude Code 2.1.319, 2026-11-18; its files are in the private
  benchmark lab, usetrove/trove-data), so only what launch-3 had on is tested. Codex, Cursor and Gemini CLI follow their hook adapters; OpenCode follows
  [opencode.md](opencode.md). A dash means nothing runs it yet.
- **Apply**: how it reaches the agent: `hook`, `setting`, `subagent_file`, `context_text`, `wrapped_tool` or `gateway`.
- **Checkpoint**: when in a session it acts: `session_start`, `prompt_submit`, `pre_compaction`, `subagent_spawn`,
  `tool_call`, or `model_switch` (Claude Code's `PreModelSwitch`, used only by B22). A hook technique's checkpoints
  are the events its handlers are wired to in the plugin's `hooks.json`; a test checks them. W8 reads logs after a
  session and has none.
- **Guardrails**: the rules in `guardrail_events` that can roll it back. Gateway-pinned optimizers and third-party
  tools are judged by `retries`, `tool_errors`, `turn_inflation` and `refetch`; the rest are each hook's own rules.
  A technique's benchmark prior is not repeated here: `technique.PriorOf` reads it from
  `internal/experiment/priors.toml` by name.
- **Switch**: when it may be switched on or off (rule 5). `per_call` and `per_prompt` may switch mid-session, so
  `technique.Check` refuses one that can change the cached prompt, acts at any layer but the tool boundary or
  instructions, or acts at session start. `user_action` acts only when the user does something (a model switch, a
  `/compact`). `session_start` is fixed when a session starts. `per_request_gateway` acts on each API request in the
  gateway and is switched at session boundaries; Check refuses it without an API key and the gateway (rule 3). B1
  and B3 run in the hooks and the gateway, so they switch at session start. Today every technique is still pinned
  per session; per-call switching is not built yet.
- **Reads**: what it reads in memory beyond sizes, counts and hashes (a dash means metadata only): `tool_output`,
  `tool_input`, `prompt`, `reply` (the model's replies), `repo_files` or `request`. A technique that reads the prompt
  or replies declares what it keeps of them, `label` (a label derived from the text, or nothing) or `recovery_store`
  (text only in the opt-in local recovery store, rule 7's exception); Check refuses one that declares neither.
- **Origin**: where the idea came from, `trove` or the source tool and the public page it was read from. Ideas from
  other tools are taken from their public description only, never their code (rules 11 and 13).

### Already built

| ID | Technique | Layer | Route | Prefix | Subscription | Notes | Agents | Apply | Checkpoint | Guardrails | Switch | Reads | Origin |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| B1 | `noise_normalizer`: strip colour codes, progress frames, repeated blank lines | tool boundary, request | native | no (new results only) | yes (hook) | lossless; Autopilot-eligible | claude_code 2.1.319: tested; codex: none; cursor: none; gemini: documented; opencode: documented | `hook`, `gateway` | `tool_call` | `retries`, `tool_errors`, `turn_inflation`, `refetch`, `redo_rate`, `task_cost` | `session_start` | `tool_output` | trove |
| B2 | `duplicate_result_collapser`: replace a repeated identical tool result with a pointer | request | native | no, deterministic | no (gateway) | lossless; Autopilot-eligible | claude_code 2.1.319: tested; opencode 2.0.0+: documented | `gateway` | `tool_call` | `retries`, `tool_errors`, `turn_inflation`, `refetch`, `redo_rate`, `task_cost` | `per_request_gateway` | `request` | trove |
| B3 | `output_trimmer`: keep failures and the first and last lines of long test and build output | tool boundary, request | native | no | yes (hook, Bash only) | recoverable: full text kept locally; needs the MCP server and recovery store. An Autopilot **trial candidate** (policy v3), never promoted from shadow evidence alone; its marker is netted in its estimate and the 351 tokens of MCP tool definitions are charged to it per session | claude_code 2.1.319: tested; codex: none; cursor: none; gemini: documented; opencode: documented | `hook`, `gateway` | `tool_call` | `retries`, `tool_errors`, `turn_inflation`, `refetch`, `redo_rate`, `task_cost`, `hook_fetch_back`, `hook_net_value` | `session_start` | `tool_output` | trove |
| B4 | `volatile_prefix_mover`: move changing lines out of the stable prompt | request | native | **yes** | no | custom agents only | claude_code: none; opencode 2.0.0+: documented | `gateway` | `prompt_submit`, `tool_call` | `retries`, `tool_errors`, `turn_inflation`, `refetch`, `redo_rate`, `task_cost` | `per_request_gateway` | `request` | trove |
| B5 | `cache_breakpoints`: place cache markers on the final layout | request | native | **yes** | no | custom agents only; at most 3 of the 4 allowed | claude_code: none; opencode 2.0.0+: documented | `gateway` | `prompt_submit`, `tool_call` | `retries`, `tool_errors`, `turn_inflation`, `refetch`, `redo_rate`, `task_cost` | `per_request_gateway` | `request` | trove |
| B6 | `hook_repeat_read`: deny a repeat read of an unchanged file | tool boundary | native | no | yes | S7 `PreToolUse` deny; trial candidate (policy v2 and v3) | claude_code 2.1.319: tested; codex: none; cursor: documented; gemini: documented; opencode: none | `hook` | `tool_call` | `hook_reread`, `hook_net_value` | `per_call` | `tool_input`, `repo_files` | trove |
| B7 | `hook_read_limit`: add `limit: 400` to a large read | tool boundary | native | no | yes | needs `updatedInput` (S7); it replaces the whole input; trial candidate (policy v3), guardrail `hook_extra_read` | claude_code 2.1.319: tested; codex: none; cursor: none; gemini: none; opencode: documented | `hook` | `tool_call` | `hook_extra_read` | `per_call` | `tool_input`, `repo_files` | trove |
| B8 | `hook_large_output`: hint to use `trove_run` for known-noisy commands | tool boundary | native | no | yes | needs the MCP server; trial candidate (policy v3), guardrail `hook_unused_advice` | claude_code 2.1.319: tested; codex: documented; cursor: none; gemini: none | `hook` | `tool_call` | `hook_unused_advice` | `per_call` | `tool_input` | trove |
| B15 | `hook_quiet_commands`: add one output-quieting flag to an allowlisted command | tool boundary | native | no | yes | rewrites the Bash command like RTK and ZTK do, so it holds the shell-compressor slot and is refused beside them (one owner per Bash call, plan 9.1); trial candidate (policy v2 and v3) | claude_code 2.1.319: tested; codex: documented; cursor: documented; gemini: documented; opencode: documented | `hook` | `tool_call` | `hook_rerun` | `per_call` | `tool_input` | trove |
| B17 | `hook_output_dedup`: replace a Bash, Grep or Glob output identical to one earlier in the session with a pointer | tool boundary | native | no | yes | recoverable: the repeat is kept locally and fetchable; needs the MCP server and recovery store (charged its 351 tokens of tool definitions per session); no time-based expiry, forgotten on compaction; guardrail `hook_fetch_back`; Read waits for its probe; not Autopilot-eligible; added 2026-11-17 (plan 5.1) | claude_code 2.1.319: tested; codex: none; cursor: none; gemini: documented | `hook` | `tool_call` | `hook_fetch_back`, `hook_net_value` | `per_call` | `tool_output` | trove |
| B18 | `hook_read_outline`: replace a very large full Read of a source file with its outline | tool boundary | native | no | yes | recoverable: the full text is kept locally and fetchable, and a second full Read goes through; needs the MCP server and recovery store (charged its 351 tokens of tool definitions per session); shadow until a live probe sees Read honour `updatedToolOutput`; guardrail `hook_extra_read`; not Autopilot-eligible; added 2026-11-17 (plan 5.2) | claude_code 2.1.319: tested; codex: none; cursor: none; gemini: none | `hook` | `tool_call` | `hook_extra_read` | `per_call` | `tool_input`, `tool_output` | trove |
| B30 | `hook_output_preview`: replace a long Bash, PowerShell, Grep or MCP tool output with a short preview (first and last lines, errors, warnings, exit status and summary lines) | tool boundary | native | no | yes | recoverable: the whole output is kept locally and `trove_fetch_full` returns it; needs the MCP server and recovery store (charged its 351 tokens of tool definitions per session); the preview is at most 2,000 bytes, no larger than Claude Code's own preview, and output past the agent's inline limit (Bash 30,000 characters, MCP 50,000) is left to the agent; errors, Read, Glob, Trove's own tools and anything in `optimize.preview_passthrough` pass through; fetch-backs are charged against its saving (net); guardrail `hook_fetch_back` at the trimmer's stricter limit; MCP stays in shadow until a live probe sees MCP honour `updatedToolOutput`; not Autopilot-eligible; added 2026-11-25 | claude_code: documented; codex: none; cursor: none; gemini: documented | `hook` | `tool_call` | `hook_fetch_back`, `hook_net_value` | `per_call` | `tool_output` | trove |
| B9 | MCP tools `trove_read`, `trove_search`, `trove_run`, `trove_fetch_full` | tool boundary | native | no | yes | tool definitions are added to every request: an overhead (rule 15) | claude_code: documented | `setting` | `session_start`, `tool_call` | — | `session_start` | `tool_input`, `tool_output`, `repo_files` | trove |
| B10 | `trove fix`: `mcp_prune`, `context_slim`, `cache_breaker_fix`, `model_default`, `retyped_command` | config | config | no | yes | diff and undo | claude_code: documented; codex: documented | `setting`, `context_text` | `session_start` | — | `session_start` | `tool_input`, `repo_files` | trove |
| B16 | `trove fix` `context_slim_generic`: remove generic overview or boilerplate sections of a context file that duplicate nothing (T2, behavioural) | config | config | no | yes | split from `context_slim` on 2026-11-17, which now removes only provable duplicates; suggestion only, never in `--all` | claude_code: documented | `context_text` | `session_start` | — | `session_start` | `repo_files` | trove |
| B19 | `trove fix` `mcp_snippet`: add the MCP tool-preference snippet (`trove mcp snippet`) to the project's CLAUDE.md (T2, behavioural) | instructions | config | no | yes | about 70 tokens (estimated) on every request, charged; offered only when the MCP server is registered; applied by id with consent, never in `--all`; `trove fix` shows adoption before and after and the per-session overhead; added 2026-11-17 (plan 5.5) | claude_code: documented | `context_text` | `session_start` | — | `session_start` | `repo_files` | trove |
| B20 | `verbosity_steer`: ask for shorter replies with a fixed note appended after the last byte of the system prompt (T2, behavioural) | request | native | no, appended after every existing byte | no (gateway) | at most about 85 tokens (estimated) on every request, charged; levels `concise` and `terse` (`optimize.verbosity`), pinned per session; Anthropic Messages only; shares the brevity-rules slot with W3, W4 and W9; added 2026-11-17 (plan 6.4) | claude_code 2.1.319: tested | `gateway` | `prompt_submit`, `tool_call` | `retries`, `tool_errors`, `turn_inflation`, `refetch`, `redo_rate`, `task_cost` | `per_request_gateway` | `request` | trove |
| B21 | `hook_cold_resume`: warn, or ask once, before a prompt that would write a large session's whole context to the cache again because the cache expired (T1, guard) | tool boundary (`UserPromptSubmit`) | native | no, changes no request | yes | off by default and never promoted by Autopilot; `optimize.cold_resume_action` = `warn` or `ask`, from 150,000 tokens or 3% of the weekly limit (estimated); `ask` stops only the first prompt after a cold `--resume`, once per session, and acts as `warn` until a live check or the user's own session records that it can block a typed prompt and tell `claude -p` apart; nothing reaches the model unless the user pastes the resume note (at most about 450 tokens, once); guardrail `cold_resume_override`; added 2026-11-23 | claude_code: documented; codex: none; cursor: none; gemini: none | `hook` | `prompt_submit` | `cold_resume_override` | `per_prompt` | `prompt`, `reply` (keeps `label`) | trove |
| B22 | `hook_model_switch`: add the estimated cost of rebuilding a large, warm context on the new model to Claude Code's own switch confirmation (T1, guard) | tool boundary (`PreModelSwitch`) | native | no, changes no request | yes | off by default, never promoted by Autopilot; a `systemMessage` only, never `allow`, `deny` or `ask`, so Claude Code's confirmation decides and a switch is never blocked; same thresholds as B21; at most about 120 tokens per warning if it reaches the model (not documented); outcome from `PostModelSwitch`; guardrail `model_switch_override`; opusplan toggles are a report finding instead; added 2026-11-24 | claude_code: documented; codex: none; cursor: none; gemini: none | `hook` | `model_switch` | `model_switch_override` | `user_action` | — | trove |
| B23 | `hook_cold_compact`: stop a manual `/compact` once when the cache has expired and the history is large, since it would be reprocessed as uncached input (T1, guard) | tool boundary (`PreCompact`, manual) | native | no, changes no request | yes | off by default, never promoted by Autopilot; exit 2 with the cost and the resume note on stderr; the second `/compact` goes through; never blocks auto compaction; guardrail `cold_compact_override`; added 2026-11-24 | claude_code: documented; codex: none; cursor: none; gemini: none | `hook` | `pre_compaction` | `cold_compact_override` | `user_action` | `prompt`, `reply` (keeps `label`) | trove |
| B24 | `hook_routine_steer`: on a routine prompt (a confirmation, "continue", "run the tests", "commit"), add "Answer directly without deliberating." as `UserPromptSubmit` additionalContext, to cut thinking on turns that need none (T2, behavioural) | tool boundary (`UserPromptSubmit`) | native | no, the text goes beside the new prompt at the end of the conversation (pending a live check) | yes | off by default, explicit opt-in, never promoted by Autopilot; at most about 30 tokens (estimated) per steered prompt, charged, and carried by every later request as cached input; Claude Opus 5.5 only, never Haiku 5.5, Fable 5.2 or an unknown model; shadow first, then a session A/B trial (`trove autopilot trial hook_routine_steer`) that waits on `trove hooks verify --prompt-context`; guardrails test failure rate, turns per session and re-prompts; outcome thinking tokens per routine turn (measured) and its share of the plan limits (estimated); see [hooks.md](hooks.md#routine-steer); added 2026-11-24 | claude_code: documented; codex: none; cursor: none; gemini: none | `hook` | `prompt_submit` | — | `per_prompt` | `prompt` (keeps `label`) | trove |
| B13 | `trove fix` `settings_check`: flag and remove a cost-raising setting you already have (caching off, tool search off, a one-hour cache lifetime with one-hour writes in your history) | config | config | no | yes | suggestion only, never in `--all`, no saving figure; added 2026-11-13 | claude_code: documented | `setting` | `session_start` | — | `session_start` | `repo_files` | trove |
| B14 | `trove settings`: catalog of the agent's documented token controls with version checks, profiles and measurement | config | config | no | yes | existed before this document; an earlier draft left it out. Catalog extended 2026-11-13 | claude_code: documented; codex: documented | `setting` | `session_start` | — | `session_start` | `repo_files` | trove |
| B11 | Scout subagent and test-gated cascade (`trove tasks`) | instructions | native + config | no | yes | cheaper model for easy work | claude_code: documented | `subagent_file` | `subagent_spawn` | — | `session_start` | — | trove |
| B25 | Routine subagents `trove-test-runner` and `trove-lint-fixer` with `/trove-test` and `/trove-lint` skills, and an opt-in project `Explore` override, on a cheaper model at `effort: low` with a strict `STATUS:` reply (`trove tasks apply agents` or `explore`) (T3, routing) | config | native | no, subagents run in their own context window | yes | per-agent tokens, thinking share and share of limits before/after (observational) and a session A/B; failed or unsure replies re-delegated and counted as a guardrail; see [tasks.md](tasks.md#routine-agents); added 2026-11-24 | claude_code: documented | `subagent_file` | `subagent_spawn` | — | `session_start` | — | trove |
| B26 | `hook_write_to_edit`: deny once a Write that rewrites an existing file of at least 300 lines to change at most 10% of its lines, with the reason "use Edit for targeted changes"; the same Write sent again goes through (T2, behavioural) | tool boundary (`PreToolUse` Write) | native | no, a tool call the agent makes, never the request | yes | off by default, explicit opt-in, never promoted by Autopilot; the diff is computed in memory and only a hash of the path, counts and sizes are kept; at most about 100 tokens (estimated) per deny, charged; saving estimated from the Write's size against the changed lines; shadow first; guardrails: the same Write sent again, Edit failures and failing tests right after; see [hooks.md](hooks.md#code-write-nudges); added 2026-11-24 | claude_code: documented; codex: none; cursor: none; gemini: none | `hook` | `tool_call` | `code_write_retry`, `code_edit_failures`, `code_tests_after` | `per_call` | `tool_input`, `repo_files` | trove |
| B27 | `hook_edit_batch`: on the third Edit to the same file in one turn, add a note suggesting one Write or a single sed when the edits are mechanical; never denies (T2, behavioural) | tool boundary (`PreToolUse` Edit, MultiEdit) | native | no, the note goes beside the tool result | yes | off by default, explicit opt-in, never promoted by Autopilot; at most about 100 tokens (estimated) per note, charged; no saving claimed: its count carries the Edit input already spent in that run, an upper bound; shadow first; guardrails: Edit failures and failing tests right after; see [hooks.md](hooks.md#code-write-nudges); added 2026-11-24 | claude_code: documented; codex: none; cursor: none; gemini: none | `hook` | `tool_call` | `code_edit_failures`, `code_tests_after` | `per_call` | `tool_input` | trove |
| B28 | `effort_routine_prompts`: run the turn after a routine prompt ("continue", "yes", "run the tests") at `low` effort with a per-message effort change, an empty `system` message with `output_config.effort` placed right after that user turn, and give the next non-routine prompt the request's own level back (T3, effort) | request | native | no: the top-level effort never changes and every change stays in place on later requests, the documented way to keep the cached prefix | gateway: no | gateway only (API key), off by default, needs a benchmark verdict; beta `mid-conversation-output-config-2026-07-01` added to the request; models documented to support per-message effort only, never with `thinking.type` `between_tools` or `disabled` (documented 400s), never when the conversation already has a system message; a tool-result turn is not new input, so it acts per prompt, not per tool turn; see [gateway.md](gateway.md#effort-and-thinking-controls); added 2026-11-24 | claude_code: documented | `gateway` | `prompt_submit` | `retries`, `tool_errors`, `turn_inflation`, `refetch`, `redo_rate`, `task_cost` | `per_request_gateway` | `request`, `prompt` (keeps `label`) | trove |
| B29 | `thinking_clear`: in very long sessions (about 100k tokens, a placeholder) on models that keep earlier thinking, add context editing's `clear_thinking_20251015` keeping the last 2 turns' thinking (T3, effort) | request | native | yes: the cache is invalidated where clearing occurs, so each new turn rewrites the context after the thinking it newly clears | gateway: no | gateway only (API key), off by default, shadow first; each request records the thinking it would clear and the cache it would rewrite (estimated); weighed with the plan-limit fit when there is one, else API prices; Autopilot may promote it only when that is net positive; not documented whether clearing acts on preserved-thinking models (Opus, Sonnet, Haiku 5.5); see [gateway.md](gateway.md#effort-and-thinking-controls); added 2026-11-24 | claude_code: documented | `gateway` | `prompt_submit`, `tool_call` | `retries`, `tool_errors`, `turn_inflation`, `refetch`, `redo_rate`, `task_cost` | `per_request_gateway` | `request` | trove |
| B31 | `hook_session_checkpoint`: keep a short note of the session's state (latest requests, choices stated, files changed, branch, test commands failing on their last run) at `PreCompact`, `SessionEnd` and 50/75/90% context fill, and add it back after `/compact` or `/clear` as `SessionStart` additionalContext, fenced and labelled as recovered data, not instructions (T2, behavioural) | tool boundary (`SessionStart`, `PreCompact`, `SessionEnd`) | native | no, the note is added once, at a boundary where the context is rebuilt anyway | yes | off by default, explicit opt-in, named by no Autopilot policy; the note is built from the transcript tail and `.git/HEAD` with no model call and kept only in the recovery store with `recovery.session_checkpoints` on (0600, 8 KB each, 1 MB total, 3 days); without it a one-line pointer to git (about 70 tokens); at most 2,000 bytes, about 600 tokens (estimated) per restore, charged; `on` is a session A/B by a hash of the session key; measured on the 20 tool calls after each boundary (re-reads of unchanged files, repeated failed commands, calls to the first edit); guardrails: those windows against sessions without the restore, and failing tests right after a restore; see [hooks.md](hooks.md#session-checkpoint); added 2026-11-26 | claude_code: documented; codex: none; cursor: none; gemini: none | `hook` | `session_start`, `pre_compaction` | `checkpoint_windows`, `checkpoint_tests_after` | `session_start` | `prompt`, `reply`, `tool_input`, `tool_output`, `repo_files` (keeps `recovery_store`) | trove |
| B12 | Autopilot (promotion and rollback at session boundaries) | all | native | no | yes | see [autopilot.md](autopilot.md) | claude_code: documented | `setting`, `hook`, `gateway` | `session_start` | — | `session_start` | — | trove |

### Candidates

| ID | Technique | Layer | Route | Prefix | Subscription | Notes and sources | Agents | Apply | Checkpoint | Guardrails | Switch | Reads | Origin |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| C1 | **Cache lifetime**: choose 5 minutes or 1 hour | config; request | config, then proxy | the setting: no. A per-breakpoint split: yes | config: yes; split: no | See findings 1 and 2: measured once, a blanket 5-minute default would have cost more for that developer. S2, S4. The per-user estimate is built (`cache_ttl` suggestion) | claude_code: documented | `setting`, `gateway` | `session_start` | — | `session_start` | — | trove |
| C2 | Fan-out serialisation: hold sibling subagent requests until the first cache entry exists | request | native, proxy | no | no | **verified 2026-11-14, not recommended now.** The provider mechanism is real (a cache entry only becomes available once the first response starts) and Claude Code already holds same-prefix siblings in workflow fan-outs; on one real history the remaining saving was a small fraction of one percent of spend, at the cost of latency on every held request. | — | `gateway` | `subagent_spawn` | — | `per_request_gateway` | `request` | trove |
| C3 | In-flight dedup: identical simultaneous requests share one upstream call | request | native, proxy | no | no | **shadow mode built 2026-11-14** (counts duplicates, estimates the saving, changes nothing); sharing the call is not built. See [inflight-dedup.md](inflight-dedup.md) | claude_code: documented | `gateway` | `prompt_submit`, `tool_call` | — | `per_request_gateway` | `request` | trove |
| C4 | Exact response cache for identical requests | request | native, proxy | no | no | correctness risk with agents; opt-in only | — | `gateway` | `prompt_submit`, `tool_call` | — | `per_request_gateway` | `request` | trove |
| C5 | Hard spend cap checked against the ledger | request | native, proxy | no | no | **shadow mode built 2026-11-14** (marks requests made after spending reached the budget cap, estimates what a hard cap would have stopped, refuses nothing); refusing is not built, mainly because how Claude Code and Codex CLI treat a refusal is not verified. See [spend-cap.md](spend-cap.md) | claude_code: documented | `gateway` | `prompt_submit`, `tool_call` | — | `per_request_gateway` | `request` | trove |
| C6 | Effort level per task, and lower effort on tool turns (**T3**) | config; request | config; native, proxy | a change can invalidate cached blocks (S1); **measured 2026-11-18: changing effort kept the cache on claude-sonnet-5-5 and claude-haiku-5-5** ([effort-check.md](effort-check.md)) | config: yes; gateway: no | `effort_tool_turns` (built 2026-11-18, off by default) lowers an effort the agent set to `low` on tool turns, only on models measured to keep the cache; its A/B is the bench condition `alone_effort_tool_turns`. S4, S6 | claude_code: documented | `setting`, `gateway` | `session_start`, `tool_call` | `retries`, `tool_errors`, `turn_inflation`, `refetch`, `redo_rate`, `task_cost` | `session_start` | — | trove |
| C7 | Model per subagent (**T3**) | config, instructions | config | no | yes | `trove tasks apply subagent-model`; session A/B built 2026-11-18 (the off arm sets the Agent call's per-invocation model back to the main model, checked live). `CLAUDE_CODE_SUBAGENT_MODEL`, frontmatter `model`. S5 | claude_code: documented | `setting`, `subagent_file` | `subagent_spawn` | — | `session_start` | — | trove |
| C8 | Per-request model swap in the gateway (**T3**) | request | native, proxy | **yes** (a different model has a different cache), so a sticky-turn rule repays each switch | no | `model_router`, built: tool turns step down to `optimize.route_to` and stay at least k = (W-R_to)/(R_from-R_to) turns; API-key only. Checked live 2026-11-18 with Claude Code: the cheaper model accepted its requests. Its A/B is in the launch and models studies | claude_code 2.1.319: tested | `gateway` | `tool_call` | `retries`, `tool_errors`, `turn_inflation`, `refetch`, `redo_rate`, `task_cost` | `per_request_gateway` | `request` | trove |
| C9 | Output size limits: `BASH_MAX_OUTPUT_LENGTH` or `bashOutputMaxChars`, `MAX_MCP_OUTPUT_TOKENS`, `CLAUDE_CODE_FILE_READ_MAX_OUTPUT_TOKENS` | config | config | no | yes | defaults 30,000 chars, 25,000 tokens, 25,000 tokens. S3, S8. **Catalog entries verbatim 2026-11-13** (`trove settings`, `internal/settings/catalog`); no profile sets a value yet, since lowering one changes behavior and there is no benchmark | claude_code: documented | `setting` | `tool_call` | — | `session_start` | — | trove |
| C10 | Compaction timing: `autoCompactWindow`, `CLAUDE_AUTOCOMPACT_PCT_OVERRIDE`, `idleCompaction`; guidance for `/compact` | config | config | compaction rewrites history by design | yes | S3, S4. **Catalog entries verbatim 2026-11-13**; no profile ships a number | claude_code: documented | `setting` | `pre_compaction` | — | `session_start` | — | trove |
| C11 | Tool search: `ENABLE_TOOL_SEARCH`, per-server `alwaysLoad` | config | config | no | yes | S3, S8; Headroom sets it too. **`ENABLE_TOOL_SEARCH` verbatim 2026-11-13**; `trove fix` flags a stray `=false` (see B13) | claude_code: documented | `setting` | `session_start` | — | `session_start` | — | trove |
| C12 | `updatedToolOutput` for more tools than Bash | tool boundary | native | no | yes | S7 says it applies to any tool; Trove's hooks use it only for Bash, Grep, Glob | — | `hook` | `tool_call` | — | `per_call` | `tool_output` | trove |
| C13 | Terse replies and minimal code (rules text, a skill or gateway steering) (**T2**) | instructions; request | wrap, native text | no | rules: yes; steering: no | `verbosity_steer`, terse-rules, Ponytail and Caveman, one at a time; costs tokens to carry (rule 15); effect measured by rule-set trials, not assumed | — | `context_text` | `session_start` | — | `session_start` | — | trove |
| C14 | Keep an idle API-key session's 5-minute cache warm with pings | request | native | no | no | **built 2026-11-17, shadow and on** (API-key gateway traffic only, opt-in; approved with its limits in [decisions/keep-warm.md](decisions/keep-warm.md)). Each ping is a `max_tokens: 0` request recorded as its own billed row. Checked live 2026-11-17 on one model: after pings across a 10.5-minute gap the next request read the whole prefix. See [keep-warm.md](keep-warm.md) | claude_code: documented | `gateway` | `prompt_submit` | — | `per_request_gateway` | `request` | trove |

### Wrapped tools (already in `trove external`, or candidates)

| ID | Tool | What it does | Licence (verified) | Route | Overlap | Agents | Apply | Checkpoint | Guardrails | Switch | Reads | Origin |
|---|---|---|---|---|---|---|---|---|---|---|---|---|
| W1 | RTK | Rewrites shell commands so their output is smaller | Apache-2.0 for the Apache-only build; a BUSL-1.1 engine in the default build (L1) | wrap, Apache-only build, pinned tag | B3, B8: all three act on Bash output | claude_code: documented | `wrapped_tool`, `hook` | `tool_call` | `retries`, `tool_errors`, `turn_inflation`, `refetch`, `redo_rate`, `task_cost`, `net_cost` | `session_start` | `tool_input`, `tool_output` | RTK: https://github.com/rtk-ai/rtk |
| W2 | token-savior | MCP server for code navigation | MIT (L5) | wrap | B9: both offer read and search tools | claude_code: documented | `wrapped_tool` | `session_start`, `tool_call` | `retries`, `tool_errors`, `turn_inflation`, `refetch`, `redo_rate`, `task_cost`, `net_cost` | `session_start` | `repo_files` | token-savior: https://github.com/Mibayy/token-savior |
| W3 | terse-rules (**T2**) | A short rules block | Trove's own | wrap, built | C13, and Caveman if installed | claude_code: documented | `wrapped_tool`, `context_text` | `session_start` | `retries`, `tool_errors`, `turn_inflation`, `refetch`, `redo_rate`, `task_cost`, `net_cost` | `session_start` | — | trove |
| W4 | Caveman (**T2**) | Skill and proxy that make replies terse | Apache-2.0 from v3.0.0; earlier parts were BUSL-1.1 (L3) | wrapped: the skill only, pinned v4.1.0 | C13, W3. Do not wrap its proxy | claude_code: documented | `wrapped_tool`, `context_text` | `session_start` | `retries`, `tool_errors`, `turn_inflation`, `refetch`, `redo_rate`, `task_cost`, `net_cost` | `session_start` | — | Caveman: https://github.com/JuliusBrussee/caveman |
| W5 | Headroom | Compresses tool output, logs and files; library, proxy, CLI, MCP server | Apache-2.0 (L2) | ideas only; never wrapped | B1 to B3. Its proxy and `headroom wrap` claim `ANTHROPIC_BASE_URL`, so they are never chained with the gateway. Its Python library (`compress()`, in a custom agent's own code) and its MCP server do not conflict with the gateway; Trove does not install them. It has no CLI that shortens Bash output without the proxy, and its usage beacon is on by default (verified on github.com/headroomlabs-ai/headroom and docs.headroomlabs.ai, 2026-11-18) | — | `gateway` | `prompt_submit`, `tool_call` | — | `per_request_gateway` | `request`, `tool_output` | Headroom: https://github.com/headroomlabs-ai/headroom |
| W6 | LLMLingua | Prompt compression with a model | MIT (L4) | idea only; Python and a model | prompt-level compression, not Autopilot-eligible | — | `gateway` | `prompt_submit`, `tool_call` | — | `per_request_gateway` | `request` | LLMLingua: https://github.com/microsoft/LLMLingua |
| W7 | SuperCompress | Query-aware context compression, hosted | MIT repo; the hosted API receives your text (L6, match not fully verified) | **excluded** | sends prompts off the machine (rule 1) | — | `gateway` | `prompt_submit`, `tool_call` | — | `per_request_gateway` | `request` | SuperCompress: https://github.com/Supercompress/Supercompress |
| W8 | ccusage | Usage analysis from local logs | MIT (L7) | reference only | `trove analyze` and `trove logs` already do this | — | — | — | — | — | — | ccusage: https://github.com/ccusage/ccusage |
| W9 | Ponytail | Rules that make the agent write less code (its AGENTS.md text) | MIT (L8) | wrap the rules text only, pinned tag v5.3.3 | C13, W3, W4: at most one rule set at a time | claude_code: documented | `wrapped_tool`, `context_text` | `session_start` | `retries`, `tool_errors`, `turn_inflation`, `refetch`, `redo_rate`, `task_cost`, `net_cost` | `session_start` | — | Ponytail: https://github.com/DietrichGebert/ponytail |
| W10 | ZTK | Rewrites shell commands to run through `ztk run`, which shortens their output | MIT | wrap: Trove writes its PreToolUse Bash hook (`ztk rewrite`), pinned v0.3.1, verified on github.com/codejunkie99/ztk 2026-11-18 | W1, B1, B3, B8, B15: one owner per Bash call | claude_code: documented | `wrapped_tool`, `hook` | `tool_call` | `retries`, `tool_errors`, `turn_inflation`, `refetch`, `redo_rate`, `task_cost`, `net_cost` | `session_start` | `tool_input`, `tool_output` | ZTK: https://github.com/codejunkie99/ztk |

## Findings that change the plan

1. **Claude Code documents its own cache TTL controls.** S2 and S4: `promptCacheTtl` (main conversation) and
   `subagentPromptCacheTtl`, each `5m` or `1h`; env vars `CLAUDE_CODE_PROMPT_CACHE_TTL`,
   `CLAUDE_CODE_SUBAGENT_PROMPT_CACHE_TTL`, `ENABLE_PROMPT_CACHING_1H`, `FORCE_PROMPT_CACHING_5M`; a subagent
   frontmatter `experimental.cacheTtl`. The docs list a precedence order, and the settings need Claude Code v2.1.242
   or later (subagent frontmatter v2.1.248, both from a summary of the page). So choosing a TTL needs no proxy.
2. **The default TTL depends on the login.** S2 (raw table): the main conversation uses one hour on a Claude
   subscription within plan usage, and five minutes on usage credits, an API key or a cloud provider. If that holds,
   an API-key user is already on 5 minutes for the main conversation, and a one-hour entry costs twice the base price
   (S1) only when a user opts in. That would shrink the case for a TTL optimizer a lot.
   **Measured once, on one developer's own Claude Code history (2026-11-13; about six weeks, about 100 sessions, no
   figures kept here because this repository is public).** Main-conversation requests wrote their cache at the
   one-hour rate; subagent requests wrote only five-minute entries, which matches the defaults in S2. Almost all
   follow-on main-conversation requests came within five minutes, so most one-hour writes were never needed. But the
   few that came after a pause of five to sixty minutes read back a large amount of cached prompt that a five-minute
   entry would have lost and rewritten at the five-minute write price. At list prices (an estimate), the
   one-hour premium paid was well under half of the rewrites it avoided, so **a blanket downgrade to five minutes
   would have cost this developer more, not less.** Subagents paused five to sixty minutes too rarely for a
   one-hour lifetime to pay. This is one history on one machine and it assumes a missed entry is rewritten in full, so
   it does not generalize; it shows that the answer depends on how a person pauses. Method: for each main-conversation
   request, take the gap since the previous request in the same session; sum cache-read tokens where the gap is
   over five and up to sixty minutes (reads only a one-hour entry could serve) and compare their rewrite cost at the
   five-minute write price with the one-hour premium on the one-hour writes, per model, using
   `trove pricing show`. Also not known: the plan behind the traffic. Plan detection used an API-key variable in
   the shell, while the one-hour default in S2 is the subscription default, so the dollar figures are list-price
   equivalents and not necessarily a bill.
   **Consequence:** do not ship a TTL downgrade as a default. If anything is built for C1, it is a per-user estimate
   computed from the user's own history, shown first and recommending a change only when five minutes is cheaper for
   that user.
   **Built 2026-11-13:** the `cache_ttl` suggestion (`internal/optimize/suggest/cachettl.go`, shown by `trove report` and
   `trove optimize suggest`) does exactly this, in both directions, and is silent unless the other lifetime is at least
   25% cheaper by at least $1. On the history above it correctly says nothing.
   It is advice only; it does not change any setting.
3. **A per-breakpoint split still needs the gateway.** The API accepts a TTL on each cache marker, and a longer TTL
   must come before a shorter one (S1, summary only). Claude Code's settings pick one TTL per bucket, not one per
   breakpoint.
4. **Effort changes are not cache-safe mid-session.** S1 (summary): changing `output_config.effort` can invalidate
   message blocks. That supports setting effort only at session start, through config.
5. **Hooks can do more than Trove uses.** S7: `PostToolUse` `updatedToolOutput` works for any tool;
   `PreToolUse` `updatedInput` replaces the whole input and needs `allow` or `ask`.
6. **Documented output and compaction controls are cheap wins** for subscription users (C9, C10, C11): no proxy, no
   credentials, with a diff and an undo.

## Known conflicts

| Pair | Why | Rule |
|---|---|---|
| B1, B3, B8, B15, W1, W10 | All shorten shell output; each can rewrite the same Bash call, and `updatedInput` replaces the whole input | One owner per Bash call. `trove external` refuses a second owner, including a Bash hook wired by hand in settings.json |
| B9, W2 | Two read and search tool sets with different output shapes | Choose one; measure first |
| B20, C13, W3, W4, W9 | Stacked brevity rules add overhead and can fight each other | At most one |
| W5 proxy, the gateway | Both want `ANTHROPIC_BASE_URL` | Never chain; pick one |
| B4, B5, C1 | All change cache layout | Only through the fixed pipeline order, together, at session start |
| C6, C8 against any cached prefix | A change of effort or model breaks cache hits | Session start only |
| C10 and everything at layer 4 | Compaction rewrites history, so cached prefixes are lost by design | Do not tune both at once |

## What "work together" requires

1. **A registry entry per technique** with: layer, route, prefix flag, declared overhead (rule 15), conflicts,
   whether it needs the gateway, the login types it works for, and its source and licence. **Built 2026-11-13:**
   `internal/technique` (`registry.go`) is the code form of this document's tables. Tests keep the two in step (same
   IDs), tie every name to the code that implements it, and enforce the rules above: a technique that adds text
   declares its overhead, only built, lossless, prefix-safe techniques are marked for Autopilot, vendored code is MIT or
   Apache-2.0, and a candidate's name must not already exist in the code. `trove techniques` lists it.
2. **A fixed, deterministic order** (rule 5). Layers 3 and 4 already have one (`docs/optimize.md`). Config and
   instruction techniques apply once, at session start.
3. **One conflict check for everything.** Today `internal/external/conflict.go` covers wrapped tools. Extend it to
   the built-in techniques so Autopilot can refuse an incompatible pair. **Built 2026-11-13:** `technique.Check` and
   `technique.CanAdd` answer it for built-in and wrapped techniques alike, from claims on scarce resources (the
   agent's API endpoint, who shortens shell output, who provides read and search tools, who asks for terse replies)
   and explicit pairs. `trove external` now takes its built-in overlap from the registry, with a test that it still
   refuses exactly what it refused before, and Autopilot holds an optimizer back, with the reason, when something
   already on cannot run beside it. Not yet done: refusing `hook_quiet_commands` beside RTK (both rewrite the same
   Bash input; `trove external` has never refused it, so the registry does not either until that is decided), and
   checks for the pairs in the conflicts table that need measurement, not a rule.
4. **Measurement of sets, not only of single optimizers.** `measure.NetGuard` judges one at a time. Sets need
   session-level A/B comparisons, and every number is labeled "measured" or "estimated" (rule 6).
5. **A chooser** (the planner) that picks compatible sets, and acts only after such an A/B shows it beats the fixed
   list ([autopilot.md](autopilot.md)).
6. **A test per pair on the conflict list**, run in the stress suite: the same history gives the same bytes, and a
   resent history costs a lookup, not a rescan.

## Suggested order of work

1. **Done 2026-11-13 (one history):** the 5-minute and 1-hour cache-write split was measured (finding 2). It argues against a blanket TTL downgrade. The per-user estimate for C1 is now built as the `cache_ttl` suggestion (advice only).
2. Config-route techniques. **Done 2026-11-13 (first pass):** the settings catalog now holds the verbatim entries for C9, C10, C11 and the cache lifetime keys, and `trove fix` has `settings_check` (B13). **Not done:** any profile that sets a number (needs a benchmark), and C1 as a recommendation (needs step 1). They help subscription users and need no proxy.
3. **Done 2026-11-13:** the registry and the shared conflict check (requirements 1 and 3).
4. Build the gateway-only techniques for API-key users, one at a time and shadow first: C3, C5, then C2. **C3 shadow done 2026-11-14**; its sharing half waits for evidence from real shadow data (see [inflight-dedup.md](inflight-dedup.md)). **C5 shadow done 2026-11-14**; refusing waits on verifying how the agents treat a refusal (see [spend-cap.md](spend-cap.md)). C2 (fan-out) was verified next and is **not recommended now**. The gateway-only techniques are now at the point where only evidence from real shadow data (dedup, spend cap) or a heavier user (fan-out) can justify more work.
5. Decide W4 and W5 only after steps 1 to 4, from measured overlap with what already exists.
6. Run the benchmark, then the A/B of sets, before an active planner.

## What was verified

Read on 2026-11-13 through a page-fetching agent. No page showed a last-updated date, so re-check before relying on
any of it. Quotes marked "summary" came from the fetch tool's own summary of part of a page, not from raw text; they
are not verbatim.

| Key | Source | What it covers |
|---|---|---|
| S1 | https://platform.claude.com/docs/en/build-with-claude/prompt-caching | TTLs and prices (raw), breakpoint limit 4 (raw), lookback 20 blocks (raw), minimum lengths (raw), TTL ordering and invalidation rules (**summary only**) |
| S2 | https://code.claude.com/docs/en/prompt-caching | TTL controls, precedence, default TTL by login (raw) |
| S3 | https://code.claude.com/docs/en/env-vars | environment variables (parts of the page read) |
| S4 | https://code.claude.com/docs/en/settings-reference | settings index (raw); some entries from a summary |
| S5 | https://code.claude.com/docs/en/sub-agents | subagent model and frontmatter (first part read) |
| S6 | https://code.claude.com/docs/en/model-config | effort and model precedence (first part read) |
| S7 | https://code.claude.com/docs/en/hooks | `updatedInput`, `updatedToolOutput`, `updatedMCPToolOutput` (parts read; not checked for other events) |
| S8 | https://code.claude.com/docs/en/mcp and /costs | tool search, output limits (mcp: first part read) |
| S9 | https://code.claude.com/docs/en/settings-reference and /env-vars (second read, 2026-11-13) | raw text of `effortLevel`, `modelSettings`, `promptCacheTtl`, `subagentPromptCacheTtl`, `autoCompactWindow`, `autoCompactEnabled`, `bashOutputMaxChars`, `idleCompaction`, `env`, and the env-var rows for `BASH_MAX_OUTPUT_LENGTH`, `CLAUDE_CODE_AUTO_COMPACT_WINDOW`, `CLAUDE_AUTOCOMPACT_PCT_OVERRIDE`, `CLAUDE_CODE_FILE_READ_MAX_OUTPUT_TOKENS`, `ENABLE_TOOL_SEARCH`, `MAX_MCP_OUTPUT_TOKENS`; minimum versions where the entry states one. The `model-config` page was not read |
| S10 | https://code.claude.com/docs/en/prompt-caching (raw, in full), /settings-reference and /env-vars (cache rows from a **summary**), https://platform.claude.com/docs/en/build-with-claude/prompt-caching (pricing note raw), /costs (raw); read 2026-11-24 | `subagentPromptCacheTtl` and `CLAUDE_CODE_SUBAGENT_PROMPT_CACHE_TTL` cover "the requests Claude Code makes outside that conversation, such as subagents, workflows, in-process teammates, forks, compaction, and session titles"; "Each control takes `5m` or `1h`"; v2.1.242 or later. Precedence, first match: `FORCE_PROMPT_CACHING_5M=1`, the bucket's variable, the bucket's setting, a subagent's `experimental` frontmatter `cacheTtl` (v2.1.248+), `ENABLE_PROMPT_CACHING_1H=1`, the default (five minutes for this bucket, one hour only for server-controlled helpers on a subscription). Prices: "Cache write tokens with a 1-hour TTL are 2 times the base input tokens price", 5-minute 1.25x, reads 0.1x (0.05x on Opus 5.5 and Sonnet 5.5, 0.025x on Fable and Mythos 5.1 and 5.2). **Not stated anywhere read:** how one-hour writes count toward a subscription's 5-hour and weekly limits (Trove uses its own per-user fit, [limit-fit.md](limit-fit.md), when it has one), and whether a running session re-reads the cache lifetime settings after the file changes (the `env` key is re-applied; these keys are not mentioned) |

Licences, from each repository's LICENSE file:

| Key | Repository | Licence |
|---|---|---|
| L1 | https://github.com/rtk-ai/rtk | Apache-2.0 root; the `rtk-engine` and `rtk-proxy` parts are BUSL-1.1; an Apache-only build exists. `engine/LICENSE` not read |
| L2 | https://github.com/headroomlabs-ai/headroom | Apache-2.0 |
| L3 | https://github.com/JuliusBrussee/caveman | Apache-2.0 from v3.0.0; earlier engine and proxy parts were BUSL-1.1; "Caveman" is a trademark |
| L4 | https://github.com/microsoft/LLMLingua | MIT |
| L5 | https://github.com/Mibayy/token-savior | MIT |
| L6 | https://github.com/Supercompress/Supercompress | MIT repo. **Name match not confirmed**: two other repositories with similar names were not read. Whether the hosted service falls under the MIT licence is not verified |
| L7 | https://github.com/ccusage/ccusage | MIT (`apps/ccusage/LICENSE`) |
| L8 | https://github.com/DietrichGebert/ponytail | MIT, `LICENSE` and `AGENTS.md` read raw at tag v5.3.3 on 2026-11-17 |

Not verified: latest release tags and primary languages of the repositories above; the 3-second hold and any
percentage in Probe0's own materials; how the Claude Code TTL settings behave on a real login; the middle section of S1
(TTL ordering and the invalidation table), which should be re-read directly before building C1 or C6.
