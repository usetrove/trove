# Session record

Written 2026-12-08. Code: `internal/sessrec`.

One record per session, and one per turn inside it, in the same shape for every agent. It is built from data Trove
already has and adds no storage: `FromEvents` takes parsed history events (`internal/logs`), and `Load` reads the
history, hook, test and plan-meter tables. Nothing calls it yet.

## The no-text rule

A record holds numbers, booleans, hashes and short checked codes (model ids, versions, effort levels, phases). It
has no field that could hold text. Model ids, tool names, hashes, versions, effort levels, entrypoints and phases are
checked against strict patterns again when a record is built, so a changed or hostile log cannot add free text. The
Bash command text that `internal/logs` holds in memory for `trove fix` is not copied. `TestNoTextReachesTheRecord`
plants a canary string in every text spot of a fixture (prompt, thinking, answer, Bash command, Grep pattern, tool
output, compaction line), builds records from the events and from a scanned database, and fails if the canary
appears.

## Turn

| Field | Meaning |
|---|---|
| `n` | Position in the session after sorting by time, then the parser's turn number |
| `ts` | Request time, unix ms |
| `agent` | `claude_code`, `codex` or `gemini_cli` |
| `agent_version`, `model`, `effort`, `turn_effort`, `entrypoint` | As in [logs.md](logs.md) "Token detail" |
| `phase`, `compacted`, `sidechain`, `agent_key` | Where the request sits in its agent's conversation ([logs.md](logs.md)) |
| `input`, `cache_write_5m`, `cache_write_1h`, `cache_write_na`, `cache_read`, `output` | Disjoint usage buckets |
| `thinking` | The part of `output` spent on reasoning. Already inside `output`. `null` = unknown, not 0 |
| `idle_gap_ms` | Time since the session's previous turn, of any agent key. -1 for the first turn |
| `cache_age_ms` | Time since the last earlier turn with the same agent key that wrote or read cache. -1 when there is none or the agent does not report cache use |
| `context_tokens` | `input + cache_read + cache_write_*` of this request |
| `tools[]` | `name`, `input_bytes`, `result_bytes` (0 when no result was seen), `result_hash`, `error` |

## Session

| Field | Meaning |
|---|---|
| `key` | Hashed session key, as `internal/logs` writes it (`c-…` for Claude Code) |
| `agent`, `first_ts`, `last_ts`, `turns` | |
| `compactions` | Turns with `compacted` set |
| `subagents` | Distinct non-empty agent keys in the turns, plus, in `Load`, those in `subagent_runs` |
| `spawns_hooked` | Agent calls the PreToolUse hook saw (`subagent_spawns`). `null` when it saw none |
| `tool_output_bytes` | Sum of `result_bytes` |
| `large_results` | Results over 6,000 bytes (the `internal/features` threshold) |
| `tests` | `runs`, `passed` (exit 0), `failed` from `test_runs`. `null` when none was recorded |
| `cache_hit_rate` | `cache_read / (cache_read + cache_write + input)`. `null` when cache use is not reported or there were no input tokens |
| `meter[]` | Plan-meter readings (`limit_samples`) taken between `first_ts` and `last_ts`, from any session because the meter is per account. `same_session` marks this session's own. Empty when none |

Hook rows are joined on the session key with any `~N` idle suffix removed. `Load` picks the sessions with at least
one request in the window and reads all their requests, so the first turn in the window is measured against its
real predecessor. The history tables keep no turn number and no result hash, so a loaded record numbers turns by
time and leaves `result_hash` empty.

## Who observes what

`Observes` has one flag per field. A field an agent cannot see is left at its zero value (`""`, 0, `false`,
`null`, -1 for `cache_age_ms`), even if an event carries something there. It is never filled in or estimated.

| Field | Claude Code | Codex CLI | Gemini CLI |
|---|---|---|---|
| `model`, `input`, `cache_read`, `output` | yes | yes | yes |
| `cache_write_5m`, `cache_write_1h` | yes | no (no TTL split) | no |
| `cache_write_na` | yes (writes without a split) | yes | no (not reported) |
| `thinking` | yes | no (not mapped) | no (folded into output) |
| `agent_version`, `effort`, `turn_effort`, `entrypoint` | yes (observed fields) | no | no |
| `phase`, `compacted`, `agent_key` | yes (observed fields) | no | no |
| `sidechain` | yes | no | yes |
| tool `name`, `result_bytes`, `result_hash` | yes | yes | yes |
| tool `input_bytes` | yes | no | no |
| tool `error` | yes | no | yes |
| `subagents` from `subagent_runs`, `spawns_hooked`, `tests`, `meter` | yes (hooks, status line) | no | no |

The Claude Code value (`sessrec.ClaudeCode`) names the source of each field in a comment. Codex and Gemini CLI are
unverified on a real install (see [logs.md](logs.md)), and their hook rows use keys that do not match their history
keys, so no hook data is joined for them.
