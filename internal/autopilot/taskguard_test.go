package autopilot

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/measure"
	"github.com/usetrove/trove/internal/measure/limitfit"
	"github.com/usetrove/trove/internal/store"
)

// finishedWithTasks stores a finished, rolled-up session with one closed task per entry of redos.
func finishedWithTasks(t *testing.T, db *store.DB, key string, at time.Time, on []string, redos ...int) {
	t.Helper()
	tasks := &measure.TaskSignal{}
	for _, r := range redos {
		var tok [limitfit.NTypes]int64
		tok[limitfit.TCacheRead] = 1000
		tasks.Closed++
		tasks.Redos += r
		tasks.List = append(tasks.List, measure.TaskRec{Redo: r, Tokens: map[string][limitfit.NTypes]int64{"m": tok}})
	}
	if on == nil {
		on = []string{}
	}
	sig := measure.SessionSignals{Turns: 10, Tokens: 1000, HasTools: true, ToolCalls: 10, Repeats: 1, On: on, Acted: on,
		PinnedAt: at.UnixMilli(), Tasks: tasks}
	b, _ := json.Marshal(sig)
	if _, err := db.Exec(`INSERT INTO sessions(session_key, agent, started_at, ended_at, request_count, outcome_signals)
		VALUES(?, 'claude_code', ?, ?, 10, ?)`, key, at.UnixMilli(), at.Add(10*time.Minute).UnixMilli(), string(b)); err != nil {
		t.Fatal(err)
	}
	states := map[string]string{}
	for _, n := range on {
		states[n] = config.StateOn
	}
	sj, _ := json.Marshal(states)
	if _, err := db.Exec(`INSERT INTO session_pins(session_key, states, custom_agents, bytes_per_token, pinned_at) VALUES(?, ?, '[]', 3.5, ?)`,
		key, string(sj), at.UnixMilli()); err != nil {
		t.Fatal(err)
	}
}

// When redo_rate rolls an optimizer Autopilot turned on back to shadow, Autopilot records the rollback and does not
// turn it on again, or lift the rollback, before Policy.CooldownDays have passed. (If the rules engine of plan item
// 2.2 is built, extend this to a rule set Autopilot turned "on".)
func TestRedoRateRollbackHoldsThroughTheCooldown(t *testing.T) {
	db, dir := open(t)
	ctx := context.Background()
	p := DefaultPolicy()
	const name = "duplicate_result_collapser"
	start := t0.AddDate(0, 0, -60)
	f, err := Enable(dir, p, start)
	if err != nil {
		t.Fatal(err)
	}
	f.Entries[name] = config.AutopilotEntry{State: config.AutopilotOn, SinceMS: start.UnixMilli(), Attempts: 1}
	if err := config.SaveAutopilot(dir, f); err != nil {
		t.Fatal(err)
	}
	at := start
	for i := 0; i < 30; i++ {
		at = at.Add(time.Hour)
		finishedWithTasks(t, db, fmt.Sprintf("b%02d", i), at, nil, 0, i%2)
	}
	for i := 0; i < 25; i++ {
		at = at.Add(time.Hour)
		finishedWithTasks(t, db, fmt.Sprintf("o%02d", i), at, []string{name}, 1, 1+i%2)
	}
	now := at.Add(time.Hour)
	cfg := config.Default()
	_, events, err := measure.Evaluate(ctx, db, cfg.Measure, now)
	if err != nil || len(events) != 1 || events[0].Rule != measure.RuleRedoRate {
		t.Fatalf("trip: %+v %v", events, err)
	}

	step := func(at time.Time) config.AutopilotEntry {
		t.Helper()
		res, err := Advance(ctx, db, dir, cfg, p, at)
		if err != nil {
			t.Fatal(err)
		}
		return res.File.Entries[name]
	}
	rolledAt := now.Add(time.Hour)
	if e := step(rolledAt); e.State != config.AutopilotRolledBack {
		t.Fatalf("after the trip: %+v", e)
	}
	cooldown := time.Duration(p.CooldownDays) * 24 * time.Hour
	for _, d := range []time.Duration{time.Hour, 24 * time.Hour, cooldown - time.Hour} {
		if e := step(rolledAt.Add(d)); e.State != config.AutopilotRolledBack {
			t.Fatalf("%v into a %d-day cool-down: %+v", d, p.CooldownDays, e)
		}
		if rolled, err := measure.Overrides(ctx, db); err != nil || rolled[name] == "" {
			t.Fatalf("%v into the cool-down the rollback was lifted: %v %v", d, rolled, err)
		}
	}
	e := step(rolledAt.Add(cooldown + time.Hour))
	if e.State != config.AutopilotShadow {
		t.Fatalf("after the cool-down: %+v", e)
	}
	if rolled, _ := measure.Overrides(ctx, db); rolled[name] != "" {
		t.Errorf("rollback not lifted after the cool-down")
	}
}
