package hooks

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/measure"
	"github.com/usetrove/trove/internal/optimize"
)

// ratioPin is the session pin that holds the bytes-per-token ratio the session started with, as
// "<ratio>|<samples>". Estimates only; no optimizer's behaviour depends on it.
const ratioPin = "r:bytes_per_token"

// pinRatio is the pin value for a family's learned ratio, or "" when the snapshot has no usable one.
func (s Snapshot) pinRatio(model string) string {
	r, ok := s.BytesPerToken[measure.ModelFamily(model)]
	if !ok || r.Samples <= 0 || r.BytesPerToken < 1 || r.BytesPerToken > 12 {
		return ""
	}
	return strconv.FormatFloat(r.BytesPerToken, 'g', -1, 64) + "|" + strconv.Itoa(r.Samples)
}

// pinnedRatio reads the ratio a session pinned; zeros mean the default applies.
func pinnedRatio(pins map[string]string) (float64, int) {
	ratio, samples, ok := strings.Cut(pins[ratioPin], "|")
	if !ok {
		return 0, 0
	}
	r, e1 := strconv.ParseFloat(ratio, 64)
	n, e2 := strconv.Atoi(samples)
	if e1 != nil || e2 != nil || r < 1 || r > 12 || n <= 0 {
		return 0, 0
	}
	return r, n
}

// Optimizer states, the same words config.toml uses.
const (
	stateOff    = "off"
	stateShadow = "shadow"
	stateOn     = "on"
)

// Snapshot is what a hook needs from config.toml and the guardrails, in a small
// JSON file it can read without opening the database or parsing the whole
// config. `trove hooks install`, the session-end hook and `trove hooks sync`
// rewrite it. A missing or damaged snapshot means every hook is off: doing
// nothing is always safe.
type Snapshot struct {
	V          int               `json:"v"`
	States     map[string]string `json:"states"`
	RolledBack []string          `json:"rolled_back"`
	// TroveRun is true when Trove's MCP server is registered, so trove_run exists
	// for the agent to use.
	TroveRun  bool  `json:"trove_run"`
	UpdatedAt int64 `json:"updated_at"`
	// RecoveryMaxMB and RecoveryTTLDays size the recovery store the output
	// trimmer writes to (config [recovery]); zero means the defaults.
	RecoveryMaxMB   int `json:"recovery_max_mb,omitempty"`
	RecoveryTTLDays int `json:"recovery_ttl_days,omitempty"`
	// Checkpoints is recovery.session_checkpoints: hook_session_checkpoint may keep its session notes in the
	// recovery store. False means it keeps no text and restores a one-line pointer.
	Checkpoints bool `json:"checkpoints,omitempty"`
	// RepoSalt and Tuning carry per-repo optimizer tuning (internal/tuning). A
	// session that starts in a repo pins that repo's applied values; the repo is
	// found by hashing the hook's working directory under RepoSalt, so no path is
	// stored here. Tuning is keyed by that hash.
	RepoSalt string `json:"repo_salt,omitempty"`
	// Trial lists the optimizers Autopilot has on trial. A session that starts now is assigned an arm for each
	// by a hash of its key (see trialArm): on for about half, shadow for the rest, and the choice is recorded.
	Trial  []string                   `json:"trial,omitempty"`
	Tuning map[string]optimize.Tuning `json:"tuning,omitempty"`
	// TaskTrial lists the installed scout and cascade features (internal/tasks). Like Trial, each new session is
	// assigned an arm by a hash of its key and the arm is recorded; unlike Trial it needs no Autopilot, because
	// the user installed the feature themselves and the comparison only measures it.
	TaskTrial []string `json:"task_trial,omitempty"`
	// HandoffTrial lists the enabled third-party hook tools (ext_<tool>) whose Bash hook Trove owns and hands off
	// (EventHandoff). Each new Claude Code session is assigned an arm by a hash of its key; the tool runs only in
	// the "on" arm, so its effect is measured by a randomized session A/B (plan item 9.3).
	HandoffTrial []string `json:"handoff_trial,omitempty"`
	// RuleTrial lists the rule-set trials the user started (autopilot.json entries named ext_<tool>, see
	// autopilot.StartRuleTrial). Each new Claude Code session is assigned an arm by a hash of its key; in the
	// "on" arm the hooks add the rule set's text to the session's context at every SessionStart.
	RuleTrial []string `json:"rule_trial,omitempty"`
	// BytesPerToken is the ratio learned from the user's own session logs for each model family (see
	// measure.LearnBytesPerToken), with its sample size. A session pins the one for its model when it
	// starts. A family that is missing keeps the default 3.5.
	BytesPerToken map[string]measure.BytesRatio `json:"bytes_per_token,omitempty"`
	// ColdResume is how hook_cold_resume acts while it is on (optimize.cold_resume_*). A session pins it when it
	// starts. The zero value is the defaults.
	ColdResume ColdResumeSettings `json:"cold_resume,omitempty"`
	// PreviewPassthrough is optimize.preview_passthrough: tools whose whole output always reaches the model.
	PreviewPassthrough []string `json:"preview_passthrough,omitempty"`
	// SearchMaxPerFile and SearchMaxTotal are optimize.search_max_per_file and search_max_total.
	SearchMaxPerFile int `json:"search_max_per_file,omitempty"`
	SearchMaxTotal   int `json:"search_max_total,omitempty"`
	// MCPTrimTools and MCPTrimMaxDepth are optimize.mcp_trim_tools and mcp_trim_max_depth. The list has no omitempty:
	// an empty list the user set means "trim nothing", while a snapshot without the field means the defaults.
	MCPTrimTools    []string `json:"mcp_trim_tools"`
	MCPTrimMaxDepth int      `json:"mcp_trim_max_depth,omitempty"`
	// SubagentRules are hook_subagent_model's [[subagent_model]] rules.
	SubagentRules []config.SubagentModelRule `json:"subagent_rules,omitempty"`
	// HistoryPlan is [history] plan from config.toml, the user's own statement of their login (see sessionLogin).
	HistoryPlan string `json:"history_plan,omitempty"`
	// UserOn lists the MidSessionHooks the user set to "on" in config.toml. A running session that pinned one
	// at shadow acts in "on" from its next call.
	UserOn []string `json:"user_on,omitempty"`
	// Triggers are the per-call rules ([triggers] in config.toml), checked on every tool call.
	Triggers map[string]config.Trigger `json:"triggers,omitempty"`
	// CallHoldout is the percent of calls a MidSessionHooks optimizer that is on holds out (see HeldOut);
	// experiment.call_holdout_percent, or 0 when experiments are off. A snapshot from before it holds 0: no holdout.
	CallHoldout int `json:"call_holdout,omitempty"`
	// OffLabels lists, per optimizer, the prompt labels a guardrail switched it off for (measure.LabelRollbacks).
	// Lowering takes effect at once (PRINCIPLES.md rule 5: anything may switch off at any time).
	OffLabels map[string][]string `json:"off_labels,omitempty"`
}

// ColdResumeSettings are optimize.cold_resume_action, cold_resume_min_tokens and cold_resume_min_week_pct.
type ColdResumeSettings struct {
	Action     string  `json:"action,omitempty"`
	MinTokens  int64   `json:"min_tokens,omitempty"`
	MinWeekPct float64 `json:"min_week_pct,omitempty"`
}

const snapshotVersion = 1

func snapshotPath(dir string) string { return filepath.Join(dir, "hooks", "config.json") }

// LoadSnapshot reads the snapshot. ok is false when it is missing, unreadable or
// from a newer version, in which case the zero Snapshot (everything off) is returned.
func LoadSnapshot(dir string) (Snapshot, bool) {
	b, err := os.ReadFile(snapshotPath(dir)) //nolint:gosec // path under Trove's data dir
	if err != nil {
		return Snapshot{}, false
	}
	var s Snapshot
	if json.Unmarshal(b, &s) != nil || s.V != snapshotVersion {
		return Snapshot{}, false
	}
	return s, true
}

// WriteSnapshot stores s atomically.
func WriteSnapshot(dir string, s Snapshot) error {
	s.V = snapshotVersion
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return writeFileAtomic(snapshotPath(dir), b)
}

// BuildSnapshot derives the snapshot from the config, the guardrail rollbacks
// (measure.Overrides) and whether the MCP server is registered.
func BuildSnapshot(cfg config.Config, rolledBack map[string]string, troveRun bool, now time.Time) Snapshot {
	s := Snapshot{V: snapshotVersion, States: map[string]string{}, RolledBack: []string{}, TroveRun: troveRun, UpdatedAt: now.Unix(),
		RecoveryMaxMB: cfg.Recovery.MaxMB, RecoveryTTLDays: cfg.Recovery.TTLDays, Checkpoints: cfg.Recovery.SessionCheckpoints, Trial: hookTrials(cfg),
		ColdResume: ColdResumeSettings{Action: cfg.ColdResumeAction(), MinTokens: cfg.Optimize.ColdResumeMinTokens,
			MinWeekPct: cfg.Optimize.ColdResumeMinWeekPct},
		PreviewPassthrough: cfg.Optimize.PreviewPassthrough, UserOn: userOn(cfg), Triggers: cfg.Triggers,
		SearchMaxPerFile: cfg.Optimize.SearchMaxPerFile, SearchMaxTotal: cfg.Optimize.SearchMaxTotal,
		MCPTrimTools: cfg.Optimize.MCPTrimTools, MCPTrimMaxDepth: cfg.Optimize.MCPTrimMaxDepth,
		SubagentRules: cfg.SubagentModel, HistoryPlan: cfg.History.Plan,
		CallHoldout: cfg.Experiment.CallHoldout()}
	for _, n := range OptimizerNames {
		s.States[n] = cfg.OptimizerState(n)
		if _, ok := rolledBack[n]; ok {
			s.RolledBack = append(s.RolledBack, n)
		}
	}
	return s
}

// OptimizerNames are the optimizers hooks implement.
var OptimizerNames = []string{
	config.OptimizerHookRepeatRead, config.OptimizerHookLargeOutput,
	config.OptimizerHookReadLimit, config.OptimizerHookQuietCommands,
	config.OptimizerNoiseNormalizer, config.OptimizerOutputTrimmer,
	config.OptimizerHookOutputDedup, config.OptimizerHookReadOutline, config.OptimizerHookOutputPreview,
	config.OptimizerHookCommandFilter, config.OptimizerHookDeltaReread, config.OptimizerHookSearchGroup, config.OptimizerHookMCPTrim, config.OptimizerHookColdResume, config.OptimizerHookModelSwitch, config.OptimizerHookColdCompact,
	config.OptimizerHookRoutineSteer, config.OptimizerHookTerseReply, config.OptimizerHookWriteToEdit, config.OptimizerHookEditBatch,
	config.OptimizerHookRepeatFailure, config.OptimizerHookSubagentModel,
	config.OptimizerHookSessionCheckpoint,
}

// State is the state a hook acts in right now for the named optimizer. pinned
// is the state recorded when the session started ("" if none was: the session
// began before the hooks were installed, so it stays off). A session keeps the
// state it started with, so a change in config.toml waits for the next session,
// with one exception: a MidSessionHooks optimizer pinned at shadow that the user
// set to "on" acts in "on" (PRINCIPLES.md rules 5 and 6; see raised). The kill
// switch and a guardrail rollback only ever lower it, and they take effect at once.
func (s Snapshot) State(name, pinned, dataDir string, getenv func(string) string) string {
	if off, _ := optimize.Disabled(optimize.KillFile(dataDir), getenv); off {
		return stateOff
	}
	return s.lowered(name, s.raised(name, pinned))
}

func (s Snapshot) lowered(name, cur string) string {
	if cur == stateOn {
		for _, n := range s.RolledBack {
			if n == name {
				return stateShadow
			}
		}
	}
	switch cur {
	case stateOn, stateShadow:
		return cur
	}
	return stateOff
}

// Pin is the state a session that starts now keeps: config.toml, lowered by any
// rollback.
func (s Snapshot) Pin(name string) string { return s.lowered(name, s.States[name]) }

// hookTrials is the part of cfg's trial list the hooks implement.
func hookTrials(cfg config.Config) []string {
	var out []string
	for _, n := range cfg.AutopilotTrials() {
		for _, h := range OptimizerNames {
			if h == n {
				out = append(out, n)
				break
			}
		}
	}
	return out
}
