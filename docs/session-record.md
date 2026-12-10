# Session record

Written 2026-12-08. Code: `internal/sessrec`.

One record per session, and one per turn inside it, in the same shape for every agent. It is built from data Trove
already has and adds no storage: `FromEvents` takes parsed history events (`internal/logs`), and `Load` reads the
history, hook, test and plan-meter tables. `SplitTasks` splits a session into tasks ([Tasks](#tasks)). Nothing
calls either yet.

## The no-text rule

A record holds numbers, booleans, hashes and short checked codes (model ids, versions, effort levels, phases). It
has no field that could hold text. Model ids, tool names, hashes, versions, effort levels, entrypoints and phases are
checked against strict patterns again when a record is built, so a changed or hostile log cannot add free text. The
Bash command text that `internal/logs` holds in memory for `trove fix`, and the edit paths it holds for
task splitting, are not copied. `TestNoTextReachesTheRecord`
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
| `tests` | `runs`, `passed` (exit 0), `failed` from `test_runs`, and `list`: each run's `ts`, `cmd` (the allowlisted command's hash, `cmd_hash`) and `passed`. `null` when none was recorded |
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

## Tasks

`SplitTasks(session, view)` splits a session into tasks. Owner decision D1: a task ends at the first passing
allowlisted test run or the first successful `git commit`, whichever comes first. The turns after the last such
event form an `open` task, reported apart. A session that ends right at a commit or pass has no open task.
A user-marked "done" is planned as a third way to end a task (D1); not yet built.

| Field | Meaning |
|---|---|
| `session`, `index` | Hashed session key; 1-based position in the session |
| `first_turn`, `last_turn`, `turns` | Turn `n` of the first and last turn, and the number of turns |
| `ended_by` | `tests_passed`, `commit` or `open` |
| `usage` | Sums of `input`, `cache_write_5m`, `cache_write_1h`, `cache_write_na`, `cache_read`, `output` |
| `tool_output_bytes`, `tool_errors` | Sum of `result_bytes`; calls with `error` set |
| `test_runs`, `tests_passed_at_end` | Allowlisted test runs in the task; whether the last one passed (false when none) |
| `redo` | How many of the task's end and claimed fixes were followed by a redo (below), at most one each |

**Text stays in memory.** The splitter reads Bash command text and edit paths through a `CommandView`
(`NewEventView` builds one from parsed events: `logs.ToolCall.Command` and `Path`, Claude Code only). It keeps
nothing from them but the `ended_by` code. Paths and test commands are compared as hashes in memory.
`TestNoCommandTextInTasks` plants a canary in commands and paths and checks that it is in no task and no JSON, and
that a task has no string field but `session` and `ended_by`.

**Commit.** A Bash call with no error whose command, split into shell words and simple commands (quotes,
backslashes, and `;` `&` `|` `(` `)` and newlines between commands), has a simple command that is `git`, then
git's global options (`-C <dir>`, `-c <k=v>`, `--no-pager`, ...), then `commit`. Leading `VAR=value` words are
skipped. `git commit --amend`, `git -C repo commit` and `git add . && git commit -m x` count. `echo "git commit"`
does not: the words inside a quoted argument are never commands.

**Passing tests.** The hook's runs (`tests.list`) when it recorded any for the session, each placed at the last turn
that started before it. Otherwise Bash calls in the history whose argument list matches an allowlisted test command
(`hooks.TestMatcher`, the same rule and hash as the hook), passing when the call had no error. Never both, so no
run counts twice. When a commit and a pass fall in one turn, `ended_by` names the call that came first; a hook run
counts as after all of its turn's calls.

**Redo.** A task end, or a claimed fix, opens a window of `RedoWindow` (5) turns. A redo is an edit (Edit,
MultiEdit, Write, NotebookEdit, without error) of a file the task had edited, or a run of a test command the task had
run, inside the window. It is counted against the task that opened the window. A claimed fix is the turn just before
the user's next prompt, when the task has edited a file since its start or its last claim: the agent handed back as
if done. It is read from turn phases, so only Claude Code has claims.

**No command text.** When the view has no command text or edit path for any call of a session (records from
`Load`, Codex, Gemini CLI, a nil view), the whole session is one `open` task. Its totals and hook test runs are
still counted.

### Known blind spots

- Commits made outside the agent (in the user's terminal, an IDE, a git hook that commits) are not seen. The task
  runs on until the next event the agent makes.
- Test runners not in the project's `.trove/commands.toml` under a test name are not seen, nor allowlisted ones run
  in a different form (`go test ./... -run X`, through a script, a Makefile target not listed, a pipe). A task that
  only ran such tests ends at a commit or stays open.
- A commit hidden from shell-word parsing (`sh -c "git commit"`, `eval`, an alias, a script) is missed. A
  `git commit` inside an unquoted `$( )` is counted.
- A commit that git or a pre-commit hook rejected returns an error and does not count. An empty commit that exits 0
  (`--allow-empty`) counts.
- The history keeps no exit code. A test call with an error from a cause other than the tests (a timeout, an
  interrupted call) reads as a failure.
- Claimed fixes are a proxy from turn phases. A hand-back that was a question, not a claim, still opens a window.
- Records from `Load` carry no command text, so they are always one open task. Splitting needs parsed events.
