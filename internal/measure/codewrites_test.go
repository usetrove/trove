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

// codeWriteSessions stores n sessions where hook_write_to_edit denied a Write (acted) and n where it did not, each
// with editsPer Edit calls of which failOn (acted) or failOff (rest) failed, and a test run 5 minutes after the
// deny that fails in testsFailOn of the acted sessions.
func codeWriteSessions(t *testing.T, db *store.DB, n, editsPer, failOn, failOff, testsFailOn int) {
	t.Helper()
	nudgeSessions(t, db, config.OptimizerHookWriteToEdit, "blocked", n, editsPer, failOn, failOff, testsFailOn)
}

// nudgeSessions is codeWriteSessions for any nudge and the hook_events kind that means it acted.
func nudgeSessions(t *testing.T, db *store.DB, optimizer, kind string, n, editsPer, failOn, failOff, testsFailOn int) {
	t.Helper()
	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 2*n; i++ {
		acted := i < n
		key := fmt.Sprintf("cw%03d", i)
		at := t0.Add(time.Duration(i) * time.Hour)
		if acted {
			exec(`INSERT INTO hook_events(ts, session_key, hook, kind) VALUES(?,?,?,?)`, at.UnixMilli(), key, optimizer, kind)
		}
		for e := 0; e < editsPer; e++ {
			rk := fmt.Sprintf("%s-%d", key, e)
			ts := at.Add(time.Duration(e+1) * time.Minute).UnixMilli()
			failed := (acted && e < failOn) || (!acted && e < failOff)
			exec(`INSERT INTO history_requests(request_key, source, session_key, ts) VALUES(?,?,?,?)`, rk, "claude_code", key, ts)
			exec(`INSERT INTO history_tool_calls(request_key, idx, ts, tool_name, input_bytes, error) VALUES(?,0,?,'Edit',100,?)`, rk, ts, failed)
		}
		code := 0
		if acted && i < testsFailOn {
			code = 1
		}
		exec(`INSERT INTO test_runs(session_key, ts, cmd_hash, exit_code) VALUES(?,?,'h',?)`, key, at.Add(5*time.Minute).UnixMilli(), code)
	}
}

func TestCodeWriteGuardrailsTripOnEditFailures(t *testing.T) {
	db := openDB(t)
	codeWriteSessions(t, db, 40, 5, 3, 0, 0)
	evs, err := EvaluateHooks(context.Background(), db, config.Default().Measure, t0.Add(100*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 || evs[0].Rule != RuleCodeEditFailures || evs[0].Optimizer != config.OptimizerHookWriteToEdit ||
		!strings.Contains(evs[0].Reason, "Edit calls failed 60%") {
		t.Fatalf("events: %+v", evs)
	}
}

func TestCodeWriteGuardrailsTripOnFailingTestsRightAfter(t *testing.T) {
	db := openDB(t)
	codeWriteSessions(t, db, 40, 2, 0, 0, 30)
	evs, err := EvaluateHooks(context.Background(), db, config.Default().Measure, t0.Add(100*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 || evs[0].Rule != RuleCodeTestsAfter || !strings.Contains(evs[0].Reason, "first test run within 15 minutes") {
		t.Fatalf("events: %+v", evs)
	}
}

func TestCodeWriteGuardrailsStayQuietWhenNothingIsWorse(t *testing.T) {
	db := openDB(t)
	codeWriteSessions(t, db, 40, 5, 1, 1, 2)
	evs, err := EvaluateHooks(context.Background(), db, config.Default().Measure, t0.Add(100*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 0 {
		t.Fatalf("no rule should trip: %+v", evs)
	}
}

// hook_repeat_failure (C19) is judged by the failing-tests rule only: Edit failures say nothing about a note beside a
// failed command.
func TestRepeatFailureNoteIsJudgedByFailingTestsOnly(t *testing.T) {
	cases := []struct {
		name                      string
		failOn, failOff, testsBad int
		want                      string
	}{
		{"edit failures do not roll it back", 3, 0, 0, ""},
		{"failing tests right after do", 0, 0, 30, RuleCodeTestsAfter},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			db := openDB(t)
			nudgeSessions(t, db, config.OptimizerHookRepeatFailure, "advised", 40, 5, c.failOn, c.failOff, c.testsBad)
			evs, err := EvaluateHooks(context.Background(), db, config.Default().Measure, t0.Add(100*time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			got := ""
			for _, e := range evs {
				if e.Optimizer == config.OptimizerHookRepeatFailure {
					got = e.Rule
				}
			}
			if got != c.want {
				t.Fatalf("rule %q, want %q (events %+v)", got, c.want, evs)
			}
		})
	}
	if got := OptimizerRules(config.OptimizerHookRepeatFailure); len(got) != 1 || got[0] != RuleCodeTestsAfter {
		t.Fatalf("OptimizerRules = %v", got)
	}
}

func TestCodeWriteRetryRule(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	for i := 0; i < 40; i++ {
		key := fmt.Sprintf("r%03d", i)
		ts := t0.Add(time.Duration(i) * time.Minute).UnixMilli()
		if _, err := db.ExecContext(ctx, `INSERT INTO hook_events(ts, session_key, hook, kind) VALUES(?,?,?,'blocked')`, ts, key, config.OptimizerHookWriteToEdit); err != nil {
			t.Fatal(err)
		}
		if i%4 != 0 { // three in four denied Writes are sent again
			if _, err := db.ExecContext(ctx, `INSERT INTO hook_events(ts, session_key, hook, kind) VALUES(?,?,?,'overridden')`, ts+1, key, config.OptimizerHookWriteToEdit); err != nil {
				t.Fatal(err)
			}
		}
	}
	evs, err := EvaluateHooks(ctx, db, config.Default().Measure, t0.Add(2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 || evs[0].Rule != RuleCodeWriteRetry || !strings.Contains(evs[0].Reason, "sent the same Write again after 30 of 40") {
		t.Fatalf("events: %+v", evs)
	}
}

// hook_subagent_model is T3, so it rolls back at a stricter margin than the nudges: the same rise in failing tests
// right after trips it and not the repeat-failure note.
func TestSubagentModelIsJudgedAtTheRoutingMargin(t *testing.T) {
	rule := func(optimizer, kind string, testsBad int) string {
		db := openDB(t)
		nudgeSessions(t, db, optimizer, kind, 40, 5, 0, 0, testsBad)
		evs, err := EvaluateHooks(context.Background(), db, config.Default().Measure, t0.Add(100*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range evs {
			if e.Optimizer == optimizer {
				return e.Rule
			}
		}
		return ""
	}
	for _, c := range []struct {
		optimizer, kind string
		testsBad        int
		want            string
	}{
		{config.OptimizerHookSubagentModel, "rewritten", 0, ""},
		{config.OptimizerHookSubagentModel, "would_rewrite", 30, ""}, // shadow changed nothing
		{config.OptimizerHookSubagentModel, "rewritten", 30, RuleCodeTestsAfter},
		{config.OptimizerHookSubagentModel, "rewritten", 9, RuleCodeTestsAfter}, // above the 5-point margin
		{config.OptimizerHookRepeatFailure, "advised", 9, ""},                   // within the nudges' 10 points
	} {
		if got := rule(c.optimizer, c.kind, c.testsBad); got != c.want {
			t.Errorf("%s %s with %d failing: rule %q, want %q", c.optimizer, c.kind, c.testsBad, got, c.want)
		}
	}
	if RoutingMarginPts >= CodeWriteMarginPts {
		t.Fatalf("the routing margin (%d) must be stricter than the nudges' (%d)", RoutingMarginPts, CodeWriteMarginPts)
	}
	if got := OptimizerRules(config.OptimizerHookSubagentModel); len(got) != 1 || got[0] != RuleCodeTestsAfter {
		t.Fatalf("OptimizerRules = %v", got)
	}
}
