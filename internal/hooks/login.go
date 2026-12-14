package hooks

import (
	"os"

	"github.com/usetrove/trove/internal/gateway/auth"
	"github.com/usetrove/trove/internal/logs"
	"github.com/usetrove/trove/internal/logs/cchistory"
)

// loginPin is the session pin that holds the login the session started with: loginAPIKey when there is evidence it
// uses an API key, loginOther for everything else (a Claude.ai subscription, an OAuth token, or not known). It is
// pinned at SessionStart, so it never changes mid-session.
const loginPin = "l:login"

const (
	loginAPIKey = "api_key"
	loginOther  = "other"
)

// sessionLogin says whether Claude Code here uses an API key, from the same non-credential signals `trove setup`
// uses (logs.DetectClaudeCodePlan: the presence of ANTHROPIC_API_KEY, an apiKeyHelper or forceLoginMethod in
// settings.json, or [history] plan in config.toml), with three refusals of its own:
//   - CLAUDE_CODE_OAUTH_TOKEN set: an OAuth token for claude.ai authentication
//     (code.claude.com/docs/en/env-vars, read 2026-12-13);
//   - an ANTHROPIC_API_KEY that is not an accepted Console key (auth.ClassifyAnthropicKey; the value is read in
//     memory for that check only and never stored or logged, rule 2);
//   - ANTHROPIC_AUTH_TOKEN as the only signal: a bearer token, which may not be an API key.
//
// Anything short of that is loginOther. It gates nothing: since the T3 amendment of 2026-12-13 (PRINCIPLES.md,
// technique tiers) hook_subagent_model acts on any login, and the pin tells a report whether to judge the session on
// API cost or on its share of a plan limit. Two gaps are known and are documented: with
// CLAUDE_CODE_SUBPROCESS_ENV_SCRUB=1 a hook cannot see ANTHROPIC_API_KEY, so the answer is loginOther; and in an
// interactive session a set key replaces the subscription only after the user approved it once, which is recorded
// in a file Trove never opens. [history] plan in config.toml states it outright.
func sessionLogin(getenv func(string) string, planOverride string) string {
	if getenv == nil {
		getenv = os.Getenv
	}
	if getenv("CLAUDE_CODE_OAUTH_TOKEN") != "" && planOverride != string(logs.PlanAPIKey) {
		return loginOther
	}
	if key := getenv("ANTHROPIC_API_KEY"); key != "" {
		if ok, _ := auth.ClassifyAnthropicKey(key); !ok {
			return loginOther
		}
	}
	src := &cchistory.Source{Getenv: getenv, Home: os.UserHomeDir}
	res := logs.DetectClaudeCodePlan(getenv, src.ConfigDir(), planOverride)
	if res.Plan != logs.PlanAPIKey {
		return loginOther
	}
	for _, ev := range res.Evidence {
		if ev != "env:ANTHROPIC_AUTH_TOKEN" {
			return loginAPIKey
		}
	}
	return loginOther
}
