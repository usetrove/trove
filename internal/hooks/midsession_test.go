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

// An "on" that Autopilot set still waits for the next session (rule 6: a policy promotes mid-session only once the
// promotion is measured per call against a holdout).
func TestAnAutopilotOnWaitsForTheNextSession(t *testing.T) {
	r := dedupRig(t, "shadow", true)
	full := listing()
	_, _ = r.post("claude_post_bash.json", full, false)
	r.snapshot(Snapshot{States: map[string]string{rwDedup: "on"}, TroveRun: true}) // on, but not the user's own
	if out, _ := r.post("claude_post_bash.json", full, false); out != "" {
		t.Fatalf("an Autopilot state changed a running session: %q", out)
	}
	if k := strings.Join(r.kinds(), ","); strings.Contains(k, "switched_on") || strings.Contains(k, ":rewritten") {
		t.Fatalf("events = %s", k)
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
		{config.OptimizerHookRoutineSteer, stateShadow, stateShadow},
		{config.OptimizerHookColdResume, stateShadow, stateShadow},
	}
	s.UserOn = append(s.UserOn, config.OptimizerOutputTrimmer, config.OptimizerHookRoutineSteer, config.OptimizerHookColdResume)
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
		rwDedup:                          "on",
		config.OptimizerHookRepeatRead:   "shadow",
		config.OptimizerOutputTrimmer:    "on",
		config.OptimizerHookRoutineSteer: "on",
	}
	cfg = cfg.WithAutopilotStates(map[string]string{config.OptimizerHookReadLimit: "on"})
	s := BuildSnapshot(cfg, nil, true, time.Unix(0, 0))
	if !reflect.DeepEqual(s.UserOn, []string{rwDedup}) {
		t.Errorf("UserOn = %v", s.UserOn)
	}
	if s.States[config.OptimizerHookReadLimit] != "on" {
		t.Errorf("Autopilot's state should still reach States: %v", s.States)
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
