package autopilot

import (
	"context"
	"fmt"
	"time"

	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/fixer"
	"github.com/usetrove/trove/internal/routine"
)

// Item 3: the default effort for a repo, from the mix of its prompt labels (C6, T3). Shadow only: the technique
// tiers let Autopilot change a T3 setting only after a benchmark verdict, and never the main conversation's effort on
// a subscription (PRINCIPLES.md, "Technique tiers"). Until then it records what it would set, and writes nothing.
//
// Facts (code.claude.com/docs/en/settings-reference and /model-config, read 2026-12-13; the effortLevel and
// modelSettings entries were read in summary form): `effortLevel` ("low", "medium", "high" or "xhigh"; scope "Any
// file") is "a default effort level for models without a saved level of their own". In the user settings file Claude
// Code ignores it for Opus 5.5, Sonnet 5.5, Haiku 5.5, Fable 5.2 and newer models, but it still applies from project,
// local or managed settings. A level saved per model under `modelSettings` beats it, and CLAUDE_CODE_EFFORT_LEVEL and
// `--effort` outrank it. Claude Code reads it at session start only. A saved `modelSettings` entry anywhere counts as
// the user's choice.
//
// The evidence: the share of the repo's prompts labelled as short follow-ups (confirmations, test runs and questions,
// the same labels as the press-Enter effort item), counted at each session end. No saving is estimated (rule 9).
const (
	effortMinPrompts = 50   // labelled prompts the repo needs before anything is judged
	effortMediumAt   = 0.60 // share of short follow-ups for medium
	effortLowAt      = 0.80 // and for low
)

var repoEffortItem = repoItem{
	name:  fixer.RepoEffort,
	live:  false, // T3: a benchmark verdict first
	keys:  []string{"effortLevel", "modelSettings"},
	envs:  []string{"CLAUDE_CODE_EFFORT_LEVEL"},
	judge: judgeRepoEffort,
	keep: func(context.Context, RepoDeps, config.AutopilotSetting, time.Time) (bool, string) {
		return true, "not written in shadow"
	},
}

// followUpShare is the share of the repo's labelled prompts that were short follow-ups, and the total.
func followUpShare(labels map[string]int) (float64, int) {
	total, simple := 0, 0
	for k, n := range labels {
		total += n
		if k == routine.LabelConfirm || k == routine.LabelRunTests || k == routine.LabelQuestion {
			simple += n
		}
	}
	if total == 0 {
		return 0, 0
	}
	return float64(simple) / float64(total), total
}

func judgeRepoEffort(_ context.Context, d RepoDeps, r config.AutopilotRepo, _ time.Time) ([]fixer.RepoSetting, string, string, *config.AutopilotSettingEstimate) {
	if !d.APIKey {
		return nil, "", "left alone: this session was not on an API key, and on a subscription Trove never changes the main conversation's effort", nil
	}
	share, total := followUpShare(r.Labels)
	if total < effortMinPrompts {
		return nil, fmt.Sprintf("shadow: %d of the %d labelled prompts it needs from this repo", total, effortMinPrompts), "", nil
	}
	level := ""
	switch {
	case share >= effortLowAt:
		level = "low"
	case share >= effortMediumAt:
		level = "medium"
	default:
		return nil, fmt.Sprintf("shadow: %.0f%% of this repo's %d labelled prompts were short follow-ups, too few to lower the effort", share*100, total), "", nil
	}
	why := fmt.Sprintf("%.0f%% of this repo's %d labelled prompts were short follow-ups (measured); no saving is estimated", share*100, total)
	return []fixer.RepoSetting{{Key: "effortLevel", Value: level}}, why, "", nil
}
