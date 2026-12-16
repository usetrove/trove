package config

import (
	"fmt"

	"github.com/usetrove/trove/internal/routine"
)

// SubagentModelRule is one per-spawn rule for hook_subagent_model ([[subagent_model]] in config.toml). The first rule
// whose agent and labels match an Agent call picks the model the subagent runs on. There is no default rule: no
// benchmark backs one yet, so the user writes them.
type SubagentModelRule struct {
	// Agent is the subagent type the rule is for (the Agent call's subagent_type, such as "Explore"), or "*" for
	// any type.
	Agent string `toml:"agent"`
	// Labels are the prompt labels (routine.Labels) of the prompt the spawn belongs to. Empty matches any prompt; a
	// rule with labels never matches in a session whose agent sends no prompt text.
	Labels []string `toml:"labels"`
	// Model is a model alias the Agent call's per-invocation model accepts (SubagentModelAliases), or "main" for the
	// main conversation's model.
	Model string `toml:"model"`
}

// SubagentModelMain is the rule model that means the main conversation's model.
const SubagentModelMain = "main"

// SubagentModelAliases are the values the Agent call's per-invocation model takes: "a model alias, not a full model
// ID or inherit" (code.claude.com/docs/en/sub-agents#choose-a-model, read 2026-12-13).
var SubagentModelAliases = []string{"haiku", "sonnet", "opus", "fable"}

// validateSubagentModel checks [[subagent_model]]: an agent, known labels and a model the Agent call accepts.
func (c Config) validateSubagentModel(add func(string, ...any)) {
	known := map[string]bool{}
	for _, l := range routine.Labels {
		known[l] = true
	}
	models := map[string]bool{SubagentModelMain: true}
	for _, m := range SubagentModelAliases {
		models[m] = true
	}
	for i, r := range c.SubagentModel {
		if r.Agent == "" {
			add("subagent_model rule %d has no agent; use a subagent type such as \"Explore\", or \"*\" for any.", i+1)
		}
		if !models[r.Model] {
			add("subagent_model rule %d has model %q; use one of %v or %q (the main conversation's model). The Agent tool takes an alias here, not a full model ID.", i+1, r.Model, SubagentModelAliases, SubagentModelMain)
		}
		for _, l := range r.Labels {
			if !known[l] {
				add("subagent_model rule %d has label %q; use one of %s.", i+1, l, fmt.Sprint(routine.Labels))
			}
		}
	}
}
