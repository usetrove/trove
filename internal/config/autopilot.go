package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// AutopilotFileName is the Autopilot consent record and state, kept in the data
// directory next to contribute.json. It is written only by `trove autopilot`,
// `trove setup` (after the user agrees) and Autopilot's own session-boundary
// evaluation. See docs/autopilot.md.
const AutopilotFileName = "autopilot.json"

// AutopilotPolicy is the first policy: lossless optimizers only. A file naming a policy this version does not
// know is ignored, so an older program never applies rules it does not know.
const AutopilotPolicy = "lossless-v1"

// AutopilotPolicyV2 adds two techniques that are recoverable rather than lossless: refusing a repeat read and
// adding a quiet flag to noisy commands. Each goes through probation, a session-level A/B comparison, before it
// is kept (docs/autopilot-probation.md). `trove autopilot trials on` offered it in v0.3.0; a user who agreed to
// it keeps exactly these two until they agree to v3.
const AutopilotPolicyV2 = "lossless-v2"

// AutopilotPolicyV3 is v2 plus three more recoverable techniques, each with its own guardrail: shortening long
// test and build output, limiting reads of large files, and hinting at trove_run. It needs its own consent,
// because it widens what the user agreed to. It is what `trove autopilot trials on` offers now.
const AutopilotPolicyV3 = "lossless-v3"

// AutopilotPolicyOptimize is the "optimize" policy that `trove setup` offers (added 2026-11-24, docs/autopilot.md).
// One yes covers a named list in three groups: guards that never change a request, switched on at the next session
// boundary (the cold-resume guard in ask mode, the model-switch and cold-compact guards); techniques that start in
// shadow and are promoted only by evidence (T2 and T3 ones only after a benchmark verdict as well); and two that stay
// in shadow. It includes the settings policy's one setting. The guards' direct start is the rule 6 amendment the
// project owner approved on 2026-11-24.
const AutopilotPolicyOptimize = "optimize-v1"

// AutopilotPolicyOptimizeV2 is optimize-v1 plus four recoverable hooks armed from the next session and judged per
// use (added 2026-12-04): the output preview, the duplicate-output collapse, the output trimmer and the repeat-read
// block. Each acts only when its trigger appears, keeps the full text fetchable, and goes back to shadow when its own
// guardrails trip, the net-value rule (hook_net_value) included. It needs its own yes, because it changes what the
// model sees. The project owner approved this second rule 6 amendment on 2026-12-04.
const AutopilotPolicyOptimizeV2 = "optimize-v2"

// AutopilotSettingsPolicy is the policy for changes to the agent's own settings files, agreed to on its own with
// `trove autopilot settings on`, because it edits a file outside ~/.trove. It names exactly one setting:
// the subagent prompt cache lifetime (cache_ttl_subagents). See docs/autopilot.md, "Settings policy".
const AutopilotSettingsPolicy = "settings-v1"

// AutopilotRepoSettingsPolicy is the policy for settings Trove writes per repo, between sessions, in the repo's
// .claude/settings.local.json (plan Phase 6, the location decided by the owner on 2026-12-13). It is agreed to on
// its own with `trove autopilot repo-settings on`, because it edits files in the user's repos. It names the settings
// it may write: promptCacheTtl (API key only) and promptSuggestionEnabled with awaySummaryEnabled; and the ones it
// only judges in shadow until a benchmark verdict: effortLevel and model (T3). See docs/autopilot.md, "Repo settings
// policy". The project owner approved this policy under rule 6 on 2026-12-13.
const AutopilotRepoSettingsPolicy = "repo-settings-v1"

// AutopilotSetting is the state of one setting under the settings policy.
type AutopilotSetting struct {
	AutopilotEntry
	// FixID is the fix Autopilot applied while State is on ("" otherwise). Never a value or a path.
	FixID string `json:"fix_id,omitempty"`
	// EvalMS is when the setting was last judged.
	EvalMS int64 `json:"eval_ms,omitempty"`
	// Estimate is the last judgement, numbers and labels only.
	Estimate *AutopilotSettingEstimate `json:"estimate,omitempty"`
	// Keys are the setting names Autopilot wrote while State is on: the only keys it owns. Names, never values.
	Keys []string `json:"keys,omitempty"`
	// Would is what a setting in shadow would write ("effortLevel=medium"): fixed names and values only.
	Would string `json:"would,omitempty"`
}

// AutopilotRepo is the repo settings policy's state for one repo, found by the repo key (a salted hash of the
// folder, internal/features.RepoKey), never a path.
type AutopilotRepo struct {
	Items map[string]AutopilotSetting `json:"items,omitempty"`
	// Labels counts the prompt labels of the repo's sessions (internal/routine labels), halved when the total passes
	// a limit so old sessions fade. Counts only; kept only while the policy is agreed to.
	Labels map[string]int `json:"labels,omitempty"`
	// EvalMS is when the repo was last judged.
	EvalMS int64 `json:"eval_ms,omitempty"`
}

// HasOn reports whether Autopilot has a change in place in the repo.
func (r AutopilotRepo) HasOn() bool {
	for _, st := range r.Items {
		if st.State == AutopilotOn {
			return true
		}
	}
	return false
}

// AutopilotSettingEstimate is what the last judgement of a setting found. Every figure is an estimate.
type AutopilotSettingEstimate struct {
	Basis       string  `json:"basis"` // "api_prices" or "fit"
	Label       string  `json:"label"` // always "estimated"
	Requests    int     `json:"requests"`
	Sessions    int     `json:"sessions"`
	NetUSD      float64 `json:"net_usd"`                 // at API list prices; positive = the one-hour lifetime saves
	NetPct5h    float64 `json:"net_pct_5h,omitempty"`    // basis fit: saving in percent of the 5-hour limit
	NetPct5hLo  float64 `json:"net_pct_5h_lo,omitempty"` // and its 90% interval
	NetPct5hHi  float64 `json:"net_pct_5h_hi,omitempty"`
	WindowDays  int     `json:"window_days"`
	GapRebuilds int     `json:"gap_rebuilds,omitempty"`
	GapReads    int     `json:"gap_reads,omitempty"`
}

// KnownAutopilotPolicy reports whether this version understands the named policy.
func KnownAutopilotPolicy(name string) bool {
	return name == AutopilotPolicy || name == AutopilotPolicyV2 || name == AutopilotPolicyV3 ||
		name == AutopilotPolicyOptimize || name == AutopilotPolicyOptimizeV2
}

// hookAssignedTrials are the optimizers whose trial arms are assigned only by the hooks (a hash of the session
// key, recorded in the spool). The gateway's assigner must never also split sessions for them, or one session
// could be given two arms. output_trimmer runs in both channels but is trialled through the hooks only, so
// subscription users can trial it too.
var hookAssignedTrials = map[string]bool{
	OptimizerHookRepeatRead: true, OptimizerHookQuietCommands: true, OptimizerHookReadLimit: true,
	OptimizerHookLargeOutput: true, OptimizerOutputTrimmer: true,
}

// HookAssignsTrial reports whether the named optimizer's trial arms are assigned by the hooks, never the gateway.
// A rule-set trial is one: the hooks add the rules to a session's context at SessionStart.
func HookAssignsTrial(name string) bool { return hookAssignedTrials[name] || IsRuleTrial(name) }

// ruleTrialPrefix marks a rule-set trial in autopilot.json: the external tool's optimizer name (internal/external
// Prefix), because the comparison is about that tool.
const ruleTrialPrefix = "ext_"

// nativeRuleTrials are Trove's own T2 hook techniques that are trialled the way a rule set is: the user starts the
// trial, the hooks assign the arms, and Autopilot only reports the verdict. Their entry is the optimizer's own name.
var nativeRuleTrials = map[string]bool{OptimizerHookRoutineSteer: true}

// IsRuleTrial reports whether an autopilot.json entry is a rule-set trial (a third-party behavior-rules tool, or one
// of Trove's own T2 hook techniques in nativeRuleTrials). Such an entry is started only by the user (`trove autopilot
// trial <name>`), never by a policy, and Autopilot never turns the technique on: it only runs the comparison and
// reports the verdict.
func IsRuleTrial(name string) bool {
	return strings.HasPrefix(name, ruleTrialPrefix) || nativeRuleTrials[name]
}

// IsNativeRuleTrial reports whether name is one of Trove's own techniques trialled as a rule set is.
func IsNativeRuleTrial(name string) bool { return nativeRuleTrials[name] }

// RuleTrials returns the rule-set trials that are running, sorted, or nil when Autopilot is not active.
func (f AutopilotFile) RuleTrials() []string {
	if !f.Active() {
		return nil
	}
	var out []string
	for _, n := range f.Names() {
		if IsRuleTrial(n) && f.Entries[n].State == AutopilotProbation {
			out = append(out, n)
		}
	}
	return out
}

// Autopilot states. Only AutopilotOn raises an optimizer above shadow.
const (
	AutopilotOff        = "off"
	AutopilotShadow     = "shadow"
	AutopilotCandidate  = "candidate"
	AutopilotOn         = "on"
	AutopilotRolledBack = "rolled_back"
	// AutopilotProbation means the optimizer is on for about half of new sessions, chosen at random, and off for
	// the rest, so the two can be compared. It is on for everyone only if the comparison is clean.
	AutopilotProbation = "probation"
)

// AutopilotEntry is Autopilot's state for one optimizer. Names, states, times
// and counters only.
type AutopilotEntry struct {
	State    string `json:"state"`
	SinceMS  int64  `json:"since_ms"`
	Reason   string `json:"reason,omitempty"`   // plain English, never request content
	Attempts int    `json:"attempts,omitempty"` // times it was promoted to on
}

// AutopilotFile is the contents of autopilot.json.
type AutopilotFile struct {
	Version     int    `json:"version"`
	Enabled     bool   `json:"enabled"`
	Paused      bool   `json:"paused"`
	Policy      string `json:"policy"`
	ConsentedAt int64  `json:"consented_at_ms"`
	// TrialsConsentedAt is when the user agreed to trials (policy lossless-v2 or v3, whichever Policy says), 0 if
	// they have not. A user on v2 who later agrees to v3 gets a new time.
	TrialsConsentedAt int64                     `json:"trials_consented_ms,omitempty"`
	Entries           map[string]AutopilotEntry `json:"entries"`
	LastEvalMS        int64                     `json:"last_eval_ms,omitempty"`
	LastEvalNote      string                    `json:"last_eval_note,omitempty"`
	// History is the last AutopilotHistoryMax state changes, oldest first.
	History []AutopilotEvent `json:"history,omitempty"`
	// NotifiedMS is the time of the newest event a desktop notice was sent for.
	NotifiedMS int64 `json:"notified_ms,omitempty"`
	// Plan is the shadow planner's latest advice (see internal/autopilot/planner.go).
	Plan      []AutopilotPlanItem `json:"plan,omitempty"`
	PlannedMS int64               `json:"planned_ms,omitempty"`
	// SettingsPolicy is AutopilotSettingsPolicy once the user agreed to it with `trove autopilot settings on`,
	// "" otherwise; SettingsConsentedAt is when. Settings holds the state of each setting it names.
	SettingsPolicy      string                      `json:"settings_policy,omitempty"`
	SettingsConsentedAt int64                       `json:"settings_consented_ms,omitempty"`
	Settings            map[string]AutopilotSetting `json:"settings,omitempty"`
	// RepoSettingsPolicy is AutopilotRepoSettingsPolicy once the user agreed to it with
	// `trove autopilot repo-settings on`, "" otherwise; Repos holds each repo's state by repo key.
	RepoSettingsPolicy      string                   `json:"repo_settings_policy,omitempty"`
	RepoSettingsConsentedAt int64                    `json:"repo_settings_consented_ms,omitempty"`
	Repos                   map[string]AutopilotRepo `json:"repos,omitempty"`
	// ColdResumeAsk is true when the optimize policy runs the cold-resume guard in ask mode. It applies only while
	// the guard's state is Autopilot's: a user who sets hook_cold_resume in config.toml gets their own
	// cold_resume_action (see Config.ColdResumeAction).
	ColdResumeAsk bool `json:"cold_resume_ask,omitempty"`
}

// IsOptimize reports whether the user agreed to the optimize policy.
func (f AutopilotFile) IsOptimize() bool {
	return f.Policy == AutopilotPolicyOptimize || f.Policy == AutopilotPolicyOptimizeV2
}

// SettingsActive reports whether Autopilot may change the agent's settings: Autopilot is active and the user
// agreed to the settings policy this version knows.
func (f AutopilotFile) SettingsActive() bool {
	return f.Active() && f.SettingsPolicy == AutopilotSettingsPolicy
}

// RepoSettingsActive reports whether Autopilot may write settings in the user's repos: Autopilot is active and the
// user agreed to the repo settings policy this version knows.
func (f AutopilotFile) RepoSettingsActive() bool {
	return f.Active() && f.RepoSettingsPolicy == AutopilotRepoSettingsPolicy
}

// HasTrials reports whether the user agreed to the lossless trials (`trove autopilot trials on`): policy lossless-v2
// or v3, or the optimize policy with that second yes recorded.
func (f AutopilotFile) HasTrials() bool {
	return f.Policy == AutopilotPolicyV2 || f.Policy == AutopilotPolicyV3 || (f.IsOptimize() && f.TrialsConsentedAt > 0)
}

// Active reports whether Autopilot may influence optimizer states: the user
// consented, it is not paused, and the policy is one this version understands.
func (f AutopilotFile) Active() bool {
	return f.Enabled && !f.Paused && KnownAutopilotPolicy(f.Policy)
}

// States maps Autopilot's entries to the configured state an optimizer gets for
// new sessions. Only "on" is on; shadow, candidate and rolled_back all run in
// shadow so evidence keeps building; anything else is off.
//
// An optimizer in probation is shadow here: this map is for readers that cannot assign a random arm. A reader
// that can (the gateway, which has the assigner) uses StatesWithArms.
func (f AutopilotFile) States() map[string]string { return f.states(false) }

// StatesWithArms is States for a reader that assigns each session an A/B arm. An optimizer in probation is "on"
// there, because the assigner lowers it to shadow for the half of sessions that are the comparison. If A/B
// comparison is switched off there is no assigner, so "on" would mean on for everyone, and it stays shadow.
func (f AutopilotFile) StatesWithArms(abEnabled bool) map[string]string { return f.states(abEnabled) }

func (f AutopilotFile) states(arms bool) map[string]string {
	if !f.Active() {
		return nil
	}
	out := make(map[string]string, len(f.Entries))
	for name, e := range f.Entries {
		if IsRuleTrial(name) {
			// A rule set lives in the agent's config; its trial arms come from the hooks, never a state. The one
			// exception: the optimize policy names the routine steer, a hook technique, and runs it in shadow so its
			// counts build up. Its trial still gets its arms from the hooks.
			if f.IsOptimize() && IsNativeRuleTrial(name) && e.State != AutopilotProbation && e.State != AutopilotOn && e.State != "" && e.State != AutopilotOff {
				out[name] = StateShadow
			}
			continue
		}
		switch e.State {
		case AutopilotOn:
			out[name] = StateOn
		case AutopilotProbation:
			out[name] = StateShadow
			// Only a user who agreed to trials has any, so a stray entry under v1 is shadow. Under the optimize
			// policy only a request-level trial gets its arms here; the hooks assign the rest.
			if arms && (f.Policy == AutopilotPolicyV2 || (f.IsOptimize() && !HookAssignsTrial(name))) {
				out[name] = StateOn
			}
		case AutopilotShadow, AutopilotCandidate, AutopilotRolledBack:
			out[name] = StateShadow
		}
	}
	return out
}

// Trials returns the optimizers in probation, sorted, or nil when Autopilot is not active.
func (f AutopilotFile) Trials() []string {
	if !f.Active() || (!f.HasTrials() && !f.IsOptimize()) {
		return nil
	}
	var out []string
	for _, n := range f.Names() {
		if f.Entries[n].State == AutopilotProbation && !IsRuleTrial(n) {
			out = append(out, n)
		}
	}
	return out
}

// Names returns the optimizers in the file, sorted.
func (f AutopilotFile) Names() []string {
	n := make([]string, 0, len(f.Entries))
	for k := range f.Entries {
		n = append(n, k)
	}
	sort.Strings(n)
	return n
}

// LoadAutopilot reads autopilot.json. A missing file is the zero value (not
// enabled). A damaged file is an error and the caller treats it as "not enabled":
// every failure here lowers behavior to "nothing changes".
func LoadAutopilot(dataDir string) (AutopilotFile, error) {
	p := filepath.Join(dataDir, AutopilotFileName)
	b, err := os.ReadFile(p) //nolint:gosec // inside the user's own data directory
	if errors.Is(err, os.ErrNotExist) {
		return AutopilotFile{Version: 1, Entries: map[string]AutopilotEntry{}}, nil
	}
	if err != nil {
		return AutopilotFile{}, fmt.Errorf("cannot read %s: %v. Check its permissions, or run `trove autopilot off`.", p, err)
	}
	var f AutopilotFile
	if err := json.Unmarshal(b, &f); err != nil {
		return AutopilotFile{}, fmt.Errorf("%s is damaged (%v). Run `trove autopilot off` to remove it, then `trove setup` to start again.", p, err)
	}
	if f.Entries == nil {
		f.Entries = map[string]AutopilotEntry{}
	}
	return f, nil
}

// SaveAutopilot writes autopilot.json atomically with permissions 0600.
func SaveAutopilot(dataDir string, f AutopilotFile) error {
	f.Version = 1
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	p := filepath.Join(dataDir, AutopilotFileName)
	tmp, err := os.CreateTemp(dataDir, AutopilotFileName+".*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }()
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	_ = os.Chmod(name, 0o600)
	return os.Rename(name, p)
}

// WithAutopilot returns c with Autopilot's states applied under the user's own
// settings: an optimizer named in config.toml or a TROVE_ variable keeps the
// user's state, whatever Autopilot would choose.
func (c Config) WithAutopilot(f AutopilotFile) Config {
	c.autopilot = f.States()
	c.trials = f.Trials()
	c.coldAsk = f.Active() && f.IsOptimize() && f.ColdResumeAsk
	return c
}

// ColdResumeAction is what hook_cold_resume does when it is on. It is the user's optimize.cold_resume_action, except
// while the guard's state comes from the optimize policy, which runs it in ask mode. A user who sets hook_cold_resume
// in config.toml takes the guard over, action included.
func (c Config) ColdResumeAction() string {
	if _, mine := c.Optimizers[OptimizerHookColdResume]; !mine && c.coldAsk && c.autopilot[OptimizerHookColdResume] == StateOn {
		return ColdResumeAsk
	}
	return c.Optimize.ColdResumeAction
}

// AutopilotTrials returns the optimizers on trial that this Config may run as a trial: Autopilot has them in
// probation, the user has not set them in config.toml (their setting wins), and A/B comparison is enabled (with it
// off nothing may be assigned an arm, so nothing is on trial). Sorted.
func (c Config) AutopilotTrials() []string {
	if !c.Experiment.Enabled {
		return nil
	}
	var out []string
	for _, n := range c.trials {
		if _, mine := c.Optimizers[n]; !mine {
			out = append(out, n)
		}
	}
	return out
}

// AutopilotStates returns the states Autopilot contributes to this Config.
func (c Config) AutopilotStates() map[string]string { return c.autopilot }

// WithAutopilotStates returns c with the given Autopilot states in place of any it
// had, for a long-running process that re-reads autopilot.json as sessions start.
func (c Config) WithAutopilotStates(states map[string]string) Config {
	c.autopilot = states
	return c
}

// AutopilotHistoryMax is how many state changes autopilot.json keeps.
const AutopilotHistoryMax = 50

// AutopilotEvent is one state change. Names, states, a time and a short reason.
type AutopilotEvent struct {
	AtMS      int64  `json:"at_ms"`
	Optimizer string `json:"optimizer"`
	From      string `json:"from"`
	To        string `json:"to"`
	Reason    string `json:"reason,omitempty"`
}

// AutopilotPlanItem is one line of the shadow planner's output: what it would
// choose for an optimizer. It is advice only and changes nothing.
type AutopilotPlanItem struct {
	Optimizer string `json:"optimizer"`
	Tier      string `json:"tier"`    // lossless or recoverable
	Verdict   string `json:"verdict"` // would_turn_on, needs_your_choice, collecting, not_worth_it
	Sessions  int    `json:"shadow_sessions"`
	NetTokens int64  `json:"est_net_tokens"` // estimated
	Reason    string `json:"reason"`
	// Limit is the estimated net saving per shadow session as percent of Claude Code's plan limits
	// (internal/measure/limitfit). Display only: no Autopilot decision reads it. Nil without a fit.
	Limit *AutopilotLimitShare `json:"est_limit_pct_per_session,omitempty"`
}

// AutopilotLimitShare is a saving as percent of the 5-hour and weekly limits, each with its 90%
// interval and basis ("fit" or "api_prices"). Estimated.
type AutopilotLimitShare struct {
	FiveHour *PercentRange `json:"five_hour,omitempty"`
	Week     *PercentRange `json:"seven_day,omitempty"`
}

// PercentRange is a percentage with its interval and where it came from.
type PercentRange struct {
	Point float64 `json:"point"`
	Lo    float64 `json:"lo"`
	Hi    float64 `json:"hi"`
	Basis string  `json:"basis"`
}

// Record appends an event, keeping the newest AutopilotHistoryMax.
func (f *AutopilotFile) Record(e AutopilotEvent) {
	f.History = append(f.History, e)
	if n := len(f.History); n > AutopilotHistoryMax {
		f.History = append([]AutopilotEvent(nil), f.History[n-AutopilotHistoryMax:]...)
	}
}
