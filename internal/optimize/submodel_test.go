package optimize

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/usetrove/trove/internal/config"
)

func agentCall(fields map[string]any) ToolCall {
	in, _ := json.Marshal(fields)
	return ToolCall{Name: "Agent", Input: in}
}

// modelOf returns the per-invocation model of a rewritten Agent call, or "".
func modelOf(t *testing.T, c ToolCall) string {
	t.Helper()
	var f struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(c.Input, &f); err != nil {
		t.Fatal(err)
	}
	return f.Model
}

var spawnRules = []config.SubagentModelRule{
	{Agent: "Explore", Labels: []string{"explore", "question"}, Model: "haiku"},
	{Agent: "Explore", Labels: []string{"fix"}, Model: config.SubagentModelMain},
	{Agent: "code-reviewer", Model: "sonnet"},
	{Agent: "*", Labels: []string{"run_tests"}, Model: "haiku"},
}

func TestSubagentModelPerSpawnChoice(t *testing.T) {
	main := func() string { return "opus" }
	cases := []struct {
		name   string
		fields map[string]any
		label  string
		ctx    string
		main   func() string
		want   string // "" means the call is left alone
	}{
		{"Explore on an explore prompt", map[string]any{"subagent_type": "Explore", "prompt": "find it"}, "explore", "", main, "haiku"},
		{"Explore on a question", map[string]any{"subagent_type": "Explore"}, "question", "", main, "haiku"},
		{"Explore on a fix gets the main model", map[string]any{"subagent_type": "Explore"}, "fix", "", main, "opus"},
		{"main model unknown: left alone", map[string]any{"subagent_type": "Explore"}, "fix", "", func() string { return "" }, ""},
		{"main model never given: left alone", map[string]any{"subagent_type": "Explore"}, "fix", "", nil, ""},
		{"Explore on a refactor: no rule", map[string]any{"subagent_type": "Explore"}, "refactor", "", main, ""},
		{"a rule without labels matches any prompt", map[string]any{"subagent_type": "code-reviewer"}, "other", "", main, "sonnet"},
		{"a rule without labels matches an unlabelled prompt", map[string]any{"subagent_type": "code-reviewer"}, "", "", main, "sonnet"},
		{"a rule with labels never matches an unlabelled prompt", map[string]any{"subagent_type": "Explore"}, "", "", main, ""},
		{"the wildcard rule", map[string]any{"subagent_type": "general-purpose"}, "run_tests", "", main, "haiku"},
		{"first match wins", map[string]any{"subagent_type": "Explore"}, "explore", "", main, "haiku"},
		{"a fork keeps its parent's model", map[string]any{"subagent_type": "fork"}, "run_tests", "", main, ""},
		{"a teammate is not a subagent", map[string]any{"subagent_type": "general-purpose", "name": "alice"}, "run_tests", "", main, ""},
		{"a call that names a model", map[string]any{"subagent_type": "Explore", "model": "sonnet"}, "explore", "", main, ""},
		{"no subagent type", map[string]any{"prompt": "x"}, "run_tests", "", main, ""},
		{"a spawn from inside a subagent", map[string]any{"subagent_type": "Explore"}, "explore", "a1", main, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := Session{Ledger: newMemLedger(), Mode: config.StateOn, Now: time.Unix(1_800_000_000, 0),
				SubagentRules: spawnRules, PromptLabel: c.label, Context: c.ctx, MainModel: c.main}
			got, rep := SubagentModel{}.TransformInput(context.Background(), agentCall(c.fields), s)
			if rep.Err != "" {
				t.Fatal(rep.Err)
			}
			if c.want == "" {
				if rep.Decision != nil || string(got.Input) != string(agentCall(c.fields).Input) {
					t.Fatalf("must be left alone: %+v %s", rep.Decision, got.Input)
				}
				return
			}
			if rep.Decision == nil || rep.Decision.Kind != KindRewritten || modelOf(t, got) != c.want {
				t.Fatalf("decision %+v, model %q, want %q", rep.Decision, modelOf(t, got), c.want)
			}
			var before, after map[string]json.RawMessage
			_ = json.Unmarshal(agentCall(c.fields).Input, &before)
			_ = json.Unmarshal(got.Input, &after)
			if len(after) != len(before)+1 {
				t.Fatalf("only model may be added: %s", got.Input)
			}
		})
	}
}

func TestSubagentModelShadowAndTaskAndNoRules(t *testing.T) {
	call := agentCall(map[string]any{"subagent_type": "Explore"})
	s := Session{Ledger: newMemLedger(), Mode: config.StateShadow, Now: time.Unix(1_800_000_000, 0), SubagentRules: spawnRules, PromptLabel: "explore"}
	got, rep := SubagentModel{}.TransformInput(context.Background(), call, s)
	if rep.Decision == nil || rep.Decision.Kind != KindWouldRewrite || string(got.Input) != string(call.Input) {
		t.Fatalf("shadow: %+v %s", rep.Decision, got.Input)
	}
	s.Mode, s.Ledger = config.StateOn, newMemLedger()
	task := ToolCall{Name: "Task", Input: call.Input} // the Agent tool's name before Claude Code v2.1.63
	if got, rep := (SubagentModel{}).TransformInput(context.Background(), task, s); rep.Decision == nil || modelOf(t, got) != "haiku" {
		t.Fatalf("Task: %+v", rep.Decision)
	}
	s.SubagentRules = nil
	if _, rep := (SubagentModel{}).TransformInput(context.Background(), call, s); rep.Decision != nil {
		t.Fatal("no rules: must do nothing")
	}
}

// Siblings within the cache lifetime keep one model, whatever the next prompt's label picks; after it, the rule
// decides again. Each subagent type sticks on its own.
func TestSubagentModelCacheStickiness(t *testing.T) {
	l := newMemLedger()
	t0 := time.Unix(1_800_000_000, 0)
	spawn := func(typ, label string, at time.Time) string {
		s := Session{Ledger: l, Mode: config.StateOn, Now: at, SubagentRules: spawnRules, PromptLabel: label, MainModel: func() string { return "opus" }}
		got, rep := SubagentModel{}.TransformInput(context.Background(), agentCall(map[string]any{"subagent_type": typ}), s)
		if rep.Decision == nil {
			return ""
		}
		return modelOf(t, got)
	}
	steps := []struct {
		typ, label string
		at         time.Duration
		want       string
	}{
		{"Explore", "explore", 0, "haiku"},
		{"Explore", "fix", 2 * time.Minute, "haiku"},        // the rule says main, but a sibling ran on haiku 2 minutes ago
		{"code-reviewer", "fix", 3 * time.Minute, "sonnet"}, // another type is not held by Explore's model
		{"Explore", "fix", 6 * time.Minute, "haiku"},        // 4 minutes after the last Explore spawn: the window runs from each spawn
		{"Explore", "fix", 13 * time.Minute, "opus"},        // more than 5 minutes after the last Explore spawn
	}
	for i, st := range steps {
		if got := spawn(st.typ, st.label, t0.Add(st.at)); got != st.want {
			t.Fatalf("step %d: %q, want %q", i+1, got, st.want)
		}
	}
	for k := range l.m {
		if len(k) > 40 || k == "Explore" {
			t.Fatalf("the ledger key must hold a hash of the type, not the type: %q", k)
		}
	}
}

func TestSubagentModelRulesValidate(t *testing.T) {
	for _, c := range []struct {
		rule config.SubagentModelRule
		ok   bool
	}{
		{config.SubagentModelRule{Agent: "Explore", Model: "haiku"}, true},
		{config.SubagentModelRule{Agent: "*", Labels: []string{"fix"}, Model: "main"}, true},
		{config.SubagentModelRule{Agent: "", Model: "haiku"}, false},
		{config.SubagentModelRule{Agent: "Explore", Model: "claude-haiku-5-5"}, false}, // the Agent call takes an alias only
		{config.SubagentModelRule{Agent: "Explore", Model: "inherit"}, false},
		{config.SubagentModelRule{Agent: "Explore", Labels: []string{"lunch"}, Model: "haiku"}, false},
	} {
		cfg := config.Default()
		cfg.SubagentModel = []config.SubagentModelRule{c.rule}
		if err := cfg.Validate(); (err == nil) != c.ok {
			t.Errorf("%+v: err=%v", c.rule, err)
		}
	}
}
