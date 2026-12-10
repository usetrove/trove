package stress

import (
	"bytes"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"

	"github.com/usetrove/trove/internal/autopilot"
	"github.com/usetrove/trove/internal/experiment"
	"github.com/usetrove/trove/internal/hooks"
	"github.com/usetrove/trove/internal/measure/limitfit"
	"github.com/usetrove/trove/internal/optimize"
)

// The policy replay (`trove bench replay-policies`): the replayed hooks and guards under three policies, compared
// per task. Same privacy rules as replay.go: the logs are read once, in memory; a session's working directory is
// hashed under a salt made for the run and then dropped; the report holds counts, token totals and percentages
// only, never a session key, a repo hash, a path or any text.
//
//   - always_on: every item on in every session.
//   - switching: each item decided once at session start by policy_rules.toml, from the repo's earlier sessions
//     (PRINCIPLES.md rule 5; owner decision D2). A repo's first session has every item on.
//   - hindsight: each item on in a session only when it saved net tokens in that session. It needs the session's
//     own outcome, so it is an upper bound for any policy and can never ship.
//
// Guards are on in every policy: they change no request, so a replay sees only their cost, and switching them off
// in hindsight would count a saving that is only the guard's silence.

// Policy names.
const (
	PolicyAlwaysOn  = "always_on"
	PolicySwitching = "switching"
	PolicyHindsight = "hindsight"
)

// Decisions, from the source plan's rule.
const (
	DecisionSimple   = "keep rules simple"
	DecisionAlwaysOn = "ship always-on, skip rules"
	DecisionRicher   = "a richer policy may pay"
	DecisionNone     = "no decision"
)

// keepShare and avoidShare are the source plan's bar for "keep rules simple": switching keeps at least 90% of
// always-on's saving and avoids most (over half) of its overhead. richerFactor is its bar for "a richer policy
// may pay": hindsight beats switching by more than twice always-on's net.
const (
	keepShare    = 0.90
	avoidShare   = 0.50
	richerFactor = 2.0
)

// PolicyReport compares the policies. Every figure is estimated.
type PolicyReport struct {
	Label               string `json:"label"` // always "estimated"
	LogFiles            int    `json:"log_files"`
	FilesUnreadable     int    `json:"log_files_unreadable"`
	Sessions            int    `json:"sessions"`
	Repos               int    `json:"repos"`
	SessionsWithoutRepo int    `json:"sessions_without_repo"`
	ClosedTasks         int    `json:"closed_tasks"`
	OpenTasks           int    `json:"open_tasks"`
	RuleWindow          int    `json:"rule_window_sessions"`

	Policies []PolicyResult    `json:"policies"`
	Rules    []PolicyRuleCount `json:"rules"`

	// Switching against always-on: its share of always-on's saving (before overhead) and of its net, and the
	// share of always-on's overhead it did not pay. Nil when always-on has nothing to compare against.
	SwitchingKeepsSavingPct    *float64 `json:"switching_keeps_saving_pct"`
	SwitchingKeepsNetPct       *float64 `json:"switching_keeps_net_pct"`
	SwitchingAvoidsOverheadPct *float64 `json:"switching_avoids_overhead_pct"`

	// PlanShare says what the plan-share figures are based on, or why there are none.
	PlanShare string   `json:"plan_share"`
	Decision  string   `json:"decision"`
	Verdict   string   `json:"verdict"`
	Limits    []string `json:"limits"`
}

// PolicyResult is one policy's totals. Tokens are cache writes and reads over the rest of each session, as the
// replay values a use (estimated).
type PolicyResult struct {
	Name           string      `json:"name"`
	Label          string      `json:"label"`
	SavedTokens    int64       `json:"saved_tokens"`
	OverheadTokens int64       `json:"overhead_tokens"`
	NetTokens      int64       `json:"net_tokens"`
	ClosedTasks    PolicyTasks `json:"closed_tasks"`
	OpenTasks      PolicyTasks `json:"open_tasks"`
	// ItemSessions counts (session, item) pairs; ItemSessionsOff those the policy had off.
	ItemSessions    int              `json:"item_sessions"`
	ItemSessionsOff int              `json:"item_sessions_off"`
	OffPct          float64          `json:"off_pct"`
	Off             []PolicyItemOff  `json:"off_by_item"`
	PlanShare       *PolicyPlanShare `json:"plan_share,omitempty"`
}

// PolicyTasks is a policy's net over one kind of task.
type PolicyTasks struct {
	Tasks            int     `json:"tasks"`
	NetTokens        int64   `json:"net_tokens"`
	NetTokensPerTask float64 `json:"net_tokens_per_task"`
}

// PolicyItemOff is how many sessions a policy had one item off.
type PolicyItemOff struct {
	Item        string `json:"item"`
	SessionsOff int    `json:"sessions_off"`
}

// PolicyPlanShare is a policy's net as a share of each plan limit, from the user's limit fit (estimated).
type PolicyPlanShare struct {
	FiveHour *PolicyShare `json:"five_hour,omitempty"`
	Week     *PolicyShare `json:"seven_day,omitempty"`
}

// PolicyShare is a net in percentage points of one limit, with a 90% interval.
type PolicyShare struct {
	Basis         string          `json:"basis"`
	Net           limitfit.Range  `json:"net_pct"`
	PerClosedTask *limitfit.Range `json:"net_pct_per_closed_task,omitempty"`
	// UnweighedModels counts models whose tokens the fit could not weigh; they are left out, never counted as zero.
	UnweighedModels int `json:"unweighed_models,omitempty"`
}

// PolicyRuleCount is how one switching rule decided, one decision per session for all its items.
type PolicyRuleCount struct {
	Rule  string   `json:"rule"`
	Items []string `json:"items"`
	On    int      `json:"on"`
	Off   int      `json:"off"`
	// FirstSession counts the "on" decisions made for a repo's first session (or one with no working directory),
	// which have no earlier sessions to read.
	FirstSession int `json:"first_session_on"`
}

// ReplayPolicies replays the logs under dir and compares the policies. fit is the user's limit fit, or nil; now
// prices the tokens for the plan share.
func ReplayPolicies(dir string, fit *limitfit.Result, now time.Time) (PolicyReport, error) {
	sum, err := replayLogs(dir, 0)
	if err != nil {
		return PolicyReport{}, err
	}
	r := comparePolicies(sum.sessions, policyRules, fit, now)
	r.LogFiles, r.FilesUnreadable = sum.LogFiles, sum.FilesUnreadable
	for _, l := range sum.Limits {
		// The gateway optimizers are not run here, and shared tool definitions are charged once per session.
		if !strings.HasPrefix(l, "Requests are sampled") && l != limitToolDefsPerHook {
			r.Limits = append(r.Limits, l)
		}
	}
	return r, nil
}

// tokTable is tokens by model and type.
type tokTable = map[string][limitfit.NTypes]int64

func tokTotal(t tokTable) int64 {
	var n int64
	for _, v := range t {
		for _, x := range v {
			n += x
		}
	}
	return n
}

func tokAdd(dst, src tokTable) {
	for m, v := range src {
		d := dst[m]
		for k := range v {
			d[k] += v[k]
		}
		dst[m] = d
	}
}

// policyAcc accumulates one policy.
type policyAcc struct {
	saved, overhead             tokTable // every task
	savedClosed, overheadClosed tokTable
	off                         map[string]int
	pairs, pairsOff             int
}

func newAcc() *policyAcc {
	return &policyAcc{saved: tokTable{}, overhead: tokTable{}, savedClosed: tokTable{}, overheadClosed: tokTable{}, off: map[string]int{}}
}

// policyItems are the items the policies switch: every replayed hook and guard.
func policyItems() []string {
	return append(append([]string(nil), hooks.ReplayHooks...), hooks.ReplayGuardNames...)
}

func isGuard(item string) bool {
	for _, g := range hooks.ReplayGuardNames {
		if g == item {
			return true
		}
	}
	return false
}

// add counts one item's (or one shared cost's) tokens per task into the policy's totals.
func (acc *policyAcc) add(s replaySession, ts []itemTask) {
	for k, t := range ts {
		tokAdd(acc.saved, t.saved)
		tokAdd(acc.overhead, t.overhead)
		if k < len(s.tasks) && s.tasks[k].closed {
			tokAdd(acc.savedClosed, t.saved)
			tokAdd(acc.overheadClosed, t.overhead)
		}
	}
}

// hindsightShared turns off, in hindsight, every item of a shared cost whose items on do not together save more
// than it costs. Each item is already on only when it saved net of its own overhead, so keeping the group's
// positive items and paying the shared cost once, or dropping the group, is the best hindsight can do.
func hindsightShared(s replaySession, items []string, on map[string]bool) {
	gain := map[string]int64{}
	for _, it := range items {
		if key := sharedKey(it); key != "" && on[it] && !isGuard(it) {
			gain[key] += itemNet(s.items[it])
		}
	}
	for key, g := range gain {
		if g > -itemNet(s.shared[key]) { // a shared cost saves nothing: its net is minus what it costs
			continue
		}
		for _, it := range items {
			if sharedKey(it) == key && !isGuard(it) {
				on[it] = false
			}
		}
	}
}

// itemNet is what an item saved net of its overhead over a whole session, in tokens.
func itemNet(ts []itemTask) int64 {
	var n int64
	for _, t := range ts {
		n += tokTotal(t.saved) - tokTotal(t.overhead)
	}
	return n
}

// comparePolicies runs the three policies over the replayed sessions. It is pure: everything comes from its
// arguments.
func comparePolicies(sessions []replaySession, tbl policyTable, fit *limitfit.Result, now time.Time) PolicyReport {
	ss := append([]replaySession(nil), sessions...)
	sort.SliceStable(ss, func(i, j int) bool {
		if !ss[i].start.Equal(ss[j].start) {
			return ss[i].start.Before(ss[j].start)
		}
		return ss[i].index < ss[j].index
	})
	out := PolicyReport{Label: "estimated", Sessions: len(ss), RuleWindow: tbl.Window}
	items := policyItems()
	names := []string{PolicyAlwaysOn, PolicySwitching, PolicyHindsight}
	accs := map[string]*policyAcc{}
	for _, n := range names {
		accs[n] = newAcc()
	}
	counts := make([]PolicyRuleCount, len(tbl.Rules))
	for i, r := range tbl.Rules {
		counts[i] = PolicyRuleCount{Rule: r.Name, Items: r.Items}
	}
	history := map[string][]sessionSignals{}
	for _, s := range ss {
		for _, t := range s.tasks {
			if t.closed {
				out.ClosedTasks++
			} else {
				out.OpenTasks++
			}
		}
		// Switching: decided from the repo's earlier sessions only, before this one is added to them.
		var past []sessionSignals
		if s.repo == "" {
			out.SessionsWithoutRepo++
		} else {
			past = history[s.repo]
			if len(past) > tbl.Window {
				past = past[len(past)-tbl.Window:]
			}
		}
		first := len(past) == 0
		switching := map[string]bool{}
		for i, r := range tbl.Rules {
			on := first || r.on(past)
			switch {
			case first:
				counts[i].On++
				counts[i].FirstSession++
			case on:
				counts[i].On++
			default:
				counts[i].Off++
			}
			for _, it := range r.Items {
				switching[it] = on
			}
		}
		if s.repo != "" {
			history[s.repo] = append(history[s.repo], s.signals)
		}

		for _, n := range names {
			acc := accs[n]
			on := map[string]bool{}
			for _, it := range items {
				switch n {
				case PolicyAlwaysOn:
					on[it] = true
				case PolicySwitching:
					on[it] = switching[it]
				case PolicyHindsight:
					on[it] = isGuard(it) || itemNet(s.items[it]) > 0
				}
			}
			if n == PolicyHindsight {
				hindsightShared(s, items, on)
			}
			paid := map[string]bool{}
			for _, it := range items {
				acc.pairs++
				if !on[it] {
					acc.pairsOff++
					acc.off[it]++
					continue
				}
				acc.add(s, s.items[it])
				// A shared cost is paid once per session, by the first item on that relies on it.
				if key := sharedKey(it); key != "" && !paid[key] {
					paid[key] = true
					acc.add(s, s.shared[key])
				}
			}
		}
	}
	out.Repos = len(history)
	out.Rules = counts

	for _, n := range names {
		out.Policies = append(out.Policies, policyResult(n, accs[n], items, out.ClosedTasks, out.OpenTasks, fit, now))
	}
	a, b := out.Policies[0], out.Policies[1]
	if a.SavedTokens > 0 {
		out.SwitchingKeepsSavingPct = pct(b.SavedTokens, a.SavedTokens)
	}
	if a.NetTokens > 0 {
		out.SwitchingKeepsNetPct = pct(b.NetTokens, a.NetTokens)
	}
	if a.OverheadTokens > 0 {
		out.SwitchingAvoidsOverheadPct = pct(a.OverheadTokens-b.OverheadTokens, a.OverheadTokens)
	}
	out.PlanShare = planShareNote(fit)
	out.Verdict, out.Decision = policyDecision(out)
	out.Limits = policyLimits()
	return out
}

func pct(num, den int64) *float64 {
	v := round2(100 * float64(num) / float64(den))
	return &v
}

func policyResult(name string, acc *policyAcc, items []string, closed, open int, fit *limitfit.Result, now time.Time) PolicyResult {
	label := "estimated"
	if name == PolicyHindsight {
		label = "estimated, upper bound: decided from each session's own outcome, so no policy that could ship reaches it"
	}
	r := PolicyResult{Name: name, Label: label, SavedTokens: tokTotal(acc.saved), OverheadTokens: tokTotal(acc.overhead),
		ItemSessions: acc.pairs, ItemSessionsOff: acc.pairsOff}
	r.NetTokens = r.SavedTokens - r.OverheadTokens
	closedNet := tokTotal(acc.savedClosed) - tokTotal(acc.overheadClosed)
	r.ClosedTasks = PolicyTasks{Tasks: closed, NetTokens: closedNet}
	r.OpenTasks = PolicyTasks{Tasks: open, NetTokens: r.NetTokens - closedNet}
	if closed > 0 {
		r.ClosedTasks.NetTokensPerTask = round2(float64(closedNet) / float64(closed))
	}
	if open > 0 {
		r.OpenTasks.NetTokensPerTask = round2(float64(r.OpenTasks.NetTokens) / float64(open))
	}
	if acc.pairs > 0 {
		r.OffPct = round2(100 * float64(acc.pairsOff) / float64(acc.pairs))
	}
	r.Off = []PolicyItemOff{}
	for _, it := range items {
		if acc.off[it] > 0 {
			r.Off = append(r.Off, PolicyItemOff{Item: it, SessionsOff: acc.off[it]})
		}
	}
	five := limitShareOf(fit, false, now, acc, closed)
	week := limitShareOf(fit, true, now, acc, closed)
	if five != nil || week != nil {
		r.PlanShare = &PolicyPlanShare{FiveHour: five, Week: week}
	}
	return r
}

// limitShareOf is a policy's net as a share of one limit, or nil when the fit cannot weigh that limit.
func limitShareOf(fit *limitfit.Result, week bool, now time.Time, acc *policyAcc, closed int) *PolicyShare {
	all, basis, unweighed, ok := netShare(fit, week, now, acc.saved, acc.overhead)
	if !ok {
		return nil
	}
	s := &PolicyShare{Basis: limitfit.BasisText[basis], Net: all, UnweighedModels: unweighed}
	if closed > 0 {
		if c, _, _, ok := netShare(fit, week, now, acc.savedClosed, acc.overheadClosed); ok {
			n := float64(closed)
			s.PerClosedTask = &limitfit.Range{Point: round6(c.Point / n), Lo: round6(c.Lo / n), Hi: round6(c.Hi / n)}
		}
	}
	return s
}

// netShare weighs saved and overhead tokens model by model with LimitWeigher's math (autopilot.LimitShare) and
// nets them. The interval is wider than the exact one: the models' intervals are added, and the overhead's high
// end is taken from the saving's low end (and the other way round).
func netShare(fit *limitfit.Result, week bool, now time.Time, saved, overhead tokTable) (net limitfit.Range, basis string, unweighed int, ok bool) {
	if !autopilot.CanWeighLimit(fit, week) {
		return net, "", 0, false
	}
	models := map[string]bool{}
	for m := range saved {
		models[m] = true
	}
	for m := range overhead {
		models[m] = true
	}
	ms := make([]string, 0, len(models))
	for m := range models {
		ms = append(ms, m)
	}
	sort.Strings(ms)
	weigh := func(m string, t [limitfit.NTypes]int64) (*limitfit.Share, bool) {
		if t == ([limitfit.NTypes]int64{}) {
			return &limitfit.Share{}, true
		}
		s := autopilot.LimitShare(fit, week, now, experiment.SessionUsage{Model: m, Input: t[limitfit.TInput],
			Output: t[limitfit.TOutput], Read: t[limitfit.TCacheRead], Write5m: t[limitfit.TWrite5m], Write1h: t[limitfit.TWrite1h]})
		return s, s != nil
	}
	for _, m := range ms {
		sv, ok1 := weigh(m, saved[m])
		ov, ok2 := weigh(m, overhead[m])
		if !ok1 || !ok2 {
			unweighed++
			continue
		}
		if basis == "" {
			basis = sv.Basis
		}
		if basis == "" {
			basis = ov.Basis
		}
		net.Point += sv.Point - ov.Point
		net.Lo += sv.Lo - ov.Hi
		net.Hi += sv.Hi - ov.Lo
	}
	net = limitfit.Range{Point: round6(net.Point), Lo: round6(net.Lo), Hi: round6(net.Hi)}
	return net, basis, unweighed, true
}

// planShareNote says what the plan share is based on, or why there is none.
func planShareNote(fit *limitfit.Result) string {
	switch {
	case fit == nil:
		return "No plan share: Trove has no limit fit for this account yet. The fit needs plan-meter readings from the " +
			"status line and is computed by `trove report` (see docs/limit-fit.md). The token figures stand on their own."
	case !autopilot.CanWeighLimits(fit):
		return fmt.Sprintf("No plan share: the limit fit has %d clean intervals, and %d are needed before anything is "+
			"shown as a share of the limits (see docs/limit-fit.md). The token figures stand on their own.",
			fit.FiveHour.CleanIntervals, limitfit.PriceIntervals)
	}
	return "Plan share is estimated from your limit fit, with its 90% interval (see docs/limit-fit.md)."
}

// policyDecision applies the source plan's rule, in this order: always-on at least as good as switching ships
// always-on; hindsight beating switching by more than twice always-on's net says a richer policy may pay;
// switching keeping 90% of the saving while avoiding most of the overhead says keep the rules simple.
func policyDecision(r PolicyReport) (verdict, line string) {
	a, b, c := r.Policies[0], r.Policies[1], r.Policies[2]
	f := func(p *float64) string {
		if p == nil {
			return "n/a"
		}
		return fmt.Sprintf("%.1f%%", *p)
	}
	head := "Policy decision (estimated): "
	switch {
	case r.Sessions == 0 || a.SavedTokens == 0:
		return DecisionNone, head + DecisionNone + ": no hook kept anything out on these logs, so there is nothing to compare."
	case a.NetTokens >= b.NetTokens:
		return DecisionAlwaysOn, head + DecisionAlwaysOn + fmt.Sprintf(": always-on nets %d tokens, switching %d.", a.NetTokens, b.NetTokens)
	case a.NetTokens > 0 && float64(c.NetTokens-b.NetTokens) > richerFactor*float64(a.NetTokens):
		return DecisionRicher, head + DecisionRicher + fmt.Sprintf(": hindsight (an upper bound) nets %d tokens more than switching, over twice always-on's %d.",
			c.NetTokens-b.NetTokens, a.NetTokens)
	case r.SwitchingKeepsSavingPct != nil && *r.SwitchingKeepsSavingPct >= 100*keepShare &&
		r.SwitchingAvoidsOverheadPct != nil && *r.SwitchingAvoidsOverheadPct > 100*avoidShare:
		return DecisionSimple, head + DecisionSimple + fmt.Sprintf(": switching keeps %s of always-on's saving and avoids %s of its overhead.",
			f(r.SwitchingKeepsSavingPct), f(r.SwitchingAvoidsOverheadPct))
	}
	return DecisionNone, head + DecisionNone + fmt.Sprintf(": switching nets more than always-on but keeps %s of its saving and avoids %s of its overhead, "+
		"short of the 90%% and most-of-the-overhead bar. Look at the rules' counts.", f(r.SwitchingKeepsSavingPct), f(r.SwitchingAvoidsOverheadPct))
}

func policyLimits() []string {
	return []string{
		"Replay cannot show behaviour change: the later turns are the ones the agent took with every item off. So only T1 items (lossless or recoverable) are compared; T2 and T3 items change what the model does and need live sessions.",
		"A policy's total adds items replayed one at a time. Where two act on the same output (the preview, the trimmer, dedup) it is counted more than once, so totals are upper bounds; every policy shares that bias.",
		"Tokens are cache writes and reads over the rest of each session, added as tokens. A use counts toward the task it happened in, although the tokens it keeps out are carried into later tasks of the session.",
		"Switching reads each repo's earlier sessions in the order they started. A session with no working directory in its log is treated as a repo's first and has every item on.",
		"Hindsight turns an item on in a session only when it saved net tokens there. It is an upper bound, not a policy that could ship.",
		"Trove's MCP tool definitions, which four hooks rely on, are charged once per session in which any of those hooks is on. Hindsight keeps those hooks only where together they save more than the definitions cost.",
		"Guards are on in every policy: they change no request, so the replay sees only their cost.",
		"Tasks are the session record's: a task ends at a passing allowlisted test run or a git commit; the rest of a session is an open task, reported apart.",
	}
}

// Policy rules: policy_rules.toml.

//go:embed policy_rules.toml
var policyRulesTOML []byte

var policyRules = mustPolicyRules(policyRulesTOML)

// Signals a switching rule can read.
const (
	signalLargePer20 = "large_results_per_20_calls"
	signalBigReads   = "big_reads"
	signalRepeat     = "repeat_reads"
	signalQuiet      = "quiet_commands"
	signalAlways     = "always"
)

type policyTable struct {
	Window     int              `toml:"window"`
	Thresholds policyThresholds `toml:"thresholds"`
	Rules      []policyRule     `toml:"rule"`
}

type policyThresholds struct {
	LargeResultBytes int `toml:"large_result_bytes"`
	BigReadBytes     int `toml:"big_read_bytes"`
}

type policyRule struct {
	Name    string   `toml:"name"`
	Items   []string `toml:"items"`
	Signal  string   `toml:"signal"`
	Over    string   `toml:"over"`
	AtLeast float64  `toml:"at_least"`
}

// on decides the rule's items from the repo's earlier sessions (at least one).
func (r policyRule) on(past []sessionSignals) bool {
	if r.Signal == signalAlways {
		return true
	}
	var x float64
	for _, s := range past {
		x += s.value(r.Signal)
	}
	if r.Over == "mean" {
		x /= float64(len(past))
	}
	return x >= r.AtLeast
}

func mustPolicyRules(b []byte) policyTable {
	t, err := parsePolicyRules(b)
	if err != nil {
		panic(err) // the embedded file is checked by TestPolicyRulesCoverEveryItem
	}
	return t
}

// parsePolicyRules reads and checks a rules table: known signals, and every item in exactly one rule.
func parsePolicyRules(b []byte) (policyTable, error) {
	var t policyTable
	dec := toml.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&t); err != nil {
		return t, fmt.Errorf("policy rules: %w", err)
	}
	if t.Window < 1 {
		return t, fmt.Errorf("policy rules: window must be at least 1")
	}
	if t.Thresholds.LargeResultBytes < 1 || t.Thresholds.BigReadBytes < 1 {
		return t, fmt.Errorf("policy rules: both thresholds must be set")
	}
	known := map[string]bool{}
	for _, it := range policyItems() {
		known[it] = true
	}
	seen := map[string]string{}
	for _, r := range t.Rules {
		switch r.Signal {
		case signalAlways:
		case signalLargePer20, signalBigReads, signalRepeat, signalQuiet:
			if r.Over != "mean" && r.Over != "sum" {
				return t, fmt.Errorf("policy rules: rule %q: over must be \"mean\" or \"sum\"", r.Name)
			}
		default:
			return t, fmt.Errorf("policy rules: rule %q: unknown signal %q", r.Name, r.Signal)
		}
		for _, it := range r.Items {
			if !known[it] {
				return t, fmt.Errorf("policy rules: rule %q: unknown item %q", r.Name, it)
			}
			if prev, dup := seen[it]; dup {
				return t, fmt.Errorf("policy rules: %q is in rules %q and %q", it, prev, r.Name)
			}
			seen[it] = r.Name
		}
	}
	for _, it := range policyItems() {
		if seen[it] == "" {
			return t, fmt.Errorf("policy rules: no rule decides %q", it)
		}
	}
	return t, nil
}

// sessionSignals are what the switching rules read from a finished session: counts only.
type sessionSignals struct {
	calls, largeResults, bigReads, repeatReads, quietCommands int
}

func (s sessionSignals) value(signal string) float64 {
	switch signal {
	case signalLargePer20:
		if s.calls == 0 {
			return 0
		}
		return 20 * float64(s.largeResults) / float64(s.calls)
	case signalBigReads:
		return float64(s.bigReads)
	case signalRepeat:
		return float64(s.repeatReads)
	case signalQuiet:
		return float64(s.quietCommands)
	}
	return 0
}

// readSignals counts a session's signals from its tool calls. The text is looked at in memory; only counts and
// hashes compared in memory are kept.
func readSignals(calls []hooks.ReplayCall, th policyThresholds) sessionSignals {
	var s sessionSignals
	reads := map[string]bool{}
	for _, c := range calls {
		s.calls++
		if len(c.Output) > th.LargeResultBytes {
			s.largeResults++
		}
		switch c.Tool {
		case "Read":
			if c.IsError {
				continue
			}
			if len(c.Output) > th.BigReadBytes {
				s.bigReads++
			}
			k := shortHash(string(c.Input) + "\x00" + c.Output)
			if reads[k] {
				s.repeatReads++
			}
			reads[k] = true
		case "Bash":
			var in struct {
				Command string `json:"command"`
			}
			if json.Unmarshal(c.Input, &in) == nil {
				if _, _, ok := optimize.QuietRewrite(in.Command); ok {
					s.quietCommands++
				}
			}
		}
	}
	return s
}

// runSalt is the salt one run hashes working directories under: random, in memory, never output.
func runSalt() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
