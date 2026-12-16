package measure

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/measure/limitfit"
	"github.com/usetrove/trove/internal/pricing"
	"github.com/usetrove/trove/internal/store"
)

// Per-use value of a hook: what each time a hook acted was worth on this user's own sessions, net of every time the
// agent undid it. It lets a hook be judged after a few dozen uses instead of a session A/B that needs hundreds of
// sessions per arm, and it works without the gateway, so it covers subscription users.
//
// A token a hook keeps out of the context is not paid once. Claude Code sends the whole conversation on every
// request, so the token would have been written to the prompt cache on the next request and read back from it on
// every request after that, until a compaction summarised it away. The value of a use therefore follows the
// session's own later requests, as recorded in its history (history_requests, main thread only):
//
//   - the first request after the use: a cache write (one-hour when that request wrote mostly one-hour cache)
//   - each later request: a cache read, or a cache write again when that request read nothing from the cache
//     (the cache had expired and the prefix was rebuilt)
//   - nothing from the first request that follows a compaction boundary
//
// An undo (a fetch-back of shortened output, a block the agent retried) is charged the same way for the tokens it
// put back, plus the round trip it cost: one more read of the cached prefix and the output of the request that
// asked for it. Undo events from the hooks carry no link to the use they undo, so they are charged to the hook as
// a whole; that is how the fetch-back guardrail already counts them.
//
// Everything here is estimated: token sizes come from byte counts, and prices from the list price (or the user's
// own limit fit). Counts of uses and undos are the hooks' own (measured).

// RuleHookNetValue is the guardrail rule recorded when a hook's uses cost more than they saved.
const RuleHookNetValue = "hook_net_value"

// MinValuedUses is the fewest valued uses before the net-value rule may roll a hook back, the same sample the
// fetch-back rate waits for.
const MinValuedUses = MinFetchBackSample

// MinValuedSessions is the fewest sessions those uses must come from, so one odd session cannot decide alone.
const MinValuedSessions = 2

// useSessionIdle is how long a session must have been quiet before its uses are valued: a session still running
// has requests to come, which would change every value in it.
const useSessionIdle = 30 * time.Minute

// Coverage says whether a hook's value counts both sides of every use.
const (
	// CoverageComplete: what each use kept out and what each undo put back are both recorded in tokens.
	CoverageComplete = "complete"
	// CoverageUpperBound: undos are counted but their size is not recorded, so the value is at most this. It is
	// shown, but never used to roll a hook back or keep one on.
	CoverageUpperBound = "upper_bound"
)

// useValueHooks are the hooks whose uses can be valued, with their coverage.
var useValueHooks = map[string]string{
	config.OptimizerHookOutputPreview: CoverageComplete,
	config.OptimizerHookOutputDedup:   CoverageComplete,
	config.OptimizerOutputTrimmer:     CoverageComplete,
	config.OptimizerHookRepeatRead:    CoverageComplete,
	// read_limit's and read_outline's extra_read carry the size of what they put back (since 2026-12-13): the
	// outline's from the output or the fetch itself (measured bytes), the limit's from the same per-line estimate
	// it made of what it kept out.
	config.OptimizerHookReadLimit:   CoverageComplete,
	config.OptimizerHookReadOutline: CoverageComplete,
	// quiet_commands records no size on either side: neither what the quiet flag kept out (the verbose output is
	// never seen) nor what a reissue put back.
	config.OptimizerHookQuietCommands: CoverageUpperBound,
}

// PerUseJudged are the hooks the net-value rule judges: those whose value counts both sides of every use.
func PerUseJudged() []string {
	var out []string
	for h, c := range useValueHooks {
		if c == CoverageComplete {
			out = append(out, h)
		}
	}
	sort.Strings(out)
	return out
}

// mcpValueHooks are the valued hooks that need Trove's MCP server (trove_fetch_full), whose tool definitions every
// request then carries.
var mcpValueHooks = map[string]bool{
	config.OptimizerHookOutputPreview: true,
	config.OptimizerHookOutputDedup:   true,
	config.OptimizerOutputTrimmer:     true,
	config.OptimizerHookReadOutline:   true,
}

// Event kinds: a use kept tokens out; an undo put them back.
const (
	useKinds  = `'rewritten', 'blocked'`
	undoKinds = `'fetched_back', 'reread_anyway', 'reissued', 'extra_read'`
)

// Metrics a value is expressed in.
const (
	// MetricAPIUSD: dollars at list price, for traffic through the gateway (an API key).
	MetricAPIUSD = "api_usd"
	// MetricLimitPct: percentage points of the 5-hour plan limit, from the user's limit fit (a subscriber).
	MetricLimitPct = "limit_5h_pct"
	// MetricAPIEquivUSD: dollars at list price for someone who is not billed per token. Used when there is no
	// gateway and no limit fit yet: it weighs a cache write and a cache read the way the provider does, which a
	// plain token count cannot.
	MetricAPIEquivUSD = "api_equivalent_usd"
)

// UseValuer prices the tokens a hook's uses moved.
type UseValuer struct {
	Prices *pricing.Table
	// Fit is the user's limit fit, or nil. Used for a user with no gateway traffic.
	Fit *limitfit.Result
	// Gateway is true when the user's traffic goes through the gateway: they pay per token.
	Gateway bool
	// MCPOverheadTokens is the size of Trove's MCP tool definitions when the server is registered, else 0.
	MCPOverheadTokens int64
}

// Metric is the unit this valuer expresses values in.
func (v UseValuer) Metric() string {
	switch {
	case v.Gateway:
		return MetricAPIUSD
	case v.Fit != nil && (v.Fit.FiveHour.Tier == limitfit.TierFit || v.Fit.FiveHour.PerUSD != nil):
		return MetricLimitPct
	}
	return MetricAPIEquivUSD
}

// price is the value of tokens on one model in the valuer's metric; ok is false when it cannot be priced.
func (v UseValuer) price(model string, tok [limitfit.NTypes]int64, at time.Time) (float64, bool) {
	if tok == ([limitfit.NTypes]int64{}) {
		return 0, true
	}
	d := limitfit.Delta{Model: model, Tokens: tok}
	limitfit.PriceDelta(v.Prices, &d, at)
	if v.Metric() == MetricLimitPct {
		e := v.Fit.Percent(d)
		if e == nil || e.FiveHour == nil {
			return 0, false
		}
		return e.FiveHour.Point, true
	}
	if d.USD == 0 {
		return 0, false
	}
	return d.USD, true
}

// tokenLedger is tokens by model and type.
type tokenLedger map[string]*[limitfit.NTypes]int64

func (l tokenLedger) add(model string, typ int, n int64) {
	if n <= 0 {
		return
	}
	t := l[model]
	if t == nil {
		t = new([limitfit.NTypes]int64)
		l[model] = t
	}
	t[typ] += n
}

// total is the ledger's value; unpriced lists the models that could not be priced, which are left out.
func (l tokenLedger) total(v UseValuer, at time.Time) (sum float64, unpriced []string) {
	models := make([]string, 0, len(l))
	for m := range l {
		models = append(models, m)
	}
	sort.Strings(models)
	for _, m := range models {
		x, ok := v.price(m, *l[m], at)
		if !ok {
			unpriced = append(unpriced, m)
			continue
		}
		sum += x
	}
	return sum, unpriced
}

// useReq is one main-thread request of a session, as the valuation needs it.
type useReq struct {
	ts                         int64
	model                      string
	input, read, w5m, w1h, wOt int64
	output                     int64
	compacted                  bool
}

// cold is true when the request read nothing from the cache: its prefix was written again.
func (r useReq) cold() bool { return r.read == 0 }

// writeType is the cache write the request made most of.
func (r useReq) writeType() int {
	if r.w1h > r.w5m+r.wOt {
		return limitfit.TWrite1h
	}
	return limitfit.TWrite5m
}

// after is the index of the first request after ts, len(reqs) if none.
func after(reqs []useReq, ts int64) int {
	return sort.Search(len(reqs), func(i int) bool { return reqs[i].ts > ts })
}

// carry adds what n tokens entering the context just before reqs[from] cost over the rest of the session.
func carry(reqs []useReq, from int, n int64, led tokenLedger) {
	for j := from; j < len(reqs); j++ {
		r := reqs[j]
		if r.compacted {
			return // summarised away before this request
		}
		typ := limitfit.TCacheRead
		if j == from || r.cold() {
			typ = r.writeType()
		}
		led.add(r.model, typ, n)
	}
}

// carryFixed adds what n tokens present on every request cost (tool definitions: compaction keeps them).
func carryFixed(reqs []useReq, n int64, led tokenLedger) {
	for j, r := range reqs {
		typ := limitfit.TCacheRead
		if j == 0 || r.cold() {
			typ = r.writeType()
		}
		led.add(r.model, typ, n)
	}
}

// roundTrip adds the extra request an undo caused: the request that asked for it (its output) and one more read
// of the cached prefix. n is the size of what the undo put back, which carry already charges.
func roundTrip(reqs []useReq, at int64, n int64, led tokenLedger) {
	i := after(reqs, at)
	if i > 0 {
		led.add(reqs[i-1].model, limitfit.TOutput, reqs[i-1].output)
	}
	if i >= len(reqs) {
		return
	}
	r := reqs[i]
	if r.cold() {
		led.add(r.model, r.writeType(), r.input+r.w5m+r.w1h+r.wOt-n)
		return
	}
	led.add(r.model, limitfit.TCacheRead, r.read)
}

// HookUseValue is what one hook's uses were worth in the window.
type HookUseValue struct {
	Hook     string `json:"hook"`
	Coverage string `json:"coverage"`
	// Uses and Undos are the valued events (measured counts); Sessions the finished sessions they came from.
	Uses     int `json:"uses"`
	Undos    int `json:"undos"`
	Sessions int `json:"sessions"`
	// Pending counts events not valued yet: their session is still running or its history has not been read.
	Pending int `json:"pending,omitempty"`
	// KeptTokens and PutBackTokens are the hooks' own size estimates of what the uses kept out and the undos put
	// back, once each; the values below follow them through the session.
	KeptTokens    int64 `json:"kept_tokens"`
	PutBackTokens int64 `json:"put_back_tokens"`
	// Saved, Cost and Net are in Metric: what the uses saved, what the undos cost, and the difference.
	Metric string  `json:"metric"`
	Saved  float64 `json:"saved"`
	Cost   float64 `json:"cost"`
	Net    float64 `json:"net"`
	Label  Label   `json:"label"`
	// Unpriced names models left out because they could not be priced.
	Unpriced []string `json:"unpriced,omitempty"`
}

// MCPOverhead is the cost of Trove's MCP tool definitions over the window, against what the hooks that need the
// server saved. Removing the server is not a hook state, so this is shown, never acted on.
type MCPOverhead struct {
	Tokens   int64   `json:"tool_definition_tokens"`
	Sessions int     `json:"sessions"`
	Metric   string  `json:"metric"`
	Cost     float64 `json:"cost"`
	HooksNet float64 `json:"hooks_net"`
	Net      float64 `json:"net"`
	Label    Label   `json:"label"`
}

// UseValues is the per-use value of every hook that acted in the window.
type UseValues struct {
	Metric string         `json:"metric"`
	Hooks  []HookUseValue `json:"hooks"`
	MCP    *MCPOverhead   `json:"mcp,omitempty"`
}

type useEvent struct {
	ts        int64
	key, kind string
	tokens    int64
}

// loadUseEvents reads hook's uses and undos in w, by session.
func loadUseEvents(ctx context.Context, db *store.DB, hook string, w Window) (map[string][]useEvent, error) {
	rows, err := db.QueryContext(ctx, `SELECT ts, session_key, kind, tokens FROM hook_events
		WHERE hook = ? AND ts >= ? AND ts < ? AND kind IN (`+useKinds+`, `+undoKinds+`) ORDER BY ts, id`,
		hook, w.From.UnixMilli(), w.To.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string][]useEvent{}
	for rows.Next() {
		var e useEvent
		if err := rows.Scan(&e.ts, &e.key, &e.kind, &e.tokens); err != nil {
			return nil, err
		}
		out[e.key] = append(out[e.key], e)
	}
	return out, rows.Err()
}

// loadUseReqs reads a session's main-thread requests in time order.
func loadUseReqs(ctx context.Context, db *store.DB, key string) ([]useReq, error) {
	rows, err := db.QueryContext(ctx, `SELECT ts, model, input_tokens, cache_read, cache_write_5m, cache_write_1h,
		cache_write_other, output_tokens, COALESCE(compacted, 0) FROM history_requests
		WHERE session_key = ? AND sidechain = 0 ORDER BY ts, request_key`, key)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []useReq
	for rows.Next() {
		var r useReq
		var c int
		if err := rows.Scan(&r.ts, &r.model, &r.input, &r.read, &r.w5m, &r.w1h, &r.wOt, &r.output, &c); err != nil {
			return nil, err
		}
		r.compacted = c != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

// finished is true when the session's last request is old enough that no more are coming.
func finished(reqs []useReq, now time.Time) bool {
	return len(reqs) > 0 && reqs[len(reqs)-1].ts <= now.Add(-useSessionIdle).UnixMilli()
}

// HookUseValueOf values hook's uses in w. reqs caches sessions' requests across calls; it may be nil.
func HookUseValueOf(ctx context.Context, db *store.DB, v UseValuer, hook string, w Window, reqs map[string][]useReq) (HookUseValue, error) {
	out := HookUseValue{Hook: hook, Coverage: useValueHooks[hook], Metric: v.Metric(), Label: Estimated}
	if out.Coverage == "" {
		return out, fmt.Errorf("%s has no per-use value", hook)
	}
	evs, err := loadUseEvents(ctx, db, hook, w)
	if err != nil {
		return out, err
	}
	if reqs == nil {
		reqs = map[string][]useReq{}
	}
	saved, cost := tokenLedger{}, tokenLedger{}
	keys := make([]string, 0, len(evs))
	for k := range evs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		rs, ok := reqs[k]
		if !ok {
			if rs, err = loadUseReqs(ctx, db, k); err != nil {
				return out, err
			}
			reqs[k] = rs
		}
		if !finished(rs, w.To) {
			out.Pending += len(evs[k])
			continue
		}
		out.Sessions++
		for _, e := range evs[k] {
			if e.kind == "rewritten" || e.kind == "blocked" {
				out.Uses++
				out.KeptTokens += e.tokens
				carry(rs, after(rs, e.ts), e.tokens, saved)
				continue
			}
			out.Undos++
			out.PutBackTokens += e.tokens
			carry(rs, after(rs, e.ts), e.tokens, cost)
			roundTrip(rs, e.ts, e.tokens, cost)
		}
	}
	var up1, up2 []string
	out.Saved, up1 = saved.total(v, w.To)
	out.Cost, up2 = cost.total(v, w.To)
	out.Net = out.Saved - out.Cost
	out.Unpriced = mergeNames(up1, up2)
	return out, nil
}

func mergeNames(a, b []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range append(a, b...) {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// HookUseValues values every hook that acted in w, and the MCP overhead when the server is registered.
func HookUseValues(ctx context.Context, db *store.DB, v UseValuer, w Window) (*UseValues, error) {
	hooks := make([]string, 0, len(useValueHooks))
	for h := range useValueHooks {
		hooks = append(hooks, h)
	}
	sort.Strings(hooks)
	out := &UseValues{Metric: v.Metric()}
	reqs := map[string][]useReq{}
	var mcpNet float64
	for _, h := range hooks {
		hv, err := HookUseValueOf(ctx, db, v, h, w, reqs)
		if err != nil {
			return nil, err
		}
		if hv.Uses+hv.Undos+hv.Pending == 0 {
			continue
		}
		out.Hooks = append(out.Hooks, hv)
		if mcpValueHooks[h] {
			mcpNet += hv.Net
		}
	}
	if v.MCPOverheadTokens > 0 {
		o, err := mcpOverhead(ctx, db, v, w)
		if err != nil {
			return nil, err
		}
		if o != nil {
			o.HooksNet = mcpNet
			o.Net = mcpNet - o.Cost
			out.MCP = o
		}
	}
	if len(out.Hooks) == 0 && out.MCP == nil {
		return nil, nil
	}
	return out, nil
}

// mcpOverhead charges the tool definitions to every finished Claude Code session in w. Sessions from before the
// server was registered are charged too, so the figure can only make the server look more costly.
func mcpOverhead(ctx context.Context, db *store.DB, v UseValuer, w Window) (*MCPOverhead, error) {
	rows, err := db.QueryContext(ctx, `SELECT DISTINCT session_key FROM history_requests
		WHERE source = 'claude_code' AND sidechain = 0 AND ts >= ? AND ts < ?`, w.From.UnixMilli(), w.To.UnixMilli())
	if err != nil {
		return nil, err
	}
	var keys []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			_ = rows.Close()
			return nil, err
		}
		keys = append(keys, k)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	led := tokenLedger{}
	o := &MCPOverhead{Tokens: v.MCPOverheadTokens, Metric: v.Metric(), Label: Estimated}
	for _, k := range keys {
		rs, err := loadUseReqs(ctx, db, k)
		if err != nil {
			return nil, err
		}
		if !finished(rs, w.To) {
			continue
		}
		o.Sessions++
		carryFixed(rs, v.MCPOverheadTokens, led)
	}
	if o.Sessions == 0 {
		return nil, nil
	}
	o.Cost, _ = led.total(v, w.To)
	return o, nil
}

// MetricText is how a value in metric reads, with its sign.
func MetricText(metric string, x float64) string {
	sign := ""
	if x < 0 {
		sign, x = "-", -x
	}
	switch metric {
	case MetricLimitPct:
		return fmt.Sprintf("%s%.2f%% of the 5-hour limit", sign, x)
	case MetricAPIEquivUSD:
		return fmt.Sprintf("%s$%.4f at API prices", sign, x)
	}
	return fmt.Sprintf("%s$%.4f", sign, x)
}

// evaluateNetValue is the net-value rule: a hook whose valued uses, since its last clear, cost more than they
// saved goes back to shadow. Only hooks with complete coverage are judged. This is not a sampled comparison: the
// figure is the sum of what the hook's own uses did on these sessions, so no significance test applies, and a
// hook that has not paid so far is turned off (a placeholder rule, not tuned by a benchmark).
func evaluateNetValue(ctx context.Context, db *store.DB, v UseValuer, now time.Time, skip map[string]bool) ([]Event, error) {
	hooks := make([]string, 0, len(useValueHooks))
	for h, c := range useValueHooks {
		if c == CoverageComplete && !skip[h] {
			hooks = append(hooks, h)
		}
	}
	sort.Strings(hooks)
	reqs := map[string][]useReq{}
	var events []Event
	for _, h := range hooks {
		cleared, err := lastCleared(ctx, db, h)
		if err != nil {
			return events, err
		}
		from := now.Add(-hookWindow)
		if c := time.UnixMilli(cleared); cleared > 0 && c.After(from) {
			from = c
		}
		hv, err := HookUseValueOf(ctx, db, v, h, Window{From: from, To: now}, reqs)
		if err != nil {
			return events, err
		}
		if hv.Uses < MinValuedUses || hv.Sessions < MinValuedSessions || hv.Net >= 0 {
			continue
		}
		ev := Event{At: now.UTC(), Optimizer: h, Rule: RuleHookNetValue, Observed: hv.Net, Threshold: 0,
			SampleOn: hv.Uses, Reference: RefNone,
			Reason: fmt.Sprintf("Trove set %s back to shadow because its %d uses in %d sessions cost more than they saved: saved %s, undoing them cost %s, net %s (estimated). Re-enable it deliberately if you disagree.",
				h, hv.Uses, hv.Sessions, MetricText(hv.Metric, hv.Saved), MetricText(hv.Metric, hv.Cost), MetricText(hv.Metric, hv.Net))}
		if len(hv.Unpriced) > 0 {
			ev.Reason += " Requests on " + strings.Join(hv.Unpriced, ", ") + " could not be priced and are left out."
		}
		if err := recordRollback(ctx, db, ev); err != nil {
			return events, err
		}
		events = append(events, ev)
	}
	return events, nil
}
