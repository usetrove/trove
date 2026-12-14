package autopilot

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/fixer"
	"github.com/usetrove/trove/internal/store"
)

// Item 2: background requests off in a repo whose recent sessions ended near a usage limit (C28).
//
// Facts (code.claude.com/docs/en/costs, "Background token usage", and /settings-reference, read 2026-12-13): with
// prompt suggestions on, Claude Code "sends a short request to the model your session is using after Claude
// responds"; `promptSuggestionEnabled: false` stops them. `awaySummaryEnabled: false` turns off the session recap
// written in the background when you come back. Both have scope "Any file". CLAUDE_CODE_ENABLE_PROMPT_SUGGESTION
// and CLAUDE_CODE_ENABLE_AWAY_SUMMARY outrank them (env-vars page; read in summary form). Idle compaction is left
// alone: turning it off can make a later resume dearer.
//
// The evidence is Claude Code's own plan-usage meter, as the status line passes it (limit_samples): the share of the
// 5-hour and weekly limits used at the last sample of each of the repo's recent sessions (measured). It exists only
// for plans with usage limits, so this item never acts on an API key. No saving is estimated: Trove does not see how
// many background requests Claude Code sent (rule 9). Rollback: once none of the repo's recent sessions ended near a
// limit, the change is taken back, so the features come back when they no longer cost the user a limit.
const (
	bgRecentSessions = 3    // the repo's most recent sessions with a sample
	bgNearSessions   = 2    // how many of them must have ended near a limit
	bgWindowDays     = 14   // samples older than this are not recent
	bgFiveHour       = 80.0 // share of the 5-hour limit used (percent) that counts as near it, as the 5.2 notice
	bgSevenDay       = 90.0 // the same for the weekly limit
)

var repoBackgroundItem = repoItem{
	name:    fixer.RepoBackgroundOff,
	live:    true,
	keys:    []string{"promptSuggestionEnabled", "awaySummaryEnabled"},
	envs:    []string{"CLAUDE_CODE_ENABLE_PROMPT_SUGGESTION", "CLAUDE_CODE_ENABLE_AWAY_SUMMARY"},
	written: backgroundOff,
	judge:   judgeRepoBackground,
	keep:    keepRepoBackground,
}

// nearLimit reports whether a session's last sample was near a limit.
func nearLimit(s store.LimitSample) bool {
	return (s.FiveHourPct != nil && *s.FiveHourPct >= bgFiveHour) || (s.SevenDayPct != nil && *s.SevenDayPct >= bgSevenDay)
}

// recentEnds returns the last samples of the repo's most recent sessions, newest first, at most bgRecentSessions.
func recentEnds(ctx context.Context, d RepoDeps, now time.Time) ([]store.LimitSample, error) {
	if d.DB == nil || len(d.Sessions) == 0 {
		return nil, nil
	}
	all, err := d.DB.LastLimitSamples(ctx, now.AddDate(0, 0, -bgWindowDays))
	if err != nil {
		return nil, err
	}
	var out []store.LimitSample
	for k, s := range all {
		if d.Sessions[k] {
			out = append(out, s)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].TS.After(out[j].TS) })
	if len(out) > bgRecentSessions {
		out = out[:bgRecentSessions]
	}
	return out, nil
}

func countNear(ends []store.LimitSample) int {
	n := 0
	for _, s := range ends {
		if nearLimit(s) {
			n++
		}
	}
	return n
}

var backgroundOff = []fixer.RepoSetting{{Key: "promptSuggestionEnabled", Value: false}, {Key: "awaySummaryEnabled", Value: false}}

func judgeRepoBackground(ctx context.Context, d RepoDeps, _ config.AutopilotRepo, now time.Time) ([]fixer.RepoSetting, string, string, *config.AutopilotSettingEstimate) {
	ends, err := recentEnds(ctx, d, now)
	switch {
	case err != nil:
		return nil, "could not read the usage meter, so nothing was judged", "", nil
	case len(ends) < bgNearSessions:
		return nil, "shadow: Claude Code's usage meter has not been seen for enough of this repo's recent sessions (it is shown only on plans with usage limits)", "", nil
	}
	near := countNear(ends)
	if near < bgNearSessions {
		return nil, fmt.Sprintf("shadow: %d of this repo's last %d sessions ended near a usage limit (measured); it needs %d", near, len(ends), bgNearSessions), "", nil
	}
	why := fmt.Sprintf("%d of this repo's last %d sessions ended near a usage limit (measured: %.0f%% of the 5-hour or %.0f%% of the weekly limit used). No saving is estimated", near, len(ends), bgFiveHour, bgSevenDay)
	return backgroundOff, why, "", nil
}

func keepRepoBackground(ctx context.Context, d RepoDeps, _ config.AutopilotSetting, now time.Time) (bool, string) {
	ends, err := recentEnds(ctx, d, now)
	if err != nil || len(ends) < bgRecentSessions {
		return false, "on; checked again when the meter has been seen for more sessions"
	}
	if near := countNear(ends); near > 0 {
		return false, fmt.Sprintf("on; %d of this repo's last %d sessions ended near a usage limit (measured)", near, len(ends))
	}
	return true, fmt.Sprintf("none of this repo's last %d sessions ended near a usage limit (measured)", len(ends))
}
