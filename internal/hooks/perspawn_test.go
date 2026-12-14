package hooks

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/gateway/session"
	"github.com/usetrove/trove/internal/measure"
	"github.com/usetrove/trove/internal/routine"
	"github.com/usetrove/trove/internal/tasks"
)

const rwSubModel = config.OptimizerHookSubagentModel

// spawn runs pre_tool_subagent on an Agent call with a tool_use_id, as Claude Code sends it, and returns the
// per-invocation model the hook set ("" when it left the call alone).
func (r *rig) spawn(id, useID, cwd, transcript, agentType, extra string) string {
	r.t.Helper()
	enc := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	in := fmt.Sprintf(`{"session_id":%q,"hook_event_name":"PreToolUse","tool_name":"Agent","tool_use_id":%q,"cwd":%s,"transcript_path":%s,`+
		`"tool_input":{"subagent_type":%q,"prompt":"look around"%s}}`, id, useID, enc(cwd), enc(transcript), agentType, extra)
	out, code := r.run(EventSubagent, in)
	if code != 0 {
		r.t.Fatalf("exit %d", code)
	}
	if out == "" {
		return ""
	}
	var v struct {
		H struct {
			Decision string          `json:"permissionDecision"`
			Input    json.RawMessage `json:"updatedInput"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil || v.H.Decision != "" {
		r.t.Fatalf("not an input rewrite that leaves permissions alone: %q", out)
	}
	var f struct {
		Model  string `json:"model"`
		Prompt string `json:"prompt"`
	}
	if err := json.Unmarshal(v.H.Input, &f); err != nil || f.Prompt != "look around" {
		r.t.Fatalf("the other fields must be kept: %s", v.H.Input)
	}
	return f.Model
}

// prompt runs UserPromptSubmit so the session records the prompt's label, and returns that label.
func (r *rig) prompt(id, cwd string) string {
	r.t.Helper()
	if _, code := r.run(EventPromptSubmit, r.input("claude_user_prompt_submit.json", "{{SESSION}}", id, "{{CWD}}", cwd, "{{TRANSCRIPT}}", "")); code != 0 {
		r.t.Fatalf("prompt submit: exit %d", code)
	}
	return routine.PromptLabel("PROMPT-TEXT-NEVER-STORED please continue")
}

// testConsoleKey has the shape of a Claude Console key; it is not a key.
const testConsoleKey = "sk-ant-api03-FAKEKEYFORPERSPAWNTESTS0123456789abcdefgh"

// loginEnv is an environment with the given variables and a Claude Code config folder of its own, so no test reads
// this machine's settings.json.
func loginEnv(t *testing.T, vars map[string]string) func(string) string {
	t.Helper()
	all := map[string]string{"CLAUDE_CONFIG_DIR": t.TempDir()}
	for k, v := range vars {
		all[k] = v
	}
	return func(k string) string { return all[k] }
}

func spawnRig(t *testing.T, st string, rules []config.SubagentModelRule, holdout int, trial ...string) *rig {
	t.Helper()
	noClock(t)
	r := newRig(t, nil)
	r.env = loginEnv(t, map[string]string{"ANTHROPIC_API_KEY": testConsoleKey})
	r.snapshot(Snapshot{States: map[string]string{rwSubModel: st}, SubagentRules: rules, CallHoldout: holdout, TaskTrial: trial})
	return r
}

func TestPerSpawnModelFollowsTheRulesByAgentTypeAndPromptLabel(t *testing.T) {
	cwd, tr := subModelProject(t)
	label := routine.PromptLabel("PROMPT-TEXT-NEVER-STORED please continue")
	other := "explore"
	if label == other {
		other = "fix"
	}
	r := spawnRig(t, "on", []config.SubagentModelRule{
		{Agent: "Explore", Labels: []string{other}, Model: "opus"},
		{Agent: "Explore", Labels: []string{label}, Model: "haiku"},
		{Agent: "general-purpose", Model: config.SubagentModelMain},
	}, 0)
	r.startAs("ps1")
	r.prompt("ps1", cwd)
	if got := r.spawn("ps1", "toolu_1", cwd, tr, "Explore", ""); got != "haiku" {
		t.Fatalf("Explore under a %q prompt: %q", label, got)
	}
	r.now = r.now.Add(10 * 60e9) // past the 5-minute stickiness
	if got := r.spawn("ps1", "toolu_2", cwd, tr, "general-purpose", ""); got != "sonnet" {
		t.Fatalf(`"main" must be the main conversation's alias (the transcript ran on Sonnet): %q`, got)
	}
	for name, c := range map[string]struct{ typ, extra string }{
		"a fork":                {"fork", ""},
		"a teammate":            {"general-purpose", `,"name":"alice"`},
		"a call that names one": {"Explore", `,"model":"sonnet"`},
		"no rule for the type":  {"code-reviewer", ""},
		"the user's own model":  {"mine", ""},
	} {
		if got := r.spawn("ps1", "toolu_x", cwd, tr, c.typ, c.extra); got != "" {
			t.Errorf("%s: must be left alone, got %q", name, got)
		}
	}
	if got := strings.Join(spawnKinds(r), ","); strings.Count(got, KindRewritten) != 2 {
		t.Fatalf("events = %s", got)
	}
}

func TestPerSpawnModelShadowOffAndForce(t *testing.T) {
	cwd, tr := subModelProject(t)
	rules := []config.SubagentModelRule{{Agent: "*", Model: "haiku"}}

	r := spawnRig(t, "shadow", rules, 0)
	r.startAs("sh1")
	if got := r.spawn("sh1", "toolu_1", cwd, tr, "Explore", ""); got != "" {
		t.Fatalf("shadow must not rewrite: %q", got)
	}
	if got := strings.Join(spawnKinds(r), ","); got != KindWouldRewrite {
		t.Fatalf("events = %s", got)
	}

	r = spawnRig(t, "on", rules, 0)
	r.startAs("f1")
	r.env = loginEnv(t, map[string]string{"ANTHROPIC_API_KEY": testConsoleKey, "CLAUDE_CODE_SUBAGENT_MODEL_FORCE": "1"})
	if got := r.spawn("f1", "toolu_1", cwd, tr, "Explore", ""); got != "" || len(spawnKinds(r)) != 0 {
		t.Fatalf("Claude Code ignores the per-invocation model under FORCE: %q", got)
	}

	r = spawnRig(t, "on", nil, 0)
	r.startAs("n1")
	if got := r.spawn("n1", "toolu_1", cwd, tr, "Explore", ""); got != "" {
		t.Fatalf("no rules: %q", got)
	}

	r = newRig(t, nil)
	r.startAs("o1") // pinned off
	r.snapshot(Snapshot{States: map[string]string{rwSubModel: "on"}, SubagentRules: rules})
	if got := r.spawn("o1", "toolu_1", cwd, tr, "Explore", ""); got != "" {
		t.Fatalf("a session pinned off must stay off: %q", got)
	}
}

// The per-call holdout replaces the session trial: a held-out spawn runs as it would have and is recorded held_out.
func TestPerSpawnModelHoldoutIsRecorded(t *testing.T) {
	cwd, tr := subModelProject(t)
	r := spawnRig(t, "on", []config.SubagentModelRule{{Agent: "Explore", Model: "haiku"}}, 50)
	key := r.startAs("ho1")
	var held, acted string
	for i := 0; held == "" || acted == ""; i++ {
		id := fmt.Sprintf("toolu_%03d", i)
		if HeldOut(key, id, rwSubModel, 50) {
			held = id
		} else if acted == "" {
			acted = id
		}
	}
	if got := r.spawn("ho1", held, cwd, tr, "Explore", ""); got != "" {
		t.Fatalf("a held-out spawn must run as it would have: %q", got)
	}
	r.now = r.now.Add(10 * 60e9)
	if got := r.spawn("ho1", acted, cwd, tr, "Explore", ""); got != "haiku" {
		t.Fatalf("an acted spawn: %q", got)
	}
	if got := strings.Join(spawnKinds(r), ","); got != KindHeldOut+","+KindRewritten {
		t.Fatalf("events = %s", got)
	}
}

// The existing session trials keep working and own the spawns they measure: the off arm still gets the main model
// back, the on arm and the trial's own types are left to the trial, and the per-spawn hook acts on everything else.
func TestPerSpawnModelLeavesTrialSpawnsToTheTrial(t *testing.T) {
	cwd, tr := subModelProject(t)
	if err := os.WriteFile(filepath.Join(cwd, ".claude", "agents", "trove-explore.md"),
		[]byte("---\nname: Explore\nmodel: haiku\n---\n"+tasks.Managed+"\nbody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rules := []config.SubagentModelRule{{Agent: "*", Model: "opus"}}
	r := spawnRig(t, "on", rules, 0, tasks.FeatureSubagentModel, tasks.FeatureExplore)
	var offID, onID string
	for i := 0; offID == "" || onID == ""; i++ {
		id := fmt.Sprintf("tr%d", i)
		k := session.ClaudeCodeKey(id)
		a, b := measure.Arm(k, tasks.FeatureSubagentModel), measure.Arm(k, tasks.FeatureExplore)
		switch {
		case a == config.StateOff && b == config.StateOff && offID == "":
			offID = id
		case a == config.StateOn && b == config.StateOn && onID == "":
			onID = id
		}
	}
	r.startAs(offID)
	r.startAs(onID)
	if got := r.spawn(offID, "toolu_1", cwd, tr, "lister", ""); got != "sonnet" {
		t.Fatalf("the task_subagent_model off arm must still restore the main model: %q", got)
	}
	if got := r.spawn(offID, "toolu_2", cwd, tr, "Explore", ""); got != "sonnet" {
		t.Fatalf("the task_explore off arm must still restore the main model: %q", got)
	}
	for _, typ := range []string{"lister", "Explore"} {
		if got := r.spawn(onID, "toolu_3", cwd, tr, typ, ""); got != "" {
			t.Errorf("%s in a trial's on arm belongs to the trial: %q", typ, got)
		}
	}
	if got := r.spawn(onID, "toolu_4", cwd, tr, "general-purpose", ""); got != "opus" {
		t.Fatalf("a spawn no trial measures gets the rule's model: %q", got)
	}
}

// spawnKinds are the decision kinds recorded, without the subagent_spawn record every Agent call gets.
func spawnKinds(r *rig) []string {
	var out []string
	for _, k := range kinds(r.events()) {
		if k != KindSubagentSpawn {
			out = append(out, k)
		}
	}
	return out
}

// T3 as amended on 2026-12-13 (PRINCIPLES.md, technique tiers): a subagent's model set from a rule the user wrote is
// the one exception allowed on subscription and OAuth traffic, so the hook acts on every login. The login is still
// pinned at the start, from non-credential signals, so a report can judge the session on API cost or plan limit.
func TestPerSpawnModelOnAnyLoginPinsTheLogin(t *testing.T) {
	cwd, tr := subModelProject(t)
	rules := []config.SubagentModelRule{{Agent: "*", Model: "haiku"}}
	cases := []struct {
		name     string
		vars     map[string]string
		settings string
		plan     string
		login    string
	}{
		{"a Console API key", map[string]string{"ANTHROPIC_API_KEY": testConsoleKey}, "", "", loginAPIKey},
		{"an apiKeyHelper", nil, `{"apiKeyHelper":"/bin/key"}`, "", loginAPIKey},
		{"the user says api_key in config", nil, "", "api_key", loginAPIKey},
		{"nothing says API key: a subscription login, or not known", nil, "", "", loginOther},
		{"a claude.ai login is forced", nil, `{"forceLoginMethod":"claudeai"}`, "", loginOther},
		{"an OAuth token", map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "x"}, "", "", loginOther},
		{"an OAuth token beside a key", map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "x", "ANTHROPIC_API_KEY": testConsoleKey}, "", "", loginOther},
		{"a bearer token only", map[string]string{"ANTHROPIC_AUTH_TOKEN": "x"}, "", "", loginOther},
		{"a key that is not a Console key", map[string]string{"ANTHROPIC_API_KEY": "sk-ant-oat01-notconsole"}, "", "", loginOther},
		{"the user says subscription in config", map[string]string{"ANTHROPIC_API_KEY": testConsoleKey}, "", "subscription", loginOther},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := spawnRig(t, "on", rules, 0)
			r.snapshot(Snapshot{States: map[string]string{rwSubModel: "on"}, SubagentRules: rules, HistoryPlan: c.plan})
			r.env = loginEnv(t, c.vars)
			if c.settings != "" {
				if err := os.WriteFile(filepath.Join(r.env("CLAUDE_CONFIG_DIR"), "settings.json"), []byte(c.settings), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			key := r.startAs("lg1")
			if got := loadSession(r.dir, key).Pins[loginPin]; got != c.login {
				t.Fatalf("login pin %q, want %q", got, c.login)
			}
			if got := r.spawn("lg1", "toolu_1", cwd, tr, "Explore", ""); got != "haiku" {
				t.Fatalf("model %q, want haiku on every login", got)
			}
		})
	}
	// The login is pinned at the start: a key that appears mid-session changes nothing.
	r := spawnRig(t, "on", rules, 0)
	r.env = loginEnv(t, nil)
	key := r.startAs("lg2")
	r.env = loginEnv(t, map[string]string{"ANTHROPIC_API_KEY": testConsoleKey})
	r.spawn("lg2", "toolu_1", cwd, tr, "Explore", "")
	if got := loadSession(r.dir, key).Pins[loginPin]; got != loginOther {
		t.Fatalf("the login must not change mid-session: %q", got)
	}
}
