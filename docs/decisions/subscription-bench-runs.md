# Decision: scripted benchmark runs on a subscription

Status: DECIDED 2026-12-08 by the owner, with the recommendation below. Researched 2026-12-08.

## The question

May Trove run its benchmark tasks from a script (`claude -p` in a loop, cron or CI) while Claude Code is signed in
with a Pro, Max or Ultra subscription, rather than with an API key?

Why it comes up: the lab ([benchmark-methodology.md](../benchmark-methodology.md), section 1) uses "API-key
authentication only. No subscription or OAuth credential is ever used." That rules out measuring what the plan
limit does, which "only a subscriber has" (same page, session trials). Today the plan-limit effect comes only from
randomized everyday sessions. Scripted subscription runs would give a fixed task suite with a plan-limit reading.
They would also put the bench's cost on the plan instead of an API key.

[headless.md](../headless.md) (read 2026-11-24) already covers the billing side: `ANTHROPIC_API_KEY` wins in `-p`
mode, `--bare` never reads the login, and plan API credits cover `claude -p` only with a key. This note covers
whether the terms allow it.

## The quotes

All pages read on 2026-12-08. Only the Consumer Terms show a date.

### Consumer Terms (anthropic.com/legal/consumer-terms), "Effective Oct 8, 2025"

Intro note:
> Our Commercial Terms of Service govern your use of any Anthropic API key, [...] For clarity, this does not include
> Claude.ai or Claude Pro use for individuals or entities.

Section 3, "Use of our Services", list item 7 (the list starts by saying you may not use the Services in these ways):
> Except when you are accessing our Services via an Anthropic API Key or where we otherwise explicitly permit it, to
> access the Services through automated or non-human means, whether through a bot, script, or otherwise.

Section 3, item 2:
> To develop any products or services that compete with our Services, including to develop or train any artificial
> intelligence or machine learning algorithms or models or resell the Services.

Section 3, paragraph after the list:
> You also must not abuse, harm, interfere with, or disrupt our Services, [...] bypassing any of our systems or
> protective measures.

Section 2, "Account creation and access":
> You may not share your Account login information, Anthropic API key, or Account credentials with anyone else.

> Use of our Services for evaluation purposes are for your personal, non-commercial use only.

Section 12, "Changes to the Services":
> We may sometimes add or remove features, increase or decrease capacity limits, offer new Services, or stop offering
> certain Services.

The page never mentions Claude Code or benchmarking.

### Claude Code legal and compliance (code.claude.com/docs/en/legal-and-compliance), no date shown

License:
> [Consumer Terms of Service] - for Free, Pro, Max, and Ultra users

Usage policy, "Acceptable use":
> Advertised usage limits for Pro, Max, and Ultra plans assume ordinary, individual usage of Claude Code and the Agent
> SDK.

"Authentication and credential use":
> **OAuth authentication** is intended exclusively for purchasers of Claude Free, Pro, Max, Ultra, Team, and
> Enterprise subscription plans and is designed to support ordinary use of Claude Code and other native Anthropic
> applications.

> **Developers** building products or services that interact with Claude's capabilities, including those using the
> Agent SDK, should use API key authentication through Claude Console or a supported cloud provider. Anthropic does
> not permit third-party developers to offer Claude.ai login into their own applications, or to route requests
> through Free, Pro, Max, or Ultra plan credentials on behalf of their users. Moreover, developers may not collect,
> store, or intermediate Claude.ai credentials or session tokens — sign-in to a Claude account must complete through
> Anthropic's own flow.

> Nor does it prevent an end user from signing in to the unmodified Claude Code binary with their own Claude
> subscription, [...]

> Anthropic reserves the right to take measures to enforce these restrictions and may do so without prior notice.

> For questions about permitted authentication methods for your use case, please contact sales.

The page says nothing explicit about scripted, automated or headless use.

### Claude Code headless and authentication docs, no date shown

code.claude.com/docs/en/headless ("Run Claude Code programmatically"):
> It's available as a CLI for scripts and CI/CD, or as Python and TypeScript packages for full programmatic control.

> In bare mode, Claude Code never reads OAuth credentials or the system keychain. For the Anthropic API, set
> `ANTHROPIC_API_KEY` in the environment, with a key created in the Claude Console, or supply an `apiKeyHelper` in the
> `--settings` JSON.

> `--bare` is the recommended mode for scripted and SDK calls that don't need hooks, and will become the default for
> `-p` in a future release.

code.claude.com/docs/en/iam ("Authentication"):
> For CI pipelines, scripts, or other environments where interactive browser login isn't available, generate a
> one-year OAuth token with `claude setup-token`:

> This token authenticates with your Claude subscription and requires a Pro, Max, Ultra, Team, or Enterprise plan.

> In non-interactive mode (`-p`), the key is always used when present.

code.claude.com/docs/en/agent-sdk/overview:
> Unless previously approved, Anthropic does not allow third party developers to offer claude.ai login or rate limits
> for their products, including agents built on the Claude Agent SDK.

## What is clearly allowed

- **Benchmark runs with an API key, scripted, at any scale.** The Consumer Terms ban on scripts excepts "accessing
  our Services via an Anthropic API Key", and API keys fall under the Commercial Terms anyway. The headless docs
  recommend `--bare` with `ANTHROPIC_API_KEY` for scripted calls. This is what the lab does today.
- **The owner running benchmark tasks by hand in interactive Claude Code on their own subscription.** That is the
  owner "signing in to the unmodified Claude Code binary with their own Claude subscription" and using it
  themselves. Trove only reads the logs afterwards, as it does for session trials.
- **Trove never touching the login.** Trove must not collect, store or pass on a subscription token, and must not
  run on behalf of other users' plans. The legal page is explicit, and PRINCIPLES.md rules 2, 3 and 10 already say
  the same.

## What is unclear

- **Scripts on the owner's own subscription.** The Consumer Terms forbid "automated or non-human means, whether
  through a bot, script, or otherwise" unless "we otherwise explicitly permit it". The authentication page documents
  `claude setup-token` "for CI pipelines, scripts" on a subscription. That may be the explicit permission, but no
  page says so, and it is in product docs, not in the terms. A reader could take it either way.
- **"Ordinary, individual usage".** The plan limits assume it. A bench that runs the same tasks many times over, in
  several arms and efforts, is plainly not ordinary daily use. It is not clear whether that breaks a rule or only
  means the advertised limits don't promise to hold for it. Either way, results measured that way would not
  describe ordinary use, which weakens the point of measuring the plan limit.
- **Evaluation and competition.** "Use of our Services for evaluation purposes are for your personal,
  non-commercial use only". Publishing benchmark results from Trove, a tool other people use, may not count as
  personal. The ban on developing competing products probably doesn't cover measuring tools that sit around Claude
  Code, but the terms don't mention benchmarking at all.
- **Enforcement.** Anthropic "may [take measures] without prior notice". If scripted subscription runs are judged
  out of bounds, the cost is the owner's own account, not just a lost run.

None of the three pages answers the question directly. The legal page says to contact sales for "questions about
permitted authentication methods for your use case".

## Recommendation

1. **By hand until it is clear.** Plan-limit readings on a fixed task suite come only from the owner running tasks
   in interactive Claude Code, at a pace like normal work. Trove records and analyses them as it does session
   trials, and never starts Claude Code with the subscription login.
2. **API-key arms for scale.** Every scripted, repeated or CI run stays API-key only with `--bare`, as
   benchmark-methodology.md section 1 already requires. It is clearly allowed and it can be repeated. Its results
   are in cost and tokens, not share of the plan limit.
3. **Ask, and revisit.** Ask Anthropic (support, or sales as the legal page suggests) whether scripted `claude -p`
   runs on one's own subscription via `claude setup-token` count as "explicitly permitted" for personal benchmark
   use. Record the answer here with the date. Revisit if the Consumer Terms (new effective date) or the legal page
   change.

Nothing in the code changes under this recommendation. Section 1's "No subscription or OAuth credential is ever
used" stays as it is.

## Decision

Decision: by hand on the subscription until Anthropic confirms scripted runs are permitted; all scripted and CI runs use API keys with `--bare`; subscription-arm results stay unpublished until then. (owner, 2026-12-08)
