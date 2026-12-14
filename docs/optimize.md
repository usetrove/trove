# Optimizers (`internal/optimize`)

Optimizers rewrite the request the gateway forwards, to remove tokens that carry
no information. They are **off by default**, apply to **Anthropic Messages
requests only** (`/v1/messages`), and are built around three promises:

- **Fail open.** Any panic, error, malformed request or time-budget overrun and
  your original request is forwarded, byte for byte. Trove is never the reason
  an agent stops working.
- **Cache safe.** An optimizer is a pure function of the request bytes. Your
  agent resends its whole history every turn, so each old block must come out
  identical every time or the provider's cached prefix is invalidated.
- **Proven before acted on.** Every optimizer has a *shadow* state that runs it,
  records what it would have removed, and forwards the original.

## States and sessions

Set each optimizer under `[optimizers]` in `~/.trove/config.toml`:

```toml
[optimizers]
noise_normalizer = "shadow"   # off | shadow | on
```

| State | The request sent upstream | Recorded |
|---|---|---|
| `off` (default) | original | nothing |
| `shadow` | original | tokens it would have removed (estimated) |
| `on` | optimizer's output | tokens removed (estimated), estimated cost difference |

**A state is fixed when a session starts.** The first request of a session pins
the optimizer states, the custom-agent list and the bytes-per-token ratio
(`session_pins` table). Edits to `config.toml` apply to the next session, and a
gateway restart in the middle of a session reloads the pin, so output does not
change. Sessions are identified as described in `docs/gateway.md`; the key is
derived from the original body, before any transform.

## Pipeline order

Fixed, because order changes bytes:

| # | Optimizer | Tier | Applies to |
|---|---|---|---|
| 1 | `volatile_prefix_mover` | lossless (position changes) | custom agents only |
| 2 | `noise_normalizer` | lossless | tool results |
| 3 | `result_compactor` | lossless | tool results (API key only, off by default) |
| 4 | `json_tables` | lossless | JSON tool results (API key only, off by default) |
| 5 | `output_trimmer` | recoverable | tool results (**shadow until `trove mcp install`**) |
| 6 | `duplicate_result_collapser` | lossless | tool results |
| 7 | `verbosity_steer` | behavior (T2) | every Anthropic Messages request |
| 8 | `cache_breakpoints` | lossless | custom agents only |

The system prompt is rearranged first, tool output is cleaned before duplicates
are compared (so two results that differ only in ANSI codes still match), and the
breakpoint decision is made last, on the final prompt.

A **shadow** optimizer runs on the request as the earlier `on` optimizers left
it, so its figure is exactly what it would remove if turned on with the same
neighbors. Shadow and `on` report the same `tokens_removed` for the same request.

## The optimizers

**`noise_normalizer`** strips ANSI escape codes, drops all but the last frame of
a progress bar or braille spinner, resolves carriage-return redraws the way a
terminal would, and collapses three or more identical consecutive lines into the
line plus `(repeated N times)` (N is how many times it appeared in a row). It
never removes a line that differs from its neighbors, and bullet lists, tables
and diffs are never treated as spinners. Shared patterns live in
`internal/noise`, which the waste detector also uses.

**`result_compactor`** (technique C30, added 2026-12-13) makes tool-result text smaller without losing anything.
Each change must save at least 64 bytes:

- A result that is exactly one JSON object or array is minified: only the whitespace between tokens goes (Go's
  `encoding/json.Compact`); keys, their order, strings and numbers are kept byte for byte.
- A result that starts with 20 or more lines carrying consecutive line numbers (`   12<tab>text` or `12→text`)
  loses the numbers under one note, `[Trove: line numbers removed from the next N lines; they are lines A to B, in
  order.]`, so every number can be worked out. Lines after the run are kept as they are.
- A group of 2 to 8 lines that repeats 3 or more times in a row is kept once, followed by `[Trove: the previous K
  lines repeat N more times.]`. A single repeated line is `noise_normalizer`'s, which runs first.

It is a pure function of each text, so the history an agent resends gives the same bytes on every request, and a
restarted gateway gives them too: a result is rewritten the first time it appears and the cached prefix stays valid.
API key only: the gateway refuses subscription logins, and the plugin keeps it in shadow for any login but an API key.
It is off by default and no Autopilot policy names it; set `result_compactor = "shadow"` to see what it would remove,
or `"on"`. The guardrail sets it back to shadow like any other optimizer. Ideas from the public descriptions of
several tools (survey rows 28 to 31); no code was looked at.

**`json_tables`** (technique C31, added 2026-12-13) writes repeated JSON records as tables. It acts on a tool result
that is one JSON document of 1 KB or more. Every array of 3 or more objects with the same keys and only plain values
(strings, numbers, booleans, null) becomes a table: the keys once, then one line per object with its values in that
order. Every key and cell is written as a JSON value, so a row reads back as the JSON array `[` + row + `]`. The rest
of the document is minified JSON with the string `"@table N"` where table N was:

```
[Trove: arrays of objects with the same keys are shown as tables below the JSON. ...]
{"page":1,"results":"@table 1"}
@table 1: 25 rows; keys "id","name","healthy"
0,"service-0",false
1,"service-1",true
```

It acts only when the result is at most 85% of the minified JSON. It does nothing when a string in the document
already contains `@table `. Like `result_compactor`, it is a pure function of the text, API key only, off by default
and in no Autopilot policy. The encoding is Trove's own, written from the public description of a table notation for
language models (survey row 51, an MIT-licensed spec). That spec's authors say JSON can be smaller for nested or
non-uniform data, which is why only uniform arrays of plain values are changed.

**`duplicate_result_collapser`** replaces a tool result that is byte-identical to
an earlier one (at least 200 bytes, successful, text only) with a short note
naming the earlier message and tool call. The first occurrence is never changed.
Near-misses, error results and mixed content are left alone.

**`cache_breakpoints`** is for agents that do not set caching markers themselves.
It only runs when the agent is marked custom, the request has no `cache_control`
anywhere, the model is known and the prompt is at least the model's minimum
cacheable size. It adds a top-level automatic `cache_control` (so no message is
edited), plus markers on the last tool definition and the last system block with
no volatile line: at most 3 of the provider's 4 allowed breakpoints, default
5-minute lifetime. Claude Code and Codex manage their own caching and are never
touched.

**`volatile_prefix_mover`** moves lines that change often (ISO dates and
timestamps, UUIDs, Unix epoch values, "today's date" phrases) from the system
prompt into a final system block, so the stable text in front of them can be
cached. Nothing is deleted. It decides from a single request, so it uses a
stateless line classifier rather than the cross-request comparison the cache-miss
analysis uses. Custom agents only.

**`output_trimmer`** keeps failures, stack traces, a little context and the first
and last lines of large test and build output, and replaces the rest with a
marker naming the line count and the output's ID (the first 16 hex characters of
the sha256 of the full output). Before a trimmed request is forwarded, the gateway
saves the full output in the local recovery store (`~/.trove/recovery`, owner-only
files, 200 MB and 7 days by default; see `[recovery]` in `config.toml`), and the
agent gets it back with the `trove_fetch_full` tool of the Trove MCP server. The saved
copy is the output exactly as the tool printed it, byte for byte. When an earlier optimizer
such as `noise_normalizer` has cleaned the text the model sees, the stored copy and the
marker's hash still name the raw output. If the output cannot be saved, the request is
forwarded unchanged.

Application logs are trimmed too: plain-text logs with a level word (`INFO`, `WARN`,
`ERROR`, ...), logfmt `level=` lines, HTTP access lines and JSON-lines logs (one object
per line with a `level`, `severity` or `lvl` field), when such records make up at least
half of the unindented lines. In a log the trimmer keeps every line that reports a problem
(any line mentioning an error, warning, failure, exception, panic or fatal, case-insensitive,
including JSON records such as `"level":"error"`) with its context and stack trace, every
outlier (a line whose template, with numbers, hex ids and colors masked out, occurs at most
twice in the output), every line over 4,000 bytes, and the first and last lines. The routine,
repeated records are what goes. A large pretty-printed JSON document is not a log and is left
alone. The per-optimizer checker (`internal/stress/checker.go`) plays an incident log and a
JSON-lines log and fails unless every error line stays visible and every trim marker names
an output the recovery store holds byte for byte.

The trimmer can be `on` only when the MCP server is registered with an agent
(`trove mcp install`; see `docs/mcp.md`). Until then `on` runs as `shadow`, which
only estimates. Like every optimizer it is pinned per session, so registering the
server or changing the setting applies from the next session.

**`verbosity_steer`** (T2, off by default) appends one short, fixed note asking for
shorter replies at the very end of the system prompt: a new last block of an array system
prompt, two newlines and the note at the end of a string one, or a `system` field when there
is none. Every byte the agent sent stays where it was, the agent's own cache markers keep
covering the same text, and because the note is constant for the session, each request is
the previous one's prefix plus new messages (Anthropic builds the cache prefix from tools,
then system, then messages; checked 2026-11-17 on
platform.claude.com/docs/en/build-with-claude/prompt-caching). `optimize.verbosity` picks the
note, `concise` (default) or `terse`, and is pinned per session. Each request is charged the
note's estimated tokens (at most about 85). Nothing is removed, so shadow mode reports only
that cost: whether it saves anything is decided by the session A/B on output tokens, cost per
turn, test failures and turns. It holds the same brevity slot as `terse-rules`, `ponytail`
and `caveman`: enabling one of those is refused while it is on, and a session that starts
with one of them on gets no note. OpenAI requests are not changed, because OpenAI's docs do
not say where top-level `instructions` sits in the cached prefix.

**Learning the level.** `trove optimize verbosity` learns `optimize.verbosity` from the last
30 days (`--days`) of recorded gateway sessions. It reads metadata only: no prompt or reply
text is used. A *long reply* is one with 200 or more output tokens, or one the client cut off.
A long reply counts as *cut short* in either of two cases:

- **Interrupted:** a streamed request recorded as `client_disconnected` with output.
- **Fast follow-up:** the next request on the same model in that session starts within 15 s
  of the reply ending (start plus latency) and adds history but no tool-result tokens. A user
  message adds history only, while the agent's own tool loop adds tool results, so this
  separates the two. It is a heuristic, so the count is labeled estimated.

If at least 15% of long replies were cut short, the level is `terse`. Otherwise it is
`concise`. With fewer than 10 sessions or 50 long replies, no level is chosen and nothing
changes.

The command is a dry run by default. It prints the current and learned level, the counts,
the rate and the thresholds (`--json` gives the same). `--apply` writes the learned level as
`verbosity = "<level>" # learned by trove optimize verbosity`. It takes effect for new
sessions; running sessions keep their pinned level. A non-default level without that mark
counts as set by hand, and `--apply` refuses to replace it unless you add `--force`.

### Marking a custom agent

```toml
[optimize]
custom_agents = ["sdk"]   # allowed labels: "sdk", "other"
budget_ms = 25
```

Labels come from `gateway/agent`. `claude_code` and `codex` cannot be listed.

### Cache lifetime per marker (custom agents)

`cache_breakpoints` adds up to three markers, in prompt order: the last tool
definition, the last stable system block, and a top-level marker that covers the
messages. Each can live 5 minutes (the default) or 1 hour:

```toml
[optimize.cache_ttl]
tools = "1h"      # "5m" or "1h"
system = "1h"
messages = "5m"
```

A longer lifetime must come before a shorter one, so the values may only shorten
from tools to system to messages. Trove refuses any other order: config
validation reports it as an error that names the key to change, and a session pinned with an invalid order forwards the
request untouched. A 1-hour write costs 2x the base input price, against 1.25x
for 5 minutes, so it only pays off when the same prefix is reused between 5 and
60 minutes later. The 5-minute marker keeps the exact bytes Trove sent before
this setting existed. Like every setting, the lifetimes are pinned when a session
starts, so a change applies from the next session and the cached prefix stays
byte-identical. Requests that already carry any `cache_control` are still never
touched.

Verified 2026-11-17 on
https://platform.claude.com/docs/en/build-with-claude/prompt-caching: the
`{"type":"ephemeral","ttl":"1h"}` form, the top-level marker accepting `ttl`,
the rule that "cache entries with longer TTL must appear before shorter TTLs",
and the tools, system, messages prefix order. The page does not say what the API
does with a wrong order beyond billing it as a cache miss, so Trove refuses it
itself.

## Safety and the kill switch

- Each optimizer runs behind a recover and the time budget (`budget_ms`,
  default 25). The whole pipeline falls back to the original request if any `on`
  optimizer fails; a failing shadow optimizer is recorded and skipped.
- Edits are applied to the original bytes, not by re-serializing, so keys,
  whitespace and existing `cache_control` markers outside an edited span are
  untouched. The final body is checked once before it can be forwarded.
- Requests are skipped untouched when they are not `/v1/messages`, carry a
  `Content-Encoding`, or exceed 16 MiB.
- **Kill switch:** `trove optimize off` (creates `~/.trove/optimize.off`) or
  `TROVE_OPTIMIZE=off` in the gateway's environment. A running gateway checks on
  every request. Switching off mid-session changes what the provider sees, so
  expect one cache re-write; `trove optimize resume` undoes it.

Baselines, measured savings and automatic rollback to shadow are described in
[measurement.md](measurement.md). While the baseline runs, `on` is held at shadow.

## What is recorded

Per request, in the existing `requests` row (metadata only): `optimizations_applied`
(optimizer, state, bytes and tokens removed, or the failure class),
`tokens_removed` (optimizers in `on` state), and `cost_diff_usd`.

Both numbers are **estimated**. `tokens_removed` is removed bytes divided by a
bytes-per-token ratio (3.5, pinned per session). `cost_diff_usd` prices the
removed tokens as if they had still been sent, spread over input, cache reads
and cache writes in the same proportion the request was billed
(`pricing.CostWithAdded`). It is empty when the request could not be priced
exactly.

## Suggestions (never applied)

`trove optimize suggest [--days N]` reads recorded metadata and offers:

- **Model choice**: small tasks on a frontier model, from the analyzer's
  `expensive_model_small_task` findings. Low confidence; Trove cannot check that
  the cheaper model would cope.
- **Default model** (`model_default`, T3): when at least 20 of a frontier model's requests in the period were
  small tasks and they are at least 40% of its requests, the model choice line becomes one suggestion to change the
  default model (the same thresholds as the `model_default` fix, which applies it with a diff and an undo). It shows
  the model's measured spend. The saving is always estimated, and its evidence label says where it comes from:
  `benchmark` when a pre-registered study registered a `model_default` prior that clears the ship rule (the saving is
  then your measured spend times that study's cost change, and the study is named), otherwise `estimated` (the
  analyzer's per-turn figure for the small tasks only). Plan item 7.5.
- **Batch API**: non-streaming traffic from scripts and custom agents. The
  Message Batches API is 50% off with most batches done within an hour (24-hour
  limit); cache hits in batches are best-effort.
- **Reasoning effort**: models where output tokens are a large share of spend.
  Anthropic publishes no savings figure for lower effort, so the suggestion
  carries a "per 10% fewer output tokens" scenario and no savings estimate.
- **Cache lifetime** (`cache_ttl`): would the other prompt cache lifetime (5 minutes or 1 hour) have been
  cheaper for your own sessions? It reads Claude Code's history, which records the tokens written at each
  lifetime, and takes the gap before each request: a gap of 5 minutes or less is served by either lifetime, one of
  more than 5 and up to 60 minutes only by a one-hour entry. It compares the one-hour premium with the rewrites that
  premium avoided (or, if you are on 5 minutes, the rewrites a longer lifetime would have avoided with the premium it
  would add), per model at list prices, for the main conversation and for subagents separately. It speaks up only when
  the other lifetime is at least 25% cheaper and the difference is at least $1, from at least 100 requests. Most of
  the time it says nothing, which means your current lifetime is paying for itself. It gives a dollar figure only
  when the history shows an API key; on a subscription or an unknown plan it says what the list-price difference
  would be and that this is not money saved. It names the Claude Code setting to change (`promptCacheTtl` or
  `subagentPromptCacheTtl`, version 2.1.242 or later) and never changes it. It assumes a lost cache entry is
  rewritten in full, so it is an estimate. Facts verified 2026-11-13 (see [techniques.md](techniques.md)).

## In-flight dedup (shadow only)

`inflight_dedup` is a behavior of the gateway itself, not a pipeline step: it acts on which requests reach the
provider, not on the bytes of one. In shadow it counts requests that arrived while an identical one (same method, path,
headers that matter, credential and body) was still waiting for the provider, and records what sharing the call would
have saved on that request's row. `"on"` runs as shadow because sharing is not built. It is not offered by
`trove report` as something to switch on. Design, limits and what must be true before sharing is built:
[inflight-dedup.md](inflight-dedup.md).

## Spend cap (shadow only)

`spend_cap` is the second gateway behavior. In shadow it marks requests that arrived when spending in the budget period
had already reached the budget cap (`[budget] cap_usd`, set with `trove budget set`), and records on their rows what a
hard cap would have stopped. It needs a budget cap; without one it does nothing. `"on"` runs as shadow, nothing is ever
refused, and it is not offered by `trove report` as something to switch on. Design, limits and what must be verified
before refusing is built: [spend-cap.md](spend-cap.md).

## Provider facts checked (2026-10-29)

| Fact | Source |
|---|---|
| At most 4 explicit `cache_control` breakpoints; top-level automatic caching exists and uses one slot; minimum cacheable tokens by model (512 / 1,024 / 2,048 / 4,096) | https://platform.claude.com/docs/en/build-with-claude/prompt-caching |
| OpenAI caching is automatic; explicit markers only on GPT-5.6+ (why `cache_breakpoints` is Anthropic-only) | https://developers.openai.com/api/docs/guides/prompt-caching |
| Batch API: 50% discount, most batches under 1 hour, 24-hour expiry | https://platform.claude.com/docs/en/build-with-claude/batch-processing |
| `output_config.effort`: low / medium / high / xhigh / max; default high except Opus 5.5 and Haiku 5.5 (medium) | https://platform.claude.com/docs/en/build-with-claude/effort |

The prompt-caching page was read only through its first 100,000 of about 166,000
characters. Re-check the minimums table before changing it, and update
`minCacheTokens` (with its date) in `breakpoints.go`.

## Performance

`go test ./internal/optimize -bench .` and `TestEngineStaysWithinTheGatewayBudget`
(skipped under `-short`). On the development machine (AMD Ryzen 5 5500U), with
every optimizer on and changing the request on every call (the worst case):

| History size | Per request |
|---|---|
| ~63 KB | ~1.0 ms |
| ~217 KB | ~2.5 ms (p50), under the 5 ms gateway budget |
| ~2 MB | ~21 ms |

Most of that is re-reading the body after each optimizer that changes it. The
default install (all off) pays nothing: the gateway skips the engine. Tool-result
strings that were seen on an earlier request are memoized by content hash; the
memo only saves time and never changes output (`TestMemoNeverChangesOutput`).

## Known limits

- Anthropic Messages only. OpenAI requests pass through and keep their analyze
  shadow estimates.
- The volatile-line classifier is narrower than the cross-request detection in
  `analyze`: it knows dates, UUIDs, epoch values and a few phrases.
- Switching the kill switch on, or an agent compacting its history, costs one
  cache miss.
- The cache-breakpoint decision depends on prompt size. It cannot flip back
  within a session, but the request on which it first turns on has a different
  prefix from the one before it.
- Guardrail trips roll the optimizer back to shadow automatically. The gateway
  checks every 5 minutes (`measure.Run` in `internal/cli/gateway.go`), so a trip
  takes effect within that interval. See [measurement.md](measurement.md) section 4.
- Stored `shadow_savings` rows written before these optimizers existed use the
  provisional names `dedupe_tool_results`, `strip_noise` and
  `truncate_oversized_output`.
