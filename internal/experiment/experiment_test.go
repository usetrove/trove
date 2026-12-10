package experiment

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/measure"
)

func TestBlockArmBalancedAndDeterministic(t *testing.T) {
	on := 0
	for seq := 0; seq < 40; seq++ {
		a := BlockArm(7, "opt", "", seq)
		if a != BlockArm(7, "opt", "", seq) {
			t.Fatal("same inputs gave different arms")
		}
		if a == ArmOn {
			on++
		}
		// Balanced at every block boundary.
		if (seq+1)%blockSize == 0 && on != (seq+1)/2 {
			t.Fatalf("after %d sessions, %d are on; want %d", seq+1, on, (seq+1)/2)
		}
	}
	// Different strata or seeds draw different orders somewhere.
	diff := false
	for seq := 0; seq < 40; seq++ {
		if BlockArm(7, "opt", "", seq) != BlockArm(8, "opt", "", seq) || BlockArm(7, "opt", "a", seq) != BlockArm(7, "opt", "b", seq) {
			diff = true
		}
	}
	if !diff {
		t.Fatal("seed and stratum have no effect on assignment")
	}
}

func TestAssignerIsStickyAndStratified(t *testing.T) {
	db := openDB(t)
	strat := func(k string) string {
		if strings.HasPrefix(k, "a") {
			return "repo:a"
		}
		return "repo:b"
	}
	as := NewAssigner(db, testCfg(), nil, strat)
	first := map[string]string{}
	for i := 0; i < 8; i++ {
		for _, p := range []string{"a", "b"} {
			k := p + string(rune('0'+i))
			first[k] = as.Arm(k, "opt")
		}
	}
	for k, v := range first {
		if as.Arm(k, "opt") != v {
			t.Fatalf("session %s changed arm after assignment", k)
		}
	}
	for _, p := range []string{"a", "b"} {
		on := 0
		for k, v := range first {
			if strings.HasPrefix(k, p) && v == ArmOn {
				on++
			}
		}
		if on != 4 {
			t.Fatalf("stratum %s has %d of 8 sessions on; want 4", p, on)
		}
	}
}

func TestNotEnoughDataShowsNoNumber(t *testing.T) {
	db := openDB(t)
	simulate(t, db, "opt", 20, profile{cost: 1, turns: 10}, profile{cost: 0.8, turns: 10}, 1)
	r, err := Analyze(context.Background(), db, "opt", testCfg(), Priors{})
	if err != nil {
		t.Fatal(err)
	}
	if r.Status != NotEnoughData || r.Cost != nil || !strings.Contains(r.Reason, measure.TextNotEnough) {
		t.Fatalf("with 10 per arm: %+v", r)
	}
}

// The acceptance case: an optimizer that shrinks tool output but makes the agent
// take extra turns. Its shadow estimate would look good; the bill says otherwise.
func TestExtraTurnsOptimizerShowsMeasuredCostIncreaseAndIsRolledBack(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	simulate(t, db, "shrinker", 80,
		profile{cost: 1.00, turns: 10, errs: 1},
		profile{cost: 1.25, turns: 16, errs: 1}, 42)

	r, err := Analyze(ctx, db, "shrinker", testCfg(), Priors{})
	if err != nil {
		t.Fatal(err)
	}
	if r.Status != CostsMore {
		t.Fatalf("status %s (%s); want costs_more", r.Status, r.Reason)
	}
	c := r.Cost
	if c.Label != measure.Measured || c.Low <= 0 || c.Value < 0.15 || c.Value > 0.35 || c.NOn < 20 || c.NOff < 20 {
		t.Fatalf("cost figure %+v", *c)
	}

	results, events, err := Step(ctx, db, testCfg(), Priors{}, t0.Add(100*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Rule != RuleExperimentCost || results[0].Status != RolledBack {
		t.Fatalf("events %+v results %+v", events, results)
	}
	if !strings.Contains(events[0].Reason, "shadow mode cannot see") {
		t.Fatalf("reason must say why shadow missed it: %s", events[0].Reason)
	}
	rolled, err := measure.Overrides(ctx, db)
	if err != nil || rolled["shrinker"] == "" {
		t.Fatalf("overrides %v err %v", rolled, err)
	}
	// The gate now lowers it to shadow for every new session.
	g := measure.NewGate(db, config.Default().Measure, func() time.Time { return t0.Add(1000 * time.Hour) })
	if got := g.State("new-session", "shrinker", config.StateOn, time.Time{}); got != config.StateShadow {
		t.Fatalf("gate state after rollback: %s", got)
	}
	// A second pass does not roll back again, and still reports it rolled back.
	_, events, err = Step(ctx, db, testCfg(), Priors{}, t0.Add(101*time.Hour))
	if err != nil || len(events) != 0 {
		t.Fatalf("second pass: %v %v", events, err)
	}
	all, err := Evaluate(ctx, db, testCfg(), Priors{})
	if err != nil || all[0].Status != RolledBack {
		t.Fatalf("evaluate after rollback: %+v %v", all, err)
	}
}

func TestRealSavingsAreMeasuredAndKept(t *testing.T) {
	db := openDB(t)
	simulate(t, db, "good", 80, profile{cost: 1.00, turns: 10, errs: 1}, profile{cost: 0.80, turns: 10, errs: 1}, 5)
	_, events, err := Step(context.Background(), db, testCfg(), Priors{}, t0.Add(100*time.Hour))
	if err != nil || len(events) != 0 {
		t.Fatalf("events %v err %v", events, err)
	}
	r, _ := Analyze(context.Background(), db, "good", testCfg(), Priors{})
	if r.Status != Saves || r.Cost.High >= 0 || r.Cost.Value > -0.1 || r.Cost.Value < -0.3 {
		t.Fatalf("%+v %+v", r, r.Cost)
	}
	if r.Suggest {
		t.Fatal("must not suggest turning on without benchmark evidence")
	}
}

func TestWorseOutcomesRollBackEvenWhenCostFalls(t *testing.T) {
	db := openDB(t)
	simulate(t, db, "risky", 120, profile{cost: 1.00, turns: 10}, profile{cost: 0.90, turns: 10, abandonOn: 0.45}, 9)
	results, events, err := Step(context.Background(), db, testCfg(), Priors{}, t0.Add(200*time.Hour))
	if err != nil || len(events) != 1 || events[0].Rule != RuleExperimentOutcome {
		t.Fatalf("events %+v err %v results %+v", events, err, results)
	}
}

func TestResultsReproduceFromStoredMetadata(t *testing.T) {
	db := openDB(t)
	simulate(t, db, "opt", 60, profile{cost: 1, turns: 10, errs: 1}, profile{cost: 0.95, turns: 10, errs: 1}, 3)
	a, _ := Analyze(context.Background(), db, "opt", testCfg(), Priors{})
	b, _ := Analyze(context.Background(), db, "opt", testCfg(), Priors{})
	if a.InputsHash != b.InputsHash || *a.Cost != *b.Cost {
		t.Fatalf("not reproducible:\n%+v\n%+v", *a.Cost, *b.Cost)
	}
	// A different seed changes assignment/bootstrap inputs, so the hash differs.
	x := testCfg()
	x.Seed++
	c, _ := Analyze(context.Background(), db, "opt", x, Priors{})
	if c.InputsHash == a.InputsHash {
		t.Fatal("inputs hash ignores the seed")
	}
	// Storing twice with identical inputs adds no duplicate rows.
	for i := 0; i < 2; i++ {
		if err := db.Experiments().Put(context.Background(), t0, a.rows()); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	_ = db.QueryRow(`SELECT COUNT(*) FROM experiment_results`).Scan(&n)
	if n != len(a.rows()) {
		t.Fatalf("%d stored rows; want %d", n, len(a.rows()))
	}
}

func TestSessionsHeldAtShadowAreExcluded(t *testing.T) {
	db := openDB(t)
	arms := simulate(t, db, "opt", 40, profile{cost: 1, turns: 10}, profile{cost: 1, turns: 10}, 1)
	// A session assigned "on" that the baseline held at shadow was never treated.
	for k, a := range arms {
		if a == ArmOn {
			if _, err := db.Exec(`UPDATE session_pins SET states = '{"opt":"shadow"}' WHERE session_key = ?`, k); err != nil {
				t.Fatal(err)
			}
			break
		}
	}
	r, _ := Analyze(context.Background(), db, "opt", testCfg(), Priors{})
	if r.Excluded != 1 || r.NOn+r.NOff != 39 {
		t.Fatalf("excluded %d, kept %d", r.Excluded, r.NOn+r.NOff)
	}
}

func TestClearedRollbackIgnoresOlderSessions(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	simulate(t, db, "shrinker", 80, profile{cost: 1, turns: 10}, profile{cost: 1.3, turns: 16}, 42)
	if _, _, err := Step(ctx, db, testCfg(), Priors{}, t0.Add(100*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := measure.ClearOverride(ctx, db, "shrinker", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	_, events, err := Step(ctx, db, testCfg(), Priors{}, time.Now())
	if err != nil || len(events) != 0 {
		t.Fatalf("old sessions re-triggered a rollback: %v %v", events, err)
	}
}

func TestPriorShrinksNoisyEstimateAndGatesPromotion(t *testing.T) {
	p := Prior{CostChange: -0.10, CostCILow: -0.14, CostCIHigh: -0.06, SuccessCILow: -0.02, Pairs: 40, Source: "bench"}
	if ok, _ := p.Supports(); !ok {
		t.Fatal("prior should clear the ship rule")
	}
	noisy := combine(0.20, -0.30, 0.70, p, false) // wide data: should land near the prior
	sharp := combine(0.20, 0.18, 0.22, p, false)  // narrow data: should stay near the data
	if noisy.Value > 0 || sharp.Value < 0.15 {
		t.Fatalf("noisy %+v sharp %+v", noisy, sharp)
	}
	for _, bad := range []Prior{
		{CostCIHigh: -0.06, SuccessCILow: -0.02, Pairs: 10},
		{CostCIHigh: -0.02, SuccessCILow: -0.02, Pairs: 40},
		{CostCIHigh: -0.06, SuccessCILow: -0.09, Pairs: 40},
	} {
		if ok, why := bad.Supports(); ok || why == "" {
			t.Fatalf("%+v should not support promotion", bad)
		}
	}
	pr, err := LoadPriors([]byte("version = 1\n[optimizers.x]\ncost_change=-0.1\ncost_ci_low=-0.14\ncost_ci_high=-0.06\npairs=40\nsource=\"trove-data:s@abc\"\nagent=\"claude_code\"\nagent_version=\"2.1.319\"\nauth=\"api_key\"\n"))
	if err != nil || pr.Optimizers["x"].Pairs != 40 {
		t.Fatalf("%+v %v", pr, err)
	}
}

func TestShippedPriorsAreSourcedAndHonest(t *testing.T) {
	// The file is empty until a real study runs; whatever is in it must pass the
	// same checks as any loaded file. DefaultPriors hides an invalid file, so
	// parse the embedded bytes directly.
	pr, err := LoadPriors(embeddedPriors)
	if err != nil {
		t.Fatalf("the shipped priors file is invalid: %v", err)
	}
	for n, p := range pr.Optimizers {
		if !IsBenchmarkSource(p.Source) {
			t.Errorf("shipped prior %q must come from a benchmark study (source %q)", n, p.Source)
		}
		if ok, why := p.Supports(); !ok {
			t.Errorf("shipped prior %q does not clear the ship rule: %s", n, why)
		}
	}
}

func TestBenchmarkSourceForms(t *testing.T) {
	for _, c := range []struct {
		src  string
		want bool
	}{
		{"trove-data:launch-3@cfc8f2404fc4", true},
		{"bench:launch-3@cfc8f2404fc4", true}, // written before the lab moved; accepted for one release
		{"  trove-data:s@abc  ", true},
		{"trove-data:", false},
		{"bench:", false},
		{"trovedata:s@abc", false},
		{"contribute:x", false},
		{"", false},
	} {
		if got := IsBenchmarkSource(c.src); got != c.want {
			t.Errorf("IsBenchmarkSource(%q) = %v, want %v", c.src, got, c.want)
		}
	}
}

func TestLoadPriorsAcceptsBothBenchmarkSourceForms(t *testing.T) {
	const body = "version = 1\n[optimizers.x]\ncost_change=-0.1\ncost_ci_low=-0.14\ncost_ci_high=-0.06\npairs=40\n" +
		"agent=\"claude_code\"\nauth=\"api_key\"\n"
	for _, c := range []struct{ name, source, version, wantErr string }{
		{"current form", "trove-data:s@abc", "2.1.319", ""},
		{"legacy form, one release", "bench:s@abc", "2.1.319", ""},
		{"current form needs the pinned agent version", "trove-data:s@abc", "", "agent version"},
		{"legacy form needs it too", "bench:s@abc", "", "agent version"},
	} {
		extra := "source=\"" + c.source + "\"\n"
		if c.version != "" {
			extra += "agent_version=\"" + c.version + "\"\n"
		}
		pr, err := LoadPriors([]byte(body + extra))
		switch {
		case c.wantErr == "" && (err != nil || pr.Optimizers["x"].Source != c.source):
			t.Errorf("%s: should load with its source kept, got %+v, %v", c.name, pr, err)
		case c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)):
			t.Errorf("%s: err = %v; want mention of %q", c.name, err, c.wantErr)
		}
	}
}

func TestLoadPriorsRejectsUnsourcedOrDishonest(t *testing.T) {
	const ok = "cost_change=-0.1\ncost_ci_low=-0.14\ncost_ci_high=-0.06\nsuccess_diff=0\nsuccess_ci_low=-0.02\npairs=40\n" +
		"agent=\"claude_code\"\nagent_version=\"2.1.319\"\nauth=\"api_key\"\n"
	good := func(extra string) []byte {
		return []byte("version = 1\n[optimizers.x]\n" + ok + extra)
	}
	if _, err := LoadPriors(good("source=\"trove-data:s@abc\"\n")); err != nil {
		t.Fatalf("a sourced prior should load: %v", err)
	}
	for _, c := range []struct{ name, toml, want string }{
		{"no source", string(good("")), "source"},
		{"blank source", string(good("source=\"  \"\n")), "source"},
		{"unknown source kind", string(good("source=\"hand-written\"\n")), "source"},
		{"estimate outside its own range", "version = 1\n[optimizers.x]\ncost_change=0.2\ncost_ci_low=-0.14\ncost_ci_high=-0.06\npairs=40\nsource=\"trove-data:s@abc\"\n", "inside"},
		{"success estimate below its own lower bound", "version = 1\n[optimizers.x]\ncost_change=-0.1\ncost_ci_low=-0.14\ncost_ci_high=-0.06\nsuccess_diff=-0.2\nsuccess_ci_low=-0.1\npairs=40\nsource=\"trove-data:s@abc\"\n", "success"},
	} {
		_, err := LoadPriors([]byte(c.toml))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v; want mention of %q", c.name, err, c.want)
		}
	}
}

func TestPriorRecordsAgentAndAuth(t *testing.T) {
	base := "version = 1\n[optimizers.x]\ncost_change=-0.1\ncost_ci_low=-0.14\ncost_ci_high=-0.06\npairs=40\nsource=\"trove-data:s@abc\"\n"
	pr, err := LoadPriors([]byte(base + "agent=\"claude_code\"\nagent_version=\"2.1.319\"\nauth=\"api_key\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if x := pr.Optimizers["x"]; x.Agent != "claude_code" || x.AgentVersion != "2.1.319" || x.Auth != AuthAPIKey {
		t.Fatalf("agent, agent_version and auth not read: %+v", x)
	}
	for _, c := range []struct{ extra, want string }{
		{"agent_version=\"2.1.319\"\nauth=\"api_key\"\n", "agent"},
		{"agent=\"claude_code\"\nauth=\"api_key\"\n", "agent version"},
		{"agent=\"claude_code\"\nagent_version=\"2.1.319\"\n", "signed in"},
		{"agent=\"claude_code\"\nagent_version=\"2.1.319\"\nauth=\"oauth\"\n", "signed in"},
	} {
		if _, err := LoadPriors([]byte(base + c.extra)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q: want an error about %q, got %v", c.extra, c.want, err)
		}
	}
}

func TestAPIKeyPriorIsWidenedForASubscriber(t *testing.T) {
	key := Prior{CostChange: -0.20, CostCILow: -0.25, CostCIHigh: -0.15, SuccessCILow: 0, Pairs: 60,
		Source: "trove-data:s@abc", Agent: "claude_code", AgentVersion: "2.1.319", Auth: AuthAPIKey}
	sub := key
	sub.Auth = AuthSubscription
	if got, want := key.sd(true), key.sd(false); got <= want {
		t.Fatalf("an api_key prior on a plan-share headline must be wider: %v vs %v", got, want)
	}
	if key.sd(false) != sub.sd(true) || sub.sd(true) != sub.sd(false) {
		t.Fatal("only an api_key prior seeding a plan-share headline is widened")
	}
	// The wider prior pulls a noisy subscriber estimate less, and leaves a wider range.
	apiUser := combine(0.10, -0.30, 0.50, key, false)
	subscriber := combine(0.10, -0.30, 0.50, key, true)
	if subscriber.Value <= apiUser.Value {
		t.Errorf("subscriber %+v should stay nearer their own data than api-key user %+v", subscriber, apiUser)
	}
	if subscriber.High-subscriber.Low <= apiUser.High-apiUser.Low {
		t.Errorf("subscriber range %+v should be wider than %+v", subscriber, apiUser)
	}
}

func TestPriorNeverHidesAMeasuredLoss(t *testing.T) {
	p := Prior{CostChange: -0.15, CostCILow: -0.20, CostCIHigh: -0.10, SuccessCILow: 0, Pairs: 60, Source: "trove-data:s@abc"}
	// The user's own range is wholly above zero: their sessions got more expensive.
	// A benchmark that says "cheaper" must not turn that into a saving.
	for _, c := range []struct{ est, lo, hi float64 }{
		{0.10, 0.02, 0.18},   // clearly worse, fairly noisy
		{0.30, 0.01, 0.59},   // clearly worse, very noisy: shrinkage would otherwise cross zero
		{0.04, 0.035, 0.045}, // clearly worse, tight
	} {
		got := combine(c.est, c.lo, c.hi, p, false)
		if got.Value != c.est || got.Low != c.lo || got.High != c.hi {
			t.Errorf("combine(%v,%v,%v) = %+v; a measured loss must be shown unchanged", c.est, c.lo, c.hi, got)
		}
	}
	// A range that includes zero still gets shrunk, so the prior still helps there.
	if got := combine(0.05, -0.30, 0.40, p, false); got.Value >= 0.05 {
		t.Errorf("an inconclusive estimate should still move toward the prior: %+v", got)
	}
}

func TestHarnessSavings(t *testing.T) {
	for _, c := range []struct{ size, trimmed, cap, want int64 }{
		{50000, 2000, 0, 48000},    // agent sends everything: full saving
		{50000, 2000, 10000, 8000}, // agent already cut it to 10k: only 8k was ever sent
		{50000, 12000, 10000, 0},   // trimmed is still over the cap: nothing saved
		{3000, 2000, 10000, 1000},  // under the cap, truncation never applied
		{1000, 5000, 0, 0},         // never negative
	} {
		if got := HarnessSavings(c.size, c.trimmed, c.cap); got != c.want {
			t.Errorf("HarnessSavings(%d,%d,%d) = %d; want %d", c.size, c.trimmed, c.cap, got, c.want)
		}
	}
}
