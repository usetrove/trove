package hooks

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/usetrove/trove/internal/config"
)

// A mid-session hook pinned at shadow comes on at its next call once the user sets it on. The output it first saw in
// shadow is collapsed when it repeats, so shadow keeps the same ledger entries as on (plan item B4).
func TestUserOnSwitchesAMidSessionHookOnAtTheNextCall(t *testing.T) {
	r := dedupRig(t, "shadow", true)
	full := listing()
	if out, _ := r.post("claude_post_bash.json", full, false); out != "" {
		t.Fatalf("shadow must not rewrite: %q", out)
	}
	r.snapshot(Snapshot{States: map[string]string{rwDedup: "on"}, UserOn: []string{rwDedup}, TroveRun: true})
	out, code := r.post("claude_post_bash.json", full, false)
	if code != 0 || out == "" {
		t.Fatalf("the repeat seen first in shadow was not collapsed after the switch: code %d out %q; log: %s", code, out, r.hookLog())
	}
	if k := strings.Join(r.kinds(), ","); k != rwDedup+":switched_on,"+rwDedup+":rewritten" {
		t.Fatalf("events = %s", k)
	}
	if v := loadSession(r.dir, r.key()).Pins[switchedPinPrefix+rwDedup]; v == "" {
		t.Error("the journal does not record when it came on")
	}
	// Recorded once per session, not on every call.
	_, _ = r.post("claude_post_bash.json", full, false)
	n := 0
	for _, k := range r.kinds() {
		if k == rwDedup+":switched_on" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d switched_on events, want 1", n)
	}
}

// An "on" that Autopilot set switches a running session mid-way only while the per-call holdout measures it (rule
// 6) and no trial of it is running; otherwise it waits for the next session.
func TestAnAutopilotOnSwitchesMidSessionOnlyWithTheHoldout(t *testing.T) {
	for _, c := range []struct {
		name     string
		holdout  int
		trial    bool
		switched bool
	}{
		{"no holdout: waits", 0, false, false},
		{"holdout on: switches", 10, false, true},
		{"on trial: waits", 10, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := dedupRig(t, "shadow", true)
			full := listing()
			_, _ = r.post("claude_post_bash.json", full, false)
			snap := Snapshot{States: map[string]string{rwDedup: "on"}, TroveRun: true, CallHoldout: c.holdout} // on, not the user's own
			if c.trial {
				snap.Trial = []string{rwDedup}
			}
			r.snapshot(snap)
			out, _ := r.post("claude_post_bash.json", full, false)
			k := strings.Join(r.kinds(), ",")
			// At 10% this call may fall in the holdout: then it is switched on but held out.
			acted := strings.Contains(k, ":rewritten") || strings.Contains(k, ":held_out")
			if got := strings.Contains(k, "switched_on") && acted; got != c.switched {
				t.Fatalf("switched = %v, want %v; out %q events %s", got, c.switched, out, k)
			}
			if !c.switched && out != "" {
				t.Fatalf("a running session was changed: %q", out)
			}
		})
	}
}

func TestRaisedOnlyLiftsAMidSessionHookFromShadow(t *testing.T) {
	s := Snapshot{UserOn: []string{rwDedup, config.OptimizerHookRepeatRead}, RolledBack: []string{config.OptimizerHookRepeatRead}}
	cases := []struct {
		name, pinned, want string
	}{
		{rwDedup, stateShadow, stateOn},
		{rwDedup, stateOff, stateOff},                              // a session that pinned off had no ledger kept for it
		{rwDedup, "", stateOff},                                    // a session from before the hooks were installed
		{rwDedup, stateOn, stateOn},                                // already on
		{config.OptimizerHookReadLimit, stateShadow, stateShadow},  // the user did not set it on
		{config.OptimizerHookRepeatRead, stateShadow, stateShadow}, // raised, then lowered by its rollback
		{config.OptimizerOutputTrimmer, stateShadow, stateShadow},  // runs in the gateway too: pinned
		{config.OptimizerHookRoutineSteer, stateShadow, stateOn},   // a per-prompt nudge: context after the cached prefix
		{config.OptimizerHookTerseReply, stateShadow, stateOn},
		{config.OptimizerHookColdResume, stateShadow, stateShadow},
	}
	s.UserOn = append(s.UserOn, config.OptimizerOutputTrimmer, config.OptimizerHookRoutineSteer, config.OptimizerHookTerseReply,
		config.OptimizerHookColdResume)
	dir := t.TempDir()
	none := func(string) string { return "" }
	for _, c := range cases {
		if got := s.State(c.name, c.pinned, dir, none); got != c.want {
			t.Errorf("State(%s, pinned %q) = %q, want %q", c.name, c.pinned, got, c.want)
		}
	}
	// The kill switch still turns everything off.
	if err := os.WriteFile(filepath.Join(dir, "optimize.off"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := s.State(rwDedup, stateShadow, dir, none); got != stateOff {
		t.Errorf("with the kill switch: %q", got)
	}
}

// Only the user's own "on" for a mid-session hook reaches UserOn; Autopilot's states and other optimizers do not.
func TestBuildSnapshotListsOnlyTheUsersOwnMidSessionOns(t *testing.T) {
	cfg := config.Default()
	cfg.Optimizers = map[string]string{
		rwDedup:                        "on",
		config.OptimizerHookRepeatRead: "shadow",
		config.OptimizerOutputTrimmer:  "on",
		config.OptimizerHookColdResume: "on",
	}
	cfg = cfg.WithAutopilotStates(map[string]string{config.OptimizerHookReadLimit: "on"})
	cfg.Triggers = map[string]config.Trigger{rwDedup: {Tools: []string{"Bash"}}}
	s := BuildSnapshot(cfg, nil, true, time.Unix(0, 0))
	if !reflect.DeepEqual(s.UserOn, []string{rwDedup}) {
		t.Errorf("UserOn = %v", s.UserOn)
	}
	if s.States[config.OptimizerHookReadLimit] != "on" {
		t.Errorf("Autopilot's state should still reach States: %v", s.States)
	}
	if !reflect.DeepEqual(s.Triggers, cfg.Triggers) {
		t.Errorf("Triggers = %v", s.Triggers)
	}
}

func TestTriggerMatches(t *testing.T) {
	cases := []struct {
		name     string
		t        config.Trigger
		tool     string
		outBytes int64
		label    string
		want     bool
	}{
		{"empty trigger", config.Trigger{}, "Bash", 10, "", true},
		{"tool listed", config.Trigger{Tools: []string{"Bash", "Grep"}}, "Grep", -1, "", true},
		{"tool not listed", config.Trigger{Tools: []string{"Bash"}}, "Read", -1, "", false},
		{"mcp covers every MCP tool", config.Trigger{Tools: []string{"mcp"}}, "mcp__browser__snapshot", -1, "", true},
		{"mcp is not a prefix match for others", config.Trigger{Tools: []string{"mcp"}}, "Bash", -1, "", false},
		{"output large enough", config.Trigger{MinOutputBytes: 100}, "Bash", 100, "", true},
		{"output too small", config.Trigger{MinOutputBytes: 100}, "Bash", 99, "", false},
		{"size unknown before the tool runs", config.Trigger{MinOutputBytes: 100}, "Bash", -1, "", true},
		{"label listed", config.Trigger{Labels: []string{"fix", "explore"}}, "Bash", -1, "explore", true},
		{"label not listed", config.Trigger{Labels: []string{"fix"}}, "Bash", -1, "question", false},
		{"no label recorded", config.Trigger{Labels: []string{"fix"}}, "Bash", -1, "", false},
		{"all conditions", config.Trigger{Tools: []string{"Bash"}, MinOutputBytes: 10, Labels: []string{"fix"}}, "Bash", 50, "fix", true},
		{"one condition fails", config.Trigger{Tools: []string{"Bash"}, MinOutputBytes: 10, Labels: []string{"fix"}}, "Bash", 5, "fix", false},
	}
	for _, c := range cases {
		if got := triggerMatches(c.t, c.tool, c.outBytes, c.label); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// A trigger is checked on every call, from the snapshot: a call it does not match leaves the optimizer off for that
// call, and one it matches is handled as before. The label is the latest prompt's, from the journal.
func TestATriggerNarrowsWhichCallsAnOptimizerActsOn(t *testing.T) {
	full := listing()
	for _, c := range []struct {
		name    string
		trigger config.Trigger
		prompt  string
		want    bool // collapsed on the repeat
	}{
		{"tool not listed", config.Trigger{Tools: []string{"Grep"}}, "", false},
		{"tool listed", config.Trigger{Tools: []string{"Bash"}}, "", true},
		{"output under the minimum", config.Trigger{MinOutputBytes: int64(len(full)) + 1}, "", false},
		{"label matches", config.Trigger{Labels: []string{"explore"}}, "find where the cache key is built", true},
		{"label does not match", config.Trigger{Labels: []string{"explore"}}, "why is this slow?", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := dedupRig(t, "on", true)
			r.snapshot(Snapshot{States: map[string]string{rwDedup: "on"}, TroveRun: true, Triggers: map[string]config.Trigger{rwDedup: c.trigger}})
			if c.prompt != "" {
				if _, code := r.run(EventPromptSubmit, promptInput(t, r, "p1", c.prompt)); code != 0 {
					t.Fatal("prompt submit failed")
				}
			}
			_, _ = r.post("claude_post_bash.json", full, false)
			out, _ := r.post("claude_post_bash.json", full, false)
			if got := out != ""; got != c.want {
				t.Fatalf("collapsed = %v, want %v; events %v", got, c.want, r.kinds())
			}
			if !c.want && len(r.kinds()) != 0 {
				t.Errorf("an unmatched call is off, so it records nothing: %v", r.kinds())
			}
		})
	}
}

// A session in the off arm of a trial is that trial's comparison: the user's "on" does not switch it mid-session.
func TestATrialsOffArmIsNotSwitchedMidSession(t *testing.T) {
	r := dedupRig(t, "shadow", true)
	sst := loadSession(r.dir, r.key())
	sst.do(op{T: "pin", N: armOffPinPrefix + rwDedup, V: stateOff})
	if err := sst.save(r.dir, r.key()); err != nil {
		t.Fatal(err)
	}
	full := listing()
	_, _ = r.post("claude_post_bash.json", full, false)
	r.snapshot(Snapshot{States: map[string]string{rwDedup: "on"}, UserOn: []string{rwDedup}, TroveRun: true})
	if out, _ := r.post("claude_post_bash.json", full, false); out != "" {
		t.Fatalf("the off arm was switched on: %q", out)
	}
	if k := strings.Join(r.kinds(), ","); strings.Contains(k, "switched_on") {
		t.Fatalf("events = %s", k)
	}
}
