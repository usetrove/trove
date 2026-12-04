package report

import (
	"strings"
	"testing"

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
