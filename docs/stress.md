# trove bench stress

A five-layer stress suite for the optimizer engine and the gateway. It runs offline: no provider call, no spend,
no outbound network (the upstream is a local fake). It writes only to a scratch folder that it removes at the end,
and it refuses to run if that folder resolves to your real Trove data folder.

```
trove bench stress --mode smoke --strict                  # CI: fails on any failure, skipped layer or skipped check
trove bench stress --mode full --soak 4h --out ./stress-nightly
trove bench stress --layers realism --replay-dir ~/.claude/projects --out ./replay
trove bench stress --layers fuzz,faults --seed 20261108 --json
```

The headline gives the totals: `# trove bench stress: PASS. 312 checks passed, 0 failed, 0 skipped`.
Exit status is non-zero if any check fails, if any selected layer is skipped entirely (a skipped layer proves
nothing), or, with `--strict`, if any check is skipped. Each failure lists the case, the broken invariant, the
input's size and short hash (never its content), and a repro command.

## Layers

1. **realism**: seeded random sessions across prefix size, cache hit and expiry, session length, model, tool mix,
   output size and repeat and noise rates, plus named edge cases. It is the only layer that reports savings, and
   every figure is labeled *estimated*. It ranks the parameters that move the saving and marks each against a noise
   floor (the statistic after shuffling savings across sessions). It runs on the default Claude Code path, where
   the cache-breakpoint optimizer does not apply.
2. **fuzz**: hostile inputs (huge outputs, a body over the engine's size limit, binary and invalid UTF-8, very long
   lines, CRLF, ANSI floods, regex-style backtracking inputs, 10,000-deep nesting, empty and malformed requests),
   each run through the full pipeline and through every optimizer alone, plus the tool-level entry points. Sessions
   here use a configured custom agent, so cache-breakpoint is exercised.
3. **invariants**: the checkers must catch deliberately broken inputs (a changed tool id, truncated JSON, growth past
   the declared overhead, an early-prefix edit, an unknown stored blob, an invalid request that was changed), and the
   engine must be deterministic when eight goroutines share one instance.
4. **load**: concurrent engine and gateway sessions with p50 and p99 latency (measured, not asserted), a SQLite
   contention check that every row is accounted for, a goroutine and retained-heap check after load, and a soak whose
   heap trend fails above 2 MiB/min for runs of a minute or longer.
5. **faults**: upstream 500, 429, 529, connection reset, hang, partial stream, malformed SSE, bad gzip, a full store
   (the recorder refuses every row), a panicking optimizer, a cancelled context, a hook that hangs on stdin, a hook
   given garbage, an unknown hook event, and the storage cases:
   - *kill mid-write*: simulated. The partial temporary file an interrupted write leaves is created by hand, because
     the store writes to a temporary name and renames it into place. Reopening must neither serve it nor lose complete
     entries. The store is not killed mid-call.
   - *corrupted store*: real. A stored output is tampered with on disk, and a database file is overwritten in place.
   - *full disk*: simulated at the storage seam. No disk is filled. The recovery store's refusal is injected, and the
     database write failure is real: writes go through a closed handle.
   - *read-only folder*: real, through SQLite's read-only mode, which is enforced by SQLite and not by file
     permissions, so it works the same when run as root.

   Every case must fail open. The dead-MCP-server case starts the real `trove mcp` as a child process over stdio,
   kills it while a call is in flight, and checks that calls fail rather than hang, and that hooks and the gateway still work.

## Replay of local session logs

`--replay-dir` reads Claude Code session logs (JSONL) and runs the engine on requests rebuilt from them. The rules
it keeps:

- Files are opened read-only and streamed. A test checks that a replay leaves the logs byte for byte unchanged.
- Rebuilt requests live in memory for one engine call each. Tool calls paired with their results live in memory
  for one session at a time.
- The result holds counts and byte totals per optimizer, and an estimate of tokens removed. It holds no message
  text, no file path and no session identifier. A test plants a canary string in the logs (in prompts, tool output,
  file text and file paths) and checks it never appears in the output or in the per-session results.
- A malformed line is skipped. A file that cannot be opened or streamed is counted as unreadable.
- Nothing is written to the scratch folder, and nothing is written to git.

### What replay covers

Every figure replay reports is an estimate.

Request level, on sampled requests rebuilt from the logs:

- `noise_normalizer` and `duplicate_result_collapser`, on.
- `output_trimmer`, in shadow.

Hook level, on every tool call of each session's main thread. Each call is paired with its result in memory and run
through the hook's own shadow path (`hooks.ReplayEstimate`), one hook at a time:

- `hook_repeat_read`, `hook_read_limit`, `hook_large_output`, `hook_quiet_commands`
- `noise_normalizer`, `output_trimmer`, `hook_output_dedup`, `hook_read_outline`, `hook_output_preview`

The engine gets an in-memory ledger, no recovery store and no environment. A Read's file is described from the
text the log recorded, not the disk as it is today. Nothing is written.

Each use is valued the way `measure.UseValuer` values a recorded one. Tokens kept out at a tool result are worth one
cache write on the next request, then a cache read on every later request of the session. A request that read
nothing from the cache counts as a write again, and the count stops at a compaction. Text that enters after a
compaction boundary, such as a warning on the prompt typed after a `/compact`, is carried from the first request
after it. Declared overhead from the technique registry is charged the same way:

- The 351 tokens of Trove's MCP tool definitions are charged on every request, for each hook that needs the server
  (`output_trimmer`, `hook_output_dedup`, `hook_read_outline`, `hook_output_preview`). Each hook's figure is
  charged in full, as if it were the only one on, so the per-hook figures do not add up. The policy replay below
  charges them once per session.
- Per-use text (`hook_repeat_read`'s denial, `hook_large_output`'s hint) is charged on each use, unless the hook's
  own estimate already nets it out.

Values are API-equivalent dollars at list prices.

Rebuild guards, from turn timestamps and context size (`hooks.ReplayGuards`). Replay uses the guards' own settings,
cache-lifetime reading and decision, in shadow, and each guard acts at most once a session:

- `hook_cold_resume`: a typed prompt after an idle gap longer than the cache lifetime.
- `hook_model_switch`: a request on another model while the previous one's cache was warm.
- `hook_cold_compact`: a manual `/compact` after the cache expired.

Guards change nothing, so they report triggers and the cache rebuild each would have flagged, not tokens removed.
Each trigger is charged the guard's declared text, reported both as tokens and as what that text was worth over the
rest of the session. The cold-compact guard's text comes before the compaction it would have stopped. In a log
where that compaction went ahead, the compaction summarised the text away, so it is worth nothing.

The summary lists each built T1 technique that replay does not run under `not_replayable`, with the reason. These are
the cache-placement and cache-lifetime techniques, configuration changes, Autopilot, the MCP tools, in-flight dedup
and the spend cap. A test keeps every built T1 technique either replayed or listed.

Per-session results are kept in memory, by session index, so policies can be compared. They are never marshalled.

### The decision

Replay ends with one decision line, which is also in the report's notes and in the JSON (`replay.decision` and
`replay.verdicts`). For each hook it uses the per-session results and the same sample the guardrail's net-value
rule waits for: `measure.MinValuedUses` uses from `measure.MinValuedSessions` sessions.

- **worth a trial:** the net value is positive. The value is an upper bound, so a live trial or Autopilot has to
  confirm it.
- **leave off:** even the upper bound does not cover the hook's overhead.
- **too few uses:** below the guardrail's sample.
- **not judged:** `hook_large_output` and `hook_quiet_commands` have no size estimate.

Guards are not decided: they change nothing.

The fixture logs are files in `internal/stress/testdata/replay`, so the command can be run on them:

    trove bench stress --layers realism --replay-dir internal/stress/testdata/replay

The fixtures hold one session with uses, so every sized hook is "too few uses" there. A test keeps the files equal
to the fixture writers; regenerate them with `go test ./internal/stress -run TestReplayFixtureFilesAreCurrent
-update-replay`.

### What replay cannot see

- **Fetch-backs.** The logs do not show which shortened outputs the agent would have fetched back with
  `trove_fetch_full`. Hook values leave out that cost, so they are upper bounds.
- **Behaviour change.** The later turns are the ones the agent took without the hook. A denied read, a hint or a
  quieter command would have changed them.
- **The system prompt and tool definitions.** The logs do not contain them, so rebuilt requests are smaller than real
  ones.
- **Subagents.** Only the main thread's calls are replayed.
- **The cold-resume guard's resume case and the plan-limit share.** Only the idle case and the token threshold are
  used.

Each hook is replayed on its own, so the hook figures overlap and do not add up. `hook_large_output` and
`hook_quiet_commands` act without a size estimate, so only their uses and overhead are counted. A repeat read counts
as unchanged when both reads returned the same text. A model switch is read from consecutive requests, and Claude Code
also switches models by itself.

## Policy replay

```
trove bench replay-policies --replay-dir ~/.claude/projects
trove bench replay-policies --replay-dir ~/.claude/projects --json
```

It answers the source plan's week 1 question: is switching items on and off by rule worth it, compared with leaving
them on? It runs the same hook and guard replay as above (code: `internal/stress/policy.go`), skips the gateway
optimizers, and compares three policies over every replayed hook and guard:

- **always_on:** every item on in every session.
- **switching:** each item decided once, at session start, by the rules in
  [`internal/stress/policy_rules.toml`](../internal/stress/policy_rules.toml), from the same repo's earlier sessions
  only. That keeps PRINCIPLES.md rule 5 (nothing that changes the cached prefix switches mid-session) and follows owner
  decision D2.
  The repo is the log's working directory hashed under a salt made for the run, in memory; neither the directory nor
  the hash is ever output. A repo's first session has every item on, and so does a session whose log has no working
  directory.
- **hindsight:** an item is on in a session only when it saved net tokens in that session. It needs the session's
  own outcome, so it is an **upper bound** that no policy could ship, and it is labeled as one.

Guards are on in every policy: they change no request, so a replay sees only their cost.

Trove's MCP tool definitions are loaded once in a session, however many hooks need them, so a policy pays their
351 tokens once in each session where any of those four hooks is on, and nothing where all four are off. The
registry marks the shared cost (`overhead_shared_as` in `internal/technique`). Hindsight keeps those hooks in a
session only where together they save more than the definitions cost.

### The rules

| Rule | Items | On when, over the repo's last 3 sessions |
| --- | --- | --- |
| output_heavy | output_preview, output_dedup, output_trimmer, noise_normalizer, large_output | an average of at least 1 tool result over 6,000 bytes per 20 tool calls |
| big_reads | read_outline, read_limit | at least 1 Read result over 40,000 bytes |
| repeat_reads | repeat_read | at least 2 repeat reads (same Read input and text as an earlier Read of the session) |
| noisy_commands | quiet_commands | at least 1 command on the quiet-commands allowlist |
| guards | cold_resume, model_switch, cold_compact | always |

The source plan gates all tool-output shrinking on heavy output, so the trimmer, the noise normalizer and the
large-output hint follow the preview's rule. The table is data: a test refuses a table that leaves an item out,
names one twice, or uses an unknown signal. Thresholds are a first guess, not measured values. The report counts
each rule's decisions: on (and how many of those were a repo's first session) and off.

### What it reports

Per policy, all estimated: tokens saved, overhead paid and the net, as cache writes and reads over the rest of each
session (the replay's valuation); the net per closed task and over open tasks, reported apart (tasks are the session
record's, [session-record.md](session-record.md#tasks)); and how often items were off, in total and per item. Then the
share of always-on's saving (and of its net) that switching keeps, and the share of its overhead it avoids.

When Trove has a usable limit fit (`limitfit.json`, [limit-fit.md](limit-fit.md)), each policy's net is also shown
as a share of the 5-hour and weekly limits, with the fit's 90% interval, by the same math Autopilot's limit weigher
uses. The interval is wider than the exact one: models are added, and the saving's low end is netted against the
overhead's high end. With no usable fit, the report shows tokens only and says why.

Output holds counts, token totals and percentages only: no session key, repo hash, path or text. A canary test
covers the JSON and the text.

### The decision line

From the source plan's rule, checked in this order:

1. always-on nets at least as much as switching: **ship always-on, skip rules**.
2. hindsight nets more than switching by over twice always-on's net (always-on's net positive):
   **a richer policy may pay**.
3. switching keeps at least 90% of always-on's saving and avoids over half its overhead: **keep rules simple**.
4. otherwise, or when no hook kept anything out: **no decision**, with the figures.

### What policy replay cannot show

Everything under [What replay cannot see](#what-replay-cannot-see) applies. Above all, replay cannot show behaviour
change: the later turns are the ones the agent took with every item off. So only T1 items (lossless or recoverable)
are compared. T2 and T3 items change what the model does, and need live sessions. Also:

- A policy's total adds items replayed one at a time, so where two act on the same output it is counted more than
  once. Every policy shares that bias.
- A use counts toward the task it happened in, although what it keeps out is carried into later tasks of the
  session. Per-session overhead is split over tasks by their requests.
- Switching reads the logs' sessions in the order they started. It cannot see what a hook being on would have
  changed in the signals of later sessions.

## Cost rule: visible tokens

The cost-bound invariant compares *visible* tokens, not JSON bytes. Visible text is every string in the request
except protocol markup: types, roles, IDs, model names and cache-control markers. Tokens are that text at 3.5 bytes
per token, which is an estimate, not a provider count.

This matters for the cache-breakpoint optimizer, which declares zero overhead tokens. The provider's prompt-caching
page (read 2026-11-08 at platform.claude.com) says that cache breakpoints add no cost, and that cache writes on the
5-minute TTL bill at 1.25 times the base input price, with reads at 0.1 times. The page does not say whether the
markup bytes of a marker are billed, so the cost rule does not count them, and the test that pins this is
`TestCacheBreakpointsOverheadIsZeroVisibleTokens`. The test shows that the markers change the bytes, leave the visible
text in order unchanged, and add no visible tokens. The one shape change it allows is the system prompt moving from a
string into a one-block list, which a marker needs.

## Rules this command keeps

- Layers 2 to 5 never carry savings. The savings block exists only on the realism layer, and a test checks the JSON.
- A skipped check is never counted as a pass, and a skipped layer fails the run.
- Every number is labeled *measured* or *estimated*, or is a pass or fail count.
- Realism savings are at list price on pinned models. They exclude Trove's own tool definitions, which adapters add.
  They are simulations, not a bill. Realism and the scripted workflows leave out behavioural optimizers
  (`verbosity_steer`). Their replies are fixed, so such an optimizer could only show its added text there, never
  its effect; it is judged by a live session A/B. The safety layers (invariants, faults, fuzz, load) still run it.
- Nothing is written outside the scratch folder, and the report holds no content, key or path.

## Continuous integration

`.github/workflows/stress.yml` runs three jobs:

- **smoke**: every push and pull request, on Ubuntu and Windows, with `--strict`. The report goes to the job summary.
- **race**: every push and pull request, on Ubuntu: `go test -race -count=1 ./internal/stress/`.
- **nightly**: every night and on demand, on Ubuntu and Windows, `--mode full --strict --soak 60m`.

Nothing is uploaded. Actions are pinned to the same commits as `ci.yml`.

### Per-optimizer checker (merge gate)

`ci.yml` also runs `TestEveryOptimizerPassesItsChecker` (`internal/stress/checker.go`) on every push and pull request.
Every optimizer in `optimize.Pipeline` and `optimize.ToolPipeline` runs **alone**, switched on, over five scripted
workflows with failure output (`fix-failing-test`, `debug-with-logs`, `dependency-upgrade`, `incident-log-forensics`,
`json-log-triage`), as Claude Code and as a custom agent, at a fixed seed. It fails unless the optimizer:

- keeps every failure line of the original output visible to the model (as-is or with colors removed), including
  JSON log records with `"level":"error"`,
- leaves no trim marker naming an output the recovery store does not hold byte for byte,
- leaves each request a byte prefix of the next (cache markers aside),
- gives byte-identical output on a repeat run of the same session,
- breaks no other invariant (pairing, cost bound, recovery, fail-open).

A new optimizer is covered as soon as it is registered. `TestCheckerCatchesBrokenTransforms` keeps the gate honest:
transforms that drop failure lines, rewrite earlier history, differ between runs, or write a trim marker with nothing
stored behind it must each fail it.

## Verification status

- Smoke mode on Windows (Go 1.27.3): all layers pass, except the storage-corruption case described below.
- `go test ./internal/stress/`: passes.
- Replay run on the developer's own session logs (213 files): completes, with no unreadable files.
- Full-mode fuzz layer: run in full; results recorded in the change summary.
- Race detector: not verified locally. The race-enabled test build failed inside the cgo tool here (exit status 2).
  The race job in CI is the first real run of it.
- Linux: not run locally. The CI smoke and race jobs are the first Linux runs.

## Defects found by this suite (fixed, pending review)

**Recovery served tampered output as genuine.** `recovery.Store.Get` returned stored bytes without checking they
hash to the ID. The fix hashes every byte, compares in constant time, removes a mismatched file, and returns
`ErrNotFound`. The MCP caller returns that as an error result, so the model is told the output is unavailable. Tests
use the failing stress input as a fixture (`internal/recovery/testdata/tampered`), and they fail with the check
disabled.

**The engine transformed bodies that are not valid JSON.** `optimize.ParseRequest` accepted raw control bytes in
strings and very deep nesting, and the cache-breakpoint optimizer rewrote them. The fix validates the input with
`json.Valid`, rejects nesting past `MaxNestingDepth` (128), and forwards such bodies unchanged. The fuzz inputs are
fixtures (`internal/optimize/testdata/invalid-json`), and a sync test keeps them equal to the corpus.

Cost of the validation (measured on this machine, Go 1.27.3, Windows; warm = bytes in cache, cold = fresh copy):

| Body | Validate, warm | Validate, cold | Existing scan, warm | Depth scan, warm |
|---|---|---|---|---|
| 100 KB | 0.27 ms | 0.32 ms | 0.06 ms | 0.03 ms |
| 1 MB | 3.0 ms | 3.1 ms | 0.84 ms | 0.32 ms |
| 8 MB | 24 ms | 24 ms | 6.4 ms | 3.0 ms |

Validation is about 350 MB/s and is dominated by `json.Valid`. A request is validated on input, and again on the
output when an optimizer changed it, so a changed 1 MB request adds about 6 ms. Unchanged requests pay one
validation. That is above the 5 ms p50 budget for large bodies. Options: drop the output validation (edits are span
replacements of already-validated bytes), or write a faster validator. Not decided.

## Known gaps

- The `profile` label from the session sampler has no effect in the simulator, so it is left out of the ranking.
- Realism savings are simulated, not measured against a real bill.
- Full mode is designed for a long run. Its fuzz layer ran in full locally; the other layers at full size, and the
  60-minute soak, run in the nightly job.
