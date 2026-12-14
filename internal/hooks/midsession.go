package hooks

import (
	"strconv"
	"strings"

	"github.com/usetrove/trove/internal/config"
)

// MidSessionHooks are the hook optimizers that change only the current tool call or its output, or add context after
// the cached prefix for the current prompt, so PRINCIPLES.md rule 5 lets them switch at any time. One the user set to "on" in config.toml comes on in a running session that
// pinned it at shadow, from its next call. Rule 6 lets a policy do the same once the promotion is measured per call
// against a randomized holdout, so one Autopilot set to "on" does too, but only while the per-call holdout is on
// (Snapshot.CallHoldout > 0, holdout.go) and the hook is not on an Autopilot trial, whose comparison is between
// whole sessions. The per-call and per-label guardrails (measure.EvaluatePerCallGuard) switch it back off when it
// costs more or does worse than its held-out calls.
//
// The output trimmer and the noise normalizer also change only tool output in the hooks, but they run in the
// gateway too, where the session pin holds; they stay pinned in both until that is split.
var MidSessionHooks = []string{
	config.OptimizerHookRepeatRead, config.OptimizerHookReadLimit, config.OptimizerHookQuietCommands,
	config.OptimizerHookOutputPreview, config.OptimizerHookOutputDedup, config.OptimizerHookReadOutline,
	config.OptimizerHookCommandFilter, config.OptimizerHookDeltaReread, config.OptimizerHookSearchGroup, config.OptimizerHookMCPTrim,
	config.OptimizerHookSubagentModel,
	// The per-prompt nudges add context after the cached prefix for the current prompt only, which rule 5 also lets
	// switch at any time; they stay in shadow until the prompt-context check shows that is where it lands.
	config.OptimizerHookRoutineSteer, config.OptimizerHookTerseReply,
}

var midSession = setOf(MidSessionHooks...)

// switchedPinPrefix marks the journal pin that records when an optimizer came on mid-session: "m:<name>" holds the
// prompt number of the call it first acted on.
const switchedPinPrefix = "m:"

// armOffPinPrefix marks a session in the off arm of a trial of that optimizer ("a:<name>"). Such a session is the
// trial's comparison, so the user's "on" does not switch it mid-session; it waits for the next session like the rest.
const armOffPinPrefix = "a:"

// raised is the state a session that pinned cur acts in once the current setting is read again: a mid-session hook
// pinned at shadow is on when the user set it on, or when Autopilot did while the per-call holdout measures it and no
// trial of it is running. Nothing else changes, and nothing is ever lowered here.
func (s Snapshot) raised(name, cur string) string {
	if cur != stateShadow || !midSession[name] {
		return cur
	}
	if has(s.UserOn, name) {
		return stateOn
	}
	if s.CallHoldout > 0 && s.States[name] == stateOn && !has(s.Trial, name) {
		return stateOn
	}
	return cur
}

// userOn lists the mid-session hooks the user set to "on" in config.toml themselves; a state that came from
// Autopilot is not one.
func userOn(cfg config.Config) []string {
	var out []string
	for _, n := range MidSessionHooks {
		if cfg.Optimizers[n] == stateOn {
			out = append(out, n)
		}
	}
	return out
}

// noteSwitchedOn records, once per optimizer and session, that it came on mid-session: a journal pin with the
// prompt number, and a switched_on event carrying the same number, so the evaluator can split the session there.
func (h *handler) noteSwitchedOn(key string, st *sessionState, name string) {
	pin := switchedPinPrefix + name
	if st.Pins[pin] != "" {
		return
	}
	st.do(op{T: "pin", N: pin, V: strconv.Itoa(st.PromptN)})
	if err := st.save(h.dir, key); err != nil {
		logf(h.dir, "switch", "journal: %v", err)
	}
	_ = h.emit(key, name, KindSwitchedOn, int64(st.PromptN), 0)
}

// triggerMatches reports whether a call meets the optimizer's trigger. outBytes is the call's output size, or -1
// before the tool has run; label is the session's latest prompt label ("" when none was recorded).
func triggerMatches(t config.Trigger, tool string, outBytes int64, label string) bool {
	if len(t.Tools) > 0 {
		ok := false
		for _, x := range t.Tools {
			ok = ok || x == tool || x == "mcp" && strings.HasPrefix(tool, "mcp__")
		}
		if !ok {
			return false
		}
	}
	if t.MinOutputBytes > 0 && outBytes >= 0 && outBytes < t.MinOutputBytes {
		return false
	}
	if len(t.Labels) > 0 {
		ok := false
		for _, l := range t.Labels {
			ok = ok || l == label
		}
		if !ok {
			return false
		}
	}
	return true
}

// promptLabelOf is the label of the session's latest prompt, without its length bucket, or "".
func promptLabelOf(st *sessionState) string {
	l, _, _ := strings.Cut(st.LastLabel, " ")
	return l
}

func has(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
