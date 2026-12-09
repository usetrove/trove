package measure

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/usetrove/trove/internal/measure/limitfit"
	"github.com/usetrove/trove/internal/pricing"
	"github.com/usetrove/trove/internal/sessrec"
	"github.com/usetrove/trove/internal/store"
)

// Task-level guardrails: what an optimizer does to the work, judged per closed task (sessrec.Task: a run of turns
// ending at a passing allowlisted test run or a successful commit) instead of per session.
//
//   - redo_rate: redos per closed task, with the optimizer on against the reference sessions. A redo is the task's
//     end or claimed fix followed, within sessrec.RedoWindow turns, by another edit to a file it edited or another
//     run of a test it ran: the work was not done when the agent said so.
//   - task_cost: what a closed task cost, as a share of the 5-hour plan limit when the user's limit fit can price it,
//     otherwise in tokens. It trips when the cost is higher with the optimizer on and the always-valid interval of
//     the difference is clear of zero: an optimizer that saves per request but makes each task dearer is a loss.
//
// The tasks come from the history Trove scanned (history_tool_calls keeps hashed edit keys and commit flags, never
// text). A session whose history had not been scanned up to its end when it was rolled up has no task signal and
// is left out. Tasks within one session are not independent; the floor below counts sessions so a few long
// sessions cannot carry a verdict alone.

// Rule names recorded in guardrail_events.
const (
	RuleRedoRate = "redo_rate"
	RuleTaskCost = "task_cost"
)

// RedoMinSessions is how many sessions with at least one closed task each side needs before redo_rate or task_cost
// can roll an optimizer back. It is a placeholder until a benchmark sets it, in the style of the policy's
// TestFailMinSessions.
const RedoMinSessions = 10

// taskCostTau is the rise in cost per task, relative to the reference, that the task_cost test is tuned to detect
// (the mixing scale of the always-valid bound). A placeholder until a benchmark sets it.
const taskCostTau = 0.10

// historyLag is how far before a gateway session's end its history may stop and still count as covering it (a
// log's timestamps and the gateway's are taken at slightly different moments).
const historyLag = 2 * time.Minute

// Signal names, plain English.
const (
	signalRedo     = "redos per closed task"
	signalCostPct  = "5-hour plan share per closed task"
	signalCostToks = "tokens per closed task"
)

// TaskSignal is a session's closed tasks, from its history. Counts, model names and token counts only.
type TaskSignal struct {
	Closed int `json:"closed"`
	Redos  int `json:"redos"`
	// List holds one entry per closed task.
	List []TaskRec `json:"list,omitempty"`
}

// TaskRec is one closed task: its redos and the tokens it used, by model, in limitfit's type order.
type TaskRec struct {
	Redo   int                               `json:"redo"`
	Tokens map[string][limitfit.NTypes]int64 `json:"tokens"`
}

// total is every token of the task, whatever its type.
func (r TaskRec) total() int64 {
	var n int64
	for _, t := range r.Tokens {
		for _, v := range t {
			n += v
		}
	}
	return n
}

// taskSignal reads the closed tasks of the gateway session key, which ran from start to end (ms), from the stored
// history. nil when the history does not cover the session: none of it was scanned, or it stops before the end.
func taskSignal(ctx context.Context, db *store.DB, key string, start, end int64) (*TaskSignal, error) {
	ss, view, err := sessrec.LoadWithView(ctx, db, sessrec.Window{From: time.UnixMilli(start), To: time.UnixMilli(end + 1)})
	if err != nil {
		return nil, err
	}
	base := key
	if i := strings.IndexByte(base, '~'); i >= 0 {
		base = base[:i] // an idle-gap segment of the gateway session; the history session is the whole of it
	}
	lag := historyLag.Milliseconds()
	for _, s := range ss {
		if s.Key != base || len(s.Turns) == 0 {
			continue
		}
		if s.LastTS < end-lag {
			return nil, nil // history not scanned up to the session's end yet
		}
		ts := map[int]sessrec.Turn{}
		for _, t := range s.Turns {
			ts[t.N] = t
		}
		sig := &TaskSignal{}
		for _, t := range sessrec.SplitTasks(s, view) {
			if t.EndedBy == sessrec.EndOpen {
				continue
			}
			// Only the tasks that began in this segment of the gateway session.
			if at := ts[t.FirstTurn].TS; at < start-lag || at > end+lag {
				continue
			}
			rec := TaskRec{Redo: t.Redo, Tokens: map[string][limitfit.NTypes]int64{}}
			for n := t.FirstTurn; n <= t.LastTurn; n++ {
				turn, ok := ts[n]
				if !ok {
					continue
				}
				v := rec.Tokens[turn.Model]
				v[limitfit.TInput] += turn.Input
				v[limitfit.TOutput] += turn.Output
				v[limitfit.TCacheRead] += turn.CacheRead
				v[limitfit.TWrite5m] += turn.CacheWrite5m + turn.CacheWriteNA // no TTL split: the default 5 minutes
				v[limitfit.TWrite1h] += turn.CacheWrite1h
				rec.Tokens[turn.Model] = v
			}
			sig.Closed++
			sig.Redos += t.Redo
			sig.List = append(sig.List, rec)
		}
		return sig, nil
	}
	return nil, nil
}

// GuardOptions is what the session guardrail can price with. The zero value judges task cost in tokens.
type GuardOptions struct {
	// Fit is the user's limit fit, or nil. With it, task cost is judged as a share of the 5-hour limit.
	Fit *limitfit.Result
	// Prices converts tokens to API dollars, which the fit's API-price scale needs. May be nil.
	Prices *pricing.Table
}

// withClosedTasks keeps the sessions that have a task signal with at least one closed task.
func withClosedTasks(ss []finishedSession) []finishedSession {
	var out []finishedSession
	for _, s := range ss {
		if s.Tasks != nil && s.Tasks.Closed > 0 {
			out = append(out, s)
		}
	}
	return out
}

// perTask lists f of every closed task of the sessions.
func perTask(ss []finishedSession, f func(finishedSession, TaskRec) (float64, bool)) ([]float64, bool) {
	var out []float64
	for _, s := range ss {
		for _, r := range s.Tasks.List {
			v, ok := f(s, r)
			if !ok {
				return nil, false
			}
			out = append(out, v)
		}
	}
	return out, true
}

// notEnoughTasks is the comparison when either side has fewer than RedoMinSessions sessions with a closed task. Its
// counts are sessions.
func notEnoughTasks(treated, ref []finishedSession) (Comparison, bool) {
	c := Comparison{Verdict: NotEnoughData, NTreated: len(treated), NRef: len(ref)}
	return c, len(treated) < RedoMinSessions || len(ref) < RedoMinSessions
}

// compareRedo is the redo_rate rule: redos per closed task, treated against ref, by the same test and relative
// threshold as the other per-session means. Its counts are tasks once there is enough data.
func compareRedo(treated, ref []finishedSession, relIncrease float64) Comparison {
	treated, ref = withClosedTasks(treated), withClosedTasks(ref)
	if c, short := notEnoughTasks(treated, ref); short {
		return c
	}
	redo := func(_ finishedSession, r TaskRec) (float64, bool) { return float64(r.Redo), true }
	t, _ := perTask(treated, redo)
	r, _ := perTask(ref, redo)
	return meansVerdict(Comparison{NTreated: len(t), NRef: len(r)}, mean(t), mean(r), sampleVar(t), sampleVar(r), relIncrease)
}

// compareTaskCost is the task_cost rule. It prices every closed task as a share of the 5-hour limit when the fit can
// price them all, else counts its tokens, and trips when the cost is higher with the optimizer on and the
// always-valid lower bound of the difference is above zero. It returns the signal it used.
func compareTaskCost(treated, ref []finishedSession, opts GuardOptions) (Comparison, string) {
	treated, ref = withClosedTasks(treated), withClosedTasks(ref)
	if c, short := notEnoughTasks(treated, ref); short {
		return c, signalCostToks
	}
	signal := signalCostToks
	t, _ := perTask(treated, func(_ finishedSession, r TaskRec) (float64, bool) { return float64(r.total()), true })
	r, _ := perTask(ref, func(_ finishedSession, r TaskRec) (float64, bool) { return float64(r.total()), true })
	if v := (UseValuer{Prices: opts.Prices, Fit: opts.Fit}); opts.Fit != nil && v.Metric() == MetricLimitPct {
		share := func(s finishedSession, rec TaskRec) (float64, bool) {
			var sum float64
			for model, tok := range rec.Tokens {
				x, ok := v.price(model, tok, time.UnixMilli(s.PinnedAt))
				if !ok {
					return 0, false
				}
				sum += x
			}
			return sum, true
		}
		pt, ok1 := perTask(treated, share)
		pr, ok2 := perTask(ref, share)
		if ok1 && ok2 { // a task the fit cannot price leaves the whole rule in tokens, so both sides stay alike
			t, r, signal = pt, pr, signalCostPct
		}
	}
	c := Comparison{NTreated: len(t), NRef: len(r), Treated: mean(t), Ref: mean(r), Verdict: NoRegression}
	diff := c.Treated - c.Ref
	c.Change = diff
	if c.Ref != 0 {
		c.Change = diff / c.Ref
	}
	se := math.Sqrt(sampleVar(t)/float64(c.NTreated) + sampleVar(r)/float64(c.NRef))
	if diff > 0 && seqMeanExceeds(diff, se, taskCostTau*math.Abs(c.Ref)) {
		c.Verdict = Regression
	}
	return c, signal
}

// describeTask is the plain-English line for a task rule.
func describeTask(rule, what string, c Comparison, kind string) string {
	if c.Verdict == NotEnoughData {
		return fmt.Sprintf("%s: %s (%d on and %d %s sessions with a closed task; at least %d needed on each side)",
			what, TextNotEnough, c.NTreated, c.NRef, kind, RedoMinSessions)
	}
	val := func(x float64) string {
		switch {
		case rule == RuleTaskCost && what == signalCostPct:
			return fmt.Sprintf("%.3f%%", x)
		case rule == RuleTaskCost:
			return fmt.Sprintf("%.0f", x)
		}
		return fmt.Sprintf("%.2f", x)
	}
	label := "measured"
	if what == signalCostPct {
		label = "estimated"
	}
	s := fmt.Sprintf("%s: %s vs %s", what, val(c.Treated), val(c.Ref))
	if c.Ref != 0 {
		s += fmt.Sprintf(" (%+.0f%%)", c.Change*100)
	}
	return s + fmt.Sprintf(" over %d tasks on and %d %s tasks (%s)", c.NTreated, c.NRef, kind, label)
}
