package optimize

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"time"

	"github.com/usetrove/trove/internal/config"
)

// SubagentModel is the hook_subagent_model optimizer (technique C7, T3; tool survey rows 12 and 14: subagents for
// verbose work, model choice per task). On each Agent call it picks the model the subagent runs on from the user's
// [[subagent_model]] rules: the first rule whose agent type and prompt labels match, by the label of the prompt the
// spawn belongs to. It sets the call's per-invocation model, which "takes a model alias, not a full model ID or
// inherit" and comes first in the subagent model order, before the model in the subagent's file
// (code.claude.com/docs/en/sub-agents#choose-a-model, read 2026-12-13; a PreToolUse rewrite of it was checked live on
// Claude Code 2.1.327, 2026-11-18).
//
// A subagent has its own context window and cache, so choosing its model does not touch the main conversation's
// cached prefix (PRINCIPLES.md rule 5); it changes only the current call. It leaves alone:
//   - a fork (subagent_type "fork"), which shares the parent's cache and must keep the parent's model;
//   - a teammate (a call with "name"), which is not a subagent;
//   - a call that already names a model: the agent chose it;
//   - a spawn from inside a subagent (Session.Context), whose label is the main conversation's, not its own;
//   - a spawn no rule matches, and a "main" rule when the main model is unknown.
//
// The adapter leaves out what it alone can see: a subagent whose file sets a model the user wrote, a spawn a running
// trial controls, and CLAUDE_CODE_SUBAGENT_MODEL_FORCE, under which Claude Code ignores the per-invocation model.
//
// Cache stickiness (T3): sibling subagents of one type share a cached prefix (the same system prompt and tools) only
// on the same model. A spawn within subagentStickWindow of the last spawn of its type keeps that spawn's model, so a
// burst of siblings is never split across models. The ledger holds a hash of the type, the model alias and the time.
//
// Autopilot's optimize policies name it in shadow only (owner, 2026-12-13): it is estimated and never turned on there.
type SubagentModel struct{}

// subagentStickWindow is how long a spawn's model sticks to later spawns of its type: the default prompt cache
// lifetime of five minutes. A placeholder, not set by a benchmark.
const subagentStickWindow = 5 * time.Minute

// Name implements Base.
func (SubagentModel) Name() string { return config.OptimizerHookSubagentModel }

// Tier implements Base: it changes the model a request goes to.
func (SubagentModel) Tier() Tier { return TierRouting }

// Points implements Capable.
func (SubagentModel) Points() []Point { return []Point{PointToolInput} }

// OverheadTokens implements Capable: it adds no text.
func (SubagentModel) OverheadTokens() int { return 0 }

// Support implements SupportOverrider.
func (SubagentModel) Support(a Adapter) (Support, bool) {
	switch a {
	case AdapterGateway:
		return Support{LevelImpossible, "the model has to be set on the Agent call before the subagent starts; the gateway sees only the requests that follow"}, true
	case AdapterPlugin:
		return Support{LevelImpossible, "needs the prompt's label and the subagent files, which `trove engine serve` is not given"}, true
	}
	return Support{}, false
}

// subagentKey is the ledger key of the last spawn of one subagent type in this context. The type is hashed.
func (s Session) subagentKey(agentType string) string {
	sum := sha256.Sum256([]byte("trove-subagent\x00" + agentType))
	return "sm:" + s.Context + ":" + hex.EncodeToString(sum[:8])
}

// SubagentRuleModel returns the model alias the first matching rule picks for a spawn of agentType under a prompt
// labelled label, resolving "main" with mainModel. ok is false when no rule matches or "main" is unknown.
func SubagentRuleModel(rules []config.SubagentModelRule, agentType, label string, mainModel func() string) (string, bool) {
	for _, r := range rules {
		if r.Agent != "*" && r.Agent != agentType {
			continue
		}
		if len(r.Labels) > 0 && (label == "" || !slices.Contains(r.Labels, label)) {
			continue
		}
		if r.Model != config.SubagentModelMain {
			return r.Model, true
		}
		if mainModel == nil {
			return "", false
		}
		m := mainModel()
		return m, m != ""
	}
	return "", false
}

// TransformInput implements ToolInputOptimizer.
func (SubagentModel) TransformInput(_ context.Context, call ToolCall, s Session) (ToolCall, Report) {
	if (call.Name != "Agent" && call.Name != "Task") || s.Context != "" || len(s.SubagentRules) == 0 || s.Ledger == nil {
		return call, Report{}
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(call.Input, &fields) != nil || fields == nil {
		return call, Report{}
	}
	if _, set := fields["model"]; set {
		return call, Report{}
	}
	if _, team := fields["name"]; team {
		return call, Report{}
	}
	var agentType string
	if json.Unmarshal(fields["subagent_type"], &agentType) != nil || agentType == "" || agentType == "fork" {
		return call, Report{}
	}
	model, ok := SubagentRuleModel(s.SubagentRules, agentType, s.PromptLabel, s.MainModel)
	if !ok {
		return call, Report{}
	}
	key := s.subagentKey(agentType)
	if prev, seen := s.Ledger.Get(key); seen && prev.Sum != "" && s.Now.Sub(time.Unix(prev.At, 0)) < subagentStickWindow {
		model = prev.Sum // a sibling ran within the cache lifetime: keep its model so they share a cached prefix
	}
	s.Ledger.Put(key, ReadEntry{Sum: model, Prompt: s.Ledger.Prompts(), At: s.Now.Unix()})
	if s.Ledger.Save() != nil {
		return call, Report{Err: "ledger"}
	}
	name := config.OptimizerHookSubagentModel
	if s.Mode == config.StateShadow {
		return call, Report{Name: name, Decision: &Decision{Kind: KindWouldRewrite}}
	}
	in, ok := setFields(call.Input, map[string]any{"model": model})
	if !ok {
		return call, Report{}
	}
	return ToolCall{Name: call.Name, Input: in}, Report{Name: name, Decision: &Decision{Kind: KindRewritten}}
}
