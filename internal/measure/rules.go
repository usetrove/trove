package measure

import (
	"sort"

	"github.com/usetrove/trove/internal/config"
)

// SessionRules are the rules Check applies, and Evaluate rolls back on, for every optimizer pinned "on" in a session
// the gateway recorded: the request pipeline's optimizers and the third-party tools pinned beside them.
var SessionRules = []string{RuleRetries, RuleToolErrors, RuleTurns, RuleRefetch, RuleRedoRate, RuleTaskCost}

// OptimizerRules returns the rules, beyond SessionRules, that can roll the named optimizer back: its hook guardrail,
// the net-value rule (for hooks whose value has complete coverage), the code-write rules and the session-checkpoint
// rules. The technique registry declares them per technique, and a test there keeps the two in step.
func OptimizerRules(name string) []string {
	var out []string
	for _, r := range hookRules {
		if r.optimizer == name {
			out = append(out, r.rule)
		}
	}
	if useValueHooks[name] == CoverageComplete {
		out = append(out, RuleHookNetValue)
	}
	for _, a := range codeWriteActs {
		switch {
		case a.optimizer == name && a.testsOnly:
			out = append(out, RuleCodeTestsAfter)
		case a.optimizer == name:
			out = append(out, RuleCodeEditFailures, RuleCodeTestsAfter)
		}
	}
	if name == config.OptimizerHookSessionCheckpoint {
		out = append(out, RuleCheckpointWindows, RuleCheckpointTestsAfter)
	}
	sort.Strings(out)
	return out
}

// RuleNames lists every rule this package records in guardrail_events, sorted.
func RuleNames() []string {
	out := []string{
		RuleRetries, RuleToolErrors, RuleRefetch, RuleTurns,
		RuleHookReread, RuleHookRerun, RuleHookFetchBack, RuleHookExtraRead, RuleHookUnusedAdvice,
		RuleColdResumeOverride, RuleModelSwitchOverride, RuleColdCompactOverride,
		RuleHookNetValue, RuleCodeWriteRetry, RuleCodeEditFailures, RuleCodeTestsAfter,
		RuleCheckpointWindows, RuleCheckpointTestsAfter, RuleNetCost, RuleRedoRate, RuleTaskCost,
	}
	sort.Strings(out)
	return out
}
