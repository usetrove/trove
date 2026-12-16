// Package report turns the measurement layer's numbers into what users read:
// the report, budget pacing, receipts, the status line and the share card.
//
// It computes nothing of its own that the measurement layer already computes.
// Every figure is a measure.Figure carrying its "measured" or "estimated" label,
// and the text and JSON outputs are rendered from the same Report value.
package report

import (
	"github.com/usetrove/trove/internal/store"
	"time"

	"github.com/usetrove/trove/internal/autopilot"
	"github.com/usetrove/trove/internal/experiment"
	"github.com/usetrove/trove/internal/measure"
	"github.com/usetrove/trove/internal/optimize/suggest"
)

// Report states.
const (
	StateEmpty = "empty" // nothing has ever been recorded
	StateQuiet = "quiet" // data exists, but none in this period
	StateSmall = "small" // fewer than SmallSample requests: numbers are rough
	StateOK    = "ok"
)

// SmallSample is the request count below which a report says its numbers are rough.
const SmallSample = 20

// Report is everything `trove report` shows.
type Report struct {
	Period          PeriodInfo       `json:"period"`
	State           string           `json:"state"`
	Requests        int              `json:"requests"`
	Headline        Headline         `json:"headline"`
	Budget          *Pacing          `json:"budget,omitempty"`
	Spend           Spend            `json:"spend"`
	Leaks           []Leak           `json:"leaks"`
	Optimizers      Optimizers       `json:"optimizers"`
	Recommendations []Recommendation `json:"recommendations"`
	// Fixes are the config fixes from `trove fix` that are still in place, with
	// what the data shows about each. Empty when none was applied.
	Fixes []measure.FixEffect `json:"fixes,omitempty"`
	// SettingsProfiles are the settings profiles from `trove settings` that are
	// still in place, with what the data shows about each (see docs/settings.md).
	SettingsProfiles []measure.SettingsEffect `json:"settings_profiles,omitempty"`
	// Tasks are the scout and cascade features from `trove tasks` that are still
	// in place, with what the data shows about each (see docs/tasks.md).
	Tasks []measure.TasksEffect `json:"tasks,omitempty"`
	// Agents is per agent type for the scout, routine agents and Explore override (observational before/after).
	Agents []measure.AgentEffect `json:"agents,omitempty"`
	// Notes are plain-English caveats and next steps (for example the empty state).
	Notes []string `json:"notes,omitempty"`
	// History is the part of the figures that came from agents' local session
	// logs. Nil when there is none.
	History *History `json:"history,omitempty"`
	// Rebuilds and OutputMix are the rebuild and output ledgers over Claude Code history (see
	// docs/analyze.md, "History ledgers"). Nil when there is nothing to show.
	Rebuilds  *Rebuilds  `json:"cache_rebuilds,omitempty"`
	OutputMix *OutputMix `json:"output_mix,omitempty"`
	// Regressions is the regression watch (docs/regress.md). Nil when nothing was checked.
	Regressions *Regressions `json:"regression_watch,omitempty"`
	// PlanLimits is the per-user estimate of how tokens move Claude Code's plan-usage meters (see
	// docs/limit-fit.md). Nil when the meter has never been seen.
	PlanLimits *PlanLimits `json:"plan_limits,omitempty"`
	// ColdResume is what the cold-resume guard (hook_cold_resume) did and what followed. Nil when it did nothing in
	// the period.
	ColdResume *measure.ColdResume `json:"cold_resume,omitempty"`
	// ModelSwitch and ColdCompact are the same for the model-switch and cold-compact guards. Nil when the guard did
	// nothing in the period.
	ModelSwitch *measure.ColdResume `json:"model_switch,omitempty"`
	ColdCompact *measure.ColdResume `json:"cold_compact,omitempty"`
	// Checkpoint is what the session checkpoint (hook_session_checkpoint) saved and restored, and its comparison of
	// the 20 tool calls after /compact or /clear with and without the restore. Nil when it recorded nothing.
	Checkpoint *measure.CheckpointWindows `json:"session_checkpoint,omitempty"`
	// Opusplan is the plan-mode finding for users whose model setting is opusplan. Nil otherwise, or with no
	// Opus<->Sonnet switch in the period.
	Opusplan *Opusplan `json:"opusplan,omitempty"`
	// Headless is the share of the last week's Claude Code use made by print-mode and SDK runs. Nil when there were
	// none.
	Headless *Headless `json:"headless,omitempty"`
	// Tools is how the Trove MCP tools are doing. Nil when the server is not
	// registered and no agent has used them.
	Tools *Tools `json:"trove_tools,omitempty"`
	// Hooks is what the agent hooks did in this period (blocked and advised
	// calls, re-reads that followed a block). Empty when no hook has recorded
	// anything.
	Hooks []measure.HookStats `json:"hooks,omitempty"`
	// HookValues is what each hook's uses were worth on finished sessions in this period, net of the times the
	// agent undid them, and the MCP tool definitions' cost against them (estimated). Nil when no hook acted or
	// there are no prices.
	HookValues *measure.UseValues `json:"hook_values,omitempty"`
	// HooksBeforeAfter compares the user's sessions before and after the optimize policy armed the hooks. Not a
	// controlled test, and it says so. Nil unless the hooks are armed.
	HooksBeforeAfter *measure.BeforeAfter `json:"hooks_before_after,omitempty"`
	// Adapters is what Trove's plugins for other harnesses (OpenCode) did and what
	// the harness reported, by harness and login type. Nil when none ran.
	Adapters *Adapters `json:"adapters,omitempty"`
	// Autopilot is what Autopilot did in the last week. Nil unless the user agreed to it.
	// It states no saving figure, so nothing in it needs a measured or estimated label.
	Autopilot *autopilot.Summary `json:"autopilot,omitempty"`
	// OptimizePolicy is what the optimize policy turned on, measured and rolled back. Nil unless the user agreed to it.
	OptimizePolicy *autopilot.PolicyView `json:"optimize_policy,omitempty"`
	// Upstreams is capacity and cost per OpenAI-compatible server (self-hosted or
	// open-weight). Empty when no such traffic was recorded.
	Upstreams []measure.UpstreamRow `json:"upstreams,omitempty"`
	// ExternalTools are installed third-party tools, each with the tool's own
	// claim next to what Trove measured. Empty when none is installed.
	ExternalTools []ExternalTool `json:"external_tools,omitempty"`
	// Experiments are the session-level A/B results ("measured"), kept apart from
	// the shadow estimates in Optimizers ("estimated"). Empty when no optimizer
	// has been in an experiment.
	Experiments []experiment.Result `json:"experiments,omitempty"`
}

// Tools reports on the Trove MCP server: what its definitions cost, whether
// agents use the tools, and whether trimming is too aggressive.
type Tools struct {
	Registered bool `json:"registered"`
	// SchemaTokens is what the tool definitions add to every request. Estimated.
	SchemaTokens *measure.Figure `json:"schema_tokens,omitempty"`
	// Adoption holds use versus built-in tools (estimated, from session logs) and
	// the fetch-back rate (measured, from gateway requests).
	Adoption measure.Adoption `json:"adoption"`
}

// PeriodInfo describes the span covered.
type PeriodInfo struct {
	Name  string `json:"name"`
	Label string `json:"label"`
	From  string `json:"from"` // YYYY-MM-DD, local
	To    string `json:"to"`   // YYYY-MM-DD, local, inclusive
}

// Headline is the top of the report.
type Headline struct {
	// Spend is provider-reported usage priced at list prices. Estimated: it is
	// not an invoice. Unpriced counts requests left out.
	Spend measure.Figure `json:"spend_usd"`
	// Tokens is provider-reported usage (measured).
	Tokens measure.Figure `json:"tokens"`
	// Waste is a lower bound: each request contributes only its largest finding,
	// so overlapping findings are not double counted. Estimated.
	Waste measure.Figure `json:"waste_usd"`
	// WastePercent is Waste as a share of Spend (estimated). Value is a percent.
	WastePercent measure.Figure `json:"waste_percent"`
	// Savings is what optimizers that were on saved (estimated).
	Savings measure.Figure `json:"savings_usd"`
	// SavingsShare is Savings as a percent of all usage in the period, that is of
	// spend plus API-equivalent value plus the savings themselves (what the usage
	// would have been without them). Estimated, because Savings is. Nil when there
	// are no savings.
	SavingsShare *measure.Figure `json:"savings_share_percent,omitempty"`
	// APIEquivalent is the API list-price value of usage that is not paid per
	// token (a subscription, or a plan Trove could not tell). Estimated, and not
	// a bill. Nil when there is none.
	APIEquivalent *measure.Figure `json:"api_equivalent_usd,omitempty"`
	// MeasuredNote says what, if anything, has been measured about savings.
	MeasuredNote string `json:"measured_note"`
}

// Spend splits spend by agent and by model.
type Spend struct {
	ByAgent []measure.TotalsRow `json:"by_agent"`
	ByModel []measure.TotalsRow `json:"by_model"`
	// ByKind splits gateway spend into interactive, automated and unknown sessions,
	// from what the user declared with X-Trove-Kind. Empty until at least one request
	// declares a kind, so reports without it are unchanged. Automated is shown on its
	// own because that is where included API credits (Max, Ultra, Team) may apply;
	// the label does not say whether credits were actually used.
	ByKind []measure.TotalsRow `json:"by_kind,omitempty"`
}

// Leak is one kind of waste with the way to act on it.
type Leak struct {
	Category string         `json:"category"`
	Title    string         `json:"title"`
	USD      measure.Figure `json:"usd"`
	Tokens   measure.Figure `json:"tokens"`
	// Command is what to run or add to act on it. Empty when there is no command;
	// Advice then says what to do.
	Command string `json:"command,omitempty"`
	Advice  string `json:"advice"`
	// FixedOverhead marks context re-sent on every request (tool definitions,
	// context files). It needs no proxy, works on subscriptions, and is listed first.
	FixedOverhead bool `json:"fixed_overhead,omitempty"`
}

// Optimizers is the optimizer section.
type Optimizers struct {
	Baseline   *Baseline        `json:"baseline,omitempty"`
	KillSwitch bool             `json:"kill_switch"`
	Rows       []OptimizerRow   `json:"rows"`
	Guardrails []GuardrailEvent `json:"guardrail_events"`
	// NoRegression is the one claim Trove makes about quality, or "".
	Quality string `json:"quality,omitempty"`
}

// Baseline is progress through the install baseline.
type Baseline struct {
	Active         bool    `json:"active"`
	DaysElapsed    float64 `json:"days_elapsed"`
	DaysNeeded     int     `json:"days_needed"`
	SessionsSeen   int     `json:"sessions_seen"`
	SessionsNeeded int     `json:"sessions_needed"`
}

// OptimizerRow is one optimizer.
type OptimizerRow struct {
	Name       string `json:"name"`
	Configured string `json:"configured"`
	Effective  string `json:"effective"`
	// RolledBack is the guardrail reason when Trove set the optimizer back to shadow.
	RolledBack string `json:"rolled_back,omitempty"`
	// Saved is what the optimizer saved while on in the period (estimated). Nil
	// when it did not act.
	Saved *measure.Figure `json:"saved_usd,omitempty"`
	// WouldSave is the shadow-mode estimate when the optimizer is not on.
	WouldSave *measure.Figure `json:"would_save_usd,omitempty"`
	// Measured compares prompt tokens per request of on and off sessions.
	Measured *Measured `json:"measured,omitempty"`
	// Enable is the config line that turns the optimizer on, when it is worth offering.
	Enable string `json:"enable,omitempty"`
	// SpendShare is WouldSave as a percent of gateway spend in the period (estimated). Set only for
	// in-flight dedup, whose build decision depends on it (docs/decisions/inflight-dedup.md).
	SpendShare *measure.Figure `json:"spend_share_pct,omitempty"`
	Note       string          `json:"note,omitempty"`
	// ClearEstimate is a context-editing optimizer's weighed shadow estimate (estimated), "" without one.
	ClearEstimate string `json:"clear_estimate,omitempty"`
}

// Measured is the on-versus-off comparison (label: measured).
type Measured struct {
	Label    measure.Label `json:"label"`
	Reduced  bool          `json:"reduced"`
	Verdict  string        `json:"verdict"`
	NOn      int           `json:"n_on_sessions"`
	NOff     int           `json:"n_off_sessions"`
	OnMean   float64       `json:"on_prompt_tokens_per_request"`
	OffMean  float64       `json:"off_prompt_tokens_per_request"`
	Text     string        `json:"text"`
	Percent  float64       `json:"percent_fewer,omitempty"` // only when Reduced
	Enough   bool          `json:"enough_data"`
	Optimize string        `json:"optimizer"`
}

// GuardrailEvent is a rollback Trove made.
type GuardrailEvent struct {
	When      string `json:"when"` // YYYY-MM-DD, local
	Optimizer string `json:"optimizer"`
	Rule      string `json:"rule"`
	Reason    string `json:"reason"`
	Cleared   bool   `json:"cleared"`
}

// Recommendation is a suggestion Trove never applies by itself. The first group
// of fields comes from the usage-based suggestions (internal/optimize/suggest).
// Recommendations from the local recommender (internal/recommend) fill the rest:
// what it is about, what to do, where it came from and what it rests on. Their
// Detail is the reason, Confidence is high, medium or low, and Label is
// "measured" for a figure from your own A/B results or counts, else "estimated".
type Recommendation struct {
	suggest.Suggestion
	// Source is "recommender" for suggestions from internal/recommend; empty for
	// usage-based ones.
	Source string `json:"source,omitempty"`
	// Name is the optimizer, settings profile or parameter the suggestion is about.
	Name string `json:"name,omitempty"`
	// Action is shadow, enable, avoid, use_profile or tune.
	Action string `json:"action,omitempty"`
	// Evidence is local (your own data), benchmark (a reproducible lab run) or none.
	Evidence string `json:"evidence,omitempty"`
	// SuggestedValue is the number a tuning suggestion proposes.
	SuggestedValue *float64 `json:"suggested_value,omitempty"`
	// DefaultsRelease names the bundled defaults file the rules came from.
	DefaultsRelease string `json:"defaults_release,omitempty"`
}

// Pacing is the budget view. Every dollar figure is estimated.
type Pacing struct {
	Period         string         `json:"period"` // daily, weekly or monthly
	Name           string         `json:"name"`   // today, week or month
	From           string         `json:"from"`
	To             string         `json:"to"` // last day, inclusive
	CapUSD         float64        `json:"cap_usd"`
	Spent          measure.Figure `json:"spent_usd"`
	PercentUsed    float64        `json:"percent_used"`
	PercentElapsed float64        `json:"percent_elapsed"`
	// Status is under, on_pace, ahead, early, near_cap or over.
	Status           string          `json:"status"`
	ProjectedTotal   *measure.Figure `json:"projected_total_usd,omitempty"`
	ProjectedCapDate string          `json:"projected_cap_date,omitempty"` // YYYY-MM-DD
	// CapReached is true once spending has reached the cap.
	CapReached bool `json:"cap_reached"`
	// Lever names what would change the pace most: the biggest leak in dollars.
	Lever string `json:"lever,omitempty"`
}

func day(t time.Time) string { return t.Format(time.DateOnly) }

// Adapters is the plugin-adapter section of the report (docs/opencode.md). Counts
// of decisions are measured by Trove; token figures for decisions are estimated
// from sizes; usage and cost are what the harness itself reported.
type Adapters struct {
	Decisions []store.AdapterDecisionRow `json:"decisions"`
	Usage     []store.AdapterUsageRow    `json:"usage"`
}
