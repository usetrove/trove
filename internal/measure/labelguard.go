package measure

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/store"
)

// Rollback per prompt label. The per-call comparison (percall.go) is run for each hook and each prompt label its
// calls were made under. A hook that hurts under one label (more tool errors, failed tests or turns to a passing
// test, a net value below zero, or a fetch-back rate over its limit) is switched off for prompts with that label
// only; the hooks read the list from their snapshot and act in shadow there. Once LabelSpread labels have tripped,
// the hook is rolled back everywhere, as any other guardrail does.

// Rules recorded in guardrail_events by the per-label check.
const (
	// RulePerCallHurts: the per-call comparison under one label says the hook hurts.
	RulePerCallHurts = "per_call_hurts"
	// RulePerCallFetchBack: under one label, the agent undid the hook after more of its calls than the limit.
	RulePerCallFetchBack = "per_call_fetch_back"
	// RuleLabelSpread: the hook tripped under LabelSpread labels, so it is rolled back everywhere.
	RuleLabelSpread = "per_label_spread"
)

// LabelSpread is how many labels must trip before a hook is rolled back everywhere.
const LabelSpread = 3

// PerCallGuardOptions are the settings the per-label check uses.
type PerCallGuardOptions struct {
	Measure    config.Measure
	Experiment config.Experiment
	// Valuer prices the net value; nil leaves the net-value part out.
	Valuer *UseValuer
}

// LabelRollbacks lists, per optimizer, the prompt labels it is switched off for and not yet cleared.
func LabelRollbacks(ctx context.Context, db *store.DB) (map[string][]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT DISTINCT optimizer, label FROM guardrail_events
		WHERE label IS NOT NULL AND cleared_at IS NULL ORDER BY optimizer, label`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string][]string{}
	for rows.Next() {
		var o, l string
		if err := rows.Scan(&o, &l); err != nil {
			return nil, err
		}
		out[o] = append(out[o], l)
	}
	return out, rows.Err()
}

// fetchBackLimitPercent is the fetch-back limit hookRules gives an optimizer, or measure.refetch_rate_percent.
func fetchBackLimitPercent(optimizer string, m config.Measure) int {
	for _, r := range hookRules {
		if r.optimizer == optimizer && r.actor == "" && !r.adoption {
			if r.limit != nil {
				return r.limit(m)
			}
			break
		}
	}
	return m.RefetchRatePercent
}

// EvaluatePerCallGuard runs the per-label check for every hook that held out a call in the guardrail window and is
// not rolled back. It records what tripped and returns it. Safe to call repeatedly.
func EvaluatePerCallGuard(ctx context.Context, db *store.DB, opts PerCallGuardOptions, now time.Time) ([]Event, error) {
	active, err := Overrides(ctx, db)
	if err != nil {
		return nil, err
	}
	off, err := LabelRollbacks(ctx, db)
	if err != nil {
		return nil, err
	}
	hooks, err := distinctStrings(ctx, db, `SELECT DISTINCT hook FROM hook_events WHERE kind = ? AND ts >= ? ORDER BY hook`,
		heldOutKind, now.Add(-hookWindow).UnixMilli())
	if err != nil {
		return nil, err
	}
	pc := PerCallOptions{WindowTurns: opts.Experiment.CallWindowTurns, MinHeldOut: opts.Experiment.MinHeldOutCalls,
		Valuer: opts.Valuer, Seed: opts.Experiment.Seed}
	var events []Event
	for _, h := range hooks {
		if _, rolled := active[h]; rolled {
			continue
		}
		cleared, err := lastCleared(ctx, db, h)
		if err != nil {
			return events, err
		}
		from := now.Add(-hookWindow)
		if c := time.UnixMilli(cleared); cleared > 0 && c.After(from) {
			from = c
		}
		w := Window{From: from, To: now}
		labels, err := distinctStrings(ctx, db, `SELECT DISTINCT label FROM hook_events WHERE hook = ? AND ts >= ? AND ts < ?
			AND label IS NOT NULL AND kind IN (`+actedKinds+`, '`+heldOutKind+`') ORDER BY label`, h, w.From.UnixMilli(), w.To.UnixMilli())
		if err != nil {
			return events, err
		}
		cache := map[string]*callSession{}
		for _, l := range labels {
			if has(off[h], l) {
				continue
			}
			o := pc
			o.Label = l
			r, err := perCallOf(ctx, db, h, w, o, cache)
			if err != nil {
				return events, err
			}
			ev, ok := labelTrip(r, opts.Measure, now)
			if !ok {
				continue
			}
			if err := recordLabelRollback(ctx, db, ev); err != nil {
				return events, err
			}
			events = append(events, ev)
			off[h] = append(off[h], l)
		}
		if len(off[h]) < LabelSpread {
			continue
		}
		sort.Strings(off[h])
		ev := Event{At: now.UTC(), Optimizer: h, Rule: RuleLabelSpread, Observed: float64(len(off[h])), Threshold: LabelSpread,
			Reference: RefHeldOut,
			Reason: fmt.Sprintf("Trove set %s back to shadow everywhere because it did worse than its held-out calls in %d kinds of prompt (%s). This is measured per call; re-enable it deliberately if you disagree.",
				h, len(off[h]), strings.Join(off[h], ", "))}
		if err := recordRollback(ctx, db, ev); err != nil {
			return events, err
		}
		events = append(events, ev)
	}
	return events, nil
}

// labelTrip decides whether one label's comparison switches the hook off for that label.
func labelTrip(r PerCallResult, m config.Measure, now time.Time) (Event, bool) {
	ev := Event{At: now.UTC(), Optimizer: r.Hook, Label: r.Label, SampleOn: r.Acted, SampleRef: r.HeldOut, Reference: RefHeldOut}
	switch r.Verdict {
	case PerCallNeedMoreData:
		return ev, false
	case PerCallHurts:
		ev.Rule = RulePerCallHurts
		ev.Reason = fmt.Sprintf("Trove switched %s off for %s prompts. %s Other prompts are not affected.", r.Hook, r.Label, r.Reason)
		return ev, true
	}
	if r.FetchBack == nil {
		return ev, false
	}
	limit := fetchBackLimitPercent(r.Hook, m)
	bad := int(math.Round(r.FetchBack.Acted * float64(r.FetchBack.NActed)))
	if !seqRateExceeds(bad, r.FetchBack.NActed, float64(limit)/100) {
		return ev, false
	}
	ev.Rule, ev.Observed, ev.Threshold = RulePerCallFetchBack, r.FetchBack.Acted, float64(limit)/100
	ev.Reason = fmt.Sprintf("Trove switched %s off for %s prompts because the agent undid it after %d of the %d calls it acted on there (%.0f%%, limit %d%%; measured). Other prompts are not affected.",
		r.Hook, r.Label, bad, r.FetchBack.NActed, 100*r.FetchBack.Acted, limit)
	return ev, true
}

// recordLabelRollback stores a rollback for one label. The optimizer's own state is not touched.
func recordLabelRollback(ctx context.Context, db *store.DB, ev Event) error {
	_, err := db.ExecContext(ctx, `INSERT INTO guardrail_events
		(ts, optimizer, rule, observed, threshold, sample_on, sample_ref, reference, reason, label) VALUES (?,?,?,?,?,?,?,?,?,?)`,
		ev.At.UnixMilli(), ev.Optimizer, ev.Rule, ev.Observed, ev.Threshold, ev.SampleOn, ev.SampleRef, ev.Reference, ev.Reason, ev.Label)
	return err
}

func distinctStrings(ctx context.Context, db *store.DB, q string, args ...any) ([]string, error) {
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}
