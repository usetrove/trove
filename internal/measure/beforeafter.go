package measure

import (
	"context"
	"fmt"
	"time"

	"github.com/usetrove/trove/internal/measure/limitfit"
	"github.com/usetrove/trove/internal/store"
)

// Before and after the hooks were armed: the user's own Claude Code sessions that started before the optimize policy
// armed them, against the sessions that started since. It answers "what changed for me", which the per-use value
// cannot: that one counts only what the hooks did, this one sees the whole session.
//
// It is not a controlled test. The two sides are different days with different work, so a change can come from the
// work as much as from the hooks; the text says so every time, and the per-use value (HookUseValues) is the direct
// figure. Sessions are read from the agent's history, main thread only, finished only. A session that started before
// the hooks were armed is "before" even if it ended after: it kept the states it started with (PRINCIPLES.md rule 5).

// Before/after window bounds: the before side is as long as the after side, within these.
const (
	beforeAfterMinDays = 14
	beforeAfterMaxDays = 30
)

// BeforeAfter compares sessions on each side of Since.
type BeforeAfter struct {
	// Since is when the hooks were armed; BeforeFrom is where the before side starts.
	Since      time.Time `json:"since"`
	BeforeFrom time.Time `json:"before_from"`
	// SessionsBefore and SessionsAfter are the finished sessions on each side.
	SessionsBefore int `json:"sessions_before"`
	SessionsAfter  int `json:"sessions_after"`
	// MinSessions is how many each side needs before Metrics is filled.
	MinSessions int `json:"min_sessions"`
	// CostMetric is the unit of the cost-per-session row (MetricAPIUSD, MetricLimitPct or MetricAPIEquivUSD).
	CostMetric string `json:"cost_metric"`
	// Metrics are the comparisons, each with its sample sizes, a 95% check and a label. Empty until both sides have
	// MinSessions.
	Metrics []SettingsMetric `json:"metrics,omitempty"`
	// Note says what this comparison is and is not.
	Note string `json:"note"`
}

// Before/after metric names.
const (
	BACostPerSession     = "cost_per_session"
	BATokensPerRequest   = "tokens_sent_per_request" //nolint:gosec // a metric name, not a credential
	BARequestsPerSession = "requests_per_session"
	BAErrorsPerSession   = "tool_errors_per_session"
)

const beforeAfterNote = "Before and after, not a controlled test: the two sides are different days with different work, so a change can come from the work as much as from the hooks. The value per use is the direct figure."

type baSession struct {
	start                  int64
	cost                   float64
	priced                 bool
	tokensPerReq, requests float64
	errors                 float64
}

// HooksBeforeAfter compares finished sessions that started in the window before since with those that started after.
// It returns nil when since is zero or in the future.
func HooksBeforeAfter(ctx context.Context, db *store.DB, v UseValuer, since, now time.Time, minSessions int) (*BeforeAfter, error) {
	if since.IsZero() || !since.Before(now) {
		return nil, nil
	}
	after := now.Sub(since)
	days := int(after.Hours()/24 + 0.5)
	days = max(beforeAfterMinDays, min(beforeAfterMaxDays, days))
	ba := &BeforeAfter{Since: since, BeforeFrom: since.AddDate(0, 0, -days), MinSessions: minSessions, CostMetric: v.Metric(), Note: beforeAfterNote}
	sess, err := baSessions(ctx, db, v, ba.BeforeFrom, now)
	if err != nil {
		return nil, err
	}
	var b, a []baSession
	for _, s := range sess {
		if s.start < since.UnixMilli() {
			b = append(b, s)
		} else {
			a = append(a, s)
		}
	}
	ba.SessionsBefore, ba.SessionsAfter = len(b), len(a)
	if len(b) < minSessions || len(a) < minSessions {
		return ba, nil
	}
	pick := func(xs []baSession, f func(baSession) (float64, bool)) []float64 {
		var out []float64
		for _, s := range xs {
			if x, ok := f(s); ok {
				out = append(out, x)
			}
		}
		return out
	}
	// Every row comes from the agent's history, which Trove labels estimated (store migration 0006).
	add := func(name string, f func(baSession) (float64, bool)) {
		xb, xa := pick(b, f), pick(a, f)
		if len(xb) < minSessions || len(xa) < minSessions {
			return
		}
		m := compareMetric(name, xb, xa)
		m.Label = Estimated
		ba.Metrics = append(ba.Metrics, *m)
	}
	add(BACostPerSession, func(s baSession) (float64, bool) { return s.cost, s.priced })
	add(BATokensPerRequest, func(s baSession) (float64, bool) { return s.tokensPerReq, true })
	add(BARequestsPerSession, func(s baSession) (float64, bool) { return s.requests, true })
	add(BAErrorsPerSession, func(s baSession) (float64, bool) { return s.errors, true })
	return ba, nil
}

// baSessions reads the finished Claude Code sessions that started in [from, now), one row each.
func baSessions(ctx context.Context, db *store.DB, v UseValuer, from, now time.Time) ([]baSession, error) {
	rows, err := db.QueryContext(ctx, `SELECT session_key, MIN(ts), MAX(ts) FROM history_requests
		WHERE source = 'claude_code' AND sidechain = 0 GROUP BY session_key
		HAVING MIN(ts) >= ? AND MIN(ts) < ? AND MAX(ts) <= ?`,
		from.UnixMilli(), now.UnixMilli(), now.Add(-useSessionIdle).UnixMilli())
	if err != nil {
		return nil, err
	}
	type key struct {
		k     string
		start int64
	}
	var keys []key
	for rows.Next() {
		var k key
		var last int64
		if err := rows.Scan(&k.k, &k.start, &last); err != nil {
			_ = rows.Close()
			return nil, err
		}
		keys = append(keys, k)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	out := make([]baSession, 0, len(keys))
	for _, k := range keys {
		s, err := baSessionOf(ctx, db, v, k.k, now)
		if err != nil {
			return nil, err
		}
		s.start = k.start
		out = append(out, s)
	}
	return out, nil
}

func baSessionOf(ctx context.Context, db *store.DB, v UseValuer, key string, now time.Time) (baSession, error) {
	rows, err := db.QueryContext(ctx, `SELECT model, input_tokens, output_tokens, cache_read, cache_write_5m + cache_write_other,
		cache_write_1h, errors FROM history_requests WHERE session_key = ? AND sidechain = 0`, key)
	if err != nil {
		return baSession{}, err
	}
	defer func() { _ = rows.Close() }()
	led := tokenLedger{}
	var s baSession
	var sent int64
	for rows.Next() {
		var model string
		var in, out, read, w5, w1h, errs int64
		if err := rows.Scan(&model, &in, &out, &read, &w5, &w1h, &errs); err != nil {
			return s, err
		}
		led.add(model, limitfit.TInput, in)
		led.add(model, limitfit.TOutput, out)
		led.add(model, limitfit.TCacheRead, read)
		led.add(model, limitfit.TWrite5m, w5)
		led.add(model, limitfit.TWrite1h, w1h)
		sent += in + read + w5 + w1h
		s.requests++
		s.errors += float64(errs)
	}
	if err := rows.Err(); err != nil {
		return s, err
	}
	if s.requests > 0 {
		s.tokensPerReq = float64(sent) / s.requests
	}
	cost, unpriced := led.total(v, now)
	s.cost, s.priced = cost, len(unpriced) == 0
	return s, nil
}

// BeforeAfterText is how one before/after metric reads.
func BeforeAfterText(m SettingsMetric, costMetric string) string {
	name := map[string]string{ //nolint:gosec // G101: metric labels with "Tokens" in them, not credentials
		BACostPerSession:     "Cost per session",
		BATokensPerRequest:   "Tokens sent per request",
		BARequestsPerSession: "Requests per session",
		BAErrorsPerSession:   "Tool errors per session",
	}[m.Metric]
	val := func(x float64) string {
		if m.Metric == BACostPerSession {
			return MetricText(costMetric, x)
		}
		if m.Metric == BAErrorsPerSession {
			return fmt.Sprintf("%.2f", x)
		}
		return fmt.Sprintf("%.0f", x)
	}
	chance := "within chance"
	if m.Clear {
		chance = "beyond chance at 95%"
	}
	return fmt.Sprintf("%s: %s before, %s after (%+.0f%%, %s; %d and %d sessions, %s)",
		name, val(m.Before), val(m.After), m.Percent, chance, m.NBefore, m.NAfter, m.Label)
}
