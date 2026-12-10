package measure

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/store"
)

// callCase is one session holding a single call of the preview hook, at t0 + 30s, before five requests a minute
// apart (insertReqs: model "m", a 1,000-token write and 100 output tokens each, 50,000 read).
type callCase struct {
	key     string
	kind    string // rewritten or held_out
	tokens  int    // what the call kept out, or would have
	undo    int    // tokens a fetch-back at t0 + 150s put back; 0 for none
	errors  int    // failed tool calls among the two made by the first two requests
	passMin int    // minute of the first passing test run after the call; 0 for none
}

func insertCall(t *testing.T, db *store.DB, c callCase) {
	t.Helper()
	ex := execer(db)
	insertReqs(t, db, c.key, warm(1, 2, 3, 4, 5))
	hookEvent(t, ex, t0.Add(30*time.Second), c.key, config.OptimizerHookOutputPreview, c.kind, c.tokens*4, c.tokens)
	if c.undo > 0 {
		hookEvent(t, ex, t0.Add(150*time.Second), c.key, config.OptimizerHookOutputPreview, "fetched_back", c.undo*4, c.undo)
	}
	for i := 0; i < 2; i++ {
		e := 0
		if i < c.errors {
			e = 1
		}
		if err := ex(`INSERT INTO history_tool_calls(request_key, idx, ts, tool_name, error) VALUES(?, 0, ?, 'Bash', ?)`,
			fmt.Sprintf("%s-%d", c.key, i), t0.Add(time.Duration(i+1)*time.Minute).UnixMilli(), e); err != nil {
			t.Fatal(err)
		}
	}
	if c.passMin > 0 {
		if err := ex(`INSERT INTO test_runs(ts, session_key, cmd_hash, exit_code) VALUES(?, ?, 'h', 0)`,
			t0.Add(time.Duration(c.passMin)*time.Minute+30*time.Second).UnixMilli(), c.key); err != nil {
			t.Fatal(err)
		}
	}
}

// calls makes n sessions from one pattern; vary picks a field per session so the arms are not constant.
func calls(prefix string, n int, base callCase, vary func(i int, c *callCase)) []callCase {
	out := make([]callCase, n)
	for i := range out {
		c := base
		c.key = fmt.Sprintf("c-%s%02d", prefix, i)
		if vary != nil {
			vary(i, &c)
		}
		out[i] = c
	}
	return out
}

func perCallOpts(t *testing.T) PerCallOptions {
	return PerCallOptions{WindowTurns: 5, MinHeldOut: 20, Valuer: &UseValuer{Prices: testTable(t), Gateway: true}, Seed: 7}
}

var callWindow = Window{From: t0, To: t0.Add(2 * time.Hour)}

// A technique that hurts: the calls it acted on are followed by tool errors, a fetch-back that costs more than it
// kept out, and a later passing test; the held-out calls by none of that. The evaluator says it hurts and why.
func TestPerCallEvaluatorSaysWhenATechniqueHurts(t *testing.T) {
	db := openDB(t)
	cs := calls("a", 25, callCase{kind: "rewritten", tokens: 500, undo: 8000, passMin: 4}, func(i int, c *callCase) { c.errors = 1 + i%2 })
	cs = append(cs, calls("h", 25, callCase{kind: "held_out", tokens: 500, passMin: 1}, func(i int, c *callCase) { c.errors = i % 5 / 4 })...)
	for _, c := range cs {
		insertCall(t, db, c)
	}
	rs, err := EvaluatePerCall(context.Background(), db, callWindow, perCallOpts(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(rs) != 1 {
		t.Fatalf("%d results", len(rs))
	}
	r := rs[0]
	if r.Hook != config.OptimizerHookOutputPreview || r.Acted != 25 || r.HeldOut != 25 || r.HeldOutTokens != 25*500 {
		t.Fatalf("%+v", r)
	}
	if r.Verdict != PerCallHurts {
		t.Fatalf("verdict %s: %s", r.Verdict, r.Reason)
	}
	for _, w := range []string{"more tool errors", "more turns before the next passing test", "net value of -$"} {
		if !strings.Contains(r.Reason, w) {
			t.Errorf("reason lacks %q: %s", w, r.Reason)
		}
	}
	if r.FetchBack.Acted != 1 || r.FetchBack.HeldOut != 0 || r.FetchBack.Label != Measured {
		t.Errorf("fetch-back %+v", r.FetchBack)
	}
	// Errors: 1.48 per acted call (13 with one, 12 with two) against 0.2 per held-out one (5 of 25).
	near(t, "tool errors", r.ToolErrors.Difference, 1.28)
	if r.ToolErrors.Low <= 0 || r.ToolErrors.Label != Measured {
		t.Errorf("tool errors %+v", r.ToolErrors)
	}
	// The pass comes after the fourth request for acted calls, after the first for held-out ones.
	near(t, "turns to pass", r.TurnsToPass.Difference, 3)
	if r.Net.High >= 0 || r.Net.HeldOut != 0 || r.Net.Label != Estimated || r.Metric != MetricAPIUSD {
		t.Errorf("net %+v %s", r.Net, r.Metric)
	}
}

// A technique that helps: it keeps tokens out and nothing worse follows.
func TestPerCallEvaluatorSaysWhenATechniqueHelps(t *testing.T) {
	db := openDB(t)
	cs := calls("a", 22, callCase{kind: "rewritten"}, func(i int, c *callCase) { c.tokens = 4000 + 100*i; c.errors = i % 4 / 3 })
	cs = append(cs, calls("h", 21, callCase{kind: "held_out", tokens: 4000}, func(i int, c *callCase) { c.errors = i % 4 / 3 })...)
	for _, c := range cs {
		insertCall(t, db, c)
	}
	r, err := PerCallOf(context.Background(), db, config.OptimizerHookOutputPreview, callWindow, perCallOpts(t))
	if err != nil {
		t.Fatal(err)
	}
	if r.Verdict != PerCallHelps || r.Net.Low <= 0 || !strings.Contains(r.Reason, "(estimated, range") {
		t.Fatalf("verdict %s: %s; net %+v", r.Verdict, r.Reason, r.Net)
	}
	if r.TurnsToPass != nil {
		t.Errorf("no passing run, so no turns to pass: %+v", r.TurnsToPass)
	}
}

// Below the minimum on either side, nothing but "need more data" is said, whatever the figures look like.
func TestPerCallEvaluatorNeedsEnoughCallsOnBothSides(t *testing.T) {
	db := openDB(t)
	cs := calls("a", 40, callCase{kind: "rewritten", tokens: 500, undo: 8000, errors: 2}, nil)
	cs = append(cs, calls("h", 19, callCase{kind: "held_out", tokens: 500}, nil)...)
	for _, c := range cs {
		insertCall(t, db, c)
	}
	r, err := PerCallOf(context.Background(), db, config.OptimizerHookOutputPreview, callWindow, perCallOpts(t))
	if err != nil {
		t.Fatal(err)
	}
	if r.Verdict != PerCallNeedMoreData || !strings.HasPrefix(r.Reason, "Need more data: 19 held-out and 40 acted calls") {
		t.Fatalf("verdict %s: %s", r.Verdict, r.Reason)
	}
}

// A session still running has requests to come, so its calls wait; nothing is compared from it.
func TestPerCallEvaluatorWaitsForRunningSessions(t *testing.T) {
	db := openDB(t)
	for _, c := range calls("h", 3, callCase{kind: "held_out", tokens: 500}, nil) {
		insertCall(t, db, c)
	}
	w := Window{From: t0, To: t0.Add(10 * time.Minute)}
	r, err := PerCallOf(context.Background(), db, config.OptimizerHookOutputPreview, w, perCallOpts(t))
	if err != nil {
		t.Fatal(err)
	}
	if r.HeldOut != 0 || r.Pending != 3 || r.Verdict != PerCallNeedMoreData {
		t.Fatalf("%+v", r)
	}
}

// The same data gives the same ranges every time.
func TestPerCallRangesAreReproducible(t *testing.T) {
	a := []float64{1, 0, 2, 1, 3, 0, 1}
	b := []float64{0, 0, 1, 0, 0}
	e1, l1, h1 := meanDiffRange(a, b, 3)
	e2, l2, h2 := meanDiffRange(a, b, 3)
	if e1 != e2 || l1 != l2 || h1 != h2 || l1 > e1 || h1 < e1 {
		t.Fatalf("%v %v %v / %v %v %v", e1, l1, h1, e2, l2, h2)
	}
}

// labelled stores the calls with their prompt label.
func labelled(t *testing.T, db *store.DB, label string, cs []callCase) {
	t.Helper()
	for _, c := range cs {
		insertCall(t, db, c)
		if err := execer(db)(`UPDATE hook_events SET label = ? WHERE session_key = ?`, label, c.key); err != nil {
			t.Fatal(err)
		}
	}
}

// hurtsIn stores, under one label, calls after which the acted ones fail more tool calls than the held-out ones.
func hurtsIn(t *testing.T, db *store.DB, label string) {
	labelled(t, db, label, calls(label+"a", 22, callCase{kind: "rewritten", tokens: 500, errors: 2}, nil))
	labelled(t, db, label, calls(label+"h", 22, callCase{kind: "held_out", tokens: 500}, func(i int, c *callCase) { c.errors = i % 7 / 6 }))
}

func guardOpts() PerCallGuardOptions {
	m := config.Default()
	return PerCallGuardOptions{Measure: m.Measure, Experiment: m.Experiment}
}

// A hook that hurts in one kind of prompt is switched off for that label only; a clean label is left alone, the
// hook itself is not rolled back, and a second pass records nothing new.
func TestPerLabelRollbackSwitchesOffOnlyThatLabel(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	hurtsIn(t, db, "refactor")
	labelled(t, db, "explore", calls("ea", 22, callCase{kind: "rewritten", tokens: 500}, nil))
	labelled(t, db, "explore", calls("eh", 22, callCase{kind: "held_out", tokens: 500}, nil))
	now := t0.Add(2 * time.Hour)
	evs, err := EvaluatePerCallGuard(ctx, db, guardOpts(), now)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 || evs[0].Label != "refactor" || evs[0].Rule != RulePerCallHurts || evs[0].Reference != RefHeldOut {
		t.Fatalf("events %+v", evs)
	}
	if !strings.Contains(evs[0].Reason, "off for refactor prompts") || !strings.Contains(evs[0].Reason, "more tool errors") {
		t.Errorf("reason: %s", evs[0].Reason)
	}
	off, err := LabelRollbacks(ctx, db)
	if err != nil || len(off) != 1 || strings.Join(off[config.OptimizerHookOutputPreview], ",") != "refactor" {
		t.Fatalf("label rollbacks %v %v", off, err)
	}
	if rolled, _ := Overrides(ctx, db); len(rolled) != 0 {
		t.Fatalf("rolled back everywhere: %v", rolled)
	}
	if evs, err := EvaluatePerCallGuard(ctx, db, guardOpts(), now); err != nil || len(evs) != 0 {
		t.Fatalf("second pass: %+v %v", evs, err)
	}
	if got, _ := GuardrailEvents(ctx, db, 10); len(got) != 1 || got[0].Label != "refactor" {
		t.Fatalf("report rows %+v", got)
	}
}

// Trips under LabelSpread labels roll the hook back everywhere.
func TestThreeLabelTripsRollBackEverywhere(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	for _, l := range []string{"fix", "refactor", "explore"} {
		hurtsIn(t, db, l)
	}
	evs, err := EvaluatePerCallGuard(ctx, db, guardOpts(), t0.Add(2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 4 || evs[3].Rule != RuleLabelSpread || evs[3].Label != "" ||
		!strings.Contains(evs[3].Reason, "3 kinds of prompt (explore, fix, refactor)") {
		t.Fatalf("events %+v", evs)
	}
	if rolled, _ := Overrides(ctx, db); rolled[config.OptimizerHookOutputPreview] == "" {
		t.Fatalf("not rolled back: %v", rolled)
	}
}

// A fetch-back rate over the hook's limit trips the label even when nothing else differs.
func TestPerLabelFetchBackRateTrips(t *testing.T) {
	db := openDB(t)
	labelled(t, db, "fix", calls("fa", 22, callCase{kind: "rewritten", tokens: 9000, undo: 100}, nil))
	labelled(t, db, "fix", calls("fh", 22, callCase{kind: "held_out", tokens: 9000}, nil))
	evs, err := EvaluatePerCallGuard(context.Background(), db, guardOpts(), t0.Add(2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 || evs[0].Rule != RulePerCallFetchBack || evs[0].Label != "fix" || !strings.Contains(evs[0].Reason, "22 of the 22 calls") {
		t.Fatalf("events %+v", evs)
	}
}
