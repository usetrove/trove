package measure

import (
	"testing"
	"time"

	"github.com/usetrove/trove/internal/measure/limitfit"
)

// FixedRange splits Fixed over spans of a session: the spans add up to Fixed exactly, and the session's first
// request (a cache write) falls in the first span only.
func TestFixedRangeAddsUpToFixed(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	var reqs []ReplayRequest
	for i := 0; i < 5; i++ {
		reqs = append(reqs, ReplayRequest{At: t0.Add(time.Duration(i) * time.Minute), Model: "claude-sonnet-5-5", Input: 10, CacheRead: 1000, Write5m: 50})
	}
	whole := NewReplayLedger(reqs)
	whole.Fixed(351)
	first, rest := NewReplayLedger(reqs), NewReplayLedger(reqs)
	first.FixedRange(0, 2, 351)
	rest.FixedRange(2, 99, 351) // past the end is clipped
	w, a, b := whole.ByModel()["claude-sonnet-5-5"], first.ByModel()["claude-sonnet-5-5"], rest.ByModel()["claude-sonnet-5-5"]
	for k := range w {
		if a[k]+b[k] != w[k] {
			t.Fatalf("type %d: %d + %d != %d", k, a[k], b[k], w[k])
		}
	}
	if a[limitfit.TWrite5m] != 351 || a[limitfit.TCacheRead] != 351 || b[limitfit.TWrite5m] != 0 || b[limitfit.TCacheRead] != 3*351 {
		t.Fatalf("first %v, rest %v", a, b)
	}
}
