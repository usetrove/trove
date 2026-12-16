# Gateway (pass-through mode)

`trove gateway start` runs an opt-in local gateway on 127.0.0.1. Pointing Claude Code and Codex CLI at it is
opt-in too: only `trove setup --gateway` does it, and only with your consent. `trove undo` reverses that exactly,
and `trove gateway stop` puts back the gateway setting Trove changed (the previous value, or no value if there
was none). `trove doctor` warns if a local gateway address is set and nothing is listening there. Nothing in the
request or response is modified in this mode; Trove only records metadata.

## Routes
- `/anthropic/...` forwards to `upstreams.anthropic`, `/openai/...` to `upstreams.openai`. Any path
  under those prefixes is forwarded verbatim, so new API features keep working.
- `/trove/health` returns status JSON.
- Optional routes, off until configured under `[upstreams]` in `~/.trove/config.toml` (or
  `TROVE_UPSTREAMS_VERTEX`, `_FOUNDRY`, `_BEDROCK`):
  - `/vertex/...` forwards to `upstreams.vertex` (an origin such as `https://aiplatform.googleapis.com`).
  - `/foundry/...` forwards to `upstreams.foundry`, a base URL that keeps its path
    (`https://<resource>.services.ai.azure.com/anthropic`).
  - `/bedrock/...` forwards to `upstreams.bedrock` (an origin such as
    `https://bedrock-runtime.us-east-1.amazonaws.com`).
  - `/compat/<name>/...` forwards to the `[[upstreams.compat]]` entry with that name (see below).
  Point the matching Claude Code variable at the route: `ANTHROPIC_VERTEX_BASE_URL`,
  `ANTHROPIC_FOUNDRY_BASE_URL`, `ANTHROPIC_BEDROCK_BASE_URL`, each set to
  `http://127.0.0.1:8787/<route>` (names per the Claude Code docs, checked 2026-11-04). The cloud
  routes are tested with fake servers only, not live.

## Guards
- Binds to loopback only (`--listen` with a non-loopback address is refused).
- Requests whose `Host` is not `localhost`, `127.0.0.1` or `[::1]` are refused (DNS rebinding), as is any
  request with an `Origin` header (web pages).

## API keys only
- Anthropic: the credential must be in `x-api-key`, and it must have the shape of a Claude Console API key:
  `sk-ant-api` plus two digits and a dash (`sk-ant-api03-...`), or `sk-ant-usr-` for an identity-backed
  personal key, then at least 32 key characters. The `sk-ant-usr-` prefix is confirmed by a live run: a
  106-character `sk-ant-usr-` key was accepted by Anthropic's API on 2026-11-07 (`trove hooks probe --live`).
  The get-api-key and authentication pages (read 2026-11-07) show `sk-ant-api03-...` and describe personal keys,
  but do not list the `sk-ant-usr-` prefix. Any other key is refused: OAuth tokens (`sk-ant-oat...`, reason
  `oauth_token`), admin keys (`sk-ant-admin...`, reason `admin_key`), and anything else
  (`unrecognized_credential`), including OpenAI keys and unknown `sk-ant-` prefixes. An `Authorization` header is
  allowed only if it repeats the same value (Claude Code's `apiKeyHelper` sends both). A bearer-only request, a
  different bearer, or an OAuth value in `anthropic-beta` is refused. `trove hooks probe --live` applies the same
  check to `ANTHROPIC_API_KEY` before it starts any run.
- `trove setup` checks the key only when it is in `ANTHROPIC_API_KEY`. A key supplied through Claude Code's
  `apiKeyHelper` is not validated by setup: setup cannot read the helper's output, so it accepts the helper's
  presence as evidence. The gateway still checks every request's key, so a non-Console key fails closed there.
- OpenAI (an allow-list; it fails closed): only `Authorization: Bearer sk-...` is accepted. Everything else is
  refused with 401, including a ChatGPT or Codex login (Sign in with ChatGPT, a Codex access token, an agent
  identity, a personal access token, anything from `~/.codex/auth.json`), any JWT, the `chatgpt-account-id` header,
  a claude.ai token, and any credential type Trove does not recognise (reason `unrecognized_credential`). OpenAI
  does not document its key formats, so the `sk-` prefix is a heuristic: if OpenAI changes the format, a real key is
  refused (never a login accepted). `trove setup` also refuses to point Codex at the gateway unless `OPENAI_API_KEY`
  is set or `[history] plan = "api_key"`, and Trove never opens `~/.codex/auth.json` to find out.
- `/compat/...` also refuses a JWT whose claims say OpenAI issued it (an `iss` naming openai.com, or a claim under
  `https://api.openai.com/`), so a Codex ChatGPT login pointed at a compat route is not sent to a third-party server.
  Other JWTs are fine there, because other servers' keys may be JWTs.
- Enterprise and Team organizations: supported when developers use an API key (a Claude Console key,
  `ANTHROPIC_API_KEY`, or `apiKeyHelper`), because that is an ordinary `x-api-key` request. Developers who
  sign in to Claude Code with a claude.ai account use an OAuth login, even on Enterprise, and are refused.
  (Per code.claude.com/docs/en/authentication, checked 2026-11-03.)
- Every claude.ai login is refused on every route, on any plan: Free, Pro, Max, Ultra, Team and Enterprise.
  Signals: an OAuth value in `anthropic-beta`, a credential starting `sk-ant-oat` (from `/login` or
  `claude setup-token`; the prefix is an assumption, kept as a second signal), and on `/anthropic` a bearer
  token with no `x-api-key` (this also refuses Console OAuth and federation tokens). The message says gateway
  mode needs an API key or cloud credential, and to use a subscription remove the custom endpoint
  (`trove undo`) and use the Trove plugin.
- `/vertex`: a Google bearer token. `/foundry`: `x-api-key`, `api-key` or an Entra ID bearer token (a JWT is
  normal there, so the JWT heuristic does not apply). `/compat/...`: the agent's bearer key, or none when the
  entry says `auth = "none"`; keys there are opaque, so only a ChatGPT `chatgpt-account-id` header is refused.
- `/bedrock`: an Amazon Bedrock API key (`AWS_BEARER_TOKEN_BEDROCK`) is forwarded. An AWS SigV4-signed request is
  refused with an explanation. SigV4 signs the request body hash and the `Host` header, so any change breaks it, and
  a request signed for `127.0.0.1` would not match AWS's own host anyway. Trove never holds AWS credentials to
  re-sign.
- Refusals are HTTP 401 in the provider's own error shape with a plain message. Credentials are only
  compared in memory, never logged, stored or echoed.

## OpenAI-compatible servers (self-hosted and open-weight)
For OpenAI-format agents such as Codex CLI, OpenCode or your own code. Claude Code is not supported against
non-Claude models through any gateway (Anthropic's docs, checked 2026-11-04).

```toml
[[upstreams.compat]]
name = "vllm"                         # the route is /compat/vllm/...
base_url = "http://10.0.0.5:8000/v1"  # https, or http for localhost and private networks
auth = "bearer"                       # or "none" for an open server
input_per_mtok = "0.60"               # optional custom rates, USD per million tokens
output_per_mtok = "2.40"
cache_read_per_mtok = "0.15"          # optional
gpu_hourly_usd = "2.50"               # optional: your machine's hourly cost, for a GPU-hour estimate
```

The request path after `/compat/vllm` is appended to `base_url`. If your agent's base URL is
`http://127.0.0.1:8787/compat/vllm/v1`, set `base_url` to the server origin without `/v1`.

- Pricing: custom rates price each row (labeled estimated, version `custom:<hash>`). Rows without rates have no
  cost. `gpu_hourly_usd` is applied in `trove report`, not per row: your hourly cost divided by the tokens measured
  over busy time and over the whole span, with utilization. Both are estimates.
- Usage: from Chat Completions responses. For a streamed reply, usage appears only if the agent sets
  `stream_options.include_usage`; otherwise the row has no token counts (never a guess).
- `trove report` adds latency (p50, p95), time to first byte (streamed requests only; first response byte, not
  first generated token), and output tokens per second, all measured.

## Session kind
Add the header `X-Trove-Kind: automated` (or `interactive`) to label a session; anything else is `unknown`. Claude
Code: `ANTHROPIC_CUSTOM_HEADERS="X-Trove-Kind: automated"`. The header is removed before forwarding. Trove does not
infer kind from the User-Agent. `trove report` shows spend by kind when any request declares one.


## What is recorded (metadata only)
One row per response: provider, model, endpoint (no query string), streamed, status, latency, time to
first byte (`ttft_ms`; for streams, the first SSE bytes, not the first generated token), token buckets,
`usage_raw` (the provider's usage object, numbers only), `service_tier`, cost from `internal/pricing`
(only when every part was priced exactly; otherwise empty), agent label and version, session key.

## Session key
1. Claude Code's `x-claude-code-session-id` header, hashed.
2. Otherwise a SHA-256 of the system prompt / instructions plus the first user message.
   Limits: identical prompts in different runs share a key (split only by the idle gap); an agent
   that rewrites its first message or system prompt each turn fragments into many sessions.
3. A gap longer than `gateway.idle_minutes` (default 30) starts a new session.

## Healthcare
Anthropic's HIPAA configuration does not cover Claude Code routed through a third-party cloud provider or a
gateway (legal-and-compliance page, checked 2026-11-04). If you rely on a BAA, use the Trove plugin only.

## Effort and thinking controls

Added 2026-11-24. Three request optimizers change how hard the model thinks. All are gateway-only (API-key traffic),
off by default, technique class effort (T3), and need a benchmark verdict before Autopilot may name them. Each is a
pure function of the request, so the same history gives the same bytes (rule 5).

| Optimizer | What it does | Cache |
|---|---|---|
| `effort_tool_turns` (C6) | Lowers the top-level `output_config.effort` to `low` on a tool turn | Only on models measured to keep the cache ([effort-check.md](effort-check.md)) |
| `effort_routine_prompts` (B28) | Adds an empty `system` message with `output_config.effort: low` right after a routine prompt ("continue", "go ahead", "run the tests"), and one with the request's own level after the next prompt that is not routine | The top-level value never changes and every change stays where it was first sent. The docs give this as the way to keep the cached prefix |
| `thinking_clear` (B29) | In sessions of about 100k tokens or more, adds `context_management` with `clear_thinking_20251015`, keeping the last 2 turns' thinking | Breaks the cache where it clears, so every new turn rewrites the context after the thinking it newly clears |

### `effort_routine_prompts`

Verified 2026-11-24 at platform.claude.com/docs/en/build-with-claude/effort-per-message:
- **Shape:** `{"role":"system","content":[],"output_config":{"effort":"low"}}` placed in `messages`.
- **Header:** `anthropic-beta: mid-conversation-output-config-2026-07-01`.
- **Timing:** placed directly after a user turn with new input, the reply to that turn uses the new level. A turn
  that only returns tool results is not new input, so the level holds for the whole turn, tool calls included.
- **Supported models:** Fable 5.2 and 5.1, Mythos 5.2 and 5.1, Opus 5.5, Opus 5, Sonnet 5.5, Haiku 5.5. Every other
  model is left alone.
- **Documented 400s, all avoided:**
  - no beta header;
  - a model without support;
  - Sonnet 5.5 with `thinking.type` `between_tools`, or Haiku 5.5 with `disabled` (both skipped on every model).
- It also never acts on a conversation that already has a system message, or when the request sets no effort or
  sets `low`.

The prompt is read from the user message's one text block that is not a `<system-reminder>` and classified in memory
by the same classifier the routine steer uses (internal/routine). Nothing of it is stored.

The gateway adds the beta to the request's `anthropic-beta` header only when the changed body is forwarded. It
keeps the client's own values. In-flight dedup and keep-warm pings see the same header.

### `thinking_clear`

Verified 2026-11-24 at platform.claude.com/docs/en/build-with-claude/context-editing:
- **Shape:** `context_management.edits[{type: clear_thinking_20251015, keep: {type: thinking_turns, value: N}}]`.
- **Header:** `anthropic-beta: context-management-2025-06-27`.
- **Server side:** clearing happens on the server; the client keeps the full history.
- **Cache:** "the cache is invalidated at the point where clearing occurs".
- **Defaults:** Opus 4.5 and later, Sonnet 4.6 and later, Haiku 5.5 and later, Fable and Mythos keep all earlier
  thinking by default.
- **Response:** reports `context_management.applied_edits[].cleared_thinking_turns` and `cleared_input_tokens`.
- **Ordering:** the strategy must come first in `edits`. Trove never adds it when the client sent its own
  `context_management`.

**Not documented:** the page also says "On models with preserved thinking, server-side context management never
invalidates thinking blocks" and lists Opus, Sonnet and Haiku 5.5 among those models. It does not say whether
clearing removes earlier thinking on them. That is one reason the optimizer is shadow first. The response's
`applied_edits` would show it once it runs.

Each request where it would act records an estimate in `optimizations_applied` (estimated from byte sizes):
- `saved_tokens`: the old thinking it would not send, which was read from the cache;
- `lost_cache_tokens`: on the first request of a new turn, the context after the thinking that turn newly clears,
  which would be written to the cache again.

`measure.ThinkingClearShadow` weighs both sides over 14 days:
- with the [plan-limit fit](limit-fit.md) when it converts every model seen (per-type weights, or API prices on the
  fitted scale), in % of the weekly limit;
- otherwise with API list prices, in USD.

Autopilot refuses to move it out of shadow unless that is net positive over at least 20 requests. The thresholds
(100k tokens, keep 2 turns, 20 requests) are placeholders.

## Clearing old tool results (`tool_clear`, shadow only)

Added 2026-12-13 (technique C33). Gateway only (API key), off by default, and **shadow only**: setting it to `on` runs
it in shadow. It estimates what context editing's tool-result clearing would do. It never changes a request yet.

Read 2026-12-13 at platform.claude.com/docs/en/build-with-claude/context-editing. The first 40% of the page was read
word for word; the rest was read only as a summary, so nothing below relies on it:
- **Shape:** `context_management.edits[{type: clear_tool_uses_20250919, trigger: {type: input_tokens}, keep: {type:
  tool_uses}, clear_at_least: {type: input_tokens}}]`, plus `exclude_tools`, which Trove does not set.
- **Header:** `anthropic-beta: context-management-2025-06-27`, the same as `thinking_clear`.
- **What is cleared:** "the oldest tool results in chronological order", each replaced with placeholder text. Tool
  inputs stay unless `clear_tool_inputs` is set (Trove does not set it).
- **Cache:** it "Invalidates cached prompt prefixes when content is cleared ... Use the `clear_at_least` parameter to
  ensure a minimum number of tokens is cleared each time. You'll incur cache write costs each time content is
  cleared".

Trove's settings, all placeholders: trigger 150k input tokens, keep the last 5 tool uses, clear at least 50k tokens.
It never adds the field when the request already has `context_management`, its own or `thinking_clear`'s: the order
rule for two strategies is in the part of the page read only as a summary.

**Not documented in what was read:** whether the server works out the cleared set afresh on every request. The
estimate assumes it does, which is the cautious reading. The server then clears the oldest results, outside the last
5, until at least 50k tokens are cleared and the request is back under the trigger. As the history grows, the set grows
on nearly every request, and each time the cache after the first newly cleared result is written again. Each request
past the trigger records (estimated from byte sizes):
- `cleared_tool_uses` and `saved_tokens`: what it would not send;
- `lost_cache_tokens`: the context from the first newly cleared result to the end of the previous request, written
  to the cache again.

`measure.ToolClearShadow` weighs both sides the same way as `thinking_clear`. `trove report` shows the result
under the optimizer's line, and Autopilot would refuse to promote it unless that is net positive. In the test fixture
(24 calls of about 10k tokens) one request saves about 105k tokens and rewrites about 148k. Under this reading a
low trigger loses. The response's `context_management.applied_edits` would show how the server really behaves.
Until that is checked it stays shadow only.

## Known gaps
- Cloud backends (Vertex, Foundry, Bedrock) have no list prices in `pricing.json`, so their cost is empty. The
  Bedrock event stream decoder is tested on hand-built frames; confirm against a real capture.
- Brotli/zstd-compressed responses are forwarded untouched but their usage is recorded as unavailable
  (gzip/deflate are decoded on the side copy).
- OpenAI Responses usage and the exact Anthropic non-streamed usage field list are awaiting official
  schema text (see `usage.New`). Until then those requests are recorded without token counts.
- Anthropic cache writes are priced from the `cache_creation` per-TTL split (verified against the
  prompt-caching docs on 2026-11-03). If the split is missing, or its parts do not add up to
  `cache_creation_input_tokens`, the request is left unpriced rather than guessed.
- Fixtures are hand-built from the documented event shapes, not recorded from live traffic.
- Go may reorder or re-case header names; bodies are byte-identical.
