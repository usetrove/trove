package stress

import (
	"strings"

	"github.com/usetrove/trove/internal/hooks"
	"github.com/usetrove/trove/internal/measure"
)

// The replay's decision: for each hook, from the per-session results in memory, whether it paid for itself on these
// logs. It uses the sample the guardrail's net-value rule waits for (measure.MinValuedUses uses from
// measure.MinValuedSessions sessions), so a replay never decides on less than the guardrail would.
//
// The value is an upper bound (fetch-backs and behaviour change are not seen), so the two verdicts are not
// symmetric. A hook whose upper bound does not cover its overhead will not pay: "leave off" is firm. A hook whose
// upper bound does is only "worth a trial": a live trial or Autopilot has to confirm it.

// Replay verdicts.
const (
	VerdictTrial    = "worth a trial"
	VerdictOff      = "leave off"
	VerdictTooFew   = "too few uses"
	VerdictNotJudge = "not judged (no size estimate)"
)

// ReplayVerdict is one hook's verdict and the figures behind it.
type ReplayVerdict struct {
	Hook     string  `json:"hook"`
	Verdict  string  `json:"verdict"`
	Uses     int     `json:"uses"`
	Sessions int     `json:"sessions_with_uses"`
	Net      float64 `json:"net"`
}

// decideReplay gives each replayed hook its verdict, in ReplayHooks order.
func decideReplay(sessions []replaySession) []ReplayVerdict {
	var out []ReplayVerdict
	for _, name := range hooks.ReplayHooks {
		v := ReplayVerdict{Hook: name}
		var net float64
		for _, s := range sessions {
			hs := s.hooks[name]
			v.Uses += hs.uses
			if hs.uses > 0 {
				v.Sessions++
			}
			net += hs.saved - hs.overhead
		}
		v.Net = round6(net)
		switch {
		case unsizedHooks[name]:
			v.Verdict = VerdictNotJudge
		case v.Uses < measure.MinValuedUses || v.Sessions < measure.MinValuedSessions:
			v.Verdict = VerdictTooFew
		case v.Net > 0:
			v.Verdict = VerdictTrial
		default:
			v.Verdict = VerdictOff
		}
		out = append(out, v)
	}
	return out
}

// decisionLine is the verdicts in one line, grouped by verdict.
func decisionLine(vs []ReplayVerdict) string {
	order := []string{VerdictTrial, VerdictOff, VerdictTooFew, VerdictNotJudge}
	groups := map[string][]string{}
	for _, v := range vs {
		groups[v.Verdict] = append(groups[v.Verdict], v.Hook)
	}
	var parts []string
	for _, k := range order {
		if len(groups[k]) > 0 {
			parts = append(parts, k+": "+strings.Join(groups[k], ", "))
		}
	}
	return "Replay decision (estimated, upper bound): " + strings.Join(parts, "; ") + "."
}

// ReplayDecisionLine is the replay's decision line from a stress report, or "" when the run replayed no logs.
func ReplayDecisionLine(rep Report) string {
	for _, l := range rep.Layers {
		if l.Savings != nil && l.Savings.Replay != nil {
			return l.Savings.Replay.Decision
		}
	}
	return ""
}
