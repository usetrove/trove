package autopilot

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/fixer"
)

// Item 4: the default model for a repo (C29, T3). API key only and shadow only: the technique tiers let Autopilot
// change the model only after a benchmark verdict per agent and model family, and never the main conversation's model
// on a subscription (PRINCIPLES.md, "Technique tiers"; rules 3 and 10). Until then it records what it would set and
// writes nothing.
//
// Facts (code.claude.com/docs/en/model-config, "Setting your model", read 2026-12-13): the model is chosen in this
// order: `/model` during the session, `claude --model` at startup, ANTHROPIC_MODEL, the `model` field in a settings
// file, ANTHROPIC_DEFAULT_MODEL. Typing `/model <name>` also saves it as the default in the user settings. Claude Code
// reads `model` at session start only (code.claude.com/docs/en/settings). ANTHROPIC_DEFAULT_MODEL ranks below the
// setting, but it is the user's choice of default, so it counts as one here.
//
// The evidence: the repo's main-conversation model over the last 30 days (history, measured) and the share of its
// prompts labelled as short follow-ups (as item 3). An Opus repo whose prompts are mostly short follow-ups would get
// Sonnet. No saving is estimated (rule 9): what a cheaper model costs in quality is what the benchmark is for.
const modelMinRequests = 100 // main-conversation requests the repo needs in the window

var repoModelItem = repoItem{
	name:  fixer.RepoModel,
	live:  false, // T3: a benchmark verdict first
	keys:  []string{"model"},
	envs:  []string{"ANTHROPIC_MODEL", "ANTHROPIC_DEFAULT_MODEL"},
	judge: judgeRepoModel,
	keep: func(context.Context, RepoDeps, config.AutopilotSetting, time.Time) (bool, string) {
		return true, "not written in shadow"
	},
}

// mainFamily is the model family most of the repo's main-conversation requests used since from ("opus", "sonnet",
// "haiku" or ""), and the number of requests.
func mainFamily(ctx context.Context, d RepoDeps, from, now time.Time) (string, int, error) {
	if d.DB == nil || len(d.Sessions) == 0 {
		return "", 0, nil
	}
	rows, err := d.DB.QueryContext(ctx, `SELECT session_key, model, COUNT(*) FROM history_requests
		WHERE source = 'claude_code' AND sidechain = 0 AND ts >= ? AND ts < ? GROUP BY session_key, model`,
		from.UnixMilli(), now.UnixMilli())
	if err != nil {
		return "", 0, nil // no history table yet
	}
	defer func() { _ = rows.Close() }()
	by := map[string]int{}
	total := 0
	for rows.Next() {
		var session, model string
		var n int
		if err := rows.Scan(&session, &model, &n); err != nil {
			return "", 0, err
		}
		if !d.Sessions[session] {
			continue
		}
		total += n
		for _, f := range []string{"opus", "sonnet", "haiku"} {
			if strings.Contains(model, f) {
				by[f] += n
			}
		}
	}
	if err := rows.Err(); err != nil {
		return "", 0, err
	}
	for f, n := range by {
		if 2*n > total {
			return f, total, nil
		}
	}
	return "", total, nil
}

func judgeRepoModel(ctx context.Context, d RepoDeps, r config.AutopilotRepo, now time.Time) ([]fixer.RepoSetting, string, string, *config.AutopilotSettingEstimate) {
	if !d.APIKey {
		return nil, "", "left alone: this session was not on an API key, and on a subscription Trove never changes the main conversation's model", nil
	}
	family, reqs, err := mainFamily(ctx, d, now.AddDate(0, 0, -repoLookbackDays), now)
	if err != nil {
		return nil, "could not read the history, so nothing was judged", "", nil
	}
	if reqs < modelMinRequests {
		return nil, fmt.Sprintf("shadow: %d of the %d main-conversation requests it needs from this repo", reqs, modelMinRequests), "", nil
	}
	if family != "opus" {
		return nil, "shadow: this repo's sessions do not mostly run on Opus, so there is no cheaper default to suggest", "", nil
	}
	share, total := followUpShare(r.Labels)
	if total < effortMinPrompts {
		return nil, fmt.Sprintf("shadow: %d of the %d labelled prompts it needs from this repo", total, effortMinPrompts), "", nil
	}
	if share < effortMediumAt {
		return nil, fmt.Sprintf("shadow: %.0f%% of this repo's %d labelled prompts were short follow-ups, too few for a cheaper model", share*100, total), "", nil
	}
	why := fmt.Sprintf("this repo runs mostly on Opus and %.0f%% of its %d labelled prompts were short follow-ups (measured); no saving is estimated", share*100, total)
	return []fixer.RepoSetting{{Key: "model", Value: "sonnet"}}, why, "", nil
}
