package hooks

import (
	"testing"
	"time"

	"github.com/usetrove/trove/internal/config"
)

func TestReplayGuardsUseTheGuardsOwnDecision(t *testing.T) {
	t0 := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)
	big := func(at time.Duration, model string) ReplayRequest {
		return ReplayRequest{At: t0.Add(at), Model: model, Input: 100, CacheRead: 200000, CacheCreation: 500, CacheWrite5m: 500}
	}
	reqs := []ReplayRequest{
		big(0, "claude-sonnet-5-5"),
		big(time.Minute, "claude-opus-5-5"),     // a switch while the 5-minute cache is warm
		big(2*time.Minute, "claude-sonnet-5-5"), // a second switch: the guard acts once a session
		big(10*time.Minute, "claude-haiku-5-5"), // a switch after the cache expired: nothing to warn about
	}
	compacts := []time.Time{t0.Add(3 * time.Minute), t0.Add(30 * time.Minute)} // warm, then cold
	got := ReplayGuards(config.Default(), reqs, nil, compacts)
	want := map[string]ReplayTrigger{
		config.OptimizerHookModelSwitch: {Guard: config.OptimizerHookModelSwitch, At: t0, Kind: KindWouldAdvise, RebuildTokens: 200600},
		config.OptimizerHookColdCompact: {Guard: config.OptimizerHookColdCompact, At: t0.Add(30 * time.Minute), Kind: KindWouldBlock, RebuildTokens: 200600},
	}
	if len(got) != len(want) {
		t.Fatalf("triggers: %+v, want %+v", got, want)
	}
	for _, g := range got {
		if g != want[g.Guard] {
			t.Fatalf("%s: %+v, want %+v", g.Guard, g, want[g.Guard])
		}
	}

	// Under the size gate, nothing triggers.
	small := []ReplayRequest{{At: t0, Model: "claude-sonnet-5-5", Input: 1000}, {At: t0.Add(time.Minute), Model: "claude-opus-5-5", Input: 1000}}
	if got := ReplayGuards(config.Default(), small, []time.Time{t0.Add(3 * time.Hour)}, nil); len(got) != 0 {
		t.Fatalf("a small context triggered %+v", got)
	}
}
