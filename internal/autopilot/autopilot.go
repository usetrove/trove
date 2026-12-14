// Package autopilot moves optimizers through off -> shadow -> candidate -> on, and
// back to shadow, from evidence Trove already measures. See docs/autopilot.md.
//
// Rules it keeps (PRINCIPLES.md): changes reach only sessions that start afterwards,
// because the engine pins each session's states when it begins (rule 5); only
// optimizers the policy names are ever promoted, and only after shadow evidence
// (rule 6); a user's own setting always wins; any error leaves things as they
// are, which means nothing newly turned on (rule 4).
//
// This file is the pure part: no files, no database, no clock of its own.
package autopilot

import (
	"fmt"
	"time"

	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/measure"
	"github.com/usetrove/trove/internal/optimize"
	"github.com/usetrove/trove/internal/tasks"
	"github.com/usetrove/trove/internal/technique"
)

// Policy is the rule set. DefaultPolicy's numbers are conservative placeholders
// until a benchmark sets them; they are labeled unvalidated wherever shown.
type Policy struct {
	// Name is the policy version the user consented to ("lossless-v1", "lossless-v2" or "lossless-v3").
	Name string
	// Eligible lists the optimizers Autopilot may promote. Only lossless ones that
	// leave the cached prefix alone are listed on day one.
	Eligible []string
	// MinSessions is how many sessions must have run the optimizer in shadow.
	MinSessions int
	// MinNetTokens is the estimated net tokens it must have removed in the window.
	MinNetTokens int64
	// LookbackDays is the evidence window.
	LookbackDays int
	// CooldownDays is how long a rolled-back optimizer waits before another try.
	CooldownDays int
	// MaxAttempts is how many times one optimizer may be promoted, or put on probation. After that a
	// rollback is left for the user to decide.
	MaxAttempts int
	// Probation lists the recoverable optimizers that may be kept only after a session-level A/B
	// comparison (docs/autopilot-probation.md). In list order, one at a time.
	Probation []string
	// ProbationMinSessionsPerArm is how many finished sessions each side of the comparison needs
	// before it can promote. A placeholder until a benchmark sets it.
	ProbationMinSessionsPerArm int
	// ProbationMaxDays is how long a probation may run without a clear result before the optimizer
	// goes back to shadow. A placeholder until a benchmark sets it.
	ProbationMaxDays int
	// TestFailMinSessions is how many sessions that ran an allowlisted test each arm needs before the
	// test_fail_rate guardrail can roll a trial back. A placeholder until a benchmark sets it.
	TestFailMinSessions int
	// TestFailMarginPts is how many percentage points more often sessions with the optimizer on may end with
	// failing tests than sessions without it, for T1 and T2 techniques. TestFailMarginPtsT3 is the stricter
	// margin for routing (T3) techniques. Placeholders until a benchmark sets them.
	TestFailMarginPts   float64
	TestFailMarginPtsT3 float64
	// ProbationMinByTier and TestFailMarginByTier replace the placeholders above for every tier a pre-registered
	// benchmark set them for (thresholds.toml, plan item 10.7); ThresholdSource names that benchmark per tier.
	ProbationMinByTier   map[technique.Tier]int
	TestFailMarginByTier map[technique.Tier]float64
	ThresholdSource      map[technique.Tier]string

	// The optimize policy's groups (empty in every lossless policy).
	//
	// Direct are guards that never change a request: they only warn the user, or stop one prompt once. They are
	// switched on when the user agrees, so the next session that starts has them, with no shadow period first (the
	// rule 6 amendment of 2026-11-24). Each is still measured, and its own guardrail rolls it back.
	Direct []string
	// Armed are recoverable hooks switched on when the user agrees, with no shadow period, and judged per use: each
	// acts only when its trigger appears, keeps what it removed fetchable, and goes back to shadow when one of its
	// guardrails trips (the net-value rule among them). They follow the guards' state machine. The rule 6 amendment
	// of 2026-12-04; optimize-v2 only.
	Armed []string
	// Held are T2 and T3 techniques the policy names that Autopilot cannot put on trial by itself: their trial is
	// started from its own command (a rule set's or the routine steer's trial, or the routine agents' files). They
	// sit in shadow, with the reason, until a benchmark verdict exists, and then Autopilot says which command starts
	// the trial on the user's own sessions.
	Held []string
	// ShadowOnly are estimated in shadow and never promoted, whatever the evidence.
	ShadowOnly []string
	// Outcome says what a trial is judged on: OutcomeBill (percent of the plan limits for a subscriber, API-equivalent
	// cost for an API key) or "" for the lossless policies' own metric.
	Outcome string
}

// OutcomeBill judges a trial on the user's bill: percent of the plan limits (from the limit fit) for a subscriber,
// API-equivalent cost for API-key traffic. See readTrial.
const OutcomeBill = "bill"

// IsDirect reports whether the policy switches the named guard on without a shadow period.
func (p Policy) IsDirect(name string) bool { return contains(p.Direct, name) }

// IsArmed reports whether the policy arms the named hook from the next session, judged per use.
func (p Policy) IsArmed(name string) bool { return contains(p.Armed, name) }

// IsHeld reports whether the named technique waits for a command of its own to start its trial.
func (p Policy) IsHeld(name string) bool { return contains(p.Held, name) }

// IsShadowOnly reports whether the policy keeps the named technique in shadow for good.
func (p Policy) IsShadowOnly(name string) bool { return contains(p.ShadowOnly, name) }

func contains(list []string, name string) bool {
	for _, e := range list {
		if e == name {
			return true
		}
	}
	return false
}

// testFailMargin is the test_fail_rate margin for a tier: stricter for T3 than for T1 and T2.
func (p Policy) testFailMargin(t technique.Tier) float64 {
	if m, ok := p.TestFailMarginByTier[t]; ok {
		return m
	}
	if t == technique.T3 {
		return p.TestFailMarginPtsT3
	}
	return p.TestFailMarginPts
}

// DefaultPolicy is the shipped "lossless-v1" policy.
func DefaultPolicy() Policy {
	return Policy{
		Name:         config.AutopilotPolicy,
		Eligible:     []string{"noise_normalizer", "duplicate_result_collapser"},
		MinSessions:  10,
		MinNetTokens: 2000,
		LookbackDays: 30,
		CooldownDays: 7,
		MaxAttempts:  2,

		TestFailMinSessions: 10,
		TestFailMarginPts:   10,
		TestFailMarginPtsT3: 5,
	}.withThresholds(DefaultThresholds())
}

// PolicyV2 is "lossless-v2": the v1 list, plus two recoverable optimizers that must pass probation, a
// session-level comparison, before they are kept. A user who agreed to it keeps exactly these two.
func PolicyV2() Policy {
	p := DefaultPolicy()
	p.Name = config.AutopilotPolicyV2
	p.Probation = []string{"hook_repeat_read", "hook_quiet_commands"}
	p.ProbationMinSessionsPerArm = 20
	p.ProbationMaxDays = 28
	return p
}

// PolicyV3 is "lossless-v3": v2 plus three more recoverable optimizers, each judged by its own guardrail as well
// as by probation. One trial runs at a time, in this order: the two from v2, then the output trimmer, the
// trove_run hint and the read limit. The numbers are the same placeholders as v2's until a benchmark sets them.
func PolicyV3() Policy {
	p := PolicyV2()
	p.Name = config.AutopilotPolicyV3
	p.Probation = append(p.Probation, "output_trimmer", "hook_large_output", "hook_read_limit")
	return p
}

// TrialPolicy is the policy `trove autopilot trials on` offers: the newest one with a probation list.
func TrialPolicy() Policy { return PolicyV3() }

// PolicyOptimize is "optimize-v1", the policy `trove setup` offers (docs/autopilot.md, "The optimize policy"). Its
// numbers are v2's placeholders until a benchmark sets them.
//
//   - Direct, on at the next session boundary: the cold-resume guard (in ask mode), the model-switch guard and the
//     cold-compact guard. None of them changes a request.
//   - Shadow first, promoted only by evidence: the two lossless v1 optimizers; low effort after a routine prompt and
//     clearing old thinking (T3, gateway only), which also need a benchmark verdict and then a session A/B; the
//     routine steer, the routine subagents and the Explore override, and Ponytail (T2 and T3), held until a benchmark
//     verdict exists and then tried on the user's own sessions; and the subagent cache lifetime, through the settings
//     policy's own rules.
//   - Shadow only: the two code-write nudges, the command output filters, the delta re-read, the search grouping, the
//     repeated-failure note, the MCP trim, the per-spawn subagent model and the terse-reply nudge.
func PolicyOptimize() Policy {
	p := PolicyV2()
	p.Name = config.AutopilotPolicyOptimize
	p.Probation = []string{optimize.OptimizerEffortRoutinePrompts, optimize.OptimizerThinkingClear}
	p.Direct = []string{config.OptimizerHookColdResume, config.OptimizerHookModelSwitch, config.OptimizerHookColdCompact}
	p.Held = []string{config.OptimizerHookRoutineSteer, tasks.FeatureRoutine, tasks.FeatureExplore, RuleTrialName("ponytail")}
	// The command filter, the delta re-read and the search grouping were added to shadow only by the owner on
	// 2026-12-10, the repeated-failure note, the MCP trim and the per-spawn subagent model on 2026-12-13 (plan Phase
	// 3, shadow first), and the terse-reply nudge on 2026-12-13 (plan Phase 4, Prompt 4.1): their estimates and held-out calls build up before anyone decides to arm them, which would need
	// a new yes (and, for the T2 note and the T3 subagent model, a benchmark verdict).
	p.ShadowOnly = []string{config.OptimizerHookWriteToEdit, config.OptimizerHookEditBatch, config.OptimizerHookCommandFilter,
		config.OptimizerHookDeltaReread, config.OptimizerHookSearchGroup, config.OptimizerHookRepeatFailure, config.OptimizerHookMCPTrim,
		config.OptimizerHookSubagentModel, config.OptimizerHookTerseReply}
	p.Outcome = OutcomeBill
	return p
}

// ArmedHooks are the hooks optimize-v2 arms: the ones whose every use the net-value rule can value on both sides
// (measure.PerUseJudged). The read limit and the read outline joined on 2026-12-13; the quiet commands, which record
// no size on either side, stay out.
func ArmedHooks() []string { return measure.PerUseJudged() }

// PolicyOptimizeV2 is "optimize-v2", what `trove setup` offers since 2026-12-04: optimize-v1, plus the hooks in
// ArmedHooks armed from the next session and judged per use instead of by probation.
func PolicyOptimizeV2() Policy {
	p := PolicyOptimize()
	p.Name = config.AutopilotPolicyOptimizeV2
	p.Armed = ArmedHooks()
	return p
}

// ArmedSince is when the user agreed to a policy that arms hooks, the line a before/after comparison is drawn at;
// zero when Autopilot is off or the policy arms none.
func ArmedSince(f config.AutopilotFile) time.Time {
	if !f.Enabled || f.ConsentedAt == 0 || len(PolicyFor(f.Policy).Armed) == 0 {
		return time.Time{}
	}
	return time.UnixMilli(f.ConsentedAt)
}

// OfferedOptimize is the optimize policy `trove setup` and `trove autopilot on` offer.
func OfferedOptimize() Policy { return PolicyOptimizeV2() }

// PolicyFor returns the policy a consent record names, or DefaultPolicy for one this version does not know
// (which only ever shrinks what Autopilot may do).
func PolicyFor(name string) Policy {
	switch name {
	case config.AutopilotPolicyOptimizeV2:
		return PolicyOptimizeV2()
	case config.AutopilotPolicyOptimize:
		return PolicyOptimize()
	case config.AutopilotPolicyV3:
		return PolicyV3()
	case config.AutopilotPolicyV2:
		return PolicyV2()
	}
	return DefaultPolicy()
}

// PolicyOf is the policy a consent record gives: PolicyFor its name, plus, under the optimize policy, the lossless
// trial candidates when the user also agreed to trials (`trove autopilot trials on`).
func PolicyOf(f config.AutopilotFile) Policy {
	p := PolicyFor(f.Policy)
	if f.IsOptimize() && f.HasTrials() {
		p.Probation = append([]string{}, p.Probation...)
		for _, n := range TrialPolicy().Probation {
			if !p.IsArmed(n) { // an armed hook is judged per use, never also put on trial
				p.Probation = append(p.Probation, n)
			}
		}
	}
	return p
}

// NeedsProbation reports whether the named optimizer must pass probation before it is kept.
func (p Policy) NeedsProbation(name string) bool {
	for _, e := range p.Probation {
		if e == name {
			return true
		}
	}
	return false
}

// Names returns every optimizer the policy names: the lossless list, the probation list, then the optimize policy's
// direct, held and shadow-only groups.
func (p Policy) Names() []string {
	var out []string
	for _, l := range [][]string{p.Eligible, p.Probation, p.Direct, p.Armed, p.Held, p.ShadowOnly} {
		out = append(out, l...)
	}
	return out
}

// VerdictBlocker says why the named technique may not leave shadow yet because it is T2 or T3 and no committed
// benchmark verdict clears it, or "". A T1 technique, or one the registry does not know, needs none.
func VerdictBlocker(name string) string {
	t, ok := technique.Get(RuleTrialTool(name))
	if !ok || t.Tier == technique.T1 || t.Tier == "" || t.BenchVerdict != "" {
		return ""
	}
	return "it is " + string(t.Tier) + " and no benchmark verdict clears it yet, so it stays in shadow"
}

// DecideFor is Decide for any name the policy names: the optimize policy's direct guards, held and shadow-only
// techniques have their own rules; the rest go through the state machine. Pure, like Decide.
func (p Policy) DecideFor(name string, cur config.AutopilotEntry, ev Evidence, now time.Time) Decision {
	switch {
	case p.IsDirect(name):
		return p.decideDirect(cur, ev, now, reasonDirectOn)
	case p.IsArmed(name):
		return p.decideDirect(cur, ev, now, reasonArmedOn)
	case p.IsHeld(name):
		return decideHeld(name, cur, ev, now)
	case p.IsShadowOnly(name):
		return decideShadowOnly(cur, ev, now)
	}
	return p.Decide(cur, ev, now)
}

// Reasons the optimize policy's own groups give. Plain English, shown by `trove autopilot` and `trove status`.
const (
	reasonDirectOn    = "on from the optimize policy: a guard that never changes a request; measured, and rolled back if you keep overriding it"
	reasonArmedOn     = "on from the optimize policy: acts only when its trigger appears, keeps the full text fetchable; each use is valued, and it goes back to shadow if the agent keeps undoing it or it costs more than it saves"
	reasonShadowOnly  = "shadow only: the optimize policy estimates it and never turns it on"
	reasonHeldVerdict = "a benchmark verdict exists; try it on your own sessions with "
)

// decideDirect is the state machine for a guard, or an armed hook, the optimize policy switches on with no shadow
// period; onReason is what an item that is on says. A rollback by a guardrail holds it off for the cool-down, after
// which it is on again, at most MaxAttempts times.
func (p Policy) decideDirect(cur config.AutopilotEntry, ev Evidence, now time.Time, onReason string) Decision {
	next := cur
	set := func(state, reason string) {
		next.State, next.Reason, next.SinceMS = state, reason, now.UnixMilli()
	}
	turnOn := func() {
		set(config.AutopilotOn, onReason)
		next.Attempts = cur.Attempts + 1
	}
	switch cur.State {
	case config.AutopilotOn:
		switch {
		case ev.RolledBack:
			set(config.AutopilotRolledBack, "its guardrail rolled it back to shadow")
		case ev.Unavailable != "":
			set(config.AutopilotShadow, "no longer available in your setup: "+ev.Unavailable)
		case ev.Blocked != "":
			set(config.AutopilotShadow, "held back: "+ev.Blocked)
		}
	case config.AutopilotRolledBack:
		switch {
		case cur.Attempts >= p.MaxAttempts:
			next.Reason = "rolled back after the maximum number of tries; leaving it for you to decide"
		case now.Sub(time.UnixMilli(cur.SinceMS)) >= time.Duration(p.CooldownDays)*24*time.Hour:
			turnOn()
			next.Reason = "cool-down over; " + onReason
			return Decision{Entry: next, ClearRollback: ev.RolledBack}
		default:
			next.Reason = "rolled back; waiting out the cool-down"
		}
	default: // off, shadow, candidate, or anything unknown
		switch {
		case ev.Unavailable != "":
			if cur.State != config.AutopilotShadow {
				set(config.AutopilotShadow, "not available in your setup: "+ev.Unavailable)
			} else {
				next.Reason = "not available in your setup: " + ev.Unavailable
			}
		case ev.Blocked != "":
			if cur.State != config.AutopilotShadow {
				set(config.AutopilotShadow, "held back: "+ev.Blocked)
			} else {
				next.Reason = "held back: " + ev.Blocked
			}
		case ev.RolledBack:
			// A guardrail rollback is still in effect (for example from before the user agreed): wait it out.
			set(config.AutopilotRolledBack, "its guardrail rolled it back to shadow")
		default:
			turnOn()
		}
	}
	return Decision{Entry: next}
}

// decideHeld keeps a held technique in shadow with the reason, or leaves alone a trial the user started for it.
func decideHeld(name string, cur config.AutopilotEntry, ev Evidence, now time.Time) Decision {
	if cur.State == config.AutopilotProbation {
		return Decision{Entry: cur} // the user's own trial; advanceRuleTrials judges it
	}
	why := VerdictBlocker(name)
	switch {
	case ev.Unavailable != "":
		why = "not available in your setup: " + ev.Unavailable
	case why == "":
		why = reasonHeldVerdict + heldCommand(name)
	}
	return shadowWith(cur, why, now)
}

// heldCommand is the command that starts a held technique's trial on the user's own sessions.
func heldCommand(name string) string {
	switch name {
	case tasks.FeatureRoutine:
		return "`trove tasks apply agents`"
	case tasks.FeatureExplore:
		return "`trove tasks apply explore`"
	}
	return "`trove autopilot trial " + RuleTrialTool(name) + "`"
}

func decideShadowOnly(cur config.AutopilotEntry, ev Evidence, now time.Time) Decision {
	why := reasonShadowOnly
	if ev.Unavailable != "" {
		why = "not available in your setup: " + ev.Unavailable
	}
	return shadowWith(cur, why, now)
}

// shadowWith puts an entry in shadow with the reason. The time changes only with the state.
func shadowWith(cur config.AutopilotEntry, why string, now time.Time) Decision {
	next := cur
	if cur.State != config.AutopilotShadow {
		next.State, next.SinceMS = config.AutopilotShadow, now.UnixMilli()
	}
	next.Reason = why
	return Decision{Entry: next}
}

// IsEligible reports whether the policy may promote the named optimizer.
func (p Policy) IsEligible(name string) bool {
	for _, e := range p.Eligible {
		if e == name {
			return true
		}
	}
	return false
}

// Evidence is what Decide needs to know about one optimizer. All of it is a
// count or an estimate; none of it is content.
type Evidence struct {
	// BaselineDone is true once the install's baseline period has passed.
	BaselineDone bool
	// ShadowSessions is how many sessions in the window ran it in shadow.
	ShadowSessions int
	// NetTokens is estimated tokens removed minus declared overhead, in the window.
	NetTokens int64
	// RolledBack is true while a guardrail rollback to shadow is in effect.
	RolledBack bool
	// Blocked is a plain-English reason the technique registry gives when something that is
	// already on cannot run beside this optimizer. Empty means nothing is in the way.
	Blocked string
	// Unavailable is a plain-English reason this optimizer cannot run in the user's setup (it
	// needs a channel, the gateway or the hooks, that recorded nothing while the other did). Empty
	// means it can run, or nothing has been seen yet so it is still collecting.
	Unavailable string
	// NeedsProbation is true when the policy requires a session-level comparison before this optimizer is kept.
	NeedsProbation bool
	// NoSavingEstimate is true when shadow mode cannot put a number on the saving (see the registry's
	// NoSavingEstimate). The net-token threshold is skipped for it, and only probation can judge it.
	NoSavingEstimate bool
	// CanProbation says whether a probation can run for this user now. Empty means it can; otherwise it is
	// the plain-English reason it cannot (A/B comparison is off, or there is no gateway to assign arms).
	CanProbation string
	// OtherInProbation names another optimizer already in probation, or is empty. Only one runs at a time.
	OtherInProbation string
	// Probation is the comparison's result so far, while in probation. The zero value means no result yet.
	Probation ProbationEvidence
	// Tests is the trial's test_fail_rate evidence, while in probation. The zero value decides nothing.
	Tests TestEvidence
}

// TestEvidence is the test_fail_rate input for a trial: per arm, the sessions that ran an allowlisted test
// and how many ended failing (measured), plus the technique's tier, which sets the margin.
type TestEvidence struct {
	Tier    technique.Tier
	On, Off measure.TestFailArm
}

// ProbationEvidence is what the session-level comparison shows so far. Status is the experiment package's
// status string ("saves", "costs_more", "worse_outcomes", "no_clear_effect", "not_enough_data"), or empty
// when no comparison has been read.
type ProbationEvidence struct {
	Status    string
	NOn, NOff int
}

// Decision is Decide's answer.
type Decision struct {
	Entry config.AutopilotEntry
	// ClearRollback asks the caller to lift the guardrail rollback so the
	// optimizer can be tried again. Set only after the cool-down.
	ClearRollback bool
}

func (p Policy) ready(ev Evidence) (bool, string) {
	switch {
	case ev.Blocked != "":
		return false, "held back: " + ev.Blocked
	case ev.Unavailable != "":
		return false, "not available in your setup: " + ev.Unavailable
	case !ev.BaselineDone:
		return false, "waiting for the baseline period to finish"
	case ev.ShadowSessions < p.MinSessions:
		return false, fmt.Sprintf("%d of %d shadow sessions so far", ev.ShadowSessions, p.MinSessions)
	case !ev.NoSavingEstimate && ev.NetTokens < p.MinNetTokens:
		return false, fmt.Sprintf("estimated net saving is %d tokens, below the %d needed", ev.NetTokens, p.MinNetTokens)
	}
	return true, ""
}

// Decide is the state machine for one eligible optimizer. It is a pure function
// of its inputs. The caller applies the result, and states reach the engine only
// through pins taken when a session starts.
func (p Policy) Decide(cur config.AutopilotEntry, ev Evidence, now time.Time) Decision {
	next := cur
	set := func(state, reason string) {
		next.State, next.Reason, next.SinceMS = state, reason, now.UnixMilli()
	}
	switch cur.State {
	case "", config.AutopilotOff:
		set(config.AutopilotShadow, "collecting shadow estimates")
	case config.AutopilotShadow:
		if ok, why := p.ready(ev); ok {
			set(config.AutopilotCandidate, "evidence looks good; confirming on the next check")
		} else {
			next.Reason = why
		}
	case config.AutopilotCandidate:
		ok, why := p.ready(ev)
		switch {
		case !ok:
			set(config.AutopilotShadow, "evidence did not hold: "+why)
		case !ev.NeedsProbation:
			set(config.AutopilotOn, "turned on from shadow evidence (estimated)")
			next.Attempts = cur.Attempts + 1
		case cur.Attempts >= p.MaxAttempts:
			set(config.AutopilotShadow, "already tried the maximum number of times; leaving it for you to decide")
		case ev.CanProbation != "":
			set(config.AutopilotShadow, "needs a trial against sessions without it, which cannot run: "+ev.CanProbation)
		case ev.OtherInProbation != "":
			next.Reason = "waiting for " + ev.OtherInProbation + " to finish its trial"
		default:
			set(config.AutopilotProbation, "on for about half of new sessions, chosen at random, to compare with the rest")
			next.Attempts = cur.Attempts + 1
		}
	case config.AutopilotProbation:
		return p.decideProbation(cur, ev, now)
	case config.AutopilotOn:
		if ev.RolledBack {
			set(config.AutopilotRolledBack, "a guardrail rolled it back to shadow")
		} else if ev.Unavailable != "" {
			// Something it needs went away, for example Claude Code was updated and the hook probe no longer
			// covers it. The program already runs it as shadow in that case; say so, and let it earn its way back.
			set(config.AutopilotShadow, "no longer available in your setup: "+ev.Unavailable)
		}
	case config.AutopilotRolledBack:
		switch {
		case cur.Attempts >= p.MaxAttempts:
			next.Reason = "rolled back after the maximum number of tries; leaving it for you to decide"
		case now.Sub(time.UnixMilli(cur.SinceMS)) >= time.Duration(p.CooldownDays)*24*time.Hour:
			set(config.AutopilotShadow, "cool-down over; collecting shadow estimates again")
			return Decision{Entry: next, ClearRollback: ev.RolledBack}
		default:
			next.Reason = "rolled back; waiting out the cool-down"
		}
	default:
		set(config.AutopilotShadow, "unknown state reset to shadow")
	}
	return Decision{Entry: next}
}

// NetOf is the estimated net tokens an optimizer kept out of the context across the evidence: what
// it removed, minus the text it adds (rule 15). The cost comes from the technique registry, so there
// is one place it is declared. It is charged per session for text every session pays, and per event for
// text added each time it acts, unless the optimizer's own estimate already subtracts that. An
// optimizer that adds text without declaring numbers cannot be charged here: its figure is returned as
// it is, for the planner to show, and Advance refuses to promote it (see CannotJudge).
func (p Policy) NetOf(name string, sessions, events int, removed float64) int64 {
	o, ok := technique.OverheadOf(name)
	if !ok {
		return int64(removed)
	}
	net := int64(removed) - o.PerSession*int64(sessions)
	if !o.Netted {
		net -= o.PerUse * int64(events)
	}
	return net
}

// CannotJudge says why Autopilot cannot judge an optimizer from shadow evidence (its cost cannot be netted, or its
// shadow mode has no saving estimate), or "" when it can. Autopilot never
// promotes what it cannot charge for (rule 15). Names the registry does not know are left alone: they
// are not text-adding techniques the registry tracks.
func (p Policy) CannotJudge(name string) string {
	if _, known := technique.Get(name); !known {
		return ""
	}
	// A technique with no shadow estimate can still be judged by probation, which measures sessions.
	if NoSavingEstimate(name) && !p.NeedsProbation(name) {
		return noEstimateReason
	}
	if _, ok := technique.OverheadOf(name); !ok {
		return "its cost in added text is not declared as numbers, so it cannot be charged against its saving"
	}
	return ""
}

const noEstimateReason = "its shadow mode counts what it would have done but cannot estimate the tokens that would save, so Autopilot has no saving to judge"

// NoSavingEstimate reports whether the named technique's shadow mode cannot put a number on its saving.
func NoSavingEstimate(name string) bool {
	t, ok := technique.Get(name)
	return ok && t.NoSavingEstimate
}

// decideProbation is the probation branch of Decide. The optimizer is on for a random half of new sessions.
// It is kept only on a clean comparison, and goes back to shadow when the comparison is bad, cannot run, or
// shows nothing by the deadline.
func (p Policy) decideProbation(cur config.AutopilotEntry, ev Evidence, now time.Time) Decision {
	next := cur
	set := func(state, reason string) {
		next.State, next.Reason, next.SinceMS = state, reason, now.UnixMilli()
	}
	pe := ev.Probation
	testsTrip, testsWhy := measure.TestFailTrips(ev.Tests.On, ev.Tests.Off, p.TestFailMinSessions, p.testFailMargin(ev.Tests.Tier))
	switch {
	case ev.RolledBack:
		set(config.AutopilotRolledBack, "a guardrail rolled it back to shadow during the trial")
	case testsTrip:
		set(config.AutopilotRolledBack, "test_fail_rate guardrail: "+testsWhy+"; back to shadow")
	case ev.Unavailable != "":
		set(config.AutopilotShadow, "no longer available in your setup: "+ev.Unavailable)
	case ev.CanProbation != "":
		set(config.AutopilotShadow, "the trial cannot continue: "+ev.CanProbation)
	case pe.Status == "costs_more" || pe.Status == "worse_outcomes":
		set(config.AutopilotRolledBack, "the trial showed it makes sessions worse (measured); back to shadow")
	case pe.Status == "saves" && pe.NOn >= p.probationMin(ev.Tests.Tier) && pe.NOff >= p.probationMin(ev.Tests.Tier):
		set(config.AutopilotOn, "kept after a clean trial against sessions without it (measured)")
	case now.Sub(time.UnixMilli(cur.SinceMS)) >= time.Duration(p.ProbationMaxDays)*24*time.Hour:
		set(config.AutopilotShadow, fmt.Sprintf("no measurable benefit after %d days of trial; leaving it in shadow", p.ProbationMaxDays))
	default:
		next.Reason = fmt.Sprintf("trial running: %d sessions with it on and %d with it off so far, each side needs %d", pe.NOn, pe.NOff, p.probationMin(ev.Tests.Tier))
	}
	return Decision{Entry: next}
}
