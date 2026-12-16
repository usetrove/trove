package measure

import (
	"context"
	"fmt"
	"hash/fnv"
	"math"
	"math/rand"
	"sort"
	"strings"

	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/measure/limitfit"
	"github.com/usetrove/trove/internal/store"
)

// Per-call evaluation. A hook that is on holds out a random share of the calls it would act on (internal/hooks
// HeldOut, experiment.call_holdout_percent): on those it runs in shadow and records held_out. Because the draw is
// per call, the calls it acted on and the ones it held out come from the same sessions, prompts and moments, so
// comparing what followed each is a randomized comparison that needs no session-level A/B (PRINCIPLES.md rule 6).
// Both kinds of call happen only while the hook is on, so a session it switched on mid-way needs no split: its
// earlier calls are neither.
//
// What follows a call, within experiment.call_window_turns of the session's main-thread requests after it:
//
//   - fetch-back: whether the agent undid this hook (a fetch-back, a block retried, a command reissued, a file read
//     again) within the window. Undo events carry no link to the call they undo, so a held-out call can be followed
//     by the undo of an earlier acted one; both arms are counted the same way. Shown, but not a verdict on its own:
//     a held-out call has nothing of its own to undo, and what undoing cost is already in the net value.
//   - tool errors in the next calls (as many as the window's turns), from the session's history.
//   - test runs that failed within the window.
//   - turns before the session's next passing test run. A call with no passing run after it is left out.
//   - net value: what an acted call kept out, followed through the session's later requests as in usevalue.go,
//     minus the undos it is charged with (each undo goes to the latest acted call before it). A held-out call kept
//     nothing out and is worth 0.
//
// Counts and the first three figures are the hooks' and the history's own (measured); the net value is priced
// from token estimates (estimated). Each difference is acted minus held out, with a 95% percentile bootstrap range
// in which each arm is resampled on its own, as in internal/experiment/stats.go.

// Per-call verdicts.
const (
	// PerCallNeedMoreData: fewer held-out or acted calls than experiment.min_held_out_calls. Nothing else is said.
	PerCallNeedMoreData = "need_more_data"
	// PerCallHurts: tool errors, failed test runs or turns to a passing test are higher after acted calls, or the
	// net value is below zero, with the whole range on that side.
	PerCallHurts = "hurts"
	// PerCallHelps: the net value is above zero with its whole range, and nothing hurts.
	PerCallHelps = "helps"
	// PerCallUnclear: enough calls, but no range clear of zero either way.
	PerCallUnclear = "unclear"
)

// heldOutKind is the kind a held-out call is recorded as (internal/hooks KindHeldOut).
const heldOutKind = "held_out"

// Per-prompt nudges (hook_routine_steer, hook_terse_reply) act by adding text beside a prompt; an acted prompt is
// recorded as steeredKind, with the added text's declared tokens. They keep nothing out, so their per-call net value
// is weighed on what they are meant to change: the output (reply and thinking) of the requests in the window after
// the prompt. Both arms are charged that output; an acted prompt is also charged its added text, carried through
// the session's later requests. So the difference is the output saved minus what the text cost (estimated).
const steeredKind = "steered"

// actedKinds are the hook_events kinds that mean a hook acted on a call: useKinds and a nudge sent.
const actedKinds = useKinds + `, '` + steeredKind + `'`

func actedKind(k string) bool { return k == "rewritten" || k == "blocked" || k == steeredKind }

// nudgeHooks are the hooks whose calls are prompts they added text to.
var nudgeHooks = map[string]bool{config.OptimizerHookRoutineSteer: true, config.OptimizerHookTerseReply: true}

// turnOutput charges led with the output of the requests in the window that starts at reqs[from].
func turnOutput(reqs []useReq, from, turns int, led tokenLedger) {
	for j := from; j < len(reqs) && j < from+turns; j++ {
		led.add(reqs[j].model, limitfit.TOutput, reqs[j].output)
	}
}

// callResamples is the number of bootstrap resamples, the same as internal/experiment's Resamples.
const callResamples = 2000

// PerCallOptions are the settings a per-call evaluation uses.
type PerCallOptions struct {
	// WindowTurns is experiment.call_window_turns; MinHeldOut is experiment.min_held_out_calls.
	WindowTurns int
	MinHeldOut  int
	// Valuer prices the net value; nil leaves it out.
	Valuer *UseValuer
	// Seed makes the bootstrap ranges reproducible.
	Seed int64
	// Label, when set, compares only calls made under prompts with that label (undos are charged as always).
	Label string
}

// CallMetric compares one figure between the calls a hook acted on and the ones it held out.
type CallMetric struct {
	// Acted and HeldOut are the means per call; Difference is Acted minus HeldOut, and Low and High its 95% range.
	Acted      float64 `json:"acted"`
	HeldOut    float64 `json:"held_out"`
	Difference float64 `json:"difference"`
	Low        float64 `json:"low"`
	High       float64 `json:"high"`
	// NActed and NHeldOut are the calls behind each mean.
	NActed   int   `json:"n_acted"`
	NHeldOut int   `json:"n_held_out"`
	Label    Label `json:"label"`
}

// PerCallResult is one hook's per-call comparison.
type PerCallResult struct {
	Hook string `json:"hook"`
	// Label is the prompt label the comparison was limited to, "" for every call.
	Label string `json:"label,omitempty"`
	// Acted and HeldOut count the calls compared, from finished sessions (measured). Pending counts calls in
	// sessions still running or whose history has not been read yet.
	Acted   int `json:"acted"`
	HeldOut int `json:"held_out"`
	Pending int `json:"pending,omitempty"`
	// HeldOutTokens is what the held-out calls would have kept out (estimated, from sizes).
	HeldOutTokens int64 `json:"held_out_tokens"`
	// The figures compared; each is nil when one side has no calls for it.
	FetchBack   *CallMetric `json:"fetch_back,omitempty"`
	ToolErrors  *CallMetric `json:"tool_errors,omitempty"`
	TestFails   *CallMetric `json:"test_failures,omitempty"`
	TurnsToPass *CallMetric `json:"turns_to_pass,omitempty"`
	Net         *CallMetric `json:"net,omitempty"`
	// Metric is the unit of Net (see UseValuer.Metric); Unpriced names models left out of it.
	Metric   string   `json:"metric,omitempty"`
	Unpriced []string `json:"unpriced,omitempty"`
	Verdict  string   `json:"verdict"`
	// Reason says the verdict in plain English.
	Reason string `json:"reason"`
}

// callEvent is one hook event the comparison reads.
type callEvent struct {
	ts     int64
	kind   string
	tokens int64
	label  string
}

// toolResult is one tool call in a session's history: when the request that made it ran, and whether it failed.
type toolResult struct {
	ts  int64
	err bool
}

// callSession is what the comparison reads of one session, loaded once for every hook.
type callSession struct {
	reqs   []useReq
	tools  []toolResult
	passes []int64
	fails  []int64
}

// EvaluatePerCall compares acted and held-out calls for every hook that held out a call in w.
func EvaluatePerCall(ctx context.Context, db *store.DB, w Window, opts PerCallOptions) ([]PerCallResult, error) {
	rows, err := db.QueryContext(ctx, `SELECT DISTINCT hook FROM hook_events WHERE kind = ? AND ts >= ? AND ts < ? ORDER BY hook`,
		heldOutKind, w.From.UnixMilli(), w.To.UnixMilli())
	if err != nil {
		return nil, err
	}
	var hooks []string
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			_ = rows.Close()
			return nil, err
		}
		hooks = append(hooks, h)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	cache := map[string]*callSession{}
	var out []PerCallResult
	for _, h := range hooks {
		r, err := perCallOf(ctx, db, h, w, opts, cache)
		if err != nil {
			return out, err
		}
		out = append(out, r)
	}
	return out, nil
}

// PerCallOf is one hook's comparison in w.
func PerCallOf(ctx context.Context, db *store.DB, hook string, w Window, opts PerCallOptions) (PerCallResult, error) {
	return perCallOf(ctx, db, hook, w, opts, map[string]*callSession{})
}

func perCallOf(ctx context.Context, db *store.DB, hook string, w Window, opts PerCallOptions, cache map[string]*callSession) (PerCallResult, error) {
	out := PerCallResult{Hook: hook, Label: opts.Label}
	if opts.WindowTurns < 1 {
		opts.WindowTurns = 1
	}
	evs, err := loadCallEvents(ctx, db, hook, w)
	if err != nil {
		return out, err
	}
	keys := make([]string, 0, len(evs))
	for k := range evs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var fbA, fbH, erA, erH, tfA, tfH, tpA, tpH, netA, netH []float64
	saved, cost, heldCost := []tokenLedger{}, []tokenLedger{}, []tokenLedger{}
	for _, k := range keys {
		cs, err := loadCallSession(ctx, db, k, cache)
		if err != nil {
			return out, err
		}
		if !finished(cs.reqs, w.To) {
			for _, e := range evs[k] {
				if !undoKind(e.kind) && (opts.Label == "" || e.label == opts.Label) {
					out.Pending++
				}
			}
			continue
		}
		var undos []callEvent
		var actedTS []int64
		for _, e := range evs[k] {
			switch {
			case undoKind(e.kind):
				undos = append(undos, e)
			case actedKind(e.kind):
				actedTS = append(actedTS, e.ts)
			}
		}
		// Each undo is charged to the latest acted call before it (events are in time order, so ties go to the
		// call recorded first).
		chargedTo := map[int][]callEvent{}
		for _, u := range undos {
			if j := sort.Search(len(actedTS), func(i int) bool { return actedTS[i] > u.ts }) - 1; j >= 0 {
				chargedTo[j] = append(chargedTo[j], u)
			}
		}
		nActed := 0
		for _, e := range evs[k] {
			acted := actedKind(e.kind)
			if !acted && e.kind != heldOutKind {
				continue
			}
			if opts.Label != "" && e.label != opts.Label {
				if acted {
					nActed++ // keeps the undo charging in step with actedTS
				}
				continue
			}
			i := after(cs.reqs, e.ts)
			end := int64(math.MaxInt64)
			if last := i + opts.WindowTurns - 1; last < len(cs.reqs) {
				end = cs.reqs[last].ts
			}
			fb := 0.0
			for _, u := range undos {
				if u.ts > e.ts && u.ts <= end {
					fb = 1
					break
				}
			}
			errs := 0.0
			n := 0
			for _, t := range cs.tools {
				if t.ts <= e.ts {
					continue
				}
				if n == opts.WindowTurns {
					break
				}
				n++
				if t.err {
					errs++
				}
			}
			tf := 0.0
			for _, f := range cs.fails {
				if f > e.ts && f <= end {
					tf++
				}
			}
			tp := -1.0
			if p := sort.Search(len(cs.passes), func(j int) bool { return cs.passes[j] > e.ts }); p < len(cs.passes) {
				tp = float64(after(cs.reqs, cs.passes[p]) - i)
			}
			if acted {
				out.Acted++
				fbA, erA, tfA = append(fbA, fb), append(erA, errs), append(tfA, tf)
				if tp >= 0 {
					tpA = append(tpA, tp)
				}
				s, c := tokenLedger{}, tokenLedger{}
				if nudgeHooks[hook] {
					carry(cs.reqs, i, e.tokens, c) // the text it added, carried by every later request
					turnOutput(cs.reqs, i, opts.WindowTurns, c)
				} else {
					carry(cs.reqs, i, e.tokens, s)
				}
				for _, u := range chargedTo[nActed] {
					carry(cs.reqs, after(cs.reqs, u.ts), u.tokens, c)
					roundTrip(cs.reqs, u.ts, u.tokens, c)
				}
				nActed++
				saved, cost = append(saved, s), append(cost, c)
				continue
			}
			out.HeldOut++
			out.HeldOutTokens += e.tokens
			if nudgeHooks[hook] {
				c := tokenLedger{}
				turnOutput(cs.reqs, i, opts.WindowTurns, c)
				heldCost = append(heldCost, c)
			}
			fbH, erH, tfH = append(fbH, fb), append(erH, errs), append(tfH, tf)
			if tp >= 0 {
				tpH = append(tpH, tp)
			}
		}
	}
	seed := opts.Seed ^ int64(hashOf(hook)) // #nosec G115 -- a seed; wrapping is intended
	out.FetchBack = callMetric(fbA, fbH, Measured, seed+1)
	out.ToolErrors = callMetric(erA, erH, Measured, seed+2)
	out.TurnsToPass = callMetric(tpA, tpH, Measured, seed+3)
	out.TestFails = callMetric(tfA, tfH, Measured, seed+5)
	if opts.Valuer != nil {
		v := *opts.Valuer
		out.Metric = v.Metric()
		var unpriced []string
		for j := range saved {
			s, u1 := saved[j].total(v, w.To)
			c, u2 := cost[j].total(v, w.To)
			netA = append(netA, s-c)
			unpriced = mergeNames(unpriced, mergeNames(u1, u2))
		}
		netH = make([]float64, out.HeldOut)
		for j, c := range heldCost { // a nudge's held-out prompts cost their own turn's output; other hooks' are worth 0
			x, u := c.total(v, w.To)
			netH[j] = -x
			unpriced = mergeNames(unpriced, u)
		}
		sort.Strings(unpriced)
		out.Unpriced = unpriced
		out.Net = callMetric(netA, netH, Estimated, seed+4)
	}
	out.Verdict, out.Reason = perCallVerdict(out, opts.MinHeldOut)
	return out, nil
}

// perCallVerdict decides from the ranges. Only after both sides reach the minimum is anything said.
func perCallVerdict(r PerCallResult, minHeldOut int) (string, string) {
	what := r.Hook
	if r.Label != "" {
		what = r.Hook + " in " + r.Label + " prompts"
	}
	r.Hook = what
	if r.HeldOut < minHeldOut || r.Acted < minHeldOut {
		return PerCallNeedMoreData, fmt.Sprintf("Need more data: %d held-out and %d acted calls so far; %d of each are needed before %s is judged.",
			r.HeldOut, r.Acted, minHeldOut, r.Hook)
	}
	var hurt []string
	if m := r.ToolErrors; m != nil && m.Low > 0 {
		hurt = append(hurt, fmt.Sprintf("%.2f more tool errors in the next calls (measured)", m.Difference))
	}
	if m := r.TestFails; m != nil && m.Low > 0 {
		hurt = append(hurt, fmt.Sprintf("%.2f more failed test runs (measured)", m.Difference))
	}
	if m := r.TurnsToPass; m != nil && m.Low > 0 {
		hurt = append(hurt, fmt.Sprintf("%.1f more turns before the next passing test (measured)", m.Difference))
	}
	if m := r.Net; m != nil && m.High < 0 {
		hurt = append(hurt, fmt.Sprintf("a net value of %s per call (estimated)", MetricText(r.Metric, m.Difference)))
	}
	if len(hurt) > 0 {
		return PerCallHurts, fmt.Sprintf("%s hurts: after the %d calls it acted on, compared with the %d it held out, there were %s.",
			r.Hook, r.Acted, r.HeldOut, strings.Join(hurt, ", and "))
	}
	if m := r.Net; m != nil && m.Low > 0 {
		return PerCallHelps, fmt.Sprintf("%s helps: %s per call it acted on (estimated, range %s to %s), over %d acted and %d held-out calls, with no rise in tool errors or turns to a passing test.",
			r.Hook, MetricText(r.Metric, m.Difference), MetricText(r.Metric, m.Low), MetricText(r.Metric, m.High), r.Acted, r.HeldOut)
	}
	return PerCallUnclear, fmt.Sprintf("No clear difference yet for %s over %d acted and %d held-out calls; it stays as it is.",
		r.Hook, r.Acted, r.HeldOut)
}

// callMetric is the comparison of one figure, or nil when either side is empty or the range cannot be drawn.
func callMetric(acted, held []float64, label Label, seed int64) *CallMetric {
	if len(acted) == 0 || len(held) == 0 {
		return nil
	}
	d, lo, hi := meanDiffRange(acted, held, seed)
	return &CallMetric{Acted: mean(acted), HeldOut: mean(held), Difference: d, Low: lo, High: hi,
		NActed: len(acted), NHeldOut: len(held), Label: label}
}

// meanDiffRange is mean(a) - mean(b) and its 95% percentile bootstrap range, each side resampled on its own.
func meanDiffRange(a, b []float64, seed int64) (est, lo, hi float64) {
	est = mean(a) - mean(b)
	r := rand.New(rand.NewSource(seed)) // #nosec G404 -- reproducible statistics, not security
	draws := make([]float64, callResamples)
	draw := func(x []float64) float64 {
		var s float64
		for range x {
			s += x[r.Intn(len(x))]
		}
		return s / float64(len(x))
	}
	for i := range draws {
		draws[i] = draw(a) - draw(b)
	}
	sort.Float64s(draws)
	return est, sortedQuantile(draws, 0.025), sortedQuantile(draws, 0.975)
}

// sortedQuantile of a sorted slice, linear interpolation.
func sortedQuantile(s []float64, q float64) float64 {
	pos := q * float64(len(s)-1)
	l, h := int(math.Floor(pos)), int(math.Ceil(pos))
	if l == h {
		return s[l]
	}
	f := pos - float64(l)
	return s[l]*(1-f) + s[h]*f
}

func hashOf(s string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(s))
	return h.Sum64()
}

func undoKind(k string) bool {
	switch k {
	case "fetched_back", "reread_anyway", "reissued", "extra_read":
		return true
	}
	return false
}

// loadCallEvents reads hook's acted, held-out and undo events in w, by session, in time order.
func loadCallEvents(ctx context.Context, db *store.DB, hook string, w Window) (map[string][]callEvent, error) {
	rows, err := db.QueryContext(ctx, `SELECT ts, session_key, kind, tokens, COALESCE(label, '') FROM hook_events
		WHERE hook = ? AND ts >= ? AND ts < ? AND kind IN (`+actedKinds+`, '`+heldOutKind+`', `+undoKinds+`) ORDER BY ts, id`,
		hook, w.From.UnixMilli(), w.To.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string][]callEvent{}
	for rows.Next() {
		var e callEvent
		var k string
		if err := rows.Scan(&e.ts, &k, &e.kind, &e.tokens, &e.label); err != nil {
			return nil, err
		}
		out[k] = append(out[k], e)
	}
	return out, rows.Err()
}

// loadCallSession reads a session's main-thread requests, its tool calls and its passing test runs, once.
func loadCallSession(ctx context.Context, db *store.DB, key string, cache map[string]*callSession) (*callSession, error) {
	if cs, ok := cache[key]; ok {
		return cs, nil
	}
	cs := &callSession{}
	var err error
	if cs.reqs, err = loadUseReqs(ctx, db, key); err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT t.ts, t.error FROM history_tool_calls t
		JOIN history_requests r ON r.request_key = t.request_key
		WHERE r.session_key = ? AND r.sidechain = 0 ORDER BY t.ts, t.request_key, t.idx`, key)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var t toolResult
		var e int
		if err := rows.Scan(&t.ts, &e); err != nil {
			_ = rows.Close()
			return nil, err
		}
		t.err = e != 0
		cs.tools = append(cs.tools, t)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	rows, err = db.QueryContext(ctx, `SELECT ts, exit_code FROM test_runs WHERE session_key = ? ORDER BY ts`, key)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var ts int64
		var code int
		if err := rows.Scan(&ts, &code); err != nil {
			return nil, err
		}
		if code == 0 {
			cs.passes = append(cs.passes, ts)
		} else {
			cs.fails = append(cs.fails, ts)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	cache[key] = cs
	return cs, nil
}
