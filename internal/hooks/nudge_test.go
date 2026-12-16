package hooks

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/hookcaps"
	"github.com/usetrove/trove/internal/routine"
	"github.com/usetrove/trove/internal/technique"
)

const terse = config.OptimizerHookTerseReply

func terseSnapshot(state string) Snapshot {
	return Snapshot{States: map[string]string{terse: state, config.OptimizerHookRoutineSteer: state}}
}

// sayAs sends a prompt with its own prompt_id, so a test can pick which prompts fall in the holdout.
func (r *steerRig) sayAs(id, prompt string) string {
	r.t.Helper()
	b, _ := json.Marshal(map[string]any{"session_id": r.id, "prompt_id": id, "hook_event_name": "UserPromptSubmit",
		"cwd": r.files, "permission_mode": "default", "prompt": prompt})
	out, code := r.run(EventPromptSubmit, string(b))
	if code != 0 {
		r.t.Fatalf("exit %d", code)
	}
	if out == "" {
		return ""
	}
	var v struct {
		H struct {
			Context string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		r.t.Fatalf("reply %q: %v", out, err)
	}
	return v.H.Context
}

func (r *steerRig) kindsOf(hook string) []string {
	var out []string
	for _, e := range r.events() {
		if e.Hook == hook {
			out = append(out, e.Kind)
		}
	}
	return out
}

// Label to nudge, through the real hook: a question gets the terse text on any model, a confirmation or a test run
// the steer's phrase on Opus 5.5, and a prompt to change or explore code nothing at all, not even a count.
func TestPerPromptNudgesByLabel(t *testing.T) {
	cases := []struct {
		model, prompt, text, hook string
	}{
		{opus, "what does the retry loop do?", routine.TerseText, terse},
		{sonnet, "why is the cache read so low here?", routine.TerseText, terse},
		{haiku, "explain how the holdout is drawn", routine.TerseText, terse},
		{opus, "yes", SteerText, config.OptimizerHookRoutineSteer},
		{opus, "run the tests", SteerText, config.OptimizerHookRoutineSteer},
		{sonnet, "yes", "", ""}, // the steer stays on Opus 5.5
		{opus, "can you fix the login bug?", "", ""},
		{opus, "fix the failing test in store", "", ""},
		{opus, "refactor the snapshot loader", "", ""},
		{opus, "find where the label is written", "", ""},
		{opus, "add a --json flag to trove status", "", ""},
	}
	for _, c := range cases {
		r := newSteerRig(t, terseSnapshot(stateOn), true)
		r.begin(c.model)
		if got := r.say(c.prompt); got != c.text {
			t.Errorf("%s %q: got %q, want %q", c.model, c.prompt, got, c.text)
		}
		es := r.events()
		if c.hook == "" {
			if len(es) != 0 {
				t.Errorf("%s %q: recorded %+v", c.model, c.prompt, es)
			}
			continue
		}
		want := int64(terseTokens)
		if c.hook == config.OptimizerHookRoutineSteer {
			want = steerTokens
		}
		if len(es) != 1 || es[0].Hook != c.hook || es[0].Kind != KindSteered || es[0].Tokens != want || es[0].Label != routine.PromptLabel(c.prompt) {
			t.Errorf("%s %q: events %+v", c.model, c.prompt, es)
		}
	}
}

// Shadow, and "on" before the prompt-context check has passed or after it failed, only count.
func TestTerseReplyShadowAndUncheckedOnlyRecord(t *testing.T) {
	cases := []struct {
		name, state, cap string
	}{
		{"shadow", stateShadow, hookcaps.Yes},
		{"on, live check not run", stateOn, ""},
		{"on, live check failed", stateOn, hookcaps.No},
	}
	for _, c := range cases {
		r := newSteerRig(t, terseSnapshot(c.state), false)
		if c.cap != "" {
			r.capability(c.cap)
		}
		r.begin(opus)
		if got := r.say("what does this do?"); got != "" {
			t.Errorf("%s: sent %q", c.name, got)
		}
		es := r.events()
		if len(es) != 1 || es[0].Kind != KindWouldSteer || es[0].Tokens != 0 {
			t.Errorf("%s: events %+v", c.name, es)
		}
	}
}

// The overhead the registry declares is the one the hook records, and covers the text and the wrapper.
func TestTerseReplyOverheadMatchesTheRegistry(t *testing.T) {
	tech, ok := technique.Get("C21")
	if !ok || tech.UseOverhead == nil {
		t.Fatal("C21 declares no per-use overhead")
	}
	if *tech.UseOverhead != terseTokens {
		t.Errorf("registry declares %d tokens per nudge, the hook records %d", *tech.UseOverhead, terseTokens)
	}
	if need := (len(routine.TerseText) + steerWrapperBytes) * 2; need > terseTokens*7 {
		t.Errorf("the text and wrapper (%d bytes) need more than %d tokens at 3.5 bytes per token", len(routine.TerseText)+steerWrapperBytes, terseTokens)
	}
	if n := strings.Count(routine.TerseText, ". ") + 1; n < 2 || n > 3 {
		t.Errorf("the text has %d sentences, want 2 or 3", n)
	}
}

// With the per-call holdout on, a share of the prompts a nudge would act on are held out: nothing is sent and the
// prompt is recorded as held_out, uncharged. The draw is per prompt, by its prompt_id.
func TestPerPromptNudgesUseTheHoldout(t *testing.T) {
	for _, c := range []struct {
		hook, prompt, text string
	}{
		{terse, "what does this do?", routine.TerseText},
		{config.OptimizerHookRoutineSteer, "yes", SteerText},
	} {
		snap := terseSnapshot(stateOn)
		snap.CallHoldout = 50
		r := newSteerRig(t, snap, true)
		r.begin(opus)
		var held, acted int
		for i := 0; i < 40; i++ {
			id := fmt.Sprintf("prompt-%d", i)
			got := r.sayAs(id, c.prompt)
			if HeldOut(r.key(), "p"+id, c.hook, 50) {
				held++
				if got != "" {
					t.Errorf("%s: held-out prompt %s got %q", c.hook, id, got)
				}
				continue
			}
			acted++
			if got != c.text {
				t.Errorf("%s: prompt %s got %q", c.hook, id, got)
			}
		}
		if held == 0 || acted == 0 {
			t.Fatalf("%s: %d held, %d acted: the draw did not split", c.hook, held, acted)
		}
		var nHeld, nActed int
		for _, e := range r.events() {
			if e.Hook != c.hook {
				continue
			}
			switch e.Kind {
			case KindHeldOut:
				nHeld++
				if e.Tokens != 0 {
					t.Errorf("%s: a held-out prompt was charged %d tokens", c.hook, e.Tokens)
				}
			case KindSteered:
				nActed++
			}
		}
		if nHeld != held || nActed != acted {
			t.Errorf("%s: recorded %d held and %d acted, want %d and %d", c.hook, nHeld, nActed, held, acted)
		}
	}
}

// A per-label rollback puts the nudge in shadow for that label only.
func TestPerPromptNudgesHonourALabelRollback(t *testing.T) {
	snap := terseSnapshot(stateOn)
	snap.OffLabels = map[string][]string{terse: {routine.LabelQuestion}, config.OptimizerHookRoutineSteer: {routine.LabelRunTests}}
	r := newSteerRig(t, snap, true)
	r.begin(opus)
	if got := r.say("what does this do?"); got != "" {
		t.Errorf("rolled back for questions, still sent %q", got)
	}
	if got := r.say("run the tests"); got != "" {
		t.Errorf("steer rolled back for run_tests, still sent %q", got)
	}
	if got := r.say("yes"); got != SteerText {
		t.Errorf("steer not rolled back for confirm, got %q", got)
	}
	if got := strings.Join(r.kindsOf(terse), ","); got != KindWouldSteer {
		t.Errorf("terse kinds %s", got)
	}
}

// A nudge is context after the cached prefix for the current prompt, so the user's "on" takes effect mid-session in
// a session that started in shadow (rule 5), and the switch is recorded once.
func TestPerPromptNudgesSwitchOnMidSession(t *testing.T) {
	r := newSteerRig(t, terseSnapshot(stateShadow), true)
	r.begin(opus)
	if got := r.say("what does this do?"); got != "" {
		t.Fatalf("shadow sent %q", got)
	}
	snap := terseSnapshot(stateOn)
	snap.UserOn = []string{terse}
	r.snapshot(snap)
	if got := r.say("and what about this one?"); got != routine.TerseText {
		t.Errorf("not on after the user set it on: %q", got)
	}
	r.say("why?")
	want := []string{KindWouldSteer, KindSwitchedOn, KindSteered, KindSteered}
	if got := r.kindsOf(terse); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("kinds %v, want %v", got, want)
	}
	// Autopilot's "on" alone, with no per-call holdout to measure it, waits for the next session.
	r2 := newSteerRig(t, terseSnapshot(stateShadow), true)
	r2.begin(opus)
	r2.snapshot(terseSnapshot(stateOn))
	if got := r2.say("what does this do?"); got != "" {
		t.Errorf("switched on mid-session without the user or the holdout: %q", got)
	}
}

// A trigger narrows the labels a nudge acts on; it cannot widen them.
func TestPerPromptNudgeTriggers(t *testing.T) {
	snap := terseSnapshot(stateOn)
	snap.Triggers = map[string]config.Trigger{
		config.OptimizerHookRoutineSteer: {Labels: []string{routine.LabelRunTests}},
		terse:                            {Labels: []string{routine.LabelQuestion, routine.LabelFix}},
	}
	r := newSteerRig(t, snap, true)
	r.begin(opus)
	if got := r.say("yes"); got != "" {
		t.Errorf("confirm is outside the steer's trigger, got %q", got)
	}
	if got := r.say("run the tests"); got != SteerText {
		t.Errorf("run_tests: %q", got)
	}
	if got := r.say("fix the failing test in store"); got != "" {
		t.Errorf("a trigger widened the terse nudge to fix: %q", got)
	}
	if got := r.say("what does this do?"); got != routine.TerseText {
		t.Errorf("question: %q", got)
	}
}
