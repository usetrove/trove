package autopilot

import (
	"context"
	"fmt"
	"time"

	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/fixer"
	"github.com/usetrove/trove/internal/optimize/suggest"
)

// Item 1: the one-hour prompt cache for the main conversation, per repo, API key only.
//
// Facts (code.claude.com/docs/en/prompt-caching and /settings-reference, read 2026-12-13): `promptCacheTtl` takes
// "5m" or "1h" (Claude Code v2.1.242 or later), scope "Any file". With an API key the main conversation is cached for
// 5 minutes unless it is set to "1h"; on a subscription the main conversation already gets one hour within plan
// usage, so there is nothing to set. Its lifetime is chosen in this order: FORCE_PROMPT_CACHING_5M=1,
// CLAUDE_CODE_PROMPT_CACHE_TTL, the setting, ENABLE_PROMPT_CACHING_1H=1; DISABLE_PROMPT_CACHING turns caching off.
// A user who set any of these decides it.
//
// The evidence is the cache_ttl estimate (internal/optimize/suggest/cachettl.go, docs/autopilot.md "Settings policy"),
// run over this repo's sessions only: the one-hour lifetime must clearly win at list prices, on requests that were
// all on an API key. Rollback: after repoTripwireDays the same estimate is run over the sessions since the change;
// if it now favours five minutes, Autopilot takes the setting back.
var repoCacheTTLItem = repoItem{
	name:    fixer.RepoCacheTTL,
	live:    true,
	keys:    []string{"promptCacheTtl"},
	envs:    []string{"FORCE_PROMPT_CACHING_5M", "CLAUDE_CODE_PROMPT_CACHE_TTL", "ENABLE_PROMPT_CACHING_1H", "DISABLE_PROMPT_CACHING"},
	written: []fixer.RepoSetting{{Key: "promptCacheTtl", Value: "1h"}},
	judge:   judgeRepoTTL,
	keep:    keepRepoTTL,
}

// mainTTLAdvice is the main-conversation advice over the repo's sessions from..now, if any.
func mainTTLAdvice(ctx context.Context, d RepoDeps, from, now time.Time) (suggest.TTLAdvice, bool, error) {
	if d.DB == nil || d.Pricing == nil || len(d.Sessions) == 0 {
		return suggest.TTLAdvice{}, false, nil
	}
	adv, err := suggest.CacheTTLAdviceFor(ctx, d.DB, d.Pricing, from, now, d.Sessions)
	if err != nil {
		return suggest.TTLAdvice{}, false, err
	}
	for _, a := range adv {
		if !a.Subagents {
			return a, true, nil
		}
	}
	return suggest.TTLAdvice{}, false, nil
}

func ttlEstimate(a suggest.TTLAdvice, days int) *config.AutopilotSettingEstimate {
	return &config.AutopilotSettingEstimate{Basis: "api_prices", Label: "estimated", Requests: a.Requests,
		Sessions: a.Sessions, NetUSD: a.NetUSD, WindowDays: days}
}

func judgeRepoTTL(ctx context.Context, d RepoDeps, _ config.AutopilotRepo, now time.Time) ([]fixer.RepoSetting, string, string, *config.AutopilotSettingEstimate) {
	if !d.APIKey {
		return nil, "", "left alone: this session was not on an API key. On a subscription the main conversation is already cached for an hour, so there is nothing to set", nil
	}
	a, ok, err := mainTTLAdvice(ctx, d, now.AddDate(0, 0, -repoLookbackDays), now)
	switch {
	case err != nil:
		return nil, "could not read the history, so nothing was judged", "", nil
	case !ok:
		return nil, fmt.Sprintf("shadow: this repo's last %d days do not show that a one-hour cache would clearly pay (or there are not enough requests yet)", repoLookbackDays), "", nil
	case a.Value != "1h" || a.From != "5m":
		return nil, "shadow: this repo's history favours the five-minute cache", "", ttlEstimate(a, repoLookbackDays)
	case !a.APIKeyOnly:
		return nil, "", "left alone: some of this repo's requests were not on an API key, so a dollar saving cannot be shown", nil
	}
	why := fmt.Sprintf("about $%.2f less over the last %d days at API list prices, across %d requests in %d sessions (estimated)",
		a.NetUSD, repoLookbackDays, a.Requests, a.Sessions)
	return []fixer.RepoSetting{{Key: "promptCacheTtl", Value: "1h"}}, why, "", ttlEstimate(a, repoLookbackDays)
}

func keepRepoTTL(ctx context.Context, d RepoDeps, st config.AutopilotSetting, now time.Time) (bool, string) {
	since := time.UnixMilli(st.SinceMS)
	check := since.AddDate(0, 0, repoTripwireDays)
	if now.Before(check) {
		return false, fmt.Sprintf("on since %s; checked again on %s", since.Format("2006-01-02"), check.Format("2006-01-02"))
	}
	a, ok, err := mainTTLAdvice(ctx, d, since, now)
	if err != nil || !ok {
		return false, "on; the sessions since the change do not show that the five-minute cache would be cheaper"
	}
	if a.From == "1h" && a.Value == "5m" {
		return true, fmt.Sprintf("since the change, the five-minute cache would have cost about $%.2f less at API list prices (estimated)", a.NetUSD)
	}
	return false, "on; the sessions since the change still favour the one-hour cache"
}
