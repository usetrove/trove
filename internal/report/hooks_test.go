package report

import (
	"strings"
	"testing"
	"time"

	"github.com/usetrove/trove/internal/measure"
)

func TestHooksLinesLabelEveryNumber(t *testing.T) {
	rate := measure.Figure{Value: 10, Label: measure.Measured, N: 40}
	got := hooksLines([]measure.HookStats{
		{Hook: "hook_repeat_read", Blocked: 40, WouldBlock: 3, RereadAnyway: 4, RereadRate: &rate,
			TokensSaved: measure.Figure{Value: 72000, Label: measure.Estimated, N: 40}},
		{Hook: "hook_large_output", WouldAdvise: 5},
		{Hook: "hook_other"},
	})
	if len(got) != 3 {
		t.Fatalf("lines = %v", got)
	}
	for _, want := range []string{"40 repeat reads blocked", "3 more would have been blocked", "(estimated)", "10% of blocks (measured)"} {
		if !strings.Contains(got[0], want) {
			t.Errorf("line 0 missing %q: %s", want, got[0])
		}
	}
	if !strings.Contains(got[1], "5 more would have been added in shadow mode") || strings.Contains(got[1], "tokens") {
		t.Errorf("line 1 = %s (advice has no savings estimate)", got[1])
	}
	if !strings.Contains(got[2], "no activity") {
		t.Errorf("line 2 = %s", got[2])
	}
}

// Every value line says what it is in and that it is estimated; an upper-bound hook says it is at most that; the
// MCP line sets the tool definitions against what the hooks that need them netted.
func TestUseValueLines(t *testing.T) {
	if UseValueLines(nil) != nil {
		t.Fatal("nil values should render nothing")
	}
	got := UseValueLines(&measure.UseValues{Metric: measure.MetricLimitPct, Hooks: []measure.HookUseValue{
		{Hook: "hook_output_preview", Coverage: measure.CoverageComplete, Uses: 34, Undos: 3, Sessions: 5, Pending: 2,
			Metric: measure.MetricLimitPct, Saved: 1.2, Cost: 0.3, Net: 0.9},
		{Hook: "hook_read_limit", Coverage: measure.CoverageUpperBound, Uses: 4, Sessions: 1, Metric: measure.MetricLimitPct, Saved: 0.1, Net: 0.1},
		{Hook: "hook_output_dedup", Coverage: measure.CoverageComplete, Pending: 3, Metric: measure.MetricLimitPct},
	}, MCP: &measure.MCPOverhead{Tokens: 351, Sessions: 7, Metric: measure.MetricLimitPct, Cost: 0.05, HooksNet: 0.9, Net: 0.85}})
	if len(got) != 5 {
		t.Fatalf("lines = %v", got)
	}
	for i, want := range []string{"estimated", "34 uses, undone 3 times, in 5 sessions", "at most", "3 uses waiting", "351 tokens"} {
		if !strings.Contains(got[i], want) {
			t.Errorf("line %d missing %q: %s", i, want, got[i])
		}
	}
	if !strings.Contains(got[0], "plan-limit") || !strings.Contains(got[1], "net 0.90% of the 5-hour limit") || !strings.Contains(got[1], "2 more waiting") {
		t.Errorf("%v", got)
	}
	if !strings.Contains(got[4], "together 0.85% of the 5-hour limit") {
		t.Errorf("%s", got[4])
	}
}

// The before/after section always says what it is, and either the figures or what it is waiting for.
func TestBeforeAfterLines(t *testing.T) {
	if BeforeAfterLines(nil) != nil {
		t.Fatal("nil renders nothing")
	}
	since := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	ba := &measure.BeforeAfter{Since: since, BeforeFrom: since.AddDate(0, 0, -14), SessionsBefore: 31, SessionsAfter: 4, MinSessions: 20,
		CostMetric: measure.MetricLimitPct, Note: "Before and after, not a controlled test."}
	got := BeforeAfterLines(ba)
	if len(got) != 2 || !strings.Contains(got[0], "2026-11-20 to 2026-12-04") || !strings.Contains(got[0], "not a controlled test") ||
		!strings.Contains(got[1], "31 before and 4 after") || !strings.Contains(got[1], "needs 20") {
		t.Fatalf("%v", got)
	}
	ba.Metrics = []measure.SettingsMetric{{Metric: measure.BACostPerSession, Before: 1.5, After: 1.2, Percent: -20, Clear: true, NBefore: 31, NAfter: 22, Label: measure.Estimated}}
	got = BeforeAfterLines(ba)
	if len(got) != 2 || !strings.Contains(got[1], "1.50% of the 5-hour limit before, 1.20% of the 5-hour limit after (-20%, beyond chance at 95%") {
		t.Fatalf("%v", got)
	}
}

// The section is rendered in a full report, not only on the empty-state screen.
func TestRenderShowsBeforeAfterInAFullReport(t *testing.T) {
	since := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	r := Report{State: StateOK, HooksBeforeAfter: &measure.BeforeAfter{Since: since, BeforeFrom: since.AddDate(0, 0, -14), MinSessions: 20, Note: "not a controlled test"}}
	for _, st := range []string{StateOK, StateEmpty} {
		r.State = st
		if out := Render(r, Options{}); !strings.Contains(out, "Before and after the hooks were armed") {
			t.Errorf("state %s: section missing:\n%s", st, out)
		}
	}
}
