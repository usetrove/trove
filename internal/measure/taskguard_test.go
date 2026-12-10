package measure

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/measure/limitfit"
	"github.com/usetrove/trove/internal/store"
)

// closed is a session's task signal: one closed task per entry of redos, each using tokens tokens on model "m"
// (all of them cache reads, so a price is easy to work out by hand).
func closed(tokens int64, redos ...int) *TaskSignal {
	s := &TaskSignal{}
	for _, r := range redos {
		s.Closed++
		s.Redos += r
		var tok [limitfit.NTypes]int64
		tok[limitfit.TCacheRead] = tokens
		s.List = append(s.List, TaskRec{Redo: r, Tokens: map[string][limitfit.NTypes]int64{"m": tok}})
	}
	return s
}

// taskHistory is a synthetic history for the task rules: baseline sessions, then sessions with opt on. Repeats,
// errors and turns are the same on both sides, so only a task rule can trip. A nil task signal is a session whose
// history was not scanned.
type taskHistory struct {
	baseline, on []*TaskSignal
}

func (h taskHistory) load(t *testing.T) (*store.DB, time.Time) {
	t.Helper()
	db := openDB(t)
	at := t0
	n := 0
	add := func(on []string, ts *TaskSignal) {
		n++
		at = at.Add(time.Hour)
		insertFinished(t, db, seed{key: fmt.Sprintf("s%03d", n), pinnedAt: at, on: on, repeats: 1 + n%2, tasks: ts})
	}
	for _, ts := range h.baseline {
		add(nil, ts)
	}
	for _, ts := range h.on {
		add([]string{opt}, ts)
	}
	return db, at.Add(time.Hour)
}

// repeat returns n task signals, taking the redo patterns in turn.
func repeat(n int, tokens []int64, redos ...[]int) []*TaskSignal {
	out := make([]*TaskSignal, n)
	for i := range out {
		out[i] = closed(tokens[i%len(tokens)], redos[i%len(redos)]...)
	}
	return out
}

func ruleOf(c OptimizerCheck, rule string) RuleResult {
	for _, r := range c.Rules {
		if r.Rule == rule {
			return r
		}
	}
	return RuleResult{}
}

// A jump in redos per closed task with the optimizer on rolls it back, records the event, and a session that starts
// afterwards gets it in shadow. (The gate is asked once, when a session starts; the engine pins that answer for the
// rest of the session, so a running session is not changed.)
func TestRedoRateJumpRollsBack(t *testing.T) {
	m := config.Default().Measure
	h := taskHistory{
		baseline: repeat(30, []int64{1000}, []int{0, 0}, []int{0, 1}, []int{0, 0}),
		on:       repeat(25, []int64{1000}, []int{1, 1}, []int{1, 2}, []int{0, 1}),
	}
	db, now := h.load(t)
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `INSERT INTO settings(key, value) VALUES(?, ?)`, keyInstallAt, fmt.Sprint(t0.AddDate(0, 0, -30).UnixMilli())); err != nil {
		t.Fatal(err)
	}
	g := NewGate(db, m, func() time.Time { return now })
	g.ttl = 0
	if got := g.State("before", opt, config.StateOn, now); got != config.StateOn {
		t.Fatalf("before the trip: %s", got)
	}

	checks, events, err := Evaluate(ctx, db, m, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Rule != RuleRedoRate || events[0].Optimizer != opt {
		t.Fatalf("events = %+v\nchecks = %+v", events, checks)
	}
	ev := events[0]
	if ev.SampleOn != 50 || ev.SampleRef != 60 || ev.Threshold != float64(m.RetryIncreasePercent)/100 || ev.Observed < 1 {
		t.Errorf("event numbers: %+v", ev)
	}
	if !strings.Contains(ev.Reason, signalRedo) || !strings.Contains(ev.Reason, "shadow") || !strings.Contains(ev.Reason, "tasks") {
		t.Errorf("reason: %q", ev.Reason)
	}
	stored, err := GuardrailEvents(ctx, db, 10)
	if err != nil || len(stored) != 1 || stored[0].Rule != RuleRedoRate {
		t.Fatalf("stored = %+v, %v", stored, err)
	}
	var state string
	if err := db.QueryRowContext(ctx, `SELECT state FROM optimizations WHERE name = ?`, opt).Scan(&state); err != nil || state != config.StateShadow {
		t.Errorf("optimizations state %q, %v; want shadow", state, err)
	}
	// The next session boundary: a new session starts in shadow.
	if got := g.State("new", opt, config.StateOn, now); got != config.StateShadow {
		t.Errorf("new session: %s, want shadow", got)
	}
	if _, again, err := Evaluate(ctx, db, m, now.Add(time.Minute)); err != nil || len(again) != 0 {
		t.Errorf("second Evaluate: %v %v", again, err)
	}
}

// Fewer sessions with a closed task than the floor decide nothing, however large the jump, and say so.
func TestRedoRateTooFewSessionsIsNotEnoughData(t *testing.T) {
	m := config.Default().Measure
	on := repeat(30, []int64{1000}, []int{0})
	for i := range on {
		on[i] = nil // history never scanned
		if i < RedoMinSessions-1 {
			on[i] = closed(1000, 3, 3, 3)
		}
	}
	db, now := taskHistory{baseline: repeat(30, []int64{1000}, []int{0, 0}), on: on}.load(t)
	checks, events, err := Evaluate(context.Background(), db, m, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 0 {
		t.Fatalf("rolled back on %d sessions: %+v", RedoMinSessions-1, events)
	}
	for _, rule := range []string{RuleRedoRate, RuleTaskCost} {
		r := ruleOf(checks[0], rule)
		if r.Comparison.Verdict != NotEnoughData || !strings.Contains(r.Text, TextNotEnough) || r.Comparison.NTreated != RedoMinSessions-1 {
			t.Errorf("%s: %+v", rule, r)
		}
	}
	for _, s := range checks[0].Checked() {
		if s == signalRedo {
			t.Errorf("redo rate listed as checked without enough data: %v", checks[0].Checked())
		}
	}
}

// The same redo rate on both sides, or a rise below the margin, never rolls back.
func TestRedoRateCleanHistoriesStay(t *testing.T) {
	m := config.Default().Measure
	for name, h := range map[string]taskHistory{
		"same rate": {baseline: repeat(30, []int64{1000}, []int{0, 1}, []int{0, 0}), on: repeat(30, []int64{1000}, []int{1, 0}, []int{0, 0})},
		"spiky":     {baseline: repeat(30, []int64{1000}, []int{0}, []int{0}, []int{0}, []int{4}), on: repeat(30, []int64{1000}, []int{0}, []int{0}, []int{0}, []int{5})},
	} {
		db, now := h.load(t)
		if _, events, err := Evaluate(context.Background(), db, m, now); err != nil || len(events) != 0 {
			t.Errorf("%s: %+v %v", name, events, err)
		}
	}
}

// Tasks that cost more with the optimizer on roll it back once the interval of the difference is clear of zero:
// in tokens without a limit fit, and as a share of the 5-hour limit with one.
func TestTaskCostUpRollsBack(t *testing.T) {
	m := config.Default().Measure
	h := taskHistory{
		baseline: repeat(30, []int64{900, 1000, 1100}, []int{0}, []int{0}),
		on:       repeat(30, []int64{1300, 1400, 1500}, []int{0}, []int{0}),
	}
	db, now := h.load(t)
	_, events, err := Evaluate(context.Background(), db, m, now)
	if err != nil || len(events) != 1 || events[0].Rule != RuleTaskCost || events[0].Threshold != 0 {
		t.Fatalf("tokens: %+v %v", events, err)
	}
	if e := events[0]; e.Observed < 399 || e.Observed > 401 || !strings.Contains(e.Reason, signalCostToks) {
		t.Errorf("tokens: observed %.1f, reason %q", e.Observed, e.Reason)
	}

	// With a fit: 1 point of the 5-hour limit per API dollar; a cache read of model "m" costs $0.2 per million.
	fit := &limitfit.Result{FiveHour: limitfit.MeterFit{Meter: limitfit.FiveHour, PerUSD: &limitfit.Range{Point: 1}}}
	db, now = h.load(t)
	opts := GuardOptions{Fit: fit, Prices: testTable(t)}
	checks, events, err := EvaluateWith(context.Background(), db, m, now, opts)
	if err != nil || len(events) != 1 || events[0].Rule != RuleTaskCost {
		t.Fatalf("plan share: %+v %v", events, err)
	}
	r := ruleOf(checks[0], RuleTaskCost)
	if r.Signal != signalCostPct || !strings.Contains(r.Text, "estimated") {
		t.Errorf("plan share rule: %+v", r)
	}
	if want := 400 * 0.2 / 1e6; events[0].Observed < want*0.99 || events[0].Observed > want*1.01 {
		t.Errorf("plan share: observed %g, want %g", events[0].Observed, want)
	}

	// A fit that cannot price a model leaves the rule in tokens, for both sides alike.
	db, now = h.load(t)
	checks, _, err = EvaluateWith(context.Background(), db, m, now, GuardOptions{Fit: fit})
	if err != nil || ruleOf(checks[0], RuleTaskCost).Signal != signalCostToks {
		t.Errorf("unpriceable: %+v %v", ruleOf(checks[0], RuleTaskCost), err)
	}
}

// A rise in cost whose interval still reaches zero does not roll back, and neither does a fall.
func TestTaskCostWithinNoiseStays(t *testing.T) {
	m := config.Default().Measure
	for name, h := range map[string]taskHistory{
		"noisy rise": {baseline: repeat(12, []int64{200, 1000, 1800}, []int{0}), on: repeat(12, []int64{300, 1100, 1900}, []int{0})},
		"cheaper":    {baseline: repeat(30, []int64{1300, 1400, 1500}, []int{0}), on: repeat(30, []int64{900, 1000, 1100}, []int{0})},
	} {
		db, now := h.load(t)
		checks, events, err := Evaluate(context.Background(), db, m, now)
		if err != nil || len(events) != 0 {
			t.Errorf("%s: %+v %v", name, events, err)
			continue
		}
		if r := ruleOf(checks[0], RuleTaskCost); r.Comparison.Verdict != NoRegression {
			t.Errorf("%s: %+v", name, r)
		}
	}
}

// The roll-up reads a session's closed tasks from its stored history: edit keys and commit flags, never text.
func TestRollupReadsTasksFromHistory(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	start := t0.UnixMilli()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	// Turns: edit a, commit (task 1 ends), edit a again (a redo of task 1), commit (task 2 ends), ls.
	calls := []struct {
		name, edit string
		commit     any
	}{{"Edit", "ka", nil}, {"Bash", "", 1}, {"Edit", "ka", nil}, {"Bash", "", 1}, {"Bash", "", 0}}
	for i, c := range calls {
		ts := start + int64(i)*60_000
		key := fmt.Sprintf("r%d", i)
		exec(`INSERT INTO history_requests (request_key, source, session_key, ts, model, input_tokens, cache_read, output_tokens, plan, sidechain)
			VALUES (?, 'claude_code', 'c-1', ?, 'm', 10, 100, 5, 'api_key', 0)`, key, ts)
		var edit any
		if c.edit != "" {
			edit = c.edit
		}
		exec(`INSERT INTO history_tool_calls (request_key, idx, ts, tool_name, input_bytes, result_bytes, error, edit_key, git_commit)
			VALUES (?, 0, ?, ?, 10, 10, 0, ?, ?)`, key, ts, c.name, edit, c.commit)
	}
	end := start + 4*60_000
	exec(`INSERT INTO sessions(session_key, agent, started_at, ended_at, request_count) VALUES ('c-1', 'claude_code', ?, ?, 5)`, start, end)
	// A second session whose history stops long before its end has no task signal.
	exec(`INSERT INTO sessions(session_key, agent, started_at, ended_at, request_count) VALUES ('c-1~1', 'claude_code', ?, ?, 5)`, start, end+time.Hour.Milliseconds())

	if _, err := RollupSessions(ctx, db, config.Default().Measure, time.UnixMilli(end).Add(5*time.Hour), time.Minute); err != nil {
		t.Fatal(err)
	}
	all, err := loadFinished(ctx, db)
	if err != nil || len(all) != 2 {
		t.Fatalf("%+v %v", all, err)
	}
	for _, s := range all {
		switch s.Key {
		case "c-1":
			ts := s.Tasks
			if ts == nil || ts.Closed != 2 || ts.Redos != 1 || len(ts.List) != 2 || ts.List[0].Redo != 1 {
				t.Fatalf("tasks = %+v", ts)
			}
			if tok := ts.List[0].Tokens["m"]; tok[limitfit.TInput] != 20 || tok[limitfit.TCacheRead] != 200 || tok[limitfit.TOutput] != 10 {
				t.Errorf("task 1 tokens = %v", tok)
			}
		case "c-1~1":
			if s.Tasks != nil {
				t.Errorf("history that stops before the session's end gave tasks: %+v", s.Tasks)
			}
		}
	}
}
