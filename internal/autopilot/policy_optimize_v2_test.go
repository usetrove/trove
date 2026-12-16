package autopilot

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/measure"
)

// optimize-v2 is optimize-v1 plus the hooks the net-value rule can judge, armed from the next session. Nothing else
// changes, no name is listed twice, and an armed hook is never also a trial candidate.
func TestOptimizeV2ArmsExactlyTheHooksJudgedPerUse(t *testing.T) {
	v1, v2 := PolicyOptimize(), PolicyOptimizeV2()
	// The read limit and the read outline joined on 2026-12-13, once their extra reads carried a size.
	want := []string{config.OptimizerHookOutputDedup, config.OptimizerHookOutputPreview, config.OptimizerHookReadLimit,
		config.OptimizerHookReadOutline, config.OptimizerHookRepeatRead, config.OptimizerOutputTrimmer}
	if strings.Join(v2.Armed, ",") != strings.Join(want, ",") {
		t.Errorf("armed %v, want %v", v2.Armed, want)
	}
	if strings.Join(v2.Armed, ",") != strings.Join(measure.PerUseJudged(), ",") {
		t.Error("the policy must arm exactly what the net-value rule can judge")
	}
	for _, g := range [][2][]string{{v1.Direct, v2.Direct}, {v1.Eligible, v2.Eligible}, {v1.Probation, v2.Probation}, {v1.Held, v2.Held}, {v1.ShadowOnly, v2.ShadowOnly}} {
		if strings.Join(g[0], ",") != strings.Join(g[1], ",") {
			t.Errorf("v2 changed a v1 group: %v -> %v", g[0], g[1])
		}
	}
	seen := map[string]bool{}
	for _, n := range v2.Names() {
		if seen[n] {
			t.Errorf("%s is named twice", n)
		}
		seen[n] = true
	}
	if PolicyFor(config.AutopilotPolicyOptimizeV2).Name != config.AutopilotPolicyOptimizeV2 || OfferedOptimize().Name != config.AutopilotPolicyOptimizeV2 {
		t.Error("v2 is not known, or not what setup offers")
	}
	if len(PolicyOptimize().Armed) != 0 {
		t.Error("a user who agreed to optimize-v1 must not get armed hooks without a new yes")
	}
	// With trials on, the trial list's trimmer and repeat read are armed instead; the other candidates stay trials.
	p := PolicyOf(config.AutopilotFile{Enabled: true, Policy: config.AutopilotPolicyOptimizeV2, TrialsConsentedAt: 1})
	for _, n := range p.Probation {
		if p.IsArmed(n) {
			t.Errorf("%s is both armed and a trial candidate", n)
		}
	}
	if !contains(p.Probation, "hook_quiet_commands") {
		t.Errorf("trial candidates that are not armed should remain: %v", p.Probation)
	}
}

// Agreeing to v2 turns the guards and the armed hooks on for the next session, and the rest to shadow. Agreeing to it
// after v1 arms the hooks and keeps the guards.
func TestEnableV2ArmsTheHooks(t *testing.T) {
	for _, from := range []string{"", config.AutopilotPolicyOptimize} {
		t.Run("from "+from, func(t *testing.T) {
			dir := t.TempDir()
			if from != "" {
				if _, err := Enable(dir, PolicyFor(from), optT0); err != nil {
					t.Fatal(err)
				}
			}
			f, err := Enable(dir, PolicyOptimizeV2(), optT0.Add(time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			if f.Policy != config.AutopilotPolicyOptimizeV2 || !f.IsOptimize() {
				t.Fatalf("policy %q", f.Policy)
			}
			p := PolicyOptimizeV2()
			for _, n := range p.Names() {
				want := config.AutopilotShadow
				if p.IsDirect(n) || p.IsArmed(n) {
					want = config.AutopilotOn
				}
				if e := f.Entries[n]; e.State != want {
					t.Errorf("%s: %+v, want %s", n, e, want)
				}
			}
			cfg, err := config.Load(dir, func(string) string { return "" })
			if err != nil {
				t.Fatal(err)
			}
			for _, n := range p.Armed {
				if got := cfg.OptimizerState(n); got != config.StateOn {
					t.Errorf("%s: the hooks would read %q, want on", n, got)
				}
				if !strings.Contains(f.Entries[n].Reason, "valued") {
					t.Errorf("%s: reason %q should say how it is judged", n, f.Entries[n].Reason)
				}
			}
		})
	}
}

// An armed hook follows the guards' state machine with its own words: a guardrail rollback holds it off for the
// cool-down, a missing prerequisite keeps it in shadow with the reason, and it comes back on after the cool-down.
func TestArmedHookStateMachine(t *testing.T) {
	p := PolicyOptimizeV2()
	n := config.OptimizerHookOutputPreview
	on := p.DecideFor(n, config.AutopilotEntry{}, Evidence{}, optT0).Entry
	if on.State != config.AutopilotOn || on.Reason != reasonArmedOn || on.Attempts != 1 {
		t.Fatalf("%+v", on)
	}
	back := p.DecideFor(n, on, Evidence{RolledBack: true}, optT0.Add(time.Hour)).Entry
	if back.State != config.AutopilotRolledBack {
		t.Fatalf("%+v", back)
	}
	if d := p.DecideFor(n, back, Evidence{RolledBack: true}, optT0.Add(2*time.Hour)); d.Entry.State != config.AutopilotRolledBack {
		t.Fatalf("on again before the cool-down: %+v", d.Entry)
	}
	again := p.DecideFor(n, back, Evidence{RolledBack: true}, optT0.Add(time.Duration(p.CooldownDays)*24*time.Hour+2*time.Hour))
	if again.Entry.State != config.AutopilotOn || !again.ClearRollback || !strings.Contains(again.Entry.Reason, "cool-down over") || !strings.Contains(again.Entry.Reason, "valued") {
		t.Fatalf("%+v", again)
	}
	held := p.DecideFor(n, on, Evidence{Unavailable: "needs the Trove MCP server"}, optT0.Add(time.Hour)).Entry
	if held.State != config.AutopilotShadow || !strings.Contains(held.Reason, "MCP") {
		t.Fatalf("%+v", held)
	}
	// The guards keep their own words.
	if g := p.DecideFor(config.OptimizerHookColdResume, config.AutopilotEntry{}, Evidence{}, optT0).Entry; g.Reason != reasonDirectOn {
		t.Errorf("guard reason %q", g.Reason)
	}
}

// End to end at a session boundary: when the net-value rule rolls an armed hook back, Advance records it as rolled
// back, and the other armed hooks stay on.
func TestAdvanceRollsBackAnArmedHookThatLosesMoney(t *testing.T) {
	db, dir := open(t)
	if _, err := Enable(dir, PolicyOptimizeV2(), optT0); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := measure.RecordRollback(ctx, db, measure.Event{At: optT0.Add(time.Hour), Optimizer: config.OptimizerHookOutputPreview,
		Rule: measure.RuleHookNetValue, Observed: -0.2, SampleOn: 20, Reference: measure.RefNone, Reason: "cost more than they saved"}); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(dir, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	res, err := Advance(ctx, db, dir, cfg, CurrentPolicy(dir), optT0.Add(2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if e := res.File.Entries[config.OptimizerHookOutputPreview]; e.State != config.AutopilotRolledBack {
		t.Errorf("preview: %+v, want rolled back", e)
	}
	if e := res.File.Entries[config.OptimizerHookRepeatRead]; e.State != config.AutopilotOn {
		t.Errorf("repeat read: %+v, want still on", e)
	}
}

// The before/after line is drawn when the user agreed to a policy that arms hooks; under v1, or with Autopilot off,
// there is none.
func TestArmedSince(t *testing.T) {
	at := optT0.UnixMilli()
	for _, c := range []struct {
		f    config.AutopilotFile
		want bool
	}{
		{config.AutopilotFile{Enabled: true, Policy: config.AutopilotPolicyOptimizeV2, ConsentedAt: at}, true},
		{config.AutopilotFile{Enabled: true, Policy: config.AutopilotPolicyOptimize, ConsentedAt: at}, false},
		{config.AutopilotFile{Enabled: false, Policy: config.AutopilotPolicyOptimizeV2, ConsentedAt: at}, false},
		{config.AutopilotFile{Enabled: true, Policy: config.AutopilotPolicyOptimizeV2}, false},
	} {
		got := ArmedSince(c.f)
		if c.want != !got.IsZero() || (c.want && got.UnixMilli() != at) {
			t.Errorf("%+v: %v", c.f, got)
		}
	}
}
