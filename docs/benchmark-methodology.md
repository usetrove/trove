# Benchmark methodology

How Trove decides whether an optimization saves money without hurting results, and how a benchmark result
becomes something Trove acts on. Two rules frame everything: **honest measurement is the product**, and **a wrong
number is worse than no number**. Every figure is labeled *measured* or *estimated*, and a comparison that cannot be
made fairly is reported as "not estimable" rather than forced into a number.

Sections 1 to 4 describe the benchmark lab. Sections 4a and 11 describe methods that run inside Trove itself, on a
user's own sessions. (Sections 5 to 10 of earlier versions described the lab in detail; that material moved with the
lab, see section 4.)

## 1. What a study is

A study compares setups of one coding agent on fixed tasks: no Trove against one Trove condition, or several
conditions against one registered baseline. It is **paired**: every condition runs once on each task, repeat and
reasoning-effort level, so conditions are compared on the same work, never across different work. Unit and condition
order are shuffled from a seed stored in the study, so drift at the provider is spread across conditions. Each run
gets a fresh container, one pinned agent version and one pinned model ID (never an alias), and API-key authentication
only. No subscription or OAuth credential is ever used.

Pass or fail comes from the task's own tests and is **measured**. Token counts come from provider-reported usage and
are **measured**. Cost is list price applied to those tokens and is **estimated**.

## 2. Pre-registration: locked before the first run

A study is a file that states, before any run: the hypothesis, the primary metric, the baseline, the conditions, the
effort levels, the repeats, the order seed, the analysis settings, the budget and the ship rule. It is then locked: a
lock file records the study file's SHA-256, the commits it was locked at and the time, and is committed before the
first run. The analysis refuses a study file that no longer matches its lock, so a design cannot be changed after
seeing results; a changed design is a new study with a new id. Anything looked at that was not registered is reported
as exploratory.

## 3. The ship rule

A condition is recommended only if **all** of these hold against the registered baseline. The defaults are the
constants Trove enforces (`ShipMinCostReduction`, `ShipSuccessMargin` and `ShipMinPairs` in
`internal/experiment/prior.go`); a study may be stricter, never looser.

1. at least **30** pairs (`ShipMinPairs = 30`);
2. the whole 95% interval of the cost change is at or below **-5%** (`ShipMinCostReduction = 0.05`);
3. the lower bound of the success-rate difference is above **-5 points** (`ShipSuccessMargin = 0.05`);
4. the primary p-value, after Holm correction, is below alpha.

Failing (2) or (3) with the whole interval on the wrong side is "don't ship"; an interval that still straddles a
threshold is "need more data". Success is a guardrail, not something to trade against cost. Intervals resample whole
tasks, because repeats of one task are not independent.

## 4. Where the lab is, and how its results reach Trove

The lab (the `trovebench` harness, its task sets, studies, locks, run scripts and published results) is kept in a
**private** repository, usetrove/trove-data. It moved there from this repository on 2026-12-09. Its method is the one
on this page; its run files cannot be opened from a public clone.

Results reach Trove only as three generated files, which the binary embeds:

| File | What it holds |
|---|---|
| `internal/recommend/defaults.toml` | recommender rules; a rule backed by a study has `evidence = "benchmark"` and a `source` |
| `internal/experiment/priors.toml` | one prior per optimizer a study changed on its own and that cleared the ship rule |
| `internal/autopilot/thresholds.toml` | Autopilot trial thresholds per technique tier, from studies with at least 30 pairs |

Each file's first line names the trove-data commit it was generated at, and is never edited by hand. Each entry that
came from a study names it as `source = "trove-data:<study>@<hash>"`, where `<hash>` is the start of the study file's
locked SHA-256. (Files from before the move use `bench:<study>@<hash>`; Trove accepts that form until after 0.7.0.)
A source that does not name a study is refused when the file loads. The files arrive as a pull request opened by the
lab's sync script, after Trove's tests pass on them. A bundle of several optimizers never becomes one optimizer's
prior, and simulated or fake-agent runs are refused.

Figures published elsewhere in these docs name their source the same way, `trove-data:<path or study>@<commit or
hash>`, and say that it is private.

### 4a. Covariate adjustment in the in-product A/B (pre-registered 2026-11-17)

This applies to the A/B Trove runs on a user's own sessions (`internal/experiment`, see
`docs/measurement.md` section 4a), not to the lab studies above. The method was written down here
before it was implemented, and any later change is a new dated entry.

- **Method.** CUPED (controlled-experiment using pre-experiment data). For each cost metric *Y*
  (cost per session, cost per turn, cost per uncached input token) and covariate *X*, a session's
  adjusted value is `Y - θ_s (X - mean_s(X))`, where `θ_s = cov(X, Y) / var(X)` and `mean_s(X)` are
  fitted on **both arms together** within stratum *s*. The effect is the stratified difference of the
  adjusted arm means, divided by the **unadjusted** stratified off-arm mean for a relative change.
- **Covariate.** Prior cost: the mean of the same metric over the last 5 *off*-arm sessions in the
  same stratum (repo and task type) from **earlier randomisation blocks**. Every session in a block
  gets the same covariate, so it cannot depend on the session's own arm. Only off-arm sessions are
  used, so the covariate is never moved by the optimizer. Project (repo) is already the stratum key.
- **Not a covariate.** Session length (turns) and anything else measured during the session: the
  optimizer can change them, and adjusting for them would bias the effect.
- **Missing covariate.** A session with no earlier off-arm session in its stratum gets `mean_s(X)`, so
  it is not adjusted and not dropped.
- **When it is used.** Only when, in the strata used, at least 80% of sessions have a covariate and
  the pooled within-stratum correlation of *X* and *Y* is at least 0.3 in absolute value (below that
  the variance gain is under 9% and not worth the extra fitting). Otherwise the unadjusted figure is
  reported. The check looks only at *X* and *Y*, never at the arm difference.
- **Range.** 95% percentile bootstrap, seeded, resampling (*Y*, *X*) pairs per arm within stratum, with
  θ re-fitted in every resample so the range includes the uncertainty in θ.
- **Reporting.** Both ranges are shown: the adjusted one (used for the verdict and rollback) and the
  unadjusted one. Outcome metrics (turns, tool errors, abandoned) are not adjusted.

## 11. The claims table

Added 2026-11-26. Code: `internal/report/claims.go`, `internal/report/trial.go`, `internal/experiment`.

`trove report claims` puts each token-saving tool's own claim next to what Trove measured on one
machine's real sessions. Third-party tools Trove can hand calls to (RTK, ZTK) and Trove's own
optimizers share one table. A row with no clear effect stays in it. `--markdown` prints the table
ready to publish, and `--json` gives the same cells.

This is not a lab study (sections 1 to 4). It runs on someone's everyday work, so it answers "what did
this tool do to my usage", not "what does it do on a fixed task suite". The two complement each other:
the lab controls the tasks, and the claims table measures the plan limit, which only a subscriber has.

### Design

- **Randomized per session.** When a hook tool is enabled, Trove writes its own Bash `PreToolUse` hook,
  `trove hook handoff <tool>`, instead of the tool's ([external.md](external.md#randomized-test-for-hook-tools)).
  At `SessionStart` each new Claude Code session is put in the "on" or "off" arm by a hash of its hashed
  session key, and the arm is recorded. In "on" the tool gets the hook input byte for byte and its output
  goes back unchanged. In "off" nothing runs. Trove's own hook optimizers are split the same way.
  Request-level optimizers are split by the gateway.
- **Intention to treat.** Every assigned session counts under its arm, whether or not the tool acted in it.
  Dropping "on" sessions where it never acted would drop exactly the ones it could not change.
- **Finished sessions only.** A session counts once it has been quiet for 30 minutes.
- **Tools are not modified.** A tool is run only if it documents one hook command that can be handed the
  input unchanged. A tool that needs several hooks across events, or its plugin's own layout, is not run.
  Running part of it would measure something other than what it claims. See
  [external.md](external.md#considered-and-not-run).

### What each column means

| Column | What it is | Label |
|---|---|---|
| Its claim | Quoted from the tool's own README or site, with the link. The date Trove checked it is in the tool's manifest. For Trove's own optimizers: the shadow estimate (what it would have saved had it been on) for the report period, or "none". | claimed / estimated |
| Effect on the weekly limit per session | The relative change in the share of the weekly limit a session used, on against off, and the same as a difference in points of the limit (1 point = 1% of the weekly limit). Each session's tokens by type are turned into a share of the limit with this account's limit fit ([limit-fit.md](limit-fit.md)). When the weekly meter has a fit per token type, its weights are used. Otherwise it is API list prices times the fitted scale ("estimated from API prices"). | estimated |
| Tokens or cost per session | Hook trials: tokens per session (input, cache reads and writes, output) from the agent's own logs. Gateway trials: cost per session at API list prices, from provider-reported usage. | measured / estimated |
| Pass-rate change | Among sessions that ran a test command Trove recognizes, the share whose last test passed, on minus off, in points. | measured |
| Sessions (on / off) | Sessions compared in each arm, after exclusions. | |
| Dates | First and last assignment in the trial (UTC). | |

A gateway trial's weekly-limit cell says "not applicable": those sessions use an API key, and API traffic
does not draw on a plan limit.

### Statistics

- **Effect ranges.** 95% percentile bootstrap, 2,000 resamples, seeded from `[experiment] seed` and the
  optimizer and metric names, so the same data always gives the same table. Sessions are stratified by
  repo and task type. Each stratum's two arms are resampled separately, and strata are weighted by size. A
  stratum with fewer than `min(min_sessions_per_arm, 10)` sessions in either arm is left out, never padded.
- **Pass-rate range.** The same bootstrap on pass or fail per session, without strata.
- **Minimum data.** Nothing is shown until each arm has `[experiment] min_sessions_per_arm` sessions
  (default 20). The pass rate also needs that many test-running sessions in each arm.
- **"No clear effect"** means the 95% range includes no change. It is reported as a result.
- **What the limit range does not cover.** The range covers how sessions vary. It does not add the limit
  fit's own uncertainty, because every session is weighed with the same point weights. Under the API-price
  basis the relative change is exactly the relative change in API-equivalent cost, because the fitted
  scale cancels. Under a fit per token type the relative change depends on the weight ratios, whose 90%
  intervals `trove report` shows.

### Exclusions

- Sessions with no usage in the agent's logs yet, or still running.
- Sessions the limit fit cannot weigh (for example an unpriced model under the API-price basis). They are
  left out of the weekly-limit figure only.
- Tools Trove has no built-in manifest for.

### Threats to validity

- **One account.** The weekly-limit figures come from one account's meter. Another account's weights may
  differ, and the meter also moves with use from claude.ai and other machines (the fit's "outside" share).
  Publish them as one account's estimate, never as official weights.
- **One person's work.** The tasks are whatever the user did. A tool that helps on large shell output
  looks weaker for someone who rarely runs shell commands. The table gives the dates. Say whose machine.
- **Only Bash calls.** A hand-off tool sees only shell calls, not the agent's built-in Read, Grep or Glob.
  That is the tool's own reach. A claim measured on shell output alone can read as larger.
- **Pass rate is a weak signal.** It counts only sessions that ran a recognized test command, and only the
  last result.
- **Several rows.** Each row has its own 95% range, with no correction across rows. Read a single
  borderline row with care.

### Reproducing a row

```
trove setup --status-line            # Claude Code's status line records the plan meter (report.md)
trove external install rtk           # shows licence, command and claim; asks before installing
trove external enable rtk            # Trove writes `trove hook handoff rtk`; new sessions are split
# use Claude Code normally until each arm has at least 20 finished sessions
trove report                         # refreshes the limit fit and the trial
trove report claims --markdown       # the table
trove report claims --json           # the same cells, with every figure behind them
```

Each session's arm is in `experiment_assignments`, its tokens in `history_requests`, its test results in
`test_runs`, and the fit in `limitfit.json`. Everything is local and holds metadata only.

### Before publishing

1. **Licence.** A tool whose licence restricts commercial use (for example PolyForm Noncommercial) is run
   for a published table only with the author's written permission. Trove does not decide whether a
   published comparison counts as noncommercial.
2. **Invite each author.** Send the author of every third-party row this section, their row and its
   `--json`, and invite them to check the method, the hook command and the quoted claim. Give them at
   least 14 days. Fix any factual error they find. If they disagree with the method, publish their
   response next to the row.
3. **Versions and dates.** Publish the tool version, the Trove commit, the Claude Code version and the
   dates with the table.
